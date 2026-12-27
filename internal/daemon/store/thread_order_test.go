package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func orderTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestThreadCodesStayUnique(t *testing.T) {
	ctx, st := context.Background(), orderTestStore(t)
	proj := must(st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "App", Code: "APP", RootPath: t.TempDir()}))(t)
	add := func() protocol.Thread {
		return must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t", ProjectID: proj.ID}))(t)
	}
	first := add()
	add()
	add()
	if err := st.DeleteThread(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if got := add().Code; got != "APP-4" {
		t.Fatalf("after APP-1 to APP-3 without APP-1 comes %s", got)
	}
}

func TestPagesOfMessagesFromOneMoment(t *testing.T) {
	ctx, st := context.Background(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t"}))(t)
	at := time.Now().UTC()
	var want []string
	for i := range 5 {
		m := must(st.CreateMessage(ctx, protocol.Message{ID: fmt.Sprintf("m%d", 9-i), ThreadID: th.ID, Role: protocol.RoleUser, Text: "x", CreatedAt: at}))(t)
		want = append(want, m.ID)
	}
	var got []string
	for before := ""; ; before = got[0] {
		page := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 2, BeforeID: before}))(t)
		var ids []string
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		got = append(ids, got...)
		if !page.HasMore || len(ids) == 0 {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the pages have %v, want %v", got, want)
	}
}

func TestForkWhileTheAgentWrites(t *testing.T) {
	ctx, st := context.Background(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t"}))(t)
	at := time.Now().UTC()
	for i, m := range []protocol.Message{
		{Role: protocol.RoleUser, Text: "q", Status: "complete"},
		{Role: protocol.RoleAssistant, Text: "half an ans", Status: "streaming"},
		{Role: protocol.RoleAssistant, Status: "streaming"},
	} {
		m.ThreadID, m.CreatedAt = th.ID, at.Add(time.Duration(i)*time.Second)
		must(st.CreateMessage(ctx, m))(t)
	}
	fork := must(st.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: th.ID}))(t)
	msgs := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: fork.ID}))(t).Messages
	if len(msgs) != 2 || msgs[1].Status != "aborted" || msgs[1].Text != "half an ans" {
		t.Fatalf("the fork has %+v", msgs)
	}
}

func TestCrewOutlivesItsCaptain(t *testing.T) {
	ctx, st := context.Background(), orderTestStore(t)
	proj := must(st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "App", Code: "APP", RootPath: t.TempDir()}))(t)
	listed := func(id string) bool {
		res := must(st.ListThreads(ctx, protocol.ThreadListParams{}))(t)
		return slices.ContainsFunc(res.Threads, func(th protocol.Thread) bool { return th.ID == id })
	}
	for name, lose := range map[string]func(captain, crew string) error{
		"demoted": func(captain, _ string) error { _, err := st.DemoteCaptain(ctx, captain); return err },
		"removed": func(captain, crew string) error { return st.RemoveCaptainCrew(ctx, captain, crew) },
		"deleted": func(captain, _ string) error { return st.DeleteThread(ctx, captain) },
	} {
		captain := must(st.CreateCaptain(ctx, protocol.CaptainCreateParams{Title: name, ProjectID: proj.ID, WorktreeMode: "checkout"}))(t)
		crew := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "crew", Kind: protocol.ThreadKindSubagent, CaptainID: captain.ID, ProjectID: proj.ID}))(t)
		if err := lose(captain.ID, crew.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !listed(crew.ID) {
			t.Errorf("%s: its crew is in no list any more", name)
		}
	}
}

// Messages are stored without saying which one follows which.
func TestEditTakesThePlaceOfWhatCameAfter(t *testing.T) {
	ctx, st := context.Background(), orderTestStore(t)
	th := must(st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "t"}))(t)
	at := time.Now().UTC().Add(-time.Minute)
	ids := map[string]string{}
	add := func(role protocol.MessageRole, text, run string) {
		at = at.Add(time.Second)
		ids[text] = must(st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: role, Text: text, RunID: run, Status: "complete", CreatedAt: at}))(t).ID
		if role == protocol.RoleAssistant {
			must(st.UpsertTurnItem(ctx, protocol.TurnItem{ID: "step of " + text, ThreadID: th.ID, RunID: run, MessageID: ids[text], Kind: protocol.TurnItemCommand, CreatedAt: at}))(t)
		}
	}
	shows := func(want ...string) {
		t.Helper()
		res := must(st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID}))(t)
		var got, steps []string
		for _, m := range res.Messages {
			got = append(got, m.Text)
		}
		for _, it := range res.TurnItems {
			steps = append(steps, it.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("shows %q, want %q", got, want)
		}
		for text := range ids {
			if step := "step of " + text; slices.Contains(want, text) != slices.Contains(steps, step) && text[0] == 'a' {
				t.Fatalf("with %q the steps are %q", want, steps)
			}
		}
	}
	add(protocol.RoleUser, "q1", "r1")
	add(protocol.RoleAssistant, "a1", "r1")
	add(protocol.RoleUser, "q2", "r2")
	add(protocol.RoleAssistant, "a2", "r2")
	edited := must(st.EditMessageVersion(ctx, protocol.MessageEditParams{ThreadID: th.ID, MessageID: ids["q1"], Text: "q1'"}))(t)
	shows("q1'")
	at = time.Now().UTC().Add(time.Second)
	add(protocol.RoleAssistant, "a1'", "r3")
	shows("q1'", "a1'")
	must(st.SwitchMessageVersion(ctx, protocol.MessageSwitchVersionParams{ThreadID: th.ID, MessageID: edited.ID, Version: 1}))(t)
	shows("q1", "a1", "q2", "a2")
	must(st.SwitchMessageVersion(ctx, protocol.MessageSwitchVersionParams{ThreadID: th.ID, MessageID: edited.ID, Version: 2}))(t)
	shows("q1'", "a1'")
}
