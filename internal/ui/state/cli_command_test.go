package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// The user pastes the command in a shell, which must see the words of it.
func TestManualCLICommandQuotes(t *testing.T) {
	for want, words := range map[string][]string{
		"": nil,
		"sudo npm install -g @openai/codex@latest --prefix=/usr/local": {"sudo", "npm", "install", "-g", "@openai/codex@latest", "--prefix=/usr/local"},
		"npm --prefix '/Users/Jane Doe/npm' install":                   {"npm", "--prefix", "/Users/Jane Doe/npm", "install"},
		`'/home/o'\''neil/$x/npm' ''`:                                  {"/home/o'neil/$x/npm", ""},
	} {
		if got := ManualCLICommand(protocol.CLIUpdateStatus{Command: words, Manual: "Why."}); got != want {
			t.Errorf("%q gives %s, want %s", words, got, want)
		}
	}
}

func TestCLIUpdateOutcome(t *testing.T) {
	for _, tc := range []struct {
		was, is, latest string
		available       bool
		want            string
	}{
		{"1.4.0", "1.5.0", "1.5.0", false, "CLI updated: Codex is at v1.5.0."},
		{"1.4.0", "1.5.0", "1.6.0", true, "CLI updated: Codex is at v1.5.0. v1.6.0 is available."},
		{"1.4.0", "v1.4.0", "1.5.0", true, "CLI not updated: Codex is still at v1.4.0. v1.5.0 is available."},
		{"1.5.0", "1.5.0", "1.5.0", false, "CLI up to date: Codex is at v1.5.0."},
		{"1.4.0", "1.4.0", "", false, "CLI update finished: Codex is at v1.4.0."},
		{"1.4.0", "", "1.5.0", false, "CLI update finished: The hub can't tell which version of Codex is installed now."},
		{"", "1.5.0", "1.5.0", false, "CLI update finished: Codex is at v1.5.0."},
	} {
		st := NewAppState(nil)
		st.PushCLIUpdated("Codex", protocol.CLIUpdateStatus{Installed: tc.was}, protocol.CLIUpdateStatus{Installed: tc.is, Latest: tc.latest, Available: tc.available})
		if got := st.Toasts[0].Title + ": " + st.Toasts[0].Body; got != tc.want {
			t.Errorf("%+v says %q", tc, got)
		}
	}
}

// Toasts that the user has open stay, and so does the one that comes on top.
func TestNewToastStaysOverOpenOnes(t *testing.T) {
	st := NewAppState(nil)
	for range maxToasts {
		st.OpenToast(st.PushToast(ToastError, "Open", "Being read."))
	}
	for _, title := range []string{"First", "Second"} {
		id := st.PushToast(ToastInfo, title, "")
		if n := len(st.Toasts); n != maxToasts+1 || st.Toasts[n-1].ID != id {
			t.Fatalf("after %q there are %+v", title, st.Toasts)
		}
	}
}
