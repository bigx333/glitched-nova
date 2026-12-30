package store

import (
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
)

// A message that ended doesn't stream again.
func TestUpdateMessageKeepsAnEndedOne(t *testing.T) {
	ctx, st := t.Context(), openTestStore(t)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"complete", "aborted", "error"} {
		msg, err := st.CreateMessage(ctx, protocol.Message{ID: status, ThreadID: th.ID, Role: protocol.RoleAssistant, Status: "streaming"})
		for _, next := range []string{"streaming", status} {
			if err == nil {
				msg.Status, msg.Text = next, next
				_, err = st.UpdateMessage(ctx, msg)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		msg.Status, msg.Text = "streaming", "late"
		if _, err := st.UpdateMessage(ctx, msg); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: error %v", status, err)
		}
		if got, err := st.GetMessage(ctx, status); err != nil || got.Status != status || got.Text != status {
			t.Errorf("%s became %s %q (%v)", status, got.Status, got.Text, err)
		}
	}
}
