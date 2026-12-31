package provider

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// blocksOf joins the pieces that have the same block ID, in order.
func blocksOf(t *testing.T, evs []AgentEvent) (text, reasoning []string) {
	t.Helper()
	add := func(blocks *[]string, last *string, id, delta string) {
		if id == "" {
			t.Errorf("%q has no block ID", delta)
		}
		if id != *last {
			*blocks, *last = append(*blocks, ""), id
		}
		(*blocks)[len(*blocks)-1] += delta
	}
	var lastText, lastReasoning string
	for _, ev := range evs {
		if d := ev.TextDelta; d != nil {
			add(&text, &lastText, d.BlockID, d.Delta)
		}
		if d := ev.ReasoningDelta; d != nil {
			add(&reasoning, &lastReasoning, d.BlockID, d.Delta)
		}
	}
	return text, reasoning
}

func checkBlocks(t *testing.T, evs []AgentEvent, wantText, wantReasoning []string) {
	t.Helper()
	text, reasoning := blocksOf(t, evs)
	if !slices.Equal(text, wantText) {
		t.Errorf("text blocks %q, want %q", text, wantText)
	}
	if !slices.Equal(reasoning, wantReasoning) {
		t.Errorf("reasoning blocks %q, want %q", reasoning, wantReasoning)
	}
}

func TestClaudeNamesTextBlocks(t *testing.T) {
	s := newContextTestClaudeSession(SessionRequest{})
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"One wo"}}}`,
		// A subagent in the background says something in the middle of a word.
		`{"type":"assistant","parent_tool_use_id":"toolu_bg","message":{"id":"sub1","content":[{"type":"tool_use","id":"toolu_sub","name":"Read","input":{}}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_bg","message":{"id":"sub1","content":[{"type":"thinking","thinking":"Sub thinks."},{"type":"text","text":"Sub says."}]}}`,
		`{"type":"stream_event","parent_tool_use_id":"toolu_bg","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`,
		`{"type":"stream_event","parent_tool_use_id":"toolu_bg","event":{"type":"content_block_stop","index":0}}`,
		`{"type":"user","parent_tool_use_id":"toolu_bg","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sub","content":"ok"}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"rd."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		// The same index in the next message.
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m2"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Two."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0}}`,
		// Not streamed: a frame for each block of one message.
		`{"type":"assistant","message":{"id":"m3","content":[{"type":"thinking","thinking":"Hm."}]}}`,
		`{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"Three."}]}}`,
		`{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"Four."}]}}`,
	} {
		s.handleLine([]byte(line))
	}
	evs := drainEvents(s.events)
	checkBlocks(t, evs, []string{"One word.", "Two.", "Three.", "Four."}, []string{"Hm."})
	// Only the subagent's work came in the middle of the agent's text.
	var work []string
	for _, ev := range evs {
		sub := ev.ToolCallUpdate
		if ev.MidBlock != (sub != nil) {
			t.Errorf("MidBlock = %v for %s", ev.MidBlock, ev.Kind)
		}
		if sub == nil {
			continue
		}
		work = append(work, string(sub.Kind)+" "+string(sub.Phase)+" "+sub.OutputPreview)
		if sub.ParentID != "toolu_bg" {
			t.Errorf("%s is under %q, want the call that started the subagent", sub.Kind, sub.ParentID)
		}
		if sub.MessageID != "" {
			t.Errorf("the subagent's %s would answer a steer as message %q", sub.Kind, sub.MessageID)
		}
	}
	if want := []string{"file_read running ", "subagent_thought done Sub thinks.", "subagent_text done Sub says.", "file_read done ok"}; !slices.Equal(work, want) {
		t.Errorf("the subagent's work is %q, want %q", work, want)
	}
}

// The answer to a steer is told by the ID of the agent's message, which a
// subagent in the background must not change.
func TestClaudeKeepsItsMessageBesideSubagent(t *testing.T) {
	s := newContextTestClaudeSession(SessionRequest{})
	for _, line := range []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"One wo"}}}`,
		`{"type":"stream_event","parent_tool_use_id":"toolu_bg","event":{"type":"message_start","message":{"id":"sub1"}}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_bg","message":{"id":"sub1","content":[{"type":"text","text":"Sub says."}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"rd."}}}`,
	} {
		s.handleLine([]byte(line))
	}
	for _, ev := range drainEvents(s.events) {
		if d := ev.TextDelta; d != nil && d.MessageID != "m1" {
			t.Errorf("%q came as message %q, want m1", d.Delta, d.MessageID)
		}
	}
}

// The turn can end while a subagent works on in the background. Its command
// goes on until its own result, or until the work is over without one.
func TestClaudeKeepsBackgroundSubagentsCalls(t *testing.T) {
	sub := func(id string) string {
		return `{"type":"assistant","parent_tool_use_id":"toolu_bg","message":{"id":"sub1","content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"make"}}]}}`
	}
	s := newContextTestClaudeSession(SessionRequest{})
	for _, line := range []string{
		`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_bg","is_backgrounded":true}`,
		sub("toolu_ends"), sub("toolu_stopped"),
		`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"toolu_own","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"result","subtype":"success","result":"Done."}`,
		`{"type":"user","parent_tool_use_id":"toolu_bg","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ends","content":"built"}]}}`,
		sub("toolu_later"),
		`{"type":"system","subtype":"task_notification","task_id":"b1","status":"stopped"}`,
	} {
		s.handleLine([]byte(line))
	}
	var got []string
	for _, ev := range drainEvents(s.events) {
		switch tc := ev.ToolCallUpdate; {
		case ev.Kind == EventTurnCompleted:
			got = append(got, "turn over")
		case ev.CommandOutputChunk != nil:
			got = append(got, "output "+ev.CommandOutputChunk.Chunk)
		case tc != nil && tc.Phase == protocol.TurnPhaseDone:
			got = append(got, strings.TrimSpace(tc.ItemID+" "+tc.ToolName+" "+tc.OutputPreview))
		}
	}
	if len(got) > 2 {
		slices.Sort(got[len(got)-2:]) // They end together.
	}
	if want := []string{"toolu_own Bash", "turn over", "output built", "toolu_ends Bash built", "toolu_later Bash", "toolu_stopped Bash"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCodexNamesTextBlocks(t *testing.T) {
	s := newFrameCodexSession()
	for _, line := range []string{
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"own","itemId":"r1","summaryIndex":0,"delta":"Pl"}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"own","itemId":"r1","summaryIndex":0,"delta":"an."}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"own","itemId":"r1","summaryIndex":1,"delta":"Next part."}}`,
		`{"method":"item/reasoning/textDelta","params":{"threadId":"own","itemId":"r1","contentIndex":1,"delta":"Raw."}}`,
		`{"method":"item/reasoning/textDelta","params":{"threadId":"own","itemId":"r2","contentIndex":0,"delta":"Raw 2."}}`,
		`{"method":"item/reasoning/summaryTextDelta","params":{"threadId":"own","itemId":"r2","summaryIndex":0,"delta":"Sum 2."}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"own","itemId":"a1","delta":"One wo"}}`,
		`{"method":"item/started","params":{"threadId":"own","item":{"id":"c1","type":"commandExecution","command":"ls"}}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"own","itemId":"a1","delta":"rd."}}`,
		`{"method":"item/agentMessage/delta","params":{"threadId":"own","itemId":"a2","delta":"Two."}}`,
		`{"method":"item/completed","params":{"threadId":"own","item":{"id":"a2","type":"agentMessage","text":"Two."}}}`,
		`{"method":"item/started","params":{"threadId":"own","item":{"id":"c2","type":"commandExecution","command":"ls"}}}`,
		`{"method":"item/completed","params":{"threadId":"own","item":{"id":"a3","type":"agentMessage","text":"Three."}}}`,
	} {
		s.handleMessage([]byte(line))
	}
	evs := drainEvents(s.events)
	// Only the first command came in the middle of a message.
	for _, ev := range evs {
		if mid := ev.ToolCallUpdate != nil && ev.ToolCallUpdate.ItemID == "c1"; ev.MidBlock != mid {
			t.Errorf("MidBlock = %v for %s", ev.MidBlock, ev.Kind)
		}
	}
	checkBlocks(t, evs, []string{"One word.", "Two.", "Three."}, []string{"Plan.", "Next part.", "Raw.", "Raw 2.", "Sum 2."})
}

func TestACPNamesTextBlocks(t *testing.T) {
	s := &acpSession{adapter: NewAntigravityAdapter(AntigravityConfig{}), activeMessageID: "m",
		openItems: map[string]*acpOpenItem{}, events: make(chan AgentEvent, 64)}
	for _, update := range []string{
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Pl"}}`,
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"an."}}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"One "}}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"wo"}}`,
		// What a call that already runs reports doesn't end the text.
		`{"sessionUpdate":"tool_call_update","toolCallId":"before","status":"completed"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"rd."}}`,
		`{"sessionUpdate":"tool_call","toolCallId":"c1","title":"ls","status":"pending"}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Two."}}`,
		`{"sessionUpdate":"plan","entries":[{"content":"Step","status":"pending"}]}`,
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"Hm."}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"x","content":{"type":"text","text":"Three."}}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"y","content":{"type":"text","text":"Fo"}}`,
		// The agent says itself that this goes on.
		`{"sessionUpdate":"tool_call","toolCallId":"c2","title":"ls","status":"pending"}`,
		`{"sessionUpdate":"agent_message_chunk","messageId":"y","content":{"type":"text","text":"ur."}}`,
	} {
		params, _ := json.Marshal(map[string]any{"sessionId": "s", "update": json.RawMessage(update)})
		s.handleNotification("session/update", params, params)
	}
	evs := drainEvents(s.events)
	// Only the call that already ran reported in the middle of the text.
	for _, ev := range evs {
		if mid := ev.ToolCallUpdate != nil && ev.ToolCallUpdate.ItemID == "before"; ev.MidBlock != mid {
			t.Errorf("MidBlock = %v for %s", ev.MidBlock, ev.Kind)
		}
	}
	checkBlocks(t, evs, []string{"One word.", "Two.", "Three.", "Four."},
		[]string{"Plan.", "Plan:\n- [ ] Step\n", "Hm."})
}

func TestImportedBlocksStartParagraphs(t *testing.T) {
	text, reasoning, _, _, _ := parseClaudeAssistantMessage(json.RawMessage(`{"content":[
		{"type":"thinking","thinking":"A."},{"type":"thinking","thinking":"B."},
		{"type":"text","text":"One."},{"type":"text","text":"Two.\n\n"},{"type":"text","text":"Three."}]}`))
	if text != "One.\n\nTwo.\n\nThree." || reasoning != "A.\n\nB." {
		t.Fatalf("text %q, reasoning %q", text, reasoning)
	}
	codex := json.RawMessage(`[{"type":"output_text","text":"One."},{"type":"output_text","text":"Two.\n\n"},{"type":"output_text","text":"Three."}]`)
	if got := extractCodexMessageContent(codex, false); got != "One.\n\nTwo.\n\nThree." {
		t.Fatalf("Codex text %q", got)
	}
}
