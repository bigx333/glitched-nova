package evals

import (
	"os"
	"path/filepath"
	"testing"
)

// TestEvalSuiteOptInGuard ensures the evals package compiles and passes under
// normal `go test ./...` without invoking any live provider CLIs, network APIs,
// or Docker containers. Live evals require `-tags=eval`.
func TestEvalSuiteOptInGuard(t *testing.T) {
	readmePath := filepath.Join(".", "README.md")
	info, err := os.Stat(readmePath)
	if err != nil {
		t.Fatalf("expected evals/README.md to exist: %v", err)
	}
	if info.Size() == 0 {
		t.Fatalf("expected evals/README.md to be non-empty")
	}
}
