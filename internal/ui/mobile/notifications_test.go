package mobile

import "testing"

// The switch is this phone's: the hub's preference, which desktop apps use,
// stays as it is.
func TestNotificationSwitchIsThePhonesOwn(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Preferences.SystemNotifications = true
	sh := NewShell()
	sh.ActiveTab = TabMachines
	sh.MachinesFetched, sh.HubsFetched = true, true
	var heard []bool
	sh.OnNotifications = func(on bool) { heard = append(heard, on) }
	tt := newPhoneTester(st, sh)
	sh.MachinesScroll.ScrollTo(0, 900)
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Toggle notifications")
	if len(heard) != 1 || !heard[0] || !sh.NotificationsOn {
		t.Fatalf("heard %v, on %v; want it turned on", heard, sh.NotificationsOn)
	}
	sh.NotificationsOn = false // The system refused.
	sh.Sync()
	tt.Frame()
	if len(heard) != 1 || sh.NotificationsOn || !st.Preferences.SystemNotifications {
		t.Fatalf("heard %v, on %v, hub's preference %v", heard, sh.NotificationsOn, st.Preferences.SystemNotifications)
	}
}
