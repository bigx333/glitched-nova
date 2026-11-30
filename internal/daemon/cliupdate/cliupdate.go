// Package cliupdate checks whether an agent CLI (Claude Code, Codex, or
// Antigravity) on a local or remote Glitched Nova host has a newer release,
// detects how it was installed, and safely executes its updater.
package cliupdate

import (
	"context"
	"time"
)

// Status describes what Glitched Nova knows about a provider's CLI versions on
// a local or remote host. Latest is "" until a lookup succeeds. Available is
// true only when both Installed and Latest parse as semver and Latest is newer
// than Installed. Command is what RunUpdate runs, or, when Manual explains why
// Glitched Nova will not run it automatically, the command the user can run.
type Status struct {
	Provider  string    `json:"provider,omitempty"`
	Installed string    `json:"installed,omitempty"`
	Latest    string    `json:"latest,omitempty"`
	Checked   time.Time `json:"checked,omitzero"`
	Available bool      `json:"available,omitempty"`
	Command   []string  `json:"command,omitempty"`
	Manual    string    `json:"manual,omitempty"`
	HostID    string    `json:"hostId,omitempty"`
	HostName  string    `json:"hostName,omitempty"`
}

// Lookup fetches the latest published version for a Source.
// Unit tests inject a fake Lookup so tests never reach the network.
type Lookup interface {
	Latest(ctx context.Context, s Source) (string, error)
}

// Source describes where an installation's latest version is published: a URL
// that returns JSON, the dotted Field holding the version string, and an
// optional prefix Trim (such as Codex's "rust-v").
type Source struct {
	URL   string `json:"url"`
	Field string `json:"field"`
	Trim  string `json:"trim,omitempty"`
}
