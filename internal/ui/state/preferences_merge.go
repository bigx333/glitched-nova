package state

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"glitched-nova/internal/protocol"
)

// PreferencesSeq changes as a save of the preferences begins and ends. Take
// it before asking the hub for them. Safe from any goroutine.
func (s *AppState) PreferencesSeq() uint64 { return s.prefsSeq.Load() }

// AwaitHubPreferences has every save refused until ApplyHubPreferences: until
// then Preferences are the defaults, or those of the hub shown before.
func (s *AppState) AwaitHubPreferences() { s.prefsAwaited = true }

// HubPreferencesAwaited tells that Preferences aren't those of the hub yet.
func (s *AppState) HubPreferencesAwaited() bool { return s.prefsAwaited }

// ApplyHubPreferences takes over the hub's preferences, but keeps every field
// that was changed here since the hub was last known: what is typed and not
// saved yet, or on its way. asked is PreferencesSeq from before the hub was
// asked. It reports false when a save began or ended since then: the answer
// may be from before it, so ask again.
func (s *AppState) ApplyHubPreferences(prefs protocol.AppPreferences, asked uint64) bool {
	s.prefsAwaited = false
	if s.hubPrefs == nil {
		s.hubPrefs = clonePreferences(prefs)
		s.ApplyPreferences(prefs)
		return true
	}
	if s.prefsSeq.Load() != asked {
		return false
	}
	known := reflect.ValueOf(s.hubPrefs).Elem()
	here := reflect.ValueOf(&s.Preferences).Elem()
	merged := prefs
	into := reflect.ValueOf(&merged).Elem()
	for i := range into.NumField() {
		if !samePreference(here.Field(i), known.Field(i)) {
			into.Field(i).Set(here.Field(i))
		}
	}
	s.hubPrefs = clonePreferences(prefs)
	s.ApplyPreferences(merged)
	return true
}

// SaveThreadGrouping has the hub keep how threads are grouped, and none of the
// other preferences, which another device may have changed. It takes effect
// here once the hub has it.
func (s *AppState) SaveThreadGrouping(f *InFlight, by ThreadGrouping, done func(error)) {
	known := s.hubPrefs
	f.RunOnHub(s, "grouping", func(ctx context.Context, hub Backend) error {
		patch, err := json.Marshal(map[string]string{"sidebarGroup": string(by)})
		if err != nil {
			return err
		}
		s.prefsSeq.Add(1)
		defer s.prefsSeq.Add(1)
		return hub.Call(ctx, protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: patch}, nil)
	}, func(err error) {
		// Preferences that came meanwhile are from after this save, or else the
		// hub's news of it is still to come. Either way they are not to be undone.
		if err == nil && s.hubPrefs == known {
			s.Sidebar.ThreadGrouping, s.Preferences.SidebarGroup = by, string(by)
			if known != nil {
				known.SidebarGroup = string(by)
			}
			s.Touch(DomainSidebar)
		}
		done(err)
	})
}

// samePreference compares two values, an empty list or map with none.
func samePreference(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Slice, reflect.Map:
		if a.Len() == 0 && b.Len() == 0 {
			return true
		}
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// clonePreferences copies prefs with its lists and maps, which are changed in
// place.
func clonePreferences(prefs protocol.AppPreferences) *protocol.AppPreferences {
	raw, err := json.Marshal(prefs)
	if err != nil {
		return &prefs
	}
	out := new(protocol.AppPreferences)
	if err := json.Unmarshal(raw, out); err != nil {
		return &prefs
	}
	return out
}

// MoveInSidebarOrder moves a thread or Captain within shown, the IDs of a list
// that may have only some of a group, as ReorderSidebarThread does. It has the
// hub keep that order, and none of the other preferences, which another device
// may have changed. The order shows at once. If the hub doesn't take it, what it has shows again, and failed is told.
func (s *AppState) MoveInSidebarOrder(f *InFlight, shown []string, id, target string, edge ThreadDropEdge, isCaptain bool, failed func(error)) {
	if s.prefsAwaited { // the order here isn't the hub's
		failed(fmt.Errorf("the hub's settings are not loaded yet: %w", ErrBackendUnavailable))
		return
	}
	was := s.Preferences.SidebarThreadOrder
	if s.ReorderSidebarThread(s.WithHiddenSiblings(shown, isCaptain), id, target, edge, isCaptain, false) {
		s.saveSidebarOrder(f, was, failed)
	}
}

// saveSidebarOrder saves the order, one save at a time, until the hub has the
// newest. Then it asks the hub for its preferences and shows the order that it
// has: another device may have changed it since. was is what the hub has, if
// nothing else is known of it.
func (s *AppState) saveSidebarOrder(f *InFlight, was []string, failed func(error)) {
	order := slices.Clone(s.Preferences.SidebarThreadOrder)
	patch, err := json.Marshal(map[string][]string{"sidebarThreadOrder": order})
	if err != nil {
		failed(err)
		return
	}
	s.syncSidebarOrder(f, order, func(ctx context.Context, hub Backend) error {
		s.prefsSeq.Add(1)
		defer s.prefsSeq.Add(1)
		return hub.Call(ctx, protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: patch}, nil)
	}, func(err error) {
		if s.hubPrefs != nil {
			was = s.hubPrefs.SidebarThreadOrder
		}
		s.Preferences.SidebarThreadOrder = slices.Clone(was)
		s.Touch(DomainThreads, DomainSidebar)
		failed(err)
	}, failed)
}

// syncSidebarOrder does save and reads the hub's preferences after it. order is
// what shows here.
func (s *AppState) syncSidebarOrder(f *InFlight, order []string, save func(context.Context, Backend) error, refused, failed func(error)) {
	var has protocol.AppPreferences
	var asked uint64
	var unread error
	f.RunOnHub(s, "sidebar-order", func(ctx context.Context, hub Backend) error {
		if err := save(ctx, hub); err != nil {
			return err
		}
		asked = s.prefsSeq.Load()
		has, unread = hub.GetSettings(ctx)
		return nil
	}, func(err error) {
		switch {
		case err != nil:
			refused(err)
		case !slices.Equal(s.Preferences.SidebarThreadOrder, order):
			s.saveSidebarOrder(f, order, failed) // moved again meanwhile
		case s.hubPrefs == nil: // nothing is known of the hub's
		case unread == nil && s.prefsSeq.Load() != asked: // from before another save
			s.syncSidebarOrder(f, order, func(context.Context, Backend) error { return nil }, refused, failed)
		default:
			// It is no change made here any more. If the hub couldn't be asked,
			// its order comes with the next reading.
			s.Preferences.SidebarThreadOrder = slices.Clone(s.hubPrefs.SidebarThreadOrder)
			if unread == nil {
				s.ApplyHubPreferences(has, asked)
			}
			s.Touch(DomainThreads, DomainSidebar)
		}
	})
}
