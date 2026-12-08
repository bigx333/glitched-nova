package protocol

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestReplyActionTargetAndStateValid(t *testing.T) {
	for _, tg := range []ReplyActionTarget{ReplyActionTargetThread, ReplyActionTargetSubagent} {
		if !tg.Valid() {
			t.Fatalf("target %q should be valid", tg)
		}
	}
	for _, tg := range []ReplyActionTarget{"", "Thread", "agent"} {
		if tg.Valid() {
			t.Fatalf("target %q should be invalid", tg)
		}
	}
	for _, s := range []ReplyActionState{ReplyActionStateReady, ReplyActionStateStarted, ReplyActionStateFailed} {
		if !s.Valid() {
			t.Fatalf("state %q should be valid", s)
		}
	}
	for _, s := range []ReplyActionState{"", "pressed", "Ready"} {
		if s.Valid() {
			t.Fatalf("state %q should be invalid", s)
		}
	}
}

func TestReplyActionSupersedes(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	ready := ReplyAction{ID: "act_1", State: ReplyActionStateReady, UpdatedAt: t0}
	failed := ReplyAction{ID: "act_1", State: ReplyActionStateFailed, Error: "boom", UpdatedAt: t0.Add(time.Second)}
	started := ReplyAction{ID: "act_1", State: ReplyActionStateStarted, StartedThreadID: "thr_child", UpdatedAt: t0.Add(2 * time.Second)}

	cases := []struct {
		name               string
		incoming, existing ReplyAction
		want               bool
	}{
		{"newer failed beats ready", failed, ready, true},
		{"older ready loses to failed", ready, failed, false},
		{"equal timestamps keep existing", ready, ready, false},
		{"started beats ready", started, ready, true},
		{"stale started still beats newer failed", ReplyAction{ID: "act_1", State: ReplyActionStateStarted, StartedThreadID: "thr_child", UpdatedAt: t0}, failed, true},
		{"newer failed never regresses started", ReplyAction{ID: "act_1", State: ReplyActionStateFailed, UpdatedAt: t0.Add(time.Hour)}, started, false},
		{"newer ready never regresses started", ReplyAction{ID: "act_1", State: ReplyActionStateReady, UpdatedAt: t0.Add(time.Hour)}, started, false},
		{"newer started snapshot replaces older started", ReplyAction{ID: "act_1", State: ReplyActionStateStarted, StartedThreadID: "thr_child", UpdatedAt: t0.Add(time.Hour)}, started, true},
	}
	for _, tc := range cases {
		if got := ReplyActionSupersedes(tc.incoming, tc.existing); got != tc.want {
			t.Errorf("%s: ReplyActionSupersedes = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMergeReplyActionsIsMonotonicAndOrdered(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	existing := []ReplyAction{
		{ID: "act_b", Ordinal: 1, CreatedAt: t0, UpdatedAt: t0, State: ReplyActionStateStarted, StartedThreadID: "thr_b"},
		{ID: "act_a", Ordinal: 0, CreatedAt: t0, UpdatedAt: t0, State: ReplyActionStateReady},
	}
	incoming := []ReplyAction{
		// Stale-but-newer failed snapshot must not regress the started one.
		{ID: "act_b", Ordinal: 1, CreatedAt: t0, UpdatedAt: t1, State: ReplyActionStateFailed, Error: "late"},
		{ID: "act_a", Ordinal: 0, CreatedAt: t0, UpdatedAt: t1, State: ReplyActionStateFailed, Error: "x"},
		{ID: "act_c", Ordinal: 0, CreatedAt: t1, UpdatedAt: t1, State: ReplyActionStateReady},
		{ID: "act_0", Ordinal: 1, CreatedAt: t0, UpdatedAt: t0, State: ReplyActionStateReady},
	}
	existingCopy := append([]ReplyAction(nil), existing...)

	got := MergeReplyActions(existing, incoming)

	var ids []string
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	if want := []string{"act_a", "act_0", "act_b", "act_c"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("merged order = %v, want %v", ids, want)
	}
	if got[2].State != ReplyActionStateStarted || got[2].StartedThreadID != "thr_b" {
		t.Fatalf("started action regressed: %+v", got[2])
	}
	if got[0].State != ReplyActionStateFailed {
		t.Fatalf("newer failed snapshot not applied: %+v", got[0])
	}
	if !reflect.DeepEqual(existing, existingCopy) {
		t.Fatalf("MergeReplyActions mutated its input")
	}

	// Replaying the older snapshot afterwards changes nothing.
	again := MergeReplyActions(got, existingCopy)
	if !reflect.DeepEqual(again, got) {
		t.Fatalf("merge is not monotonic: %+v vs %+v", again, got)
	}
}

func TestReplyActionMethodScopes(t *testing.T) {
	for _, m := range []string{MethodReplyActionCreate, MethodReplyActionList} {
		if got := RequiredScope(m); got != ScopeAgent {
			t.Fatalf("%s scope = %q, want %q", m, got, ScopeAgent)
		}
	}
	if got := RequiredScope(MethodReplyActionPress); got != ScopeFull {
		t.Fatalf("%s scope = %q, want %q", MethodReplyActionPress, got, ScopeFull)
	}
}

func TestReplyActionJSONRoundTrip(t *testing.T) {
	startedAt := time.Date(2026, 12, 8, 10, 0, 1, 0, time.UTC)
	created := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	action := ReplyAction{
		ID: "act_1", ThreadID: "thr_1", MessageID: "msg_1", RunID: "run_1", Ordinal: 2,
		Label: "Run tests", Prompt: "Run the unit tests", Target: ReplyActionTargetSubagent,
		ModelID: "claude-opus-5-5", Cwd: "/tmp/x", State: ReplyActionStateStarted,
		StartedThreadID: "thr_2", StartedAt: &startedAt, CreatedAt: created, UpdatedAt: startedAt,
	}
	raw, err := json.Marshal(MessageListResult{
		Messages:     []Message{{ID: "msg_1", ThreadID: "thr_1", Role: RoleAssistant, Actions: []ReplyAction{action}}},
		ReplyActions: []ReplyAction{action},
	})
	if err != nil {
		t.Fatal(err)
	}
	var back MessageListResult
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Messages[0].Actions[0], action) || !reflect.DeepEqual(back.ReplyActions[0], action) {
		t.Fatalf("round trip mismatch: %s", raw)
	}

	var generic map[string]any
	ready, _ := json.Marshal(ReplyAction{ID: "act_2", Target: ReplyActionTargetThread, State: ReplyActionStateReady})
	_ = json.Unmarshal(ready, &generic)
	for _, k := range []string{"messageId", "runId", "modelId", "cwd", "startedThreadId", "startedAt", "error"} {
		if _, ok := generic[k]; ok {
			t.Fatalf("ready action JSON should omit %q: %s", k, ready)
		}
	}
	if generic["target"] != "thread" || generic["state"] != "ready" {
		t.Fatalf("unexpected wire values: %s", ready)
	}

	delta, _ := json.Marshal(DeltaEvent{Kind: DeltaReplyAction, ThreadID: "thr_1", ReplyAction: &ReplyActionDelta{Action: action}})
	var backDelta DeltaEvent
	if err := json.Unmarshal(delta, &backDelta); err != nil {
		t.Fatal(err)
	}
	if backDelta.Kind != "reply_action" || backDelta.ReplyAction == nil || !reflect.DeepEqual(backDelta.ReplyAction.Action, action) {
		t.Fatalf("delta round trip mismatch: %s", delta)
	}
}

func TestFormatReplyActionMarkdown(t *testing.T) {
	for _, c := range []struct {
		a    ReplyAction
		want string
	}{
		{ReplyAction{ID: "act_1", Label: "Fill in the form"}, "[Fill in the form](action:act_1)"},
		{ReplyAction{ID: "act_2", Label: `Run [all] \ tests`}, `[Run \[all\] \\ tests](action:act_2)`},
		{ReplyAction{ID: "", Label: "No id"}, ""},
		{ReplyAction{ID: "bad id", Label: "Space"}, ""},
		{ReplyAction{ID: "bad)id", Label: "Paren"}, ""},
	} {
		if got := FormatReplyActionMarkdown(c.a); got != c.want {
			t.Errorf("FormatReplyActionMarkdown(%+v) = %q, want %q", c.a, got, c.want)
		}
	}
}

func TestParseReplyActionLink(t *testing.T) {
	for _, c := range []struct {
		dest, id string
		ok       bool
	}{
		{"action:act_1", "act_1", true},
		{"  ACTION:act_2  ", "act_2", true},
		{"Action: act_3", "act_3", true},
		{"action:", "", false},
		{"action:a b", "", false},
		{"action:a<b", "", false},
		{"thread:act_1", "", false},
		{"https://example.com", "", false},
		{"act", "", false},
	} {
		id, ok := ParseReplyActionLink(c.dest)
		if id != c.id || ok != c.ok {
			t.Errorf("ParseReplyActionLink(%q) = (%q, %v), want (%q, %v)", c.dest, id, ok, c.id, c.ok)
		}
	}
}

func TestReplyActionMarkdownRoundTrips(t *testing.T) {
	a := ReplyAction{ID: "act_9", Label: "Open [draft]"}
	ids := ExtractReplyActionLinkIDs("- Pebble sent a link. " + FormatReplyActionMarkdown(a))
	if !reflect.DeepEqual(ids, []string{"act_9"}) {
		t.Fatalf("round trip ids = %v, want [act_9]", ids)
	}
}

func TestExtractReplyActionLinkIDs(t *testing.T) {
	text := "Morning brief:\n\n" +
		"- Pebble sent a replacement link. [Fill in the form](action:act_b)\n" +
		"- Exports are stale. [Clear](action:act_a) and [again](action:act_b)\n" +
		"- See [the thread](thread:th_1) and [docs](https://example.com)\n" +
		"- Literal `[x](action:act_code)` stays code.\n\n" +
		"```md\n[y](action:act_fence)\n```\n\n" +
		"~~~\n[z](action:act_tilde)\n~~~\n\n" +
		"Last: [Go](ACTION:act_c) \\[not](action:act_escaped) ![Preview](action:act_image)\n"
	got := ExtractReplyActionLinkIDs(text)
	want := []string{"act_b", "act_a", "act_c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractReplyActionLinkIDs = %v, want %v", got, want)
	}
	if got := ExtractReplyActionLinkIDs("no links here"); len(got) != 0 {
		t.Fatalf("plain text ids = %v, want none", got)
	}
	// Thread link extraction still ignores action links, and vice versa.
	if got := ExtractThreadLinkIDs(text); !reflect.DeepEqual(got, []string{"th_1"}) {
		t.Fatalf("ExtractThreadLinkIDs = %v, want [th_1]", got)
	}
}
