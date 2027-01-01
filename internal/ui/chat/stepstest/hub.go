// Package stepstest has a hub for tests of chats that lack steps.
package stepstest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Hub pages the steps of a chat as the real one does.
type Hub struct {
	state.BaseBackend
	Full  protocol.MessageListResult
	Reads []protocol.TurnItemCursor // of earlier steps
	Fail  bool
}

// New is a hub with a chat of turns, in each of which the agent made calls steps.
func New(threadID string, turns, calls int) *Hub {
	h := &Hub{}
	at := time.Now().Add(-24 * time.Hour)
	for k := range turns {
		run := fmt.Sprintf("run-%d", k)
		at = at.Add(time.Minute)
		h.Full.Messages = append(h.Full.Messages,
			protocol.Message{ID: "u-" + run, ThreadID: threadID, Role: protocol.RoleUser, Status: "complete", Text: fmt.Sprintf("Question %d.", k), CreatedAt: at},
			protocol.Message{ID: "a-" + run, ThreadID: threadID, RunID: run, Role: protocol.RoleAssistant, Status: "complete", Text: fmt.Sprintf("Answer %d.", k), CreatedAt: at.Add(50 * time.Second)})
		for i := range calls {
			when := at.Add(time.Second + time.Duration(i)*time.Millisecond)
			h.Full.TurnItems = append(h.Full.TurnItems, protocol.TurnItem{ID: fmt.Sprintf("%s-%04d", run, i), ThreadID: threadID, RunID: run, MessageID: "a-" + run, Ordinal: i,
				Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: fmt.Sprintf("Step %d.%d.", k, i), InputSummary: "go test", CreatedAt: when, UpdatedAt: when})
		}
	}
	return h
}

// Page is what the hub answers.
func (h *Hub) Page(p protocol.MessageListParams) protocol.MessageListResult {
	page := h.Full
	page.Messages, page.TurnItems = slices.Clone(page.Messages), slices.Clone(page.TurnItems)
	store.PageCopiedItems(&page, p)
	return page
}

func (h *Hub) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.BeforeItems == nil {
		return h.Page(protocol.MessageListParams{ThreadID: p.ThreadID, PageTurnItems: true}), nil
	}
	h.Reads = append(h.Reads, *p.BeforeItems)
	if h.Fail {
		return protocol.MessageListResult{}, errors.New("connection lost")
	}
	return h.Page(p), nil
}

// Open puts the newest page of the chat into st.
func (h *Hub) Open(st *state.AppState, threadID string) {
	st.Backend = h
	st.ApplyMessageList(threadID, h.Page(protocol.MessageListParams{ThreadID: threadID, PageTurnItems: true}))
}

// Settle draws frames until nothing more is read. It fails if a text whose label
// starts with one of watch, and that is in view, moves from one frame to the next,
// or if there is something to press for the steps.
func (h *Hub) Settle(t testing.TB, tt *ui.Tester, top, bottom float32, watch ...string) {
	t.Helper()
	inView := func() map[string]float32 {
		at := map[string]float32{}
		for _, text := range tt.Texts() {
			if slices.ContainsFunc(watch, func(w string) bool { return strings.HasPrefix(text, w) }) {
				if box, ok := tt.Find(text); ok && box.Y >= top && box.Y+box.H <= bottom {
					at[text] = box.Y
				}
			}
		}
		return at
	}
	was := inView()
	for quiet := 0; quiet < 4; quiet++ {
		reads := len(h.Reads)
		tt.Frame()
		now := inView()
		for text, y := range was {
			if at, ok := now[text]; !ok || math.Abs(float64(at-y)) > 1 {
				t.Errorf("%q moved from %v to %v (in view: %v) after %d reads", text, y, at, ok, len(h.Reads))
			}
		}
		for _, text := range []string{"Load earlier steps", "Load more steps", "Retry"} {
			if tt.HasExactText(text) {
				t.Errorf("shows %q after %d reads", text, len(h.Reads))
			}
		}
		if was = now; len(h.Reads) != reads {
			quiet = 0
		}
		if t.Failed() {
			t.FailNow()
		}
	}
}
