package shell

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type sentBackend struct {
	state.BaseBackend
	sent chan protocol.MessageSendParams
}

func (b *sentBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent <- p
	return protocol.MessageSendResult{}, nil
}

func TestRetryCaptainNamesNoAccess(t *testing.T) {
	b := &sentBackend{sent: make(chan protocol.MessageSendParams, 1)}
	st := state.NewAppState(b)
	captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionSupervised, Status: protocol.ThreadStatusError}
	st.UpsertThread(captain)
	retryCaptainThread(st, captain)
	select {
	case p := <-b.sent:
		if p.PermissionMode != "" {
			t.Fatalf("a retry must leave the Captain's access alone, sent %q", p.PermissionMode)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no retry was sent")
	}
}
