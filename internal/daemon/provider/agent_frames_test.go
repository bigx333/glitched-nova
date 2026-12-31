package provider

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func drainEvents(ch chan AgentEvent) (out []AgentEvent) {
	for {
		select {
		case ev := <-ch:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func newFrameCodexSession() *codexSession {
	return &codexSession{
		providerSessionID: "own", activeTurnID: "t", activeMessageID: "m",
		ctrl: NewTurnControl(context.Background()), events: make(chan AgentEvent, 64),
		openItems: map[string]*codexOpenItem{}, streamedTextItems: map[string]bool{},
		cmdOffsets: map[string]int64{}, serverRequests: map[string]*codexPendingRequest{},
	}
}

// Newer versions of Codex send objects where older ones sent words.
func TestCodexItemsInBothForms(t *testing.T) {
	for _, tc := range []struct {
		item, path, err string
		phase           protocol.TurnItemPhase
	}{
		{`{"id":"1","type":"fileChange","status":"completed","changes":[{"path":"a.go","kind":{"type":"update"}}]}`, "a.go", "", protocol.TurnPhaseDone},
		{`{"id":"2","type":"fileChange","status":"completed","changes":[{"path":"b.go","kind":"update"}]}`, "b.go", "", protocol.TurnPhaseDone},
		{`{"id":"3","type":"mcpToolCall","status":"failed","server":"s","tool":"t","error":{"message":"bad arguments"}}`, "", "bad arguments", protocol.TurnPhaseFailed},
		{`{"id":"4","type":"mcpToolCall","status":"failed","server":"s","tool":"t","error":"bad arguments"}`, "", "bad arguments", protocol.TurnPhaseFailed},
		{`{"id":"5","type":"mcpToolCall","status":"completed","server":"s","tool":"t","error":null}`, "", "", protocol.TurnPhaseDone},
	} {
		s := newFrameCodexSession()
		s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"own","item":` + tc.item + `}}`))
		evs := drainEvents(s.events)
		if len(evs) != 1 || evs[0].ToolCallUpdate == nil {
			t.Errorf("%s: %d events", tc.item, len(evs))
			continue
		}
		if u := evs[0].ToolCallUpdate; u.Phase != tc.phase || u.Error != tc.err || strings.Join(u.TouchedPaths, ",") != tc.path {
			t.Errorf("%s: phase %s, error %q, paths %v", tc.item, u.Phase, u.Error, u.TouchedPaths)
		}
	}
}

func TestCodexTellsArguments(t *testing.T) {
	for item, want := range map[string]string{
		`{"id":"1","type":"mcpToolCall","server":"s","tool":"t","arguments":{"b":1,"a":"x"}}`: `{"b":1,"a":"x"}`,
		`{"id":"2","type":"mcpToolCall","server":"s","tool":"t","arguments":null}`:            "",
		`{"id":"3","type":"commandExecution","command":"ls -la"}`:                             `{"command":"ls -la"}`,
	} {
		s := newFrameCodexSession()
		s.handleMessage([]byte(`{"method":"item/started","params":{"threadId":"own","item":` + item + `}}`))
		evs := drainEvents(s.events)
		if len(evs) != 1 || evs[0].ToolCallUpdate == nil || evs[0].ToolCallUpdate.InputJSON != want {
			t.Errorf("%s: %+v", item, evs)
		}
	}
}

func TestCodexTellsWhatAnMCPToolAnswered(t *testing.T) {
	s := newFrameCodexSession()
	s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"own","item":{"id":"1","type":"mcpToolCall","status":"completed","server":"s","tool":"t","result":{"content":[{"type":"text","text":"{\"code\":\"CAP-1\"}"}]}}}}`))
	s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"own","item":{"id":"2","type":"mcpToolCall","status":"completed","server":"s","tool":"t","result":{"content":[{"type":"text","text":"OK"}],"structuredContent":{"code":"CAP-1"}}}}}`))
	s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"own","item":{"id":"3","type":"mcpToolCall","status":"completed","server":"s","tool":"t","result":{"content":[{"type":"text","text":"{\"ok\":true}"}],"structuredContent":{"code": "CAP-1"}}}}}`))
	s.handleMessage([]byte(`{"method":"item/completed","params":{"threadId":"own","item":{"id":"4","type":"mcpToolCall","status":"completed","server":"s","tool":"t","result":{"content":[{"type":"text","text":"{\"code\": \"CAP-1\"}"}],"structuredContent":{"code":"CAP-1"}}}}}`))
	evs := drainEvents(s.events)
	if len(evs) != 4 || evs[2].ToolCallUpdate.OutputPreview != `{"code": "CAP-1"}`+"\n"+`{"ok":true}` || evs[3].ToolCallUpdate.OutputPreview != `{"code": "CAP-1"}` {
		t.Fatalf("%+v", evs)
	}
	if evs[0].ToolCallUpdate.OutputPreview != `{"code":"CAP-1"}` || evs[1].ToolCallUpdate.OutputPreview != `{"code":"CAP-1"}`+"\nOK" {
		t.Errorf("%+v", evs)
	}
}

// What it prints comes in pieces, which a secret may be cut across: the hub
// joins pieces of output, but not updates of a call.
func TestCodexEditOutputIsAStream(t *testing.T) {
	s := newFrameCodexSession()
	for _, d := range []string{"one", "two"} {
		s.handleMessage([]byte(`{"method":"item/fileChange/outputDelta","params":{"threadId":"own","itemId":"1","delta":"` + d + `"}}`))
	}
	evs := drainEvents(s.events)
	if len(evs) != 2 || evs[1].Kind != EventCommandOutputChunk || evs[1].CommandOutputChunk.Chunk != "two" || evs[1].CommandOutputChunk.Offset != 3 {
		t.Errorf("%+v", evs)
	}
}

func TestCodexSubagentsAreNotTheThread(t *testing.T) {
	s := newFrameCodexSession()
	for _, frame := range []string{
		`{"method":"item/agentMessage/delta","params":{"threadId":"sub","itemId":"x","delta":"notes to myself"}}`,
		`{"method":"turn/completed","params":{"threadId":"sub","turn":{"id":"st","status":"completed"}}}`,
	} {
		s.handleMessage([]byte(frame))
	}
	if evs := drainEvents(s.events); len(evs) != 0 {
		t.Fatalf("a subagent's frames gave %d events, the first a %s", len(evs), evs[0].Kind)
	}
	s.handleMessage([]byte(`{"method":"item/agentMessage/delta","params":{"threadId":"own","itemId":"x","delta":"hi"}}`))
	if evs := drainEvents(s.events); len(evs) != 1 {
		t.Fatal("the thread's own text is missing")
	}
}

func TestQuestionTakenBackIsClosed(t *testing.T) {
	closed := func(evs []AgentEvent, id string) bool {
		for _, ev := range evs {
			if ev.RuntimeRequest != nil && ev.RuntimeRequest.Request.ID == id && ev.RuntimeRequest.Request.Status == protocol.RequestStatusCanceled {
				return true
			}
		}
		return false
	}
	codex := newFrameCodexSession()
	codex.handleMessage([]byte(`{"id":0,"method":"item/commandExecution/requestApproval","params":{"threadId":"own","itemId":"i","command":"ls"}}`))
	codex.handleMessage([]byte(`{"method":"serverRequest/resolved","params":{"threadId":"own","requestId":0}}`))
	if !closed(drainEvents(codex.events), "codex_req_0") {
		t.Error("Codex: the question stays open")
	}
	claude := newContextTestClaudeSession(SessionRequest{})
	claude.pendingRequests, claude.allowedTools = map[string]*claudePendingRequest{}, map[string]bool{}
	claude.handleLine([]byte(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"}}}`))
	claude.handleLine([]byte(`{"type":"control_cancel_request","request_id":"r1"}`))
	if !closed(drainEvents(claude.events), "r1") {
		t.Error("Claude Code: the question stays open")
	}
}

func TestClaudeFailedTurnSaysWhy(t *testing.T) {
	s := newContextTestClaudeSession(SessionRequest{})
	s.handleLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["No conversation found","Try again"]}`))
	for _, ev := range drainEvents(s.events) {
		if ev.TurnCompleted != nil && ev.TurnCompleted.Error == "No conversation found\nTry again" {
			return
		}
	}
	t.Fatal("the reasons are missing")
}

// The CLI tells the session's total with each result.
func TestClaudeCostIsTheTurns(t *testing.T) {
	turns := func(s *claudeSession, results ...string) (costs []float64, tokens []int64) {
		for _, r := range results {
			s.handleLine([]byte(`{"type":"result","subtype":"success","session_id":"cost-test",` + r + `}`))
			for _, ev := range drainEvents(s.events) {
				if ev.TurnCompleted != nil {
					if ev.TurnCompleted.Usage == nil {
						ev.TurnCompleted.Usage = &protocol.TokenUsage{}
					}
					costs = append(costs, math.Round(ev.TurnCompleted.Usage.EstimatedCostUSD*100)/100)
					tokens = append(tokens, ev.TurnCompleted.Usage.TotalTokens)
				}
			}
		}
		return costs, tokens
	}
	const some = `"usage":{"input_tokens":10,"output_tokens":5}`
	s := newContextTestClaudeSession(SessionRequest{})
	costs, tokens := turns(s, `"total_cost_usd":0.1,`+some, `"total_cost_usd":0.2,`+some, `"total_cost_usd":0.2,"usage":{"input_tokens":0,"output_tokens":0}`, `"total_cost_usd":0.3,`+some)
	if got, _ := json.Marshal([]any{costs, tokens}); string(got) != `[[0.1,0.1,0,0.1],[15,15,0,15]]` {
		t.Fatalf("costs and tokens of the turns: %s", got)
	}
	// Taken up by a new process that counts on, by one that starts anew, and
	// by one that nothing is known of.
	for _, tc := range []struct {
		resumed string
		total   string
		want    float64
	}{{"cost-test", "0.45", 0.15}, {"cost-test", "0.05", 0.05}, {"never seen", "0.45", 0}} {
		s := newContextTestClaudeSession(SessionRequest{})
		s.cost = newCostMeter(ClaudeDriverID, tc.resumed)
		if costs, _ := turns(s, `"total_cost_usd":`+tc.total+`,`+some); len(costs) != 1 || costs[0] != tc.want {
			t.Errorf("resumed %s at %s: %v, want %v", tc.resumed, tc.total, costs, tc.want)
		}
	}
}

func TestACPCostIsTheTurnsAndStaysToItsEnd(t *testing.T) {
	s := &acpSession{adapter: NewAntigravityAdapter(AntigravityConfig{}), providerSessionID: "acp-cost"}
	s.cost.next()
	first := []float64{s.costOfTurn(0.1), s.costOfTurn(0.3), s.costOfTurn(0)}
	s.cost.next()
	s.turnCost = 0
	second := s.costOfTurn(0.5)
	if first[0] != 0.1 || first[1] != 0.3 || first[2] != 0.3 || math.Abs(second-0.2) > 1e-9 {
		t.Fatalf("first turn %v, second %v", first, second)
	}
}
