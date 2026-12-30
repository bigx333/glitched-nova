package pages_test

import (
	"context"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type mountBackend struct {
	*recordingBackend
	requests []protocol.DriveSyncMountParams
}

func (b *mountBackend) Call(ctx context.Context, method string, params, result any) error {
	if method != protocol.MethodDriveSyncMount {
		return b.recordingBackend.Call(ctx, method, params, result)
	}
	p := params.(protocol.DriveSyncMountParams)
	b.requests = append(b.requests, p)
	return decodeInto(protocol.DriveSyncMountResult{Path: "/workspace/" + strings.Repeat("long-folder/", 12) + ".nova/drive/" + p.ThreadID, Mounted: true}, result)
}

func TestDriveMountControls(t *testing.T) {
	bk := &mountBackend{recordingBackend: newRecordingBackend()}
	st := seedPagesTestStateWithBackend(bk.recordingBackend)
	st.Backend = bk
	pg := newTestPages()
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 900, 700)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	if tt.HasText("Sync now") {
		t.Fatal("showed sync without thread")
	}
	for _, id := range []string{"th-1", "th-3"} {
		st.OpenOrFocusThread(id)
		st.Navigate(state.Route{Kind: state.RouteDrive})
		renderBothModes(t, tt, st, "Drive mount", "Sync now")
		if !tt.HasText("/workspace/" + strings.Repeat("long-folder/", 12) + ".nova/drive/" + id) {
			t.Fatalf("path missing: %v", tt.Texts())
		}
		names := []string{"Sync now", "New Volume", "Refresh", "History"}
		assertToolbarFits(t, "900pt", 900, names, toolbarBoxes(t, tt, names))
		if err := tt.Click("Sync now"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if last := bk.requests[len(bk.requests)-1]; last.ThreadID != id || last.Action != "sync" {
			t.Fatalf("wrong target: %+v", last)
		}
	}
	before := len(bk.callsFor(protocol.MethodDriveTree))
	st.DriveVolumes[0].CurrentVersion++
	st.Touch(state.DomainData)
	tt.Frame()
	if len(bk.callsFor(protocol.MethodDriveTree)) <= before {
		t.Fatal("new volume revision did not refresh tree")
	}
	if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
		t.Fatalf("untracked reads %v, static effects %v", tt.Untracked(), tt.StaticEffects())
	}
}
