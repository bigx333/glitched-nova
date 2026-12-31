package mobile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// diffsHub has the changes of a thread, and notes what it was asked to do.
type diffsHub struct {
	*mockMobileBackend
	files  []protocol.DiffFile
	top    string // the repository
	in     string // the thread's folder in it
	asked  []protocol.GitDiffParams
	done   []any
	fail   map[string]error // by method
	turns  int              // how many, 2 if 0
	status protocol.GitStatus
	draft  protocol.PullDraft
}

func (h *diffsHub) Call(ctx context.Context, method string, params, result any) error {
	if err := h.fail[method]; err != nil {
		return err
	}
	switch p := params.(type) {
	case protocol.GitDiffParams:
		if p.Recount { // It only counts: nobody asked for the changes.
			return copyJSON(protocol.GitDiffResult{Scope: protocol.DiffScopeUncommitted}, result)
		}
		h.asked = append(h.asked, p)
		return copyJSON(protocol.GitDiffResult{Files: h.files, Top: h.top, Folder: h.in}, result)
	case protocol.GitStatusParams:
		return copyJSON(h.status, result)
	case protocol.PullDraftParams:
		return copyJSON(h.draft, result)
	case protocol.GitCommitParams:
		h.done, h.files = append(h.done, p), nil
		return copyJSON(protocol.GitCommitResult{SHA: "0123456789"}, result)
	case protocol.GitRevertParams:
		h.done = append(h.done, p)
		return copyJSON(protocol.GitRevertResult{Undo: "undo-1"}, result)
	case protocol.GitPushParams, protocol.PRCreateParams:
		h.done = append(h.done, p)
		return nil
	}
	if p, ok := params.(protocol.IDParams); ok && method == protocol.MethodGitTurns && p.ID == "th-1" { // as the hub reads it
		turns := []protocol.TurnDiff{{TurnIndex: 1, FromSHA: "a", ToSHA: "b"}, {TurnIndex: 2, FromSHA: "b", ToSHA: "c"}}
		for i := 3; i <= h.turns; i++ {
			turns = append(turns, protocol.TurnDiff{TurnIndex: i, FromSHA: "c", ToSHA: "d"})
		}
		return copyJSON(protocol.GitTurnsResult{Turns: turns}, result)
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func phoneDiffFiles() []protocol.DiffFile {
	var out []protocol.DiffFile
	for _, f := range phonePullFiles() {
		out = append(out, f.DiffFile)
	}
	return out
}

func diffsPhone(t *testing.T) (*diffsHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	hub := &diffsHub{mockMobileBackend: be, files: phoneDiffFiles(), fail: make(map[string]error)}
	st.Backend = hub
	th, _ := st.FindThread("th-1")
	th.WorktreePath, th.Branch, th.HostID = "/srv/work", "feat/place", "h-1"
	sh := NewShell()
	sh.MachinesFetched, sh.HubsFetched = true, true
	return hub, st, sh, newPhoneTester(t, st, sh)
}

func TestPhoneDiffs(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	sh.openThread(st, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Thread menu")
	press(t, tt, "Diffs")
	wantTexts(t, tt, "Uncommitted", "README.md", "logo.png", "+4")
	if p := hub.asked[0]; p.ThreadID != "th-1" || p.WorktreePath != "/srv/work" || p.HostID != "h-1" || p.Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("the hub was asked for %+v", p)
	}
	asked := len(hub.asked)
	press(t, tt, "README.md, 1 added, 0 deleted")
	wantTexts(t, tt, "README.md", "+1")
	if len(hub.asked) != asked {
		t.Error("a file that is there was asked for again")
	}
	back(tt)

	press(t, tt, "Changes shown: Uncommitted")
	press(t, tt, "Turn #1")
	if p := hub.asked[len(hub.asked)-1]; p.Scope != protocol.DiffScopeTurn || p.FromSHA != "a" || p.ToSHA != "b" {
		t.Fatalf("the hub was asked for %+v", p)
	}
	press(t, tt, "Changes shown: Turn #1")
	press(t, tt, "Uncommitted changes")
	back(tt)
	if sh.ActiveThreadID != "th-1" {
		t.Errorf("back leads to %q", sh.ActiveThreadID)
	}

	// The More tab doesn't list it.
	sh.openTab(TabMore)
	advanceFrames(tt, 300*time.Millisecond)
	wantNoTexts(t, tt, "Diffs")
}

func TestPhoneCommitPushAndPR(t *testing.T) {
	hub, _, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	ch := perHub(sh, newDiffsUI).of("th-1")

	press(t, tt, "Commit")
	ch.CommitMsg.Set("Keep the place")
	tt.Frame()
	hub.fail[protocol.MethodGitCommitFiles] = errors.New("hook says no")
	press(t, tt, "Submit commit")
	wantTexts(t, tt, "hook says no")
	if got := ch.CommitMsg.Peek(); got != "Keep the place" || len(hub.done) != 0 {
		t.Fatalf("the message is %q, done %+v", got, hub.done)
	}
	delete(hub.fail, protocol.MethodGitCommitFiles)
	var files []string // as they are shown
	for _, f := range hub.files {
		files = append(files, f.Path)
	}
	press(t, tt, "Commit")
	press(t, tt, "Commit & Push")
	want := []any{
		protocol.GitCommitParams{HostID: "h-1", WorktreePath: "/srv/work", ThreadID: "th-1", Message: "Keep the place", Paths: files},
		protocol.GitPushParams{HostID: "h-1", WorktreePath: "/srv/work", ThreadID: "th-1", Branch: "feat/place", SetUpstream: true},
	}
	if !reflect.DeepEqual(hub.done, want) {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	wantTexts(t, tt, "Committed & pushed", "No changes")
	wantNoTexts(t, tt, "hook says no")

	press(t, tt, "Push")
	if !reflect.DeepEqual(hub.done[len(hub.done)-1], want[1]) {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	hub.draft = protocol.PullDraft{Branch: "feat/place", Title: "Keep the place", Local: true, Known: true, Commits: 1}
	press(t, tt, "Open PR")
	if got := ch.PRTitle.Peek(); got != "Keep the place" { // of the commit, not of the chat
		t.Errorf("the title is %q", got)
	}
	press(t, tt, "Create PR")
	if p, ok := hub.done[len(hub.done)-1].(protocol.PRCreateParams); !ok || p.ThreadID != "th-1" || p.HeadBranch != "feat/place" || p.Title != "Keep the place" {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	wantTexts(t, tt, "PR created")
}

func TestPhonePushLostReply(t *testing.T) {
	hub, _, sh, tt := diffsPhone(t)
	hub.status.Unpushed = 1
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "1 commit not pushed")
	hub.status.Unpushed = 0 // The push took effect, but its answer was lost.
	hub.fail[protocol.MethodGitPush] = fmt.Errorf("%w: failed to get reader", client.ErrConnectionLost)
	press(t, tt, "Push")
	wantTexts(t, tt, "The connection was lost. The push may have gone through.")
	wantNoTexts(t, tt, "1 commit not pushed", "Push failed", "failed to get reader")
}

func TestPhoneDiffsOfAnotherHub(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	perHub(sh, newDiffsUI).of("th-1").CommitMsg.Set("half written")
	st.ResetForHubSwitch()
	st.Connection = state.ConnConnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	ch := perHub(sh, newDiffsUI).of("th-1")
	if len(ch.Files) != 0 || ch.CommitMsg.Peek() != "half written" {
		t.Errorf("%d files, message %q", len(ch.Files), ch.CommitMsg.Peek())
	}
	wantNoTexts(t, tt, "README.md")
}

// Files are never shown as those of another choice.
func TestPhoneDiffsOfAFailedChoice(t *testing.T) {
	hub, _, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "README.md")
	hub.fail[protocol.MethodGitDiff] = errors.New("no such commit")
	press(t, tt, "Changes shown: Uncommitted")
	press(t, tt, "Turn #1")
	wantTexts(t, tt, "Turn #1", "Couldn't load the changes", "no such commit")
	wantNoTexts(t, tt, "README.md")
	hub.fail[protocol.MethodGitDiff] = state.ErrBackendUnavailable
	press(t, tt, "Refresh")
	wantTexts(t, tt, "Couldn't load the changes")
	wantNoTexts(t, tt, "No changes")
}

func TestPhoneDiffsManyTurns(t *testing.T) {
	hub, _, sh, tt := diffsPhone(t)
	hub.turns = 500
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Changes shown: Uncommitted")
	wantTexts(t, tt, "Turn #500")
	rows := 0
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, "Turn #") {
			rows++
		}
	}
	if rows > 40 {
		t.Errorf("%d rows are built", rows)
	}
}

// What was read stays while the hub is away, but nothing can be sent.
func TestPhoneDiffsOffline(t *testing.T) {
	hub, st, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	d := perHub(sh, newDiffsUI)
	d.of("th-1").CommitMsg.Set("Keep the place")
	press(t, tt, "Commit")
	asked := len(hub.asked)
	st.Connection = state.ConnDisconnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "README.md", "Not connected to the hub. These are the changes as last seen.")
	_ = tt.Click("Submit commit") // It may say that it is off.
	advanceFrames(tt, 300*time.Millisecond)
	if len(hub.done) != 0 || len(hub.asked) != asked {
		t.Fatalf("the hub was asked for %+v and %d diffs", hub.done, len(hub.asked)-asked)
	}
	st.Connection = state.ConnConnected
	st.Notify()
	advanceFrames(tt, 300*time.Millisecond)
	if len(hub.asked) != asked+1 {
		t.Errorf("back online it asked for %d diffs", len(hub.asked)-asked)
	}
}

// What comes of a push to one hub isn't told on the next.
func TestPhoneDiffsLateAnswer(t *testing.T) {
	for _, fails := range []error{nil, errors.New("rejected")} {
		_, st, sh, _ := diffsPhone(t)
		ch := perHub(sh, newDiffsUI).of("th-1")
		var answer func(error)
		later := func(_ time.Duration, _ func(context.Context) error, done func(error)) { answer = done }
		for _, call := range []func(){
			func() { ch.Push(st, later, "th-1") },
			func() { ch.CommitMsg.Set("x"); ch.Commit(st, later, "th-1", true, func() {}) },
			func() { ch.PRTitle.Set("x"); ch.CreatePR(st, later, "th-1", func() {}) },
		} {
			call()
			st.ResetForHubSwitch()
			st.Toasts = nil
			answer(fails)
			if len(st.Toasts) != 0 {
				t.Errorf("the next hub's user reads %+v", st.Toasts)
			}
			if ch.Busy.Peek() {
				t.Error("still busy")
			}
		}
	}
}

func TestPhoneDiffsDraftsAreWritten(t *testing.T) {
	_, st, sh, _ := diffsPhone(t)
	d := perHub(sh, newDiffsUI)
	d.of("th-1").SuggestPR(st, st.RunAsync, "th-1")
	if d.of("th-1").PRTitle.Peek() == "" {
		t.Fatal("no title is suggested")
	}
	if got := d.onlyDrafts().(*diffsUI).of("th-1").PRTitle.Peek(); got != "" {
		t.Errorf("a suggestion is kept as a draft: %q", got)
	}
	d.of("th-1").PRTitle.Set("Mine")
	if got := d.onlyDrafts().(*diffsUI).of("th-1").PRTitle.Peek(); got != "Mine" {
		t.Errorf("the title written is %q", got)
	}
}

// On the smallest phone too, the keyboard leaves what one writes in view.
func TestSheetsAboveTheKeyboard(t *testing.T) {
	const keyboard, height, firstLine = 336, 568, 32
	diffs := func(name string) func(t *testing.T) *ui.Tester {
		return func(t *testing.T) *ui.Tester {
			_, _, sh, tt := diffsPhone(t)
			sh.openPage(diffsPage, "th-1")
			advanceFrames(tt, 300*time.Millisecond)
			perHub(sh, newDiffsUI).sheets[name].Set(true)
			return tt
		}
	}
	pull := func(sheet func(*pullsUI) *ui.Signal[bool]) func(t *testing.T) *ui.Tester {
		return func(t *testing.T) *ui.Tester {
			hub, _, sh, tt := pullsPhone(t)
			sh.openPage(pullsPage, hub.pulls[0].ID)
			advanceFrames(tt, 300*time.Millisecond)
			sheet(perHub(sh, newPullsUI)).Set(true)
			return tt
		}
	}
	for _, tc := range []struct {
		field string
		open  func(t *testing.T) *ui.Tester
	}{
		{"Commit message", diffs(diffsCommit)},
		{"PR description", diffs(diffsPR)},
		{"Prompt", pull(func(ps *pullsUI) *ui.Signal[bool] { return ps.chat })},
	} {
		tt := tc.open(t)
		tt.Resize(320, height)
		advanceFrames(tt, 500*time.Millisecond)
		if err := tt.Focus(tc.field); err != nil {
			t.Fatal(err)
		}
		tt.SetInsets(20, 0, keyboard, 0)
		advanceFrames(tt, 600*time.Millisecond)
		b, ok := tt.Find(tc.field)
		if !ok || b.Y < 20 || b.Y+firstLine > height-keyboard {
			t.Errorf("%s is at %+v, the keyboard from %d", tc.field, b, height-keyboard)
		}
	}
}

// The commit sheet lists the files, all of them on, also where other changes show.
func TestPhoneCommitTakesTheChosenFiles(t *testing.T) {
	hub, _, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	press(t, tt, "Changes shown: Uncommitted")
	press(t, tt, "Turn #1")
	files := slices.Clone(hub.files)
	press(t, tt, "Commit")
	if p := hub.asked[len(hub.asked)-1]; p.Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("the files are of %+v", p)
	}
	wantTexts(t, tt, fmt.Sprintf("All %d files in this commit.", len(files)))
	tt.Resize(320, 844)
	advanceFrames(tt, 300*time.Millisecond)

	for _, name := range []string{"All files", files[0].Path} {
		if a, ok := tt.AccessByRole(ui.RoleSwitch, "Commit "+name); !ok || a.Bounds.X < 0 || a.Bounds.X+a.Bounds.W > 320 {
			t.Errorf("the switch of %s is at %+v", name, a.Bounds)
		}
	}
	press(t, tt, "Commit "+files[0].Path)
	wantTexts(t, tt, fmt.Sprintf("%d of %d files in this commit.", len(files)-1, len(files)))
	perHub(sh, newDiffsUI).of("th-1").CommitMsg.Set("some")
	tt.Frame()
	press(t, tt, "Submit commit")
	p, ok := hub.done[len(hub.done)-1].(protocol.GitCommitParams)
	if !ok || len(p.Paths)+len(p.Deleted) < len(files)-1 || slices.Contains(p.Paths, files[0].Path) {
		t.Errorf("the hub was asked for %+v", hub.done)
	}
}
