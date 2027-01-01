package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// writeChunk is how much of a large message is sent at a time. Each part that
// goes out shows that the connection still works.
const writeChunk = 16 << 10

// outbox sends a connection's messages, whole and in order. Its callers can
// stop waiting without cutting a message short, which would break the
// connection for everyone.
type outbox struct {
	conn   *websocket.Conn
	ctx    context.Context    // the connection's
	cancel context.CancelFunc // closes the connection, so that the supervisor reconnects
	stall  time.Duration

	posted, written atomic.Int64 // bytes

	mu      sync.Mutex
	queue   []*outMessage
	sending bool
}

type outMessage struct {
	payload []byte
	sent    chan error // buffered 1
}

func (o *outbox) post(payload []byte) *outMessage {
	o.posted.Add(int64(len(payload)))
	m := &outMessage{payload: payload, sent: make(chan error, 1)}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.queue = append(o.queue, m)
	if !o.sending {
		o.sending = true
		go o.run()
	}
	return m
}

// drop takes m back, and reports whether it never goes out.
func (o *outbox) drop(m *outMessage) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	i := slices.Index(o.queue, m)
	if i < 0 {
		select {
		case err := <-m.sent:
			return errors.Is(err, ErrNotSent)
		default:
			return false
		}
	}
	o.queue = slices.Delete(o.queue, i, i+1)
	o.posted.Add(-int64(len(m.payload)))
	return true
}

// run sends what is queued. After an error the connection is closed, so the
// rest never goes out.
func (o *outbox) run() {
	for {
		o.mu.Lock()
		if o.ctx.Err() != nil {
			for _, m := range o.queue {
				m.sent <- NotSent(ErrConnectionLost)
			}
			o.queue = nil
		}
		if len(o.queue) == 0 {
			o.sending = false
			o.mu.Unlock()
			return
		}
		m := o.queue[0]
		o.queue = slices.Delete(o.queue, 0, 1)
		o.mu.Unlock()

		err := o.write(m.payload)
		if err != nil {
			err = fmt.Errorf("%w: %v", ErrConnectionLost, err)
			o.cancel()
		}
		m.sent <- err
	}
}

// write sends one message, and closes the connection when a part of it takes
// longer than the stall time. The message as a whole may take any time.
func (o *outbox) write(payload []byte) error {
	stalled := time.AfterFunc(o.stall, o.cancel)
	defer stalled.Stop()
	if len(payload) <= writeChunk {
		err := o.conn.Write(o.ctx, websocket.MessageText, payload)
		o.written.Add(int64(len(payload)))
		return err
	}
	w, err := o.conn.Writer(o.ctx, websocket.MessageText)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(payload, writeChunk) {
		if _, err := w.Write(part); err != nil {
			return err
		}
		o.written.Add(int64(len(part)))
		stalled.Reset(o.stall)
	}
	return w.Close()
}
