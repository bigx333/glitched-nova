package shell

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// noBackend refuses everything.
type noBackend struct{ state.BaseBackend }

var errNo = errors.New("the machine is offline")

func (noBackend) Call(context.Context, string, any, any) error      { return errNo }
func (noBackend) DeleteThread(context.Context, protocol.ThreadDeleteParams) error { return errNo }
func (noBackend) ArchiveThread(context.Context, string, bool) error { return errNo }
func (noBackend) PinThread(context.Context, string, bool) error     { return errNo }
func (noBackend) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{}, errNo
}

// What the hub refuses goes back to how it was, with the reason (232).
func TestSidebarTakesBackWhatTheHubRefuses(t *testing.T) {
	now := time.Now()
	for name, step := range map[string]struct {
		do func(*state.AppState)
		ok func(protocol.Thread) bool
	}{
		"archive": {func(st *state.AppState) { archiveThread(st, "t") }, func(th protocol.Thread) bool { return !th.Archived }},
		"folder":  {func(st *state.AppState) { moveThreadToFolder(st, "t", "f2") }, func(th protocol.Thread) bool { return th.FolderID == "f1" }},
		"snooze": {func(st *state.AppState) {
			snoozeThread(st, nil, "t", snoozeOption{until: func(n time.Time) time.Time { return n.Add(time.Hour) }}, actCatInbox, now)
		}, func(th protocol.Thread) bool { return th.SnoozedUntil == nil && th.Disposition == "" }},
		"settle": {func(st *state.AppState) { settleThread(st, nil, "t", actCatInbox) }, func(th protocol.Thread) bool { return !th.Settled }},
	} {
		st := state.NewAppState(noBackend{})
		st.Threads = []protocol.Thread{{ID: "t", FolderID: "f1"}}
		step.do(st)
		if !step.ok(st.Threads[0]) {
			t.Errorf("%s stays: %+v", name, st.Threads[0])
		}
		if n := len(st.Toasts); n == 0 || st.Toasts[n-1].Body != errNo.Error() {
			t.Errorf("%s: toasts %+v", name, st.Toasts)
		}
	}
}

// A Captain that couldn't be demoted or deleted is still there, with its crew
// (232).
func TestCaptainTheHubKeepsStays(t *testing.T) {
	st := state.NewAppState(noBackend{})
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, HostID: "box"}
	st.Hosts = []protocol.Host{{ID: "box", Kind: protocol.HostKindSandbox}}
	st.Captains = []protocol.Thread{captain}
	st.Threads = []protocol.Thread{captain, {ID: "crew", CaptainID: "cap", HostID: "box"}}
	demoteCaptain(st, "cap")
	deleteCaptainThread(st, "cap", "Ada")
	st.Modal.OnConfirm()
	if len(st.Captains) != 1 || st.Captains[0].Kind != protocol.ThreadKindCaptain || len(st.Threads) != 2 || len(st.Hosts) != 1 {
		t.Fatalf("captains %+v threads %+v hosts %+v", st.Captains, st.Threads, st.Hosts)
	}
}

// slowInspect answers about folders only when told to.
type slowInspect struct {
	state.BaseBackend
	during func()
}

func (b *slowInspect) Call(_ context.Context, method string, params, result any) error {
	if method == protocol.MethodProjectInspectDir && params.(protocol.ProjectInspectDirParams).Path == "/first" {
		b.during()
		*result.(*protocol.ProjectInspectDirResult) = protocol.ProjectInspectDirResult{IsGitRepo: true}
		return nil
	}
	return errNo
}

// An answer about the folder typed before says nothing about the one typed
// now (231).
func TestAnswerAboutAnotherFolderIsDropped(t *testing.T) {
	bk := &slowInspect{}
	st := state.NewAppState(bk)
	ms := newAddProjectModalState(nil, st, "", false)
	bk.during = func() {
		ms.FolderPath.Set("/second")
		scheduleFolderInspect(st, ms, "")
	}
	inspectFolderForModal(st, ms, "", "/first")
	if ms.FolderInsp != nil {
		t.Fatalf("/second is taken for %+v", ms.FolderInsp)
	}
}

// A toast that goes keeps its place on the way out (53).
func TestToastKeepsItsPlaceAsItGoes(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tt := ui.NewTester(func() {
		ui.Box()
		ToastStack(st)
	}, 700, 400)
	t.Cleanup(tt.Close)
	tt.Frame()
	empty := tt.Image()
	box := func() image.Rectangle {
		img, out := tt.Image(), image.Rectangle{}
		for y := range img.Bounds().Dy() {
			for x := range img.Bounds().Dx() {
				if img.RGBAAt(x, y) != empty.RGBAAt(x, y) {
					out = out.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		return out
	}
	id := st.PushToast(state.ToastInfo, "Nothing waits", "All quiet")
	tt.Frame()
	for range 30 {
		tt.Advance(20 * time.Millisecond)
	}
	shown := box()
	st.DismissToast(id)
	tt.Frame()
	tt.Advance(30 * time.Millisecond)
	going := box()
	if shown.Empty() || going.Empty() {
		t.Fatalf("shown %v, going %v", shown, going)
	}
	// Its shadow fades first, which is up to 30 points around it.
	if drop := going.Min.Y - shown.Min.Y; drop > 40 {
		t.Fatalf("the toast jumps down by %d on its way out", drop)
	}
}
