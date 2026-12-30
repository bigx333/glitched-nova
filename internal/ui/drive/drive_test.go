package drive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// fakeHub has one volume, with one more file in each version.
type fakeHub struct {
	state.BaseBackend
	version int
	fail    error
	calls   int
	during  func(method string) // while a call is answered
	writes  []protocol.DriveWriteParams
	text    string   // of every file, and its digest
	made    []string // files that are there, too
	full    bool     // every name is taken
}

func (h *fakeHub) Call(_ context.Context, method string, params, result any) error {
	h.calls++
	var answer any
	switch method {
	case protocol.MethodDriveTree:
		res := protocol.DriveTreeResult{}
		for i := range h.version {
			res.Entries = append(res.Entries, protocol.DriveEntry{Path: fmt.Sprintf("%d.md", i+1), Size: 1})
		}
		for _, p := range h.made {
			res.Entries = append(res.Entries, protocol.DriveEntry{Path: p})
		}
		answer = res
	case protocol.MethodDriveVersions:
		res := protocol.DriveVersionsResult{}
		for i := range h.version {
			res.Versions = append(res.Versions, protocol.DriveVersion{Version: i + 1})
		}
		answer = res
	case protocol.MethodDriveRestore:
		h.version++
		answer = h.volume()
	case protocol.MethodDriveRead:
		answer = protocol.FileContent{Content: h.text, SHA256: h.text}
	case protocol.MethodDriveWrite:
		p := params.(protocol.DriveWriteParams)
		if (h.full || slices.Contains(h.made, p.Path)) && p.BaseSHA256 != nil && *p.BaseSHA256 == "" {
			return protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		}
		h.writes = append(h.writes, p)
		h.text = p.Content
		h.version++
		answer = protocol.DriveEntry{Path: p.Path, SHA256: p.Content}
	case protocol.MethodDriveSyncMount:
		answer = protocol.DriveSyncMountResult{Path: "/drive", Mounted: true}
	}
	fail := h.fail
	if h.during != nil {
		h.during(method)
	}
	if fail != nil {
		return fail
	}
	if result == nil {
		return nil
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, result)
}

func (h *fakeHub) volume() protocol.DriveVolume {
	return protocol.DriveVolume{ID: "vol", Name: "Vol", CurrentVersion: h.version}
}

// write makes a newer version and tells of it.
func (h *fakeHub) write(st *state.AppState) {
	h.version++
	st.DriveVolumes = []protocol.DriveVolume{h.volume()}
	st.Touch(state.DomainData)
}

func follow(t *testing.T, hub *fakeHub) (*state.AppState, *State, func()) {
	t.Helper()
	st, ds := state.NewAppState(hub), New()
	st.DriveVolumes = []protocol.DriveVolume{hub.volume()}
	var tt *ui.Tester
	show := func() {
		if tt == nil {
			tt = ui.NewTester(func() { ds.Follow(st, func() string { return "vol" }) }, 100, 100)
		}
		tt.Frame()
		tt.Frame()
	}
	return st, ds, show
}

func (ds *State) check(t *testing.T, st *state.AppState, hub *fakeHub) {
	t.Helper()
	vol, _ := VolumeByID(st, "vol")
	if n, v := len(ds.Entries["vol"]), len(ds.Versions["vol"]); n != hub.version || v != hub.version || vol.CurrentVersion != hub.version || vol.FileCount != hub.version || ds.Loading(st, "vol") {
		t.Errorf("%d files, %d versions, volume %+v, loading %v; the hub is at %d", n, v, vol, ds.Loading(st, "vol"), hub.version)
	}
}

// A write between the two answers of a load, the first one too, is noticed.
func TestVolumeIsReadAgainAfterAWriteMeanwhile(t *testing.T) {
	for _, method := range []string{protocol.MethodDriveVersions, protocol.MethodDriveTree} {
		hub := &fakeHub{version: 2}
		st, ds, show := follow(t, hub)
		hub.during = func(got string) {
			if got == method {
				hub.during = nil
				hub.write(st)
			}
		}
		show()
		ds.check(t, st, hub)
	}
}

// An answer that comes after that of a later load doesn't count.
func TestLateLoadDoesNotCount(t *testing.T) {
	hub := &fakeHub{version: 2}
	st, ds, show := follow(t, hub)
	show()
	hub.during = func(method string) {
		if method == protocol.MethodDriveTree {
			hub.during = nil
			hub.version++
			ds.FetchVolume(st, "vol", true)
		}
	}
	ds.FetchVolume(st, "vol", true)
	ds.check(t, st, hub)
	// Nor does its failure.
	hub.fail = errors.New("away")
	hub.during = func(string) {
		hub.during, hub.fail = nil, nil
		ds.FetchVolume(st, "vol", true)
	}
	ds.FetchVolume(st, "vol", true)
	if ds.Trouble["vol"] != "" {
		t.Errorf("a late failure counts: %q", ds.Trouble["vol"])
	}
	calls := hub.calls
	show()
	if hub.calls != calls {
		t.Errorf("read %d times more though nothing is newer", hub.calls-calls)
	}
}

// A volume that couldn't be read is read once more on a new connection, also if
// the answer of the old one comes after that is made.
func TestFailedVolumeIsReadOnANewConnection(t *testing.T) {
	for _, late := range []bool{false, true} {
		hub := &fakeHub{version: 2, fail: errors.New("away")}
		st, ds, show := follow(t, hub)
		connect := func() { hub.fail = nil; st.NoteEventStreamStarted() }
		if late {
			hub.fail = nil
			show()
			hub.fail = errors.New("away")
			hub.during = func(string) { hub.during = nil; connect() }
			ds.FetchVolume(st, "vol", true)
		} else {
			show()
			if ds.Trouble["vol"] == "" {
				t.Fatal("it doesn't say why")
			}
			connect()
			show()
		}
		ds.check(t, st, hub)
		if ds.Trouble["vol"] != "" {
			t.Errorf("late %v: still %q", late, ds.Trouble["vol"])
		}
	}
	// While the hub refuses, it is asked once per connection.
	hub := &fakeHub{version: 2, fail: errors.New("no")}
	st, _, show := follow(t, hub)
	show()
	st.NoteEventStreamStarted()
	show()
	if hub.calls != 4 {
		t.Errorf("%d calls, want two loads of two", hub.calls)
	}
}

// Restoring drops the edits that the user gave up, and no others.
func TestRestoreKeepsWhatIsTypedMeanwhile(t *testing.T) {
	hub := &fakeHub{version: 2}
	st, ds, show := follow(t, hub)
	show()
	open := func(p, typed string) *OpenFile {
		of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "digest"}
		ds.Open[ReadKey("vol", p)] = of
		if typed != "" {
			of.Buffer.Set(typed)
		}
		return of
	}
	open("1.md", "given up")
	more, later := open("2.md", "given up"), open("3.md", "")
	open("4.md", "")
	back := open("5.md", "given up")
	hub.during = func(method string) {
		if method == protocol.MethodDriveRestore {
			more.Buffer.Set("typed on")
			later.Buffer.Set("typed meanwhile")
			back.Buffer.Set("old") // as it was saved
		}
	}
	ds.AskRestore(st, "vol", 1)
	if st.Modal == nil {
		t.Fatal("it doesn't ask")
	}
	st.Modal.OnConfirm()
	if ds.Open[ReadKey("vol", "1.md")] != nil || ds.Open[ReadKey("vol", "4.md")] != nil {
		t.Error("what was given up is still there")
	}
	for p, of := range map[string]*OpenFile{"2.md": more, "3.md": later, "5.md": back} {
		if ds.Modified("vol", p) != of || of.Base != "digest" {
			t.Errorf("%s: what was typed meanwhile is gone", p)
		}
	}
}

// The mount path that couldn't be asked for is asked for on a new connection.
func TestMountIsAskedForOnANewConnection(t *testing.T) {
	hub := &fakeHub{fail: errors.New("away")}
	st := state.NewAppState(hub)
	st.Threads = []protocol.Thread{{ID: "th"}}
	var m *Mount
	tt := ui.NewTester(func() { m = NewMount(st, func() string { return "th" }, func() {}) }, 100, 100)
	tt.Frame()
	if m.Path.Peek() != "" || m.Busy.Peek() {
		t.Fatalf("path %q, busy %v", m.Path.Peek(), m.Busy.Peek())
	}
	hub.fail = nil
	st.NoteEventStreamStarted()
	tt.Frame()
	calls := hub.calls
	if m.Path.Peek() != "/drive" {
		t.Fatal("the path still isn't known")
	}
	st.NoteEventStreamStarted()
	tt.Frame()
	if hub.calls != calls {
		t.Error("a known path is asked for again")
	}
}

// A file is saved once at a time, so that the next save begins from what the last
// one left there.
func TestSavesOfAFileAreOneAfterTheOther(t *testing.T) {
	hub := &fakeHub{version: 1, text: "one"}
	st, ds, show := follow(t, hub)
	show()
	of := &OpenFile{Buffer: editor.NewBuffer("one"), Base: "one"}
	ds.Open[ReadKey("vol", "1.md")] = of
	save := func() { ds.Save(st, "vol", "1.md", func(string) {}) }
	of.Buffer.Set("two")
	hub.during = func(method string) {
		if method != protocol.MethodDriveWrite {
			return
		}
		hub.during = nil
		of.Buffer.Set("three")
		if !ds.Changing("vol", "1.md")() || ds.Changing("vol", "2.md")() {
			t.Error("it doesn't say which file is being saved")
		}
		save()
	}
	save()
	if len(hub.writes) != 1 || ds.Modified("vol", "1.md") != of {
		t.Fatalf("%d writes, modified %v", len(hub.writes), of.Buffer.Modified())
	}
	save()
	if len(hub.writes) != 2 || hub.writes[1].Content != "three" || *hub.writes[1].BaseSHA256 != "two" || of.Buffer.Modified() {
		t.Errorf("wrote %+v", hub.writes)
	}
}

// What the first hub was asked is asked again back on it, as its answer was
// dropped on the next one.
func TestReadsBeginAgainBackOnTheirHub(t *testing.T) {
	hub := &fakeHub{version: 2, text: "text"}
	st, ds, show := follow(t, hub)
	ds.SelectedPath.Set("1.md")
	key := ReadKey("vol", "1.md")
	leave := func(method, held string, times int) {
		if method != held {
			return
		}
		hub.during = nil
		for range times {
			st.ResetForHubSwitch()
		}
		st.DriveVolumes = []protocol.DriveVolume{hub.volume()}
	}
	for _, held := range []string{protocol.MethodDriveTree, protocol.MethodDriveRead} {
		hub.during = func(method string) { leave(method, held, 2) }
		show()
		st.Touch(state.DomainData, state.DomainConnection)
		show()
		ds.check(t, st, hub)
		if ds.Contents["vol"]["1.md"] != "text" || ds.Loading(st, key) {
			t.Errorf("%s: the file is %q, loading %v", held, ds.Contents["vol"]["1.md"], ds.Loading(st, key))
		}
		hub.version++ // to be read again in the next round
		hub.text = "text"
		delete(ds.Contents, "vol")
		hub.write(st)
	}
}

// What was read before the file changed doesn't take the place of the change.
func TestLateReadDoesNotCount(t *testing.T) {
	key := ReadKey("vol", "1.md")
	for name, tc := range map[string]struct {
		change func(*fakeHub, *state.AppState, *State)
		want   string
	}{
		"a save": {func(hub *fakeHub, st *state.AppState, ds *State) {
			// That there is a newer version isn't heard of yet.
			hub.during = func(string) { hub.during, hub.fail = nil, errors.New("away") }
			ds.Write(st, "vol", "1.md", "saved", "", nil, nil, nil)
		}, "saved"},
		"another client": {func(hub *fakeHub, st *state.AppState, _ *State) {
			hub.text = "new"
			hub.write(st)
		}, "new"},
		"a restore": {func(hub *fakeHub, st *state.AppState, ds *State) {
			hub.text = "older"
			ds.Restore(st, &protocol.DriveVolume{ID: "vol"}, 1, nil)
		}, "older"},
	} {
		hub := &fakeHub{version: 1, text: "old"}
		st, ds, show := follow(t, hub)
		show()
		hub.during = func(string) { hub.during = nil; tc.change(hub, st, ds) }
		ds.FetchFile(st, "vol", "1.md", false)
		ds.FetchFile(st, "vol", "1.md", false) // as it is shown again
		if got := ds.Contents["vol"]["1.md"]; got != tc.want || ds.Loading(st, key) {
			t.Errorf("%s: shows %q, loading %v", name, got, ds.Loading(st, key))
		}
	}
}

// Deleting a file drops the edits that the user gave up, and no others.
func TestDeleteKeepsWhatIsTypedMeanwhile(t *testing.T) {
	for _, text := range []string{"", "typed on", "old"} { // the last as it was saved
		typed := text != ""
		hub := &fakeHub{version: 1}
		st, ds, show := follow(t, hub)
		show()
		of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "old"}
		ds.Open[ReadKey("vol", "1.md")] = of
		of.Buffer.Set("given up")
		hub.during = func(method string) {
			if typed && method == protocol.MethodDriveDelete {
				of.Buffer.Set(text)
			}
		}
		left := false
		ds.AskDelete(st, "vol", "1.md", false, func() { left = true })
		if st.Modal == nil {
			t.Fatal("it doesn't ask")
		}
		st.Modal.OnConfirm()
		if left == typed || (ds.Modified("vol", "1.md") == of) != typed {
			t.Errorf("typed %q: left the file %v, still open %v", text, left, ds.Modified("vol", "1.md") == of)
		}
	}
}

// A file is deleted on the hub it was asked on, and an answer that comes after a
// switch to another one changes nothing there.
func TestDeleteStaysOnItsHub(t *testing.T) {
	first, next := &fakeHub{version: 1}, &fakeHub{version: 1}
	st, ds, show := follow(t, first)
	show()
	first.during = func(method string) {
		if method == protocol.MethodDriveDelete {
			st.ResetForHubSwitch()
			st.Backend = next
		}
	}
	files, calls, toasts, left := len(ds.Entries["vol"]), first.calls, len(st.Toasts), false
	ds.AskDelete(st, "vol", "1.md", false, func() { left = true })
	if first.calls != calls+1 || next.calls != 0 {
		t.Errorf("%d calls to the first hub, %d to the next", first.calls-calls, next.calls)
	}
	if left || len(ds.Entries["vol"]) != files || len(st.Toasts) != toasts || ds.Changing("vol", "1.md")() {
		t.Errorf("a late answer counts: left %v, %d files, toasts %+v", left, len(ds.Entries["vol"]), st.Toasts)
	}
}

// A volume that couldn't be read is read once it is shown again, if the
// connection was made anew while another one was.
func TestFailedVolumeIsReadWhenShownAgain(t *testing.T) {
	hub := &fakeHub{version: 2, fail: errors.New("away")}
	st, ds, _ := follow(t, hub)
	active := ui.NewSignal("vol")
	tt := ui.NewTester(func() { ds.Follow(st, active.Get) }, 100, 100)
	tt.Frame()
	active.Set("")
	tt.Frame()
	hub.fail = nil
	st.NoteEventStreamStarted()
	tt.Frame()
	active.Set("vol")
	tt.Frame()
	ds.check(t, st, hub)
	if ds.Trouble["vol"] != "" {
		t.Errorf("still %q", ds.Trouble["vol"])
	}
}

// A copy beside a file takes no name that unsaved edits have.
func TestKeepBothLeavesOtherDraftsAlone(t *testing.T) {
	hub := &fakeHub{version: 1, text: "theirs"}
	st, ds, show := follow(t, hub)
	show()
	draft := func(name, text string) *OpenFile {
		of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "old"}
		of.Buffer.Set(text)
		ds.Open[ReadKey("vol", name)] = of
		return of
	}
	draft("1.md", "mine")
	other := draft("1-2.md", "another draft") // of a file that is gone
	hub.fail = protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
	to := ""
	ds.Save(st, "vol", "1.md", func(name string) { to = name })
	hub.fail = nil
	if st.Modal == nil {
		t.Fatal("it doesn't ask")
	}
	st.Modal.OnAlt()
	if to != "1-3.md" || ds.Modified("vol", "1-2.md") != other || other.Buffer.String() != "another draft" {
		t.Errorf("the copy is %q, the other draft %q", to, other.Buffer.String())
	}
}

// Another client's change that is told of before the answer to a save shows after it.
func TestSaveDoesNotHideANewerChange(t *testing.T) {
	hub := &fakeHub{version: 1, text: "old"}
	st, ds, show := follow(t, hub)
	show()
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			hub.text = "theirs"
			hub.write(st)
		}
	}
	ds.Write(st, "vol", "1.md", "mine", "", nil, nil, nil)
	if got := ds.Contents["vol"]["1.md"]; got != "theirs" || ds.Loading(st, ReadKey("vol", "1.md")) {
		t.Errorf("shows %q", got)
	}
}

// A new file has the name that the hub gives it, however it is written.
func TestNamesAreAsTheHubKeepsThem(t *testing.T) {
	for _, name := range []string{`notes\plan.md`, " /notes/plan.md ", "notes//plan.md", "/ notes/plan.md/ "} {
		hub := &fakeHub{version: 1}
		st, ds, show := follow(t, hub)
		show()
		to := ""
		ds.Add(st, "vol", name, "", func(name string) { to = name })
		if to != "notes/plan.md" || len(hub.writes) != 1 || hub.writes[0].Path != to || !ds.ReadFetched[ReadKey("vol", to)] {
			t.Errorf("%q opens %q; wrote %+v", name, to, hub.writes)
		}
	}
}

// Files of one name that are uploaded at the same time all arrive.
func TestUploadsOfOneName(t *testing.T) {
	hub := &fakeHub{version: 1}
	st, ds, show := follow(t, hub)
	show()
	upload := func(text string) { ds.Upload(st, "vol", "a.md", []byte(text), func(string) {}) }
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			upload("second")
		}
	}
	upload("first")
	if len(hub.writes) != 2 || hub.writes[0].Path != "uploads/a.md" || hub.writes[1].Path != "uploads/a-2.md" || hub.writes[1].Content != "second" {
		t.Errorf("wrote %+v", hub.writes)
	}
}

// A text that is as it was before a save began is unsaved until the save is over:
// it may have replaced it.
func TestUndoWhileSavingIsKept(t *testing.T) {
	hub := &fakeHub{version: 1, text: "old"}
	st, ds, show := follow(t, hub)
	show()
	of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "old"}
	ds.Open[ReadKey("vol", "1.md")] = of
	of.Buffer.Set("new")
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			of.Buffer.Set("old")
			if ds.OnlyDrafts().Modified("vol", "1.md") != of {
				t.Error("it is gone when the hub is left")
			}
		}
	}
	ds.Save(st, "vol", "1.md", nil)
	if ds.Modified("vol", "1.md") != of {
		t.Error("it is gone after the save")
	}
	if of.Buffer.Set("new"); of.Modified() {
		t.Error("the saved text is unsaved")
	}
}

// Keep Both makes a copy also if the file that was gone is there again.
func TestKeepBothOfAFileMadeAgain(t *testing.T) {
	for _, asked := range []bool{false, true} { // made again before the question, or after it
		hub := &fakeHub{version: 1, text: "theirs"}
		st, ds, show := follow(t, hub)
		show()
		of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "old"}
		of.Buffer.Set("mine")
		ds.Open[ReadKey("vol", "gone.md")] = of
		if asked {
			hub.fail = protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
		} else {
			hub.made = []string{"gone.md", "gone-2.md"}
		}
		to := ""
		ds.Save(st, "vol", "gone.md", func(name string) { to = name })
		if st.Modal == nil {
			t.Fatal("it doesn't ask")
		}
		if hub.fail = nil; asked {
			ds.FetchVolume(st, "vol", true)
			if !ds.Gone("vol", "gone.md") {
				t.Fatal("it isn't gone")
			}
			hub.made = []string{"gone.md", "gone-2.md"}
		}
		st.Modal.OnAlt()
		if to != "gone-3.md" || len(ds.Open) != 1 || ds.Open[ReadKey("vol", to)] == nil {
			t.Errorf("asked %v: the copy is %q; %d files are open", asked, to, len(ds.Open))
		}
	}
}

// conflict has the user asked about a save of 1.md, whose text is mine.
func conflict(t *testing.T) (*fakeHub, *state.AppState, *State, *OpenFile, *string) {
	t.Helper()
	return conflictOf(t, "mine")
}

func conflictOf(t *testing.T, mine string) (*fakeHub, *state.AppState, *State, *OpenFile, *string) {
	t.Helper()
	hub := &fakeHub{version: 1, text: "theirs"}
	st, ds, show := follow(t, hub)
	show()
	of := &OpenFile{Buffer: editor.NewBuffer("old"), Base: "old"}
	of.Buffer.Set(mine)
	ds.Open[ReadKey("vol", "1.md")] = of
	hub.fail = protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false)
	to := new(string)
	ds.Save(st, "vol", "1.md", func(name string) { *to = name })
	hub.fail = nil
	if st.Modal == nil {
		t.Fatal("it doesn't ask")
	}
	return hub, st, ds, of, to
}

// Keep Both gives up in the end if the hub refuses every name, and keeps the draft.
func TestKeepBothGivesUp(t *testing.T) {
	hub, st, ds, of, to := conflict(t)
	hub.full = true
	calls, toasts := hub.calls, len(st.Toasts)
	st.Modal.OnAlt()
	if n := hub.calls - calls; n != 10 || *to != "" || ds.Modified("vol", "1.md") != of || len(st.Toasts) != toasts+1 {
		t.Errorf("%d calls, the copy is %q, toasts %+v", n, *to, st.Toasts)
	}
}

// Edits that were discarded while their copy was written don't take along what was
// typed since.
func TestKeepBothLeavesWhatIsTypedAfterDiscard(t *testing.T) {
	hub, st, ds, _, to := conflict(t)
	key := ReadKey("vol", "1.md")
	later := &OpenFile{Buffer: editor.NewBuffer("theirs"), Base: "theirs"}
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			delete(ds.Open, key)
			later.Buffer.Set("typed later")
			ds.Open[key] = later
		}
	}
	st.Modal.OnAlt()
	if ds.Modified("vol", "1.md") != later || *to != "" {
		t.Errorf("what was typed later is open: %v; it went to %q", ds.Open[key] == later, *to)
	}
	if len(hub.writes) == 0 || hub.writes[len(hub.writes)-1].Path != "1-2.md" {
		t.Errorf("wrote %+v", hub.writes)
	}
}

// The copy can be opened before the hub answers that it made it. No text that was
// typed there or in the first file is lost.
func TestKeepBothWithTheCopyOpenAlready(t *testing.T) {
	for _, tc := range []struct{ first, copy, wantFirst, wantCopy string }{
		{"mine", "typed in the copy", "", "typed in the copy"},
		{"mine, and more", "typed in the copy", "mine, and more", "typed in the copy"},
		{"mine, and more", "mine", "mine, and more", ""},
		{"mine", "mine", "", ""},
		{"mine, and more", "", "", "mine, and more"}, // it isn't open
	} {
		hub, st, ds, of, to := conflict(t)
		first, second := ReadKey("vol", "1.md"), ReadKey("vol", "1-2.md")
		c := &OpenFile{Buffer: editor.NewBuffer("mine"), Base: "mine"}
		hub.during = func(method string) {
			if method == protocol.MethodDriveWrite {
				hub.during = nil
				of.Buffer.Set(tc.first)
				if tc.copy != "" {
					ds.Open[second] = c
					c.Buffer.Set(tc.copy)
				}
			}
		}
		st.Modal.OnAlt()
		text := func(name string) string {
			if of := ds.Modified("vol", name); of != nil {
				return of.Buffer.String()
			}
			return ""
		}
		if text("1.md") != tc.wantFirst || text("1-2.md") != tc.wantCopy || (ds.Open[second] == c) != (tc.copy != "") {
			t.Errorf("%+v: unsaved are %q and %q; the copy that was open still is: %v", tc, text("1.md"), text("1-2.md"), ds.Open[second] == c)
		}
		if moves := tc.wantFirst == ""; moves != (*to == "1-2.md") || moves != (ds.Open[first] == nil) {
			t.Errorf("%+v: went to %q", tc, *to)
		}
	}
}

// A file that is gone by the time of Keep Both is made anew, and is edited on.
func TestKeepBothOfAFileThatIsGone(t *testing.T) {
	hub, st, ds, of, to := conflict(t)
	ds.Entries["vol"] = nil
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			of.Buffer.Set("mine, and more")
		}
	}
	st.Modal.OnAlt()
	if hub.writes[len(hub.writes)-1].Path != "1.md" || *to != "1.md" || ds.Modified("vol", "1.md") == nil || of.Buffer.String() != "mine, and more" {
		t.Errorf("wrote %+v, went to %q", hub.writes, *to)
	}
	if of.Buffer.Set("mine"); ds.Modified("vol", "1.md") != nil {
		t.Error("the saved text is unsaved")
	}
}

// Other line ends are another text.
func TestKeepBothKeepsNewLineEnds(t *testing.T) {
	hub, st, ds, of, to := conflictOf(t, "one\ntwo\n")
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			ds.Open[ReadKey("vol", "1-2.md")] = &OpenFile{Buffer: editor.NewBuffer("one\ntwo\n"), Base: "one\ntwo\n"}
			of.Buffer = editor.NewBuffer("one\r\ntwo\r\n")
		}
	}
	st.Modal.OnAlt()
	if ds.Open[ReadKey("vol", "1.md")] != of || *to != "" {
		t.Errorf("the text with new line ends is gone, and it went to %q", *to)
	}
}

// What is open under the name of a file that was written keeps the version that it
// began from, unless it is what was written.
func TestWriteLeavesTheBaseOfOthers(t *testing.T) {
	for _, began := range []string{"a newer copy", "a file that was gone"} {
		hub, st, ds, _, _ := conflict(t)
		c := &OpenFile{Buffer: editor.NewBuffer(began), Base: began}
		open := func() { ds.Open[ReadKey("vol", "1-2.md")] = c }
		if began != "a newer copy" {
			open() // without edits, so its name is free
		}
		hub.during = func(method string) {
			if method == protocol.MethodDriveWrite {
				hub.during = nil
				hub.made = []string{"1-2.md"}
				open()
				c.Buffer.Set("edited")
			}
		}
		st.Modal.OnAlt()
		if n := len(hub.writes); hub.writes[n-1].Path != "1-2.md" {
			t.Fatalf("wrote %+v", hub.writes)
		}
		ds.Save(st, "vol", "1-2.md", func(string) {})
		if w := hub.writes[len(hub.writes)-1]; w.Content != "edited" || w.BaseSHA256 == nil || *w.BaseSHA256 != began {
			t.Errorf("%s: saved %+v, and its base is %q", began, w, c.Base)
		}
		if ds.Modified("vol", "1-2.md") != nil || c.Base != "edited" {
			t.Errorf("%s: after the save it is of %q", began, c.Base)
		}
	}
}

// Until the hub has answered to Keep Both, the first file isn't saved again: the two
// answers would be of one text. It can be typed in.
func TestKeepBothIsTheOnlyWrite(t *testing.T) {
	hub, st, ds, of, to := conflict(t)
	writes := len(hub.writes)
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			of.Buffer.Set("typed since")
			if !ds.Changing("vol", "1.md")() || !ds.Changing("vol", "1-2.md")() {
				t.Error("one of the files can be saved")
			}
			ds.Save(st, "vol", "1.md", nil)
		}
	}
	st.Modal.OnAlt()
	if n := len(hub.writes) - writes; n != 1 || hub.text != "mine" {
		t.Errorf("%d writes, the last of %q", n, hub.text)
	}
	if c := ds.Modified("vol", "1-2.md"); *to != "1-2.md" || c == nil || c.Buffer.String() != "typed since" {
		t.Errorf("went to %q; unsaved is %+v", *to, c)
	}
	if ds.Changing("vol", "1.md")() || ds.Changing("vol", "1-2.md")() {
		t.Error("a file is busy after the answer")
	}

	// Nor does Keep Both begin while the first file is saved.
	hub, st, ds, _, _ = conflict(t)
	writes = len(hub.writes)
	hub.during = func(method string) {
		if method == protocol.MethodDriveWrite {
			hub.during = nil
			st.Modal.OnAlt()
		}
	}
	st.Modal.OnConfirm()
	if n := len(hub.writes) - writes; n != 1 || hub.writes[writes].Path != "1.md" || ds.Modified("vol", "1.md") != nil {
		t.Errorf("wrote %+v", hub.writes[writes:])
	}
}
