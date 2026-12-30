package terminals

import (
	"io"
	"strings"
	"testing"
	"time"
)

func TestDecPrivateModeScannerBracketedPaste(t *testing.T) {
	t.Run("simple enable and reset", func(t *testing.T) {
		var s decPrivateModeScanner
		s.feed([]byte("prompt$ \x1b[?2004h"))
		if !s.bracketedPaste {
			t.Fatal("expected bracketedPaste true after ?2004h")
		}
		s.feed([]byte("\x1b[?2004l"))
		if s.bracketedPaste {
			t.Fatal("expected bracketedPaste false after ?2004l")
		}
	})

	t.Run("split across byte boundaries", func(t *testing.T) {
		var s decPrivateModeScanner
		for _, chunk := range []string{"\x1b", "[", "?", "20", "04", "h"} {
			s.feed([]byte(chunk))
		}
		if !s.bracketedPaste {
			t.Fatal("expected bracketedPaste true after split ?2004h")
		}
		for _, chunk := range []string{"\x1b[", "?200", "4", "l"} {
			s.feed([]byte(chunk))
		}
		if s.bracketedPaste {
			t.Fatal("expected bracketedPaste false after split ?2004l")
		}
	})

	t.Run("compound private mode parameters", func(t *testing.T) {
		var s decPrivateModeScanner
		s.feed([]byte("\x1b[?1;2004h"))
		if !s.bracketedPaste {
			t.Fatal("expected bracketedPaste true after ?1;2004h")
		}
		s.feed([]byte("\x1b[?2004;1004l"))
		if s.bracketedPaste {
			t.Fatal("expected bracketedPaste false after ?2004;1004l")
		}
		s.feed([]byte("\x1b[?25;2004;1000h"))
		if !s.bracketedPaste {
			t.Fatal("expected bracketedPaste true after ?25;2004;1000h")
		}
	})

	t.Run("ignores non-matching and aborted sequences", func(t *testing.T) {
		var s decPrivateModeScanner
		s.feed([]byte("\x1b[2004h\x1b[?2004$p\x1b[?20040h\x1b[?200h"))
		if s.bracketedPaste {
			t.Fatal("expected non-matching sequences to keep bracketedPaste false")
		}
		s.feed([]byte("\x1b[?20\x1b[?2004h"))
		if !s.bracketedPaste {
			t.Fatal("expected valid ?2004h after aborted ESC sequence to set bracketedPaste true")
		}
	})
}

type stubChunkConn struct {
	chunks      [][]byte
	idx         int
	resizedCols int
	resizedRows int
	beforeRead  func(readIndex int)
}

func (c *stubChunkConn) Read(p []byte) (int, error) {
	if c.beforeRead != nil {
		c.beforeRead(c.idx)
	}
	if c.idx >= len(c.chunks) {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[c.idx])
	c.idx++
	return n, nil
}

func (c *stubChunkConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *stubChunkConn) Close() error                { return nil }
func (c *stubChunkConn) Resize(cols, rows int) error {
	c.resizedCols, c.resizedRows = cols, rows
	return nil
}

func TestShellReadinessConnNotifiesAfterChunkAppliedAndForwardsResize(t *testing.T) {
	var events []string
	stub := &stubChunkConn{
		chunks: [][]byte{
			[]byte("hello "),
			[]byte("\x1b[?2004h"),
			[]byte("world"),
		},
		beforeRead: func(readIndex int) {
			events = append(events, "read")
		},
	}

	wrapped := &shellReadinessConn{
		conn: stub,
		onApplied: func(sawOutput, bracketed bool) {
			if bracketed {
				events = append(events, "applied:bracket")
			} else if sawOutput {
				events = append(events, "applied:out")
			}
		},
	}

	// Must NOT implement ResizePixels (plugins/terminal prefers ResizePixels over Resize).
	if _, hasResizePixels := any(wrapped).(interface {
		ResizePixels(cols, rows, cellWidth, cellHeight int) error
	}); hasResizePixels {
		t.Fatal("shellReadinessConn must not implement ResizePixels")
	}

	if err := wrapped.Resize(120, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if stub.resizedCols != 120 || stub.resizedRows != 40 {
		t.Fatalf("forwarded Resize = (%d, %d), want (120, 40)", stub.resizedCols, stub.resizedRows)
	}

	buf := make([]byte, 64)
	for {
		_, err := wrapped.Read(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
	}

	want := []string{"read", "applied:out", "read", "applied:bracket", "read", "read"}
	if len(events) != len(want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("events[%d] = %q, want %q (full=%v)", i, events[i], want[i], events)
		}
	}
}

type sizedConn struct {
	io.Reader
	io.Writer
}

func (sizedConn) Close() error { return nil }

// What a shell sent before is drawn at the view's width, not at 80 columns.
func TestShellIsReadOnceItHasASize(t *testing.T) {
	for name, begin := range map[string]func(w *shellReadinessConn){
		"a size":  func(w *shellReadinessConn) { _ = w.Resize(40, 20) },
		"closed":  func(w *shellReadinessConn) { _ = w.Close() },
		"no view": func(*shellReadinessConn) {}, // after sizeWait
	} {
		w := &shellReadinessConn{conn: sizedConn{Reader: strings.NewReader("$ ")}, ready: make(chan struct{})}
		read := make(chan int)
		go func() { n, _ := w.Read(make([]byte, 8)); read <- n }()
		select {
		case <-read:
			t.Errorf("%s: read before", name)
			continue
		case <-time.After(50 * time.Millisecond):
		}
		begin(w)
		select {
		case <-read:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: never read", name)
		}
	}
}
