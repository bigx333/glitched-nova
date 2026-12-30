package orchestrator

import (
	"cmp"
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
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

// The user picks between the moment in which a turn reads the thread and the one in
// which it stores something in it.
func TestATurnStoresOnlyWhatItChanges(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	stale := func(p protocol.ThreadCreateParams, snoozed bool) protocol.Thread {
		th, err := e.st.CreateThread(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		e.thread = th.ID
		if snoozed {
			e.pick(protocol.ThreadUpdateParams{Disposition: ptr(protocol.DispositionSnoozed)})
			if th, err = e.st.GetThread(t.Context(), th.ID); err != nil {
				t.Fatal(err)
			}
		}
		return th
	}
	all := protocol.ThreadUpdateParams{ProviderID: ptr("other"), ModelID: ptr("model-1"), Effort: ptr(protocol.EffortHigh), Speed: ptr(protocol.ModelSpeedFast)}
	if _, err := e.st.UpdatePreferences(t.Context(), json.RawMessage(`{"defaultEffort":"medium"}`)); err != nil {
		t.Fatal(err)
	}
	own := protocol.ThreadCreateParams{ProviderID: provider.MockDriverID, ModelID: "model-0", Effort: protocol.EffortLow, PermissionMode: protocol.PermissionPlan}
	for name, c := range map[string]struct {
		th   protocol.Thread
		pick protocol.ThreadUpdateParams
		want string
	}{
		"opened again":              {stale(own, true), all, "model-1 high fast plan"},
		"without settings":          {stale(protocol.ThreadCreateParams{}, false), all, "model-1 high fast "},
		"without settings, a model": {stale(protocol.ThreadCreateParams{}, false), protocol.ThreadUpdateParams{ModelID: ptr("model-1")}, "model-1   "},
	} {
		t.Run(name, func(t *testing.T) {
			e.thread = c.th.ID
			e.pick(c.pick)
			e.eng.resolveThreadExecutionConfigLocked(t.Context(), c.th)
			if got := e.settings(); got != c.want {
				t.Errorf("the thread has %q, want %q", got, c.want)
			}
			if th, err := e.st.GetThread(t.Context(), e.thread); err != nil || th.Disposition != protocol.DispositionOpen {
				t.Errorf("it is %q, %v", th.Disposition, err)
			}
		})
	}
}

// What Nova chose for a thread's first turn stays when the defaults change.
func TestAThreadKeepsWhatItsFirstTurnRanWith(t *testing.T) {
	send := func(e *queueEnv) error {
		_, err := e.eng.SendMessage(e.Context(), "", protocol.MessageSendParams{ThreadID: e.thread, Text: "first"})
		return err
	}
	notify := func(e *queueEnv) error {
		_, err := e.eng.sendWithoutUserMessage(e.Context(), e.thread, "first", nil, "", queuedMessageModeNotification)
		return err
	}
	for name, c := range map[string]struct {
		start func(*queueEnv) error
		has   protocol.ThreadCreateParams
	}{
		"send":                    {send, protocol.ThreadCreateParams{}},
		"send, no effort":         {send, protocol.ThreadCreateParams{ProviderID: provider.MockDriverID, ModelID: "model-0"}},
		"notification":            {notify, protocol.ThreadCreateParams{}},
		"notification, no effort": {notify, protocol.ThreadCreateParams{ProviderID: provider.MockDriverID, ModelID: "model-0"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			prefer := func(p string) {
				if _, err := e.st.UpdatePreferences(t.Context(), json.RawMessage(p)); err != nil {
					t.Fatal(err)
				}
			}
			prefer(`{"defaultProviderId":"` + provider.MockDriverID + `","defaultModelId":"model-0","defaultEffort":"medium"}`)
			th, err := e.st.CreateThread(t.Context(), c.has)
			if err != nil {
				t.Fatal(err)
			}
			e.thread = th.ID
			if err := c.start(e); err != nil {
				t.Fatal(err)
			}
			prefer(`{"defaultModelId":"model-1","defaultEffort":"high"}`)
			if th, err = e.st.GetThread(t.Context(), th.ID); err != nil || th.ProviderID != provider.MockDriverID || e.settings() != "model-0 medium  " {
				t.Errorf("the thread has %q, %s, %v", th.ProviderID, e.settings(), err)
			}
		})
	}
}

// A message changes what it names, and nothing else.
func TestAMessageChangesWhatItNames(t *testing.T) {
	for want, p := range map[string]protocol.MessageSendParams{
		"model-1 low  full_access":     {ModelID: "model-1"},
		"model-0 high  full_access":    {Effort: protocol.EffortHigh},
		"model-0 low fast full_access": {Speed: protocol.ModelSpeedFast},
	} {
		t.Run(want, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			e.start()
			p.Text, p.Delivery = "next", "interrupt"
			e.send(p)
			if got := e.settings(); got != want {
				t.Errorf("the thread has %s", got)
			}
			e.waitFor(firstTurn, "next "+want)
		})
	}
}

// It does so also if the user picks something just before that is stored. What it
// names counts then, and what it doesn't name stays as the user picked it.
func TestAMessageChangesOnlyWhatItNames(t *testing.T) {
	const mock, high, fast = provider.MockDriverID, protocol.EffortHigh, protocol.ModelSpeedFast
	for want, p := range map[string]protocol.MessageSendParams{
		"model-9 high fast ":  {},
		"model-1 high fast ":  {ModelID: "model-1"},
		"model-2 high fast ":  {ProviderID: mock, ModelID: "model-2"},
		"model-9 max fast ":   {Effort: "max"},
		"model-9 high other ": {Speed: "other"},
	} {
		t.Run(want, func(t *testing.T) {
			e := newQueueEnv(t, openTestStore(t), endsSoon)
			read, err := e.st.CreateThread(t.Context(), protocol.ThreadCreateParams{ProviderID: mock, ModelID: "model-0", Effort: protocol.EffortLow})
			if err != nil {
				t.Fatal(err)
			}
			e.thread = read.ID
			e.pick(protocol.ThreadUpdateParams{ModelID: ptr("model-9"), Effort: ptr(high), Speed: ptr(fast)})
			model, effort := cmp.Or(p.ModelID, read.ModelID), cmp.Or(p.Effort, read.Effort)
			e.eng.storeForTurnLocked(t.Context(), read, settingsNamedIn(p, mock, model), mock, model, effort, protocol.PermissionPlan)
			if got := e.settings(); got != want {
				t.Errorf("the thread has %q", got)
			}
		})
	}
}

// A message names a model in a thread that has no effort, and the user picks another
// model as soon as the message's is stored. Nothing stores the message's again.
func TestAMessageStoresItsModelOnce(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	if _, err := e.st.UpdatePreferences(t.Context(), json.RawMessage(`{"defaultEffort":"medium"}`)); err != nil {
		t.Fatal(err)
	}
	th, err := e.st.CreateThread(t.Context(), protocol.ThreadCreateParams{ProviderID: provider.MockDriverID, ModelID: "model-0"})
	if err != nil {
		t.Fatal(err)
	}
	e.thread = th.ID
	if _, err := e.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `CREATE TRIGGER pick AFTER UPDATE ON threads WHEN OLD.model_id='model-0' AND NEW.model_id='model-1' BEGIN UPDATE threads SET model_id='model-9' WHERE id=NEW.id; END`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "first", ModelID: "model-1"}); err != nil {
		t.Fatal(err)
	}
	if got := e.settings(); got != "model-9 medium  " {
		t.Errorf("the thread has %q", got)
	}
}

// The user picks another model for the thread of an automation before that sends
// its prompt.
func TestAutomationKeepsTheModelTheUserPicked(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), endsSoon)
	if _, err := e.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `CREATE TRIGGER pick AFTER INSERT ON threads BEGIN UPDATE threads SET model_id='model-1' WHERE id=NEW.id; END`}}); err != nil {
		t.Fatal(err)
	}
	auto, err := e.st.CreateAutomation(t.Context(), protocol.AutomationCreateParams{Name: "Nightly", Prompt: "go", CronExpr: "0 9 * * *", ProviderID: provider.MockDriverID, ModelID: "model-0", Effort: protocol.EffortLow, PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	run, err := NewScheduler(e.st, e.eng).TriggerNow(t.Context(), auto.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.thread = run.ThreadID
	if got := e.settings(); got != "model-1 low  plan" {
		t.Errorf("the thread has %s", got)
	}
}
