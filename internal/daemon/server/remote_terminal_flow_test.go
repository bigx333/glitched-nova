package server_test

import (
	"context"
	"io"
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

// TestRemoteTerminalAttach_OutputBurstDoesNotStall drives a remote-host PTY
// through the hub exactly like the shell pane does (TerminalCreate with the
// remote HostID, then client.TerminalConn) and checks that output beyond one
// credit window still reaches the viewer. The local PTY path is the control.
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
		t.Run(tc.name, func(t *testing.T) {
			runBurstThroughHub(ctx, t, hub, hubClient, tc.hostID)
		})
	}
}

func runBurstThroughHub(ctx context.Context, t *testing.T, hub *server.Server, hubClient *client.Client, hostID string) {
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
	defer conn.Close()

	if _, err := conn.Write([]byte(burstCommand)); err != nil {
		t.Fatalf("write burst command: %v", err)
	}
	out := readTerminalUntil(t, conn, "END_901", 15*time.Second)
	if n := strings.Count(out, "BURST_"); n <= server.PTYWindowMaxChunks {
		t.Fatalf("expected more than %d output lines, got %d", server.PTYWindowMaxChunks, n)
	}

	// The shell must still answer after the burst: this is the keystroke that
	// froze for the user once the window filled.
	if _, err := conn.Write([]byte("echo AFTER_$((40+2))\n")); err != nil {
		t.Fatalf("write follow-up: %v", err)
	}
	readTerminalUntil(t, conn, "AFTER_42", 10*time.Second)
}
