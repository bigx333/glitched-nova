package state

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// hubOnly is a backend that must only be called through the one it pins.
type hubOnly struct {
	BaseBackend
	t      *testing.T
	pinned *[]string // the methods called on the pinned one
}

func (b hubOnly) PinHub(HubProfileView) Backend { return actionHub{calls: b.pinned} }

func (b hubOnly) Call(_ context.Context, method string, _, _ any) error {
	b.t.Errorf("%s went to the hub on screen", method)
	return nil
}

func (b hubOnly) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.t.Error("thread.update went to the hub on screen")
	return protocol.Thread{}, nil
}

type actionHub struct {
	BaseBackend
	calls *[]string
}

func (b actionHub) note(method string) { *b.calls = append(*b.calls, method) }

func (b actionHub) Call(_ context.Context, method string, _, _ any) error { b.note(method); return nil }

func (b actionHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.note("update")
	return protocol.Thread{ID: p.ID}, nil
}

func (b actionHub) ArchiveThread(context.Context, string, bool) error { b.note("archive"); return nil }
func (b actionHub) PinThread(context.Context, string, bool) error     { b.note("pin"); return nil }
func (b actionHub) DeleteThread(context.Context, protocol.ThreadDeleteParams) error {
	b.note("delete")
	return nil
}

// An action that runs after a switch to another hub goes to the hub it was
// meant for, and changes nothing on the new one.
func TestThreadActionsStayOnTheirHub(t *testing.T) {
	for name, act := range map[string]func(*AppState, RunCall){
		"archive": func(s *AppState, run RunCall) { s.ArchiveThread(run, "t") },
		"pin":     func(s *AppState, run RunCall) { s.PinThread(run, "t", true) },
		"demote":  func(s *AppState, run RunCall) { s.DemoteCaptain(run, "t") },
		"delete":  func(s *AppState, run RunCall) { s.DeleteCaptain(run, "t", "T", func() { t.Error("told of a delete") }) },
		"retry":   func(s *AppState, run RunCall) { s.RetryCaptain(run, protocol.Thread{ID: "t"}) },
		"branch":  func(s *AppState, run RunCall) { s.SwitchBranch(run, "t", "/w", "b") },
		"project": func(s *AppState, run RunCall) { s.MoveThreadToProject(run, "t", "p", "checkout", "", "", nil) },
		"machine": func(s *AppState, run RunCall) {
			s.MoveThreadToHost(run, "t", "h", func(string) { t.Error("opened a thread") }, nil)
		},
	} {
		var calls []string
		s := NewAppState(hubOnly{t: t, pinned: &calls})
		s.UpsertThread(protocol.Thread{ID: "t", Title: "T"})
		var later func()
		act(s, func(_ time.Duration, work func(context.Context) error, done func(error)) {
			later = func() { done(work(context.Background())) }
		})
		s.ResetForHubSwitch()
		s.UpsertThread(protocol.Thread{ID: "t", Title: "Another"})
		before, toasts := s.Threads[0], len(s.Toasts)
		later()
		if len(calls) == 0 {
			t.Errorf("%s: nothing was sent", name)
		}
		if len(s.Threads) != 1 || s.Threads[0].Title != before.Title || s.Threads[0].Pinned || s.Threads[0].Archived || len(s.Toasts) != toasts {
			t.Errorf("%s: changed the new hub: %+v, toasts %+v", name, s.Threads, s.Toasts)
		}
	}
}

// Crew known only from a Captain's roster can become a Captain; a thread that
// can't any more gets no question.
func TestConfirmMakeCaptainFindsCrewOfARoster(t *testing.T) {
	s := NewAppState(BaseBackend{})
	s.UnrecordedCaptains = []string{}
	s.Hosts = []protocol.Host{{ID: "h", Kind: protocol.HostKindSandbox, Enabled: true}}
	s.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "h", State: "running"}}
	s.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "c", Title: "Crew", HostID: "h", ProjectID: "p", CaptainID: "cap"}}}
	run := func(time.Duration, func(context.Context) error, func(error)) {}
	s.ConfirmMakeCaptain(run, "c")
	if s.Modal == nil || s.Modal.TargetID != "c" {
		t.Fatalf("no question: %+v", s.Modal)
	}
	s.ResetForHubSwitch()
	if s.Modal != nil {
		t.Fatal("the question outlived its hub")
	}
	s.ConfirmMakeCaptain(run, "c")
	if s.Modal != nil {
		t.Fatal("asked about a thread that is gone")
	}
}

// A move whose old thread may not have been archived leaves it on screen, in
// the lists and in its Captain's roster.
func TestMoveKeepsTheOldThreadOnAWarning(t *testing.T) {
	for _, warnings := range [][]string{nil, {"failed to archive remote source thread: gone"}} {
		s := NewAppState(movingBackend{warnings: warnings})
		s.UpsertThread(protocol.Thread{ID: "t"})
		s.CaptainRosters = map[string][]protocol.Thread{"cap": {{ID: "t"}}}
		s.MoveThreadToHost(runNow, "t", "h", func(string) {}, nil)
		old, _ := s.FindThread("t")
		if want := warnings == nil; old.Archived != want || s.CaptainRosters["cap"][0].Archived != want {
			t.Errorf("warnings %q: archived %v, in the roster %v", warnings, old.Archived, s.CaptainRosters["cap"][0].Archived)
		}
	}
}

// What stays in the old thread is no warning: the old thread is archived.
func TestMoveSaysWhatIsOnlyInTheOldThread(t *testing.T) {
	s := NewAppState(movingBackend{left: "earlier messages"})
	s.UpsertThread(protocol.Thread{ID: "t"})
	s.MoveThreadToHost(runNow, "t", "h", func(string) {}, nil)
	if old, _ := s.FindThread("t"); !old.Archived {
		t.Error("the old thread isn't archived")
	}
	if len(s.Toasts) != 1 || !strings.HasSuffix(s.Toasts[0].Body, " · Only in the old thread: earlier messages") {
		t.Errorf("toasts = %+v", s.Toasts)
	}
}

// A move that the hub gives up leaves the user on the old thread, with the reason.
func TestFailedMoveStaysOnTheOldThread(t *testing.T) {
	s := NewAppState(movingBackend{err: errors.New("the conversation didn't arrive")})
	s.UpsertThread(protocol.Thread{ID: "t"})
	s.MoveThreadToHost(runNow, "t", "h", func(id string) { t.Error("opened", id) }, nil)
	if old, _ := s.FindThread("t"); old.Archived || len(s.Threads) != 1 {
		t.Errorf("threads = %+v", s.Threads)
	}
	if len(s.Toasts) != 1 || s.Toasts[0].Kind != ToastError || !strings.Contains(s.Toasts[0].Body, "didn't arrive") {
		t.Errorf("toasts = %+v", s.Toasts)
	}
}

type movingBackend struct {
	BaseBackend
	warnings []string
	left     string
	err      error
}

func (b movingBackend) Call(_ context.Context, _ string, _, result any) error {
	if b.err != nil {
		return b.err
	}
	*result.(*protocol.ThreadMoveHostResult) = protocol.ThreadMoveHostResult{TargetThread: protocol.Thread{ID: "new"}, Warnings: b.warnings, OnlyInOldThread: b.left}
	return nil
}

// A run that starts before the answer to a stop comes still shows, and can be
// stopped (CAP-135).
func TestStopLeavesALaterRun(t *testing.T) {
	for later, want := range map[string]string{"": "", "r2": "r2"} {
		s := NewAppState(BaseBackend{})
		s.Threads = []protocol.Thread{{ID: "t", Status: protocol.ThreadStatusWorking, ActiveRunID: "r1"}}
		s.StopThread(func(_ time.Duration, _ func(ctx context.Context) error, done func(err error)) {
			if later != "" {
				s.UpdateThreadCopies("t", func(th *protocol.Thread) { th.ActiveRunID = later })
			}
			done(nil)
		}, "t")
		if th := s.Threads[0]; th.ActiveRunID != want || s.CanStop("t") != (want != "") {
			t.Errorf("later run %q: %s, run %q", later, th.Status, th.ActiveRunID)
		}
	}
}

type checkoutHub struct {
	BaseBackend
	refuses string
	sent    *[]string
}

func (h checkoutHub) Call(_ context.Context, _ string, params, _ any) error {
	b := params.(protocol.GitCheckoutParams).Branch
	*h.sent = append(*h.sent, b)
	if strings.Contains(h.refuses, b) {
		return errors.New("local changes")
	}
	return nil
}

// The hub gets one switch at a time, and the last one asked for meanwhile. What
// Git refuses doesn't stay on screen.
func TestSwitchBranchShowsTheBranchThatStands(t *testing.T) {
	for refuses, want := range map[string]string{"": "c", "a": "c", "c": "a", "a c": "main"} {
		var sent []string
		s := NewAppState(checkoutHub{refuses: refuses, sent: &sent})
		s.UpsertThread(protocol.Thread{ID: "t", Branch: "main"})
		var answer []func()
		run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
			answer = append(answer, func() { done(work(context.Background())) })
		}
		for _, b := range []string{"a", "b", "c"} {
			s.SwitchBranch(run, "t", "/w", b)
			if s.Threads[0].Branch != b || len(answer) != 1 {
				t.Errorf("shows %q for %q, %d sent", s.Threads[0].Branch, b, len(answer))
			}
		}
		answer[0]()
		if s.Threads[0].Branch != "c" {
			t.Errorf("shows %q while the hub works on c", s.Threads[0].Branch)
		}
		answer[1]()
		if got := s.Threads[0].Branch; got != want || !slices.Equal(sent, []string{"a", "c"}) || len(s.branchSwitches) != 0 {
			t.Errorf("refused %q: shows %q, want %q; sent %q, left %v", refuses, got, want, sent, s.branchSwitches)
		}
	}
}

// A switch that waits isn't sent once the thread has moved, and the late answer to
// one doesn't change the branch in the new folder.
func TestSwitchBranchEndsWithTheFolder(t *testing.T) {
	var sent []string
	s := NewAppState(checkoutHub{refuses: "new", sent: &sent})
	s.UpsertThread(protocol.Thread{ID: "t", WorktreePath: "/old", Branch: "main"})
	var answer []func()
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		answer = append(answer, func() { done(work(context.Background())) })
	}
	s.SwitchBranch(run, "t", "/old", "a")
	s.SwitchBranch(run, "t", "/old", "b")
	s.UpsertThread(protocol.Thread{ID: "t", WorktreePath: "/new", Branch: "there"})
	s.SwitchBranch(run, "t", "/new", "new")
	answer[0]()
	answer[1]()
	if got := s.Threads[0].Branch; got != "there" || !slices.Equal(sent, []string{"a", "new"}) || len(s.branchSwitches) != 0 {
		t.Errorf("shows %q, sent %q, left %v", got, sent, s.branchSwitches)
	}
}

func TestSwitchBranchEndsWithAMoveToAnotherMachine(t *testing.T) {
	for name, move := range map[string]func(*protocol.Thread){
		"archived":     func(th *protocol.Thread) { th.Archived = true },
		"another host": func(th *protocol.Thread) { th.HostID = "box" },
	} {
		var sent []string
		s := NewAppState(checkoutHub{sent: &sent})
		s.UpsertThread(protocol.Thread{ID: "t", WorktreePath: "/w", Branch: "main"})
		var answer func()
		run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
			answer = func() { done(work(context.Background())) }
		}
		s.SwitchBranch(run, "t", "/w", "a")
		s.SwitchBranch(run, "t", "/w", "b")
		s.UpdateThreadCopies("t", move)
		answer()
		if !slices.Equal(sent, []string{"a"}) || len(s.branchSwitches) != 0 {
			t.Errorf("%s: sent %q, left %v", name, sent, s.branchSwitches)
		}
	}
}

type movedHub struct{ BaseBackend }

func (movedHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{ID: p.ID, WorktreePath: *p.WorktreePath, UpdatedAt: time.Unix(1, 0)}, nil
}

// The answer to a move leaves a later one alone.
func TestLateMoveKeepsTheNewerPlace(t *testing.T) {
	s := NewAppState(movedHub{})
	s.UpsertThread(protocol.Thread{ID: "t"})
	s.MoveThreadToProject(func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(context.Background())
		s.UpsertThread(protocol.Thread{ID: "t", WorktreePath: "/later", UpdatedAt: time.Unix(2, 0)})
		done(err)
	}, "t", "p", "existing_worktree", "/first", "", nil)
	if got := s.Threads[0].WorktreePath; got != "/later" {
		t.Errorf("shows %q", got)
	}
}
