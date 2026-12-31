package shell_test

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	capRowTitle  = "Release Captain"
	capRowAvatar = "🧭"
)

// captainRow renders the sidebar with one Captain whose crew is c1..c3.
// roster stands in for captain.crewList (subagent crew never reach
// st.Threads); crewThreads are added to the synced thread cache.
func captainRow(t *testing.T, capStatus protocol.ThreadStatus, roster, crewThreads []protocol.Thread, mutate func(*state.AppState)) (*state.AppState, *ui.Tester, *theme.Palette, func() int) {
	t.Helper()
	st := seedTestState()
	st.Sidebar.Open = true
	st.Sidebar.Width = theme.SidebarDefaultWidth
	st.Sidebar.NavPosition = state.NavBottom
	for i := range st.Threads {
		st.Threads[i].Status = protocol.ThreadStatusIdle
		st.Threads[i].NeedsAttention = false
	}
	st.Threads = append(st.Threads, crewThreads...)
	st.Captains = []protocol.Thread{{
		ID: "cap-1", Kind: protocol.ThreadKindCaptain, Title: capRowTitle, Status: capStatus,
		CaptainMeta: &protocol.CaptainMeta{AvatarEmoji: capRowAvatar, CrewIDs: []string{"c1", "c2", "c3"}},
	}}
	st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{"cap-1": roster}, st.NextRosterGen(), st.RequestsSeq())
	if mutate != nil {
		mutate(st)
	}
	pal := new(theme.Palette)
	tt := ui.NewTester(func() {
		shell.RootView(st, shell.RouteRenderer{})
		*pal = ui.Untrack(theme.Current)
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.SetDark(true)
	settleFrame(tt)
	// Every Captain-row test ends with the reactive hygiene checks clean.
	t.Cleanup(func() { assertReactiveClean(t, tt) })
	frames := func() int { return tt.Stats().Frames }
	return st, tt, pal, frames
}

func subCrew(id string, status protocol.ThreadStatus) protocol.Thread {
	return protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, CaptainID: "cap-1", Title: "crew " + id, Status: status}
}

func idleRoster() []protocol.Thread {
	return []protocol.Thread{
		subCrew("c1", protocol.ThreadStatusIdle),
		subCrew("c2", protocol.ThreadStatusIdle),
		subCrew("c3", protocol.ThreadStatusIdle),
	}
}

// capRowRects returns the Captain row's title line (from the title to the
// sidebar's right edge) and its whole two-line band.
func capRowRects(t *testing.T, tt *ui.Tester) (titleLine, band ui.Rect) {
	t.Helper()
	r, ok := tt.Find(capRowTitle)
	if !ok {
		t.Fatalf("captain row missing; texts=%q", tt.Texts())
	}
	// The title matches the row button's label, which starts at the avatar;
	// begin past the avatar so its glyph never reads as an indicator.
	if av, ok := tt.Find(capRowAvatar); ok {
		r.X = av.X + av.W + 2
	}
	right := float32(theme.SidebarDefaultWidth)
	titleLine = ui.Rect{X: r.X, Y: r.Y, W: right - r.X, H: min(r.H, 20)}
	band = ui.Rect{X: r.X, Y: r.Y, W: right - r.X, H: r.H}
	return titleLine, band
}

// capSubtitle returns the Captain row's subtitle texts (the labels drawn
// right below the title inside the row).
func capSubtitle(t *testing.T, tt *ui.Tester) string {
	t.Helper()
	_, band := capRowRects(t, tt)
	var parts []string
	for _, s := range tt.Texts() {
		r, ok := tt.Find(s)
		if !ok || s == capRowTitle || s == capRowAvatar {
			continue
		}
		mid := r.Y + r.H/2
		if mid > band.Y+band.H/2 && mid < band.Y+band.H && r.X >= band.X-1 && r.X < band.X+band.W {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "|")
}

func saveCapRowProof(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("NOVA_PROOF_DIR")
	if dir == "" {
		return
	}
	_, band := capRowRects(t, tt)
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	crop := image.Rect(0, int((band.Y-12)*scale), int(float32(theme.SidebarDefaultWidth)*scale), int((band.Y+band.H+12)*scale))
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	defer f.Close()
	if err := png.Encode(f, img.SubImage(crop)); err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
}

// rowSpins reports whether r shows the working indicator, whose dots are the
// only thing in the row with much color: the text is close to gray.
func rowSpins(tt *ui.Tester, r ui.Rect) bool {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	n := 0
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			px := img.RGBAAt(x, y)
			if max(px.R, px.G, px.B)-min(px.R, px.G, px.B) > 40 {
				n++
			}
		}
	}
	return n >= 3
}

// rowPaints reports whether r holds a few pixels drawn in col: the status dot
// is solid.
func rowPaints(tt *ui.Tester, r ui.Rect, col s.Color) bool {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1280
	n := 0
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			if near(img.RGBAAt(x, y), col.R, col.G, col.B) {
				n++
			}
		}
	}
	return n >= 3
}

func assertNoIdleRepaint(t *testing.T, tt *ui.Tester, frames func() int) {
	t.Helper()
	before := frames()
	advanceBounded(t, tt, 10*time.Minute)
	if n := frames() - before; n != 0 {
		t.Fatalf("idle Captain row redrew %d times", n)
	}
	assertReactiveClean(t, tt)
}

func TestCaptainRowCountsCrewKnownOnlyViaCrewIDs(t *testing.T) {
	roster := idleRoster()
	roster[0].Status = protocol.ThreadStatusWorking
	_, tt, _, frames := captainRow(t, protocol.ThreadStatusIdle, roster, nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew · 1 working" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew · 1 working")
	}
	assertNoIdleRepaint(t, tt, frames)
}

func TestCaptainRowCountsLoadedCrewWithEmptyCaptainID(t *testing.T) {
	loaded := []protocol.Thread{{ID: "c2", Title: "crew c2", Status: protocol.ThreadStatusWorking}}
	// The roster hasn't arrived: c2 resolves only through the cache by ID. The
	// others count once a list can show them.
	_, tt, _, _ := captainRow(t, protocol.ThreadStatusIdle, nil, loaded, nil)
	if got := capSubtitle(t, tt); got != "1 crew · 1 working" {
		t.Fatalf("subtitle = %q, want %q", got, "1 crew · 1 working")
	}
}

func TestCaptainRowCaptainWorkingCrewIdle(t *testing.T) {
	_, tt, pal, _ := captainRow(t, protocol.ThreadStatusWorking, idleRoster(), nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew")
	}
	titleLine, band := capRowRects(t, tt)
	if !rowSpins(tt, titleLine) {
		t.Fatal("Captain is working but its title line shows no working spinner")
	}
	if rowPaints(tt, band, pal.Success) {
		t.Fatal("Captain row still draws the ambiguous green working dot")
	}
}

func TestCaptainRowCaptainIdleCrewWorking(t *testing.T) {
	roster := idleRoster()
	roster[2].Status = protocol.ThreadStatusWorking
	_, tt, pal, frames := captainRow(t, protocol.ThreadStatusIdle, roster, nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew · 1 working" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew · 1 working")
	}
	titleLine, band := capRowRects(t, tt)
	if rowSpins(tt, titleLine) {
		t.Fatal("Captain is idle but its title line shows a working spinner")
	}
	if rowPaints(tt, band, pal.Success) {
		t.Fatal("Captain row still draws the ambiguous green working dot")
	}
	assertNoIdleRepaint(t, tt, frames)
}

// A Captain and crew that wait for their own background work are at work, but
// nothing moves.
func TestCaptainRowInBackground(t *testing.T) {
	roster := idleRoster()
	roster[2].Status = protocol.ThreadStatusBackground
	_, tt, _, frames := captainRow(t, protocol.ThreadStatusBackground, roster, nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew · 1 working" {
		t.Fatalf("subtitle = %q, want the crew counted as working", got)
	}
	assertNoIdleRepaint(t, tt, frames)
}

func TestCaptainRowBothIdle(t *testing.T) {
	_, tt, _, frames := captainRow(t, protocol.ThreadStatusIdle, idleRoster(), nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew")
	}
	titleLine, _ := capRowRects(t, tt)
	if rowSpins(tt, titleLine) {
		t.Fatal("idle Captain shows a working spinner")
	}
	assertNoIdleRepaint(t, tt, frames)
}

func TestCaptainRowBothWorking(t *testing.T) {
	roster := idleRoster()
	roster[0].Status = protocol.ThreadStatusWorking
	_, tt, _, _ := captainRow(t, protocol.ThreadStatusWorking, roster, nil, nil)
	if got := capSubtitle(t, tt); got != "3 crew · 1 working" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew · 1 working")
	}
	titleLine, _ := capRowRects(t, tt)
	if !rowSpins(tt, titleLine) {
		t.Fatal("Captain is working but its title line shows no working spinner")
	}
}

func TestCaptainRowNeedsAttentionWins(t *testing.T) {
	roster := idleRoster()
	roster[0].Status = protocol.ThreadStatusWorking
	_, tt, _, _ := captainRow(t, protocol.ThreadStatusIdle, roster, nil, func(st *state.AppState) {
		st.Captains[0].NeedsAttention = true
		st.Captains[0].AttentionReason = "approval"
	})
	got := capSubtitle(t, tt)
	if got == "" || strings.Contains(got, "crew") {
		t.Fatalf("subtitle = %q, want the attention label to win over crew", got)
	}
}

// TestCaptainRowProofShots saves the Captain row in its four working states
// to NOVA_PROOF_DIR (before/after screenshots for review); skipped otherwise.
func TestCaptainRowProofShots(t *testing.T) {
	if os.Getenv("NOVA_PROOF_DIR") == "" {
		t.Skip("NOVA_PROOF_DIR not set")
	}
	crewWorking := idleRoster()
	crewWorking[0].Status = protocol.ThreadStatusWorking
	for _, tc := range []struct {
		name   string
		cap    protocol.ThreadStatus
		roster []protocol.Thread
		mutate func(*state.AppState)
	}{
		{"1-captain-idle-crew-idle", protocol.ThreadStatusIdle, idleRoster(), nil},
		{"2-captain-working-crew-idle", protocol.ThreadStatusWorking, idleRoster(), nil},
		{"3-captain-idle-crew-working", protocol.ThreadStatusIdle, crewWorking, nil},
		{"4-captain-working-crew-working", protocol.ThreadStatusWorking, crewWorking, nil},
		{"5-crew-needs-you", protocol.ThreadStatusIdle, waitingRoster(), func(st *state.AppState) {
			cardDelta(st, "c1", "req-c1", "Pick a base branch", protocol.RequestStatusPending)
		}},
		{"6-captain-card-answered", protocol.ThreadStatusIdle, idleRoster(), func(st *state.AppState) {
			st.Captains[0].Status = protocol.ThreadStatusWaiting
			st.Captains[0].NeedsAttention = true
			st.Threads = append(st.Threads, st.Captains[0])
			cardDelta(st, "cap-1", "req-cap", "Approve the release plan", protocol.RequestStatusPending)
			cardDelta(st, "cap-1", "req-cap", "Approve the release plan", protocol.RequestStatusResolved)
		}},
	} {
		_, tt, _, _ := captainRow(t, tc.cap, tc.roster, nil, tc.mutate)
		saveCapRowProof(t, tt, tc.name+".png")
	}
}

// crewListCounter counts captain.crewList calls, so a test can prove the
// sidebar never fetches rosters while rendering.
type crewListCounter struct {
	state.BaseBackend
	calls int
}

func (b *crewListCounter) Call(_ context.Context, method string, _, _ any) error {
	if method == protocol.MethodCaptainCrewList {
		b.calls++
	}
	return state.ErrBackendUnavailable
}

// Rosters arrive from the hint refresher, outside render. Applying one must
// wake the already-built Captain row with no extra subscription, leave the
// reactive hygiene checks clean, and rendering must never fetch a roster.
func TestCaptainRowWakesOnRosterApplyAndNeverFetchesWhileRendering(t *testing.T) {
	be := &crewListCounter{}
	st, tt, _, frames := captainRow(t, protocol.ThreadStatusIdle, idleRoster(), nil, func(st *state.AppState) {
		st.Backend = be
	})
	if got := capSubtitle(t, tt); got != "3 crew" {
		t.Fatalf("subtitle = %q, want %q", got, "3 crew")
	}
	assertNoIdleRepaint(t, tt, frames)

	roster := idleRoster()
	roster[1].Status = protocol.ThreadStatusWorking
	st.ApplyCaptainRosters(st.Captains, map[string][]protocol.Thread{"cap-1": roster}, st.NextRosterGen(), st.RequestsSeq())
	settleFrame(tt)
	if got := capSubtitle(t, tt); got != "3 crew · 1 working" {
		t.Fatalf("after roster apply subtitle = %q, want %q", got, "3 crew · 1 working")
	}
	assertReactiveClean(t, tt)
	if be.calls != 0 {
		t.Fatalf("rendering called captain.crewList %d times", be.calls)
	}
}
