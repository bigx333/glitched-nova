package server_test

import (
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

// heldClient returns a client of the sandbox whose answers wait from hold on, until
// release. waits gets a value for each that does.
func (h *sandboxHub) heldClient() (cli *client.Client, hold func() (waits <-chan struct{}, release func())) {
	h.t.Helper()
	target, err := url.Parse(h.peer.URL())
	if err != nil {
		h.t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = ln.Close() })
	waits := make(chan struct{}, 100)
	var gate atomic.Pointer[chan struct{}]
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target.Host)
			if err != nil {
				_ = in.Close()
				continue
			}
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() {
				defer in.Close()
				buf := make([]byte, 64<<10)
				for {
					n, err := out.Read(buf)
					if g := gate.Load(); g != nil && n > 0 {
						waits <- struct{}{}
						select {
						case <-*g:
						case <-h.ctx.Done():
						}
					}
					if _, werr := in.Write(buf[:n]); err != nil || werr != nil {
						return
					}
				}
			}()
		}
	}()
	at := ln.Addr().String()
	cli = newClientAt(h.t, "http://"+at, strings.Replace(h.peer.WSURL(), target.Host, at, 1), h.peer.Tokens().Full, protocol.ScopeFull)
	return cli, func() (<-chan struct{}, func()) {
		g := make(chan struct{})
		gate.Store(&g)
		return waits, func() { gate.Store(nil); close(g) }
	}
}

// A read of a chat that was under way as its sandbox was removed or deleted brings
// no copy back, nor changes one that is kept. Once the sandbox is there again, its
// chats are copied again.
func TestLateReadBringsNoCopyBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gone func(h *sandboxHub) error
		kept int // messages of the chat that the hub keeps
	}{
		"removed": {func(h *sandboxHub) error {
			_, err := h.cli.HostRemove(h.ctx, protocol.HostRemoveParams{ID: h.hostID, AllowHistoryLoss: true})
			return err
		}, 0},
		"deleted": {func(h *sandboxHub) error { return h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm") }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
			th := h.thread("Chat", 2)
			cli, hold := h.heldClient()
			waits, release := hold()
			read := make(chan error, 1)
			go func() { read <- h.hub.CopyHistoryForTest(h.ctx, h.hostID, th.ID, cli) }()
			select {
			case <-waits:
			case <-h.ctx.Done():
				t.Fatal("the hub never read the chat")
			}
			if err := tc.gone(h); err != nil {
				t.Fatal(err)
			}
			copies := func() (threads, msgs int) {
				t.Helper()
				threads, err := h.hub.Store().CountRemoteThreadReplicas(h.ctx, h.hostID)
				if err != nil {
					t.Fatal(err)
				}
				return threads, h.hub.Store().GetRemoteThreadHistorySyncState(h.ctx, th.ID).MessageCount
			}
			wasThreads, wasMsgs := copies()
			if wasMsgs != tc.kept {
				t.Fatalf("%d messages before the late answer, want %d", wasMsgs, tc.kept)
			}
			release()
			if err := <-read; err != nil {
				t.Fatalf("the read: %v", err)
			}
			if threads, msgs := copies(); threads != wasThreads || msgs != wasMsgs {
				t.Errorf("the late answer left %d threads and %d messages, want %d and %d", threads, msgs, wasThreads, wasMsgs)
			}
		})
	}
}
