package server_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// stopHub stops the hub and waits until its sandbox has noticed.
func (f *vmCaptainFixture) stopHub(t *testing.T) {
	t.Helper()
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := f.agent.IssueList(t.Context(), protocol.IssueListParams{})
		return err != nil
	}, "the VM still reaches the hub")
}

// startHub starts the hub again and connects it to the sandbox.
func (f *vmCaptainFixture) startHub(t *testing.T) {
	t.Helper()
	f.launchFixture.start(t)
	f.app = f.client(t)
	if _, err := f.app.HostConnect(t.Context(), f.kirk.HostID); err != nil {
		t.Fatal(err)
	}
}

// allSent waits until the sandbox keeps no more changes.
func (f *vmCaptainFixture) allSent(t *testing.T) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool {
		c, err := f.vms[0].Store().NextIssueChange(t.Context())
		return err == nil && c == nil
	}, "changes stay on the VM")
}

func comments(t *testing.T, cli *client.Client, id string) (out []string) {
	t.Helper()
	for _, c := range must[*protocol.IssueCommentsResult](t, "comments")(cli.IssueComments(t.Context(), id)).Comments {
		out = append(out, c.Body)
	}
	return out
}

func TestIssueChangesWaitForTheHub(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	users := must[*protocol.Issue](t, "the user's issue")(f.app.IssueCreate(ctx, protocol.IssueCreateParams{Title: "The user's"}))
	before := must[*protocol.Issue](t, "an issue from before")(f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Before"}))
	if before.Notice != "" || before.Code == "" {
		t.Errorf("while the hub is there, the answer is %+v", before)
	}
	f.stopHub(t)

	here, err := f.vms[0].Store().GetThread(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	made := must[*protocol.Issue](t, "create")(f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Leak", ProjectID: here.ProjectID}))
	if !strings.HasPrefix(made.ID, "iss_") || made.Code != "" || made.Title != "Leak" || !strings.Contains(made.Notice, "Saved on this VM") || !strings.Contains(made.Notice, "ID is final") {
		t.Errorf("the new issue is %+v", made)
	}
	for _, title := range []string{"Leak in the tank", "Leak in the engine"} {
		got := must[*protocol.Issue](t, "update")(f.agent.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: made.ID, Title: &title}))
		if got.ID != made.ID || got.Title != title || !strings.Contains(got.Notice, "Saved on this VM") {
			t.Errorf("the update answers %+v", got)
		}
	}
	comment := func(id, body string) {
		t.Helper()
		c := must[*protocol.IssueComment](t, "comment")(f.agent.IssueAddComment(ctx, protocol.IssueAddCommentParams{IssueID: id, Body: body}))
		if c.Body != body || !strings.Contains(c.Notice, "Saved on this VM") {
			t.Errorf("the comment answers %+v", c)
		}
	}
	comment(made.ID, "one")
	comment(users.ID, "not mine")
	comment(made.ID, "two")
	comment(before.ID, "three")
	_, err = f.agent.IssueList(ctx, protocol.IssueListParams{})
	wantRefusal(t, "list", err, protocol.ErrCodeUnavailable, "can't be read now")
	if left, err := f.vms[0].Store().ListIssues(ctx, protocol.IssueListParams{}); err != nil || len(left.Issues) != 0 {
		t.Errorf("the VM has a copy of %+v, %v", left.Issues, err)
	}

	f.startHub(t)
	f.allSent(t)
	got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, made.ID))
	if got.Title != "Leak in the engine" || got.Code == "" || got.Notice != "" || got.CaptainID != f.kirk.ID || got.ProjectID != f.project.ID || got.FromHostID != f.kirk.HostID {
		t.Errorf("the hub has %+v", got)
	}
	if c := comments(t, f.app, made.ID); !slices.Equal(c, []string{"one", "two"}) {
		t.Errorf("its comments are %q", c)
	}
	if c := comments(t, f.app, before.ID); !slices.Equal(c, []string{"three"}) {
		t.Errorf("the older issue's comments are %q", c)
	}
	if c := comments(t, f.app, users.ID); len(c) != 0 {
		t.Errorf("the VM commented on the user's issue: %q", c)
	}
	f.waitKirkTold(t, "The hub refused a change", users.ID, "not mine")
	if n := told(t, f.app, f.kirk.ID, "The hub refused a change"); n != 1 {
		t.Errorf("the Captain was told %d times", n)
	}
	must[*protocol.Issue](t, "a change after that")(f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Paint"}))
}

// The answer to a change can get lost, and novad can stop before it knows that
// the hub made it. Then it sends the change again.
func TestIssueChangesAreMadeOnce(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	var kept []store.IssueChange
	add := func(method string, params any) string {
		t.Helper()
		id := uuid.NewString()
		raw, err := json.Marshal(map[string]any{"method": method, "params": params, "changeId": id})
		if err != nil {
			t.Fatal(err)
		}
		kept = append(kept, store.IssueChange{ID: id, ThreadID: f.kirk.ID, Call: raw})
		return "iss_" + id
	}
	send := func() {
		t.Helper()
		for _, c := range kept {
			if err := f.vms[0].Store().KeepIssueChange(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		f.reconnect(t, f.kirk.HostID)
		f.allSent(t)
	}
	first, title := add(protocol.MethodIssueCreate, protocol.IssueCreateParams{Title: "First"}), "Agent's"
	add(protocol.MethodIssueUpdate, protocol.IssueUpdateParams{ID: first, Title: &title})
	add(protocol.MethodIssueAddComment, protocol.IssueAddCommentParams{IssueID: first, Body: "one"})
	second := add(protocol.MethodIssueCreate, protocol.IssueCreateParams{Title: "Second"})
	send()
	wantTitles(t, "the hub", titles(t, f.app, protocol.IssueListParams{}), "Agent's", "Second")

	title = "The user's"
	must[*protocol.Issue](t, "rename")(f.app.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: first, Title: &title}))
	must[*protocol.OKResult](t, "delete")(f.app.IssueDelete(ctx, second))
	send()
	wantTitles(t, "the hub, after the second try", titles(t, f.app, protocol.IssueListParams{}), "The user's")
	if c := comments(t, f.app, first); !slices.Equal(c, []string{"one"}) {
		t.Errorf("the comments are %q", c)
	}
	if n := told(t, f.app, f.kirk.ID, "The hub refused a change"); n != 0 {
		t.Errorf("the Captain was told %d times", n)
	}
}

func TestIssueChangesSurviveARestartOfTheVM(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	f.stopHub(t)
	made := must[*protocol.Issue](t, "create")(f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Leak"}))
	info := must[*protocol.DaemonInfo](t, "info")(newConnectedClient(t, f.vms[0], f.vms[0].Tokens().Full, protocol.ScopeFull).DaemonInfo(ctx))
	if err := f.vms[0].Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	vm, err := server.New(server.Config{
		DataDir: info.DataDir, ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", SandboxGitHub: captaintest.InSandbox(t),
		Registry: provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := vm.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vm.Shutdown(context.Background()) })
	f.vms[0], f.agent = vm, newAgentClient(t, vm, f.kirk.ID)
	title := "Leak in the tank"
	must[*protocol.Issue](t, "update")(f.agent.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: made.ID, Title: &title}))
	id := strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")
	f.adapter.mu.Lock()
	inst := f.adapter.sandboxes[id]
	inst.HTTPURL, inst.WSURL = vm.URL(), vm.WSURL()
	f.adapter.sandboxes[id], f.adapter.sandboxTargets[id] = inst, vm
	f.adapter.mu.Unlock()

	f.startHub(t)
	f.allSent(t)
	if got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, made.ID)); got.Title != title || got.CaptainID != f.kirk.ID {
		t.Errorf("the hub has %+v", got)
	}
}
