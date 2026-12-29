package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

const (
	fakeBlocksCode  = "```go\nfunc main() {\n\n\tprintln(\"a.B\")\n}\n```"
	fakeBlocksTable = "| a | b |\n|---|---|\n| 1.One | 2 |\n\n- x\n- y"
)

// runFakeClaudeBlocks answers one prompt like the turn of the bug report: text,
// a tool call, more text in a message of its own, and so on.
func runFakeClaudeBlocks() {
	out := json.NewEncoder(os.Stdout)
	write := func(v any) { _ = out.Encode(v) }
	event := func(ev map[string]any) {
		write(map[string]any{"type": "stream_event", "parent_tool_use_id": nil, "event": ev})
	}
	start := func(msgID string) {
		event(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID}})
	}
	block := func(index int, kind string, pieces ...string) {
		event(map[string]any{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": kind}})
		for _, p := range pieces {
			event(map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": kind + "_delta", kind: p}})
		}
		event(map[string]any{"type": "content_block_stop", "index": index})
	}
	tool := func(msgID string, index int, id string) {
		call := map[string]any{"type": "tool_use", "id": id, "name": "Bash"}
		event(map[string]any{"type": "content_block_start", "index": index, "content_block": call})
		event(map[string]any{"type": "content_block_stop", "index": index})
		write(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": "ok"},
		}}})
	}

	write(map[string]any{"type": "system", "subtype": "init", "session_id": "fake_sess", "model": "claude-sonnet-4-6", "cwd": "."})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg map[string]any
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		if msg["type"] == "control_request" {
			write(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": msg["request_id"], "response": map[string]any{},
			}})
		}
		if msg["type"] != "user" {
			continue
		}
		start("msg_1")
		block(0, "thinking", "Look fir", "st.")
		block(1, "text", "I'll check what hap", "pened to it and put it up again", ".")
		tool("msg_1", 2, "toolu_1")
		start("msg_2")
		block(0, "thinking", "Then answer.")
		block(1, "text", "You'd already app", "roved it, at 11:35 UTC.\n")
		tool("msg_2", 2, "toolu_2")
		start("msg_3")
		block(0, "text", strings.Split(fakeBlocksCode, "")...)
		block(1, "text", "\n", "\n", "Already apart.")
		block(2, "text", strings.Split(fakeBlocksTable, "")...)
		write(map[string]any{"type": "result", "subtype": "success", "session_id": "fake_sess", "is_error": false})
	}
}

// Separate messages and blocks of a turn each start a paragraph, both in what
// is streamed and in what is stored, and the pieces of one join as sent.
func TestBlocksOfOneTurnStartParagraphs(t *testing.T) {
	const wantReasoning = "Look first.\n\nThen answer."
	wantText := strings.Join([]string{
		"I'll check what happened to it and put it up again.",
		"You'd already approved it, at 11:35 UTC.",
		fakeBlocksCode, "Already apart.", fakeBlocksTable,
	}, "\n\n")

	ctx := context.Background()
	eng, err := NewEngine(Config{
		Store:              openTestStore(t),
		Registry:           provider.NewRegistry(fakeClaudeAdapter(t, "blocks")),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Blocks", ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Go"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	var text, reasoning []streamedPiece
	deadline := time.After(30 * time.Second)
	for ended := false; !ended; {
		select {
		case ev := <-sub.Events():
			switch d := ev.Delta; {
			case d == nil:
			case d.Text != nil && d.Text.Offset != nil:
				text = append(text, streamedPiece{*d.Text.Offset, d.Text.Delta})
			case d.Reasoning != nil && d.Reasoning.Offset != nil:
				reasoning = append(reasoning, streamedPiece{*d.Reasoning.Offset, d.Reasoning.Delta})
			case d.Kind == protocol.DeltaRunEnd:
				ended = true
			}
		case <-deadline:
			t.Fatal("the run did not end")
		}
	}
	if got := joinStreamed(t, text); got != wantText {
		t.Errorf("streamed text\n%q, want\n%q", got, wantText)
	}
	if got := joinStreamed(t, reasoning); got != wantReasoning {
		t.Errorf("streamed reasoning %q, want %q", got, wantReasoning)
	}

	msgs := listThreadMessages(t, eng, th.ID)
	reply := msgs[len(msgs)-1]
	if len(msgs) != 2 || reply.Text != wantText {
		t.Errorf("stored %d messages, the last\n%q, want\n%q", len(msgs), reply.Text, wantText)
	}
	if reply.Reasoning != wantReasoning {
		t.Errorf("stored reasoning %q, want %q", reply.Reasoning, wantReasoning)
	}
}

type streamedPiece struct {
	at   int
	text string
}

func joinStreamed(t *testing.T, pieces []streamedPiece) string {
	t.Helper()
	slices.SortStableFunc(pieces, func(a, b streamedPiece) int { return a.at - b.at })
	var b strings.Builder
	for _, p := range pieces {
		if p.at != b.Len() {
			t.Errorf("piece %q is for offset %d, but %d bytes came before it", p.text, p.at, b.Len())
		}
		b.WriteString(p.text)
	}
	return b.String()
}

// A break goes before a held start of a secret is let go, so both blocks are
// whole and the secret in the second is still hidden.
func TestTextBlocksCountHeldText(t *testing.T) {
	var b textBlocks
	if got := b.next("1", "One", "", ""); got != "One" {
		t.Fatalf("first block: %q", got)
	}
	if got := b.next("2", "Two", "", "One"); got != "\n\nTwo" {
		t.Fatalf("after held text: %q", got)
	}
	if got := b.next("2", ".5", "One\n\nTwo", ""); got != ".5" {
		t.Fatalf("within a block: %q", got)
	}
	if got := b.next("", "x", "One\n\nTwo.5", ""); got != "x" {
		t.Fatalf("without a name: %q", got)
	}
	if got := b.next("3", "New message", "", ""); got != "New message" {
		t.Fatalf("at the start of a message: %q", got)
	}
}
