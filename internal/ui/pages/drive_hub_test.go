package pages_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Each hub has its own Drive page: its dialogs, and the files open on it.
func TestDrivePageIsOfItsHub(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	volumes := st.DriveVolumes
	st.ActiveHub.ID = "a"
	openDriveFile(tt, st, pg, "a.md")
	typeInDrive(tt, pg, "for a")
	click(t, tt, "New Volume")
	pg.Drive.NewVolName.Set("Of a")
	was := pg.Drive.State

	use := func(id string) {
		st.SwitchToHub(state.HubProfileView{ID: id})
		st.DriveVolumes = volumes
		st.Navigate(state.Route{Kind: state.RouteDrive})
		tt.Frame()
		tt.Frame()
	}
	use("b")
	if pg.Drive.State == was || pg.Drive.NewVolModal.Peek() || pg.Drive.NewVolName.Peek() == "Of a" || len(pg.Drive.ModifiedIn("")) != 0 {
		t.Errorf("hub b has the page of a: dialog %v, name %q", pg.Drive.NewVolModal.Peek(), pg.Drive.NewVolName.Peek())
	}
	if !slices.Equal(st.UnsavedWork(), []string{"a.md"}) {
		t.Errorf("unsaved %q", st.UnsavedWork())
	}
	click(t, tt, "New Volume")
	pg.Drive.NewVolName.Set("Of b")
	click(t, tt, "Create")
	if n := len(bk.callsFor(protocol.MethodDriveVolumeCreate)); n != 1 {
		t.Errorf("%d volumes made on b", n)
	}
	use("a")
	if pg.Drive.State != was || pg.Drive.NewVolModal.Peek() || !slices.Equal(pg.Drive.ModifiedIn(""), []string{"a.md"}) {
		t.Errorf("back on a: dialog %v, unsaved %q", pg.Drive.NewVolModal.Peek(), pg.Drive.ModifiedIn(""))
	}
}

// A file that was picked for one hub isn't uploaded to another.
func TestDriveChangesStayOnTheirHub(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	openDriveFile(tt, st, pg, "a.md")
	file := filepath.Join(t.TempDir(), "spec.txt")
	if err := os.WriteFile(file, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	var pick func(string)
	pg.OnBrowseFile = func(cb func(string)) { pick = cb }
	click(t, tt, "Upload")
	volumes := st.DriveVolumes
	st.SwitchToHub(state.HubProfileView{ID: "b"})
	st.DriveVolumes = volumes
	pick(file)
	if n := len(bk.callsFor(protocol.MethodDriveWrite)); n != 0 {
		t.Errorf("%d files uploaded to the other hub", n)
	}
	if n := len(st.Toasts); n == 0 || st.Toasts[n-1].Title != "Upload failed" {
		t.Errorf("it doesn't say so: %+v", st.Toasts)
	}
}

// Unsaved edits of a file that is gone stay in sight, and saving makes it anew,
// but doesn't replace one that is there again.
func TestDriveDraftOfAFileThatIsGone(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	openDriveFile(tt, st, pg, "b.md")
	typeInDrive(tt, pg, "mine")
	delete(bk.files, "b.md")
	i := slices.IndexFunc(st.DriveVolumes, func(v protocol.DriveVolume) bool { return v.ID == "vol-user-1" })
	st.DriveVolumes[i].CurrentVersion++
	st.Touch(state.DomainData)
	tt.Frame()
	openDriveFile(tt, st, pg, "a.md")
	wantText := func(want string, shown bool) {
		t.Helper()
		if tt.HasText(want) != shown {
			t.Errorf("%q shown %v, want %v; %q", want, !shown, shown, tt.Texts())
		}
	}
	wantText("Not there any more", true)
	openDriveFile(tt, st, pg, "b.md")
	pg.Drive.FetchFile(st, "vol-user-1", "b.md", true) // It says that there is none.
	tt.Frame()
	if got := pg.Drive.EditorState.Buffer.String(); got != "mine" {
		t.Fatalf("shows %q", got)
	}
	bk.files["b.md"] = "theirs"
	pg.Drive.FetchVolume(st, "vol-user-1", true) // It hears of that one, too.
	tt.Frame()
	wantText("Not there any more", false)
	click(t, tt, "Save Version")
	if st.Modal == nil || bk.files["b.md"] != "theirs" {
		t.Fatalf("replaced a new file: %q", bk.files)
	}
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	delete(bk.files, "b.md")
	pg.Drive.FetchVolume(st, "vol-user-1", true)
	tt.Frame()
	click(t, tt, "Save Version")
	if bk.files["b.md"] != "mine" {
		t.Fatalf("saved %q", bk.files)
	}
	wantText("Not there any more", false)
}
