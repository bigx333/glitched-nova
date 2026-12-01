package server

import "time"

// SetSandboxWaitPollIntervalForTest overrides sandboxWaitPollInterval for tests
// and returns a restore function.
func SetSandboxWaitPollIntervalForTest(d time.Duration) func() {
	orig := sandboxWaitPollInterval
	sandboxWaitPollInterval = d
	return func() {
		sandboxWaitPollInterval = orig
	}
}
