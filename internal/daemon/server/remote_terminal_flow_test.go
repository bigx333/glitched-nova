package server_test

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// burstCommand prints more PTY output chunks than the credit window allows
// (server.PTYWindowMaxChunks), the way `claude /login` prints a banner, a long
// URL and box drawing before it waits for input.
const burstCommand = "for i in $(seq 1 40); do echo BURST_$i; sleep 0.02; done; echo END_$((900+1))\n"

// floodCommand writes output fast enough that the PTY reader flushes full
// 64 KiB batches, whose frames alone exceed server.PTYWindowMaxBytes.
const floodCommand = "head -c 400000 /dev/zero | tr '\\0' x; echo; echo END_$((900+2))\n"

// readTerminalUntil reads conn (the GUI's TerminalConn, which ACKs credits as
// it consumes chunks) until marker shows up in the decoded PTY output.
func readTerminalUntil(t *testing.T, conn io.ReadWriteCloser, marker string, timeout time.Duration) string {
	t.Helper()
	type result struct {
		out string
		ok  bool
	}
	done := make(chan result, 1)
	go func() {
		var out strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			out.Write(buf[:n])
			if strings.Contains(out.String(), marker) {
				done <- result{out.String(), true}
				return
			}
			if err != nil {
				done <- result{out.String(), false}
				return
			}
		}
	}()
	select {
	case r := <-done:
		if !r.ok {
			t.Fatalf("terminal stream ended before %q; got %q", marker, r.out)
		}
		return r.out
	case <-time.After(timeout):
		_ = conn.Close()
		r := <-done
		t.Fatalf("terminal output stalled before %q after %s; got %q", marker, timeout, r.out)
		return ""
	}
}

// TestRemoteTerminalAttach_OutputBurstDoesNotStall drives PTYs through the hub
// exactly like the shell pane does (TerminalCreate, then client.TerminalConn)
// and checks that output beyond one credit window, by chunk count or by bytes,
// still reaches the viewer on both the local and the remote-host path.
func TestRemoteTerminalAttach_OutputBurstDoesNotStall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	peer := startTestServer(t)
	hub := startTestServer(t)
	hubClient := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	peerClient := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)

	pair, err := peerClient.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub"})
	if err != nil {
		t.Fatalf("HostPairCreate: %v", err)
	}
	host, err := hubClient.HostAdd(ctx, protocol.HostAddParams{
		Name:      "remote worker",
		Transport: protocol.HostTransportDirect,
		Address:   peer.URL(),
		PairCode:  pair.Code,
	})
	if err != nil {
		t.Fatalf("HostAdd: %v", err)
	}
	if _, err := hubClient.HostConnect(ctx, host.ID); err != nil {
		t.Fatalf("HostConnect: %v", err)
	}

	for _, tc := range []struct {
		name   string
		hostID string
	}{
		{name: "local", hostID: ""},
		{name: "remote", hostID: host.ID},
	} {
		t.Run(tc.name+"/many-chunks", func(t *testing.T) {
			conn := openHubTerminal(ctx, t, hubClient, tc.hostID)
			out := runUntilThenEcho(t, conn, burstCommand, "END_901")
			if n := strings.Count(out, "BURST_"); n <= server.PTYWindowMaxChunks {
				t.Fatalf("expected more than %d output lines, got %d", server.PTYWindowMaxChunks, n)
			}
		})
		t.Run(tc.name+"/large-chunks", func(t *testing.T) {
			conn := openHubTerminal(ctx, t, hubClient, tc.hostID)
			out := runUntilThenEcho(t, conn, floodCommand, "END_902")
			if n := strings.Count(out, "x"); n < 400000 {
				t.Fatalf("expected 400000 bytes of flood output, got %d", n)
			}
		})
	}
}

// What the host sent before it went still reaches the viewer, however slow.
func TestRemoteTerminalAttach_KeepsWhatCameBeforeTheHostWent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	peer := startTestServer(t)
	hub := startTestServer(t)
	hubClient := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	peerClient := newConnectedClient(t, peer, peer.Tokens().Full, protocol.ScopeFull)

	pair, err := peerClient.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub"})
	if err != nil {
		t.Fatalf("HostPairCreate: %v", err)
	}
	host, err := hubClient.HostAdd(ctx, protocol.HostAddParams{
		Name:      "remote worker",
		Transport: protocol.HostTransportDirect,
		Address:   peer.URL(),
		PairCode:  pair.Code,
	})
	if err != nil {
		t.Fatalf("HostAdd: %v", err)
	}
	if _, err := hubClient.HostConnect(ctx, host.ID); err != nil {
		t.Fatalf("HostConnect: %v", err)
	}

	conn := openHubTerminal(ctx, t, hubClient, host.ID)
	stream, err := hubClient.TerminalAttach(ctx, protocol.TerminalAttachParams{TerminalID: conn.TerminalID()})
	if err != nil {
		t.Fatalf("TerminalAttach: %v", err)
	}
	if _, err := conn.Write([]byte(burstCommand)); err != nil {
		t.Fatalf("write: %v", err)
	}
	readTerminalUntil(t, conn, "END_901", 15*time.Second)
	// The hub's window to this viewer is full, and more waits in the hub.
	stop, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	_ = peer.Shutdown(stop)
	n := 0
	for {
		ok, err := stream.NextContext(ctx, nil)
		if !ok {
			t.Logf("the stream ended after %d items: %v", n, err)
			break
		}
		n++
		_ = stream.Ack(1)
	}
	if n <= server.PTYWindowMaxChunks+1 {
		t.Errorf("only %d items came; what waited in the hub is lost", n)
	}
}

// What waits for a viewer that takes nothing more is new to the next one.
func TestTerminalAttach_AStalledViewerWasNotShownTheRest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	srv := startTestServer(t)
	c := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	dir := t.TempDir()
	sess, err := c.TerminalCreate(ctx, protocol.TerminalCreateParams{Cwd: dir, Shell: "/bin/sh", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.TerminalClose(context.Background(), sess.ID) }()
	// Each line is an event of its own, and there are more than the window takes.
	const lines = "for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16; do echo LINE_$i; sleep 0.05; done; echo LAST_$((1+1)); sleep 0.2; touch done\n"
	if _, err := c.TerminalWrite(ctx, protocol.TerminalWriteParams{TerminalID: sess.ID, DataBase64: base64.StdEncoding.EncodeToString([]byte(lines))}); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("the shell doesn't finish")
		}
		time.Sleep(10 * time.Millisecond)
	}

	attach := func() *client.Stream {
		t.Helper()
		stream, err := c.TerminalAttach(ctx, protocol.TerminalAttachParams{TerminalID: sess.ID})
		if err != nil {
			t.Fatal(err)
		}
		return stream
	}
	stalled := attach()
	for range server.PTYWindowMaxChunks {
		if ok, err := stalled.NextContext(ctx, nil); !ok {
			t.Fatal(err)
		}
	}
	time.Sleep(50 * time.Millisecond) // the next one waits for room

	next, items := attach(), 0
	for {
		var ev protocol.TerminalEvent
		if ok, err := next.NextContext(ctx, &ev); !ok {
			t.Fatal(err)
		}
		_ = next.Ack(1)
		if want := items < server.PTYWindowMaxChunks; ev.Shown != want {
			t.Errorf("item %d: shown before is %v", items, ev.Shown)
		}
		items++
		if data, _ := base64.StdEncoding.DecodeString(ev.DataBase64); strings.Contains(string(data), "LAST_2") {
			break
		}
	}
}

func openHubTerminal(ctx context.Context, t *testing.T, hubClient *client.Client, hostID string) *client.TerminalConn {
	t.Helper()
	sess, err := hubClient.TerminalCreate(ctx, protocol.TerminalCreateParams{
		HostID: hostID,
		Cwd:    t.TempDir(),
		Shell:  "/bin/sh",
		Cols:   120,
		Rows:   32,
	})
	if err != nil {
		t.Fatalf("TerminalCreate: %v", err)
	}
	t.Cleanup(func() { _, _ = hubClient.TerminalClose(context.Background(), sess.ID) })

	conn, err := hubClient.OpenTerminalConn(ctx, client.TerminalConnOptions{
		TerminalID: sess.ID,
		Cols:       120,
		Rows:       32,
	})
	if err != nil {
		t.Fatalf("OpenTerminalConn: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// runUntilThenEcho runs command, waits for marker, then checks the shell
// still answers a keystroke: the input that froze once the window filled.
func runUntilThenEcho(t *testing.T, conn *client.TerminalConn, command, marker string) string {
	t.Helper()
	if _, err := conn.Write([]byte(command)); err != nil {
		t.Fatalf("write command: %v", err)
	}
	out := readTerminalUntil(t, conn, marker, 15*time.Second)
	if _, err := conn.Write([]byte("echo AFTER_$((40+2))\n")); err != nil {
		t.Fatalf("write follow-up: %v", err)
	}
	readTerminalUntil(t, conn, "AFTER_42", 10*time.Second)
	return out
}
