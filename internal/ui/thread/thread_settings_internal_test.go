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
	th := protocol.Thread{ID: p.ID}
	if p.PermissionMode != nil {
		th.PermissionMode = *p.PermissionMode
	}
	return th, nil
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
			{ID: "a", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model A", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast}},
			{ID: "b", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model B"},
			{ID: "c", ProviderID: "claude", Enabled: true, SupportsEffort: true, Name: "Model C", Speeds: []protocol.ModelSpeed{protocol.ModelSpeedUltrafast}},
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
	t.Cleanup(tt.Close)
	tt.Frame()
	return hub, st, cs, tt
}

func TestDesktopComposerOutsideLists(t *testing.T) {
	_, st, cs, tt := settingsDesktop(t, nil)
	st.Preferences.DefaultModelID = "a"
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	st.CaptainRosters = nil
	st.ShowThreads(nil)
	th := protocol.Thread{ID: "th-1", ProviderID: "claude", ModelID: "b", Effort: protocol.EffortHigh,
		PermissionMode: protocol.PermissionFullAccess, HostID: "vm", WorktreePath: "/work"}
	st.ReopenedIs(th)
	check := func(cs *composerState) {
		t.Helper()
		p := threadSendParams(st, cs, th.ID, "")
		if p.ProviderID != th.ProviderID || p.ModelID != th.ModelID || p.Effort != th.Effort || cs.PermissionMode.Peek() != th.PermissionMode {
			t.Errorf("composer has %s/%s, %s, %s", p.ProviderID, p.ModelID, p.Effort, cs.PermissionMode.Peek())
		}
		if host, root := ChatFolder(st, th.ID, "", ""); host != th.HostID || root != th.WorktreePath {
			t.Errorf("composer uses %q on %q", root, host)
		}
	}
	check(newComposerStateFor(st, th.ID))
	tt.Frame()
	check(cs)
	th.ModelID, th.PermissionMode = "c", protocol.PermissionAutoEdit
	st.NoteArchived(th) // A change from another window, still outside the lists.
	tt.Frame()
	check(cs)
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
		{"access", "The access was not changed", click(access, [2]string{"Auto-accept edits", "Full access"}),
			func(th protocol.Thread) string { return string(th.PermissionMode) },
			func(cs *composerState) string { return string(cs.PermissionMode.Peek()) },
			string(protocol.PermissionSupervised), [2]string{string(protocol.PermissionAutoEdit), string(protocol.PermissionFullAccess)}},
	}
}

func TestDesktopSettingsTheHubRefuses(t *testing.T) {
	for _, set := range desktopSettings() {
		for _, tc := range []struct {
			name   string
			both   bool
			refuse func(n int) bool
			want   int // index in picks, or -1 for what it was
		}{
			{"accepted", false, func(int) bool { return false }, 0},
			{"refused", false, func(int) bool { return true }, -1},
			// The refused model took the speed along, which the next lacks too.
			{"first refused", true, func(n int) bool { return n == 0 }, 1},
		} {
			if tc.both && set.name != "model" {
				continue
			}
			t.Run(set.name+"/"+tc.name, func(t *testing.T) {
				hub, st, cs, tt := settingsDesktop(t, nil)
				hub.refuse = tc.refuse
				if tc.both {
					hub.meanwhile = func() { set.pick(t, cs, tt, true) }
				}
				set.pick(t, cs, tt, false)
				tt.Frame()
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
				if got := set.composer(cs); got != want {
					t.Errorf("the composer has %q, want %q", got, want)
				}
				if got := hasToast(st, set.toast+" not here"); got != hub.refuse(0) {
					t.Errorf("error shown: %v (%+v)", got, st.Toasts)
				}
			})
		}
	}
}

// A thread can leave its settings to the composer's defaults. After a refusal
// it does so again, and the composer shows them, also one opened meanwhile.
func TestDesktopRefusedPickOfAThreadWithoutSettings(t *testing.T) {
	for _, set := range desktopSettings() {
		if set.name == "speed" {
			continue // Without one it is the standard speed.
		}
		t.Run(set.name, func(t *testing.T) {
			hub, st, cs, tt := settingsDesktop(t, func(th *protocol.Thread) { *th = protocol.Thread{ID: th.ID} })
			shown := func(cs *composerState) string {
				return fmt.Sprint(cs.ProviderID.Peek(), "/", cs.ModelID.Peek(), "/", cs.Effort.Peek(), "/", cs.PermissionMode.Peek())
			}
			want := "claude/a/medium/supervised"
			if got := shown(cs); got != want {
				t.Fatalf("the composer starts with %q", got)
			}
			hub.refuse = func(int) bool { return true }
			var reopened *composerState
			hub.meanwhile = func() {
				resolveComposerDefaults(cs, st, "th-1") // As its watcher does.
				reopened = newComposerStateFor(st, "th-1")
				if shown(reopened) == want {
					t.Error("the reopened composer does not show the pick")
				}
			}
			set.pick(t, cs, tt, true)
			tt.Frame()
			resolveComposerDefaults(reopened, st, "th-1")
			if th := st.Threads[0]; th.ProviderID+th.ModelID+string(th.Effort)+string(th.PermissionMode) != "" {
				t.Errorf("the thread kept %+v", th)
			}
			if got := shown(cs); got != want {
				t.Errorf("the composer has %q", got)
			}
			if got := shown(reopened); got != want {
				t.Errorf("the reopened composer has %q", got)
			}
		})
	}
}

func TestDesktopPlanModeTheHubRefuses(t *testing.T) {
	hub, st, cs, _ := settingsDesktop(t, nil)
	hub.refuse = func(int) bool { return true }
	runBuiltinSlashCommand("/plan", st, cs, composerOptions{ThreadID: "th-1"})
	if th, shown := st.Threads[0].PermissionMode, cs.PermissionMode.Peek(); th != protocol.PermissionSupervised || shown != th {
		t.Errorf("the thread has %q, the composer %q", th, shown)
	}
	if len(st.Toasts) != 1 || st.Toasts[0].Title != "The access was not changed" {
		t.Errorf("toasts %+v, want only the error", st.Toasts)
	}
}

// A provider without listed models is picked without one.
func TestDesktopRefusedProviderInAReopenedComposer(t *testing.T) {
	_, st, _, _ := settingsDesktop(t, func(th *protocol.Thread) { *th = protocol.Thread{ID: th.ID} })
	st.SetProviders(append(st.Providers, protocol.ProviderInfo{ID: "gemini", Name: "Gemini", Available: true, Authenticated: true}))
	st.Threads[0].ProviderID = "gemini"
	reopened := newComposerStateFor(st, "th-1")
	if got := reopened.ProviderID.Peek(); got != "gemini" {
		t.Fatalf("the reopened composer has %q", got)
	}
	st.Threads[0].ProviderID = ""
	resolveComposerDefaults(reopened, st, "th-1")
	if p, m := reopened.ProviderID.Peek(), reopened.ModelID.Peek(); p != "claude" || m != "a" {
		t.Errorf("the reopened composer has %q and %q", p, m)
	}
}

// A model that the settings mark as a favorite moves up at once. What runs
// without a choice stays.
func TestPickerListsFavoritesFirst(t *testing.T) {
	_, st, cs, tt := settingsDesktop(t, nil)
	st.Providers[0].DefaultModel = ""
	cs.ShowModelPop.Set(true)
	tt.Frame()
	st.Models[2].Favorite = true
	st.Touch(state.DomainData)
	tt.Frame()
	var y []float32
	for _, name := range []string{"Model C", "Model A", "Model B"} {
		a, ok := tt.AccessByRole(ui.RoleButton, name)
		if !ok {
			t.Fatalf("no %q in %q", name, tt.Texts())
		}
		y = append(y, a.Bounds.Y)
	}
	if !slices.IsSorted(y) {
		t.Errorf("C, A and B are at %v", y)
	}
	if _, m := st.DefaultModel(""); m != "a" {
		t.Errorf("the default became %q", m)
	}
}
