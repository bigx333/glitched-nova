package server_test

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

func openShell(t *testing.T, cli *client.Client, script string) *client.TerminalConn {
	t.Helper()
	program := filepath.Join(t.TempDir(), "shell")
	testscript.Write(t, program, "#!/bin/sh\n"+script+"\n")
	sess, err := cli.TerminalCreate(t.Context(), protocol.TerminalCreateParams{Cwd: t.TempDir(), Shell: program, Cols: 120, Rows: 32})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := cli.OpenTerminalConn(context.Background(), client.TerminalConnOptions{TerminalID: sess.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readAll(t *testing.T, conn io.Reader) []byte {
	t.Helper()
	got := make(chan []byte, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, conn)
		got <- buf.Bytes()
	}()
	select {
	case out := <-got:
		return out
	case <-time.After(20 * time.Second):
		t.Fatal("the shell hangs")
		return nil
	}
}

func TestShellFloodSizeAndExitCode(t *testing.T) {
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// A terminal attach opens a stream before the viewer is subscribed.
	// Let the shell flood it only after we have read from that stream.
	conn := openShell(t, cli, "printf READY; read x; yes 0123456789012345678901234567890123456789 | head -c 3000000; echo END; exit 3")
	if ready := readAll(t, io.LimitReader(conn, 5)); string(ready) != "READY" {
		t.Fatalf("the shell sent %q before the flood", ready)
	}
	if _, err := conn.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	out := readAll(t, conn)
	if !bytes.Contains(out[max(0, len(out)-100):], []byte("END")) {
		t.Fatalf("the flood stops after %d bytes", len(out))
	}
	if code, ok := conn.ExitCode(); !ok || code != 3 {
		t.Fatalf("exit code %d, %v", code, ok)
	}

	conn = openShell(t, cli, "read x; stty size")
	if err := conn.Resize(77, 21); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	if out := string(readAll(t, conn)); !strings.Contains(out, "21 77") {
		t.Fatalf("the shell's size: %q", out)
	}

	// The smallest of two windows counts, and the other one when that is gone.
	conn = openShell(t, cli, `for want in "40 60" "40 100"; do
		n=0; until [ "$(stty size)" = "$want" ] || [ $n -gt 200 ]; do sleep 0.05; n=$((n+1)); done
		stty size
	done`)
	other, err := cli.OpenTerminalConn(context.Background(), client.TerminalConnOptions{TerminalID: conn.TerminalID()})
	if err != nil {
		t.Fatal(err)
	}
	for c, size := range map[*client.TerminalConn][2]int{conn: {100, 40}, other: {60, 50}} {
		if err := c.Resize(size[0], size[1]); err != nil {
			t.Fatal(err)
		}
	}
	// The first size shows before the other window goes.
	first := make([]byte, 256)
	n, err := conn.Read(first)
	if err != nil {
		t.Fatal(err)
	}
	_ = other.Close()
	if out := string(first[:n]) + string(readAll(t, conn)); !strings.Contains(out, "40 60") || !strings.Contains(out, "40 100") {
		t.Fatalf("the sizes of two windows on one shell: %q", out)
	}
}

// The daemon says on the stream that it has no such shell, not on the attach.
func TestAttachToAShellThatIsNotThere(t *testing.T) {
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	conn, err := cli.OpenTerminalConn(t.Context(), client.TerminalConnOptions{TerminalID: "term_none"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if readAll(t, conn); !conn.Missing() {
		t.Error("the shell doesn't count as missing")
	}
	if there := openShell(t, cli, "exit 0"); len(readAll(t, there)) != 0 || there.Missing() {
		t.Error("a shell that was there counts as missing")
	}
}
