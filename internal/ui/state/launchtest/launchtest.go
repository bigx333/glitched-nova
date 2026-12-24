// Package launchtest helps fake a hub's launch.start in UI tests.
package launchtest

import (
	"time"

	"glitched-nova/internal/protocol"
)

// Finish writes to result, launch.start's *protocol.Launch, the record of the
// launch p that ended at once with th or err.
func Finish(p protocol.LaunchStartParams, result any, th protocol.Thread, err error) error {
	l := protocol.NewLaunch(p, time.Now())
	l.Rev = time.Now().UnixNano() // newer than any reply before
	if err != nil {
		l.Fail(err.Error(), time.Now())
	} else {
		l.Status, l.Thread = protocol.LaunchDone, &th
	}
	*result.(*protocol.Launch) = l
	return nil
}
