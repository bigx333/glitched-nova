package mobile

import (
	"strings"
	"testing"
)

// The hint about the desktop's keys is not on the phone, which has its own.
func TestPhoneSuggestionSettingNamesNoKeys(t *testing.T) {
	sh := NewShell()
	sh.openPage(settingsPage("general"), "")
	tt := newPhoneTester(t, seededAppState(&mockMobileBackend{}, &mockMobileHubs{}), sh)
	tt.Resize(390, 6000)
	tt.Frame()
	all := strings.Join(tt.Texts(), " ")
	if !strings.Contains(all, "tap the suggestion to fill it in") || strings.Contains(all, "Press Tab") {
		t.Errorf("texts = %q", all)
	}
}
