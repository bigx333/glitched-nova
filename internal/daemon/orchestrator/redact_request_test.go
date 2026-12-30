package orchestrator

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// A secret that looks like a field name can't make a request lose its limit.
func TestRedactionKeepsOnceOnly(t *testing.T) {
	got := redactRequest(protocol.RuntimeRequest{ID: "r", Reason: "Can't read onceOnly.", OnceOnly: true, RawInput: true}, map[string]string{"KEY": "onceOnly"})
	if !got.OnceOnly || !got.RawInput || got.Reason == "Can't read onceOnly." {
		t.Errorf("request = %+v", got)
	}
}
