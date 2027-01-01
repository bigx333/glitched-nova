package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// If the start of a turn can't be stored, the agent doesn't get it: after a restart
// nobody would know that it did. The chat says so, and Retry sends it once, with what
// was said before if the session is new.
func TestATurnWhoseStartIsNotStoredIsNotSent(t *testing.T) {
	for name, c := range map[string]struct {
		refused []string // updates
		used    bool     // the session has had a turn
		model   string   // for the retry, which then gets another session
	}{
		"only the start":              {refused: []string{`runs WHEN NEW.status = 'running'`}},
		"only the start, later turn":  {refused: []string{`runs WHEN NEW.status = 'running'`}, used: true},
		"only the start, other model": {refused: []string{`runs WHEN NEW.status = 'running'`}, model: "mock-sonnet"},
		"everything":                  {refused: []string{"runs", "messages"}},
		"everything, later turn":      {refused: []string{"runs", "messages"}, used: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			eng, st, mock := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"done"}})
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range []protocol.Message{{Role: protocol.RoleUser, Text: "the old question"}, {Role: protocol.RoleAssistant, Text: "the old answer"}} {
				m.ThreadID, m.Status = th.ID, "complete"
				if _, err := st.CreateMessage(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			status := func() protocol.ThreadStatus {
				now, err := st.GetThread(context.Background(), th.ID)
				if err != nil {
					t.Fatal(err)
				}
				return now.Status
			}
			turns := func() (all []string) {
				for _, s := range mock.Sessions() {
					for _, turn := range s.SentTurns() {
						all = append(all, turn.Text)
					}
				}
				return all
			}
			before := 0
			if c.used {
				if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, 10*time.Second, func() bool { return len(turns()) == 1 && status() == protocol.ThreadStatusIdle }, "the first turn didn't end")
				before = 1
			}

			sub := eng.Hub().Subscribe(EventFilter{})
			defer sub.Close()
			r := &lastTextRig{t: t, eng: eng, st: st, th: th, sub: sub}
			change := func(sql string) {
				t.Helper()
				if _, err := st.WriteTx(ctx, []sqlite.Statement{{SQL: sql}}); err != nil {
					t.Fatal(err)
				}
			}
			for i, of := range c.refused {
				change(fmt.Sprintf(`CREATE TRIGGER no_room_%d BEFORE UPDATE ON %s BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`, i, of))
			}
			free := func() {
				for i := range c.refused {
					change(fmt.Sprintf(`DROP TRIGGER no_room_%d`, i))
				}
			}
			sent, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			if len(c.refused) > 1 {
				var heard string
				waitUntil(t, 10*time.Second, func() bool { heard += r.heard(); return heard != "" }, "the user wasn't told")
				if heard != "error: An agent didn't start" {
					t.Errorf("heard %q", heard)
				}
				free()
			}
			waitUntil(t, 10*time.Second, func() bool { return status() == protocol.ThreadStatusError }, "the turn didn't fail")
			list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
			if err != nil || len(list.Messages) < 2 {
				t.Fatalf("the chat has %+v, %v", list.Messages, err)
			}
			asked, last := list.Messages[len(list.Messages)-2], list.Messages[len(list.Messages)-1]
			run, err := st.GetRun(ctx, last.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if asked.Text != "go" || last.Status != "error" || !strings.Contains(last.Text, "the agent didn't start on it") || !strings.Contains(last.Text, "database or disk is full") || run.Status != protocol.RunStatusFailed {
				t.Errorf("the chat ends with %q and %q (%s), run %s", asked.Text, last.Text, last.Status, run.Status)
			}
			if got := turns(); len(got) != before {
				t.Fatalf("the agent got %q", got)
			}
			if len(c.refused) == 1 {
				free()
			}

			if _, err := eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: th.ID, MessageID: sent.Message.ID, ModelID: c.model}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 10*time.Second, func() bool { return len(turns()) > before && status() == protocol.ThreadStatusIdle }, "the retry didn't run")
			time.Sleep(200 * time.Millisecond) // For a second one.
			got := turns()
			if len(got) != before+1 {
				t.Fatalf("the agent got %q", got)
			}
			if again := got[before]; !strings.HasSuffix(again, "go") || strings.Contains(again, "the old answer") == c.used {
				t.Errorf("the retry sent %q", again)
			}
			if sessions := len(mock.Sessions()); c.used && sessions != 1 {
				t.Errorf("%d sessions, want the one that has the conversation", sessions)
			}
		})
	}
}
