package panes_test

import (
	"bytes"
	"image"
	"image/draw"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Working crew and subagents show the dot matrix every other thread list
// shows, which keeps its place in the wave when their rows are rebuilt.
func TestOverviewWorkingRowsShowTheSharedIndicator(t *testing.T) {
	st, tid := crewCaptainState(&crewBackend{})
	for _, th := range []struct {
		id     string
		status protocol.ThreadStatus
	}{
		{"Crew working", protocol.ThreadStatusWorking}, {"Crew idle", protocol.ThreadStatusIdle},
		{"Sub working", protocol.ThreadStatusWorking}, {"Sub idle", protocol.ThreadStatusIdle},
	} {
		x := protocol.Thread{ID: th.id, Title: th.id, Status: th.status, Kind: protocol.ThreadKindSubagent}
		if th.id[0] == 'C' {
			x.CaptainID = tid
		} else {
			x.ParentThreadID = tid
		}
		st.Threads = append(st.Threads, x)
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	const width = 720
	tt := ui.NewTester(crewView(mgr, st, tid), width, 900)
	defer tt.Close()
	pump(tt, func() bool { return tt.HasExactText("Sub working") && tt.HasExactText("Crew working") })
	for range 5 { // let the pane's own loads end
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}

	// icon returns the pixels of the row's leading icon.
	icon := func(title string) *image.RGBA {
		t.Helper()
		r, ok := tt.Find(title)
		if !ok {
			t.Fatalf("no row %q; texts=%q", title, tt.Texts())
		}
		img := tt.Image()
		scale := float32(img.Bounds().Dx()) / width
		side := int(theme.IconControl * scale)
		x := int((r.X - theme.Space8 - theme.IconControl) * scale)
		y := int((r.Y+r.H/2)*scale) - side/2
		out := image.NewRGBA(image.Rect(0, 0, side, side))
		draw.Draw(out, out.Bounds(), img, image.Pt(x, y), draw.Src)
		return out
	}
	same := func(a, b *image.RGBA) bool { return bytes.Equal(a.Pix, b.Pix) }
	advance := func(d time.Duration) {
		tt.Advance(d)
		tt.Frame()
	}

	for _, kind := range []string{"Crew", "Sub"} {
		working, idle := kind+" working", kind+" idle"
		a, _ := tt.Find(working)
		b, _ := tt.Find(idle)
		if a.X != b.X {
			t.Errorf("%s titles do not line up: working at %v, idle at %v", kind, a.X, b.X)
		}
		// The matrix has a lit dot in its middle; an arc is empty there.
		m := icon(working)
		c := m.Bounds().Dx() / 2
		if m.RGBAAt(c, c) == m.RGBAAt(0, 0) {
			t.Errorf("%q does not show the dot matrix", working)
		}
	}

	// The wave repeats every 1.6s. Rebuilt part way, it must still be where it
	// would have been.
	start := tt.Now()
	first := icon("Crew working")
	advance(500 * time.Millisecond)
	if same(first, icon("Crew working")) {
		t.Error("the indicator does not move")
	}
	made := tt.Stats().Made
	st.Touch(state.DomainThreads)
	if err := tt.Hover("Crew working"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.Stats().Made == made {
		t.Fatal("the rows were not rebuilt")
	}
	tt.MoveTo(ui.Point{})
	// It repaints less often than the window, so the same picture may come a
	// few frames to either side.
	back := false
	tt.Advance(1530*time.Millisecond - tt.Now().Sub(start))
	for !back && tt.Now().Sub(start) < 1670*time.Millisecond {
		back = same(first, icon("Crew working"))
		tt.Frame()
	}
	if !back {
		t.Error("the indicator lost its place when its row was rebuilt")
	}

	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	still := icon("Crew working")
	advance(500 * time.Millisecond)
	if !same(still, icon("Crew working")) {
		t.Error("the indicator moves with reduced motion")
	}
}
