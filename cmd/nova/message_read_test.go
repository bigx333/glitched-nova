package main

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The refresher's answer comes late: after a newer page, or from before the
// event stream broke. It must not win, and in the second case it asks again.
func TestLateRefreshOfMessages(t *testing.T) {
	page := func(seq int64, text string) protocol.MessageListResult {
		return protocol.MessageListResult{HighSeq: seq, Messages: []protocol.Message{{ID: "m", ThreadID: "t", Role: protocol.RoleUser, Status: "complete", Text: text, CreatedAt: time.Unix(1, 0)}}}
	}
	for name, c := range map[string]struct {
		broke  bool
		answer int64
		asks   bool
	}{
		"older":             {false, 7, false},
		"before the break":  {true, 90, true},
		"the machine again": {true, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			var st *state.AppState
			hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
				if method != protocol.MethodMessageList {
					return nil, protocol.NewRPCError(protocol.ErrCodeUnsupported, method, false)
				}
				if c.broke {
					st.NoteEventStreamStarted()
				}
				st.StartMessageRead("t").Apply(page(8, "new"))
				return page(c.answer, "late"), nil
			})
			b, s, _ := hub.dial(t)
			st = s
			st.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
			st.StartMessageRead("t").Apply(page(6, "first"))
			r := &cdcRefresher{ctx: t.Context(), backend: b, state: st, wakeCh: make(chan struct{}, 1)}
			if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableMessages, Scopes: protocol.HintScopes{ThreadID: "t"}}); err != nil {
				t.Fatal(err)
			}
			if got := st.ActiveMessages["t"]; len(got) != 1 || got[0].Text != "new" {
				t.Errorf("the chat shows %v", got)
			}
			if _, asks := r.pending[protocol.TableMessages+":t"]; asks != c.asks {
				t.Errorf("asks again: %v, want %v", asks, c.asks)
			}
		})
	}
}
