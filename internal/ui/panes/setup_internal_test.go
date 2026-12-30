package panes

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type setupBackend struct{ state.BaseBackend }

func (setupBackend) Call(_ context.Context, method string, params, result any) error {
	if p, ok := params.(protocol.ProjectSetupRunParams); ok {
		*result.(*protocol.ProjectSetup) = protocol.ProjectSetup{ProjectID: p.ProjectID, LastLog: "of the run"}
		return nil
	}
	id := params.(protocol.IDParams).ID
	if method != protocol.MethodProjectSetupGet || id == "none" {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "not found", false)
	}
	*result.(*protocol.ProjectSetup) = protocol.ProjectSetup{ProjectID: id, InstallScript: "of " + id}
	return nil
}

// A thread that moves to another project shows and runs that one's setup, even
// if the answer about the first comes last.
func TestSetupIsOfTheThreadsProject(t *testing.T) {
	st := state.NewAppState(setupBackend{})
	st.Projects = []protocol.Project{{ID: "a"}, {ID: "b"}, {ID: "none"}}
	move := func(project string) { st.UpsertThread(protocol.Thread{ID: "t", ProjectID: project}) }
	var answers []func()
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(t.Context())
		answers = append(answers, func() { done(err) })
	}
	s := NewSetup()
	move("a")
	s.Load(st, run, "t")
	move("b")
	s.Load(st, run, "t")
	answers[1]()
	answers[0]()
	if got := s.Info.Peek().InstallScript; got != "of b" || s.Loading.Peek() {
		t.Fatalf("after moving to b: %q, loading %v", got, s.Loading.Peek())
	}
	move("none")
	s.Load(st, run, "t")
	if s.Info.Peek().InstallScript != "" {
		t.Fatal("still shows b while it loads")
	}
	answers[2]()
	if s.Info.Peek().InstallScript != "" || !s.Loaded.Peek() || s.Err.Peek() != "" {
		t.Fatalf("a project without scripts: %+v, %q", s.Info.Peek(), s.Err.Peek())
	}
}

// What was asked before a run and answered after it is older than its log.
func TestSetupLoadedBeforeARunStaysOut(t *testing.T) {
	st := state.NewAppState(setupBackend{})
	st.Projects = []protocol.Project{{ID: "a"}}
	st.UpsertThread(protocol.Thread{ID: "t", ProjectID: "a"})
	var answers []func()
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(t.Context())
		answers = append(answers, func() { done(err) })
	}
	s := NewSetup()
	s.Load(st, run, "t")
	s.Run(st, run, "t")
	answers[1]()
	answers[0]()
	if len(answers) != 2 {
		t.Fatalf("asked %d times", len(answers))
	}
	if got := s.Info.Peek().LastLog; got != "of the run" || s.Loading.Peek() || s.Running.Peek() {
		t.Fatalf("log %q, loading %v, running %v", got, s.Loading.Peek(), s.Running.Peek())
	}
}

// A change that is announced during a run is read after it.
func TestSetupChangedDuringARunIsRead(t *testing.T) {
	st := state.NewAppState(setupBackend{})
	st.Projects = []protocol.Project{{ID: "a"}}
	st.UpsertThread(protocol.Thread{ID: "t", ProjectID: "a"})
	var end func()
	s := NewSetup()
	s.Run(st, func(_ time.Duration, work func(context.Context) error, done func(error)) {
		err := work(t.Context())
		end = func() { done(err) }
	}, "t")
	now := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(t.Context())) }
	s.Load(st, now, "t")
	if s.Info.Peek().InstallScript != "" {
		t.Fatal("read during the run")
	}
	ended := end
	ended()
	end() // of the Load
	if got := s.Info.Peek().InstallScript; got != "of a" {
		t.Fatalf("shows %q", got)
	}
}
