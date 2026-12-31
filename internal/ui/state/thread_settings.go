package state

import (
	"cmp"
	"context"
	"time"

	"glitched-nova/internal/protocol"
)

const threadSettingsTimeout = 15 * time.Second

// threadSetting is a setting of a thread that thread.update can change.
type threadSetting struct {
	name   string
	get    func(*protocol.Thread) string
	set    func(*protocol.Thread, string)
	picked func(protocol.ThreadUpdateParams) (string, bool)
}

// threadSettings lists the model before the speed, which a model can take
// along: a refusal names the first it finds.
var threadSettings = []threadSetting{
	newThreadSetting("project", func(t *protocol.Thread) *string { return &t.ProjectID }, func(p protocol.ThreadUpdateParams) *string { return p.ProjectID }),
	newThreadSetting("model", func(t *protocol.Thread) *string { return &t.ProviderID }, func(p protocol.ThreadUpdateParams) *string { return p.ProviderID }),
	newThreadSetting("model", func(t *protocol.Thread) *string { return &t.ModelID }, func(p protocol.ThreadUpdateParams) *string { return p.ModelID }),
	newThreadSetting("effort", func(t *protocol.Thread) *protocol.ReasoningEffort { return &t.Effort }, func(p protocol.ThreadUpdateParams) *protocol.ReasoningEffort { return p.Effort }),
	newThreadSetting("speed", func(t *protocol.Thread) *protocol.ModelSpeed { return &t.Speed }, func(p protocol.ThreadUpdateParams) *protocol.ModelSpeed { return p.Speed }),
	newThreadSetting("access", func(t *protocol.Thread) *protocol.PermissionMode { return &t.PermissionMode }, func(p protocol.ThreadUpdateParams) *protocol.PermissionMode { return p.PermissionMode }),
	newThreadSetting("access", func(t *protocol.Thread) *string { return &t.PlanEntry }, func(p protocol.ThreadUpdateParams) *string { return p.PlanEntry }),
}

func newThreadSetting[T ~string](name string, of func(*protocol.Thread) *T, in func(protocol.ThreadUpdateParams) *T) threadSetting {
	return threadSetting{
		name: name,
		get:  func(t *protocol.Thread) string { return string(*of(t)) },
		set:  func(t *protocol.Thread, v string) { *of(t) = T(v) },
		picked: func(p protocol.ThreadUpdateParams) (string, bool) {
			if v := in(p); v != nil {
				return string(*v), true
			}
			return "", false
		},
	}
}

// ApplyThreadSettings writes the settings p changes into th.
func ApplyThreadSettings(th *protocol.Thread, p protocol.ThreadUpdateParams) {
	if p.PermissionMode != nil && *p.PermissionMode == protocol.PermissionPlan && th.PermissionMode != protocol.PermissionPlan {
		th.AccessAfterPlan = "" // Its machine says it anew.
	}
	for _, set := range threadSettings {
		if v, ok := set.picked(p); ok {
			set.set(th, v)
		}
	}
}

// ThreadSettingsView edits a place that shows a thread's settings. It does
// nothing while the place shows something else.
type ThreadSettingsView func(edit func(*protocol.Thread))

// settingPicks are the changes of one thread's settings that the hub has not
// answered. The first of them is with the hub.
type settingPicks struct {
	waiting []settingPick
	// thread and view have the last settings the hub accepted.
	thread, view protocol.Thread
	// known has every value these changes started from or picked. A sync can
	// bring an old one back; any other value is somebody else's change.
	known map[knownSetting]bool
}

type knownSetting struct {
	setting int // index in threadSettings
	value   string
}

type settingPick struct {
	params protocol.ThreadUpdateParams
	view   ThreadSettingsView
	model  string // shown when it was picked
	then   []func()
}

func modelOf(t *protocol.Thread) string { return t.ProviderID + "/" + t.ModelID }

// last returns the newest unanswered value of set.
func (f *settingPicks) last(set threadSetting) (string, bool) {
	for i := len(f.waiting) - 1; i >= 0; i-- {
		if v, ok := set.picked(f.waiting[i].params); ok {
			return v, true
		}
	}
	return "", false
}

// AfterAccessPick calls send, for something that can start a turn, once the
// hub has answered the last change of the thread's access, if one waits. hub is
// the one that is shown now.
func (s *AppState) AfterAccessPick(threadID string, send func(hub Backend)) {
	hub := s.PinHub()
	if f := s.settingPicks[threadID]; f != nil {
		for i := len(f.waiting) - 1; i >= 0; i-- {
			if w := &f.waiting[i]; w.params.PermissionMode != nil {
				w.then = append(w.then, func() { send(hub) })
				return
			}
		}
	}
	send(hub)
}

// RunAfterAccessPick is RunBackend after AfterAccessPick.
func (s *AppState) RunAfterAccessPick(threadID string, timeout time.Duration, work func(ctx context.Context, hub Backend) error, apply func(err error)) {
	s.AfterAccessPick(threadID, func(hub Backend) {
		s.RunBackend(timeout, func(ctx context.Context) error { return work(ctx, hub) }, apply)
	})
}

// WaitForAccessPick is run after AfterAccessPick.
func (s *AppState) WaitForAccessPick(threadID string, run RunCall) RunCall {
	return func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		s.AfterAccessPick(threadID, func(Backend) { run(timeout, work, done) })
	}
}

// Older machines omit live access. Only a drop observed in this run
// warrants a warning. A saved setting never confirms what the agent uses.
type runAccess struct {
	run     string
	saved   protocol.PermissionMode
	lowered bool
}

func (s *AppState) noteRunAccess(th *protocol.Thread) {
	if th.ActiveRunID == "" {
		delete(s.read.access, th.ID)
		return
	}
	if s.read.access == nil {
		s.read.access = make(map[string]runAccess)
	}
	prev, saved := s.read.access[th.ID], s.ThreadAccess(th)
	lower := th.LivePermissionMode == "" && prev.run == th.ActiveRunID && (prev.lowered || saved.AllowsLess(prev.saved))
	s.read.access[th.ID] = runAccess{th.ActiveRunID, saved, lower}
}

// AccessNotice explains when a lower access in the picker takes effect.
func (s *AppState) AccessNotice(id string) string {
	th, ok := s.KnownThread(id)
	if !ok || !th.AtWork() && th.Status != protocol.ThreadStatusWaiting {
		return ""
	}
	live := th.LivePermissionMode
	if live == "" {
		seen := s.read.access[id]
		if th.ActiveRunID != "" && seen.run == th.ActiveRunID && (seen.lowered || s.ThreadAccess(th).AllowsLess(seen.saved)) {
			return "Live access unknown until next turn."
		}
		return ""
	}
	if !s.ThreadAccess(th).AllowsLess(live) {
		return ""
	}
	if f := s.settingPicks[id]; f != nil {
		for _, w := range f.waiting {
			if w.params.PermissionMode != nil {
				return "Lower access isn’t confirmed yet."
			}
		}
	}
	return "Lower access starts next turn."
}

// ChangeThreadSettings shows the settings in p at once, in every copy of the
// thread and in view, and sends them to the hub. Changes of a thread are sent
// one after another, so the last one accepted is what the hub has. Each answer
// makes that show, unless another was picked or synced meanwhile; a refusal
// adds an error toast.
func (s *AppState) ChangeThreadSettings(p protocol.ThreadUpdateParams, view ThreadSettingsView) {
	if p.ID == "" {
		return
	}
	copies := func(edit func(*protocol.Thread)) { s.UpdateThreadCopies(p.ID, edit) }
	f, isNew := s.settingPicks[p.ID], false
	if f == nil {
		f, isNew = &settingPicks{known: make(map[knownSetting]bool)}, true
	}
	// While changes wait, only a value they don't know is news from the hub:
	// a list read earlier can show one from before an accepted change.
	note := func(place ThreadSettingsView, accepted *protocol.Thread) {
		first := true
		place(func(t *protocol.Thread) {
			if !first {
				return
			}
			first = false
			for i, set := range threadSettings {
				if shown := (knownSetting{i, set.get(t)}); !f.known[shown] {
					set.set(accepted, shown.value)
					f.known[shown] = true
				}
			}
		})
	}
	note(copies, &f.thread)
	if isNew {
		f.view = f.thread // In case the view opens the thread later.
	}
	note(view, &f.view)
	for i, set := range threadSettings { // After both: one can already show what p picks.
		if v, ok := set.picked(p); ok {
			f.known[knownSetting{i, v}] = true
		}
	}
	if th, ok := s.KnownThread(p.ID); ok && p.PermissionMode != nil && s.read.access[p.ID].run != th.ActiveRunID {
		s.noteRunAccess(th)
	}
	pick := settingPick{params: p, view: view}
	apply := func(t *protocol.Thread) {
		ApplyThreadSettings(t, p)
		if pick.model == "" && t.ModelID != "" {
			pick.model = modelOf(t) // The thread's own goes before the view's, as on screen.
		}
	}
	copies(apply)
	view(apply)
	if s.Backend == nil {
		return
	}
	f.waiting = append(f.waiting, pick)
	if len(f.waiting) > 1 {
		return
	}
	if s.settingPicks == nil {
		s.settingPicks = make(map[string]*settingPicks)
	}
	s.settingPicks[p.ID] = f
	s.sendSettingPick(p.ID, f)
}

func (s *AppState) sendSettingPick(threadID string, f *settingPicks) {
	pick, backend, epoch := f.waiting[0], s.Backend, s.HubEpoch()
	var answer protocol.Thread
	s.runAsync(s.MessageTimeout(threadID, threadSettingsTimeout), func(ctx context.Context) (err error) {
		answer, err = backend.UpdateThread(ctx, pick.params)
		return err
	}, func(err error) {
		pick = f.waiting[0]
		answered := []settingPick{pick}
		defer func() {
			for _, a := range answered {
				for _, then := range a.then {
					then()
				}
			}
		}()
		if epoch != s.HubEpoch() {
			answered = f.waiting // The rest isn't sent any more.
			return
		}
		f.waiting = f.waiting[1:]
		if err == nil {
			if pick.params.PermissionMode != nil && answer.ID != "" {
				pick.params.PlanEntry = &answer.PlanEntry
				if pick.params.LeavePlan != nil { // Its machine chose the access.
					pick.params.PermissionMode = &answer.PermissionMode
				}
				answered[0] = pick
				for i, set := range threadSettings {
					if v, ok := set.picked(pick.params); ok {
						f.known[knownSetting{i, v}] = true
					}
				}
			}
			ApplyThreadSettings(&f.thread, pick.params)
			ApplyThreadSettings(&f.view, pick.params)
		} else {
			s.PushToast(ToastError, "The "+settingName(pick.params)+" was not changed", err.Error())
		}
		if pick.params.ModelID != nil {
			answered = append(answered, f.dropSpeeds()...)
		}
		for _, a := range answered {
			s.UpdateThreadCopies(threadID, func(t *protocol.Thread) {
				f.settle(a.params, t, &f.thread)
				if err == nil && a.params.PermissionMode != nil {
					if answer.ActiveRunID == t.ActiveRunID {
						t.LivePermissionMode = answer.LivePermissionMode
					}
					// A later pick may already be on screen.
					accepted := *t
					accepted.PermissionMode = f.thread.PermissionMode
					s.noteRunAccess(&accepted)
				}
			})
			a.view(func(t *protocol.Thread) { f.settle(a.params, t, &f.view) })
		}
		if len(f.waiting) == 0 {
			delete(s.settingPicks, threadID)
			return
		}
		s.sendSettingPick(threadID, f)
	})
}

// settle shows the accepted value of what p changed, which no longer waits,
// unless a later change waits or t has somebody else's.
func (f *settingPicks) settle(p protocol.ThreadUpdateParams, t, accepted *protocol.Thread) {
	for i, set := range threadSettings {
		_, ok := set.picked(p)
		if _, again := f.last(set); ok && !again && f.known[knownSetting{i, set.get(t)}] {
			set.set(t, set.get(accepted))
		}
	}
}

// dropSpeeds takes out the waiting speeds that were picked for another model
// than the one the thread has now that the hub answered a model: it may not
// have them. Those behind the next model wait for its answer.
func (f *settingPicks) dropSpeeds() (dropped []settingPick) {
	has := modelOf(&f.thread)
	if f.thread.ModelID == "" {
		has = modelOf(&f.view)
	}
	var kept []settingPick
	for i, w := range f.waiting {
		if w.params.ModelID != nil {
			kept = append(kept, f.waiting[i:]...)
			break
		}
		if w.params.Speed != nil && w.model != has {
			dropped = append(dropped, w)
		} else {
			kept = append(kept, w)
		}
	}
	f.waiting = kept
	return dropped
}

// ThreadAccess is what turns of a thread run with. Without a mode of its own it
// goes by the default of its machine. An older machine doesn't say that.
func (s *AppState) ThreadAccess(th *protocol.Thread) protocol.PermissionMode {
	return cmp.Or(th.PermissionMode, th.DefaultAccess, s.Preferences.DefaultPermissions, protocol.PermissionSupervised)
}

func settingName(p protocol.ThreadUpdateParams) string {
	for _, set := range threadSettings {
		if _, ok := set.picked(p); ok {
			return set.name
		}
	}
	return "thread"
}
