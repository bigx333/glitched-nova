package pty

import (
	"encoding/base64"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// MaxReplayBytes is the maximum raw output byte capacity of each terminal's
	// sequenced replay ring buffer (1 MiB).
	MaxReplayBytes = 1 << 20
)

type ringEntry struct {
	event    protocol.TerminalEvent
	rawBytes int
}

// replayRing is a byte-bounded FIFO ring of sequenced TerminalEvents.
// Caller must hold the owning session mutex.
type replayRing struct {
	maxBytes    int
	totalBytes  int
	entries     []ringEntry
	nextSeq     int64
	droppedAny  bool
	droppedThru int64 // highest seq evicted due to capacity
}

func newReplayRing(maxBytes int) *replayRing {
	if maxBytes <= 0 {
		maxBytes = MaxReplayBytes
	}
	return &replayRing{
		maxBytes: maxBytes,
		nextSeq:  1,
	}
}

func (r *replayRing) appendData(terminalID string, data []byte, ts time.Time) protocol.TerminalEvent {
	seq := r.nextSeq
	r.nextSeq++
	ev := protocol.TerminalEvent{
		TerminalID: terminalID,
		Seq:        seq,
		Kind:       protocol.TerminalEventData,
		DataBase64: base64.StdEncoding.EncodeToString(data),
		Timestamp:  ts,
	}
	r.push(ringEntry{event: ev, rawBytes: len(data)})
	return ev
}

func (r *replayRing) appendExit(terminalID string, exitCode int, ts time.Time) protocol.TerminalEvent {
	seq := r.nextSeq
	r.nextSeq++
	code := exitCode
	ev := protocol.TerminalEvent{
		TerminalID: terminalID,
		Seq:        seq,
		Kind:       protocol.TerminalEventExit,
		ExitCode:   &code,
		Timestamp:  ts,
	}
	r.push(ringEntry{event: ev, rawBytes: 0})
	return ev
}

func (r *replayRing) push(entry ringEntry) {
	// If a single data chunk exceeds maxBytes, keep only its trailing maxBytes.
	if entry.rawBytes > r.maxBytes && entry.event.Kind == protocol.TerminalEventData {
		if raw, err := base64.StdEncoding.DecodeString(entry.event.DataBase64); err == nil && len(raw) > r.maxBytes {
			trimmed := raw[len(raw)-r.maxBytes:]
			entry.event.DataBase64 = base64.StdEncoding.EncodeToString(trimmed)
			entry.rawBytes = len(trimmed)
			r.droppedAny = true
			if entry.event.Seq > 1 && entry.event.Seq-1 > r.droppedThru {
				r.droppedThru = entry.event.Seq - 1
			}
		}
	}

	r.entries = append(r.entries, entry)
	r.totalBytes += entry.rawBytes

	// Evict oldest entries while over byte budget (never evict the sole entry).
	evicted := 0
	for r.totalBytes > r.maxBytes && len(r.entries)-evicted > 1 {
		old := r.entries[evicted]
		r.totalBytes -= old.rawBytes
		r.droppedAny = true
		if old.event.Seq > r.droppedThru {
			r.droppedThru = old.event.Seq
		}
		evicted++
	}
	if evicted > 0 {
		remaining := len(r.entries) - evicted
		copy(r.entries[:remaining], r.entries[evicted:])
		// Zero tail references for GC.
		for i := remaining; i < len(r.entries); i++ {
			r.entries[i] = ringEntry{}
		}
		r.entries = r.entries[:remaining]
	}
}

func (r *replayRing) lastSeq() int64 {
	return r.nextSeq - 1
}

// replayAfter returns all buffered events with Seq > afterSeq.
// gap is true if events between afterSeq and the oldest buffered event were evicted.
func (r *replayRing) replayAfter(afterSeq int64) (events []protocol.TerminalEvent, gap bool) {
	if r.droppedAny && afterSeq > 0 && afterSeq < r.droppedThru {
		gap = true
	}
	if len(r.entries) == 0 {
		return nil, gap
	}
	out := make([]protocol.TerminalEvent, 0, len(r.entries))
	for _, e := range r.entries {
		if e.event.Seq > afterSeq {
			out = append(out, e.event)
		}
	}
	return out, gap
}

// snapshotBytes concatenates all buffered raw data bytes in sequence order,
// along with the highest sequence number represented.
func (r *replayRing) snapshotBytes() (data []byte, lastSeq int64) {
	if len(r.entries) == 0 {
		return nil, r.lastSeq()
	}
	out := make([]byte, 0, r.totalBytes)
	for _, e := range r.entries {
		if e.event.Kind == protocol.TerminalEventData && e.event.DataBase64 != "" {
			if b, err := base64.StdEncoding.DecodeString(e.event.DataBase64); err == nil {
				out = append(out, b...)
			}
		}
	}
	return out, r.lastSeq()
}
