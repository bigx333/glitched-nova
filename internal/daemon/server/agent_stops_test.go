package server_test

import (
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// An agent stops, archives and removes what it may also send a message to, and
// its own children.
func TestAgentStopsOnlyWhatItMayDrive(t *testing.T) {
	for _, where := range []string{"local", "remote"} {
		t.Run(where, func(t *testing.T) {
			ctx := t.Context()
			e := newAgentAccessEnv(t)
			at := e.srv
			if where == "remote" {
				at = startTestServer(t)
				connectTo(t, e.srv, at)
			}
			create := func(srv *server.Server, title string, mode protocol.PermissionMode, p protocol.ThreadCreateParams) protocol.Thread {
				t.Helper()
				p.Title, p.PermissionMode, p.ProviderID, p.ModelID = title, mode, provider.MockDriverID, "mock-fast"
				th, err := srv.Store().CreateThread(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			ends := func(c *client.Client, id string) map[string]error {
				_, archive := c.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
				_, stop := c.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: id})
				return map[string]error{"archive": archive, "stop": stop}
			}
			own := create(e.srv, "Own", protocol.PermissionSupervised, protocol.ThreadCreateParams{})
			agent := newAgentClient(t, e.srv, own.ID)

			free := create(at, "Free", protocol.PermissionFullAccess, protocol.ThreadCreateParams{})
			for what, err := range ends(agent, free.ID) {
				wantForbidden(t, what+" of a thread that may do more", err)
			}
			if th, err := at.Store().GetThread(ctx, free.ID); err != nil || th.Archived {
				t.Errorf("the thread = %+v, %v", th, err)
			}
			for what, err := range ends(e.user, free.ID) {
				wantOK(t, what+" by the user", err)
			}
			// On another machine a thread counts as one with full access, unless the
			// hub has a record of it.
			for what, err := range ends(agent, create(e.srv, "Low", protocol.PermissionPlan, protocol.ThreadCreateParams{}).ID) {
				wantOK(t, what+" of a thread that may do less", err)
			}
			for what, err := range ends(agent, create(e.srv, "Child", protocol.PermissionFullAccess, protocol.ThreadCreateParams{ParentThreadID: own.ID}).ID) {
				wantOK(t, what+" of its child", err)
			}

			captain := create(at, "Captain", protocol.PermissionSupervised, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
			worker := create(at, "Worker", protocol.PermissionFullAccess, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, CaptainID: captain.ID, ParentThreadID: captain.ID})
			member := protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: worker.ID}
			_, err := agent.CaptainCrewRemove(ctx, member)
			wantForbidden(t, "removal from another Captain's crew", err)
			if th, err := at.Store().GetThread(ctx, worker.ID); err != nil || th.CaptainID != captain.ID {
				t.Errorf("the worker = %+v, %v", th, err)
			}
			boss := newAgentClient(t, at, captain.ID)
			for what, err := range ends(boss, worker.ID) {
				wantOK(t, what+" of its crew", err)
			}
			_, err = boss.CaptainCrewRemove(ctx, member)
			wantOK(t, "removal of its crew", err)
		})
	}
}

func TestAgentStopsNoSubagentsOfOthers(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	own, free := e.thread(t, protocol.PermissionSupervised), e.thread(t, protocol.PermissionFullAccess)
	sub, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: free.ID, Title: "Helper", Prompt: "Help"})
	if err != nil {
		t.Fatal(err)
	}
	stop := func(threadID string) error {
		_, err := newAgentClient(t, e.srv, threadID).SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: free.ID, Refs: []string{sub.Thread.ID}, Teardown: true})
		return err
	}
	wantForbidden(t, "stop by another thread", stop(own.ID))
	wantOK(t, "stop by their parent", stop(free.ID))
}

// Crew that doesn't run yet has no row in threads, and its Captain is known all
// the same.
func TestAgentArchivesNoCrewOfOthersThatStarts(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	p := crewParams("Painter")
	p.BaseBranch = "only-here"
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	archive := func(c *client.Client) error {
		_, err := c.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: res.Thread.ID, Value: true})
		return err
	}
	gemini, low := f.newCaptain(t, "Gemini"), protocol.PermissionSupervised
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: gemini.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	stranger := f.agent(t, gemini.ID)
	wantForbidden(t, "archive by another Captain", archive(stranger))
	_, err = stranger.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: res.Thread.ID})
	wantForbidden(t, "stop by another Captain", err)
	if got := f.places(t, f.captain.ID); len(got) != 1 {
		t.Errorf("crew = %v", got)
	}
	wantOK(t, "archive by its Captain", archive(f.agent(t, f.captain.ID)))
}
