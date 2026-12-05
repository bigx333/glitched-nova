package state_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type renameBackend struct {
	state.BaseBackend
	fail  error
	calls []protocol.ThreadUpdateParams
}

func (b *renameBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.calls = append(b.calls, p)
	if b.fail != nil {
		return protocol.Thread{}, b.fail
	}
	return protocol.Thread{ID: p.ID, Title: *p.Title, TitleCustom: true}, nil
}

func renameState(be state.Backend) *state.AppState {
	st := state.NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Old Captain"})
	st.NewTab(state.Route{Kind: state.RouteThread, ID: "cap-1"})
	return st
}

func titlesOf(t *testing.T, st *state.AppState, id string) (thread, captain, tab string) {
	t.Helper()
	for _, th := range st.Threads {
		if th.ID == id {
			thread = th.Title
		}
	}
	for _, th := range st.Captains {
		if th.ID == id {
			captain = th.Title
		}
	}
	for _, tb := range st.Tabs {
		if tb.Route.Kind == state.RouteThread && tb.Route.ID == id {
			tab = tb.Title
		}
	}
	return
}

func TestNormalizeThreadTitle(t *testing.T) {
	long := strings.Repeat("é", state.MaxThreadTitleLen+10)
	for in, want := range map[string]string{
		"  Release  Captain \n": "Release Captain",
		"a\nb\tc":               "a b c",
		"   ":                   "",
		long:                    strings.Repeat("é", state.MaxThreadTitleLen),
	} {
		if got := state.NormalizeThreadTitle(in); got != want {
			t.Errorf("NormalizeThreadTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenameThreadSendsCustomTitleAndUpdatesEveryCopy(t *testing.T) {
	be := &renameBackend{}
	st := renameState(be)
	if !st.RenameThread("cap-1", "  Release Captain  ") {
		t.Fatal("expected rename to be sent")
	}
	if len(be.calls) != 1 {
		t.Fatalf("expected 1 thread.update, got %d", len(be.calls))
	}
	p := be.calls[0]
	if p.ID != "cap-1" || p.Title == nil || *p.Title != "Release Captain" || p.TitleCustom == nil || !*p.TitleCustom {
		t.Fatalf("unexpected thread.update params: %+v", p)
	}
	if th, cp, tab := titlesOf(t, st, "cap-1"); th != "Release Captain" || cp != "Release Captain" || tab != "Release Captain" {
		t.Fatalf("expected new title everywhere, got thread=%q captain=%q tab=%q", th, cp, tab)
	}
	if th, _ := st.FindThread("cap-1"); !th.TitleCustom {
		t.Fatal("expected TitleCustom set locally")
	}
	if len(st.Toasts) != 0 {
		t.Fatalf("unexpected toasts: %+v", st.Toasts)
	}
}

func TestRenameThreadIgnoresEmptyAndUnchanged(t *testing.T) {
	be := &renameBackend{}
	st := renameState(be)
	for _, in := range []string{"", "   \n ", "Old Captain", " Old Captain "} {
		if st.RenameThread("cap-1", in) {
			t.Errorf("RenameThread(%q) should be a no-op", in)
		}
	}
	if st.RenameThread("missing", "X") {
		t.Error("RenameThread on unknown thread should be a no-op")
	}
	if len(be.calls) != 0 {
		t.Fatalf("expected no thread.update, got %+v", be.calls)
	}
}

func TestRenameThreadFailureRollsBackAndToasts(t *testing.T) {
	be := &renameBackend{fail: errors.New("hub offline")}
	st := renameState(be)
	st.RenameThread("cap-1", "Release Captain")
	if th, cp, tab := titlesOf(t, st, "cap-1"); th != "Old Captain" || cp != "Old Captain" || tab != "Old Captain" {
		t.Fatalf("expected rollback everywhere, got thread=%q captain=%q tab=%q", th, cp, tab)
	}
	if th, _ := st.FindThread("cap-1"); th.TitleCustom {
		t.Fatal("expected TitleCustom rolled back")
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError || st.Toasts[0].Title != "Couldn't rename Captain" || st.Toasts[0].Body != "hub offline" {
		t.Fatalf("expected error toast, got %+v", st.Toasts)
	}
}

func TestThreadRenameSessionBeginCancelCommit(t *testing.T) {
	be := &renameBackend{}
	st := renameState(be)

	st.BeginThreadRename("cap-1", state.RenameSurfaceSidebar)
	if !st.Rename.Editing("cap-1", state.RenameSurfaceSidebar) || st.Rename.Editing("cap-1", state.RenameSurfaceHeader) {
		t.Fatalf("expected sidebar rename open only, got %+v", st.Rename)
	}
	if st.Rename.Draft != "Old Captain" {
		t.Fatalf("expected draft prefilled, got %q", st.Rename.Draft)
	}

	st.Rename.Draft = "Discarded"
	st.CancelThreadRename()
	if st.Rename.ThreadID != "" || len(be.calls) != 0 {
		t.Fatalf("cancel must close without saving, rename=%+v calls=%d", st.Rename, len(be.calls))
	}

	st.BeginThreadRename("cap-1", state.RenameSurfaceHeader)
	st.Rename.Draft = "   "
	st.CommitThreadRename()
	if st.Rename.ThreadID != "" || len(be.calls) != 0 {
		t.Fatalf("empty commit must cancel, rename=%+v calls=%d", st.Rename, len(be.calls))
	}

	st.BeginThreadRename("cap-1", state.RenameSurfaceHeader)
	st.Rename.Draft = "Shipped Captain"
	st.CommitThreadRename()
	if st.Rename.ThreadID != "" || len(be.calls) != 1 || *be.calls[0].Title != "Shipped Captain" {
		t.Fatalf("commit must close and save, rename=%+v calls=%+v", st.Rename, be.calls)
	}

	st.UpsertThread(protocol.Thread{ID: "pending-x", Kind: protocol.ThreadKindCaptain, Title: "Launching"})
	st.BeginThreadRename("pending-x", state.RenameSurfaceSidebar)
	st.BeginThreadRename("missing", state.RenameSurfaceSidebar)
	if st.Rename.ThreadID != "" {
		t.Fatalf("pending or unknown thread must not open rename, got %+v", st.Rename)
	}
}
