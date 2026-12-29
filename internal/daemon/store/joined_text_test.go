package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"

	"github.com/egoist/mygo/plugins/sqlite"
)

// journalEvent appends an event as the engine journals it.
func journalEvent(t *testing.T, s *Store, threadID, runID, payload string) {
	t.Helper()
	if !json.Valid([]byte(payload)) {
		t.Fatalf("bad payload %s", payload)
	}
	if _, _, err := s.Journal().Append(threadID, JournalEntry{Kind: JournalKindEvent, RunID: runID, Payload: json.RawMessage(payload)}); err != nil {
		t.Fatalf("Append: %v", err)
	}
}

func claudePiece(messageID, index, text string) string {
	return `{"kind":"text_delta","raw":{"type":"stream_event","event":{"type":"content_block_delta","index":` + index +
		`},"api_message_id":"` + messageID + `"},"textDelta":{"messageId":"` + messageID + `","delta":"` + text + `"}}`
}

func codexPiece(itemID, text string) string {
	return `{"kind":"text_delta","raw":{"method":"item/agentMessage/delta","params":{"itemId":"` + itemID + `"}},"textDelta":{"messageId":"m","delta":"` + text + `"}}`
}

func acpPiece(kind, text string) string {
	event, field := "text_delta", "textDelta"
	if kind == "agent_thought_chunk" {
		event, field = "reasoning_delta", "reasoningDelta"
	}
	return `{"kind":"` + event + `","raw":{"method":"session/update","params":{"update":{"sessionUpdate":"` + kind + `"}}},"` + field + `":{"messageId":"m","delta":"` + text + `"}}`
}

// Messages from before the migration get the breaks that the journal has the
// boundaries for, and no others.
func TestJoinedTextIsSeparatedWhenRead(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, Options{DataDir: dir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()
	thr, err := s.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Joined"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	at := time.Now().Add(-time.Hour).UTC()
	want := map[string]string{}
	reasoning := map[string]string{"codex": "Hm.So."}
	add := func(id, run, stored, shown string) {
		at = at.Add(time.Second)
		if _, err := s.CreateMessage(ctx, protocol.Message{ID: id, ThreadID: thr.ID, RunID: run, Role: protocol.RoleAssistant,
			Status: "complete", Text: stored, Reasoning: reasoning[id], CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatalf("CreateMessage: %v", err)
		}
		want[id] = shown
	}
	journal := func(run string, payloads ...string) {
		for _, p := range payloads {
			journalEvent(t, s, thr.ID, run, p)
		}
	}

	// Its first piece came before the run was known. The message ID that Nova
	// noted is a background subagent's in the middle of a word.
	journal("", claudePiece("m1", "1", "Put it up a"),
		`{"kind":"tool_call_update","toolCallUpdate":{"itemId":"bg","phase":"forming"}}`)
	journal("claude", `{"kind":"text_delta","raw":{"type":"stream_event","event":{"index":1},"api_message_id":"m1"},"textDelta":{"messageId":"sub","delta":"gain."}}`,
		claudePiece("m2", "1", "You'd al"), claudePiece("m2", "1", "ready v1.Two."),
		claudePiece("m3", "0", "\\nThree."))
	add("claude", "claude", "Put it up again.You'd already v1.Two.\nThree.", "Put it up again.\n\nYou'd already v1.Two.\n\nThree.")

	// One run in two messages.
	journal("split", claudePiece("m4", "0", "A."), claudePiece("m5", "0", "B."), claudePiece("m6", "0", "C."), claudePiece("m7", "0", "D."))
	add("split-1", "split", "A.B.", "A.\n\nB.")
	add("split-2", "split", "C.D.", "C.\n\nD.")

	journal("codex", codexPiece("i1", "One wo"), codexPiece("i1", "rd."), codexPiece("i2", "Two."),
		strings.NewReplacer("text_delta", "reasoning_delta", "textDelta", "reasoningDelta").Replace(codexPiece("r1", "Hm.")),
		strings.NewReplacer("text_delta", "reasoning_delta", "textDelta", "reasoningDelta").Replace(codexPiece("r2", "So.")))
	add("codex", "codex", "One word.Two.", "One word.\n\nTwo.")

	// An ACP agent's messageId tells. Without one a break would be a guess.
	named := func(id, text string) string {
		return strings.Replace(acpPiece("agent_message_chunk", text), `"sessionUpdate"`, `"messageId":"`+id+`","sessionUpdate"`, 1)
	}
	journal("acp", named("x", "One wo"), acpPiece("agent_thought_chunk", "Hm."), named("x", "rd."), named("y", "Two."))
	add("acp", "acp", "One word.Two.", "One word.\n\nTwo.")
	journal("acp-bare", acpPiece("agent_message_chunk", "One."), acpPiece("agent_thought_chunk", "Hm."), acpPiece("agent_message_chunk", "Two."))
	add("acp-bare", "acp-bare", "One.Two.", "One.Two.")

	// Without the raw lines, nothing tells for sure.
	bare := func(id, text string) string {
		return `{"kind":"text_delta","textDelta":{"messageId":"` + id + `","delta":"` + text + `"}}`
	}
	journal("bare", bare("m8", "One."), bare("m9", "Same or not?"),
		`{"kind":"tool_call_update","toolCallUpdate":{"itemId":"t","phase":"forming"}}`, bare("m10", "Two."))
	add("bare", "bare", "One.Same or not?Two.", "One.Same or not?Two.")

	// The journal doesn't have what is stored, or nothing at all.
	journal("other", claudePiece("m11", "0", "One."), claudePiece("m12", "0", "Two."))
	add("other", "other", "One.Two!", "One.Two!")
	add("unknown", "unknown", "One.Two.", "One.Two.")

	readAt := func(st *Store, params protocol.MessageListParams) protocol.MessageListResult {
		t.Helper()
		params.ThreadID = thr.ID
		res, err := st.ListMessages(ctx, params)
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		return res
	}
	before := readAt(s, protocol.MessageListParams{})
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `INSERT INTO events (thread_id, event_type, occurred_at) VALUES (?, 'hint', ?)`, Args: []any{thr.ID, time.Now().UnixNano()}}}); err != nil {
		t.Fatalf("event: %v", err)
	}
	seq := readAt(s, protocol.MessageListParams{}).HighSeq
	if len(before.Messages) != len(want) || seq == 0 {
		t.Fatalf("%d messages up to event %d, want %d", len(before.Messages), seq, len(want))
	}

	// All of that was before the migration.
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE schema_migrations SET applied_at = ? WHERE version = 17`, Args: []any{time.Now().UnixNano()}}}); err != nil {
		t.Fatalf("migration time: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if s, err = Open(ctx, Options{DataDir: dir}); err != nil {
		t.Fatalf("reopen: %v", err)
	}

	// A client that has read all before still gets the messages anew.
	res := readAt(s, protocol.MessageListParams{SinceSeq: seq})
	if res.Unchanged || len(res.Messages) != len(want) {
		t.Fatalf("unchanged %v with %d messages, want %d", res.Unchanged, len(res.Messages), len(want))
	}
	for _, m := range res.Messages {
		if m.Text != want[m.ID] {
			t.Errorf("%s: %q, want %q", m.ID, m.Text, want[m.ID])
		}
		if m.ID == "codex" && m.Reasoning != "Hm.\n\nSo." {
			t.Errorf("reasoning %q", m.Reasoning)
		}
		one, err := s.GetMessage(ctx, m.ID)
		if err != nil || one.Text != want[m.ID] {
			t.Errorf("GetMessage(%s) = %q, %v", m.ID, one.Text, err)
		}
	}

	fork, err := s.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: thr.ID})
	if err != nil {
		t.Fatalf("ForkThread: %v", err)
	}
	copies, err := s.ListMessages(ctx, protocol.MessageListParams{ThreadID: fork.ID})
	if err != nil || len(copies.Messages) != len(res.Messages) {
		t.Fatalf("fork: %d messages, %v", len(copies.Messages), err)
	}
	for i, m := range copies.Messages {
		if m.Text != res.Messages[i].Text {
			t.Errorf("forked %q, want %q", m.Text, res.Messages[i].Text)
		}
	}

	// The rows stay as they were.
	rows, err := s.ReadQuery(ctx, `SELECT text FROM messages WHERE id = 'codex'`)
	if err != nil || asString(rows.Values[0][0]) != "One word.Two." {
		t.Errorf("stored text changed: %v, %v", rows.Values, err)
	}
}
