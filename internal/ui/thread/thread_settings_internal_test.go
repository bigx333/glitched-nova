package thread

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// pickyHub answers one thread.update after another: refuse says which it
// refuses, and meanwhile runs while the desktop waits for the first answer.
type pickyHub struct {
	state.BaseBackend
	refuse    func(n int) bool
	meanwhile func()
	n         int
}

func (h *pickyHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	n := h.n
	h.n++
	if f := h.meanwhile; f != nil {
		h.meanwhile = nil
		f()
	}
	if h.refuse(n) {
		return protocol.Thread{}, errors.New("not here")
	}
	return protocol.Thread{ID: p.ID}, nil
}

func settingsDesktop(t *testing.T, edit func(*protocol.Thread)) (*pickyHub, *state.AppState, *composerState, *ui.Tester) {
	t.Helper()
	hub := &pickyHub{refuse: func(int) bool { return false }}
	st := state.NewAppState(hub)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "a",
		Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high", "max"}},
		Models: []protocol.ModelInfo{
			{ID: "a", ProviderID: "claude", Enabled: true, Name: "Model A", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}},
			{ID: "b", ProviderID: "claude", Enabled: true, Name: "Model B"},
			{ID: "c", ProviderID: "claude", Enabled: true, Name: "Model C", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedUltrafast}},
		},
	}})
	th := protocol.Thread{
		ID: "th-1", ProviderID: "claude", ModelID: "a", Effort: protocol.EffortLow,
		Speed: protocol.ModelSpeedFast, PermissionMode: protocol.PermissionSupervised,
	}
	if edit != nil {
		edit(&th)
	}
	st.Threads = []protocol.Thread{th}
	// A Captain's roster has its own copy.
	st.CaptainRosters = map[string][]protocol.Thread{"cap": {th}}
	cs := newComposerStateFor(st, "th-1")
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Justify(s.End)).Children(func() {
			renderComposer(st, cs, composerOptions{KeyPrefix: "t", ThreadID: "th-1", OnSubmit: func(string) {}})
		})
	}, 900, 900)
	tt.Frame()
	return hub, st, cs, tt
}

// desktopSetting is one setting of a thread with two others to pick.
type desktopSetting struct {
	name, toast string
	pick        func(t *testing.T, cs *composerState, tt *ui.Tester, second bool)
	thread      func(th protocol.Thread) string
	composer    func(cs *composerState) string
	was         string
	picks       [2]string
}

func desktopSettings() []desktopSetting {
	click := func(open func(*composerState) *ui.Signal[bool], labels [2]string) func(*testing.T, *composerState, *ui.Tester, bool) {
		return func(t *testing.T, cs *composerState, tt *ui.Tester, second bool) {
			t.Helper()
			open(cs).Set(true)
			tt.Frame()
			label := labels[0]
			if second {
				label = labels[1]
			}
			if err := tt.Click(label); err != nil {
				t.Fatalf("click %q: %v", label, err)
			}
			tt.Frame()
		}
	}
	models := func(cs *composerState) *ui.Signal[bool] { return cs.ShowModelPop }
	access := func(cs *composerState) *ui.Signal[bool] { return cs.ShowAccessPop }
	return []desktopSetting{
		{"model", "The model was not changed", click(models, [2]string{"Model B", "Model C"}),
			func(th protocol.Thread) string { return fmt.Sprint(th.ProviderID, "/", th.ModelID, "/", th.Speed) },
			func(cs *composerState) string {
				return fmt.Sprint(cs.ProviderID.Peek(), "/", cs.ModelID.Peek(), "/", cs.Speed.Peek())
			},
			"claude/a/fast", [2]string{"claude/b/", "claude/c/"}},
		{"effort", "The effort was not changed",
			func(t *testing.T, cs *composerState, tt *ui.Tester, second bool) {
				t.Helper()
				cs.ShowModelPop.Set(true)
				tt.Frame()
				track, ok := tt.AccessByRole(ui.RoleSlider, "Effort")
				if !ok {
					t.Fatal("no effort slider")
				}
				if !track.Focused {
					// A click where the thumb is only takes the focus.
					at := float32(slices.Index(defaultEffortIDs, cs.Effort.Peek())) / 3
					b := track.Bounds
					tt.ClickAt(ui.Point{X: b.X + effortStopInset + (b.W-2*effortStopInset)*at, Y: b.Y + b.H/2})
				}
				key := ui.KeyRight
				if second {
					key = ui.KeyEnd
				}
				tt.Key(0, key)
				tt.Frame()
			},
			func(th protocol.Thread) string { return string(th.Effort) },
			func(cs *composerState) string { return string(cs.Effort.Peek()) },
			"low", [2]string{"medium", "max"}},
		{"speed", "The speed was not changed", click(models, [2]string{"Fast", "Superfast"}),
			func(th protocol.Thread) string { return string(th.Speed) },
			func(cs *composerState) string { return string(cs.Speed.Peek()) },
			"fast", [2]string{"", string(protocol.ModelSpeedUltrafast)}},
		{"access", "The access was not changed", click(access, [2]string{"Approve for me", "Full access"}),
			func(th protocol.Thread) string { return string(th.PermissionMode) },
			func(cs *composerState) string { return string(cs.PermissionMode.Peek()) },
			string(protocol.PermissionSupervised), [2]string{string(protocol.PermissionAutoEdit), string(protocol.PermissionFullAccess)}},
	}
}

func TestDesktopSettingsTheHubRefuses(t *testing.T) {
	for _, set := range desktopSettings() {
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
			t.Run(set.name+"/"+tc.name, func(t *testing.T) {
				hub, st, cs, tt := settingsDesktop(t, nil)
				hub.refuse = tc.refuse
				if tc.both {
					hub.meanwhile = func() { set.pick(t, cs, tt, true) }
				}
				set.pick(t, cs, tt, false)
				tt.Frame()
				want, sent := set.was, 1
				if tc.want >= 0 {
					want = set.picks[tc.want]
				}
				if tc.both {
					sent = 2
				}
				if got := set.thread(st.Threads[0]); got != want {
					t.Errorf("the thread has %q, want %q", got, want)
				}
				if got := set.thread(st.CaptainRosters["cap"][0]); got != want {
					t.Errorf("the roster has %q, want %q", got, want)
				}
				if got := set.composer(cs); got != want {
					t.Errorf("the composer has %q, want %q", got, want)
				}
				if got := hasToast(st, set.toast+" not here"); got != tc.wantToast {
					t.Errorf("error shown: %v, want %v (%+v)", got, tc.wantToast, st.Toasts)
				}
				if hub.n != sent {
					t.Errorf("%d changes sent, want %d", hub.n, sent)
				}
			})
		}
	}
}

// A thread can leave its model and effort to the composer's defaults. After a
// refusal it does so again, and the composer shows the ones it had.
func TestDesktopRefusedPickKeepsTheComposersOwn(t *testing.T) {
	for _, set := range desktopSettings()[:2] {
		t.Run(set.name, func(t *testing.T) {
			hub, st, cs, tt := settingsDesktop(t, func(th *protocol.Thread) {
				th.ModelID, th.Effort, th.Speed = "", "", ""
			})
			st.Preferences.DefaultProviderID, st.Preferences.DefaultModelID = "claude", "a"
			if cs.ModelID.Peek() != "a" || cs.Effort.Peek() != protocol.EffortMedium {
				t.Fatalf("the composer starts with %q and %q", cs.ModelID.Peek(), cs.Effort.Peek())
			}
			hub.refuse = func(int) bool { return true }
			// The composer takes over the pick before the answer.
			hub.meanwhile = func() { resolveComposerDefaults(cs, st, "th-1") }
			set.pick(t, cs, tt, true)
			tt.Frame()
			if th := st.Threads[0]; th.ModelID != "" || th.Effort != "" {
				t.Errorf("the thread has %q and %q, want neither", th.ModelID, th.Effort)
			}
			if cs.ModelID.Peek() != "a" || cs.Effort.Peek() != protocol.EffortMedium {
				t.Errorf("the composer has %q and %q", cs.ModelID.Peek(), cs.Effort.Peek())
			}
		})
	}
}

func TestDesktopPlanModeTheHubRefuses(t *testing.T) {
	hub, st, cs, tt := settingsDesktop(t, nil)
	hub.refuse = func(int) bool { return true }
	runBuiltinSlashCommand("/plan", st, cs, composerOptions{ThreadID: "th-1"})
	tt.Frame()
	for name, got := range map[string]protocol.PermissionMode{
		"thread": st.Threads[0].PermissionMode, "roster": st.CaptainRosters["cap"][0].PermissionMode, "composer": cs.PermissionMode.Peek(),
	} {
		if got != protocol.PermissionSupervised {
			t.Errorf("the %s has %q", name, got)
		}
	}
	if n := len(st.Toasts); n == 0 || st.Toasts[n-1].Title != "The access was not changed" {
		t.Errorf("the error is not the last toast: %+v", st.Toasts)
	}
}

// A project only shows once the hub took it.
func TestDesktopProjectTheHubRefuses(t *testing.T) {
	hub, st, cs, _ := settingsDesktop(t, func(th *protocol.Thread) { th.ProjectID = "proj-1" })
	hub.refuse = func(int) bool { return true }
	hub.meanwhile = func() {
		if got := st.Threads[0].ProjectID; got != "proj-1" {
			t.Errorf("the thread has %q before the answer", got)
		}
	}
	updateThreadWorkspace(st, cs, "th-1", "proj-2", "checkout", "", "")
	if got := st.Threads[0].ProjectID; got != "proj-1" {
		t.Errorf("the thread has %q", got)
	}
	if !hasToast(st, "Workspace update failed not here") {
		t.Errorf("no error: %+v", st.Toasts)
	}
}
