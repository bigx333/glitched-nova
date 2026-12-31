package mobile

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// pickyHub answers one thread.update after another: refuse says which it
// refuses, and meanwhile runs while the phone waits for the first answer.
type pickyHub struct {
	*mockMobileBackend
	refuse    func(n int) bool
	meanwhile func()
	n         int
}

func (h *pickyHub) UpdateThread(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	n := h.n
	h.n++
	if f := h.meanwhile; f != nil {
		h.meanwhile = nil
		f()
	}
	if h.refuse(n) {
		return protocol.Thread{}, errors.New("not here")
	}
	return h.mockMobileBackend.UpdateThread(ctx, p)
}

// phoneSetting is one setting of a thread with two others to pick.
type phoneSetting struct {
	name, toast string
	pick        func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester, second bool)
	thread      func(th protocol.Thread) string
	draft       func(sh *Shell) string
	was         string
	picks       [2]string
}

// phoneSettings taps the choices in their sheets, except for the effort and
// for projects, whose sheet closes over the thread it was opened for.
func phoneSettings() []phoneSetting {
	tapIn := func(open func(*Shell), labels [2]string) func(*testing.T, *state.AppState, *Shell, *ui.Tester, bool) {
		return func(t *testing.T, _ *state.AppState, sh *Shell, tt *ui.Tester, second bool) {
			t.Helper()
			open(sh)
			sh.touch()
			advanceFrames(tt, 600*time.Millisecond)
			label := labels[0]
			if second {
				label = labels[1]
			}
			tapByLabel(t, tt, label)
		}
	}
	models := func(sh *Shell) { sh.ModelSheetOpen = true; sh.modelSheetSig.Set(true) }
	access := func(sh *Shell) { sh.AccessSheetOpen = true; sh.accessSheetSig.Set(true) }
	return []phoneSetting{
		{"model", "The model was not changed", tapIn(models, [2]string{"Model B", "Model C"}),
			func(th protocol.Thread) string { return fmt.Sprint(th.ProviderID, "/", th.ModelID, "/", th.Speed) },
			func(sh *Shell) string {
				return fmt.Sprint(sh.DraftProviderID, "/", sh.DraftModelID, "/", sh.DraftSpeed)
			},
			"claude/a/fast", [2]string{"claude/b/", "claude/c/"}},
		{"effort", "The effort was not changed",
			// The hub answers inside a pick here, and a slider takes no second
			// one until its press is done. TestPhoneEffortSliderTheHubRefuses
			// uses the slider.
			func(_ *testing.T, st *state.AppState, sh *Shell, _ *ui.Tester, second bool) {
				level := protocol.EffortHigh
				if second {
					level = protocol.EffortMax
				}
				th, _ := chatThread(st, sh.currentChatThreadID(st))
				changeThreadSettings(st, sh, th, protocol.ThreadUpdateParams{Effort: &level})
			},
			func(th protocol.Thread) string { return string(th.Effort) },
			func(sh *Shell) string { return string(sh.DraftEffort) },
			"low", [2]string{"high", "max"}},
		{"speed", "The speed was not changed", tapIn(models, [2]string{"Fast", "Superfast"}),
			func(th protocol.Thread) string { return string(th.Speed) },
			func(sh *Shell) string { return string(sh.DraftSpeed) },
			"fast", [2]string{"", string(protocol.ModelSpeedUltrafast)}},
		{"access", "The access was not changed", tapIn(access, [2]string{
			"Auto-accept edits, Edit files without asking; other actions may still ask",
			"Full access, Run commands and edit files without asking"}),
			func(th protocol.Thread) string { return string(th.PermissionMode) },
			func(sh *Shell) string { return string(sh.DraftPermission) },
			string(protocol.PermissionSupervised), [2]string{string(protocol.PermissionAutoEdit), string(protocol.PermissionFullAccess)}},
		{"project", "The project was not changed",
			func(_ *testing.T, st *state.AppState, sh *Shell, _ *ui.Tester, second bool) {
				id := "proj-2"
				if second {
					id = "proj-3"
				}
				selectProjectFromSheet(st, sh, &st.Threads[0], protocol.Project{ID: id})
			},
			func(th protocol.Thread) string { return th.ProjectID },
			func(sh *Shell) string { return sh.DraftProjectID },
			"proj-1", [2]string{"proj-2", "proj-3"}},
	}
}

func settingsPhone(t *testing.T) (*pickyHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be, st, sh, tt := busyPhone(t, true, "")
	hub := &pickyHub{mockMobileBackend: be, refuse: func(int) bool { return false }}
	st.Backend = hub
	st.Models = []protocol.ModelInfo{
		{ID: "a", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model A", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}},
		{ID: "b", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model B"},
		{ID: "c", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model C", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedUltrafast}},
	}
	th := &st.Threads[0]
	th.ProviderID, th.ModelID, th.Speed, th.Effort = "claude", "a", protocol.ModelSpeedFast, protocol.EffortLow
	th.PermissionMode, th.ProjectID = protocol.PermissionSupervised, "proj-1"
	// A Captain's roster has its own copy.
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {*th}}
	sh.openThread(st, "th-1")
	tt.Resize(390, 1400)
	advanceFrames(tt, 200*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneComposerOutsideLists(t *testing.T) {
	be, st, sh, tt := settingsPhone(t)
	st.Preferences.DefaultModelID = "b"
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	st.CaptainRosters = nil
	hub := &archiveBackend{be.mockMobileBackend, protocol.Thread{ID: "th-1", ProviderID: "claude", UpdatedAt: st.Threads[0].UpdatedAt,
		ModelID: "c", Effort: protocol.EffortHigh, Speed: protocol.ModelSpeedUltrafast, PermissionMode: protocol.PermissionFullAccess}}
	st.Backend = hub
	refresh := func() {
		st.ShowThreads(nil)
		st.RefreshOpenThreads()
		advanceFrames(tt, 200*time.Millisecond)
	}
	refresh()
	sh.takeSettings(st, hub.th.ID)
	findRect(t, tt, "Access Full access")
	if !tt.HasText("Model C") {
		t.Fatalf("model missing: %q", tt.Texts())
	}
	hub.th.ModelID, hub.th.Speed, hub.th.PermissionMode = "a", protocol.ModelSpeedStandard, protocol.PermissionAutoEdit
	refresh()
	findRect(t, tt, "Access Auto-accept edits")
	if !tt.HasText("Model A") {
		t.Fatalf("model did not change: %q", tt.Texts())
	}
	typeDraft(tt, sh, "Hello")
	tapByLabel(t, tt, "Send message")
	// The hub uses the chat's own access. The phone sends no override.
	if len(be.sent) != 1 || be.sent[0].ModelID != "a" || be.sent[0].Speed != protocol.ModelSpeedStandard || be.sent[0].PermissionMode != "" {
		t.Fatalf("sent %+v", be.sent)
	}
}

func TestPhoneSettingsTheHubRefuses(t *testing.T) {
	for _, set := range phoneSettings() {
		for _, tc := range []struct {
			name      string
			both      bool
			refuse    func(n int) bool
			want      int // index in picks, or -1 for what it was
			wantToast bool
		}{
			{"accepted", false, func(int) bool { return false }, 0, false},
			{"refused", false, func(int) bool { return true }, -1, true},
			{"both refused", true, func(int) bool { return true }, -1, true},
			{"second refused", true, func(n int) bool { return n == 1 }, 0, true},
			{"first refused", true, func(n int) bool { return n == 0 }, 1, true},
			{"both accepted", true, func(int) bool { return false }, 1, false},
		} {
			if set.name == "project" && tc.name == "refused" {
				continue // TestPhoneProjectChangeTheHubRefuses
			}
			t.Run(set.name+"/"+tc.name, func(t *testing.T) {
				hub, st, sh, tt := settingsPhone(t)
				hub.refuse = tc.refuse
				if tc.both {
					hub.meanwhile = func() { set.pick(t, st, sh, tt, true) }
				}
				set.pick(t, st, sh, tt, false)
				advanceFrames(tt, 200*time.Millisecond)
				want := set.was
				if tc.want >= 0 {
					want = set.picks[tc.want]
				}
				if got := set.thread(st.Threads[0]); got != want {
					t.Errorf("the thread has %q, want %q", got, want)
				}
				if got := set.thread(st.CaptainRosters["cap"][0]); got != want {
					t.Errorf("the roster has %q, want %q", got, want)
				}
				if got := set.draft(sh); got != want {
					t.Errorf("the composer has %q, want %q", got, want)
				}
				if got := hasToast(st, set.toast); got != tc.wantToast {
					t.Errorf("error shown: %v, want %v (%+v)", got, tc.wantToast, st.Toasts)
				}
			})
		}
	}
}

// The slider goes back to the thread's effort, and takes another pick.
func TestPhoneEffortSliderTheHubRefuses(t *testing.T) {
	hub, st, sh, tt := settingsPhone(t)
	hub.refuse = func(n int) bool { return n == 0 }
	sh.ModelSheetOpen = true
	sh.modelSheetSig.Set(true)
	advanceFrames(tt, 600*time.Millisecond)
	slider, _ := tt.AccessByRole(ui.RoleSlider, "Effort")
	was, levels := slider.Description, len(thread.EffortChoices(st, "", "claude", "a"))
	pickEffort(t, tt, 2, levels)
	advanceFrames(tt, 600*time.Millisecond)
	if a, _ := tt.AccessByRole(ui.RoleSlider, "Effort"); hub.n != 1 || a.Description != was || st.Threads[0].Effort != protocol.EffortLow || !hasToast(st, "The effort was not changed") {
		t.Fatalf("%d sent, slider at %q, was %q, thread %q, toasts %+v", hub.n, a.Description, was, st.Threads[0].Effort, st.Toasts)
	}
	pickEffort(t, tt, levels-1, levels)
	advanceFrames(tt, 600*time.Millisecond)
	if a, _ := tt.AccessByRole(ui.RoleSlider, "Effort"); st.Threads[0].Effort != protocol.EffortMax || a.Description != thread.EffortLabel(protocol.EffortMax) {
		t.Fatalf("then: slider at %q, thread %q", a.Description, st.Threads[0].Effort)
	}
}

// Another hub can have a thread with the same ID. Neither the answer nor a
// pick that still waited may reach it.
func TestPhoneSettingsAnsweredByAPreviousHub(t *testing.T) {
	for _, set := range phoneSettings() {
		t.Run(set.name, func(t *testing.T) {
			hub, st, sh, tt := settingsPhone(t)
			hub.refuse = func(int) bool { return true }
			hub.meanwhile = func() {
				shown := st.Threads[0]
				set.pick(t, st, sh, tt, true)
				st.ResetForHubSwitch()
				st.Threads = []protocol.Thread{shown}
				st.Toasts = nil
			}
			set.pick(t, st, sh, tt, false)
			if got := set.thread(st.Threads[0]); got != set.picks[0] {
				t.Errorf("the new hub's thread has %q, want %q", got, set.picks[0])
			}
			if len(st.Toasts) != 0 {
				t.Errorf("toasts %+v", st.Toasts)
			}
			if hub.n != 1 {
				t.Errorf("%d changes sent, want 1", hub.n)
			}
		})
	}
}

// A new chat takes what is picked without asking the hub, and keeps it when
// the hub refuses the same for the thread left behind.
func TestPhoneSettingsOfANewChat(t *testing.T) {
	for _, set := range phoneSettings() {
		t.Run(set.name, func(t *testing.T) {
			hub, st, sh, tt := settingsPhone(t)
			hub.refuse = func(int) bool { return true }
			st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "claude", "a" // It has the speeds.
			pickNew := func(second bool) {
				if set.name == "project" {
					selectProjectFromSheet(st, sh, nil, protocol.Project{ID: set.picks[map[bool]int{true: 1}[second]]})
					return
				}
				set.pick(t, st, sh, tt, second)
			}
			sh.startNewThread(st)
			advanceFrames(tt, 200*time.Millisecond)
			pickNew(true)
			if got := set.draft(sh); got != set.picks[1] {
				t.Errorf("the new chat has %q, want %q", got, set.picks[1])
			}
			if hub.n != 0 || len(st.Toasts) != 0 {
				t.Errorf("%d changes sent, toasts %+v", hub.n, st.Toasts)
			}

			sh.openThread(st, "th-1")
			advanceFrames(tt, 200*time.Millisecond)
			hub.meanwhile = func() {
				sh.startNewThread(st)
				advanceFrames(tt, 200*time.Millisecond)
				pickNew(false)
			}
			set.pick(t, st, sh, tt, false)
			if got := set.draft(sh); got != set.picks[0] {
				t.Errorf("the new chat has %q after a refusal, want %q", got, set.picks[0])
			}
			if got := set.thread(st.Threads[0]); got != set.was {
				t.Errorf("the thread has %q, want %q", got, set.was)
			}
		})
	}
}

// A speed picked for a model goes when the hub refuses that model: the one the
// thread keeps may not have it.
func TestPhoneSpeedPickedForARefusedModel(t *testing.T) {
	hub, st, sh, tt := settingsPhone(t)
	settings := phoneSettings()
	hub.refuse = func(n int) bool { return n == 0 }
	hub.meanwhile = func() { settings[2].pick(t, st, sh, tt, true) }
	settings[0].pick(t, st, sh, tt, true)
	if got, want := settings[0].thread(st.Threads[0]), "claude/a/fast"; got != want || settings[0].draft(sh) != want || hub.n != 1 {
		t.Errorf("the thread has %q, the composer %q, want %q; %d changes sent", got, settings[0].draft(sh), want, hub.n)
	}
}

// What a sync brings while the hub decides is newer than what was there when
// the pick was made.
func TestPhoneSettingsSyncedWhileTheHubDecides(t *testing.T) {
	hub, st, sh, tt := settingsPhone(t)
	set := phoneSettings()[1]
	hub.refuse = func(int) bool { return true }
	hub.meanwhile = func() {
		st.Threads[0].Effort = protocol.EffortMedium
		st.CaptainRosters["cap"][0].Effort = protocol.EffortMedium
		set.pick(t, st, sh, tt, true)
	}
	set.pick(t, st, sh, tt, false)
	if got := set.thread(st.Threads[0]); got != "medium" {
		t.Errorf("the thread has %q, want medium", got)
	}
}

// A list the hub read before it took the last pick doesn't undo that pick.
func TestPhoneOldThreadListDoesNotUndoAPick(t *testing.T) {
	for _, tc := range []struct {
		name string
		old  protocol.ReasoningEffort
		last bool // the hub takes the second pick
		want string
	}{
		{"first pick, then accepted", protocol.EffortHigh, true, "max"},
		{"from before both, then accepted", protocol.EffortLow, true, "max"},
		{"from before both, then refused", protocol.EffortLow, false, "high"},
		{"another device's change", protocol.EffortMedium, true, "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, st, sh, tt := settingsPhone(t)
			set := phoneSettings()[1]
			hub.meanwhile = func() { set.pick(t, st, sh, tt, true) }
			hub.refuse = func(n int) bool {
				if n == 1 {
					st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.Effort = tc.old })
				}
				return n == 1 && !tc.last
			}
			set.pick(t, st, sh, tt, false)
			if got := set.thread(st.Threads[0]); got != tc.want {
				t.Errorf("the thread has %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPhonePickerListsFavoritesFirst(t *testing.T) {
	_, st, sh, tt := settingsPhone(t)
	sh.ModelSheetOpen = true
	sh.modelSheetSig.Set(true)
	sh.touch()
	advanceFrames(tt, 600*time.Millisecond)
	st.Models[2].Favorite = true
	st.Touch(state.DomainData)
	tt.Frame()
	c, a := findRect(t, tt, "Model C"), findRect(t, tt, "Model A")
	if c.Y >= a.Y {
		t.Errorf("C is at %v, A at %v", c.Y, a.Y)
	}
}

func TestPhonePickerSaysThatAntigravityIsNotSignedIn(t *testing.T) {
	_, st, sh, tt := settingsPhone(t)
	st.Hosts = append(st.Hosts, protocol.Host{ID: "sb", Name: "Box", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline})
	st.Threads[0].HostID = "sb"
	st.SetHostProviders("sb", []protocol.ProviderInfo{{ID: "claude", Available: true, Authenticated: true}, {ID: "antigravity", Available: true}})
	sh.ModelSheetOpen = true
	sh.modelSheetSig.Set(true)
	sh.touch()
	advanceFrames(tt, 600*time.Millisecond)
	const note = "Antigravity isn't signed in on this sandbox"
	if tt.HasText(note) {
		t.Error("the note is there before Antigravity is chosen")
	}
	sh.modelFamily.Set("antigravity")
	tt.Frame()
	tt.Frame()
	if !tt.HasText(note) || !tt.HasText("The hub's sign-in isn't shared with sandboxes. Run agy acp --login in this sandbox's terminal.") {
		t.Errorf("no note; texts = %q", tt.Texts())
	}
}
