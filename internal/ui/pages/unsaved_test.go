package pages_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// hubBackend keeps Drive files and memory topics as the daemon does, with its
// checks against writes that aren't made from what they replace.
type hubBackend struct {
	*recordingBackend
	files   map[string]string
	broken  map[string]protocol.FileContent
	topics  map[string]protocol.MemoryTopic
	saveErr error
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (b *hubBackend) Call(ctx context.Context, method string, params, result any) error {
	conflict := protocol.NewRPCError(protocol.ErrCodeConflict, "changed meanwhile", false)
	switch method {
	case protocol.MethodDriveTree:
		var entries []protocol.DriveEntry
		for path, text := range b.files {
			entries = append(entries, protocol.DriveEntry{VolumeID: "vol-user-1", Path: path, Size: int64(len(text)), SHA256: digest(text)})
		}
		return decodeInto(protocol.DriveTreeResult{Entries: entries}, result)
	case protocol.MethodDriveRead:
		p := params.(protocol.DriveReadParams)
		if fc, ok := b.broken[p.Path]; ok {
			if fc.Kind == "" {
				return protocol.NewRPCError(protocol.ErrCodeInternal, "disk on fire", false)
			}
			return decodeInto(fc, result)
		}
		text, ok := b.files[p.Path]
		if !ok {
			return errors.New("not found")
		}
		return decodeInto(protocol.FileContent{Path: p.Path, Kind: "text", Content: text, SHA256: digest(text)}, result)
	case protocol.MethodDriveWrite:
		p := params.(protocol.DriveWriteParams)
		old, exists := b.files[p.Path]
		if p.BaseSHA256 != nil && (exists != (*p.BaseSHA256 != "") || (exists && digest(old) != *p.BaseSHA256)) {
			return conflict
		}
		b.files[p.Path] = p.Content
		return decodeInto(protocol.DriveEntry{VolumeID: p.VolumeID, Path: p.Path, SHA256: digest(p.Content)}, result)
	case protocol.MethodMemorySave:
		if b.saveErr != nil {
			return b.saveErr
		}
		p := params.(protocol.MemorySaveParams)
		old, exists := b.topics[p.ID]
		if p.BaseUpdatedAt != nil && (!exists || !old.UpdatedAt.Equal(*p.BaseUpdatedAt)) {
			return conflict
		}
		topic := protocol.MemoryTopic{ID: p.ID, Scope: p.Scope, File: p.File, Title: p.Title, Description: p.Description, Body: p.Body, UpdatedAt: time.Now()}
		b.topics[p.ID] = topic
		return decodeInto(topic, result)
	}
	return b.recordingBackend.Call(ctx, method, params, result)
}

func newUnsavedEnv(t *testing.T) (*hubBackend, *state.AppState, *pages.Pages, *ui.Tester) {
	t.Helper()
	bk := &hubBackend{recordingBackend: newRecordingBackend(), files: map[string]string{"a.md": "one", "b.md": "two"}, broken: map[string]protocol.FileContent{}, topics: map[string]protocol.MemoryTopic{}}
	st := seedPagesTestStateWithBackend(bk.recordingBackend)
	st.Backend = bk
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	return bk, st, pg, tt
}

func openDriveFile(tt *ui.Tester, st *state.AppState, pg *pages.Pages, path string) {
	st.Navigate(state.Route{Kind: state.RouteDrive, ID: "vol-user-1", SubPath: path})
	pg.Drive.SelectedPath.Set(path)
	tt.Frame()
	tt.Frame()
}

func typeInDrive(tt *ui.Tester, pg *pages.Pages, text string) {
	pg.Drive.EditorState.Buffer.Set(text)
	tt.Frame()
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %s: %v", label, err)
	}
	tt.Frame()
}

func TestDriveKeepsUnsavedText(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	openDriveFile(tt, st, pg, "a.md")
	typeInDrive(tt, pg, "one, edited")
	openDriveFile(tt, st, pg, "b.md")
	if got := pg.Drive.EditorState.Buffer.String(); got != "two" {
		t.Fatalf("b.md shows %q", got)
	}
	if got := st.UnsavedWork(); !slices.Equal(got, []string{"a.md"}) {
		t.Errorf("quitting would ask about %q", got)
	}
	openDriveFile(tt, st, pg, "a.md")
	if got := pg.Drive.EditorState.Buffer.String(); got != "one, edited" {
		t.Fatalf("the text typed in a.md is gone: %q", got)
	}
	click(t, tt, "Save Version")
	if bk.files["a.md"] != "one, edited" || len(st.UnsavedWork()) != 0 {
		t.Errorf("saved %q, unsaved %q", bk.files["a.md"], st.UnsavedWork())
	}
}

func TestDriveSaveAsksBeforeReplacingAnothersText(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	openDriveFile(tt, st, pg, "a.md")
	typeInDrive(tt, pg, "mine")
	bk.files["a.md"] = "the agent's"
	click(t, tt, "Save Version")
	if bk.files["a.md"] != "the agent's" || st.Modal == nil || st.Modal.AltLabel != "Keep Both" {
		t.Fatalf("saved over the agent's text without a question: %q, %+v", bk.files["a.md"], st.Modal)
	}
	keepBoth, replace := st.Modal.OnAlt, st.Modal.OnConfirm
	st.Modal = nil
	st.Touch(state.DomainModal)
	typeInDrive(tt, pg, "mine, and more")
	keepBoth()
	tt.Frame()
	if bk.files["a.md"] != "the agent's" || bk.files["a-2.md"] != "mine" || pg.Drive.SelectedPath.Peek() != "a-2.md" {
		t.Errorf("keep both: %q", bk.files)
	}
	if got := st.UnsavedWork(); pg.Drive.EditorState.Buffer.String() != "mine, and more" || !slices.Equal(got, []string{"a-2.md"}) {
		t.Errorf("what was typed since is gone: %q, unsaved %q", pg.Drive.EditorState.Buffer.String(), got)
	}
	replace()
	if bk.files["a.md"] != "mine" {
		t.Errorf("replace: %q", bk.files)
	}
}

func TestDriveNeverSavesOverWhatItCouldNotRead(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	for path, fc := range map[string]protocol.FileContent{"fails.md": {}, "pic.png": {Kind: "binary"}, "long.md": {Kind: "text", Content: "beginning", Truncated: true}} {
		bk.files[path] = "original"
		bk.broken[path] = fc
		openDriveFile(tt, st, pg, path)
		if !tt.HasText("This file can't be edited here") {
			t.Errorf("%s: no reason is given; %q", path, tt.Texts())
		}
		_ = tt.Click("Save Version")
		if bk.files[path] != "original" {
			t.Errorf("%s was saved over with %q", path, bk.files[path])
		}
	}
	delete(bk.broken, "fails.md")
	openDriveFile(tt, st, pg, "fails.md")
	click(t, tt, "Try Again")
	if got := pg.Drive.EditorState.Buffer.String(); got != "original" {
		t.Errorf("after another try it shows %q", got)
	}
}

func TestDriveNewFileNeverReplaces(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	bk.files["notes/untitled.md"] = "my note"
	openDriveFile(tt, st, pg, "a.md")
	click(t, tt, "New File")
	if got := pg.Drive.NewFilePath.Peek(); got != "notes/untitled-2.md" {
		t.Errorf("offers %q", got)
	}
	pg.Drive.NewFilePath.Set("notes/untitled.md")
	pg.Drive.NewFileBody.Set("typed")
	click(t, tt, "Create File")
	if bk.files["notes/untitled.md"] != "my note" || pg.Drive.NewFileBody.Peek() != "typed" {
		t.Errorf("New File replaced a file: %q", bk.files["notes/untitled.md"])
	}
	// Cancel keeps what was typed for the next time.
	pg.Drive.NewFileModal.Set(false)
	tt.Frame()
	click(t, tt, "New File")
	if got := pg.Drive.NewFileBody.Peek(); got != "typed" {
		t.Errorf("the dialog lost its text: %q", got)
	}
}

func TestMemoryKeepsUnsavedText(t *testing.T) {
	bk, st, pg, tt := newUnsavedEnv(t)
	now := time.Now()
	one := protocol.MemoryTopic{ID: "m1", File: "topic-1.md", Title: "Rules", Body: "one", UpdatedAt: now}
	two := protocol.MemoryTopic{ID: "m2", File: "topic-3.md", Title: "Other", Body: "two", UpdatedAt: now}
	st.MemoryTopics = []protocol.MemoryTopic{one, two}
	bk.topics["m1"], bk.topics["m2"] = one, two
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "memory"})
	pg.Memory.SelectedID.Set("m1")
	tt.Frame()
	pg.Memory.Draft(st, one).Body.Set("one, edited")
	pg.Memory.SelectedID.Set("m2")
	tt.Frame()
	pg.Memory.SelectedID.Set("m1")
	tt.Frame()
	if got := pg.Memory.Draft(st, one).Body.Peek(); got != "one, edited" {
		t.Fatalf("the text typed in the topic is gone: %q", got)
	}

	// A failed save keeps it and says so.
	bk.saveErr = protocol.NewRPCError(protocol.ErrCodeInternal, "disk full", false)
	click(t, tt, "Save")
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Kind != state.ToastError || !slices.Equal(st.UnsavedWork(), []string{"Rules"}) {
		t.Errorf("a failed save: %+v, unsaved %q", st.Toasts, st.UnsavedWork())
	}
	bk.saveErr = nil

	// An agent changed it meanwhile.
	theirs := one
	theirs.Body, theirs.UpdatedAt = "the agent's", now.Add(time.Second)
	bk.topics["m1"] = theirs
	st.MemoryTopics[slices.IndexFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == "m1" })] = theirs
	st.Touch(state.DomainData)
	tt.Frame()
	click(t, tt, "Save")
	if bk.topics["m1"].Body != "the agent's" || st.Modal == nil {
		t.Fatalf("saved over the agent's text without a question: %+v", bk.topics["m1"])
	}
	keepBoth := st.Modal.OnAlt
	st.Modal = nil
	st.Touch(state.DomainModal)
	keepBoth()
	tt.Frame()
	mine := protocol.MemoryTopic{}
	for id, topic := range bk.topics {
		if id != "m1" && id != "m2" {
			mine = topic
		}
	}
	if mine.Body != "one, edited" || !strings.Contains(mine.Title, "my version") || bk.topics["m1"].Body != "the agent's" {
		t.Errorf("keep both: %+v", bk.topics)
	}
	if mine.File == "topic-1.md" || mine.File == "topic-3.md" {
		t.Errorf("the new topic takes the file of another: %s", mine.File)
	}

	// One that the hub doesn't have yet survives the list being read again.
	click(t, tt, "New Topic")
	id := pg.Memory.SelectedID.Peek()
	st.MemoryTopics = []protocol.MemoryTopic{theirs, two}
	st.Touch(state.DomainData)
	tt.Frame()
	if !slices.ContainsFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == id }) {
		t.Error("a new topic is gone after a refresh")
	}
}

func TestAutomationEditorIsLeftOnlyAfterAQuestion(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	st.Automations = []protocol.Automation{{ID: "a1", Name: "First"}, {ID: "a2", Name: "Second", Enabled: true}, {ID: "a3", Name: "Third"}}
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	as := &pg.Automations

	// A link opens it once; after that the editor is the user's.
	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "a1"})
	tt.Frame()
	if as.EditingID.Peek() != "a1" {
		t.Fatalf("the link opened %q", as.EditingID.Peek())
	}
	click(t, tt, "Second")
	st.Touch(state.DomainData)
	tt.Frame()
	if as.EditingID.Peek() != "a2" {
		t.Fatalf("a change of data went back to %q", as.EditingID.Peek())
	}

	as.DraftPrompt.Set("half written")
	click(t, tt, "Third")
	if as.EditingID.Peek() != "a2" || st.Modal == nil || !slices.Equal(st.UnsavedWork(), []string{"Second"}) {
		t.Fatalf("left %q for %q without a question", st.UnsavedWork(), as.EditingID.Peek())
	}
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()

	// Pausing it in the list isn't undone by the next Save.
	click(t, tt, "Pause")
	click(t, tt, "Save Automation")
	if a := st.Automations[1]; a.Enabled || a.Prompt != "half written" || len(st.UnsavedWork()) != 0 {
		t.Errorf("after Pause and Save: %+v, unsaved %q", a, st.UnsavedWork())
	}

	// One that is gone can be saved as a new one.
	st.Automations = st.Automations[:1]
	as.DraftPrompt.Set("more")
	click(t, tt, "Save Automation")
	if as.EditingID.Peek() != "new" || as.DraftPrompt.Peek() != "more" {
		t.Errorf("the text of a deleted automation: editing %q, prompt %q", as.EditingID.Peek(), as.DraftPrompt.Peek())
	}
}

func TestSetupScriptsStayWithTheirProject(t *testing.T) {
	_, st, pg, tt := newProjectSettingsTest(t, []protocol.Project{{ID: "p1", Name: "Alpha", RootPath: "/a"}, {ID: "p2", Name: "Beta", RootPath: "/b"}})
	open := func(id string) {
		pg.Settings.SelectedProjectID.Set(id)
		st.Touch(state.DomainData)
		tt.Frame()
		tt.Frame()
	}
	open("p1")
	pg.Settings.SetupDraft(st, "p1").Install.Set("npm ci")
	open("p2")
	st.Projects[1].Setup = &protocol.ProjectSetup{ProjectID: "p2", InstallScript: "from another client"}
	open("p2")
	if got := pg.Settings.SetupDraft(st, "p2").Install.Peek(); got != "from another client" {
		t.Errorf("untouched scripts don't follow the hub: %q", got)
	}
	open("p1")
	if got := pg.Settings.SetupDraft(st, "p1").Install.Peek(); got != "npm ci" {
		t.Errorf("the script is gone: %q", got)
	}
}

// A file that an agent deletes while it is open says so, but not over what
// was typed (236).
func TestFileThatIsGoneSaysSo(t *testing.T) {
	for _, typed := range []string{"", "one, edited"} {
		bk, st, pg, tt := newUnsavedEnv(t)
		openDriveFile(tt, st, pg, "a.md")
		if typed != "" {
			typeInDrive(tt, pg, typed)
		}
		bk.broken["a.md"] = protocol.FileContent{} // reading it fails now
		for i := range st.DriveVolumes {
			st.DriveVolumes[i].CurrentVersion += 10 // as the hub's list tells
		}
		st.Touch(state.DomainData)
		tt.Frame()
		tt.Frame()
		if said := tt.HasText("It couldn't be read: "); said != (typed == "") {
			t.Errorf("with %q typed: said that it is gone: %v; %q", typed, said, tt.Texts())
		}
		if typed != "" && pg.Drive.EditorState.Buffer.String() != typed {
			t.Errorf("what was typed is gone: %q", pg.Drive.EditorState.Buffer.String())
		}
	}
}
