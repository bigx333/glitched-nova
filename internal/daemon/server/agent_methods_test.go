package server_test

import (
	"slices"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// Whose thread an agent can name in each method that it may call. A new method
// goes in here.
var agentMethods = map[string][]string{
	// It is the author of what it makes, or the one that asks: refused for another
	// thread, by ownThreadOnly.
	"own": {
		protocol.MethodRequestCreate, protocol.MethodReplyActionCreate, protocol.MethodVisualPublish,
		protocol.MethodArtifactSave, protocol.MethodArtifactAttachPR, protocol.MethodPRAutopilotTrigger, protocol.MethodDriveSyncMount,
	},
	// The same, but the daemon puts its thread in, whatever the call says.
	"bound": {protocol.MethodThreadNotify, protocol.MethodMemorySave, protocol.MethodCrewNews, protocol.MethodCaptainCrewStart},
	// It acts on another thread, which its rights or its crew allow or not.
	"another": {
		protocol.MethodThreadCreate, protocol.MethodThreadUpdate, protocol.MethodThreadArchive, protocol.MethodThreadStop, protocol.MethodMessageSend,
		protocol.MethodSubagentDraft, protocol.MethodSubagentStart, protocol.MethodSubagentMessage, protocol.MethodSubagentStop,
		protocol.MethodCaptainCrewAdd, protocol.MethodCaptainCrewRemove,
		protocol.MethodIssueCreate, protocol.MethodIssueUpdate, // The Captain and threads that an issue is linked to.
	},
	// It only reads, of whatever thread the method lets it. request.collect takes
	// an answer, and only for the thread that asked.
	"reads": {
		protocol.MethodThreadList, protocol.MethodThreadGet, protocol.MethodThreadChildren, protocol.MethodMessageList,
		protocol.MethodSubagentRead, protocol.MethodSubagentList, protocol.MethodSubagentDiff, protocol.MethodReplyActionList,
		protocol.MethodRequestList, protocol.MethodRequestGet, protocol.MethodRequestCollect, protocol.MethodCaptainList, protocol.MethodCaptainCrewList,
		protocol.MethodIssueList, protocol.MethodPRAutopilotGet, protocol.MethodArtifactList, protocol.MethodUsageThread,
		protocol.MethodGitStatus, protocol.MethodGitDiff, protocol.MethodPortsList, protocol.MethodSearchFiles, protocol.MethodSearchContent,
	},
	"names no thread": {
		protocol.MethodDaemonHealth, protocol.MethodProjectGet, protocol.MethodCaptainCreate, protocol.MethodMemoryList, protocol.MethodMemoryGet, protocol.MethodMemoryForget,
		protocol.MethodDriveVolumeList, protocol.MethodDriveVolumeCreate, protocol.MethodDriveTree, protocol.MethodDriveRead, protocol.MethodDriveWrite,
		protocol.MethodIssueGet, protocol.MethodIssueAddComment, protocol.MethodPRList, protocol.MethodPRGet, protocol.MethodPRChecks, protocol.MethodPRComments, protocol.MethodPRComment,
		protocol.MethodAutomationList, protocol.MethodAutomationCreate, protocol.MethodAutomationUpdate, protocol.MethodAutomationTrigger,
		protocol.MethodSkillList, protocol.MethodProviderCapabilities, protocol.MethodPoolStatus, protocol.MethodHostList, protocol.MethodHostGet,
		protocol.MethodSandboxProviders, protocol.MethodSandboxList, protocol.MethodSandboxCreate, protocol.MethodSandboxStart, protocol.MethodSandboxStop,
	},
}

func TestAgentMethodsAreClassified(t *testing.T) {
	times := map[string]int{}
	for _, methods := range agentMethods {
		for _, m := range methods {
			times[m]++
		}
	}
	all := protocol.AgentMethods()
	for _, m := range all {
		if times[m] != 1 {
			t.Errorf("%s is in agentMethods %d times, want once: whose thread can an agent name in it?", m, times[m])
		}
	}
	for m := range times {
		if !slices.Contains(all, m) {
			t.Errorf("agents can't call %s", m)
		}
	}

	// What acts on another thread is held to the rule for it by actsOn. The crew
	// has rules of its own (holdCrewAdd), and an issue only links to its threads.
	apart := []string{protocol.MethodCaptainCrewAdd, protocol.MethodCaptainCrewRemove, protocol.MethodIssueCreate, protocol.MethodIssueUpdate}
	for _, m := range all {
		if want := m == protocol.MethodThreadNotify || slices.Contains(agentMethods["another"], m) && !slices.Contains(apart, m); server.ActsOn(m) != want {
			t.Errorf("%s is in actsOn: %v, want %v", m, !want, want)
		}
	}

	e := newAgentAccessEnv(t)
	own, other := e.thread(t, protocol.PermissionFullAccess), e.thread(t, protocol.PermissionPlan)
	agent := newAgentClient(t, e.srv, own.ID)
	nobody := newConnectedClient(t, e.srv, e.srv.Tokens().Agent, protocol.ScopeAgent)
	for _, m := range agentMethods["own"] {
		wantForbidden(t, m+" for another thread", agent.Call(t.Context(), m, map[string]string{"threadId": other.ID}, nil))
		wantForbidden(t, m+" without a proven thread", nobody.Call(t.Context(), m, map[string]string{"threadId": own.ID}, nil))
	}
}

func TestAgentAddsButtonsToItsOwnRepliesOnly(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	own, other := e.thread(t, protocol.PermissionFullAccess), e.thread(t, protocol.PermissionPlan)
	agent := newAgentClient(t, e.srv, own.ID)
	reply := func(th *protocol.Thread, role protocol.MessageRole) string {
		t.Helper()
		m, err := e.srv.Store().CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: role, Text: "Done"})
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	add := func(messageID string) error {
		_, err := agent.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: own.ID, MessageID: messageID, RunID: "run_forged", Actions: []protocol.ReplyActionInput{{Label: "Go", Prompt: "Go", Target: protocol.ReplyActionTargetThread}}})
		return err
	}
	wantForbidden(t, "another thread's reply", add(reply(other, protocol.RoleAssistant)))
	wantForbidden(t, "the user's message", add(reply(own, protocol.RoleUser)))
	wantOK(t, "its own reply", add(reply(own, protocol.RoleAssistant)))
	res, err := agent.ReplyActionList(ctx, protocol.ReplyActionListParams{ThreadID: own.ID})
	if err != nil || len(res.Actions) != 1 || res.Actions[0].RunID == "run_forged" {
		t.Errorf("its buttons = %+v, %v", res, err)
	}
}

// request_credentials refuses this too, but the call doesn't need the tool.
func TestChildThreadsAskForNoCredentials(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	parent := e.thread(t, protocol.PermissionFullAccess)
	child, err := e.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Child", ParentThreadID: parent.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(threadID string, kind protocol.RuntimeRequestKind) error {
		_, err := newAgentClient(t, e.srv, threadID).RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: threadID, Kind: kind, Title: "Key", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Secret: true}}})
		return err
	}
	wantForbidden(t, "a child's credential card", ask(child.ID, protocol.RequestKindEnvRequest))
	wantOK(t, "a child's question", ask(child.ID, protocol.RequestKindClarify))
	// Its machine would take the card, but the hub can't look up whose child it is.
	at := startTestServer(t)
	connectTo(t, e.srv, at)
	far, err := at.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Far", Kind: protocol.ThreadKindSubagent, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if ask(far.ID, protocol.RequestKindEnvRequest) == nil {
		t.Error("the card of a child that the hub doesn't know was taken")
	}
	wantOK(t, "its parent's credential card", ask(parent.ID, protocol.RequestKindEnvRequest))
}
