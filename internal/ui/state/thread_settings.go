package state

import (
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
}

type settingPick struct {
	params protocol.ThreadUpdateParams
	view   ThreadSettingsView
}

// last returns the newest unanswered value of set.
func (f *settingPicks) last(set threadSetting) (string, bool) {
	for i := len(f.waiting) - 1; i >= 0; i-- {
		if v, ok := set.picked(f.waiting[i].params); ok {
			return v, true
		}
	}
	return "", false
}

// ChangeThreadSettings shows the settings in p at once, in every copy of the
// thread and in view, and sends them to the hub. Changes of a thread are sent
// one after another, so the last one accepted is what the hub has. A refused
// setting goes back to that, with an error toast, unless another was picked or
// synced meanwhile.
func (s *AppState) ChangeThreadSettings(p protocol.ThreadUpdateParams, view ThreadSettingsView) {
	if p.ID == "" {
		return
	}
	copies := func(edit func(*protocol.Thread)) { s.UpdateThreadCopies(p.ID, edit) }
	f, isNew := s.settingPicks[p.ID], false
	if f == nil {
		f, isNew = &settingPicks{}, true
	}
	// A value that is not the last pick came from the hub.
	note := func(place ThreadSettingsView, accepted *protocol.Thread) {
		first := true
		place(func(t *protocol.Thread) {
			if !first {
				return
			}
			first = false
			for _, set := range threadSettings {
				if v, ok := f.last(set); !ok || set.get(t) != v {
					set.set(accepted, set.get(t))
				}
			}
		})
	}
	note(copies, &f.thread)
	if isNew {
		f.view = f.thread // In case the view opens the thread later.
	}
	note(view, &f.view)
	apply := func(t *protocol.Thread) { ApplyThreadSettings(t, p) }
	copies(apply)
	view(apply)
	if s.Backend == nil {
		return
	}
	f.waiting = append(f.waiting, settingPick{p, view})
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
	s.runAsync(threadSettingsTimeout, func(ctx context.Context) error {
		_, err := backend.UpdateThread(ctx, pick.params)
		return err
	}, func(err error) {
		if epoch != s.HubEpoch() {
			return
		}
		f.waiting = f.waiting[1:]
		if err == nil {
			ApplyThreadSettings(&f.thread, pick.params)
			ApplyThreadSettings(&f.view, pick.params)
		} else {
			s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { f.takeBack(pick.params, t, &f.thread) })
			pick.view(func(t *protocol.Thread) { f.takeBack(pick.params, t, &f.view) })
			s.PushToast(ToastError, "The "+settingName(pick.params)+" was not changed", err.Error())
		}
		if len(f.waiting) == 0 {
			delete(s.settingPicks, threadID)
			return
		}
		s.sendSettingPick(threadID, f)
	})
}

// takeBack puts the accepted settings back into t where it still has those of
// the refused change p.
func (f *settingPicks) takeBack(p protocol.ThreadUpdateParams, t, accepted *protocol.Thread) {
	for _, set := range threadSettings {
		v, ok := set.picked(p)
		if _, again := f.last(set); ok && !again && set.get(t) == v {
			set.set(t, set.get(accepted))
		}
	}
}

func settingName(p protocol.ThreadUpdateParams) string {
	for _, set := range threadSettings {
		if _, ok := set.picked(p); ok {
			return set.name
		}
	}
	return "thread"
}
