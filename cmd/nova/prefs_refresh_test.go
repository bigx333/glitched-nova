package main

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A connection reads everything while a hint has the preferences read. Its
// answer is the older one, but comes last: the newer one stays.
func TestOlderPreferencesDoNotReplaceNewer(t *testing.T) {
	asked, release := make(chan struct{}), make(chan struct{})
	prefs := func(ids ...string) protocol.AppPreferences { return protocol.AppPreferences{SidebarThreadOrder: ids} }
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		if method != protocol.MethodSettingsGet {
			return nil, nil
		}
		if n == 1 {
			close(asked)
			<-release
			return prefs("old"), nil
		}
		return prefs("new"), nil
	})
	b, st, ui := hub.dial(t)
	r := newCDCRefresher(t.Context(), b, st)
	defer r.stop()
	done := make(chan error, 1)
	go func() { done <- b.Hydrate(t.Context(), st) }()
	<-asked
	if err := r.refreshTable(protocol.HintEvent{Table: protocol.TablePreferences, Op: protocol.HintUpdate}); err != nil {
		t.Fatal(err)
	}
	has := func() bool { return slices.Equal(st.Preferences.SidebarThreadOrder, []string{"new"}) }
	ui.eventually(t, "the newer preferences", has)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if !has() {
			t.Errorf("the order is %v", st.Preferences.SidebarThreadOrder)
		}
	})
}

// Preferences that a busy hub didn't answer for are asked for again.
func TestPreferencesOfABusyHub(t *testing.T) {
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		if method != protocol.MethodSettingsGet {
			return nil, nil
		}
		if n < 3 {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeTimeout, Message: "busy"}
		}
		return protocol.AppPreferences{UserName: "Ada"}, nil
	})
	b, st, ui := hub.dial(t)
	b.askAgainAfter = time.Millisecond
	startSession(t, b, st)
	ui.eventually(t, "the preferences", func() bool { return st.Preferences.UserName == "Ada" && b.prefsLoaded(b.Client()) })
}

// What a page asks for after a save is read by the refresher of the hub.
func TestRefreshPreferences(t *testing.T) {
	hub := newScriptedHub(t, func(string, int) (any, *protocol.RPCError) { return nil, nil })
	b, st, ui := hub.dial(t)
	startSession(t, b, st)
	before := hub.count(protocol.MethodSettingsGet)
	st.Backend.(interface{ RefreshPreferences() }).RefreshPreferences()
	ui.eventually(t, "another read", func() bool { return hub.count(protocol.MethodSettingsGet) > before })
}
