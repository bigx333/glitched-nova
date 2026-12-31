package thread_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const draftPrompt = "Ask anything, / for commands, @ for context"

// draftUploads runs during once while a file uploads.
type draftUploads struct {
	mockUploadBackend
	during func()
}

func (b *draftUploads) UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error) {
	if during := b.during; during != nil {
		b.during = nil
		during()
	}
	return b.mockUploadBackend.UploadAttachment(ctx, threadID, filename, mimeType, data)
}

type draftApp struct {
	*ui.Tester
	c       *ui.Context
	t       *testing.T
	st      *state.AppState
	backend *draftUploads
}

func hubWithThreads(st *state.AppState) {
	st.Projects = []protocol.Project{{ID: "p-a", Name: "Alpha", RootPath: "/alpha"}, {ID: "p-b", Name: "Beta", RootPath: "/beta"}}
	st.ProjectsListed = true
	for _, id := range []string{"th-1", "th-2"} {
		st.UpsertThread(protocol.Thread{ID: id, Title: "Thread " + id, ProjectID: "p-a", Status: protocol.ThreadStatusIdle})
	}
	st.Notify()
}

// openDraftApp shows New thread and the threads as the shell does: each is made
// again when it is opened. The hub answers with its projects if listed.
func openDraftApp(t *testing.T, kept map[string]state.ComposerDraft, listed bool) *draftApp {
	t.Helper()
	b := &draftUploads{}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.ActiveHub = state.HubProfileView{ID: "hub-1", Name: "One"}
	st.LoadDrafts(kept, nil)
	if listed {
		hubWithThreads(st)
	}
	st.Navigate(state.Route{Kind: state.RouteNew})
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		theme.ApplySystemTheme(theme.Overrides{})
		ui.DynamicOn(func() state.Route {
			st.Track(state.DomainNav)
			r := st.ActiveRoute()
			return state.Route{Kind: r.Kind, ID: r.ID}
		}, func(r state.Route) {
			switch r.Kind {
			case state.RouteNew:
				thread.HomeView(st)
			case state.RouteThread:
				thread.ChatView(st, r.ID)
			}
		})
	}, 1100, 760)
	t.Cleanup(tt.Close)
	return &draftApp{Tester: tt, c: c, t: t, st: st, backend: b}
}

// again quits the app and starts it: only what is on disk is left.
func (a *draftApp) again() *draftApp {
	a.t.Helper()
	data, err := json.Marshal(a.st.Drafts())
	if err != nil {
		a.t.Fatal(err)
	}
	var kept map[string]state.ComposerDraft
	if err := json.Unmarshal(data, &kept); err != nil {
		a.t.Fatal(err)
	}
	return openDraftApp(a.t, kept, false)
}

func (a *draftApp) open(threadID string) {
	if threadID == "" {
		a.st.Navigate(state.Route{Kind: state.RouteNew})
	} else {
		a.st.Navigate(state.Route{Kind: state.RouteThread, ID: threadID})
	}
	a.Frame()
	a.Frame()
}

func (a *draftApp) write(text string) {
	a.t.Helper()
	if err := a.Click(draftPrompt); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.Type(text)
}

func (a *draftApp) holds(text string) {
	a.t.Helper()
	info, ok := a.AccessNamed(draftPrompt)
	if !ok || info.Value != text {
		a.t.Fatalf("the composer of %+v holds %q (found %v), want %q", a.st.ActiveRoute(), info.Value, ok, text)
	}
}

func (a *draftApp) pickProject(from, to string) {
	a.t.Helper()
	if err := a.Click("Project: " + from); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	if err := a.Click(to); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.Frame()
}

func (a *draftApp) attach(name string) {
	a.t.Helper()
	a.attachData(name, []byte("notes"))
}

func (a *draftApp) attachData(name string, data []byte) {
	a.t.Helper()
	path := filepath.Join(a.t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		a.t.Fatal(err)
	}
	thread.OnPickAttachmentFiles = func(done func([]string)) { done([]string{path}) }
	a.t.Cleanup(func() { thread.OnPickAttachmentFiles = nil })
	if err := a.Click("Attach files"); err != nil {
		a.t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.Frame()
}

func TestEachThreadKeepsItsOwnDraft(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.write("for a new one")
	a.open("th-1")
	a.holds("")
	a.write("for the first")
	a.open("th-2")
	a.holds("")
	a.write("for the second")
	a.open("th-1")
	a.holds("for the first")
	a.open("")
	a.holds("for a new one")

	b := a.again()
	hubWithThreads(b.st)
	b.Frame()
	b.holds("for a new one")
	b.open("th-2")
	b.holds("for the second")
	b.open("th-1")
	b.holds("for the first")
	// Typing goes on at its end.
	b.write("!")
	b.open("th-2")
	b.open("th-1")
	b.holds("for the first!")
}

func TestASentOrDeletedDraftIsGone(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.open("th-1")
	a.write("send me")
	a.open("th-2")
	a.open("th-1")
	if err := a.Click("Send"); err != nil {
		t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.open("th-2")
	a.holds("")
	a.write("x")
	a.Key(0, ui.KeyBackspace)
	a.open("th-1")
	if d := a.st.Drafts(); len(d) != 0 || len(a.backend.sentMessages) != 1 {
		t.Fatalf("drafts are left: %+v; sent %+v", d, a.backend.sentMessages)
	}
	a.open("th-2")
	a.write("of a thread that goes")
	a.st.RemoveThread("th-2")
	a.open("")
	a.write("start me")
	if err := a.Click("Start"); err != nil {
		t.Fatalf("%v; texts %q", err, a.Texts())
	}
	a.Frame()
	if n := len(a.backend.createdThreads); n != 1 {
		t.Fatalf("%d threads were started", n)
	}
	a.open("")
	a.holds("")
	if d := a.st.Drafts(); len(d) != 0 {
		t.Errorf("drafts are left: %+v", d)
	}
}

func TestADraftKeepsItsFiles(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.open("th-1")
	a.attach("first.txt")
	a.open("th-2")
	if a.HasText("first.txt") {
		t.Fatal("the file of one thread shows in another")
	}
	a = a.again()
	hubWithThreads(a.st)
	a.open("th-1")
	if !a.HasText("first.txt") {
		t.Fatalf("the file is gone; texts %q", a.Texts())
	}
	a.write("read it")
	if err := a.Click("Send"); err != nil {
		t.Fatal(err)
	}
	if sent := a.backend.sentMessages; len(sent) != 1 || len(sent[0].AttachmentIDs) != 1 || sent[0].AttachmentIDs[0] != "att-uploaded-42" {
		t.Errorf("sent %+v", sent)
	}
}

// A kept draft comes back in a pane that may be lower than the one it was
// written in: all of it scrolls in its editor, above buttons that show.
func TestALongDraftKeepsItsButtonsInView(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.st.MergeOlderMessages("th-1", []protocol.Message{
		{ID: "m1", ThreadID: "th-1", Role: protocol.RoleUser, Text: "an older message"},
		{ID: "m2", ThreadID: "th-1", Role: protocol.RoleUser, Text: "the last message"},
	})
	a.open("th-1")
	a.write(strings.Repeat("a long draft line that wraps ", 60))
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 40, 30))); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		w, h float32
	}{{"wide", 1100, 420}, {"narrow", 420, 420}} {
		a.Resize(step.w, step.h)
		for range 4 {
			a.Frame()
		}
		if send, ok := a.Find("Send"); !ok || send.Y+send.H > step.h {
			t.Errorf("%s: Send is at %+v (found %v) in a view %v high", step.name, send, ok, step.h)
		}
		box, _ := a.Find(draftPrompt)
		if last, ok := a.Find("the last message"); !ok || last.Y < theme.HeaderHeight || last.Y+last.H > box.Y {
			t.Errorf("%s: the last message is at %+v (found %v), the editor at %+v", step.name, last, ok, box)
		}
	}
	a.attachData("shot.png", shot.Bytes())
	for range 4 {
		a.Frame()
	}
	if _, ok := a.Find("Remove shot.png"); !ok {
		t.Fatalf("the image isn't attached; texts %q", a.Texts())
	}
	if send, ok := a.Find("Send"); !ok || send.Y+send.H > 420 {
		t.Errorf("with an image: Send is at %+v (found %v) in a view 420 high", send, ok)
	}
}

func TestAFileGoesToTheDraftItWasPickedFor(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.open("th-1")
	a.backend.during = func() {
		a.st.Navigate(state.Route{Kind: state.RouteThread, ID: "th-2"})
		ui.Flush()
	}
	a.attach("late.txt")
	if a.HasText("late.txt") {
		t.Fatal("the file shows in the thread opened since")
	}
	a.open("th-1")
	if !a.HasText("late.txt") {
		t.Fatalf("the file is gone; texts %q", a.Texts())
	}

	// The thread may be open again by the time the file is there.
	a.backend.during = func() {
		for _, id := range []string{"th-2", "th-1"} {
			a.st.Navigate(state.Route{Kind: state.RouteThread, ID: id})
			ui.Flush()
		}
	}
	a.attach("later.txt")
	a.Frame()
	if !a.HasText("late.txt") || !a.HasText("later.txt") {
		t.Fatalf("a file is gone; texts %q", a.Texts())
	}
	if n := len(a.st.Draft("th-1").Files); n != 2 {
		t.Errorf("%d files are kept, want 2", n)
	}
}

func TestALongPasteThatFailsGoesToTheDraftItWasPastedIn(t *testing.T) {
	text := strings.Repeat("0123456789\n", 4000) + "end"
	for name, since := range map[string][]string{"another thread is open": {"th-2"}, "it is open again": {"th-2", "th-1"}} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir()) // for the file of the paste
			a := openDraftApp(t, nil, true)
			a.open("th-1")
			a.write("Look at this:")
			a.backend.uploadErr = errors.New("no hub")
			a.backend.during = func() {
				for _, id := range since {
					a.st.Navigate(state.Route{Kind: state.RouteThread, ID: id})
					ui.Flush()
				}
			}
			a.SetClipboard(text)
			a.Key(ui.Cmd, ui.KeyV)
			a.Frame()
			for _, id := range []string{"th-2", "th-1", "th-2"} {
				a.open(id)
			}
			if len(a.backend.uploads) != 1 {
				t.Fatalf("%d uploads", len(a.backend.uploads))
			}
			if got, want := a.st.Draft("th-1").Text, "Look at this:\n\n"+text; got != want {
				t.Errorf("its draft has %d bytes, want %d", len(got), len(want))
			}
			if got := a.st.Draft("th-2"); !got.Empty() {
				t.Errorf("the other thread's draft has %d bytes", len(got.Text))
			}
		})
	}
}

// upload attaches a file outside the click, so that the app goes on meanwhile.
func (a *draftApp) upload(name string) {
	a.t.Helper()
	path := filepath.Join(a.t.TempDir(), name)
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		a.t.Fatal(err)
	}
	var picked func([]string)
	thread.OnPickAttachmentFiles = func(done func([]string)) { picked = done }
	a.t.Cleanup(func() { thread.OnPickAttachmentFiles = nil })
	if err := a.Click("Attach files"); err != nil {
		a.t.Fatal(err)
	}
	picked([]string{path})
	a.Frame()
}

func TestAMessageSentDuringAnUploadGoesOnceAfterIt(t *testing.T) {
	const text = "Look at this"
	for name, tc := range map[string]struct {
		during func(a *draftApp) // after Send
		err    error
		sent   bool
	}{
		"the chat stays open":  {sent: true},
		"another chat is open": {during: func(a *draftApp) { a.open("th-2") }, sent: true},
		"it is open again":     {during: func(a *draftApp) { a.open("th-2"); a.open("th-1") }, sent: true},
		"the upload fails":     {err: errors.New("no hub")},
		"it fails unseen":      {during: func(a *draftApp) { a.open("th-2") }, err: errors.New("no hub")},
		"the user takes it back": {during: func(a *draftApp) {
			if err := a.Click("Don't send yet"); err != nil {
				a.t.Error(err)
			}
		}},
		"it can't be kept unseen": {during: func(a *draftApp) {
			a.open("th-2")
			a.st.LoadUnsent(nil, nil, errors.New("no list"))
			a.st.SetConnection(state.ConnReconnecting)
		}},
		"the hub is another by then": {during: func(a *draftApp) { a.st.ActiveHub = state.HubProfileView{ID: "hub-2"} }},
	} {
		t.Run(name, func(t *testing.T) {
			a := openDraftApp(t, nil, true)
			a.open("th-1")
			a.write(text)
			a.backend.uploadErr = tc.err
			a.backend.during = func() {
				if err := a.Click("Send"); err != nil {
					t.Error(err)
				}
				a.Frame()
				if n := len(a.backend.sentMessages); n != 0 {
					t.Errorf("%d messages went without the file", n)
				}
				if tc.during != nil {
					tc.during(a)
				}
			}
			a.upload("notes.txt")
			a.Frame()
			if n := len(a.backend.sentMessages); tc.sent != (n == 1) || n == 1 && len(a.backend.sentMessages[0].AttachmentIDs) != 1 {
				t.Errorf("before the chat opens again: sent %+v", a.backend.sentMessages)
			}
			a.st.ActiveHub = state.HubProfileView{ID: "hub-1", Name: "One"}
			a.open("th-2")
			a.open("th-1")

			d := a.st.Draft("th-1")
			if !tc.sent {
				if len(a.backend.sentMessages) != 0 || d.Text != text {
					t.Errorf("sent %+v, draft %+v", a.backend.sentMessages, d)
				}
				return
			}
			if len(a.backend.sentMessages) != 1 {
				t.Fatalf("sent %d times", len(a.backend.sentMessages))
			}
			if m := a.backend.sentMessages[0]; m.ThreadID != "th-1" || m.Text != text || len(m.AttachmentIDs) != 1 {
				t.Errorf("sent %+v", m)
			}
			if !d.Empty() {
				t.Errorf("the draft is still there: %+v", d)
			}
		})
	}
}

func TestAnEditTakesAWaitingMessageBack(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(a *draftApp)
		text string
	}{
		"more text":  {func(a *draftApp) { a.write(" at this") }, "Look at this"},
		"a new line": {func(a *draftApp) { a.write(""); a.Key(ui.Shift, ui.KeyEnter) }, "Look"},
	} {
		t.Run(name, func(t *testing.T) {
			a := openDraftApp(t, nil, true)
			a.open("th-1")
			a.write("Look")
			a.backend.during = func() {
				if err := a.Click("Send"); err != nil {
					t.Error(err)
				}
				a.Frame()
				if !a.HasText("Sends when the upload is done") {
					t.Error("it doesn't wait")
				}
				tc.edit(a)
				a.Frame()
			}
			a.upload("notes.txt")
			if d := a.st.Draft("th-1"); len(a.backend.sentMessages) != 0 || strings.TrimSpace(d.Text) != tc.text || len(d.Files) != 1 {
				t.Errorf("sent %+v, draft %+v", a.backend.sentMessages, d)
			}
		})
	}
}

// Another client may change the chat while it doesn't show.
func TestAMessageThatWaitsUnseenGoesWithTheModelOfThen(t *testing.T) {
	a := openDraftApp(t, nil, true)
	th, _ := a.st.FindThread("th-1")
	set := func(model string) {
		now := *th
		now.ProviderID, now.ModelID = "claude", model
		a.st.UpsertThread(now)
	}
	set("before")
	a.open("th-1")
	a.write("Look")
	a.backend.during = func() {
		if err := a.Click("Send"); err != nil {
			t.Error(err)
		}
		a.open("th-2")
		set("after")
	}
	a.upload("notes.txt")
	if m := a.backend.sentMessages; len(m) != 1 || m[0].ModelID != "after" {
		t.Errorf("sent %+v", m)
	}
}

func TestAFileRemovedTakesAWaitingMessageBack(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.open("th-1")
	a.attach("first.txt")
	a.write("Look")
	a.backend.during = func() {
		for _, name := range []string{"Send", "Remove first.txt"} {
			if err := a.Click(name); err != nil {
				t.Error(err)
			}
			a.Frame()
		}
	}
	a.upload("notes.txt")
	if d := a.st.Draft("th-1"); len(a.backend.sentMessages) != 0 || d.Text != "Look" || len(d.Files) != 1 {
		t.Errorf("sent %+v, draft %+v", a.backend.sentMessages, d)
	}
}

// The upload stays with the draft it is for, and so does the wait for it.
func TestANewThreadThatWaitsStaysADraftInAnotherProject(t *testing.T) {
	for name, tc := range map[string]struct {
		beta   string            // its draft
		before func(a *draftApp) // it goes to that project
		during func(a *draftApp)
		file   string // the project whose draft has the file, or that it started in
		starts bool
	}{
		"the project has the same text":    {beta: "Look", file: "p-a"},
		"the draft goes along":             {file: "p-b"},
		"the draft goes along and is sent": {during: func(a *draftApp) { a.start() }, file: "p-b", starts: true},
		"back, and sent before the file":   {beta: "Other", during: func(a *draftApp) { a.pickProject("Beta", "Alpha"); a.start() }, file: "p-a", starts: true},
		"opened again, and sent before it": {beta: "Other", during: func(a *draftApp) {
			a.open("th-1")
			a.open("")
			a.pickProject("Beta", "Alpha")
			a.start()
		}, file: "p-a", starts: true},
		"opened again, and the draft goes along": {before: func(a *draftApp) {
			a.open("th-1")
			a.open("")
		}, during: func(a *draftApp) { a.start() }, file: "p-b", starts: true},
	} {
		t.Run(name, func(t *testing.T) {
			a := openDraftApp(t, nil, true)
			a.pickProject("Alpha", "Alpha")
			if tc.beta != "" {
				a.st.SetDraft("hub-1", state.NewThreadChat("p-b"), state.ComposerDraft{Text: tc.beta})
			}
			a.write("Look")
			a.backend.during = func() {
				a.start()
				if tc.before != nil {
					tc.before(a)
				}
				a.pickProject("Alpha", "Beta")
				if a.HasText("Sends when the upload is done") {
					t.Error("it waits in the other project")
				}
				if tc.during != nil {
					tc.during(a)
				}
			}
			a.upload("notes.txt")
			a.Frame()
			p := a.backend.launched.Thread
			if tc.starts {
				if p == nil || p.ProjectID != tc.file || p.InitialPrompt != "Look" || len(p.AttachmentIDs) != 1 {
					t.Errorf("started %+v", p)
				}
				return
			}
			if d := a.st.Draft(state.NewThreadChat(tc.file)); p != nil || d.Text != "Look" || len(d.Files) != 1 {
				t.Errorf("started %+v, draft %+v", p, d)
			}
		})
	}
}

func (a *draftApp) start() {
	a.t.Helper()
	if err := a.Click("Start"); err != nil {
		a.t.Errorf("%v; texts %q", err, a.Texts())
	}
	a.Frame()
}

func TestANewThreadThatWaitsStaysADraftOnceLeft(t *testing.T) {
	for name, leave := range map[string]bool{"it stays open": false, "another chat is open": true} {
		a := openDraftApp(t, nil, true)
		a.pickProject("Alpha", "Alpha")
		a.write("Start here")
		a.backend.during = func() {
			if err := a.Click("Start"); err != nil {
				t.Error(err)
			}
			if leave {
				a.open("th-2")
			}
		}
		a.upload("notes.txt")
		a.Frame()
		if p := a.backend.launched.Thread; leave != (p == nil) || p != nil && (p.InitialPrompt != "Start here" || len(p.AttachmentIDs) != 1) {
			t.Errorf("%s: started %+v", name, p)
		}
		if d := a.st.Draft(state.NewThreadChat("p-a")); d.Empty() == leave {
			t.Errorf("%s: the draft is %+v", name, d)
		}
	}
}

func TestNewThreadKeepsADraftPerProject(t *testing.T) {
	a := openDraftApp(t, nil, true)
	// What is typed goes along to a project without a draft.
	a.write("fix")
	a.pickProject("Alpha", "Beta")
	a.holds("fix")
	a.pickProject("Beta", "Alpha")
	a.holds("fix")
	a.open("th-1")
	a.st.SetDraft("hub-1", state.NewThreadChat("p-b"), state.ComposerDraft{Text: "for beta"})
	a.open("")
	a.holds("for beta") // The last one written.
	a.pickProject("Beta", "Alpha")
	a.holds("fix")
	a.write(" it")
	a.pickProject("Alpha", "Beta")
	a.holds("for beta")

	a.pickProject("Beta", "Alpha")
	a.write(" now")
	a.open("th-1")
	a = a.again()
	a.holds("fix it now") // Before the hub has said which projects there are.
	hubWithThreads(a.st)
	a.Frame()
	a.holds("fix it now")
	if !a.HasText("Alpha") {
		t.Errorf("not in its project; texts %q", a.Texts())
	}
	a.pickProject("Alpha", "Beta")
	a.holds("for beta")

	// A project that goes leaves its text to the next.
	a.st.Projects = a.st.Projects[:1]
	a.st.Notify()
	a.Frame()
	a.holds("fix it now\n\nfor beta")
}

func TestNewThreadComesBackWhereItWasToRun(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.pickProject("Alpha", "No project (Scratch)")
	a.write("just try")
	a.open("th-1")
	a.open("")
	a.holds("just try")
	if _, ok := a.Find("Project: No project (Scratch)"); !ok {
		t.Errorf("not in a scratch workspace: %q", a.Texts())
	}
	if err := a.Click("Start"); err != nil {
		t.Fatal(err)
	}
	if got := a.backend.createdThreads; len(got) != 1 || got[0].ProjectID != "" || got[0].WorktreeMode != "scratch" {
		t.Errorf("started %+v", got)
	}
}

func TestAPromptFromElsewhereLeavesWhatIsTyped(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.write("half written")
	a.st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-42", Project: "p-b"})
	a.Frame()
	a.holds("CAP-42")
	a.pickProject("Beta", "Alpha")
	a.holds("half written")
	a.st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-43"})
	a.Frame()
	a.holds("CAP-43\n\nhalf written")
}

func TestADraftStaysWithItsHub(t *testing.T) {
	a := openDraftApp(t, nil, true)
	// Hubs opened by their address have no ID of their own.
	a.st.SetDraft((state.HubProfileView{ID: "adhoc-remote", Address: "https://one"}).Key(), "th-1", state.ComposerDraft{Text: "x"})
	a.st.ActiveHub = state.HubProfileView{ID: "adhoc-remote", Address: "https://two"}
	if d := a.st.Draft("th-1"); !d.Empty() {
		t.Fatalf("another hub has %+v", d)
	}
	a.st.ForgetHubDrafts("https://one")
	a.st.ActiveHub = state.HubProfileView{ID: "hub-1", Name: "One"}
	a.write("on one")
	a.open("th-1")
	a.write("in a thread of one")
	a.open("")
	a.st.SwitchToHub(state.HubProfileView{ID: "hub-2", Name: "Two"})
	hubWithThreads(a.st) // with the same IDs, as a copied hub has
	a.Frame()
	a.holds("")
	a.write("on two")
	a.open("th-1")
	a.holds("")
	a.open("")
	a.st.SwitchToHub(state.HubProfileView{ID: "hub-1", Name: "One"})
	hubWithThreads(a.st)
	a.Frame()
	a.holds("on one")
	a.open("th-1")
	a.holds("in a thread of one")

	// A hub that comes back after a break shows the same draft.
	a.open("")
	a.pickProject("Alpha", "Beta")
	a.st.ResetForHubSwitch()
	a.Frame()
	a.holds("on one")
	hubWithThreads(a.st)
	a.Frame()
	a.holds("on one")
	a.write("!")
	if d := a.st.Draft(state.NewThreadChat("p-b")); d.Text != "on one!" {
		t.Errorf("Beta has %+v; all %+v", d, a.st.Drafts())
	}

	a.st.ForgetHubDrafts("hub-2")
	if d := a.st.Drafts(); len(d) != 2 {
		t.Errorf("after the other hub was removed: %+v", d)
	}
}

// Where a draft was to run comes back with it, whichever way it is opened.
func TestADraftComesBackWithItsWorkspace(t *testing.T) {
	for name, open := range map[string]func(a *draftApp){
		"picked": func(a *draftApp) { a.pickProject("Alpha", "Beta") },
		"from an issue": func(a *draftApp) {
			a.st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-42", Project: "p-b"})
			a.Frame()
		},
		"from an issue on another page": func(a *draftApp) {
			a.open("th-1")
			a.st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-42", Project: "p-b"})
			a.Frame()
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := openDraftApp(t, nil, true)
			a.st.Hosts = []protocol.Host{{ID: "box", Name: "workshop", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline}}
			a.st.Projects[1].Places = []protocol.ProjectPlace{{HostID: "box", RootPath: "/there"}}
			a.st.SetDraft("", state.NewThreadChat("p-b"), state.ComposerDraft{Text: "for beta", Start: &protocol.ThreadCreateParams{ProjectID: "p-b", HostID: "box", WorktreeMode: "checkout"}})
			a.st.Notify()
			a.Frame()
			open(a)
			if err := a.Click("Start"); err != nil {
				t.Fatal(err)
			}
			if got := a.backend.createdThreads; len(got) != 1 || got[0].ProjectID != "p-b" || got[0].HostID != "box" || got[0].WorktreeMode != "checkout" {
				t.Errorf("started %+v", got)
			}
		})
	}
}

// A project that was added by its address has no folder on any machine.
func TestADraftForASandboxStaysWithItsProject(t *testing.T) {
	a := openDraftApp(t, map[string]state.ComposerDraft{
		"hub-1 " + state.NewThreadChat("p-c"): {Text: "in a sandbox", Start: &protocol.ThreadCreateParams{ProjectID: "p-c", HostID: "cloud:boat", WorktreeMode: "worktree"}},
	}, false)
	a.st.Projects = []protocol.Project{{ID: "p-a", Name: "Alpha", RootPath: "/alpha"}, {ID: "p-c", Name: "Gamma", RepoIdentity: "github.com/x/gamma"}}
	a.st.Notify()
	a.Frame()
	a.holds("in a sandbox")
	if _, ok := a.Find("Project: Gamma"); !ok {
		t.Errorf("not in its project: %q", a.Texts())
	}
}

// The app opens on New thread before the hub has said that it no longer knows
// the launch that a draft was for.
func TestADraftOfAForgottenLaunchReachesTheOpenComposer(t *testing.T) {
	for _, listed := range []string{"projects later", "projects at once", "projects before"} {
		t.Run(listed, func(t *testing.T) {
			a := openDraftApp(t, map[string]state.ComposerDraft{"hub-1 pending-1": {Text: "and then"}}, listed == "projects before")
			a.write("typed")
			a.c.Post(func() { // The views follow once it returns.
				a.st.ApplyLaunches(nil, time.Now())
				if listed == "projects at once" {
					hubWithThreads(a.st)
				}
			})
			if listed == "projects before" {
				a.Frame()
				a.holds("typed")
				a.open("th-1")
				if d := a.st.Draft(state.NewThreadChat("")); d.Text != "and then" {
					t.Errorf("it is gone: %+v", a.st.Drafts())
				}
				return
			}
			if listed == "projects later" {
				a.Frame()
				a.holds("typed\n\nand then")
				hubWithThreads(a.st)
			}
			a.Frame()
			a.holds("typed\n\nand then")
			a.open("th-1")
			if d := a.st.Drafts(); len(d) != 1 || d["hub-1 "+state.NewThreadChat("p-a")].Text != "typed\n\nand then" {
				t.Errorf("kept %+v", d)
			}
		})
	}
}
