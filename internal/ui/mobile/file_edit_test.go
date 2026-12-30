package mobile

import (
	"cmp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/state"
)

func openThreadFile(tt *ui.Tester, sh *Shell, name string) *openFile {
	sh.openFile("th-1", name, 1)
	advanceFrames(tt, 200*time.Millisecond)
	return sh.openedFiles[sh.Page.ID]
}

func typeInFile(tt *ui.Tester, f *openFile, text string) {
	f.code.Buffer.Set(text)
	advanceFrames(tt, 200*time.Millisecond)
}

func unsavedFile(sh *Shell, name string) *editedFile {
	for _, d := range perHub(sh, newFilesUI).open {
		if d.at.path == name && d.Modified() {
			return d
		}
	}
	return nil
}

func TestEditAThreadsFile(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	hub.files["go.mod"] = "module capy\r\n"
	f := openThreadFile(tt, sh, "go.mod")
	wantNoTexts(t, tt, "Discard")
	typeInFile(tt, f, f.code.Buffer.String()+"go 1.27\n")

	// The text is there after a look elsewhere, and the file is easy to find.
	sh.openFiles("th-1")
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Not saved")
	sh.trail = nil // as after more pages than back leads to
	sh.openPage(filesPage, fileAt{thread: "th-1", path: "docs"}.id())
	advanceFrames(tt, 200*time.Millisecond)
	if f = openThreadFile(tt, sh, "go.mod"); f.code.Buffer.String() != "module capy\ngo 1.27\n" {
		t.Fatalf("shows %q", f.code.Buffer.String())
	}
	hub.saving = func() { f.code.Buffer.Set("typed on") }
	press(t, tt, "Save")
	if got := hub.files["go.mod"]; got != "module capy\r\ngo 1.27\r\n" {
		t.Errorf("saved %q", got)
	}
	if w := hub.writes[0]; w.RootPath == "" || w.ExpectedSHA != digest("module capy\r\n") {
		t.Errorf("wrote %+v", w)
	}
	if unsavedFile(sh, "go.mod") == nil {
		t.Error("what was typed meanwhile counts as saved")
	}
	press(t, tt, "Save") // from the version that it saved itself
	if hub.files["go.mod"] != "typed on" || unsavedFile(sh, "go.mod") != nil || st.Modal != nil {
		t.Errorf("saved %q, asks %v", hub.files["go.mod"], st.Modal)
	}
	wantNoTexts(t, tt, "Discard")

	typeInFile(tt, f, "a mistake")
	press(t, tt, "Discard")
	st.Modal.OnConfirm()
	advanceFrames(tt, 200*time.Millisecond)
	if f.code.Buffer.String() != "typed on" || f.code.ReadOnly || unsavedFile(sh, "go.mod") != nil {
		t.Errorf("after Discard it shows %q", f.code.Buffer.String())
	}
}

// A file that has changed is only replaced if the user says so.
func TestThreadsFileHasChanged(t *testing.T) {
	const name = "docs/plan.md"
	begin := func(t *testing.T) (*filesHub, *state.AppState, *Shell, *ui.Tester, *openFile) {
		hub, st, sh, tt := filesPhone(t)
		f := openThreadFile(tt, sh, name)
		typeInFile(tt, f, "mine")
		hub.files[name] = "theirs"
		press(t, tt, "Reload file") // the text stays, and with it what it began from
		press(t, tt, "Save")
		if hub.files[name] != "theirs" || f.code.Buffer.String() != "mine" || st.Modal == nil {
			t.Fatalf("the file is %q, the text %q, asks %v", hub.files[name], f.code.Buffer.String(), st.Modal != nil)
		}
		return hub, st, sh, tt, f
	}
	t.Run("replace", func(t *testing.T) {
		hub, st, sh, _, _ := begin(t)
		st.Modal.OnConfirm()
		if hub.files[name] != "mine" || unsavedFile(sh, name) != nil {
			t.Errorf("the file is %q", hub.files[name])
		}
	})
	t.Run("keep both", func(t *testing.T) {
		hub, st, sh, tt, f := begin(t)
		hub.files["docs/plan-2.md"] = "another"
		hub.saving = func() { f.code.Buffer.Set("mine, and more") }
		st.Modal.OnAlt()
		advanceFrames(tt, 200*time.Millisecond)
		if hub.files[name] != "theirs" || hub.files["docs/plan-2.md"] != "another" || hub.files["docs/plan-3.md"] != "mine" {
			t.Errorf("the files are %q, %q and %q", hub.files[name], hub.files["docs/plan-2.md"], hub.files["docs/plan-3.md"])
		}
		wantTexts(t, tt, "Your text is in docs/plan-3.md")
		// What was typed since is in no file yet, so it stays.
		if d := unsavedFile(sh, name); sh.shownFile().path != name || d == nil || f.code.Buffer.String() != "mine, and more" {
			t.Fatalf("%s shows %q", sh.shownFile().path, f.code.Buffer.String())
		}
		perHub(sh, newFilesUI).save(st, unsavedFile(sh, name), func() {})
		st.Modal.OnAlt()
		if hub.files["docs/plan-4.md"] != "mine, and more" {
			t.Errorf("the second copy is %q", hub.files["docs/plan-4.md"])
		}
	})
	t.Run("keep both, and nothing typed since", func(t *testing.T) {
		_, st, sh, tt, f := begin(t)
		st.Modal.OnAlt()
		advanceFrames(tt, 200*time.Millisecond)
		if sh.shownFile().path != name || unsavedFile(sh, name) != nil || f.code.Buffer.String() != "theirs" {
			t.Errorf("%s shows %q", sh.shownFile().path, f.code.Buffer.String())
		}
	})
	t.Run("discarded while its copy is written", func(t *testing.T) {
		hub, st, sh, _, _ := begin(t)
		u, key := perHub(sh, newFilesUI), sh.openedFiles[sh.Page.ID].slot()
		later := &editedFile{OpenFile: drive.OpenFile{Buffer: fileBuffer(name, "later")}, at: u.open[key].at, from: u.open[key].from}
		hub.saving = func() { u.open[key] = later }
		st.Modal.OnAlt()
		if u.open[key] != later || sh.shownFile().path != name {
			t.Error("the end of the copy takes along what was opened since")
		}
	})
}

// A file that is gone is made anew, but doesn't replace one that is there again.
func TestThreadsFileIsGone(t *testing.T) {
	const name = "docs/plan.md"
	for _, again := range []bool{false, true} {
		hub, st, sh, tt := filesPhone(t)
		f := openThreadFile(tt, sh, name)
		typeInFile(tt, f, "mine")
		delete(hub.files, name)
		press(t, tt, "Reload file")
		wantTexts(t, tt, "This file isn't there any more. Save makes it anew.")
		if again {
			hub.files[name] = "theirs"
		}
		press(t, tt, "Save")
		if again != (st.Modal != nil) || again != (hub.files[name] == "theirs") || again != (unsavedFile(sh, name) != nil) {
			t.Errorf("again %v: the file is %q, asks %v", again, hub.files[name], st.Modal != nil)
		}
		if !again {
			wantNoTexts(t, tt, "This file isn't there any more. Save makes it anew.")
		}
	}
}

// Unsaved text stays with its hub, and a save goes to no other one.
func TestThreadsFileStaysOnItsHub(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	st.ActiveHub.ID = "a"
	st.Notify()
	tt.Frame()
	threads, projects := st.Threads, st.Projects
	use := func(id string) {
		st.SwitchToHub(state.HubProfileView{ID: id})
		st.Threads, st.Projects = threads, projects
		st.Notify()
		advanceFrames(tt, 200*time.Millisecond)
	}
	f := openThreadFile(tt, sh, "go.mod")
	typeInFile(tt, f, "sent")
	toasts := len(st.Toasts)
	hub.saving = func() {
		f.code.Buffer.Set("sent, and typed on")
		use("b")
	}
	press(t, tt, "Save")
	if len(st.Toasts) != toasts || unsavedFile(sh, "go.mod") != nil {
		t.Errorf("the next hub has an unsaved text, or says %+v", st.Toasts)
	}
	use("a")
	if f = openThreadFile(tt, sh, "go.mod"); f.code.Buffer.String() != "sent, and typed on" || unsavedFile(sh, "go.mod") == nil {
		t.Errorf("back on its hub it shows %q", f.code.Buffer.String())
	}
}

// An open file stays the one that was read: that of a crew thread, also if its
// thread has one of the name by now, or has moved.
func TestThreadsFileIsSavedWhereItIs(t *testing.T) {
	const name = "docs/crew.md"
	hub, st, sh, tt := filesPhone(t)
	hub.crew = map[string]string{name: "text"}
	host := st.Threads[0].HostID
	addCrew(st)
	f := openThreadFile(tt, sh, name)
	wantTexts(t, tt, "From crew worktree: Crew", "crew-1/docs/crew.md")
	hub.files[name] = "text" // as the crew's work is merged
	press(t, tt, "Reload file")
	wantTexts(t, tt, "From crew worktree: Crew")
	for i, text := range []string{"mine", "mine again"} {
		typeInFile(tt, f, text)
		press(t, tt, "Reload file")
		press(t, tt, "Save")
		if w := hub.writes[i]; w.RootPath != crewFolder || w.HostID != f.from[0] || hub.crew[name] != text || hub.files[name] != "text" {
			t.Errorf("wrote %+v", w)
		}
		st.Threads[0].WorktreePath, st.Threads[0].HostID = "/srv/wt/moved", "host-2"
		st.Touch(state.DomainThreads)
		st.Toasts = nil // which are over the buttons
		st.Touch(state.DomainToasts)
		advanceFrames(tt, 200*time.Millisecond)
	}

	// The text stays if that folder is gone. Opened anew, the thread's own is found.
	typeInFile(tt, f, "kept")
	hub.err = &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "workspace fs: resolve root: no such file"}
	press(t, tt, "Reload file")
	wantTexts(t, tt, "The folder that this file was in isn't there any more.")
	press(t, tt, "Save")
	if d, last := unsavedFile(sh, name), st.Toasts[len(st.Toasts)-1]; d == nil || d.Buffer.String() != "kept" || !strings.HasPrefix(last.Body, "The folder") {
		t.Errorf("the text is gone: %+v", d)
	}
	hub.err = nil
	delete(perHub(sh, newFilesUI).open, f.slot())
	st.Threads[0].WorktreePath, st.Threads[0].HostID = "", host
	sh.openFile("th-1", name, 0)
	advanceFrames(tt, 200*time.Millisecond)
	own := sh.openedFiles[sh.Page.ID]
	if own.crew != "" || own.code.Buffer.String() != "text" {
		t.Fatalf("it is of the crew %q, and shows %q", own.crew, own.code.Buffer.String())
	}
	// Back on the crew's file, that is what is shown and edited.
	sh.goBack(st)
	advanceFrames(tt, 200*time.Millisecond)
	if f.code.Buffer.String() != "mine again" || f.code.ReadOnly || sh.openedFiles[sh.Page.ID] != f {
		t.Fatalf("shows %q", f.code.Buffer.String())
	}
	typeInFile(tt, f, "mine at last")
	press(t, tt, "Save")
	if hub.crew[name] != "mine at last" || hub.files[name] != "text" {
		t.Errorf("the crew has %q, and the thread %q", hub.crew[name], hub.files[name])
	}
}

// A file that is open when its thread moves is saved where it was, and says so.
func TestThreadsFileIsLeftBehind(t *testing.T) {
	const name, left = "docs/plan.md", "This thread has moved. This file is still in its old folder."
	hub, st, sh, tt := filesPhone(t)
	hub.crew = map[string]string{"docs/crew.md": "text"}
	addCrew(st)
	was := st.Threads[0]
	move := func(host, folder string) {
		st.Threads[0].HostID, st.Threads[0].WorktreePath = host, folder
		st.Touch(state.DomainThreads)
		advanceFrames(tt, 200*time.Millisecond)
	}
	f := openThreadFile(tt, sh, name)
	from := f.from
	wantNoTexts(t, tt, left)
	for _, to := range [][2]string{{"host-2", was.WorktreePath}, {was.HostID, "/srv/wt/moved"}} {
		move(to[0], to[1])
		wantTexts(t, tt, left)
	}
	typeInFile(tt, f, "mine")
	press(t, tt, "Save")
	if w := hub.writes[0]; [2]string{w.HostID, w.RootPath} != from {
		t.Errorf("wrote %+v", w)
	}
	wantTexts(t, tt, left)
	move(was.HostID, was.WorktreePath)
	wantNoTexts(t, tt, left)

	// A crew thread's file is where that thread has it.
	openThreadFile(tt, sh, "docs/crew.md")
	move("host-2", "/srv/wt/moved")
	wantTexts(t, tt, "From crew worktree: Crew")
	wantNoTexts(t, tt, left)
}

// The files of one path in two folders are two files, each with its own text.
func TestTwoFilesOfOnePath(t *testing.T) {
	const name = "docs/crew.md"
	hub, st, sh, tt := filesPhone(t)
	hub.crew = map[string]string{name: "the crew's"}
	addCrew(st)
	crews := openThreadFile(tt, sh, name)
	hub.files[name] = "the thread's"
	sh.openFile("th-1", name, 2)
	advanceFrames(tt, 200*time.Millisecond)
	own := sh.openedFiles[sh.Page.ID]
	typeInFile(tt, own, "edited in the thread")
	sh.goBack(st)
	advanceFrames(tt, 200*time.Millisecond)
	if sh.openedFiles[sh.Page.ID] != crews || crews.code.Buffer.String() != "the crew's" || crews.code.ReadOnly {
		t.Fatalf("back on the crew's file it shows %q", crews.code.Buffer.String())
	}
	wantNoTexts(t, tt, "Discard")
	typeInFile(tt, crews, "edited in the crew's")

	// Each is in the list, and opens from there.
	for _, tc := range []struct{ dir, text string }{{"docs", "edited in the thread"}, {"crew-1/docs", "edited in the crew's"}} {
		sh.openFiles("th-1")
		advanceFrames(tt, 200*time.Millisecond)
		press(t, tt, tc.dir)
		if f := sh.openedFiles[sh.Page.ID]; !f.at.file || f.code.Buffer.String() != tc.text {
			t.Fatalf("%s opens %+v with %q", tc.dir, f.at, f.code.Buffer.String())
		}
	}
	press(t, tt, "Save")
	if hub.crew[name] != "edited in the crew's" || hub.files[name] != "the thread's" {
		t.Errorf("the crew has %q, and the thread %q", hub.crew[name], hub.files[name])
	}
	if d := unsavedFile(sh, name); d == nil || d.Buffer.String() != "edited in the thread" {
		t.Errorf("the thread's text is gone: %+v", d)
	}
}

// The place in the ID of a page counts only for unsaved text of its thread.
func TestPageNamesNoFolderOfItsOwn(t *testing.T) {
	const name = "docs/plan.md"
	hub, st, sh, tt := filesPhone(t)
	hub.crew = map[string]string{name: "elsewhere"}
	place := [2]string{st.Threads[0].HostID, crewFolder}
	show := func(at fileAt) *openFile {
		sh.openPage(filesPage, at.id())
		advanceFrames(tt, 200*time.Millisecond)
		return sh.openedFiles[sh.Page.ID]
	}
	draft := func(thread, text string) {
		d := &editedFile{OpenFile: drive.OpenFile{Buffer: fileBuffer(name, "elsewhere")}, at: fileAt{thread: thread, path: name, file: true}, from: place}
		d.Buffer.Set(text)
		perHub(sh, newFilesUI).open[d.slot()] = d
	}
	file := fileAt{thread: "th-1", path: name, file: true, from: place}
	for i, prepare := range []func(){func() {}, func() { draft("th-1", "elsewhere") }, func() { draft("th-2", "of another thread") }} {
		prepare()
		file.line = i
		if f := show(file); f.from[1] == crewFolder || f.code.Buffer.String() != hub.files[name] {
			t.Errorf("%d: reads %q in %q", i, f.code.Buffer.String(), f.from)
		}
	}
	draft("th-1", "unsaved")
	if f := show(fileAt{thread: "th-1", path: name, from: place}); f.placed || f.from[1] == crewFolder {
		t.Errorf("lists %q", f.from)
	}
	file.line = 9
	if f := show(file); f.from != place || f.code.Buffer.String() != "unsaved" {
		t.Errorf("shows %q in %q", f.code.Buffer.String(), f.from)
	}
}

// Unsaved text is in reach also if no file of its thread is.
func TestUnsavedFilesAreAlwaysListed(t *testing.T) {
	for what, breaks := range map[string]func(*filesHub, *state.AppState){
		"Machine is sleeping": func(_ *filesHub, st *state.AppState) {
			st.Threads[0].HostID, st.Sandboxes[0].State = "host-boat-1", "stopped"
		},
		"Could not load the files": func(hub *filesHub, _ *state.AppState) { hub.err = state.ErrBackendUnavailable },
		"No files": func(_ *filesHub, st *state.AppState) {
			st.Threads[0].WorktreePath, st.Threads[0].ProjectID = "", ""
		},
		"This thread is gone": func(_ *filesHub, st *state.AppState) { st.Threads = st.Threads[1:] },
	} {
		hub, st, sh, tt := filesPhone(t)
		typeInFile(tt, openThreadFile(tt, sh, "docs/plan.md"), "kept")
		breaks(hub, st)
		st.Touch(state.DomainThreads, state.DomainData)
		sh.openFiles("th-1")
		advanceFrames(tt, 200*time.Millisecond)
		wantTexts(t, tt, what, "Not saved")
		press(t, tt, "plan.md")
		if f := sh.openedFiles[sh.Page.ID]; !f.at.file || f.code.Buffer.String() != "kept" || f.code.ReadOnly {
			t.Errorf("%s: opens %+v with %q", what, f.at, f.code.Buffer.String())
		}
		wantTexts(t, tt, "Save", "Discard")
	}
}

// addCrew gives the thread a crew thread with a folder of its own.
func addCrew(st *state.AppState) {
	st.Threads = append(st.Threads, protocol.Thread{ID: "crew-1", ParentThreadID: "th-1", Title: "Crew", HostID: st.Threads[0].HostID, WorktreePath: crewFolder})
	st.Touch(state.DomainThreads)
}

// The copy of Keep Both can be opened before the hub answers that it made it.
// No text that was typed there or in the first file is lost.
func TestCopyThatIsOpenAlready(t *testing.T) {
	const name, second = "docs/plan.md", "docs/plan-2.md"
	for _, tc := range []struct{ first, copy, wantFirst, wantCopy string }{
		{"mine", "typed in the copy", "", "typed in the copy"},
		{"mine, and more", "typed in the copy", "mine, and more", "typed in the copy"},
		{"mine", "", "", ""},
	} {
		hub, st, sh, tt := filesPhone(t)
		f := openThreadFile(tt, sh, name)
		typeInFile(tt, f, "mine")
		hub.files[name] = "theirs"
		press(t, tt, "Save")
		var c *openFile
		hub.saving = func() {
			f.code.Buffer.Set(tc.first)
			if c = openThreadFile(tt, sh, second); tc.copy != "" {
				typeInFile(tt, c, tc.copy)
			}
		}
		st.Modal.OnAlt()
		advanceFrames(tt, 200*time.Millisecond)
		text := func(name string) string {
			if d := unsavedFile(sh, name); d != nil {
				return d.Buffer.String()
			}
			return ""
		}
		if text(name) != tc.wantFirst || text(second) != tc.wantCopy || c.code.Buffer.String() != cmp.Or(tc.wantCopy, "mine") {
			t.Errorf("%+v: unsaved are %q and %q, and it shows %q", tc, text(name), text(second), c.code.Buffer.String())
		}
	}
}

// After Keep Both the page stays on the crew thread's file, also if its thread has
// files of both names by now, and says where the copy is.
func TestCopyBesideACrewFile(t *testing.T) {
	const name, second = "docs/crew.md", "docs/crew-2.md"
	for _, typed := range []string{"", "mine, and more"} {
		hub, st, sh, tt := filesPhone(t)
		hub.crew = map[string]string{name: "text"}
		addCrew(st)
		f := openThreadFile(tt, sh, name)
		typeInFile(tt, f, "mine")
		hub.crew[name], hub.files[name], hub.files[second] = "theirs", "the thread's", "mine"
		press(t, tt, "Save")
		if typed != "" {
			hub.saving = func() { f.code.Buffer.Set(typed) }
		}
		st.Modal.OnAlt()
		advanceFrames(tt, 200*time.Millisecond)
		if shows := f.code.Buffer.String(); hub.crew[second] != "mine" || sh.shownFile() != f.at || shows != cmp.Or(typed, "theirs") || (unsavedFile(sh, name) != nil) != (typed != "") {
			t.Errorf("typed %q: the copy is %q, and it shows %q", typed, hub.crew[second], shows)
		}
		wantTexts(t, tt, "Your text is in docs/crew-2.md, in the crew's worktree", "From crew worktree: Crew")
		if w := hub.writes[len(hub.writes)-1]; f.from != [2]string{w.HostID, crewFolder} || hub.files[name] != "the thread's" || hub.files[second] != "mine" {
			t.Errorf("typed %q: wrote %+v, and it is of %q", typed, w, f.from)
		}
	}
}

// A thread that moves while the copy is made doesn't take the page along.
func TestCopyWhileTheThreadMoves(t *testing.T) {
	const name, second = "docs/plan.md", "docs/plan-2.md"
	hub, st, sh, tt := filesPhone(t)
	f := openThreadFile(tt, sh, name)
	from := f.from
	typeInFile(tt, f, "mine")
	hub.files[name] = "theirs"
	press(t, tt, "Save")
	hub.crew = map[string]string{name: "the other machine's", second: "the other machine's"}
	hub.saving = func() {
		st.Threads[0].WorktreePath, st.Threads[0].HostID = crewFolder, "host-2"
		st.Touch(state.DomainThreads)
	}
	st.Modal.OnAlt()
	advanceFrames(tt, 200*time.Millisecond)
	if hub.files[second] != "mine" || sh.shownFile() != f.at || f.from != from || f.code.Buffer.String() != "theirs" {
		t.Errorf("the copy is %q; %s in %q shows %q", hub.files[second], sh.shownFile().path, f.from, f.code.Buffer.String())
	}
}

func TestThreadsFileThatCannotBeEdited(t *testing.T) {
	hub, _, sh, tt := filesPhone(t)
	hub.cut = "go.mod"
	for name, why := range map[string]string{
		"go.mod":       "This file is too long to show whole. This is its beginning, and it can't be edited here.",
		"firmware.bin": "Binary or media file",
	} {
		if f := openThreadFile(tt, sh, name); !f.code.ReadOnly {
			t.Errorf("%s can be edited", name)
		}
		wantTexts(t, tt, why)
		wantNoTexts(t, tt, "Save", "Discard")
	}
}

func TestNewFileInAThreadsFolder(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	sh.openPage(filesPage, fileAt{thread: "th-1", path: "docs"}.id())
	advanceFrames(tt, 200*time.Millisecond)
	u := perHub(sh, newFilesUI)
	create := func(name string) {
		press(t, tt, "New file")
		if got := u.newPath.Peek(); got != "docs/untitled.md" {
			t.Errorf("suggests %q", got)
		}
		u.newPath.Set(name)
		tt.Frame()
		press(t, tt, "Create file")
	}
	hub.err = &protocol.RPCError{Code: protocol.ErrCodeForbidden, Message: "internal path"}
	create(".git/config")
	if last := st.Toasts[len(st.Toasts)-1]; last.Title != "Create file failed" || sh.shownFile().file {
		t.Errorf("a refused name leads to %+v, and says %+v", sh.shownFile(), last)
	}
	hub.err = nil
	u.sheet.Set(false)
	advanceFrames(tt, 500*time.Millisecond)

	create("docs/guide.md")
	if len(hub.files["docs/guide.md"]) == 0 || sh.shownFile().path != "docs/guide.md" {
		t.Errorf("a file that is there is %q", hub.files["docs/guide.md"])
	}
	back(tt)
	advanceFrames(tt, 500*time.Millisecond)
	create(`docs\new.md`)
	text, made := hub.files["docs/new.md"]
	if f := sh.openedFiles[sh.Page.ID]; !made || text != "" || f.at.path != "docs/new.md" || f.code.ReadOnly || !f.raw.Peek() {
		t.Errorf("made %v, shows %+v", made, f.at)
	}
	if !slices.ContainsFunc(hub.writes, func(w protocol.FSWriteParams) bool { return w.RelPath == "docs/new.md" && w.CreateOnly }) {
		t.Errorf("wrote %+v", hub.writes)
	}
}
