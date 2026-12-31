package pulls

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type droppedReply struct {
	state.BaseBackend
	writes, reads int
}

func (h *droppedReply) Call(_ context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodPRGet:
		if params.(protocol.PRGetParams).Refresh {
			h.reads++
		}
		*result.(*protocol.PullRequest) = protocol.PullRequest{ID: "p", State: protocol.PullStateMerged}
	case protocol.MethodPRChecks, protocol.MethodPRComments:
	default:
		h.writes++
		return fmt.Errorf("%w: failed to get reader", client.ErrConnectionLost)
	}
	return nil
}

func (h *droppedReply) ListPulls(_ context.Context, params protocol.PRListParams) (protocol.PRListResult, error) {
	if params.Refresh && params.RepoPath == "/project" {
		h.reads++
	}
	return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "new"}}}, nil
}

func TestLostPullRequestReply(t *testing.T) {
	for _, action := range []string{"merge", "close", "review", "comment", "create"} {
		t.Run(action, func(t *testing.T) {
			h := &droppedReply{}
			m, st := New(), state.NewAppState(h)
			st.Projects = []protocol.Project{{ID: "project", RootPath: "/project"}}
			st.Pulls = []protocol.PullRequest{{ID: "p", ProjectID: "project", State: protocol.PullStateOpen}}
			st.SetConnection(state.ConnReconnecting)
			switch action {
			case "merge":
				m.merge(st, st.Pulls[0])
			case "close":
				m.Do(st, "p", Close)
			case "comment":
				m.Drafts("p").Comment.Set("Hello")
				m.PostComment(st, "p")
			case "review":
				m.Drafts("p").Review.Set("Review")
				m.SubmitReview(st, "p", "")
			case "create":
				m.NewTitle.Set("New")
				m.NewProject.Set("project")
				m.Create(st, func(string) { t.Error("created without an answer") })
			}
			if len(st.Toasts) != 1 || st.Toasts[0].Kind != state.ToastWarning || !strings.Contains(st.Toasts[0].Body, "may have gone through") || strings.Contains(st.Toasts[0].Body, "reader") || h.reads != 0 {
				t.Fatalf("toasts %+v, reads before reconnect %d", st.Toasts, h.reads)
			}
			st.SetConnection(state.ConnConnected)
			if h.reads != 1 || h.writes != 1 || action == "create" && Find(st, "new") == nil || action != "create" && Find(st, "p").State != protocol.PullStateMerged {
				t.Errorf("reads %d, writes %d, pulls %+v", h.reads, h.writes, st.Pulls)
			}
		})
	}
}
