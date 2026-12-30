package pty

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func collectUntil(t *testing.T, ch <-chan protocol.TerminalEvent, timeout time.Duration, pred func(accum string, evs []protocol.TerminalEvent) bool) (string, []protocol.TerminalEvent) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var buf strings.Builder
	var evs []protocol.TerminalEvent
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return buf.String(), evs
			}
			evs = append(evs, ev)
			if ev.DataBase64 != "" {
				if raw, err := base64.StdEncoding.DecodeString(ev.DataBase64); err == nil {
					buf.Write(raw)
				}
			}
			if pred(buf.String(), evs) {
				return buf.String(), evs
			}
		case <-timer.C:
			return buf.String(), evs
		}
	}
}

func TestPTYEchoWriteResizeAndDetach(t *testing.T) {
	mgr := NewManager()
	defer mgr.CloseAll()

	cwd := t.TempDir()
	sess, err := mgr.Create(context.Background(), CreateParams{
		ThreadID: "thread-1",
		Cwd:      cwd,
		Shell:    "/bin/sh",
		Args:     []string{"-i"},
		Cols:     100,
		Rows:     40,
		Env: map[string]string{
			"PS1":      "$ ",
			"NOVA_TAG": "hello-pty",
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !sess.Running || sess.PID <= 0 {
		t.Fatalf("expected running session with PID, got %+v", sess)
	}

	sub1, err := mgr.Subscribe(sess.ID, "viewer-1", 0, 120, 40)
	if err != nil {
		t.Fatalf("Subscribe viewer-1: %v", err)
	}
	// Multi-viewer sizing: viewer-2 is narrower & shorter -> PTY shrinks to min(cols), min(rows).
	sub2, err := mgr.Subscribe(sess.ID, "viewer-2", 0, 80, 24)
	if err != nil {
		t.Fatalf("Subscribe viewer-2: %v", err)
	}

	got, ok := mgr.Get(sess.ID)
	if !ok {
		t.Fatalf("Get failed")
	}
	if got.Cols != 80 || got.Rows != 24 {
		t.Fatalf("expected multi-viewer min size 80x24, got %dx%d", got.Cols, got.Rows)
	}

	// Resize viewer-2 larger -> min across (120x40, 90x30) becomes 90x30.
	if err := mgr.Resize(sess.ID, "viewer-2", 90, 30); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	got, _ = mgr.Get(sess.ID)
	if got.Cols != 90 || got.Rows != 30 {
		t.Fatalf("expected resized min 90x30, got %dx%d", got.Cols, got.Rows)
	}

	// Write commands and check echo + stty size + clean env.
	if err := mgr.Write(sess.ID, []byte("echo MARKER_$NOVA_TAG && stty size\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	out, evs := collectUntil(t, sub1.Events(), 4*time.Second, func(accum string, _ []protocol.TerminalEvent) bool {
		return strings.Contains(accum, "MARKER_hello-pty") && strings.Contains(accum, "30 90")
	})
	if !strings.Contains(out, "MARKER_hello-pty") {
		t.Fatalf("expected MARKER_hello-pty in output, got: %q", out)
	}
	if !strings.Contains(out, "30 90") {
		t.Fatalf("expected stty size '30 90' in output, got: %q", out)
	}

	// Verify detach != close: close both viewers, session stays running.
	sub2.Close()
	got, _ = mgr.Get(sess.ID)
	if got.Cols != 120 || got.Rows != 40 {
		t.Fatalf("after viewer-2 detach expected 120x40, got %dx%d", got.Cols, got.Rows)
	}
	sub1.Close()

	got, ok = mgr.Get(sess.ID)
	if !ok || !got.Running {
		t.Fatalf("expected session to stay running after all viewers detach, got %+v", got)
	}

	// Replay from afterSeq: subscribe with afterSeq=0 should replay full history containing MARKER.
	lastSeq := evs[len(evs)-1].Seq
	sub3, err := mgr.Subscribe(sess.ID, "viewer-3", 0, 100, 30)
	if err != nil {
		t.Fatalf("Subscribe viewer-3: %v", err)
	}
	replayed, _ := collectUntil(t, sub3.Events(), 2*time.Second, func(accum string, _ []protocol.TerminalEvent) bool {
		return strings.Contains(accum, "MARKER_hello-pty")
	})
	if !strings.Contains(replayed, "MARKER_hello-pty") {
		t.Fatalf("expected replay to include MARKER_hello-pty, got %q", replayed)
	}
	sub3.Close()

	// Replay from afterSeq = lastSeq should NOT duplicate earlier events, only new output.
	sub4, err := mgr.Subscribe(sess.ID, "viewer-4", lastSeq, 100, 30)
	if err != nil {
		t.Fatalf("Subscribe viewer-4: %v", err)
	}
	if err := mgr.Write(sess.ID, []byte("echo AFTER_SEQ_OK\n")); err != nil {
		t.Fatalf("Write afterSeq: %v", err)
	}
	afterOut, _ := collectUntil(t, sub4.Events(), 3*time.Second, func(accum string, _ []protocol.TerminalEvent) bool {
		return strings.Contains(accum, "AFTER_SEQ_OK")
	})
	if !strings.Contains(afterOut, "AFTER_SEQ_OK") {
		t.Fatalf("expected AFTER_SEQ_OK, got %q", afterOut)
	}
	sub4.Close()

	// Kill terminates session cleanly.
	if err := mgr.Kill(sess.ID); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	got, _ = mgr.Get(sess.ID)
	if got.Running {
		t.Fatalf("expected session to be exited after Kill")
	}
}

func TestPTYWriteCapAndInputDedupAndEnvBlocklist(t *testing.T) {
	clean := BuildCleanEnv([]string{
		"PATH=/usr/bin:/bin",
		"TMUX=/tmp/tmux-1000/default,123,0",
		"TMUX_PANE=%1",
		"STY=1234.pts",
		"WINDOW=2",
		"ZELLIJ=0",
		"ZELLIJ_SESSION_NAME=foo",
		"PORT=3000",
		"ELECTRON_RUN_AS_NODE=1",
		"MYGO_GENERATE=1",
		"HOME=/tmp/home",
	}, nil)

	envMap := make(map[string]string, len(clean))
	for _, kv := range clean {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}
	for _, blocked := range []string{
		"TMUX", "TMUX_PANE", "STY", "WINDOW", "ZELLIJ", "ZELLIJ_SESSION_NAME",
		"PORT", "ELECTRON_RUN_AS_NODE", "MYGO_GENERATE",
	} {
		if _, present := envMap[blocked]; present {
			t.Fatalf("expected %s to be stripped by env blocklist", blocked)
		}
	}
	if envMap["TERM"] != "xterm-256color" || envMap["COLORTERM"] != "truecolor" {
		t.Fatalf("expected TERM=xterm-256color & COLORTERM=truecolor, got %q / %q", envMap["TERM"], envMap["COLORTERM"])
	}

	mgr := NewManager(WithMaxTerminals(2))
	defer mgr.CloseAll()

	cwd := t.TempDir()
	s1, err := mgr.Create(context.Background(), CreateParams{Cwd: cwd, Shell: "/bin/sh", Args: []string{"-c", "cat"}})
	if err != nil {
		t.Fatalf("Create s1: %v", err)
	}
	if _, err := mgr.Create(context.Background(), CreateParams{Cwd: cwd, Shell: "/bin/sh", Args: []string{"-c", "cat"}}); err != nil {
		t.Fatalf("Create s2: %v", err)
	}
	// Third session hits cap.
	if _, err := mgr.Create(context.Background(), CreateParams{Cwd: cwd, Shell: "/bin/sh", Args: []string{"-c", "cat"}}); !errors.Is(err, ErrTooManyTerminals) {
		t.Fatalf("expected ErrTooManyTerminals, got %v", err)
	}

	// Write > 64 KiB rejected.
	tooBig := make([]byte, MaxInputBytes+1)
	if err := mgr.Write(s1.ID, tooBig); !errors.Is(err, ErrInputTooLarge) {
		t.Fatalf("expected ErrInputTooLarge, got %v", err)
	}

	// Client inputSeq deduplication.
	sub, err := mgr.Subscribe(s1.ID, "v1", 0, 80, 24)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	if err := mgr.WriteFromClient(s1.ID, "client-A", 1, []byte("DEDUP_ONCE\n")); err != nil {
		t.Fatalf("WriteFromClient #1: %v", err)
	}
	// Replayed seq 1 must be ignored.
	if err := mgr.WriteFromClient(s1.ID, "client-A", 1, []byte("DEDUP_DUP\n")); err != nil {
		t.Fatalf("WriteFromClient dup: %v", err)
	}
	if err := mgr.WriteFromClient(s1.ID, "client-A", 2, []byte("DEDUP_DONE\n")); err != nil {
		t.Fatalf("WriteFromClient #2: %v", err)
	}

	out, _ := collectUntil(t, sub.Events(), 3*time.Second, func(accum string, _ []protocol.TerminalEvent) bool {
		return strings.Contains(accum, "DEDUP_DONE")
	})
	if !strings.Contains(out, "DEDUP_ONCE") || strings.Contains(out, "DEDUP_DUP") {
		t.Fatalf("unexpected dedup output: %q", out)
	}
}

func TestPTYSlowSubscriberOverflowResyncAndExitFlush(t *testing.T) {
	// Use a tight 4 KiB overflow cap and 16 KiB replay ring to deterministically
	// exercise slow-subscriber overflow resync without needing 8 MiB of test traffic.
	mgr := NewManager(
		WithReplayBytes(16<<10),
		WithMaxQueuedOutput(4<<10),
		WithBatchWindow(2*time.Millisecond),
		WithExitedTTL(120*time.Millisecond),
	)
	defer mgr.CloseAll()

	cwd := t.TempDir()
	// Wait briefly so slow-viewer subscribes before output bursts, then emit ~40 KiB and exit 0.
	sess, err := mgr.Create(context.Background(), CreateParams{
		Cwd:   cwd,
		Shell: "/bin/sh",
		Args: []string{
			"-c",
			`sleep 0.05; i=0; while [ $i -lt 500 ]; do printf "LINE_%04d_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789\n" $i; i=$((i+1)); done; printf "FINAL_MARKER_END\n"`,
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Subscribe and intentionally do NOT read immediately so the subscriber queue overflows.
	sub, err := mgr.Subscribe(sess.ID, "slow-viewer", 0, 80, 24)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer sub.Close()

	// Wait until the process finishes and flushes its exit event.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := mgr.Get(sess.ID)
		if ok && !snap.Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	snap, ok := mgr.Get(sess.ID)
	if !ok || snap.Running {
		t.Fatalf("expected command to exit cleanly, got %+v", snap)
	}

	// Now drain subscriber events: we should observe a TerminalEventResync AND FINAL_MARKER_END AND Exit.
	out, evs := collectUntil(t, sub.Events(), 3*time.Second, func(_ string, evs []protocol.TerminalEvent) bool {
		for _, ev := range evs {
			if ev.Kind == protocol.TerminalEventExit {
				return true
			}
		}
		return false
	})

	sawResync := false
	sawExit := false
	for _, ev := range evs {
		if ev.Kind == protocol.TerminalEventResync {
			sawResync = true
		}
		if ev.Kind == protocol.TerminalEventExit && ev.ExitCode != nil && *ev.ExitCode == 0 {
			sawExit = true
		}
	}
	if !sawResync {
		t.Fatalf("expected slow subscriber to receive TerminalEventResync, got %d events", len(evs))
	}
	if !sawExit {
		t.Fatalf("expected TerminalEventExit(0), got events: %+v", evs)
	}
	if !strings.Contains(out, "FINAL_MARKER_END") {
		t.Fatalf("expected FINAL_MARKER_END flushed before exit, got tail: %q", out[max(0, len(out)-200):])
	}

	// Wait for exited TTL reaper to clean up the session.
	reapDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(reapDeadline) {
		if _, exists := mgr.Get(sess.ID); !exists {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected exited session %s to be reaped after ExitedTTL", sess.ID)
}

func TestBuildCleanEnvScrubsDaemonTokens(t *testing.T) {
	clean := BuildCleanEnv([]string{
		"PATH=/usr/bin",
		"NOVA_REMOTE_TOKEN=dummy",
		"NOVA_HUB_TOKEN=dummy",
		"KEEP=1",
	}, nil)

	envMap := make(map[string]string, len(clean))
	for _, entry := range clean {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			envMap[k] = v
		}
	}
	for _, blocked := range []string{"NOVA_REMOTE_TOKEN", "NOVA_HUB_TOKEN"} {
		if _, present := envMap[blocked]; present {
			t.Fatalf("expected %s to be stripped by BuildCleanEnv", blocked)
		}
	}
	if envMap["KEEP"] != "1" {
		t.Fatalf("expected KEEP=1 to be preserved, got %q", envMap["KEEP"])
	}
	if envMap["PATH"] != "/usr/bin" {
		t.Fatalf("expected PATH=/usr/bin to be preserved, got %q", envMap["PATH"])
	}
}

func TestPTYConcurrentWriteResizeDuringExit(t *testing.T) {
	mgr := NewManager()
	defer mgr.CloseAll()

	cwd := t.TempDir()
	for iter := 0; iter < 20; iter++ {
		args := []string{"-c", "sleep 0.015"}
		useKill := iter%2 == 1
		if useKill {
			args = []string{"-c", "cat"}
		}

		sess, err := mgr.Create(context.Background(), CreateParams{
			ThreadID: "race-thread",
			Cwd:      cwd,
			Shell:    "/bin/sh",
			Args:     args,
			Cols:     80,
			Rows:     24,
		})
		if err != nil {
			t.Fatalf("iter %d: Create: %v", iter, err)
		}

		stop := make(chan struct{})
		var wg sync.WaitGroup
		errCh := make(chan error, 64)

		checkErr := func(err error) {
			if err == nil || errors.Is(err, ErrSessionClosed) || errors.Is(err, ErrSessionNotFound) {
				return
			}
			msg := err.Error()
			if strings.Contains(msg, "pty: write failed:") || strings.Contains(msg, "pty: resize:") {
				return
			}
			select {
			case errCh <- err:
			default:
			}
		}

		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						checkErr(mgr.Write(sess.ID, []byte("a")))
					}
				}
			}()
		}

		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
						checkErr(mgr.Resize(sess.ID, "viewer-race", 80+(id+i)%20, 24+(id+i)%10))
					}
				}
			}(g)
		}

		if useKill {
			time.Sleep(5 * time.Millisecond)
			_ = mgr.Kill(sess.ID)
		} else {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				snap, ok := mgr.Get(sess.ID)
				if !ok || !snap.Running {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
		}

		close(stop)
		wg.Wait()
		_ = mgr.Kill(sess.ID)

		select {
		case err := <-errCh:
			t.Fatalf("iter %d: unexpected error during concurrent write/resize/exit: %v", iter, err)
		default:
		}
	}
}

// A viewer hears what of the output another one was sent before, and so was
// answered. What came before the first is still open.
// A viewer that was too slow gets what it missed as new, and only that.
func TestPTYResyncSaysWhatWasShown(t *testing.T) {
	m := NewManager(WithMaxQueuedOutput(1 << 10))
	defer m.CloseAll()
	sess, err := m.Create(context.Background(), CreateParams{Cwd: t.TempDir(), Shell: "/bin/sh", Args: []string{"-c", "sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	s := m.sessions[sess.ID]
	m.mu.RUnlock()
	sub, err := m.Subscribe(sess.ID, "slow", 0, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	s.publishData([]byte("OLD"))
	_, evs := collectUntil(t, sub.Events(), 5*time.Second, func(out string, _ []protocol.TerminalEvent) bool { return out == "OLD" })
	for _, ev := range evs {
		sub.Send(ev)
	}

	filler := strings.Repeat("x", 600)
	for range 4 {
		s.publishData([]byte(filler))
	}
	s.publishData([]byte("QUESTION"))
	_, evs = collectUntil(t, sub.Events(), 5*time.Second, func(out string, _ []protocol.TerminalEvent) bool { return strings.HasSuffix(out, "QUESTION") })
	resync := false
	for _, ev := range evs {
		ev = sub.Send(ev)
		data, _ := base64.StdEncoding.DecodeString(ev.DataBase64)
		resync = resync || ev.Kind == protocol.TerminalEventResync
		if strings.Contains(string(data), "QUESTION") && ev.Shown {
			t.Error("the question looks answered")
		}
		if strings.Contains(string(data), "OLD") && !ev.Shown {
			t.Error("the old output looks new")
		}
	}
	if !resync {
		t.Error("the viewer wasn't too slow")
	}
}

// Output that comes while a resync is made reaches the viewer once.
func TestPTYResyncRepeatsNothingNew(t *testing.T) {
	m := NewManager(WithMaxQueuedOutput(64))
	defer m.CloseAll()
	sess, err := m.Create(context.Background(), CreateParams{Cwd: t.TempDir(), Shell: "/bin/sh", Args: []string{"-c", "sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	s := m.sessions[sess.ID]
	m.mu.RUnlock()
	sub, err := m.Subscribe(sess.ID, "slow", 0, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	filler := []byte(strings.Repeat("x", 60))
	s.publishData(filler)
	for waits := false; !waits; time.Sleep(time.Millisecond) { // to be read
		sub.sub.mu.Lock()
		waits = sub.sub.inFlight
		sub.sub.mu.Unlock()
	}
	s.publishData(filler)
	s.publishData(filler) // too much

	// More output comes: it is buffered, and queued only after the resync.
	s.mu.Lock()
	ev := s.ring.appendData(s.id, []byte("END"), time.Now())
	s.mu.Unlock()
	next := func() protocol.TerminalEvent {
		t.Helper()
		select {
		case got := <-sub.Events():
			return sub.Send(got)
		case <-time.After(5 * time.Second):
			t.Fatal("nothing came")
			return protocol.TerminalEvent{}
		}
	}
	next()
	if got := next(); got.Kind != protocol.TerminalEventResync {
		t.Fatalf("got %s, want a resync", got.Kind)
	}
	sub.sub.enqueue(ev, 3)
	s.publishData([]byte("NEXT"))
	seen := map[int64]bool{}
	for !seen[ev.Seq+1] {
		got := next()
		if seen[got.Seq] {
			t.Errorf("event %d came twice", got.Seq)
		}
		seen[got.Seq] = true
	}
	if !seen[ev.Seq] {
		t.Error("END didn't come")
	}
}

func TestPTYSaysWhatWasShown(t *testing.T) {
	m := NewManager()
	defer m.CloseAll()
	sess, err := m.Create(context.Background(), CreateParams{Cwd: t.TempDir(), Shell: "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	s := m.sessions[sess.ID]
	m.mu.RUnlock()
	s.publishData([]byte("FIRST"))

	// until reads until text comes, and returns whether that was shown before.
	until := func(sub *Subscription, text string) bool {
		t.Helper()
		for {
			select {
			case ev := <-sub.Events():
				ev = sub.Send(ev)
				if data, _ := base64.StdEncoding.DecodeString(ev.DataBase64); strings.Contains(string(data), text) {
					return ev.Shown
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %s", text)
			}
		}
	}
	early, err := m.Subscribe(sess.ID, "early", 0, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	early.Close() // before it got anything
	a, err := m.Subscribe(sess.ID, "a", 0, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	with, err := m.Subscribe(sess.ID, "with", 0, 80, 24) // before a was sent anything
	if err != nil {
		t.Fatal(err)
	}
	defer with.Close()
	if until(a, "FIRST") {
		t.Error("nobody was sent FIRST before")
	}
	if !until(with, "FIRST") {
		t.Error("a was sent FIRST before")
	}
	s.publishData([]byte("SECOND"))
	if until(a, "SECOND") {
		t.Error("SECOND was new")
	}
	if until(with, "SECOND") {
		t.Error("SECOND was live for both")
	}
	a.Close()
	with.Close()
	s.publishData([]byte("THIRD")) // while nobody looks
	b, err := m.Subscribe(sess.ID, "b", 0, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if !until(b, "FIRST") || !until(b, "SECOND") {
		t.Error("the replay looks new")
	}
	if until(b, "THIRD") {
		t.Error("nobody was sent THIRD before")
	}
}
