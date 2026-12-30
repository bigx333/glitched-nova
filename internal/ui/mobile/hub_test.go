package mobile

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// Whatever one typed, picked or opened on a page is gone on the next hub, where
// it could be sent: the page looks as it does in an app that has just started.
// It sees what a page shows, not what it keeps hidden.
func TestPagesKeepNothingOfAnotherHub(t *testing.T) {
	for _, p := range phonePages {
		t.Run(p.Key, func(t *testing.T) {
			st, sh, tt := navPhone(t)
			tt.Resize(390, 6000) // all of it at once
			sh.openPage(p.Key, "")
			advanceFrames(tt, 300*time.Millisecond)
			before := shown(tt)
			useAll(tt, sh, p.Key)
			if p.Key != settingsPage("notifications") && slices.Equal(before, shown(tt)) {
				t.Error("nothing on the page changed, so this shows nothing")
			}

			st.ResetForHubSwitch()
			st.Toasts = nil
			st.Touch(state.DomainConnection, state.DomainData, state.DomainThreads, state.DomainToasts)
			sh.hubPairSheetSig.Set(false) // it is about another hub
			tt.Frame()
			sh.openPage(p.Key, "")
			advanceFrames(tt, time.Second)
			now := shown(tt)

			fresh := NewShell()
			fresh.NotificationsOn = sh.NotificationsOn // the phone's own
			tt = newPhoneTester(st, fresh)
			tt.Resize(390, 6000)
			fresh.openPage(p.Key, "")
			advanceFrames(tt, time.Second)
			want := shown(tt)
			for _, line := range now {
				if !slices.Contains(want, line) {
					t.Errorf("left of the last hub: %s", line)
				}
			}
			for _, line := range want {
				if !slices.Contains(now, line) {
					t.Errorf("missing on the next hub: %s", line)
				}
			}
		})
	}
}

// useAll types in every field of the page and taps every button, also those
// that come with the taps.
func useAll(tt *ui.Tester, sh *Shell, page string) {
	used := make(map[string]bool)
	for more := true; more; {
		more = false
		for _, a := range tt.AccessAll() {
			key := fmt.Sprint(a.Role, a.Name)
			if used[key] || a.Name == "" {
				continue
			}
			switch a.Role {
			case ui.AccessRole(ui.RoleTextField):
				if tt.Focus(a.Name) == nil {
					tt.Type("typed")
				}
			case ui.AccessRole(ui.RoleButton), ui.AccessRole(ui.RoleSwitch), ui.AccessRole(ui.RoleTab), ui.AccessRole(ui.RoleRadio):
				_ = tt.Click(a.Name)
			default:
				continue
			}
			used[key], more = true, true
			if sh.Page.Key != page || sh.ActiveTab != TabMore {
				sh.openPage(page, "")
			}
			tt.Frame()
			break // what shows may have changed
		}
	}
}

func shown(tt *ui.Tester) []string {
	var out []string
	for _, a := range tt.AccessAll() {
		out = append(out, fmt.Sprintf("%v %q = %q, on %v, open %v, selected %v", a.Role, a.Name, a.Value, a.Checked, a.Expanded, a.Selected))
	}
	return out
}
