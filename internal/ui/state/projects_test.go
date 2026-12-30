package state

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type projectHub struct {
	BaseBackend
	res protocol.ProjectListResult
	err error
}

func (h *projectHub) ListProjects(context.Context, protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	return h.res, h.err
}

// Only the hub's word makes a machine without projects one that has none.
func TestWhichMachinesHaveNoProjects(t *testing.T) {
	s := NewAppState(nil)
	s.Hosts = []protocol.Host{{ID: "hub", IsLocal: true}, {ID: "b", Name: "Studio"}, {ID: "c", Name: "Attic"}}
	cloud := CloudProviderHostID(protocol.SandboxProviderBoat)
	check := func(when string, known, unanswered string) {
		t.Helper()
		var k, u []string
		for _, id := range []string{"hub", "b", "c", cloud} {
			if s.ProjectsKnown(id) {
				k = append(k, id)
			}
			if s.ProjectsUnanswered(id) {
				u = append(u, id)
			}
		}
		if got := strings.Join(k, " "); got != known {
			t.Errorf("%s: known of %q, want %q", when, got, known)
		}
		if got := strings.Join(u, " "); got != unanswered {
			t.Errorf("%s: no answer of %q, want %q", when, got, unanswered)
		}
	}
	check("before the hub answered", "", "")
	s.SetProjects(protocol.ProjectListResult{})
	check("an older hub", "hub "+cloud, "")
	s.SetProjects(protocol.ProjectListResult{Unanswered: []string{"c"}})
	check("one is away", "hub b "+cloud, "c")
	if got := s.NoProjects("c", "x") + s.NoProjects("b", "x"); got != "Attic didn't answer, so its projects don't show.x" {
		t.Errorf("says %q", got)
	}
	s.SetProjects(protocol.ProjectListResult{Unanswered: []string{"b", "c"}})
	if got := s.UnansweredNames(); got != "Studio and Attic" {
		t.Errorf("names %q", got)
	}
	s.ResetForHubSwitch()
	check("on another hub", "", "")
}

func TestReadingTheProjectsAgain(t *testing.T) {
	hub := &projectHub{res: protocol.ProjectListResult{Projects: []protocol.Project{{ID: "p"}}, Unanswered: []string{}}}
	s := NewAppState(hub)
	var end []func()
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		end = append(end, func() { done(work(context.Background())) })
	}
	s.ReadProjects(run)
	s.ReadProjects(run)
	if len(end) != 1 {
		t.Fatalf("%d reads at once", len(end))
	}
	if end[0](); len(s.Projects) != 1 || !s.ProjectsKnown("b") || len(s.Toasts) != 0 {
		t.Fatalf("projects %+v, toasts %+v", s.Projects, s.Toasts)
	}
	hub.err = errors.New("no")
	s.ReadProjects(run)
	if end[1](); len(s.Projects) != 1 || len(s.Toasts) != 1 {
		t.Fatalf("after a failure: projects %+v, toasts %+v", s.Projects, s.Toasts)
	}
	hub.err = nil
	s.ReadProjects(run)
	s.ResetForHubSwitch()
	if end[2](); len(s.Projects) != 0 {
		t.Fatal("another hub shows them")
	}
}
