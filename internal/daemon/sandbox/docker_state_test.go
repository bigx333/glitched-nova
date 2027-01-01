package sandbox

import "testing"

// A machine counts as stopped only if none of its processes is left: the hub then
// deletes it without asking it first.
func TestDockerStoppedMeansNoProcesses(t *testing.T) {
	for state, want := range map[string]string{
		"created": StateStopped, "exited": StateStopped, "dead": StateStopped,
		"paused": StateRunning, "running": StateRunning,
		"restarting": StateStarting, "removing": StateStopping,
	} {
		if got := normalizeDockerState(state); got != want {
			t.Errorf("%s: %s, want %s", state, got, want)
		}
	}
}
