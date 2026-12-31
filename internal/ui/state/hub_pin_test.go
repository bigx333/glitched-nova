package state

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// twoHubs is a backend whose hub changes once the first call's worker starts.
type twoHubs struct {
	BaseBackend
	active   string
	pinned   string
	back     *twoHubs
	onSwitch func()
	got      []string // hub and what it got
}

func (h *twoHubs) PinHub(shown HubProfileView) Backend { return &twoHubs{pinned: shown.ID, back: h} }

func (h *twoHubs) reach(what string) error {
	real := h
	if h.back != nil {
		real = h.back
	}
	if f := real.onSwitch; f != nil {
		real.onSwitch = nil
		f()
	}
	if h.back != nil && h.pinned != real.active {
		return ErrBackendUnavailable
	}
	real.got = append(real.got, real.active+" "+what)
	return nil
}

func (h *twoHubs) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	return h.reach("answer " + p.ID)
}

func (h *twoHubs) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, h.reach(p.Text)
}

func (h *twoHubs) Call(_ context.Context, method string, _, _ any) error { return h.reach(method) }

func (h *twoHubs) PressReplyAction(context.Context, string, string) (*protocol.ReplyActionPressResult, error) {
	return nil, h.reach("press")
}

// switchingState is on hub A, and moves to B between a tap and its worker.
func switchingState() (*twoHubs, *AppState) {
	hubs := &twoHubs{active: "A"}
	s := NewAppState(hubs)
	s.ActiveHub = HubProfileView{ID: "A"}
	s.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	hubs.onSwitch = func() { hubs.moveTo(s, "B") }
	return hubs, s
}

func (h *twoHubs) moveTo(s *AppState, hub string) {
	h.active = hub
	s.SwitchToHub(HubProfileView{ID: hub})
}

func TestMessageGoesToTheHubOfTheTap(t *testing.T) {
	atts := []protocol.Attachment{{ID: "a1", Filename: "plan.pdf"}}
	for name, running := range map[string]bool{"sent": false, "queued": true} {
		t.Run(name, func(t *testing.T) {
			hubs, s := switchingState()
			s.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "Ship it", AttachmentIDs: []string{"a1"}, Delivery: "queue"}, atts, running, true)
			if len(hubs.got) != 0 {
				t.Fatalf("another hub got %v", hubs.got)
			}
			if len(s.Unsent("th")) != 0 {
				t.Fatal("the other hub, which may have the same thread, offers to send it")
			}
			hubs.moveTo(s, "A")
			unsent := s.Unsent("th")
			if len(unsent) != 1 || unsent[0].Text != "Ship it" || len(unsent[0].Attachments) != 1 || unsent[0].CommandID == "" || unsent[0].MayHaveArrived {
				t.Fatalf("back on its hub, unsent = %+v", unsent)
			}
		})
	}
}

// A phone can restore messages that an older version kept without their hub.
func TestRestoredUnsentMessageGetsItsHub(t *testing.T) {
	hubs, s := switchingState()
	s.UnsentMessages = map[string][]UnsentMessage{"th": {{CommandID: "c", Text: "Mine"}}}
	hubs.moveTo(s, "B")
	if len(s.Unsent("th")) != 0 {
		t.Fatal("another hub offers it")
	}
	hubs.moveTo(s, "A")
	if len(s.Unsent("th")) != 1 {
		t.Fatal("it is lost")
	}
}

// watchingBackend looks at the state while the hub is asked.
type watchingBackend struct {
	BaseBackend
	look func()
}

func (b watchingBackend) Call(context.Context, string, any, any) error { b.look(); return nil }

func (b watchingBackend) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.look()
	return protocol.MessageSendResult{}, nil
}

// The hub knows none of the messages that show before it has saved them.
func TestMessagesThatWaitForTheHubAreUnsaved(t *testing.T) {
	qm := protocol.QueuedMessage{ID: "q1", ThreadID: "th", Text: "Later"}
	for name, act := range map[string]func(*AppState){
		"send": func(s *AppState) {
			s.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "a"}, nil, false, false)
		},
		"queue": func(s *AppState) {
			s.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "a"}, nil, true, false)
		},
		"send now": func(s *AppState) { s.SendQueuedNow("th", qm) },
	} {
		asked := false
		s := NewAppState(nil)
		s.Backend = watchingBackend{look: func() {
			asked = true
			if len(s.ActiveMessages["th"])+len(s.QueuedMessages["th"]) != 1 {
				t.Errorf("%s: nothing shows", name)
			}
			for _, m := range s.ActiveMessages["th"] {
				if IsSavedMessageID(m.ID) {
					t.Errorf("%s: %q counts as saved", name, m.ID)
				}
			}
			for _, m := range s.QueuedMessages["th"] {
				if IsSavedMessageID(m.ID) {
					t.Errorf("%s: %q counts as saved", name, m.ID)
				}
			}
		}}
		if act(s); !asked {
			t.Errorf("%s: the hub isn't asked", name)
		}
	}
	if IsSavedMessageID("") || !IsSavedMessageID("msg_1") {
		t.Error("wrong about plain IDs")
	}
}

func TestQueuedMessageActionsStayOnTheHubOfTheTap(t *testing.T) {
	qm := protocol.QueuedMessage{ID: "q1", ThreadID: "th", Text: "Later"}
	for name, act := range map[string]func(*AppState){
		"send now": func(s *AppState) { s.SendQueuedNow("th", qm) },
		"cancel":   func(s *AppState) { s.CancelQueued("th", "q1") },
		"retry":    func(s *AppState) { s.RetryWaiting("th", "q1") },
		"press":    func(s *AppState) { s.TriggerReplyAction("th", "act", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			hubs, s := switchingState()
			s.QueuedMessages["th"] = []protocol.QueuedMessage{qm}
			act(s)
			if len(hubs.got) != 0 {
				t.Fatalf("another hub got %v", hubs.got)
			}
		})
	}
}

func TestNewThreadGoesToTheHubOfTheTap(t *testing.T) {
	atts := []protocol.Attachment{{ID: "a1"}}
	hubs, s := switchingState()
	id := s.StartLaunch(protocol.LaunchStartParams{Title: "Go", Thread: &protocol.ThreadCreateParams{InitialPrompt: "Ship it"}}, atts...)
	if len(hubs.got) != 0 {
		t.Fatalf("another hub got %v", hubs.got)
	}
	s.ApplyLaunches(nil, time.Now())
	if s.PendingLaunch(id) != nil {
		t.Fatal("the other hub shows it")
	}

	s.SetConnection(ConnReconnecting)
	hubs.moveTo(s, "A")
	s.ApplyLaunches(nil, time.Now())
	pl := s.PendingLaunch(id)
	if pl == nil || !pl.Waiting || pl.InitialPrompt != "Ship it" || len(pl.Attachments) != 1 {
		t.Fatalf("back on its hub, launch = %+v", pl)
	}
	connect(s)
	if len(hubs.got) != 1 || hubs.got[0] != "A "+protocol.MethodLaunchStart {
		t.Fatalf("retried on %v", hubs.got)
	}
}

// The answer to a launch was lost in the switch, but its hub has it.
func TestLaunchThatItsHubHasIsNotShownAsFailed(t *testing.T) {
	hubs, s := switchingState()
	id := s.StartLaunch(protocol.LaunchStartParams{Title: "Go", Thread: &protocol.ThreadCreateParams{InitialPrompt: "Ship it"}})
	hubs.moveTo(s, "A")
	l := protocol.NewLaunch(protocol.LaunchStartParams{ID: id, Title: "Go", Thread: &protocol.ThreadCreateParams{InitialPrompt: "Ship it"}}, time.Now())
	l.Rev = 1
	s.ApplyLaunch(l) // newer than the list, which doesn't have it yet
	s.ApplyLaunches(nil, time.Now().Add(-time.Second))
	if pl := s.PendingLaunch(id); pl == nil || pl.Failed {
		t.Fatalf("launch = %+v", pl)
	}
}

func TestPinHubWithoutABackend(t *testing.T) {
	if _, err := NewAppState(nil).PinHub().SendMessage(t.Context(), protocol.MessageSendParams{}); !errors.Is(err, ErrBackendUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// An answer can hold a secret, which only the hub on screen may get.
func TestAnswerStaysOnItsHub(t *testing.T) {
	for _, switches := range []bool{false, true} {
		hub := &twoHubs{active: "a"}
		st := NewAppState(hub)
		st.ActiveHub.ID = "a"
		req := protocol.RuntimeRequest{ID: "r", ThreadID: "t", Kind: protocol.RequestKindEnvRequest, Status: protocol.RequestStatusPending, EnvFields: []protocol.EnvRequestField{{Key: "K"}}}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
		want := []string{"a answer r"}
		if switches {
			want = nil
			hub.onSwitch = func() {
				hub.active, st.ActiveHub.ID = "b", "b"
				st.ResetForHubSwitch()
				st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
			}
		}
		st.AnswerSecrets(req, protocol.EnvScopeThread, func(protocol.EnvRequestField) string { return "secret" })
		if !slices.Equal(hub.got, want) {
			t.Errorf("switched %v: the hubs got %q", switches, hub.got)
		}
		if n := len(st.PendingRequestsFor("t")); switches && (n != 1 || len(st.Toasts) != 0) {
			t.Errorf("the other hub has %d requests and says %+v", n, st.Toasts)
		}
	}
}

func (h *twoHubs) UpdateSettings(_ context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	return p, h.reach("settings " + p.WorktreeFolder)
}

func TestSettingsGoToTheHubTheyWereChangedOn(t *testing.T) {
	hubs, s := switchingState()
	told := false
	s.SavePreferencesThen(protocol.AppPreferences{WorktreeFolder: "/a"}, func(error) { told = true })
	if len(hubs.got) != 0 || told || len(s.Toasts) != 0 || s.hubPrefs != nil {
		t.Errorf("after the switch: B got %v, told %v, toasts %+v, known %+v", hubs.got, told, s.Toasts, s.hubPrefs)
	}
	var failed error
	s.SavePreferencesThen(s.Preferences, func(err error) { failed = err })
	if len(hubs.got) != 0 || !errors.Is(failed, ErrBackendUnavailable) {
		t.Errorf("before B said its settings: B got %v, told %v", hubs.got, failed)
	}
	s.ApplyHubPreferences(protocol.AppPreferences{}, s.PreferencesSeq())
	s.SavePreferencesThen(protocol.AppPreferences{WorktreeFolder: "/b"}, func(error) { told = true })
	if len(hubs.got) != 1 || hubs.got[0] != "B settings /b" || !told {
		t.Errorf("on B: got %v, told %v", hubs.got, told)
	}
}

// Whoever sees the next hub's ID sees its epoch too, and the other way round.
func TestHubIDAndEpochChangeTogether(t *testing.T) {
	s := NewAppState(&twoHubs{})
	s.ActiveHub = HubProfileView{}
	list := []HubProfileView{{ID: "A"}, {ID: "B"}}
	s.ApplyHubProfiles(list, "A")
	first := s.HubEpoch()
	if s.ActiveHub.ID != "A" || first != 0 {
		t.Fatalf("the first hub: %q in epoch %d", s.ActiveHub.ID, first)
	}

	// The list is read while the switch to B is on its way.
	s.applyHubList(list, first)
	if s.ActiveHub.ID != "A" || s.HubEpoch() != first {
		t.Fatalf("a list alone changed the hub: %q in epoch %d", s.ActiveHub.ID, s.HubEpoch())
	}
	// Nor does one without A, which is being removed.
	s.applyHubList(list[1:], first)
	if s.ActiveHub.ID != "A" || s.HubEpoch() != first || len(s.SavedHubs) != 1 || s.SavedHubs[0].Active {
		t.Fatalf("a list without it: %q in epoch %d, %+v", s.ActiveHub.ID, s.HubEpoch(), s.SavedHubs)
	}
	fresh := NewAppState(&twoHubs{}) // a phone that isn't connected to any
	fresh.ActiveHub = HubProfileView{}
	if fresh.applyHubList(list, 0); fresh.ActiveHub.ID != "" || len(fresh.SavedHubs) != 2 {
		t.Fatalf("a list chose %q", fresh.ActiveHub.ID)
	}
	inBetween := false
	s.OnThreadGone = func(string) { // called while the switch runs
		inBetween = true
		if s.ActiveHub.ID != "B" || s.HubEpoch() != first+1 {
			t.Errorf("in between: %q in epoch %d", s.ActiveHub.ID, s.HubEpoch())
		}
	}
	s.SwitchToHub(list[1])
	if !inBetween {
		t.Fatal("nothing looked in between")
	}
	s.ApplyHubProfiles(list, "B")
	if s.HubEpoch() != first+1 {
		t.Errorf("one switch, %d epochs", s.HubEpoch()-first)
	}

	// Whoever sets another ID without a switch begins an epoch as well.
	s.ApplyHubProfiles(list, "A")
	if s.ActiveHub.ID != "A" || s.HubEpoch() != first+2 {
		t.Errorf("%q in epoch %d", s.ActiveHub.ID, s.HubEpoch())
	}
}
