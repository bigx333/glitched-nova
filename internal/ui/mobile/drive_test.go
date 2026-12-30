package mobile

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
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
	files map[string]string // what was written, by path
	gone  []string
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
			out = protocol.DriveTreeResult{Entries: h.entries(out.(protocol.DriveTreeResult).Entries)}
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
	case protocol.DriveReadParams:
		method += " " + p.Path
		text, ok := h.files[p.Path]
		if slices.Contains(h.gone, p.Path) {
			return errors.New("not found")
		}
		if !ok {
			text = "# " + path.Base(p.Path) + "\n\nAsk before a **release**.\n"
		}
		out = protocol.FileContent{Kind: "text", Content: text, SHA256: text}
		if strings.HasSuffix(p.Path, ".bin") {
			out = protocol.FileContent{Kind: "binary"}
		}
	case protocol.DriveWriteParams:
		if was, ok := h.files[p.Path]; p.BaseSHA256 != nil && ok && *p.BaseSHA256 != was {
			return protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		}
		if h.files == nil {
			h.files = map[string]string{}
		}
		method += " " + p.Path
		h.files[p.Path] = p.Content
		out = protocol.DriveEntry{Path: p.Path, Size: int64(len(p.Content)), SHA256: p.Content, UpdatedAt: h.now}
	case protocol.DriveDeleteParams:
		method += " " + p.Path
		h.gone = append(h.gone, p.Path)
		delete(h.files, p.Path)
		out = struct{}{}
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
	if result == nil {
		return nil
	}
	return copyJSON(out, result)
}

// entries are those of the volume with what was written and without what is gone.
func (h *phoneDriveHub) entries(first []protocol.DriveEntry) []protocol.DriveEntry {
	for name, text := range h.files {
		if !slices.ContainsFunc(first, func(e protocol.DriveEntry) bool { return e.Path == name }) {
			first = append(first, protocol.DriveEntry{Path: name, Size: int64(len(text)), UpdatedAt: h.now})
		}
	}
	return slices.DeleteFunc(first, func(e protocol.DriveEntry) bool { return slices.Contains(h.gone, e.Path) })
}

func drivePhone(t *testing.T) (*phoneDriveHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &phoneDriveHub{mockMobileBackend: be}
	st.Backend = hub
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	tt := newPhoneTester(t, st, sh)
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
	if !sh.OpenLink(st, "nova://drive/one/notes/2026/december.md") || sh.Page.ID != "one//notes/2026/december.md" || perHub(sh, newDriveUI).history.Peek() {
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
				st.SwitchToHub(state.HubProfileView{ID: "next"})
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

func openDriveFile(tt *ui.Tester, sh *Shell, name string) *openFile {
	at := driveAt{volume: "one", file: name}
	sh.openPage(drivePage, at.id())
	advanceFrames(tt, 300*time.Millisecond)
	return perHub(sh, newDriveUI).fileAt(at)
}

func TestPhoneDriveFileIsEdited(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "plan.md, 3.7 KB · 3m")
	if sh.Page.ID != "one//plan.md" {
		t.Fatalf("the row led to %+v", sh.Page)
	}
	wantTexts(t, tt, "plan.md", "User Drive", "Preview", "Edit")
	wantNoTexts(t, tt, "Discard")
	f := openDriveFile(tt, sh, "plan.md")
	press(t, tt, "Edit")
	f.code.Buffer.Set("# Mine")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Preview")
	wantTexts(t, tt, "Mine")

	// It is still there after a look elsewhere, and after the hub has another one.
	back(tt)
	wantTexts(t, tt, "Not saved")
	hub.files = map[string]string{"plan.md": "theirs"}
	st.DriveVolumes[0].CurrentVersion++
	st.Notify()
	if f = openDriveFile(tt, sh, "plan.md"); f.code.Buffer.String() != "# Mine" || f.code.ReadOnly {
		t.Fatalf("shows %q", f.code.Buffer.String())
	}
	press(t, tt, "Save")
	press(t, tt, "Replace")
	if hub.files["plan.md"] != "# Mine" {
		t.Fatalf("saved %q", hub.files)
	}
	wantNoTexts(t, tt, "Discard")

	press(t, tt, "Edit")
	f.code.Buffer.Set("# Mine again")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Discard")
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	if f.code.Buffer.String() != "# Mine" || f.code.ReadOnly || f.code.Buffer.Modified() {
		t.Errorf("after Discard it shows %q", f.code.Buffer.String())
	}

	f.code.Buffer.Set("# Both")
	hub.files["plan.md"] = "theirs"
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Save")
	press(t, tt, "Keep Both")
	mine := parseDriveAt(sh.Page.ID).file
	if mine == "plan.md" || hub.files[mine] != "# Both" || hub.files["plan.md"] != "theirs" {
		t.Errorf("on %q: %q", mine, hub.files)
	}
	// Each has its own text, even if the texts are the same.
	hub.files["plan.md"] = "# Both"
	st.DriveVolumes[0].CurrentVersion++
	st.Notify()
	if first := openDriveFile(tt, sh, "plan.md"); first.code.Buffer.String() != "# Both" || first.code.Buffer == openDriveFile(tt, sh, mine).code.Buffer {
		t.Error("the copy and the first file are edited as one")
	}

	press(t, tt, "Delete file")
	if slices.Contains(hub.calls, protocol.MethodDriveDelete+" "+mine) {
		t.Fatal("deleted without a question")
	}
	press(t, tt, "Delete")
	if !slices.Contains(hub.calls, protocol.MethodDriveDelete+" "+mine) || parseDriveAt(sh.Page.ID).file == mine {
		t.Errorf("still on %q; %q", sh.Page.ID, hub.calls)
	}
}

// What the hub changes shows in a file that isn't edited, and where one is stays.
func TestPhoneDriveFileFollows(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	f := openDriveFile(tt, sh, "plan.md")
	hub.files = map[string]string{"plan.md": "theirs"}
	st.DriveVolumes[0].CurrentVersion++
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	if f.code.Buffer.String() != "theirs" || f.loading.Peek() {
		t.Errorf("shows %q, loading %v", f.code.Buffer.String(), f.loading.Peek())
	}
	was := f.code.Buffer
	press(t, tt, "Reload file")
	if f.code.Buffer != was {
		t.Error("the same text is built anew, and the caret is gone")
	}
}

// A file that is gone while it is edited stays in the list, and can be made anew.
func TestPhoneDriveFileIsGone(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	f := openDriveFile(tt, sh, "plan.md")
	press(t, tt, "Edit")
	f.code.Buffer.Set("mine")
	hub.gone = []string{"plan.md"}
	st.DriveVolumes[0].CurrentVersion++
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "This file isn't in the volume any more. Save makes it anew.")
	back(tt)
	sh.openPage(drivePage, "one")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "plan.md, No longer there")
	hub.gone = nil // as Save makes it
	press(t, tt, "Save")
	if hub.files["plan.md"] != "mine" {
		t.Fatalf("saved %q", hub.files)
	}
	wantNoTexts(t, tt, "This file isn't in the volume any more. Save makes it anew.")
}

func TestPhoneDriveFileProblem(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	openDriveFile(tt, sh, "tool.bin")
	wantTexts(t, tt, "This file can't be shown here", "It isn't a text file.")
	hub.fail = errors.New("away")
	openDriveFile(tt, sh, "plan.md")
	wantTexts(t, tt, "It couldn't be read: away")
	hub.fail = nil
	st.NoteEventStreamStarted()
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Preview")
}

func TestPhoneDriveNewFile(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	sh.openPage(drivePage, "one/notes")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "New file")
	ds := perHub(sh, newDriveUI)
	if got := ds.newPath.Peek(); got != "notes/untitled.md" {
		t.Errorf("suggests %q", got)
	}
	press(t, tt, "Create file")
	if text, ok := hub.files["notes/untitled.md"]; !ok || text != "" || sh.Page.ID != "one//notes/untitled.md" {
		t.Fatalf("on %+v; %q", sh.Page, hub.files)
	}
	if f := ds.fileAt(parseDriveAt(sh.Page.ID)); f.code.ReadOnly || !f.raw.Peek() {
		t.Error("it doesn't open to write in")
	}

	picked := func() []string {
		name := filepath.Join(t.TempDir(), "spec.txt")
		if err := os.WriteFile(name, []byte("text"), 0o600); err != nil {
			t.Fatal(err)
		}
		return []string{name}
	}
	upload := func() {
		sh.openPage(drivePage, "one")
		advanceFrames(tt, 300*time.Millisecond)
		press(t, tt, "New file")
		press(t, tt, "Upload a text file")
	}
	sh.pickFiles = func(bool) ([]string, error) { return picked(), nil }
	upload()
	if hub.files["uploads/spec.txt"] != "text" || sh.Page.ID != "one//uploads/spec.txt" {
		t.Errorf("on %+v; %q", sh.Page, hub.files)
	}
	// Picked for one hub, a file doesn't go to another.
	delete(hub.files, "uploads/spec.txt")
	sh.pickFiles = func(bool) ([]string, error) {
		st.ResetForHubSwitch()
		return picked(), nil
	}
	upload()
	if len(hub.files) != 1 {
		t.Errorf("uploaded to the other hub: %q", hub.files)
	}
}

// Unsaved edits are there again back on their hub, with what was typed while they
// were being saved, and another hub's file of the same name has none of them.
func TestPhoneDriveKeepsDraftsOfItsHub(t *testing.T) {
	hub, st, sh, tt := drivePhone(t)
	st.ActiveHub.ID = "a"
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	volumes := st.DriveVolumes
	use := func(id string) {
		st.SwitchToHub(state.HubProfileView{ID: id})
		st.DriveVolumes = volumes
		st.Notify()
	}
	f := openDriveFile(tt, sh, "plan.md")
	press(t, tt, "Edit")
	f.code.Buffer.Set("sent")
	advanceFrames(tt, 300*time.Millisecond)
	hub.hold = func(method string) {
		if strings.HasPrefix(method, protocol.MethodDriveWrite) {
			hub.hold = nil
			f.code.Buffer.Set("sent, and typed on")
			use("b")
		}
	}
	press(t, tt, "Save")
	advanceFrames(tt, 300*time.Millisecond)
	if got := openDriveFile(tt, sh, "plan.md").code.Buffer.String(); got != "sent" || len(perHub(sh, newDriveUI).ModifiedIn("")) != 0 {
		t.Errorf("the other hub's file shows %q", got)
	}
	use("a")
	advanceFrames(tt, 300*time.Millisecond)
	if got := openDriveFile(tt, sh, "plan.md"); got.code.Buffer.String() != "sent, and typed on" || got.code.ReadOnly || perHub(sh, newDriveUI).Modified("one", "plan.md") == nil {
		t.Errorf("back on its hub it shows %q", got.code.Buffer.String())
	}
}
