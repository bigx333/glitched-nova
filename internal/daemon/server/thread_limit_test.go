package server

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// A machine that sleeps isn't woken for a usage limit, and the app says so.
func TestLimitOnASleepingMachine(t *testing.T) {
	for then, want := range map[protocol.LimitThen]protocol.LimitThen{
		protocol.LimitContinues: protocol.LimitAsleep, protocol.LimitWaits: protocol.LimitWaits, protocol.LimitForUser: protocol.LimitForUser,
	} {
		limit := &protocol.RunLimit{RunID: "r", Then: then}
		var th protocol.Thread
		takeRunState(&th, protocol.Thread{LastRunLimit: limit})
		stopRunState(&th)
		if th.LastRunLimit == nil || th.LastRunLimit.Then != want || limit.Then != then {
			t.Errorf("%q becomes %+v, and the copy %q", then, th.LastRunLimit, limit.Then)
		}
	}
}
