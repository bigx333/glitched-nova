package state

import (
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

func TestGitProblem(t *testing.T) {
	st := NewAppState(nil)
	reads := 0
	read := func() { reads++ }
	lost := fmt.Errorf("%w: failed to get reader", client.ErrConnectionLost)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{client.NotSent(lost), "The connection was lost before the request was sent."},
		{protocol.NewRPCError(protocol.ErrCodeGitError, "hook refused", false), "hook refused"},
	} {
		kind, title, why := st.GitProblem(tc.err, "push", "Push failed", read)
		if kind != ToastError || title != "Push failed" || why != tc.want || reads != 0 {
			t.Errorf("got %s %q %q and %d reads", kind, title, why, reads)
		}
	}
	st.SetConnection(ConnReconnecting)
	kind, _, why := st.GitProblem(lost, "push", "Push failed", read)
	if kind != ToastWarning || !strings.Contains(why, "push may have gone through") || reads != 0 {
		t.Fatalf("got %s %q and %d reads", kind, why, reads)
	}
	st.ResetForHubSwitch()
	st.SetConnection(ConnConnected)
	if reads != 0 {
		t.Error("read from a different hub")
	}
}
