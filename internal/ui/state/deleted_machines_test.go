package state

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// deletingBackend answers deletes the way a hub does: it refuses to destroy a
// sandbox until the call says so.
type deletingBackend struct {
	BaseBackend
	preview    protocol.SandboxDeletePreview
	previewErr error
	threads    []protocol.ThreadDeleteParams
	sandboxes  []protocol.SandboxDeleteParams
	removed    []protocol.HostRemoveParams
}

func (b *deletingBackend) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	b.threads = append(b.threads, p)
	if !p.DeleteSandbox || (b.preview.MayLoseMessages() && !p.AllowHistoryLoss) {
		return protocol.NewSandboxDeleteNeedsConfirm("Nothing was deleted.", "Confirm.", b.preview)
	}
	return nil
}

func (b *deletingBackend) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodSandboxDeletePreview:
		*result.(*protocol.SandboxDeletePreview) = b.preview
		return b.previewErr
	case protocol.MethodSandboxDelete:
		b.sandboxes = append(b.sandboxes, params.(protocol.SandboxDeleteParams))
		return nil
	case protocol.MethodHostRemove:
		b.removed = append(b.removed, params.(protocol.HostRemoveParams))
		return nil
	}
	return errors.New("unexpected " + method)
}

func runNow(_ time.Duration, work func(context.Context) error, done func(error)) {
	done(work(context.Background()))
}

func confirm(t *testing.T, st *AppState) string {
	t.Helper()
	m := st.Modal
	if m == nil || m.OnConfirm == nil {
		t.Fatal("the user was not asked")
	}
	st.Modal = nil
	m.OnConfirm()
	return m.Title + "\n" + m.Body
}

func TestDeleteThreadAsksBeforeItsSandboxGoes(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{Name: "blue-box", Copy: protocol.SandboxCopyFailed, CopyError: "no route", KeptThreads: 2, UncopiedThreads: 1}}
	st := NewAppState(be)
	done := 0
	st.DeleteThread(runNow, "t", func(err error) {
		if err != nil {
			t.Error(err)
		}
		done++
	})
	if done != 0 || len(be.threads) != 1 || be.threads[0].DeleteSandbox {
		t.Fatalf("before the answer: done %d, calls %+v", done, be.threads)
	}
	asked := confirm(t, st)
	for _, want := range []string{"blue-box", "files, uncommitted and unpushed work", "issues, memories, automations and Drive files", "2 chats stay in Nova", "all messages of 1 chat (no route)"} {
		if !strings.Contains(asked, want) {
			t.Errorf("%q does not mention %q", asked, want)
		}
	}
	want := protocol.ThreadDeleteParams{ID: "t", DeleteSandbox: true, AllowHistoryLoss: true}
	if done != 1 || len(be.threads) != 2 || be.threads[1] != want {
		t.Fatalf("after the answer: done %d, calls %+v", done, be.threads)
	}
}

func TestDeleteSandboxSaysWhatIsLost(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{Name: "blue-box", Copy: protocol.SandboxCopyCurrent, KeptThreads: 1}}
	st := NewAppState(be)
	sb := protocol.SandboxInstance{ID: "sb", HostID: "h"}
	st.DeleteSandbox(runNow, sb, "blue-box", func(err error) {
		if err != nil {
			t.Error(err)
		}
	})
	if asked := confirm(t, st); !strings.Contains(asked, "1 chat stays in Nova") || strings.Contains(asked, "could not") {
		t.Errorf("asked %q", asked)
	}
	if len(be.sandboxes) != 1 || be.sandboxes[0].AllowHistoryLoss {
		t.Fatalf("calls %+v", be.sandboxes)
	}

	// An older hub drops the chats, so nothing may claim that they stay.
	be.previewErr = protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)
	st.DeleteSandbox(runNow, sb, "blue-box", func(error) {})
	if asked := confirm(t, st); !strings.Contains(asked, "its chats") || strings.Contains(asked, "stay") {
		t.Errorf("asked %q", asked)
	}
}

func TestSandboxOfAnotherLoginIsOnlyRemovedFromNova(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{Name: "blue-box", Copy: protocol.SandboxCopyFailed, KeptThreads: 2, ShortenedThreads: 1, OnlyRemove: true}}
	st := NewAppState(be)
	sb := protocol.SandboxInstance{ID: "sb", HostID: "h"}
	for madeWith, want := range map[string]string{"": "already gone there", "ann": "sign in as ann first"} {
		be.preview.MadeWith, be.removed = madeWith, nil
		st.DeleteSandbox(runNow, sb, "blue-box", func(err error) {
			if err != nil {
				t.Error(err)
			}
		})
		if len(be.removed) != 0 {
			t.Fatal("removed it without asking")
		}
		asked := confirm(t, st)
		for _, w := range []string{`Remove "blue-box" from Nova?`, "isn't signed in to the account", want, "Nothing is deleted at boat.dev", "keeps running and may cost money", "2 chats stay in Nova", "no copy of", "Of 1 chat, only the newest messages are kept", "Files, images and issue changes that are only on the machine stay there"} {
			if !strings.Contains(asked, w) {
				t.Errorf("%q does not mention %q", asked, w)
			}
		}
		if len(be.sandboxes) != 0 || len(be.removed) != 1 || be.removed[0] != (protocol.HostRemoveParams{ID: "h", KeepChats: true}) {
			t.Errorf("deleted %+v, removed %+v", be.sandboxes, be.removed)
		}
	}
}

func TestThreadsOfADeletedMachineAreMarked(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "kept", HostID: "h"}, {ID: "local"}}
	st.Hosts = []protocol.Host{{ID: "h", Name: "blue-box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker}}}
	st.MachineDeleted("h", "blue-box")
	if place := st.HostPlace("h"); place.Icon != "shippingbox" || place.Description() != "Machine deleted · blue-box" {
		t.Errorf("place = %+v", place)
	}

	status := st.ThreadSandboxStatus("kept")
	if !status.IsDeleted() || status.CanWake || status.CanConnect || !strings.Contains(status.Detail, "blue-box") {
		t.Errorf("status = %+v", status)
	}
	if name := st.HostDisplayName("h"); name != "blue-box" {
		t.Errorf("name = %q", name)
	}
	for _, id := range []string{"kept", "local"} {
		st.ActiveReplyActions[id] = []protocol.ReplyAction{
			{ID: "a", ThreadID: id, Label: "Try it", State: protocol.ReplyActionStateReady},
			{ID: "b", ThreadID: id, Label: "Open it", State: protocol.ReplyActionStateStarted, StartedThreadID: "other"},
		}
	}
	if got := st.UnattachedReplyActionsFor("kept"); len(got) != 1 || got[0].ID != "b" {
		t.Errorf("buttons in a kept chat = %+v, want only the one that opens a thread", got)
	}
	if got := st.UnattachedReplyActionsFor("local"); len(got) != 2 {
		t.Errorf("buttons in another chat = %+v", got)
	}
	if got := st.ThreadSandboxStatus("local"); got.Label != "" {
		t.Errorf("local thread status = %+v", got)
	}
	st.ForgetDeletedMachine("h")
	if slices.ContainsFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == "kept" }) || len(st.DeletedMachines) != 0 {
		t.Errorf("left: %+v %+v", st.Threads, st.DeletedMachines)
	}
}

func TestSandboxThatIsGoneIsOnlyRemovedFromNova(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{Name: "blue-box", Copy: protocol.SandboxCopyGone, KeptThreads: 2, OnlyRemove: true}}
	st := NewAppState(be)
	st.DeleteSandbox(runNow, protocol.SandboxInstance{ID: "sb", HostID: "h"}, "blue-box", func(error) {})
	asked := confirm(t, st)
	if !strings.Contains(asked, "no longer exists") || !strings.Contains(asked, "2 chats stay in Nova") || strings.Contains(asked, "cost") || strings.Contains(asked, "sign") {
		t.Errorf("asked %q", asked)
	}
	if len(be.sandboxes) != 0 || len(be.removed) != 1 {
		t.Errorf("deleted %+v, removed %+v", be.sandboxes, be.removed)
	}
}

func TestLoadMachinesLeavesOutWhatWentMeanwhile(t *testing.T) {
	st := NewAppState(nil)
	hosts := protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}, {ID: "h"}}}
	sandboxes := protocol.SandboxListResult{Sandboxes: []protocol.SandboxInstance{{ID: "sb", HostID: "h"}, {ID: "stays"}}}
	st.LoadMachines()(&hosts, &sandboxes)

	older := st.LoadMachines()
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableHosts, Op: protocol.HintDelete, EntityID: "h"})
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableSandboxes, Op: protocol.HintDelete, EntityID: "sb"})
	older(&hosts, &sandboxes)
	if len(st.Hosts) != 1 || st.Hosts[0].ID != "local" || len(st.Sandboxes) != 1 || st.Sandboxes[0].ID != "stays" {
		t.Errorf("after an older answer: hosts %+v, sandboxes %+v", st.Hosts, st.Sandboxes)
	}

	st.LoadMachines()(nil, nil)
	if len(st.Hosts) != 1 || len(st.Sandboxes) != 1 {
		t.Error("a failed load cleared the lists")
	}
	st.LoadMachines()(&hosts, &sandboxes) // One with the same ID can come back.
	if len(st.Hosts) != 2 || len(st.Sandboxes) != 2 {
		t.Errorf("after a newer answer: hosts %+v, sandboxes %+v", st.Hosts, st.Sandboxes)
	}
}
