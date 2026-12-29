package server_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func titles(t *testing.T, cli *client.Client, p protocol.IssueListParams) []string {
	t.Helper()
	res, err := cli.IssueList(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, iss := range res.Issues {
		out = append(out, iss.Title)
	}
	slices.Sort(out)
	return out
}

func wantTitles(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: the issues are %q, want %q", what, got, want)
	}
}

// putIssue stores an issue only on a VM, as an older novad did.
func putIssue(t *testing.T, st *store.Store, p protocol.IssueCreateParams) protocol.Issue {
	t.Helper()
	iss, err := st.CreateIssue(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

// reconnect has the hub connect to a VM again.
func (f *vmCaptainFixture) reconnect(t *testing.T, hostID string) {
	t.Helper()
	if _, err := f.app.HostDisconnect(t.Context(), hostID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(t.Context(), hostID); err != nil {
		t.Fatal(err)
	}
}

func TestIssuesOfAVMAreOnTheHub(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	crew := newAgentClient(t, f.vms[1], painter.ID)

	users := must[*protocol.Issue](t, "the user's issue")(f.app.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Secret", CaptainID: f.captain.ID}))
	must[*protocol.Issue](t, "an issue for Kirk")(f.app.IssueCreate(ctx, protocol.IssueCreateParams{Title: "For Kirk", CaptainID: f.kirk.ID}))
	here, err := f.vms[0].Store().GetThread(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	made := must[*protocol.Issue](t, "Kirk's issue")(f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Leak", ProjectID: here.ProjectID}))
	if made.CaptainID != f.kirk.ID || made.ProjectID != f.project.ID || made.FromHostID != f.kirk.HostID {
		t.Errorf("Kirk's issue = %+v", made)
	}
	byCrew := must[*protocol.Issue](t, "the crew's issue")(crew.IssueCreate(ctx, protocol.IssueCreateParams{Title: "No red"}))
	if byCrew.CaptainID != f.kirk.ID {
		t.Errorf("the crew's issue belongs to %q", byCrew.CaptainID)
	}
	if left, err := f.vms[0].Store().ListIssues(ctx, protocol.IssueListParams{}); err != nil || len(left.Issues) != 0 {
		t.Errorf("the VM kept %+v, %v", left.Issues, err)
	}
	wantTitles(t, "Kirk", titles(t, f.agent, protocol.IssueListParams{}), "For Kirk", "Leak", "No red")
	wantTitles(t, "Kirk's project", titles(t, f.agent, protocol.IssueListParams{ProjectID: here.ProjectID}), "Leak")
	wantTitles(t, "the crew", titles(t, crew, protocol.IssueListParams{}), "For Kirk", "Leak", "No red")
	wantTitles(t, "the app, for Kirk", titles(t, f.app, protocol.IssueListParams{CaptainID: f.kirk.ID}), "For Kirk", "Leak", "No red")

	// The user's own issues stay out of reach, also as a relation.
	must[*protocol.IssueRelation](t, "relation")(f.app.IssueRelationAdd(ctx, protocol.IssueRelationAddParams{IssueID: made.ID, TargetIssueID: users.ID, Kind: protocol.IssueRelationBlockedBy}))
	if got := must[*protocol.Issue](t, "get")(f.agent.IssueGet(ctx, made.ID)); len(got.Relations) != 0 {
		t.Errorf("a VM sees the relation %+v", got.Relations)
	}
	title := "Mine"
	_, err = f.agent.IssueGet(ctx, users.ID)
	wantRefusal(t, "read the user's issue", err, protocol.ErrCodeNotFound)
	_, err = f.agent.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: users.ID, Title: &title})
	wantRefusal(t, "change the user's issue", err, protocol.ErrCodeNotFound)
	_, err = f.agent.IssueAddComment(ctx, protocol.IssueAddCommentParams{IssueID: users.ID, Body: "hi"})
	wantRefusal(t, "comment on the user's issue", err, protocol.ErrCodeNotFound)
	onVM := newConnectedClient(t, f.vms[0], f.vms[0].Tokens().Full, protocol.ScopeFull)
	_, err = onVM.IssueComments(ctx, users.ID)
	wantRefusal(t, "read the comments on the user's issue", err, protocol.ErrCodeNotFound)
	_, err = f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "x", CaptainID: f.captain.ID})
	wantForbidden(t, "make an issue for another Captain", err)
	_, err = onVM.IssueDelete(ctx, made.ID)
	wantForbidden(t, "delete an issue", err)
	_, err = onVM.IssueStateUpsert(ctx, protocol.IssueState{Name: "x"})
	wantForbidden(t, "change the board", err)
	_, err = f.agent.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: made.ID, LinkedThreadIDs: []string{f.captain.ID}})
	wantForbidden(t, "link another Captain", err)
	linked := must[*protocol.Issue](t, "link crew")(f.agent.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: made.ID, LinkedThreadIDs: []string{painter.ID, f.kirk.ID}}))
	if len(linked.LinkedThreadIDs) != 2 {
		t.Errorf("the links are %q", linked.LinkedThreadIDs)
	}

	// The user works with them while the VM sleeps.
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	must[*protocol.IssueComment](t, "comment")(f.app.IssueAddComment(ctx, protocol.IssueAddCommentParams{IssueID: made.ID, Body: "On it"}))
	must[*protocol.Issue](t, "edit")(f.app.IssueUpdate(ctx, protocol.IssueUpdateParams{ID: made.ID, Title: &title}))
	must[*protocol.Issue](t, "move")(f.app.IssueMove(ctx, protocol.IssueMoveParams{ID: made.ID, StateID: "state_done"}))
	got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, made.ID))
	if got.Title != title || got.StateID != "state_done" || got.CaptainID != f.kirk.ID {
		t.Errorf("after the changes it is %+v", got)
	}
}

func TestIssueToolsWhileTheHubIsAway(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	if _, err := f.agent.IssueList(t.Context(), protocol.IssueListParams{}); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := f.agent.IssueCreate(t.Context(), protocol.IssueCreateParams{Title: "Lost"})
	wantRefusal(t, "create", err, protocol.ErrCodeUnavailable, "Nothing was saved on this VM", "before you try again")
	if left, err := f.vms[0].Store().ListIssues(t.Context(), protocol.IssueListParams{}); err != nil || len(left.Issues) != 0 {
		t.Errorf("the VM kept %+v, %v", left.Issues, err)
	}
}

func TestIssuesOnAVMAreTakenOverOnce(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	vm, hub := f.vms[0].Store(), f.hub.Store()
	here, err := vm.GetThread(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	painter := f.start(t, crewParams("Painter"))
	users := must[*protocol.Issue](t, "the user's issue")(f.app.IssueCreate(ctx, protocol.IssueCreateParams{Title: "The user's"}))

	state, err := vm.UpsertIssueState(ctx, protocol.IssueState{Name: "in progress", Category: protocol.IssueCategoryStarted})
	if err != nil {
		t.Fatal(err)
	}
	label, err := vm.UpsertIssueLabel(ctx, protocol.IssueLabel{Name: "engine"})
	if err != nil {
		t.Fatal(err)
	}
	first := putIssue(t, vm, protocol.IssueCreateParams{Title: "Leak", Description: "Drips", ProjectID: here.ProjectID, StateID: state.ID, LabelIDs: []string{label.ID}, Priority: 2})
	second := putIssue(t, vm, protocol.IssueCreateParams{Title: "Paint", CaptainID: f.kirk.ID, StateID: "state_done"})
	if first.Code != users.Code {
		t.Fatalf("the codes %s and %s should clash", first.Code, users.Code)
	}
	if _, err := vm.AddIssueComment(ctx, protocol.IssueAddCommentParams{IssueID: first.ID, Author: "Kirk", Body: "Found the hole"}); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.AddIssueRelation(ctx, protocol.IssueRelationAddParams{IssueID: first.ID, TargetIssueID: second.ID, Kind: protocol.IssueRelationBlocks}); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.UpdateIssue(ctx, protocol.IssueUpdateParams{ID: first.ID, LinkedThreadIDs: []string{painter.ID, f.kirk.ID, f.captain.ID}, LinkedPRURLs: []string{"https://example.com/pr/1"}}); err != nil {
		t.Fatal(err)
	}
	before, err := vm.ListIssues(ctx, protocol.IssueListParams{})
	if err != nil {
		t.Fatal(err)
	}

	// It fails halfway, so the hub has none of it. The tools still work.
	sql := func(s string) {
		t.Helper()
		if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: s}}); err != nil {
			t.Fatal(err)
		}
	}
	sql(`CREATE TRIGGER no_comments BEFORE INSERT ON issue_comments BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	f.reconnect(t, f.kirk.HostID)
	var meanwhile *protocol.Issue
	eventually(t, 10*time.Second, func() bool {
		meanwhile, err = f.agent.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Meanwhile"})
		return err == nil
	}, "the failure keeps the VM from making issues")
	wantTitles(t, "Kirk, after the failure", titles(t, f.agent, protocol.IssueListParams{}), "Meanwhile")
	wantTitles(t, "the app, after the failure", titles(t, f.app, protocol.IssueListParams{}), "Meanwhile", "The user's")
	if _, err := f.app.IssueDelete(ctx, meanwhile.ID); err != nil {
		t.Fatal(err)
	}
	sql(`DROP TRIGGER no_comments`)

	// It runs again, and any number of times.
	eventually(t, 10*time.Second, func() bool {
		res, err := f.agent.IssueList(ctx, protocol.IssueListParams{})
		return err == nil && len(res.Issues) == 2
	}, "it never ran again")
	wantTitles(t, "Kirk", titles(t, f.agent, protocol.IssueListParams{}), "Leak", "Paint")
	f.reconnect(t, f.kirk.HostID)
	eventually(t, 10*time.Second, func() bool {
		_, err := f.agent.IssueList(ctx, protocol.IssueListParams{})
		return err == nil
	}, "the VM never reached the hub again")
	wantTitles(t, "the app", titles(t, f.app, protocol.IssueListParams{}), "Leak", "Paint", "The user's")

	got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, first.ID))
	if got.Code == users.Code || !strings.HasPrefix(got.Description, "Drips\n\nWas "+first.Code+" on ") || got.CaptainID != f.kirk.ID || got.ProjectID != f.project.ID ||
		got.StateID != "state_in_progress" || got.Priority != 2 || !got.CreatedAt.Equal(first.CreatedAt) || len(got.LabelIDs) != 1 || len(got.Relations) != 1 || got.Relations[0].TargetIssueID != second.ID {
		t.Errorf("the first issue became %+v", got)
	}
	if !slices.Contains(got.LinkedThreadIDs, painter.ID) || !slices.Contains(got.LinkedThreadIDs, f.kirk.ID) || slices.Contains(got.LinkedThreadIDs, f.captain.ID) || !slices.Equal(got.LinkedPRURLs, []string{"https://example.com/pr/1"}) {
		t.Errorf("its links became %q and %q", got.LinkedThreadIDs, got.LinkedPRURLs)
	}
	if c := must[*protocol.IssueCommentsResult](t, "comments")(f.app.IssueComments(ctx, first.ID)); len(c.Comments) != 1 || c.Comments[0].Body != "Found the hole" || c.Comments[0].Author != "Kirk" {
		t.Errorf("its comments became %+v", c.Comments)
	}
	if got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, second.ID)); got.Code != second.Code || got.Description != "" || got.StateID != "state_done" {
		t.Errorf("the second issue became %+v", got)
	}
	wantTitles(t, "by the old code", titles(t, f.agent, protocol.IssueListParams{Query: first.Code}), "Leak")
	if after, err := vm.ListIssues(ctx, protocol.IssueListParams{}); err != nil || fmt.Sprintf("%+v", after) != fmt.Sprintf("%+v", before) {
		t.Errorf("the VM's copy changed to %+v, %v", after, err)
	}

	// What the user deletes stays deleted, and a later one still comes over.
	if _, err := f.app.IssueDelete(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	// They fill more than one page. An issue that the hub already has is on the
	// second one, and is related to one on each.
	for range store.MaxIssuesTaken {
		putIssue(t, vm, protocol.IssueCreateParams{Title: "Many"})
	}
	early := putIssue(t, vm, protocol.IssueCreateParams{Title: "Early", StateID: "state_backlog"})
	late := putIssue(t, vm, protocol.IssueCreateParams{Title: "Late", StateID: "state_canceled"})
	done := "state_done"
	if _, err := vm.UpdateIssue(ctx, protocol.IssueUpdateParams{ID: first.ID, StateID: &done}); err != nil {
		t.Fatal(err)
	}
	for _, next := range []protocol.Issue{early, late} {
		if _, err := vm.AddIssueRelation(ctx, protocol.IssueRelationAddParams{IssueID: first.ID, TargetIssueID: next.ID, Kind: protocol.IssueRelationBlockedBy}); err != nil {
			t.Fatal(err)
		}
	}
	f.reconnect(t, f.kirk.HostID)
	eventually(t, 10*time.Second, func() bool {
		res, err := f.app.IssueList(ctx, protocol.IssueListParams{Query: "Late"})
		return err == nil && len(res.Issues) == 1
	}, "the later issue never came over")
	if got := slices.Compact(titles(t, f.app, protocol.IssueListParams{})); !slices.Equal(got, []string{"Early", "Late", "Leak", "Many", "The user's"}) {
		t.Errorf("the hub has %q", got)
	}
	if got := must[*protocol.Issue](t, "get")(f.app.IssueGet(ctx, first.ID)); len(got.Relations) != 2 {
		t.Errorf("the relations are %+v", got.Relations)
	}
}
