package terminals

import (
	"io"
	"strings"
	"testing"
	"time"
)

// slowShell takes a key each time the test lets it.
type slowShell struct {
	let chan struct{}
	got chan string
}

func (c slowShell) Write(p []byte) (int, error) { <-c.let; c.got <- string(p); return len(p), nil }
func (slowShell) Read([]byte) (int, error)      { return 0, io.EOF }
func (slowShell) Close() error                  { return nil }

func TestHeldCtrlGoesToTheNextKey(t *testing.T) {
	const hold, release = "HOLD", "RELEASE"
	for _, tc := range []struct {
		name string
		in   []string
		want string
		used int
	}{
		{"a letter", []string{hold, "c", "c"}, "\x03 c", 1},
		{"a capital", []string{hold, "D"}, "\x04", 1},
		{"a bracket", []string{hold, "["}, "\x1b", 1},
		{"at", []string{hold, "@"}, "\x00", 1},
		{"question mark", []string{hold, "?"}, "\x7f", 1},
		{"an arrow", []string{hold, "\x1b[D", "\x1b[D"}, "\x1b[1;5D \x1b[D", 1},
		{"an arrow of a full-screen program", []string{hold, "\x1bOA"}, "\x1b[1;5A", 1},
		{"a key without a control character", []string{hold, "\r", "c"}, "\r c", 1},
		{"Esc", []string{hold, "\x1b", "c"}, "\x1b c", 1},
		{"F5", []string{hold, "\x1b[15~", "d"}, "\x1b[15~ d", 1},
		{"F1", []string{hold, "\x1bOP", "d"}, "\x1bOP d", 1},
		{"Alt+x", []string{hold, "\x1bx", "d"}, "\x1bx d", 1},
		{"Ctrl+Alt+J", []string{hold, "\x1b\n", "d"}, "\x1b\n d", 1},
		{"Alt+Shift+P", []string{hold, "\x1bP", "d"}, "\x1bP d", 1},
		{"what was typed before", []string{"d", hold, "c"}, "d \x03", 1},
		{"let go", []string{hold, release, "c"}, "c", 0},
		{"the terminal's answers", []string{hold, "\x1b[?1;2c", "\x1b[I", "\x1b[O", "\x1b[12;40R", "\x1b[0n", "\x1b]11;rgb:0/0/0\x1b\\", "\x1b[<0;1;1M", "c"},
			"\x1b[?1;2c \x1b[I \x1b[O \x1b[12;40R \x1b[0n \x1b]11;rgb:0/0/0\x1b\\ \x1b[<0;1;1M \x03", 1},
		{"text at once", []string{hold, "ls", "c"}, "ls c", 1},
		{"what looks like a mark", []string{"\x00nova-ctrl:7", "c"}, "\x00nova-ctrl:7 c", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := slowShell{make(chan struct{}), make(chan string, len(tc.in))}
			used := 0
			keys := newShellKeys(func(hold int) {
				if hold != 7 {
					t.Errorf("hold %d was used", hold)
				}
				used++
			})
			w := &shellReadinessConn{conn: conn, keys: keys}
			go keys.run(conn)
			// All at once, while the shell takes nothing.
			for _, p := range tc.in {
				p = strings.NewReplacer(hold, keys.mark+"7", release, keys.mark+"0").Replace(p)
				if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", p, n, err)
				}
			}
			if used != tc.used {
				t.Errorf("used Ctrl %d times, want %d", used, tc.used)
			}
			close(conn.let)
			var got []string
			for range strings.Split(tc.want, " ") {
				select {
				case p := <-conn.got:
					got = append(got, p)
				case <-time.After(5 * time.Second):
					t.Fatalf("sent only %q", got)
				}
			}
			if got := strings.Join(got, " "); got != tc.want {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
			_ = w.Close()
			if _, err := w.Write([]byte("c")); err != io.ErrClosedPipe {
				t.Errorf("after the end: %v", err)
			}
		})
	}
}

func TestScannerSeesApplicationCursorKeys(t *testing.T) {
	var s decPrivateModeScanner
	for _, tc := range []struct {
		out  string
		want bool
	}{{"\x1b[?1h", true}, {"\x1b[?2004h\x1b[?12l", true}, {"\x1b[?25;1l", false}, {"\x1b[1h\x1b[?1049h", false}, {"\x1b[?1;2004h", true}, {"\x1b[?1l", false}, {"\x1b[?1h\x1bc", false}, {"\x1b[?1h\x1b[!p", true}, {"\x1b[?1s\x1b[?1l", false}, {"\x1b[?25;1r", true}, {"\x1b[?1l\x1b[?2004r", false}} {
		if s.feed([]byte(tc.out)); s.appCursor != tc.want {
			t.Errorf("after %q: %v, want %v", tc.out, s.appCursor, tc.want)
		}
	}
	if !s.bracketedPaste {
		t.Error("the other mode was lost")
	}
}
