package state

import (
	"context"
	"slices"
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
	// While changes wait, only a value they don't know is news from the hub.
	note := func(place ThreadSettingsView, accepted *protocol.Thread) {
		first := true
		place(func(t *protocol.Thread) {
			if !first {
				return
			}
			first = false
			for i, set := range threadSettings {
				shown := set.get(t)
				if _, waits := f.last(set); !waits || !f.known[knownSetting{i, shown}] {
					set.set(accepted, shown)
					f.known[knownSetting{i, shown}] = true
				}
				if v, ok := set.picked(p); ok {
					f.known[knownSetting{i, v}] = true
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
			if pick.params.ModelID != nil {
				f.dropSpeeds()
			}
			s.PushToast(ToastError, "The "+settingName(pick.params)+" was not changed", err.Error())
		}
		s.UpdateThreadCopies(threadID, func(t *protocol.Thread) { f.settle(pick.params, t, &f.thread) })
		pick.view(func(t *protocol.Thread) { f.settle(pick.params, t, &f.view) })
		if len(f.waiting) == 0 {
			delete(s.settingPicks, threadID)
			return
		}
		s.sendSettingPick(threadID, f)
	})
}

// settle shows the accepted value of what p changed, which the hub answered,
// unless a later change waits or t has somebody else's.
func (f *settingPicks) settle(p protocol.ThreadUpdateParams, t, accepted *protocol.Thread) {
	for i, set := range threadSettings {
		_, ok := set.picked(p)
		if _, again := f.last(set); ok && !again && f.known[knownSetting{i, set.get(t)}] {
			set.set(t, set.get(accepted))
		}
	}
}

// dropSpeeds drops the speeds picked for a model that was refused: the model
// the thread keeps may not have them.
func (f *settingPicks) dropSpeeds() {
	next := slices.IndexFunc(f.waiting, func(w settingPick) bool { return w.params.ModelID != nil })
	if next < 0 {
		next = len(f.waiting)
	}
	kept := slices.DeleteFunc(slices.Clone(f.waiting[:next]), func(w settingPick) bool { return w.params.Speed != nil })
	f.waiting = append(kept, f.waiting[next:]...)
}

func settingName(p protocol.ThreadUpdateParams) string {
	for _, set := range threadSettings {
		if _, ok := set.picked(p); ok {
			return set.name
		}
	}
	return "thread"
}
