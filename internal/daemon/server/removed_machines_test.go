package server_test

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// remove takes the sandbox out of the list without deleting it.
func (h *sandboxHub) remove() {
	h.t.Helper()
	if _, err := h.cli.HostRemove(h.ctx, protocol.HostRemoveParams{ID: h.hostID}); err != nil {
		h.t.Fatalf("host.remove: %v", err)
	}
	if n := h.adapter.deleteCalls.Load(); n != 0 {
		h.t.Fatal("removing the sandbox from the list deleted it")
	}
}

// addAgain does what the app does with a sandbox of the account that is not
// connected: it starts it, which also connects it.
func (h *sandboxHub) addAgain() {
	h.t.Helper()
	if _, err := h.cli.SandboxStart(h.ctx, protocol.SandboxActionParams{ProviderID: h.adapter.providerID, SandboxID: h.sbID}); err != nil {
		h.t.Fatalf("sandbox.start: %v", err)
	}
	if _, err := h.cli.HostConnect(h.ctx, h.hostID); err != nil { // Only a bootstrapped one connects by itself.
		h.t.Fatalf("host.connect: %v", err)
	}
}

// wantMachine checks how the list says that only chats are left of the sandbox:
// "deleted", "removed", or "" when it is an ordinary one.
func (h *sandboxHub) wantMachine(want string, chats int) {
	h.t.Helper()
	list, err := h.cli.HostList(h.ctx, protocol.HostListParams{})
	if err != nil {
		h.t.Fatal(err)
	}
	got := ""
	for _, m := range list.Deleted {
		if m.HostID != h.hostID {
			continue
		}
		if got = "deleted"; m.Removed {
			got = "removed"
		}
		if m.Name != "blue-box" || m.Threads != chats {
			h.t.Errorf("kept machine = %+v, want blue-box with %d chats", m, chats)
		}
	}
	if got != want {
		h.t.Fatalf("the machine is %q, want %q", got, want)
	}
}

// listed counts how often a thread is in the list.
func (h *sandboxHub) listed(id string) (n int) {
	h.t.Helper()
	list, err := h.cli.ThreadList(h.ctx, protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, th := range list.Threads {
		if th.ID == id {
			n++
		}
	}
	return n
}

func TestRemovedSandboxKeepsItsChatsUntilItIsBack(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderDocker} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, providerID, false)
			long, gone := h.thread("Long", 3), h.thread("Gone", 2)
			if _, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: long.ID}); err != nil {
				t.Fatal(err)
			}
			h.say(long.ID, 3, 450) // More than one page, which the hub has not seen.

			h.remove()
			h.wantMachine("removed", 2)
			h.wantKept(long.ID, 450)
			h.wantKept(gone.ID, 2)
			_, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: long.ID, Text: "hello?"})
			if err == nil || strings.Contains(err.Error(), "deleted") || !strings.Contains(err.Error(), "was removed") || !strings.Contains(err.Error(), "not sent") {
				t.Errorf("message.send = %v, want it to say that the machine was removed", err)
			}

			h.restart()
			h.wantMachine("removed", 2)
			h.wantKept(long.ID, 450)

			// The account still has it, so its record comes back before the hub is
			// connected to it.
			if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{ProviderID: providerID, Refresh: true}); err != nil {
				t.Fatal(err)
			}
			h.wantMachine("removed", 2)
			h.wantKept(long.ID, 450)

			// Meanwhile there is more in one chat, another is new, and one is gone.
			h.say(long.ID, 450, 700)
			fresh, err := h.peer.Store().CreateThread(h.ctx, protocol.ThreadCreateParams{Title: "Fresh", WorktreeMode: "scratch"})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.peer.Store().DeleteThread(h.ctx, gone.ID); err != nil {
				t.Fatal(err)
			}

			h.addAgain()
			h.wantMachine("", 0)
			for id, want := range map[string]int{long.ID: 1, fresh.ID: 1, gone.ID: 0} {
				if n := h.listed(id); n != want {
					t.Errorf("thread %s is listed %d times, want %d", id, n, want)
				}
			}
			h.wantKept(long.ID, 700)
			// The hub's own copies follow, for search and for when it is away.
			eventually(t, 30*time.Second, func() bool {
				found, err := h.cli.SearchGlobal(h.ctx, protocol.SearchGlobalParams{Query: "Gone"})
				_, kept, kerr := h.hub.Store().GetRemoteThreadReplica(h.ctx, gone.ID)
				return err == nil && kerr == nil && len(found.Threads) == 0 && !kept
			}, "a chat that was deleted on the sandbox is still found")
			// Live again: a change reaches the sandbox.
			if _, err := h.cli.ThreadArchive(h.ctx, protocol.ThreadToggleParams{ID: long.ID, Value: true}); err != nil {
				t.Fatal(err)
			}
			if th, err := h.peer.Store().GetThread(h.ctx, long.ID); err != nil || !th.Archived {
				t.Errorf("the thread on the sandbox = %+v, %v; want it archived", th, err)
			}

			// The copy is live too, so it can be kept a second time.
			h.remove()
			h.wantMachine("removed", 2)
			h.wantKept(long.ID, 700)
			h.wantGone(gone.ID)
			h.addAgain()
			h.restart()
			h.wantMachine("", 0)
		})
	}
}

func TestDeletingARemovedSandbox(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"in Nova", "by its provider", "by its provider once it is listed", "by its provider, which still lists it"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderDocker, false)
			th := h.thread("Chat", 5)
			h.remove()
			if name != "in Nova" {
				if name == "by its provider once it is listed" {
					if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
						t.Fatal(err)
					}
				}
				if name == "by its provider, which still lists it" {
					h.adapter.mu.Lock()
					sb := h.adapter.sandboxes[h.sbID]
					sb.State = sandbox.StateDeleted
					h.adapter.sandboxes[h.sbID] = sb
					h.adapter.mu.Unlock()
				} else {
					h.adapter.vanish(h.sbID)
				}
				if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
					t.Fatal(err)
				}
			} else if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm", "allowHistoryLoss"); err != nil {
				t.Fatal(err)
			}
			h.wantMachine("deleted", 1)
			h.wantKept(th.ID, 5)
			h.restart()
			h.wantMachine("deleted", 1)
			h.wantKept(th.ID, 5)
		})
	}
}

// Removing the copies of a removed sandbox leaves the originals alone.
func TestForgetRemovedSandbox(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{true, false} {
		name := "one chat"
		if all {
			name = "all"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
			th := h.thread("Chat", 3)
			h.remove()
			if all {
				if _, err := h.cli.SandboxList(h.ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.cli.HostForgetDeleted(h.ctx, h.hostID); err != nil {
					t.Fatal(err)
				}
				if _, err := h.hub.Store().GetSandbox(h.ctx, h.sbID); err != nil {
					t.Errorf("the sandbox itself is no longer listed: %v", err)
				}
			} else if err := h.delete(protocol.MethodThreadDelete, th.ID); err != nil {
				t.Fatal(err)
			}
			h.wantGone(th.ID)
			h.wantMachine("", 0)
			if n := h.adapter.deleteCalls.Load(); n != 0 {
				t.Fatal("the sandbox was deleted with the copies of its chats")
			}

			h.addAgain()
			if n := h.listed(th.ID); n != 1 {
				t.Fatalf("the thread is listed %d times, want once", n)
			}
			h.remove() // It is copied again.
			h.wantMachine("removed", 1)
			h.wantKept(th.ID, 3)
		})
	}
}

func TestRemovedSandboxWithoutChatsIsForgotten(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	h.remove()
	h.wantMachine("", 0)
}

// Removing an ordinary computer still drops the hub's copies.
func TestRemovedComputerIsForgotten(t *testing.T) {
	t.Parallel()
	peer, hub := startTestServer(t), startTestServer(t)
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := cli.HostAdd(t.Context(), protocol.HostAddParams{
		Name: "studio", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect,
		HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(t.Context(), host.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: host.ID, Title: "Chat", WorktreeMode: "scratch"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{}); err != nil {
		t.Fatal(err)
	}
	if kept, err := hub.Store().ListRemoteThreadReplicas(t.Context(), host.ID); err != nil || len(kept) != 1 {
		t.Fatalf("copies before = %+v, %v", kept, err)
	}
	if _, err := cli.HostRemove(t.Context(), protocol.HostRemoveParams{ID: host.ID}); err != nil {
		t.Fatal(err)
	}
	if kept, err := hub.Store().ListRemoteThreadReplicas(t.Context(), host.ID); err != nil || len(kept) != 0 {
		t.Errorf("copies after = %+v, %v; want none", kept, err)
	}
	if list, err := cli.HostList(t.Context(), protocol.HostListParams{}); err != nil || len(list.Deleted) != 0 {
		t.Errorf("host.list = %+v, %v", list, err)
	}
}

func TestVisualsOfARemovedSandbox(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Chat", 1)
	waitVisualCopy(t, h.ctx, h.hub, publishVisual(t, h.ctx, h.peer, th.ID, "vis_kept", protocol.VisualKindImage, testImage(t)))
	want := func(n int) {
		t.Helper()
		if list, err := h.cli.VisualList(h.ctx, protocol.VisualListParams{ThreadID: th.ID}); err != nil || len(list.Visuals) != n {
			t.Fatalf("visuals = %+v, %v; want %d", list, err, n)
		}
	}
	h.remove()
	want(1)
	publishVisual(t, h.ctx, h.peer, th.ID, "vis_later", protocol.VisualKindImage, testImage(t))
	h.addAgain()
	want(2)
}

// Crew on a removed sandbox stay with their Captain and report again later.
func TestRemovedCrewSandboxComesBack(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	crew := f.spawn(t, crewParams("Painter"))
	if _, err := f.app.HostRemove(t.Context(), protocol.HostRemoveParams{ID: crew.HostID}); err != nil {
		t.Fatal(err)
	}
	before := f.places(t, f.captain.ID)
	if len(before) != 1 {
		t.Fatalf("crew after the removal = %v", before)
	}
	// Removing the copies doesn't take them from their Captain either.
	if _, err := f.app.ThreadDelete(t.Context(), crew.ID); err != nil {
		t.Fatal(err)
	}
	link, err := f.hub.Store().CrewLink(t.Context(), crew.ID)
	if err != nil || link.CaptainID != f.captain.ID {
		t.Fatalf("crew link = %+v, %v", link, err)
	}
	sbID := strings.TrimPrefix(crew.HostID, "sbx_boat_")
	if _, err := f.app.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: sbID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(t.Context(), crew.HostID); err != nil {
		t.Fatal(err)
	}
	if got := f.places(t, f.captain.ID); got["Painter"] != "VM painter, its own" {
		t.Fatalf("crew once it is back = %v", got)
	}
	forgeReport(t, f.vms[0], crew.ID, f.captain.ID)
	f.waitTold(t, "Do as I say")
}

// Starting a sandbox that has to be set up again is enough to bring it back.
func TestStartingARemovedSandboxBringsItBack(t *testing.T) {
	t.Parallel()
	h := startHubWithVM(t, vmProviders{"mock": {TextChunks: []string{"Hello."}}})
	th, err := h.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: h.hostID, Title: "Chat", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.cli.HostRemove(t.Context(), protocol.HostRemoveParams{ID: h.hostID}); err != nil {
		t.Fatal(err)
	}
	if list, err := h.cli.HostList(t.Context(), protocol.HostListParams{}); err != nil || len(list.Deleted) != 1 || !list.Deleted[0].Removed {
		t.Fatalf("host.list = %+v, %v", list, err)
	}
	if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: h.sandbox}); err != nil {
		t.Fatal(err)
	}
	if list, err := h.cli.HostList(t.Context(), protocol.HostListParams{}); err != nil || len(list.Deleted) != 0 {
		t.Fatalf("host.list = %+v, %v; want it back", list, err)
	}
	if _, err := h.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "hi"}); err != nil {
		t.Fatalf("send to the thread once it is back: %v", err)
	}
	eventually(t, vmPatience, func() bool {
		got, err := h.vm.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: th.ID})
		return err == nil && len(got.Messages) >= 2
	}, "the message never reached the sandbox")
}
