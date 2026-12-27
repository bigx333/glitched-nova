package main

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// An update, and moving a thread, may take minutes, and one that waits for a
// turn hours (230).
func TestSlowWorkIsWaitedFor(t *testing.T) {
	project := "p"
	for name, c := range map[string]struct {
		method string
		params any
		least  time.Duration
	}{
		"update":             {protocol.MethodProviderUpdateCLI, protocol.ProviderUpdateCLIParams{}, 10 * time.Minute},
		"update when idle":   {protocol.MethodProviderUpdateCLI, protocol.ProviderUpdateCLIParams{WhenIdle: true}, time.Hour},
		"move to a machine":  {protocol.MethodThreadMoveHost, nil, 5 * time.Minute},
		"move to a project":  {protocol.MethodThreadUpdate, protocol.ThreadUpdateParams{ProjectID: &project}, 5 * time.Minute},
		"clone":              {protocol.MethodProjectClone, nil, 5 * time.Minute},
		"list pull requests": {protocol.MethodPRList, nil, time.Minute},
	} {
		if got := callPatience(c.method, c.params); got < c.least {
			t.Errorf("%s has %s", name, got)
		}
	}
	if got := callPatience(protocol.MethodThreadUpdate, protocol.ThreadUpdateParams{}); got != 0 {
		t.Errorf("a new title has %s", got)
	}
}
