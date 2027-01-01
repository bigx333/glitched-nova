package client

import (
	"encoding/json"
	"io"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"
)

// signsOfLife is what a connection heard of the daemon.
type signsOfLife struct {
	heard   atomic.Int64 // reads that brought something, also a part of a message
	reading atomic.Bool  // false while a message that came is handed out here
}

type heardReader struct {
	io.Reader
	signs *signsOfLife
}

func (r heardReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.signs.heard.Add(1)
	}
	return n, err
}

// watchSilence gives up a connection on which the daemon is silent for the whole of
// SilenceLimit. A process that hangs keeps its connection open, and so does a network
// that is gone. After a third of that time it asks the daemon how it is, which even a
// busy one answers without its database. That is a request and no WebSocket ping: a
// proxy on the way may answer a ping itself, and the library ends a connection on which
// a ping or a pong can't be written for 5 seconds, as on a slow line.
//
// It counts steps instead of looking at the clock, so that a computer that slept, or
// had no time for this program, doesn't take its own silence for the daemon's.
func (c *Client) watchSilence(o *outbox, signs *signsOfLife) {
	defer c.wg.Done()
	const steps = 9
	step := c.opts.SilenceLimit / steps
	ticker := time.NewTicker(step)
	defer ticker.Stop()
	var silent int
	var heard, written int64
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-ticker.C:
		}
		if now := signs.heard.Load(); now != heard || !signs.reading.Load() {
			silent, heard, written = 0, now, o.written.Load()
			continue
		}
		silent++
		if silent == steps/3 {
			if ask, err := json.Marshal(protocol.Request{ID: c.nextID.Add(1), Method: protocol.MethodDaemonHealth}); err == nil {
				o.post(append(ask, '\n')) // Nobody waits for the answer itself.
			}
		}
		// The question comes after all that is still on its way to the daemon.
		onTheWay := uploadTime(o.posted.Load() - written)
		if time.Duration(silent)*step < c.opts.SilenceLimit+onTheWay {
			continue
		}
		if c.opts.OnSilent != nil {
			c.opts.OnSilent()
		}
		o.cancel()
		return
	}
}
