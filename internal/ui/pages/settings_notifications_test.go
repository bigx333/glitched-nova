package pages

import (
	"runtime"
	"testing"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestOpenSystemPermissionSettingsNotificationsMacOS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS-only Notifications System Settings URL")
	}

	var opened []string
	orig := openMacOSURL
	t.Cleanup(func() { openMacOSURL = orig })
	openMacOSURL = func(target string) error {
		opened = append(opened, target)
		return nil
	}

	st := state.NewAppState(nil)
	pg := NewPages()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "notifications")
	}, 1024, 900)
	t.Cleanup(tt.Close)
	tt.Frame()

	// The first permission row is Notifications; clicking its System Settings button
	// must open the macOS Notifications System Settings extension URL.
	if err := tt.Click("System Settings"); err != nil {
		t.Fatalf("click System Settings: %v", err)
	}
	tt.Frame()

	if len(opened) != 1 || opened[0] != macOSNotificationsSettingsURL {
		t.Fatalf("expected macOS Notifications URL %q opened, got %v", macOSNotificationsSettingsURL, opened)
	}
	if macOSNotificationsSettingsURL != "x-apple.systempreferences:com.apple.Notifications-Settings.extension" {
		t.Fatalf("unexpected macOSNotificationsSettingsURL = %q", macOSNotificationsSettingsURL)
	}
	// Direct call check as well.
	opened = nil
	if err := openSystemPermissionSettings(permissionflow.Notifications); err != nil {
		t.Fatalf("openSystemPermissionSettings(Notifications): %v", err)
	}
	if len(opened) != 1 || opened[0] != "x-apple.systempreferences:com.apple.Notifications-Settings.extension" {
		t.Fatalf("expected direct call to open Notifications extension URL, got %v", opened)
	}
}
