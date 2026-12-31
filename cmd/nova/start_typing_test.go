package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
)

const composerPrompt = "Ask anything, / for commands, @ for context"

// typingHub is a hub that makes the projects it is asked for.
type typingHub struct{ state.BaseBackend }

func (typingHub) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	return protocol.Project{ID: "p-" + p.Name, Name: p.Name, RootPath: p.RootPath}, nil
}

type typingApp struct {
	*ui.Tester
	t  *testing.T
	st *state.AppState
}

// openTypingApp is the whole window, on a hub with two projects: a thread in each,
// the last one started in "web", and a Captain's.
func openTypingApp(t *testing.T) *typingApp {
	t.Helper()
	st := state.NewAppState(typingHub{})
	st.Sound.SetMuted(true)
	st.ActiveHub = state.HubProfileView{ID: "hub-1", Name: "One"}
	st.Projects = []protocol.Project{{ID: "p-api", Name: "api", RootPath: "/api"}, {ID: "p-web", Name: "web", RootPath: "/web"}}
	st.ProjectsListed = true
	now := time.Now()
	for _, th := range []protocol.Thread{
		{ID: "th-api", Title: "Speed up the API", ProjectID: "p-api", CreatedAt: now.Add(-3 * time.Hour)},
		{ID: "th-web", Title: "Paint the site", ProjectID: "p-web", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "th-crew", Title: "Of a Captain", ProjectID: "p-api", CaptainID: "cap", CreatedAt: now.Add(-time.Hour)},
	} {
		th.Status = protocol.ThreadStatusIdle
		st.UpsertThread(th)
	}
	mgr := panes.NewManager()
	mgr.TerminalOpener = func(context.Context, string, terminals.Place) (io.ReadWriteCloser, string, error) {
		r, w := io.Pipe()
		return struct {
			io.Reader
			io.Writer
			io.Closer
		}{r, io.Discard, w}, "sess", nil
	}
	t.Cleanup(mgr.Close)
	routes := buildRouteRenderer(mgr, pages.NewPages())
	tt := ui.NewTester(func() { renderGUIRoot(st, routes, mgr) }, 1440, 900)
	t.Cleanup(tt.Close)
	a := &typingApp{tt, t, st}
	st.Navigate(state.Route{Kind: state.RouteThreads})
	a.settle()
	return a
}

func (a *typingApp) settle() {
	for range 4 {
		a.Advance(100 * time.Millisecond)
	}
}

func (a *typingApp) click(label string) {
	a.t.Helper()
	if err := a.Click(label); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.settle()
}

// writes types without a click, and wants it in the composer.
func (a *typingApp) writes(where, text string) {
	a.t.Helper()
	a.Type(text)
	a.settle()
	if info, _ := a.AccessNamed(composerPrompt); info.Value != text {
		a.t.Errorf("%s: the composer has %q, want %q", where, info.Value, text)
	}
}

func (a *typingApp) startsIn(where, project string) {
	a.t.Helper()
	if _, ok := a.Find("Project: " + project); !ok {
		a.t.Errorf("%s: the new thread isn't in %s; texts %q", where, project, a.Texts())
	}
}

func (a *typingApp) palette(text string) {
	a.Key(ui.Cmd, ui.KeyK)
	a.settle()
	a.Type(text)
	a.settle()
	a.Key(0, ui.KeyEnter)
	a.settle()
}

func TestWhatOpensCanBeTypedInAtOnce(t *testing.T) {
	a := openTypingApp(t)
	a.Key(ui.Cmd, ui.KeyN)
	a.settle()
	a.writes("a new thread", "first")
	a.click("Speed up the API")
	a.writes("a thread of the sidebar", "second")
	a.click("Paint the site")
	a.writes("another one", "third")
	a.palette("speed up")
	if r := a.st.ActiveRoute(); r.ID != "th-api" {
		t.Fatalf("the palette opened %+v", r)
	}
	a.Type("!")
	a.settle()
	if info, _ := a.AccessNamed(composerPrompt); info.Value != "second!" {
		t.Errorf("from the palette: the composer has %q", info.Value)
	}
}

func TestAShellThatOpensHasTheKeyboard(t *testing.T) {
	a := openTypingApp(t)
	a.click("Speed up the API")
	a.click(composerPrompt)
	a.click("Open pane tab") // with the cursor still in the composer
	a.click("Shell")
	for range 50 {
		if a.settle(); a.Focused("Terminal") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.Focused("Terminal") {
		t.Error("a Shell that opened doesn't have the keyboard")
	}
}

// What the user types in, and an open dialog, keep the keyboard.
func TestTypingElsewhereGoesOn(t *testing.T) {
	a := openTypingApp(t)
	a.st.OpenOrFocusThread("th-api")
	a.settle()
	a.Key(ui.Cmd, ui.KeyK)
	a.settle()
	a.st.OpenOrFocusThread("th-web") // as an agent or a notification does
	a.settle()
	a.Type("paint")
	a.settle()
	if info, ok := a.AccessNamed(composerPrompt); ok && info.Value != "" {
		t.Errorf("behind the palette, the composer took %q", info.Value)
	}
	a.Key(0, ui.KeyEscape)
	a.settle()
	a.writes("once the palette closed", "now here")

	// Nor does a new thread take it that has a draft.
	a.st.SetDraft("", state.NewThreadChat("p-web"), state.ComposerDraft{Text: "kept"})
	a.Key(ui.Cmd, ui.KeyK)
	a.settle()
	a.st.Navigate(state.Route{Kind: state.RouteNew})
	a.settle()
	a.Type("x")
	a.Key(0, ui.KeyEscape)
	a.settle()
	if info, _ := a.AccessNamed(composerPrompt); info.Value != "kept" {
		t.Errorf("behind the palette, the new thread has %q", info.Value)
	}
}

// What is typed after opening a thread is a message, not a command.
func TestAThreadWithAShellOpensInItsComposer(t *testing.T) {
	a := openTypingApp(t)
	a.click("Speed up the API")
	a.click("Open pane tab")
	a.click("Shell")
	a.click("Paint the site")
	a.click("Speed up the API")
	a.writes("back in the thread", "rm the old code")
}

func TestAnUploadOutlivesADismissedSetup(t *testing.T) {
	a := openTypingApp(t)
	a.st.StartPendingLaunch(&state.PendingLaunch{
		ID: "launch-1", Kind: protocol.ThreadKindThread, ProjectID: "p-api", InitialPrompt: "Ship the login", StartedAt: time.Now(),
	})
	a.st.DismissLaunchToDraft("launch-1")
	// The upload of a file ends, and that of a long paste fails.
	a.st.AddToDraft("", "launch-1", state.ComposerDraft{Files: []protocol.Attachment{{ID: "f", Filename: "late.txt"}}})
	a.st.AddToDraft("", "launch-1", state.ComposerDraft{Text: "a long paste"})
	if d := a.st.Draft(state.NewThreadChat("p-api")); d.Text != "Ship the login\n\na long paste" || len(d.Files) != 1 {
		t.Errorf("the draft is %+v", d)
	}
	a.Key(ui.Cmd, ui.KeyN)
	a.settle()
	a.startsIn("after the upload", "api")
	a.st.AddToDraft("", "launch-1", state.ComposerDraft{Text: "another one"})
	a.settle()
	if info, _ := a.AccessNamed(composerPrompt); info.Value != "Ship the login\n\na long paste\n\nanother one" {
		t.Errorf("the open composer has %q", info.Value)
	}

	// A thread that was deleted keeps nothing.
	a.st.RemoveThread("th-web")
	a.st.AddToDraft("", "th-web", state.ComposerDraft{Text: "too late"})
	for key, d := range a.st.Drafts() {
		if strings.Contains(d.Text, "too late") {
			t.Errorf("a deleted thread's text is under %q", key)
		}
	}
}

func TestANewThreadStartsWhereTheUserIs(t *testing.T) {
	a := openTypingApp(t)
	a.Key(ui.Cmd, ui.KeyN)
	a.settle()
	a.startsIn("after a start of the app", "web")
	a.click("Speed up the API")
	a.Key(ui.Cmd, ui.KeyN)
	a.settle()
	a.startsIn("from a thread in api", "api")
}

func TestAnAddedProjectIsTheOneToStartIn(t *testing.T) {
	a := openTypingApp(t)
	a.click("Speed up the API")
	a.Key(ui.Cmd, ui.KeyN)
	a.settle()
	a.writes("before", "for later")
	a.palette("add project")
	if !a.st.AddProjectModal.Open {
		t.Errorf("\"add project\" went to %+v", a.st.ActiveRoute())
	}
	a.addDocs()
	a.startsIn("after adding docs", "docs")
	if info, _ := a.AccessNamed(composerPrompt); info.Value != "for later" {
		t.Errorf("the composer has %q", info.Value)
	}
}

func TestAddProjectTakesAPathAtOnce(t *testing.T) { openTypingApp(t).addDocs() }

// addDocs adds the folder docs, with the keyboard alone.
func (a *typingApp) addDocs() {
	a.t.Helper()
	a.st.CloseAddProjectModal()
	a.settle()
	a.st.OpenAddProjectModal("", "folder", nil)
	a.settle()
	if !a.Focused("Folder path") {
		a.t.Error("the path can't be typed at once")
		if err := a.Focus("Folder path"); err != nil {
			a.t.Fatal(err)
		}
	}
	a.Type("/work/docs")
	a.Key(0, ui.KeyEnter)
	for range 50 {
		if a.settle(); !a.st.AddProjectModal.Open {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.st.AddProjectModal.Open {
		a.t.Fatalf("Enter didn't add the folder; texts %q", a.Texts())
	}
}

func TestADismissedSetupGivesThePromptBack(t *testing.T) {
	for _, shown := range []bool{true, false} {
		a := openTypingApp(t)
		a.st.StartPendingLaunch(&state.PendingLaunch{
			ID: "launch-1", Kind: protocol.ThreadKindThread, Title: "Ship it", ProjectID: "p-api",
			InitialPrompt: "Ship the login", StartedAt: time.Now(),
		})
		a.st.FailPendingLaunch("launch-1", "no space left")
		if shown {
			a.st.Navigate(state.Route{Kind: state.RouteThread, ID: "launch-1"})
			a.settle()
			a.click("Dismiss")
		} else {
			a.st.OpenOrFocusThread("th-web")
			a.settle()
			a.writes("another thread", "stays")
			a.st.DismissLaunchToDraft("launch-1")
			a.settle()
			a.Key(ui.Cmd, ui.KeyN)
			a.settle()
		}
		if info, _ := a.AccessNamed(composerPrompt); info.Value != "Ship the login" {
			t.Errorf("shown %v: on %+v the composer has %q", shown, a.st.ActiveRoute(), info.Value)
		}
		a.startsIn("after Dismiss", "api")
	}
}

// An app that was started again knows a failed launch from the hub alone.
func TestADismissedSetupGivesItsFilesBackAfterARestart(t *testing.T) {
	a := openTypingApp(t)
	a.st.ApplyLaunches([]protocol.Launch{{
		ID: "pending-1", Rev: 3, Status: protocol.LaunchFailed, Kind: protocol.ThreadKindThread, Title: "Ship it", ProjectID: "p-api",
		Prompt: "Ship the login", Error: "no space left", Attachments: []protocol.Attachment{{ID: "f", Filename: "notes.txt", MimeType: "text/plain"}},
	}}, time.Now())
	a.st.Navigate(state.Route{Kind: state.RouteThread, ID: "pending-1"})
	a.settle()
	if !a.HasText("notes.txt") {
		t.Errorf("the message doesn't show its file; texts %q", a.Texts())
	}
	a.click("Dismiss")
	if info, _ := a.AccessNamed(composerPrompt); info.Value != "Ship the login" {
		t.Errorf("the composer has %q", info.Value)
	}
	if _, ok := a.Find("Remove notes.txt"); !ok {
		t.Errorf("the file is gone; texts %q", a.Texts())
	}
}
