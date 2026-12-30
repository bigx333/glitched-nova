package terminals

import "testing"

func TestShellSaysHowItEnded(t *testing.T) {
	for end, want := range map[Exit]string{
		{Known: true}:           "Exited (0)",
		{Known: true, Code: 3}:  "Exited (3)",
		{Known: true, Code: -1}: "Exited (signal)",
		{}:                      "Disconnected",
	} {
		if got := end.Label(); got != want {
			t.Errorf("%+v: %q, want %q", end, got, want)
		}
	}
}
