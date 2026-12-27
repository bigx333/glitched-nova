package server_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

func openShell(t *testing.T, cli *client.Client, script string) *client.TerminalConn {
	t.Helper()
	program := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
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

	conn := openShell(t, cli, "sleep 0.2; yes 0123456789012345678901234567890123456789 | head -c 3000000; echo END; exit 3")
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
