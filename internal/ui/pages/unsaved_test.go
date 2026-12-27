package pages_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
		text := b.files[p.Path]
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
	return bk, st, pg, ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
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
	keepBoth()
	tt.Frame()
	if bk.files["a.md"] != "the agent's" || bk.files["a-2.md"] != "mine" || pg.Drive.SelectedPath.Peek() != "a-2.md" {
		t.Errorf("keep both: %q", bk.files)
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
	pg.Memory.Draft(one).Body.Set("one, edited")
	pg.Memory.SelectedID.Set("m2")
	tt.Frame()
	pg.Memory.SelectedID.Set("m1")
	tt.Frame()
	if got := pg.Memory.Draft(one).Body.Peek(); got != "one, edited" {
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
