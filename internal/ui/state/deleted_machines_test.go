package state

import (
	"context"
	"errors"
	"reflect"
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
	if b.preview.OnlyRemove && slices.Contains(p.RemoveSandboxes, b.preview.SandboxID) {
		return nil
	}
	if yes, _ := p.AgreesTo(b.preview); !yes {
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
		p := params.(protocol.SandboxDeleteParams)
		b.sandboxes = append(b.sandboxes, p)
		if p.Agreed != "" && !b.preview.CoveredBy(p.Agreed) {
			return protocol.NewSandboxDeleteNeedsConfirm("Nothing was deleted.", "", b.preview)
		}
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
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyFailed, CopyError: "no route", KeptThreads: 2, UncopiedThreads: 1}}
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
	want := protocol.ThreadDeleteParams{ID: "t", Agreed: []string{be.preview.AgreeID()}}
	if done != 1 || len(be.threads) != 2 || !reflect.DeepEqual(be.threads[1], want) {
		t.Fatalf("after the answer: done %d, calls %+v", done, be.threads)
	}
}

func TestOlderHubCannotTurnALimitedAnswerIntoABlanketDelete(t *testing.T) {
	box := protocol.SandboxDeletePreview{SandboxID: "sb", Copy: protocol.SandboxCopyCurrent}
	refusal := protocol.NewSandboxDeleteNeedsConfirm("Nothing was deleted.", "", box)
	be := &lossyHub{refusals: []error{refusal, refusal}}
	st := NewAppState(be)
	st.DeleteThread(runNow, "t", func(error) { t.Error("the hub refused the deletion") })
	confirm(t, st)
	if len(be.threads) != 2 || st.Modal != nil {
		t.Fatalf("the same confirmation was requested again: %+v", st.Modal)
	}
	// An older hub recognizes these two means of confirming deletion.
	if got := be.threads[1]; got.DeleteSandbox || slices.Contains(got.Agreed, "sandbox-delete:sb") {
		t.Fatalf("a hub that ignores the limit could delete the sandbox: %+v", got)
	}
}

func TestDeleteSandboxSaysWhatIsLost(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyCurrent, KeptThreads: 1}}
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
	if len(be.sandboxes) != 1 || be.sandboxes[0].Confirm || be.sandboxes[0].Agreed != be.preview.AgreeID() {
		t.Fatalf("calls %+v", be.sandboxes)
	}

	// An older hub drops the chats, so nothing may claim that they stay.
	be.previewErr = protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false)
	st.DeleteSandbox(runNow, sb, "blue-box", func(error) {})
	if asked := confirm(t, st); !strings.Contains(asked, "its chats") || !strings.Contains(asked, "still working") || strings.Contains(asked, "stay") {
		t.Errorf("asked %q", asked)
	}
}

func TestDeleteSandboxAsksAgainOnlyForTheNewRisk(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Copy: protocol.SandboxCopyCurrent}}
	st := NewAppState(be)
	done := false
	st.DeleteSandbox(runNow, protocol.SandboxInstance{ID: "sb"}, "Box", func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	})
	be.preview.WorkingThreads = 1
	confirm(t, st)
	if done || len(be.sandboxes) != 1 || be.sandboxes[0].Confirm {
		t.Fatalf("the first answer was enough: %+v", be.sandboxes)
	}
	be.preview.WorkingThreads, be.preview.WorkingUnknown = 0, true
	if asked := confirm(t, st); !strings.Contains(asked, "1 chat is still working and will be stopped") {
		t.Error(asked)
	}
	if done || len(be.sandboxes) != 2 || be.sandboxes[1].AllowHistoryLoss {
		t.Fatalf("the second answer covered more than stopping one chat: %+v", be.sandboxes)
	}
	if asked := confirm(t, st); !strings.Contains(asked, "can't tell") || !strings.Contains(asked, "stopped") {
		t.Error(asked)
	}
	if !done || len(be.sandboxes) != 3 || be.sandboxes[2].Agreed != be.preview.AgreeID() {
		t.Fatalf("calls %+v", be.sandboxes)
	}
}

func TestSandboxOfAnotherLoginIsOnlyRemovedFromNova(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyFailed, KeptThreads: 2, ShortenedThreads: 1, OnlyRemove: true}}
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
		for _, w := range []string{`Remove "blue-box" from Nova?`, "isn't signed in to the account", want, "The machine isn't deleted at boat.dev", "keeps running and may cost money", "2 chats stay in Nova", "no copy of", "Of 1 chat, only the newest messages are kept", "Files, images and issue changes that are only on the machine stay there"} {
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

// A Captain that another client made a thread while the question about its
// sandbox was open is not deleted.
func TestDeleteCaptainChecksAgainAfterTheSandboxQuestion(t *testing.T) {
	for _, demoted := range []bool{false, true} {
		be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box"}}
		st := NewAppState(be)
		st.UpsertThread(protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain})
		st.DeleteCaptain(runNow, "cap", "Cap", nil)
		if demoted {
			st.UpdateThreadCopies("cap", func(th *protocol.Thread) { th.Kind = protocol.ThreadKindThread })
		}
		st.Modal.OnConfirm()
		if got := len(be.threads) == 2; got == demoted {
			t.Fatalf("demoted %v: calls %+v", demoted, be.threads)
		}
	}
}

func TestSandboxThatIsGoneIsOnlyRemovedFromNova(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyGone, KeptThreads: 2, OnlyRemove: true}}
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

// The last thread on a sandbox of another login: the user learns that Nova
// can't delete that one, and agrees to its removal, not to a deletion (CAP-151).
func TestDeleteThreadOnASandboxOfAnotherLogin(t *testing.T) {
	be := &deletingBackend{preview: protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyFailed, KeptThreads: 2, OnlyRemove: true, MadeWith: "ann"}}
	st := NewAppState(be)
	done := 0
	st.DeleteThread(runNow, "t", func(err error) {
		if err != nil {
			t.Error(err)
		}
		done++
	})
	if label := st.Modal.ConfirmLabel; label != "Remove from Nova Too" {
		t.Errorf("the button says %q", label)
	}
	asked := confirm(t, st)
	for _, want := range []string{`Also remove "blue-box" from Nova?`, "removed from Nova with this thread", "chats that go are deleted on the machine too, if Nova can reach it", "sign in as ann first", "may cost money", "2 chats stay in Nova"} {
		if !strings.Contains(asked, want) {
			t.Errorf("%q does not mention %q", asked, want)
		}
	}
	if strings.Contains(asked, "is lost") {
		t.Errorf("%q says that something is lost", asked)
	}
	want := []protocol.ThreadDeleteParams{{ID: "t"}, {ID: "t", RemoveSandboxes: []string{"sb"}, Agreed: []string{"sandbox-remove:sb"}}}
	if done != 1 || !reflect.DeepEqual(be.threads, want) {
		t.Errorf("done %d, calls %+v", done, be.threads)
	}
}

func TestConfirmSandboxesThatGoInDifferentWays(t *testing.T) {
	lost := protocol.SandboxDeletePreview{SandboxID: "red", Name: "red-box", Copy: protocol.SandboxCopyFailed}
	other := protocol.SandboxDeletePreview{SandboxID: "sb", Name: "blue-box", Copy: protocol.SandboxCopyFailed, OnlyRemove: true}
	for _, c := range []struct {
		ask   []protocol.SandboxDeletePreview
		title string
		how   protocol.ThreadDeleteParams
	}{
		{[]protocol.SandboxDeletePreview{lost, lost}, "Also delete 2 sandboxes?", protocol.ThreadDeleteParams{Agreed: []string{lost.AgreeID()}}},
		{[]protocol.SandboxDeletePreview{other, other}, "Also remove 2 sandboxes from Nova?", protocol.ThreadDeleteParams{RemoveSandboxes: []string{"sb", "sb"}, Agreed: []string{"sandbox-remove:sb"}}},
		{[]protocol.SandboxDeletePreview{other, lost}, "Also delete or remove 2 sandboxes?", protocol.ThreadDeleteParams{RemoveSandboxes: []string{"sb"}, Agreed: []string{"sandbox-remove:sb", lost.AgreeID()}}},
	} {
		st := NewAppState(nil)
		var got protocol.ThreadDeleteParams
		st.ConfirmSandboxDeletes("these threads", c.ask, func(how protocol.ThreadDeleteParams) { got = how })
		if asked := confirm(t, st); !strings.HasPrefix(asked, c.title+"\n") || !reflect.DeepEqual(got, c.how) {
			t.Errorf("asked %q, agreed to %+v, want %q and %+v", asked, got, c.title, c.how)
		}
	}
}
