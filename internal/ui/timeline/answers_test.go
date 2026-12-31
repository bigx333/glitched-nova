package timeline

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// An answer has its place in time between the messages of its turn, and makes
// room for the message that takes it to the agent again.
func TestAnswersHaveTheirPlace(t *testing.T) {
	at := time.Now()
	meta, _ := json.Marshal(protocol.AskedCall{Asked: []protocol.AskedQuestion{{Question: "Which?", Answers: []string{"Blue"}}}})
	st := state.NewAppState(nil)
	st.ActiveMessages["t"] = []protocol.Message{
		{ID: "before", ThreadID: "t", RunID: "r", Role: protocol.RoleAssistant, Text: "Which?", CreatedAt: at},
		{ID: "after", ThreadID: "t", RunID: "r", Role: protocol.RoleAssistant, Text: "Blue it is", CreatedAt: at.Add(2 * time.Second)},
	}
	st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: protocol.AnswerItemID("req"), ThreadID: "t", RunID: "r", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, Meta: meta, CreatedAt: at.Add(time.Second)}}
	kinds := func() (out []Kind) {
		for _, e := range Build(st, "t", &protocol.Thread{ID: "t"}) {
			out = append(out, e.Kind)
		}
		return out
	}
	if got := kinds(); !slices.Equal(got, []Kind{KindAgentMessage, KindAnswers, KindAgentMessage}) {
		t.Errorf("rows %v", got)
	}
	st.ActiveMessages["t"] = append(st.ActiveMessages["t"], protocol.Message{ID: protocol.AnswerMessageID("req"), ThreadID: "t", Role: protocol.RoleUser, Text: "Blue", CreatedAt: at.Add(3 * time.Second)})
	if got := kinds(); slices.Contains(got, KindAnswers) {
		t.Errorf("the answer shows twice: %v", got)
	}
}
