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
