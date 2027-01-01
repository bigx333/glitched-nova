//go:build unix

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// A real novad that is stopped is noticed, and one that has far more to do than it
// can is not taken for it.
func TestBusyIsNotHung(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	token := filepath.Join(dir, "remote-token")
	if err := lifecycle.WriteRemoteToken(token, "tok"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", token)
	cmd.Env = append(os.Environ(), envTestNovad+"=real", "GORACE=atexit_sleep_ms=0", "GOMAXPROCS=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // also ends one that is stopped
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(30 * time.Second); ticketStatus(t, addr, "tok") != 200; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("novad doesn't start")
		}
	}
	connect := func(silence time.Duration, lost func()) *client.Client {
		t.Helper()
		c, err := client.New(client.Options{
			StaticConfig: &protocol.BootstrapConfig{HTTPURL: "http://" + addr, WSURL: "ws://" + addr + "/ws", Token: "tok"},
			SilenceLimit: silence, OnSilent: lost,
		})
		if err == nil {
			err = c.Connect(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	silent := make(chan time.Time, 8)
	hub := connect(10*time.Second, func() { silent <- time.Now() })

	// It has one processor, and many requests at once that each write its database.
	busy, done := context.WithTimeout(t.Context(), 21*time.Second)
	defer done()
	var wg sync.WaitGroup
	load := connect(0, nil)
	var mu sync.Mutex
	var calls int
	var slowest time.Duration
	for i := range 200 {
		wg.Go(func() {
			for n := 0; busy.Err() == nil; n++ {
				start := time.Now()
				err := load.Call(busy, protocol.MethodIssueCreate, protocol.IssueCreateParams{Title: fmt.Sprint(i, "-", n), Description: strings.Repeat("x", 20000)}, nil)
				if busy.Err() != nil {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				calls, slowest = calls+1, max(slowest, time.Since(start))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("%d requests, the slowest took %v", calls, slowest)
	if len(silent) != 0 || hub.State() != client.StateConnected {
		t.Fatalf("a busy novad was taken for a hung one, %s", hub.State())
	}
	if calls == 0 {
		t.Fatal("it had no work")
	}

	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	select {
	case at := <-silent:
		t.Logf("noticed after %v", at.Sub(start))
	case <-time.After(40 * time.Second):
		t.Fatal("a hung novad was not noticed")
	}
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for hub.State() != client.StateConnected && ctx.Err() == nil {
		_ = hub.RedialNow(ctx)
	}
	if h, err := hub.DaemonHealth(ctx); err != nil || h.PID != cmd.Process.Pid {
		t.Errorf("after it went on: %+v, %v", h, err)
	}
}
