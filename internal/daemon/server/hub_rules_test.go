package server_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
)

// What the user forbids Claude Code on the hub holds on its sandbox from the next
// turn on, and until the hub takes it back.
func TestTheHubsRulesHoldOnItsSandbox(t *testing.T) {
	b := newSettingsBox(t, nil)
	b.set(t, "settings.json", `{"permissions":{"allow":["SECRET"],"deny":["Read(/Users/u/.env)"]}}`)
	b.set(t, "settings.local.json", `{"permissions":{"ask":["Bash(git push *)"],"disableBypassPermissionsMode":"disable"}}`)
	b.connect(t)
	if raw, err := b.box.RawHubSettings(t.Context()); err != nil || strings.Contains(raw, "SECRET") {
		t.Errorf("the hub sent %s, %v", raw, err)
	}
	claude := b.thread(t, provider.ClaudeDriverID)
	const all = `{"permissions":{"ask":["Bash(git push *)"],"deny":["Read(/Users/u/.env)"],"disableBypassPermissionsMode":"disable"}}`
	if got := b.turn(t, b.claude, claude, b.here); got != all {
		t.Errorf("Claude Code starts with %s", got)
	}
	if got := b.turn(t, b.claude, claude, b.here); got != "" {
		t.Errorf("a turn without a change started another session, with %s", got)
	}
	b.set(t, "settings.local.json", `{`) // The user is in the middle of writing it.
	if got := b.turn(t, b.claude, claude, b.here); got != "" {
		t.Errorf("a file that can't be read leaves %s", got)
	}
	b.set(t, "settings.local.json", `{}`)
	const less = `{"permissions":{"deny":["Read(/Users/u/.env)"]}}`
	if got := b.turn(t, b.claude, claude, b.here); got != less {
		t.Errorf("after a rule was removed, Claude Code starts with %s", got)
	}
	if _, err := b.cli.HostDisconnect(t.Context(), b.made.Host.ID); err != nil {
		t.Fatal(err)
	}
	b.set(t, "settings.json", `{}`)
	if got := b.turn(t, b.claude, b.thread(t, provider.ClaudeDriverID), b.here); got != less {
		t.Errorf("without the hub, Claude Code starts with %s", got)
	}
}
