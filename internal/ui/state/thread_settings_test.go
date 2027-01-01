package state_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// heldBackend answers thread.update when the test says so.
type heldBackend struct {
	state.BaseBackend
	asked  chan protocol.ThreadUpdateParams
	answer chan error
}

func (b *heldBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.asked <- p
	return protocol.Thread{ID: p.ID}, <-b.answer
}

// Changes of a thread reach the hub one at a time, in the order they were
// made, so no answer can overtake another.
func TestThreadSettingsAreSentOneAtATime(t *testing.T) {
	refused := errors.New("no such worktree")
	for _, tc := range []struct {
		name    string
		answers [3]error
		want    string
		toasts  int
	}{
		{"all refused", [3]error{refused, refused, refused}, "p0", 3},
		{"only the first accepted", [3]error{nil, refused, refused}, "p1", 2},
		{"only the second accepted", [3]error{refused, nil, refused}, "p2", 2},
		{"only the last accepted", [3]error{refused, refused, nil}, "p3", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := &heldBackend{asked: make(chan protocol.ThreadUpdateParams, 3), answer: make(chan error)}
			st := state.NewAppState(be)
			applied := make(chan func(), 3)
			st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
			st.UpsertThread(protocol.Thread{ID: "t", ProjectID: "p0"})
			composer := protocol.Thread{ProjectID: "p0"}
			for _, id := range []string{"p1", "p2", "p3"} {
				st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", ProjectID: &id}, func(edit func(*protocol.Thread)) { edit(&composer) })
				if th, _ := st.FindThread("t"); th.ProjectID != id || composer.ProjectID != id {
					t.Fatalf("picked %s, shown %s and %s", id, th.ProjectID, composer.ProjectID)
				}
			}
			for i, err := range tc.answers {
				select {
				case p := <-be.asked:
					if want := []string{"p1", "p2", "p3"}[i]; *p.ProjectID != want {
						t.Fatalf("change %d is %s, want %s", i, *p.ProjectID, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("change %d was not sent", i)
				}
				if len(be.asked) != 0 {
					t.Fatal("two changes are with the hub at once")
				}
				be.answer <- err
				(<-applied)()
			}
			if th, _ := st.FindThread("t"); th.ProjectID != tc.want || composer.ProjectID != tc.want {
				t.Errorf("shown %s and %s, want %s", th.ProjectID, composer.ProjectID, tc.want)
			}
			if len(st.Toasts) != tc.toasts {
				t.Errorf("%d toasts, want %d", len(st.Toasts), tc.toasts)
			}
		})
	}
}

// queuedHub answers thread.update at once; before runs ahead of answer n.
type queuedHub struct {
	state.BaseBackend
	sent   []protocol.ThreadUpdateParams
	before []func()
	refuse map[int]bool
}

func (b *queuedHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	n := len(b.sent)
	b.sent = append(b.sent, p)
	if n < len(b.before) {
		b.before[n]()
	}
	if b.refuse[n] {
		return protocol.Thread{}, errors.New("refused")
	}
	return protocol.Thread{ID: p.ID}, nil
}

// An old list that comes while another setting waits is not what a later
// refusal goes back to.
func TestThreadSettingRefusedAfterAnOldList(t *testing.T) {
	be := &queuedHub{refuse: map[int]bool{2: true}}
	st := state.NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "t", Effort: protocol.EffortLow})
	pick := func(p protocol.ThreadUpdateParams) {
		p.ID = "t"
		st.ChangeThreadSettings(p, func(func(*protocol.Thread)) {})
	}
	effort := func(e protocol.ReasoningEffort) func() {
		return func() { pick(protocol.ThreadUpdateParams{Effort: &e}) }
	}
	project := "p1"
	be.before = []func(){
		func() { pick(protocol.ThreadUpdateParams{ProjectID: &project}) },
		func() {
			st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.Effort = protocol.EffortLow })
			effort(protocol.EffortMax)()
		},
	}
	effort(protocol.EffortHigh)()
	if th, _ := st.FindThread("t"); th.Effort != protocol.EffortHigh || len(be.sent) != 3 {
		t.Errorf("effort %q after %d changes, want high as the hub has", th.Effort, len(be.sent))
	}
}

// A speed belongs to the model shown when it was picked. It isn't sent when
// the thread ends up with another one.
func TestThreadSpeedFollowsItsModel(t *testing.T) {
	for _, tc := range []struct {
		name            string
		refused, synced bool // synced: a list shows the old model again before the speed is picked
		sent            int
		model, speed    string
	}{
		{"its model accepted", false, false, 2, "b", "fast"},
		{"its model refused", true, false, 1, "a", "standard"},
		{"the old model's, new one refused", true, true, 2, "a", "fast"},
		{"the old model's, new one accepted", false, true, 1, "b", "standard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be := &queuedHub{refuse: map[int]bool{0: tc.refused}}
			st := state.NewAppState(be)
			st.UpsertThread(protocol.Thread{ID: "t", ModelID: "a", Speed: "standard"})
			composer := protocol.Thread{ModelID: "a", Speed: "standard"}
			pick := func(p protocol.ThreadUpdateParams) {
				p.ID = "t"
				st.ChangeThreadSettings(p, func(edit func(*protocol.Thread)) { edit(&composer) })
			}
			model, speed := "b", protocol.ModelSpeed("fast")
			be.before = []func(){func() {
				if tc.synced {
					st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.ModelID = "a" })
				}
				pick(protocol.ThreadUpdateParams{Speed: &speed})
			}}
			pick(protocol.ThreadUpdateParams{ModelID: &model})
			if th, _ := st.FindThread("t"); th.ModelID != tc.model || string(th.Speed) != tc.speed || len(be.sent) != tc.sent {
				t.Errorf("%s at %s after %d changes, want %s at %s after %d", th.ModelID, th.Speed, len(be.sent), tc.model, tc.speed, tc.sent)
			}
			if composer.ModelID != tc.model || string(composer.Speed) != tc.speed {
				t.Errorf("the composer has %s at %s, want %s at %s", composer.ModelID, composer.Speed, tc.model, tc.speed)
			}
		})
	}
}

// The composer can still have another model than the thread. A speed picked for
// that one isn't sent either.
func TestThreadSpeedIgnoresTheComposersModel(t *testing.T) {
	be := &queuedHub{refuse: map[int]bool{0: true}}
	st := state.NewAppState(be)
	st.UpsertThread(protocol.Thread{ID: "t", ModelID: "a", Speed: "standard"})
	composer := protocol.Thread{ModelID: "b", Speed: "standard"}
	pick := func(p protocol.ThreadUpdateParams) {
		p.ID = "t"
		st.ChangeThreadSettings(p, func(edit func(*protocol.Thread)) { edit(&composer) })
	}
	model, speed := "c", protocol.ModelSpeed("fast")
	be.before = []func(){func() {
		st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.ModelID = "b" })
		pick(protocol.ThreadUpdateParams{Speed: &speed})
	}}
	pick(protocol.ThreadUpdateParams{ModelID: &model})
	if th, _ := st.FindThread("t"); len(be.sent) != 1 || th.Speed != "standard" {
		t.Errorf("%d changes sent, the thread is at %s", len(be.sent), th.Speed)
	}
}

type accessHub struct {
	heldBackend
	sent chan protocol.MessageSendParams
}

func (b *accessHub) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent <- p
	return protocol.MessageSendResult{}, nil
}

// A message names no access, as what is shown may be older than another app's
// change. It goes behind the user's own change, however the hub answers that.
func TestMessageWaitsForAnAccessChange(t *testing.T) {
	const full, asks, plan = protocol.PermissionFullAccess, protocol.PermissionSupervised, protocol.PermissionPlan
	for name, answer := range map[string]error{"saved": nil, "refused": errors.New("refused"), "hub left": nil} {
		t.Run(name, func(t *testing.T) {
			be := &accessHub{heldBackend{asked: make(chan protocol.ThreadUpdateParams, 3), answer: make(chan error)}, make(chan protocol.MessageSendParams, 1)}
			st := state.NewAppState(be)
			applied := make(chan func(), 3)
			st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
			st.UpsertThread(protocol.Thread{ID: "t", PermissionMode: full})
			post := func() {
				st.PostMessage(protocol.MessageSendParams{ThreadID: "t", Text: "hi", PermissionMode: full}, nil, false, true)
			}
			wantSent := func(when string) {
				t.Helper()
				select {
				case p := <-be.sent:
					if p.PermissionMode != "" {
						t.Errorf("%s the message says %q", when, p.PermissionMode)
					}
				default:
					t.Fatalf("%s the message was not sent", when)
				}
			}
			post()
			wantSent("before a change")
			pick := func(p protocol.ThreadUpdateParams) {
				p.ID = "t"
				st.ChangeThreadSettings(p, func(func(*protocol.Thread)) {})
			}
			effort := protocol.EffortHigh
			for _, mode := range []protocol.PermissionMode{plan, asks} {
				pick(protocol.ThreadUpdateParams{PermissionMode: &mode})
			}
			pick(protocol.ThreadUpdateParams{Effort: &effort})
			post()
			if name == "hub left" {
				<-be.asked
				be.answer <- nil
				st.ResetForHubSwitch()
				(<-applied)()
				wantSent("on another hub")
				return
			}
			for range 2 {
				if len(be.sent) != 0 {
					t.Fatal("the message overtook the change")
				}
				<-be.asked
				be.answer <- answer
				(<-applied)()
			}
			wantSent("after the change") // It doesn't wait for the effort.
			want := map[bool]protocol.PermissionMode{true: asks, false: full}[answer == nil]
			if th, _ := st.FindThread("t"); th.PermissionMode != want || (answer != nil) != (len(st.Toasts) == 2) {
				t.Errorf("shown %q with %d toasts", th.PermissionMode, len(st.Toasts))
			}
			<-be.asked
			be.answer <- nil
			(<-applied)()
		})
	}
}

// planMachine is the machine of a thread, which begins plan mode once.
type planMachine struct {
	heldBackend
	th protocol.Thread
}

func (b *planMachine) UpdateThread(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	if _, err := b.heldBackend.UpdateThread(ctx, p); err != nil {
		return protocol.Thread{}, err
	}
	switch in := b.th.PermissionMode == protocol.PermissionPlan; {
	case p.LeavePlan == nil && !in:
		b.th.PermissionMode, b.th.PlanEntry = *p.PermissionMode, *p.PlanEntry
	case p.LeavePlan != nil && in && *p.LeavePlan == b.th.PlanEntry:
		b.th.PermissionMode, b.th.PlanEntry = "", ""
	}
	return b.th, nil
}

// Plan mode can be ended before the hub has answered its start. That ends what
// the user began here, not what another app began just before.
func TestPlanModeEndedBeforeItsStartIsAnswered(t *testing.T) {
	const theirs = "theirs"
	plan, ask := protocol.PermissionPlan, protocol.PermissionSupervised
	for name, c := range map[string]struct {
		other   bool
		answers [4]error
		want    protocol.PermissionMode
	}{
		"alone":              {},
		"another app first":  {other: true, want: plan},
		"the starts refused": {answers: [4]error{errors.New("no"), nil, errors.New("no"), nil}},
		"the last refused":   {answers: [4]error{nil, nil, nil, errors.New("no")}, want: plan},
	} {
		be := &planMachine{heldBackend{asked: make(chan protocol.ThreadUpdateParams, 4), answer: make(chan error, 4)}, protocol.Thread{ID: "t"}}
		st := state.NewAppState(be)
		applied := make(chan func(), 4)
		st.SetAsyncDispatchForTest(func(fn func()) { applied <- fn })
		st.UpsertThread(be.th)
		if c.other {
			be.th.PermissionMode, be.th.PlanEntry = plan, theirs
		}
		for _, id := range []string{"1", "2"} {
			view := func(func(*protocol.Thread)) {}
			st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &plan, PlanEntry: &id}, view)
			th, _ := st.FindThread("t")
			entry := th.PlanEntry
			if entry != id {
				t.Errorf("%s: it shows entry %q, want %q", name, entry, id)
			}
			st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &ask, LeavePlan: &entry}, view)
		}
		for _, err := range c.answers {
			<-be.asked
			be.answer <- err
			(<-applied)()
		}
		if th, _ := st.FindThread("t"); th.PermissionMode != c.want || th.PermissionMode != be.th.PermissionMode || th.PlanEntry != be.th.PlanEntry {
			t.Errorf("%s: shown %q, %q; the machine has %q, %q", name, th.PermissionMode, th.PlanEntry, be.th.PermissionMode, be.th.PlanEntry)
		}
		if c.other && be.th.PlanEntry != theirs {
			t.Errorf("%s: it has entry %q", name, be.th.PlanEntry)
		}
	}
}

func TestOlderMachineDoesNotConfirmLowerAccess(t *testing.T) {
	hub := &queuedHub{}
	st := state.NewAppState(hub)
	th := protocol.Thread{ID: "t", HostID: "old", ActiveRunID: "first", DefaultAccess: protocol.PermissionFullAccess}
	st.UpsertThread(th)
	hub.before = []func(){func() {
		if st.AccessNotice("t") == "" {
			t.Fatal("a pending change looked active")
		}
	}}
	ask := protocol.PermissionSupervised
	st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &ask}, func(func(*protocol.Thread)) {})
	th.PermissionMode = ask
	st.ShowThreads([]protocol.Thread{th})
	if got := st.AccessNotice("t"); got != "Live access unknown until next turn." {
		t.Fatalf("after refresh: %q", got)
	}
	phone := state.NewAppState(&queuedHub{})
	phone.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
	th.ProviderID = "p"
	for _, host := range []string{"old", ""} {
		th.HostID = host
		phone.ShowThreads([]protocol.Thread{th})
		if got := phone.AccessNotice("t"); got != "" || !phone.CanSteer("t", "p", host) {
			t.Fatalf("reconnected to %q: %q", host, got)
		}
	}
	th.ActiveRunID, th.LivePermissionMode = "second", ask
	st.ShowThreads([]protocol.Thread{th})
	if got := st.AccessNotice("t"); got != "" {
		t.Fatalf("next turn: %q", got)
	}
}

// Once this app sees a reduction, picking the previous setting again
// cannot confirm what access the old machine is actually using.
func TestUnknownLiveAccessSurvivesMorePicks(t *testing.T) {
	for _, host := range []string{"", "sandbox"} {
		st := state.NewAppState(&queuedHub{})
		st.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
		th := protocol.Thread{ID: "t", HostID: host, ProviderID: "p", ActiveRunID: "full-run", PermissionMode: protocol.PermissionSupervised}
		st.ShowThreads([]protocol.Thread{th})
		for _, pick := range []protocol.PermissionMode{protocol.PermissionPlan, protocol.PermissionSupervised} {
			st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &pick}, func(func(*protocol.Thread)) {})
			th.PermissionMode = pick
			st.ShowThreads([]protocol.Thread{th})
			if got := st.AccessNotice(th.ID); got != "Live access unknown until next turn." || st.CanSteer(th.ID, "p", host) {
				t.Errorf("%q after picking %s: notice %q, can steer %t", host, pick, got, st.CanSteer(th.ID, "p", host))
			}
		}
		th.LivePermissionMode = protocol.PermissionSupervised
		st.ShowThreads([]protocol.Thread{th})
		if st.AccessNotice(th.ID) != "" || !st.CanSteer(th.ID, "p", host) {
			t.Fatal("a real confirmation did not lift the warning")
		}
	}
}

func TestOlderHubWarnsOnlyForAnObservedReduction(t *testing.T) {
	st := state.NewAppState(&queuedHub{})
	st.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
	th := protocol.Thread{ID: "t", ProviderID: "p", ActiveRunID: "one", PermissionMode: protocol.PermissionSupervised}
	check := func(warn bool) {
		t.Helper()
		st.ShowThreads([]protocol.Thread{th})
		if note := st.AccessNotice(th.ID); (note != "") != warn || st.CanSteer(th.ID, "p", "") == warn {
			t.Fatalf("run %s, setting %s: notice %q, steer %t", th.ActiveRunID, th.PermissionMode, note, st.CanSteer(th.ID, "p", ""))
		}
	}
	check(false) // Joining a turn on another device reveals no change.
	th.PermissionMode = protocol.PermissionFullAccess
	check(false)
	th.PermissionMode = protocol.PermissionSupervised
	check(true)
	check(true)
	th.ActiveRunID = "two"
	check(false)
}

func TestOlderHubRefusedReductionDoesNotBlockSteering(t *testing.T) {
	st := state.NewAppState(&queuedHub{refuse: map[int]bool{0: true}})
	st.UpsertThread(protocol.Thread{ID: "t", ActiveRunID: "r", PermissionMode: protocol.PermissionFullAccess})
	mode := protocol.PermissionSupervised
	st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &mode}, func(func(*protocol.Thread)) {})
	if note := st.AccessNotice("t"); note != "" {
		t.Fatal(note)
	}
}

func TestOlderHubReductionWhileAnotherPickWaits(t *testing.T) {
	hub := &queuedHub{}
	st := state.NewAppState(hub)
	st.UpsertThread(protocol.Thread{ID: "t", ActiveRunID: "r", PermissionMode: protocol.PermissionSupervised})
	pick := func(mode protocol.PermissionMode) {
		st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &mode}, func(func(*protocol.Thread)) {})
	}
	hub.before = []func(){func() { pick(protocol.PermissionSupervised) }}
	pick(protocol.PermissionPlan)
	if st.AccessNotice("t") == "" {
		t.Fatal("a later pick hid an accepted reduction")
	}
}
