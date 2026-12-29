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

func TestNormalizeThreadTitleNeverSplitsGraphemes(t *testing.T) {
	thumbs := "👍🏽" // 4 UTF-16 units: base + skin-tone modifier
	acute := "é"
	family := "👨‍👩‍👧" // 8 UTF-16 units joined by ZWJ
	for _, tc := range []struct{ in, want string }{
		{"a" + strings.Repeat(thumbs, 20), "a" + strings.Repeat(thumbs, 19)},
		{"x" + strings.Repeat(acute, 40), "x" + strings.Repeat(acute, 39)},
		{"ab" + strings.Repeat(family, 10), "ab" + strings.Repeat(family, 9)},
		{strings.Repeat(family, 10), strings.Repeat(family, 10)},
	} {
		if got := state.NormalizeThreadTitle(tc.in); got != tc.want {
			t.Errorf("NormalizeThreadTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCommitUntouchedDraftCancels(t *testing.T) {
	// Repro A: another client renames while the field is open; an untouched
	// commit must not revert it.
	be := &renameBackend{}
	st := renameState(be)
	st.BeginThreadRename("cap-1", state.RenameSurfaceSidebar)
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Renamed Elsewhere", TitleCustom: true})
	st.CommitThreadRename()
	if len(be.calls) != 0 || st.Rename.ThreadID != "" {
		t.Fatalf("untouched commit must cancel, calls=%+v rename=%+v", be.calls, st.Rename)
	}
	if th, _ := st.FindThread("cap-1"); th.Title != "Renamed Elsewhere" {
		t.Fatalf("other client's rename reverted to %q", th.Title)
	}

	// Repro B: a title longer than the cap must not be truncated by Enter.
	long := strings.Repeat("L", 112)
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: long})
	st.BeginThreadRename("cap-1", state.RenameSurfaceHeader)
	st.CommitThreadRename()
	if th, _ := st.FindThread("cap-1"); len(be.calls) != 0 || th.Title != long {
		t.Fatalf("untouched long title must stay, calls=%+v title=%q", be.calls, th.Title)
	}
}

func TestCancelThreadRenameForOnlyCancelsThatField(t *testing.T) {
	st := renameState(&renameBackend{})
	st.BeginThreadRename("cap-1", state.RenameSurfaceHeader)
	st.CancelThreadRenameFor("cap-1", state.RenameSurfaceSidebar)
	st.CancelThreadRenameFor("other", state.RenameSurfaceHeader)
	if !st.Rename.Editing("cap-1", state.RenameSurfaceHeader) {
		t.Fatalf("a different field's cancel must not close this one, got %+v", st.Rename)
	}
	st.CancelThreadRenameFor("cap-1", state.RenameSurfaceHeader)
	if st.Rename.ThreadID != "" {
		t.Fatalf("expected rename closed, got %+v", st.Rename)
	}
}

// blockingRenameBackend holds each UpdateThread until its own call is answered.
type blockingRenameBackend struct {
	state.BaseBackend
	started chan renameCall
}

type renameCall struct {
	protocol.ThreadUpdateParams
	answer chan<- error
}

func (b *blockingRenameBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	answer := make(chan error)
	b.started <- renameCall{p, answer}
	if err := <-answer; err != nil {
		return protocol.Thread{}, err
	}
	return protocol.Thread{ID: p.ID, Title: *p.Title, TitleCustom: true}, nil
}

func asyncRenameState(t *testing.T) (*state.AppState, *blockingRenameBackend, chan func()) {
	t.Helper()
	be := &blockingRenameBackend{started: make(chan renameCall, 4)}
	st := renameState(be)
	ui := make(chan func(), 4)
	st.SetAsyncDispatchForTest(func(fn func()) { ui <- fn })
	return st, be, ui
}

func title(st *state.AppState) string {
	th, _ := st.FindThread("cap-1")
	return th.Title
}

func TestRenameThreadAsyncRollbackSkipsNewerTitle(t *testing.T) {
	st, be, ui := asyncRenameState(t)
	st.RenameThread("cap-1", "Release Captain")
	call := <-be.started
	if title(st) != "Release Captain" {
		t.Fatalf("expected optimistic title while in flight, got %q", title(st))
	}
	// The hub reports a newer rename before the failure lands.
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Newer Name", TitleCustom: true})
	call.answer <- errors.New("hub offline")
	(<-ui)()
	if title(st) != "Newer Name" {
		t.Fatalf("rollback must not clobber a newer title, got %q", title(st))
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastError {
		t.Fatalf("expected error toast, got %+v", st.Toasts)
	}
}

func TestRenameThreadAsyncSuccessKeepsTitle(t *testing.T) {
	st, be, ui := asyncRenameState(t)
	st.RenameThread("cap-1", "Release Captain")
	call := <-be.started
	if *call.Title != "Release Captain" || !*call.TitleCustom {
		t.Fatalf("unexpected params %+v", call.ThreadUpdateParams)
	}
	call.answer <- nil
	(<-ui)()
	if title(st) != "Release Captain" || len(st.Toasts) != 0 {
		t.Fatalf("expected kept title and no toast, title=%q toasts=%+v", title(st), st.Toasts)
	}
}

func TestRenameThreadTwoFailuresRestoreConfirmedTitle(t *testing.T) {
	st, be, ui := asyncRenameState(t)
	st.RenameThread("cap-1", "First Try")
	first := <-be.started
	st.RenameThread("cap-1", "Second Try")
	second := <-be.started
	first.answer <- errors.New("offline")
	(<-ui)()
	if title(st) != "Second Try" {
		t.Fatalf("first failure must not clobber the second rename, got %q", title(st))
	}
	second.answer <- errors.New("offline")
	(<-ui)()
	if title(st) != "Old Captain" {
		t.Fatalf("expected last confirmed title restored, got %q", title(st))
	}
	if th, _ := st.FindThread("cap-1"); th.TitleCustom {
		t.Fatal("expected TitleCustom restored to confirmed value")
	}
}

func TestRenameThreadSuccessThenFailureRestoresConfirmed(t *testing.T) {
	st, be, ui := asyncRenameState(t)
	st.RenameThread("cap-1", "First Try")
	first := <-be.started
	st.RenameThread("cap-1", "Second Try")
	second := <-be.started
	first.answer <- nil
	(<-ui)()
	second.answer <- errors.New("offline")
	(<-ui)()
	if title(st) != "First Try" {
		t.Fatalf("expected confirmed First Try restored, got %q", title(st))
	}
}

// The hub works on renames at the same time, so their replies come in any
// order. What shows in the end is the last title it took.
func TestRenameThreadRepliesInAnyOrder(t *testing.T) {
	type reply struct {
		nr int
		ok bool
	}
	abc := []string{"A", "B", "C"}
	for name, tc := range map[string]struct {
		titles  []string
		replies []reply
		refresh string // a title the hub's thread list brings before the replies
		want    string
	}{
		"refused, then the one before it taken":     {abc[:2], []reply{{1, false}, {0, true}}, "", "A"},
		"refused, then the one before it too":       {abc[:2], []reply{{1, false}, {0, false}}, "", "Old Captain"},
		"taken, then the one before it":             {abc[:2], []reply{{1, true}, {0, true}}, "", "B"},
		"taken, then the one before it refused":     {abc[:2], []reply{{1, true}, {0, false}}, "", "B"},
		"last refused, others taken in reverse":     {abc, []reply{{2, false}, {1, true}, {0, true}}, "", "B"},
		"others taken in reverse, last refused":     {abc, []reply{{1, true}, {0, true}, {2, false}}, "", "B"},
		"same title again, first refused":           {[]string{"A", "B", "A"}, []reply{{0, false}, {1, true}, {2, true}}, "", "A"},
		"back to the old title":                     {[]string{"A", "Old Captain"}, []reply{{0, true}, {1, true}}, "", "Old Captain"},
		"old title listed, last refused":            {abc[:2], []reply{{1, false}, {0, true}}, "Old Captain", "A"},
		"other client's title listed, last refused": {abc[:2], []reply{{1, false}, {0, true}}, "Newer", "Newer"},
		"other client's undo listed, both taken":    {abc[:2], []reply{{1, true}, {0, true}}, "Old Captain", "Old Captain"},
	} {
		t.Run(name, func(t *testing.T) {
			st, be, ui := asyncRenameState(t)
			var calls []renameCall
			for _, title := range tc.titles {
				st.RenameThread("cap-1", title)
				calls = append(calls, <-be.started)
			}
			shown := tc.titles[len(tc.titles)-1]
			if tc.refresh != "" {
				shown = tc.refresh
				st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: shown})
			}
			for i, r := range tc.replies {
				if got := title(st); got != shown {
					t.Fatalf("before reply %d: title = %q, want %q", i, got, shown)
				}
				var err error
				if !r.ok {
					err = errors.New("refused")
				}
				calls[r.nr].answer <- err
				(<-ui)()
			}
			if th, captain, tab := titlesOf(t, st, "cap-1"); th != tc.want || captain != tc.want || tab != tc.want {
				t.Errorf("thread=%q captain=%q tab=%q, want %q", th, captain, tab, tc.want)
			}
		})
	}
}

func TestNormalizeThreadTitleTrimsAfterCut(t *testing.T) {
	in := strings.Repeat("a", state.MaxThreadTitleLen-1) + " bbb"
	if got, want := state.NormalizeThreadTitle(in), strings.Repeat("a", state.MaxThreadTitleLen-1); got != want {
		t.Fatalf("cut after a space must be trimmed, got %q (len %d)", got, len(got))
	}
}

func TestNormalizeThreadTitleStripsFormatOnly(t *testing.T) {
	for in, want := range map[string]string{
		"\u200b":                    "",
		"\u200b\u200d\ufeff \u2060": "",
		"\u200bRelease\u200b":       "Release",
		"👨\u200d👩\u200d👧":           "👨\u200d👩\u200d👧", // interior ZWJ kept
	} {
		if got := state.NormalizeThreadTitle(in); got != want {
			t.Errorf("NormalizeThreadTitle(%q) = %q, want %q", in, got, want)
		}
	}
	be := &renameBackend{}
	st := renameState(be)
	st.BeginThreadRename("cap-1", state.RenameSurfaceSidebar)
	st.Rename.Draft = "\u200b\u200b"
	st.CommitThreadRename()
	if len(be.calls) != 0 {
		t.Fatalf("a zero-width-only name must cancel, got %+v", be.calls)
	}
	if th, _ := st.FindThread("cap-1"); th.Title != "Old Captain" {
		t.Fatalf("title changed to %q", th.Title)
	}
}

func TestResetForHubSwitchClearsRenameAndDropsStaleCallbacks(t *testing.T) {
	st, be, ui := asyncRenameState(t)
	st.BeginThreadRename("cap-1", state.RenameSurfaceSidebar)
	if !st.Rename.Editing("cap-1", state.RenameSurfaceSidebar) {
		t.Fatal("setup: expected active sidebar rename")
	}
	st.Rename.Draft = "Hub A Rename"
	st.CommitThreadRename()
	call := <-be.started

	st.BeginThreadRename("cap-1", state.RenameSurfaceHeader)
	if !st.Rename.Editing("cap-1", state.RenameSurfaceHeader) {
		t.Fatal("setup: expected active header rename")
	}

	st.ResetForHubSwitch()
	if st.Rename != (state.ThreadRenameState{}) {
		t.Fatalf("ResetForHubSwitch must clear active rename session, got %+v", st.Rename)
	}

	// Simulate Hub B having a Captain with the same thread ID.
	st.UpsertThread(protocol.Thread{ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: "Hub B Captain"})

	// Hub A's in-flight rename fails after switching to Hub B.
	call.answer <- errors.New("hub A closed")
	(<-ui)()

	if got := title(st); got != "Hub B Captain" {
		t.Fatalf("stale Hub A callback touched Hub B thread title: %q", got)
	}
	if len(st.Toasts) != 0 {
		t.Fatalf("stale Hub A callback pushed toast on Hub B: %+v", st.Toasts)
	}
}
