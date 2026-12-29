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

func TestThreadsOfARemovedMachineAreMarked(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "kept", HostID: "h"}}
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "h", Name: "blue-box", Removed: true}}
	// The account still has it, so it can be back in the list.
	st.Hosts = []protocol.Host{{ID: "h", Name: "blue-box", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "running"}}}

	status := st.ThreadSandboxStatus("kept")
	if status.Label != "Machine removed" || status.IsDeleted() || !status.DeferReads || !strings.Contains(status.Detail, "blue-box") || strings.Contains(status.Detail, "no longer exists") {
		t.Errorf("status = %+v", status)
	}
	if st.MachineGone("h") {
		t.Error("a removed machine counts as gone")
	}
	st.ForgetDeletedMachine("h")
	if _, listed := st.HostByID("h"); !listed || len(st.Threads) != 0 || len(st.DeletedMachines) != 0 {
		t.Errorf("after its history was removed: %+v %+v %+v", st.Hosts, st.Threads, st.DeletedMachines)
	}

	// It can be deleted later.
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "h", Name: "blue-box", Removed: true}}
	st.MachineDeleted("h", "blue-box")
	if got := st.HostPlace("h").Label; got != "Machine deleted" || len(st.DeletedMachines) != 1 {
		t.Errorf("label = %q, machines = %+v", got, st.DeletedMachines)
	}
}
