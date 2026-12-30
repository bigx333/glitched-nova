package pages_test

import (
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
		st.ResetForHubSwitch()
		st.ActiveHub.ID, st.DriveVolumes = id, volumes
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
