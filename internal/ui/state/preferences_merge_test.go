package state

import (
	"context"
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
)

type prefsHub struct {
	BaseBackend
	err error
}

func (h prefsHub) UpdateSettings(_ context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	return p, h.err
}

// What is typed or chosen meanwhile stays when the hub's preferences come
// (152).
func TestHubPreferencesKeepWhatIsNotSavedYet(t *testing.T) {
	st := NewAppState(prefsHub{})
	hub := protocol.AppPreferences{UserName: "Ada", IssuePrefix: "CAP", CompactAtOverrides: map[string]int64{"a": 1}}
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if st.Preferences.UserName != "Ada" {
		t.Fatalf("the hub's preferences aren't taken: %+v", st.Preferences)
	}
	st.Preferences.UserName = "Ada L" // still being typed
	st.Preferences.CompactAtOverrides["a"] = 2
	hub.IssuePrefix = "NEW" // changed on the phone
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if p := st.Preferences; p.UserName != "Ada L" || p.IssuePrefix != "NEW" || p.CompactAtOverrides["a"] != 2 {
		t.Fatalf("preferences %+v", p)
	}

	// An answer from before a save doesn't undo it.
	asked := st.PreferencesSeq()
	st.SavePreferences(st.Preferences)
	if st.ApplyHubPreferences(hub, asked) {
		t.Fatal("an answer that may be older than the save is taken")
	}
	hub.UserName = "Grace" // now somebody else's change counts again
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if st.Preferences.UserName != "Grace" {
		t.Fatalf("name %q", st.Preferences.UserName)
	}
}

// A save that failed is said, and what was chosen stays for the next one
// (153).
func TestFailedSaveOfPreferencesIsSaid(t *testing.T) {
	st := NewAppState(prefsHub{err: errors.New("disk full")})
	st.ApplyHubPreferences(protocol.AppPreferences{}, 0)
	st.Preferences.UserName = "Ada"
	var got error
	st.SavePreferencesThen(st.Preferences, func(err error) { got = err })
	if got == nil || len(st.Toasts) != 1 || st.Toasts[0].Body != "disk full" {
		t.Fatalf("told %v, toasts %+v", got, st.Toasts)
	}
	st.ApplyHubPreferences(protocol.AppPreferences{}, st.PreferencesSeq())
	if st.Preferences.UserName != "Ada" {
		t.Fatal("what was chosen is gone")
	}
}
