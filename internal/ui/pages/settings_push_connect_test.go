package pages

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The connection comes up, or the hub changes, while the card waits for an answer.
func TestPushSettingsConnectWhileTheyWait(t *testing.T) {
	bk := &hookBackend{}
	st := state.NewAppState(bk)
	f := newPushSettings()
	f.tell = func(string) {}
	var asked []string
	during := func() {}
	answer := error(nil)
	bk.call = func(method string, _, result any) error {
		asked = append(asked, method)
		err := answer
		do := during
		during = func() {}
		do()
		if err != nil {
			return err
		}
		*result.(*protocol.PushStatus) = protocol.PushStatus{KeyID: st.ActiveHub.ID}
		return nil
	}
	check := func(when string, calls int, key string) {
		t.Helper()
		if len(asked) != calls || f.busy || f.again || f.problem != "" || f.status == nil || f.status.KeyID != key {
			t.Errorf("%s: asked %q, %+v, status %+v", when, asked, f, f.status)
		}
		asked = nil
	}

	answer = state.ErrBackendUnavailable
	during = func() { answer = nil; f.connected(st, false) }
	f.load(st)
	check("connected while it asks", 2, "local")

	during = func() { f.connected(st, false) }
	f.call(st, protocol.MethodPushTest, nil, nil)
	check("connected during a test", 2, "local")

	for err, want := range map[error]string{
		protocol.NewRPCError(protocol.ErrCodePrecondition, "no key", false): "no key",
		state.ErrBackendUnavailable:                                         "was lost meanwhile", // not that it isn't connected, as it is again
	} {
		answer = err
		during = func() { answer = nil; f.connected(st, false) }
		f.call(st, protocol.MethodPushTest, nil, nil)
		if !strings.Contains(f.problem, want) || len(asked) != 2 {
			t.Errorf("a failed test says %q, want %q, and the hub was asked %q", f.problem, want, asked)
		}
		asked = nil
	}

	f.open.Set(true)
	f.account.Set("secret")
	during = func() {
		st.SwitchToHub(state.HubProfileView{ID: "b"})
		f.connected(st, true)
	}
	f.call(st, protocol.MethodPushTest, nil, nil)
	check("another hub during a test", 2, "b")
	if f.open.Peek() || f.account.Peek() != "" {
		t.Error("what was typed for the last hub is still there")
	}
}
