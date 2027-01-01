package orchestrator

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// If the start of a turn can't be stored, the agent doesn't get it: after a restart
// nobody would know that it did. The chat says so, and Retry sends it once.
func TestATurnWhoseStartIsNotStoredIsNotSent(t *testing.T) {
	for name, refused := range map[string]string{
		"only the start": `runs WHEN NEW.status = 'running'`,
		"the end too":    `runs WHEN NEW.status <> 'starting'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			eng, st, mock := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"done"}})
			sub := eng.Hub().Subscribe(EventFilter{})
			defer sub.Close()
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			// What was said before, which a new session gets with its first turn.
			for _, m := range []protocol.Message{{Role: protocol.RoleUser, Text: "the old question"}, {Role: protocol.RoleAssistant, Text: "the old answer"}} {
				m.ThreadID, m.Status = th.ID, "complete"
				if _, err := st.CreateMessage(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			r := &lastTextRig{t: t, eng: eng, st: st, th: th, sub: sub}
			free := failWrites(t, st, refused)
			sent, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			if name == "the end too" {
				var heard string
				waitUntil(t, 10*time.Second, func() bool { heard += r.heard(); return heard != "" }, "the user wasn't told")
				if heard != "error: Nova didn't send a message" {
					t.Errorf("heard %q", heard)
				}
				free()
			}
			failed := func() bool {
				now, err := st.GetThread(ctx, th.ID)
				return err == nil && now.Status == protocol.ThreadStatusError
			}
			waitUntil(t, 10*time.Second, failed, "the turn didn't fail")
			list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
			if err != nil || len(list.Messages) == 0 {
				t.Fatal(err)
			}
			last := list.Messages[len(list.Messages)-1]
			run, err := st.GetRun(ctx, last.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if text, status := last.Text, run.Status; status != protocol.RunStatusFailed || !strings.Contains(text, "didn't send this message to the agent") || !strings.Contains(text, "database or disk is full") {
				t.Errorf("the chat has %q, %s", text, status)
			}
			if name == "only the start" {
				free()
			}
			turns := func() (all []provider.TurnInput) {
				for _, s := range mock.Sessions() {
					all = append(all, s.SentTurns()...)
				}
				return all
			}
			if got := turns(); len(got) != 0 {
				t.Fatalf("the agent got %+v", got)
			}
			if _, err := eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: th.ID, MessageID: sent.Message.ID}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 10*time.Second, func() bool {
				now, err := st.GetThread(ctx, th.ID)
				return err == nil && now.Status == protocol.ThreadStatusIdle && len(turns()) > 0
			}, "the retry didn't run")
			if got := turns(); len(got) != 1 || !strings.HasSuffix(got[0].Text, "go") || !strings.Contains(got[0].Text, "the old answer") {
				t.Errorf("the agent got %+v", got)
			}
		})
	}
}
