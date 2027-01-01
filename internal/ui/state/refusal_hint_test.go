package state

import (
	"strings"
	"testing"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// A sandbox that its provider refuses is no machine out of reach.
func TestHintForARefusalOfTheProvider(t *testing.T) {
	for _, e := range []sandbox.APIError{
		{StatusCode: 409, Code: "snapshot_data_expired"},
		{StatusCode: 403, Code: "machine_class_plan_required", Size: "large"},
		{StatusCode: 403, Code: "machine_class_plan_required", Size: "large", Exists: true},
		{StatusCode: 402, Code: "billing_required", Message: "no money"},
		{StatusCode: 429, Code: "limit_reached", Message: "10 run"},
	} {
		e.Provider = protocol.SandboxProviderBoat
		text, _ := e.Explain()
		if hint := ErrorRecoveryHint(text); text == "" || strings.Contains(hint, "reached") {
			t.Errorf("%q: %q", text, hint)
		}
	}
	for _, text := range []string{"boat.dev allows no more starts until 3:04 PM.", "InstaBox lets this machine rest until 3:04 PM: It ran for 480 minutes."} {
		if hint := ErrorRecoveryHint(text); !strings.HasPrefix(hint, "Retry once that has changed") {
			t.Error(text, hint)
		}
	}
}
