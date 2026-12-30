package mobile

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// diffsHub has the changes of a thread, and notes what it was asked to do.
type diffsHub struct {
	*mockMobileBackend
	files []protocol.DiffFile
	asked []protocol.GitDiffParams
	done  []any
	fail  map[string]error // by method
}

func (h *diffsHub) Call(ctx context.Context, method string, params, result any) error {
	if err := h.fail[method]; err != nil {
		return err
	}
	switch p := params.(type) {
	case protocol.GitDiffParams:
		h.asked = append(h.asked, p)
		return copyJSON(protocol.GitDiffResult{Files: h.files}, result)
	case protocol.GitCommitParams:
		h.done, h.files = append(h.done, p), nil
		return copyJSON(protocol.GitCommitResult{SHA: "0123456789"}, result)
	case protocol.GitPushParams, protocol.PRCreateParams:
		h.done = append(h.done, p)
		return nil
	}
	if method == protocol.MethodGitTurns {
		return copyJSON(protocol.GitTurnsResult{Turns: []protocol.TurnDiff{
			{TurnIndex: 1, FromSHA: "a", ToSHA: "b"}, {TurnIndex: 2, FromSHA: "b", ToSHA: "c"},
		}}, result)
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
	return hub, st, sh, newPhoneTester(st, sh)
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
	press(t, tt, "README.md, 1 added, 0 deleted")
	wantTexts(t, tt, "README.md", "+1")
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
	hub, st, sh, tt := diffsPhone(t)
	sh.openPage(diffsPage, "th-1")
	advanceFrames(tt, 300*time.Millisecond)
	ch := perHub(sh, newDiffsUI).of("th-1")

	press(t, tt, "Commit")
	ch.CommitMsg.Set("Keep the place")
	tt.Frame()
	hub.fail[protocol.MethodGitCommit] = errors.New("hook says no")
	press(t, tt, "Submit commit")
	wantTexts(t, tt, "hook says no")
	if got := ch.CommitMsg.Peek(); got != "Keep the place" || len(hub.done) != 0 {
		t.Fatalf("the message is %q, done %+v", got, hub.done)
	}
	delete(hub.fail, protocol.MethodGitCommit)
	press(t, tt, "Commit")
	press(t, tt, "Commit & Push")
	want := []any{
		protocol.GitCommitParams{HostID: "h-1", WorktreePath: "/srv/work", ThreadID: "th-1", Message: "Keep the place"},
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
	press(t, tt, "Open PR")
	th, _ := st.FindThread("th-1")
	if got := ch.PRTitle.Peek(); got != strings.TrimSpace(th.Title) {
		t.Errorf("the title is %q", got)
	}
	press(t, tt, "Create PR")
	if p, ok := hub.done[len(hub.done)-1].(protocol.PRCreateParams); !ok || p.ThreadID != "th-1" || p.HeadBranch != "feat/place" || p.Title != th.Title {
		t.Fatalf("the hub was asked for %+v", hub.done)
	}
	wantTexts(t, tt, "PR created")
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
