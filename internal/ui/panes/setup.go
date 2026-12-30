package panes

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	setupLoadTimeout = 30 * time.Second
	setupRunTimeout  = 10 * time.Minute // it installs packages
)

// Setup is the setup of a thread's project: its scripts, how they last went,
// and running them again in the thread's folder. The Setup pane and the phone
// share it.
type Setup struct {
	Info    *ui.Signal[protocol.ProjectSetup]
	Loaded  *ui.Signal[bool]
	Loading *ui.Signal[bool]
	Running *ui.Signal[bool] // by this app
	Err     *ui.Signal[string]

	project string // that Info is of: a thread can move to another
	asked   int    // counts Loads and Runs, for late answers
	missed  bool   // a Load during a Run
}

func NewSetup() *Setup {
	return &Setup{
		Info:    ui.NewSignalFunc(protocol.ProjectSetup{}, nil),
		Loaded:  ui.NewSignal(false),
		Loading: ui.NewSignal(false),
		Running: ui.NewSignal(false),
		Err:     ui.NewSignal(""),
	}
}

// Status is how the last run went, or "running" or "idle".
func (s *Setup) Status() string {
	last := s.Info.Get().LastStatus
	switch {
	case s.Running.Get():
		return "running"
	case last == "":
		return "idle"
	}
	return last
}

// HasScripts reports whether there is anything to run or show.
func (s *Setup) HasScripts() bool { return hasScripts(s.Info.Get()) }

func hasScripts(in protocol.ProjectSetup) bool {
	return in.InstallScript != "" || in.RunScript != "" || len(in.Hooks) > 0
}

// SetupElsewhere says why setup can't run for a thread, or "". The hub runs it
// on the project's machine, where a folder of the thread's machine isn't.
func SetupElsewhere(st *state.AppState, threadID string) string {
	pr := projectForThread(st, threadID)
	if pr == nil {
		return ""
	}
	if own, _ := st.KnownProject(pr.ID); st.SameHost(resolveThreadHostID(st, threadID), own.HostID) {
		return ""
	}
	return "This thread works on another machine than its project. Setup only runs on the project’s machine."
}

// Follow loads the setup, and again whenever the hub says that it changed: a
// run that another app started, or that ended while this one was away.
func (s *Setup) Follow(st *state.AppState, run state.RunCall, threadID string) {
	type stamp struct{ project, status, updated, ran string }
	now := func() stamp {
		_ = st.Track(state.DomainThreads, state.DomainData)
		pr := projectForThread(st, threadID)
		if pr == nil {
			return stamp{}
		}
		out := stamp{project: pr.ID}
		if in := pr.Setup; in != nil {
			out.status, out.updated = in.LastStatus, in.UpdatedAt.String()
			if in.LastRunAt != nil {
				out.ran = in.LastRunAt.String()
			}
		}
		return out
	}
	seen := ui.Untrack(now)
	ui.Watch(now, func(v, _ stamp) {
		if v != seen {
			seen = v
			s.Load(st, run, threadID)
		}
	})
}

// of forgets what is known of another project than this one.
func (s *Setup) of(project string) {
	if s.project == project {
		return
	}
	s.project = project
	s.asked++
	s.Info.Set(protocol.ProjectSetup{})
	s.Loaded.Set(false)
	s.Loading.Set(false)
	s.Err.Set("")
}

// Load asks the hub for the setup.
func (s *Setup) Load(st *state.AppState, run state.RunCall, threadID string) {
	pr := projectForThread(st, threadID)
	if pr == nil {
		s.of("")
		s.Loaded.Set(true)
		return
	}
	s.of(pr.ID)
	if s.Running.Peek() {
		s.missed = true
		return
	}
	if pr.Setup != nil {
		s.Info.Set(*pr.Setup)
	}
	s.asked++
	asked, id, hub, epoch := s.asked, pr.ID, st.PinHub(), st.HubEpoch()
	s.Loading.Set(true)
	s.Err.Set("")
	var got protocol.ProjectSetup
	run(setupLoadTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodProjectSetupGet, protocol.IDParams{ID: id}, &got)
	}, func(err error) {
		if s.asked != asked {
			return // A newer question is on its way, or was answered.
		}
		s.Loading.Set(false)
		if st.HubEpoch() != epoch {
			s.Loaded.Set(false) // It is read again when its hub is back.
			return
		}
		s.Loaded.Set(true)
		var refused *protocol.RPCError
		switch {
		case errors.Is(err, state.ErrBackendUnavailable):
		case errors.As(err, &refused) && refused.Code == protocol.ErrCodeNotFound:
			s.Info.Set(protocol.ProjectSetup{}) // The project has no scripts.
		case err != nil:
			s.Err.Set(err.Error())
		case got.ProjectID != "" || len(got.Hooks) > 0 || got.InstallScript != "" || got.LastLog != "":
			s.Info.Set(got)
		}
	})
}

// Run runs the scripts again, in the thread's folder.
func (s *Setup) Run(st *state.AppState, run state.RunCall, threadID string) {
	if s.Running.Peek() {
		return
	}
	if why := SetupElsewhere(st, threadID); why != "" {
		s.Err.Set(why)
		return
	}
	id := s.Info.Peek().ProjectID
	if pr := projectForThread(st, threadID); pr != nil {
		id = pr.ID
	}
	if s.project == "" {
		s.project = id
	}
	params := protocol.ProjectSetupRunParams{ProjectID: id, WorktreePath: workspaceRootForThread(st, threadID)}
	hub, epoch := st.PinHub(), st.HubEpoch()
	s.asked++ // A Load that is on its way knows less than this will.
	s.Loading.Set(false)
	s.missed = false
	s.Running.Set(true)
	s.Err.Set("")
	var res protocol.ProjectSetup
	run(setupRunTimeout, func(ctx context.Context) error {
		if id == "" {
			return state.ErrBackendUnavailable
		}
		return hub.Call(ctx, protocol.MethodProjectSetupRun, params, &res)
	}, func(err error) {
		s.Running.Set(false)
		if st.HubEpoch() != epoch {
			s.Loaded.Set(false)
			return
		}
		if s.project != id { // The thread has moved to another project.
			s.Load(st, run, threadID)
			return
		}
		if s.missed { // What changed meanwhile may be newer than this answer.
			defer func() {
				why := s.Err.Peek()
				s.Load(st, run, threadID)
				if why != "" {
					s.Err.Set(why)
				}
			}()
		}
		if err != nil {
			s.Err.Set(err.Error())
			var refused *protocol.RPCError
			if errors.As(err, &refused) || errors.Is(err, state.ErrBackendUnavailable) || errors.Is(err, context.DeadlineExceeded) {
				st.PushToast(state.ToastError, "Setup run failed", err.Error())
				return
			}
			// The hub goes on when the connection ends, as on a phone that sleeps.
			st.PushToast(state.ToastWarning, "Lost touch with the setup run", "It may still be running on the hub. Its log appears here when it ends.")
			return
		}
		if res.ProjectID == "" {
			got := res
			res = s.Info.Peek()
			res.LastLog, res.LastStatus = got.LastLog, cmp.Or(got.LastStatus, "succeeded")
		}
		s.Info.Set(res)
		if res.LastStatus == "failed" {
			st.PushToast(state.ToastError, "Setup failed", "A setup script ended with an error. Its log says why.")
			return
		}
		st.PushToast(state.ToastSuccess, "Setup completed", "Project setup finished.")
	})
}

// Log is what the last run printed, or what there is to say instead.
func (s *Setup) Log() string {
	if log := s.Info.Get().LastLog; strings.TrimSpace(log) != "" {
		return log
	}
	return "No setup execution output recorded yet."
}
