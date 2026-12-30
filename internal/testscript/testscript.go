// Package testscript writes programs for tests to run.
package testscript

import (
	"os"
	"syscall"
	"testing"
)

// Write writes a program for the test to run. While the file is open for
// writing, no parallel test may start a process: that one would hold the file
// open too for a moment, and Linux doesn't run a file that is being written
// ("text file busy").
func Write(t testing.TB, path, script string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}
