package mobile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func seedPhoneDrive(st *state.AppState, now time.Time) {
	st.DriveVolumes = []protocol.DriveVolume{
		{ID: "one", Scope: protocol.DriveScopeUser, Name: "User Drive", CurrentVersion: 3, FileCount: 4, TotalBytes: 40_000, UpdatedAt: now.Add(-3 * time.Minute)},
		{ID: "two", Scope: protocol.DriveScopeUser, Name: "A second volume with a name that is longer than the row it stands in", CurrentVersion: 1, UpdatedAt: now.Add(-50 * time.Hour)},
		{ID: "bad", Scope: protocol.DriveScopeProject, Name: "Project Drive", CurrentVersion: 1, UpdatedAt: now.Add(-5 * time.Hour)},
	}
}

// phoneDriveHub keeps volumes as the hub does.
type phoneDriveHub struct {
	*mockMobileBackend
	now   time.Time
	calls []string
	fail  error
	hold  func(method string) // while a call is on its way
}

func (h *phoneDriveHub) Call(ctx context.Context, method string, params, result any) error {
	var out any
	switch p := params.(type) {
	case protocol.DriveTreeParams:
		out = protocol.DriveTreeResult{}
		if p.VolumeID == "one" {
			out = protocol.DriveTreeResult{Entries: []protocol.DriveEntry{
				{Path: "AGENTS.md", Size: 1200, UpdatedAt: h.now.Add(-time.Hour)},
				{Path: "notes/a file with quite a long name that says what is in it.md", Size: 30_000, UpdatedAt: h.now.Add(-time.Hour)},
				{Path: "notes/2026/december.md", Size: 5000, UpdatedAt: h.now.Add(-time.Hour)},
				{Path: "plan.md", Size: 3800, UpdatedAt: h.now.Add(-3 * time.Minute)},
			}}
		}
		if p.VolumeID == "bad" && h.fail == nil {
			return errors.New("the volume's folder can't be opened")
		}
	case protocol.IDParams:
		if method != protocol.MethodDriveVersions {
			return h.mockMobileBackend.Call(ctx, method, params, result)
		}
		out = protocol.DriveVersionsResult{}
		if p.ID == "one" {
			out = protocol.DriveVersionsResult{Versions: []protocol.DriveVersion{
				{Version: 1, Message: "Added AGENTS.md", FileCount: 1, CreatedAt: h.now.Add(-50 * time.Hour)},
				{Version: 2, Message: "Added notes/a file with quite a long name that says what is in it.md", FileCount: 3, CreatedAt: h.now.Add(-time.Hour)},
				{Version: 3, Message: "Updated plan.md", FileCount: 4, CreatedAt: h.now.Add(-3 * time.Minute)},
			}}
		}
	case protocol.DriveRestoreParams:
		out = protocol.DriveVolume{ID: p.VolumeID, Scope: protocol.DriveScopeUser, Name: "User Drive", CurrentVersion: 4}
	case protocol.DriveVolumeCreateParams:
		out = protocol.DriveVolume{ID: "new", Scope: p.Scope, Name: p.Name, CurrentVersion: 1}
	case protocol.DriveSyncMountParams:
		method += " " + p.Action + " " + p.ThreadID
		out = protocol.DriveSyncMountResult{Path: "/home/user/projects/glitched-nova/.nova/drive/" + p.ThreadID, Mounted: true}
	default:
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	h.calls = append(h.calls, method)
	if h.hold != nil {
		h.hold(method)
	}
	if h.fail != nil {
		return h.fail
	}
	return copyJSON(out, result)
}

func drivePhone(t *testing.T) (*phoneDriveHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &phoneDriveHub{mockMobileBackend: be}
	st.Backend = hub
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	tt := newPhoneTester(st, sh)
	hub.now = tt.Now()
	seedPhoneDrive(st, hub.now)
	sh.openPage(drivePage, "")
	advanceFrames(tt, 300*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneDriveIsBrowsed(t *testing.T) {
	_, st, sh, tt := drivePhone(t)
	wantTexts(t, tt, "Drive", "User 2", "User Drive", "4 files · 39.1 KB · v3 · 3m")
	wantNoTexts(t, tt, "Project Drive")
	press(t, tt, "User Drive, 4 files · 39.1 KB · v3 · 3m")
	wantTexts(t, tt, "User Drive", "notes", "2 items", "AGENTS.md", "plan.md")
	wantNoTexts(t, tt, "december.md")
	press(t, tt, "notes, 2 items")
	wantTexts(t, tt, "User Drive/notes", "2026", "a file with quite a long name that says what is in it.md")
	press(t, tt, "2026, 1 item")
	wantTexts(t, tt, "december.md")
	back(tt)
	back(tt)
	wantTexts(t, tt, "plan.md")
	back(tt)
	press(t, tt, "Show Project, 1")
	wantTexts(t, tt, "Project Drive")

	perHub(sh, newDriveUI).history.Set(true)
	if !sh.OpenLink(st, "nova://drive/one/notes/2026/december.md") || sh.Page.ID != "one/notes/2026" || perHub(sh, newDriveUI).history.Peek() {
		t.Errorf("the link led to %+v", sh.Page)
	}
	if sh.OpenLink(st, "nova://skills"); sh.Page.Key == drivePage {
		t.Error("a link to the skills led to Drive")
	}
}

func TestPhoneDriveVersions(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "History")
	wantTexts(t, tt, "Updated plan.md", "Current", "Added AGENTS.md")
	press(t, tt, "Restore v1")
	if !slices.Contains(hub.calls, protocol.MethodDriveRestore) || st.Toasts[len(st.Toasts)-1].Title != "Version restored" {
		t.Fatalf("calls %q, toasts %+v", hub.calls, st.Toasts)
	}

	// The hub has a newer version.
	n := len(hub.calls)
	st.DriveVolumes[0].CurrentVersion = 9
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	if !slices.Contains(hub.calls[n:], protocol.MethodDriveTree) {
		t.Error("a newer version isn't read")
	}
}

func TestPhoneDriveProblem(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	st.Connection, hub.fail = state.ConnReconnecting, errors.New("away")
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Not connected to the hub")
	st.Connection, hub.fail = state.ConnConnected, nil
	st.EventStreamSeq++
	st.Touch(state.DomainConnection)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "plan.md")
	sh.openPage(drivePage, "bad")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This volume couldn't be read", "the volume's folder can't be opened", "Try again")
	sh.openPage(drivePage, "two")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "No files here")
	st.DriveVolumes = nil
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This volume isn't here")
}

func TestPhoneDriveNewVolume(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	press(t, tt, "Show Project, 1")
	press(t, tt, "New volume")
	wantTexts(t, tt, "Scope: Project")
	if got := perHub(sh, newDriveUI).newName.Peek(); got != "Project Drive" {
		t.Errorf("it is called %q at first", got)
	}
	perHub(sh, newDriveUI).newName.Set("Plans")
	advanceFrames(tt, 300*time.Millisecond)
	hub.fail = errors.New("no room")
	press(t, tt, "Create volume")
	if !perHub(sh, newDriveUI).newSheet.Peek() || perHub(sh, newDriveUI).newName.Peek() != "Plans" {
		t.Error("a refused volume closed the form")
	}
	hub.fail = nil
	press(t, tt, "Create volume")
	if v := st.DriveVolumes[len(st.DriveVolumes)-1]; v.Name != "Plans" || v.Scope != protocol.DriveScopeProject || sh.Page.ID != "new" {
		t.Errorf("made %+v, the page is %+v", v, sh.Page)
	}
}

func TestPhoneDriveMount(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	wantNoTexts(t, tt, "Sync now")
	sh.LastThreadID = st.Threads[0].ID
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	sh.openPage(drivePage, "")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "/home/user/projects/glitched-nova/.nova/drive/"+st.Threads[0].ID)
	press(t, tt, "Sync now")
	if want := protocol.MethodDriveSyncMount + " sync " + st.Threads[0].ID; !slices.Contains(hub.calls, want) {
		t.Errorf("calls %q, want %q", hub.calls, want)
	}
}

// What is on its way to one hub does nothing on the next.
func TestPhoneDriveOfAnotherHub(t *testing.T) {
	for _, tc := range []struct{ button, method string }{
		{"Restore v1", protocol.MethodDriveRestore},
		{"Create volume", protocol.MethodDriveVolumeCreate},
	} {
		hub, st, sh, tt := drivePhone(t)
		if tc.method == protocol.MethodDriveRestore {
			sh.openPage(drivePage, "one")
			advanceFrames(tt, 300*time.Millisecond)
			press(t, tt, "History")
		} else {
			press(t, tt, "New volume")
		}
		was, toasts := perHub(sh, newDriveUI), len(st.Toasts)
		hub.hold = func(method string) {
			if method == tc.method {
				st.ResetForHubSwitch()
				st.ActiveHub.ID = "next"
				st.Connection = state.ConnConnected
				st.DriveVolumes = []protocol.DriveVolume{{ID: "other", Scope: protocol.DriveScopeUser, Name: "Of the next hub"}}
				st.Notify()
			}
		}
		press(t, tt, tc.button)
		hub.hold = nil
		if len(st.Toasts) != toasts || len(st.DriveVolumes) != 1 || sh.Page.ID == "new" {
			t.Errorf("%s: a late answer: %+v, volumes %+v, page %+v", tc.button, st.Toasts, st.DriveVolumes, sh.Page)
		}
		sh.openPage(drivePage, "")
		advanceFrames(tt, 300*time.Millisecond)
		wantTexts(t, tt, "Of the next hub")
		if perHub(sh, newDriveUI) == was {
			t.Errorf("%s: the next hub shows what was known of the last one", tc.button)
		}
	}
}

// Pulled down, the list says that it is read until the answer is there.
func TestPhoneDriveRefreshEnds(t *testing.T) {
	_, _, sh, tt := drivePhone(t)
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	ds := perHub(sh, newDriveUI)
	ds.pulledOf("one").Set(true) // as while a load that nothing has told of is on its way
	advanceFrames(tt, 300*time.Millisecond)
	ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
	advanceFrames(tt, 300*time.Millisecond)
	if ds.pulledOf("one").Peek() {
		t.Error("it is read for ever")
	}
	if ds.pulledOf("one").Set(true); ds.pulledOf("two").Peek() {
		t.Error("another volume says that it is read, too")
	}
}
