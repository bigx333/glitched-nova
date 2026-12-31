package chat

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type promptHub struct{ state.BaseBackend }

func (promptHub) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, nil
}

func TestPromptRowFollowsKeysNotReplyHeight(t *testing.T) {
	st := state.NewAppState(promptHub{})
	st.PostMessage(protocol.MessageSendParams{ThreadID: tid, Text: "Please check"}, nil, false, false)
	prompt := st.PromptSentHere(tid)
	keys := ui.NewSignalFunc([]string{"old", prompt, "reply", RoomKey}, nil)
	lookups := 0
	p := &Place{Thread: tid, Keys: keys.Get, Prompt: func(id string) string {
		lookups++
		return id
	}}
	tt := ui.NewTester(func() {
		list := ui.List(keys.Get, func(k string) string { return k }, func(string, ui.ListRow) {})
		WatchPlace(st, p, list)
	}, 400, 500)
	defer tt.Close()
	tt.Frame()
	p.heights[prompt] = 10
	for i := 1; i <= 3; i++ {
		p.heights["reply"] = float32(i)
		if got := p.used(500); got != 10+float32(i) {
			t.Fatalf("used %v for reply height %d", got, i)
		}
	}
	if lookups != 1 {
		t.Errorf("looked up the prompt %d times with the same keys", lookups)
	}
	keys.Set([]string{"earlier", "old", prompt, "reply", RoomKey})
	tt.Frame()
	if got := p.used(500); got != 13 || lookups != 2 {
		t.Errorf("after loading earlier rows, used %v, lookups %d", got, lookups)
	}
	// The top visible row can move independently of the prompt, or go
	// away when a turn folds. Row zero must be distinct from a missing key.
	if i, ok := p.order.Peek().index["old"]; !ok || i != 1 {
		t.Errorf("reading row after loading earlier rows = %v, %v", i, ok)
	}
	keys.Set([]string{"old", "reply", RoomKey})
	if i, ok := p.order.Peek().index["old"]; !ok || i != 0 {
		t.Errorf("first reading row = %v, %v", i, ok)
	}
	if got := p.used(500); got != 500 {
		t.Errorf("used %v with no prompt in the list", got)
	}
	keys.Set([]string{"reply", RoomKey})
	if _, ok := p.order.Peek().index["old"]; ok {
		t.Error("kept a reading row that went away")
	}
}
