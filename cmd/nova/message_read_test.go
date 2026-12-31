package main

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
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
			hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
				if method != protocol.MethodMessageList {
					return nil, protocol.NewRPCError(protocol.ErrCodeUnsupported, method, false)
				}
				return page(c.answer, "late"), nil
			})
			b, st, _ := hub.dial(t)
			st.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
			st.StartMessageRead("t").Apply(page(6, "first"))
			b.SetDispatcher(func(show func()) { // The answer is here, but doesn't show yet.
				if c.broke {
					st.NoteEventStreamStarted()
				}
				st.StartMessageRead("t").Apply(page(8, "new"))
				show()
			})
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

// Only the chat that the user opens says so to the hub, which then starts a novad that
// has ended. The refresher reads by itself.
func TestOnlyAnOpenedChatIsReadAsOpened(t *testing.T) {
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		return protocol.MessageListResult{}, nil
	})
	b, st, _ := hub.dial(t)
	opened := func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return strings.Contains(hub.params[protocol.MethodMessageList], `"opened":true`)
	}
	if _, err := b.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: "t", Limit: 200}); err != nil || !opened() {
		t.Errorf("a chat that is opened: %v, opened %v", err, opened())
	}
	refresh := func() error {
		r := &cdcRefresher{ctx: t.Context(), backend: b, state: st, wakeCh: make(chan struct{}, 1)}
		return r.refreshTable(protocol.HintEvent{Table: protocol.TableMessages, Scopes: protocol.HintScopes{ThreadID: "t"}})
	}
	if err := refresh(); err != nil || opened() {
		t.Errorf("a refresh: %v, opened %v", err, opened())
	}
	if _, err := b.FetchHubCachedMessages(t.Context(), protocol.MessageListParams{ThreadID: "t", Limit: 200}); err != nil || !opened() {
		t.Errorf("a chat that is opened while its machine is away: %v, opened %v", err, opened())
	}
}
