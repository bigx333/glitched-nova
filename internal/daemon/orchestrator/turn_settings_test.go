package orchestrator

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func (e *queueEnv) pick(p protocol.ThreadUpdateParams) {
	e.Helper()
	p.ID = e.thread
	if _, err := e.st.UpdateThread(e.Context(), p); err != nil {
		e.Error(err)
	}
}

func ptr[T any](v T) *T { return &v }

// The user picks other settings after a turn was asked for and before it is
// stored: it waits for the turn before it to stop. They are for the turns after it.
func TestStartingTurnKeepsTheSettingsTheUserPicked(t *testing.T) {
	const high, fast = protocol.EffortHigh, protocol.ModelSpeedFast
	send := func(p protocol.MessageSendParams) func(*queueEnv) error {
		return func(e *queueEnv) error {
			p.ThreadID, p.Text, p.Delivery = e.thread, "next", "interrupt"
			_, err := e.eng.SendMessage(e.Context(), "", p)
			return err
		}
	}
	starts := map[string]func(*queueEnv) error{
		"send":                   send(protocol.MessageSendParams{}),
		"send with its settings": send(protocol.MessageSendParams{ProviderID: provider.MockDriverID, ModelID: "model-0", Effort: protocol.EffortLow}),
		"notification": func(e *queueEnv) error {
			_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "next", nil, "interrupt", queuedMessageModeNotification)
			return err
		},
	}
	picks := map[string]struct {
		pick protocol.ThreadUpdateParams
		want string
	}{
		"model":  {protocol.ThreadUpdateParams{ModelID: ptr("model-1")}, "model-1 low  full_access"},
		"effort": {protocol.ThreadUpdateParams{Effort: ptr(high)}, "model-0 high  full_access"},
		"speed":  {protocol.ThreadUpdateParams{Speed: ptr(fast)}, "model-0 low fast full_access"},
		"all":    {protocol.ThreadUpdateParams{ModelID: ptr("model-1"), Effort: ptr(high), Speed: ptr(fast)}, "model-1 high fast full_access"},
	}
	for how, start := range starts {
		for what, c := range picks {
			t.Run(how+", "+what, func(t *testing.T) {
				e := newQueueEnv(t, openTestStore(t), provider.MockTurnScript{TextChunks: []string{"a"}, WaitUntilStopped: true, StopDelay: 400 * time.Millisecond})
				e.start()
				picked := make(chan struct{})
				go func() {
					defer close(picked)
					for e.adapter.Sessions()[0].StopCount() == 0 && t.Context().Err() == nil {
						time.Sleep(5 * time.Millisecond)
					}
					e.pick(c.pick)
				}()
				if err := start(e); err != nil {
					t.Fatal(err)
				}
				<-picked
				if got := e.settings(); got != c.want {
					t.Errorf("the thread has %s, want %s", got, c.want)
				}
			})
		}
	}
}
