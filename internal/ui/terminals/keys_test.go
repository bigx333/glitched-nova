package terminals

import (
	"bytes"
	"testing"
)

type keptConn struct{ bytes.Buffer }

func (*keptConn) Close() error { return nil }

func TestHeldCtrlGoesToTheNextKey(t *testing.T) {
	hold, release := ctrlMark+"7", ctrlMark+"0"
	for _, tc := range []struct {
		name string
		in   []string
		want string
		used int
	}{
		{"a letter", []string{hold, "c", "c"}, "\x03c", 1},
		{"a capital", []string{hold, "D"}, "\x04", 1},
		{"a bracket", []string{hold, "["}, "\x1b", 1},
		{"space", []string{hold, " "}, "\x00", 1},
		{"question mark", []string{hold, "?"}, "\x7f", 1},
		{"an arrow", []string{hold, "\x1b[D", "\x1b[D"}, "\x1b[1;5D\x1b[D", 1},
		{"an arrow of a full-screen program", []string{hold, "\x1bOA"}, "\x1b[1;5A", 1},
		{"a key without a control character", []string{hold, "\r", "c"}, "\rc", 1},
		{"what was typed before", []string{"d", hold, "c"}, "d\x03", 1},
		{"let go", []string{hold, release, "c"}, "c", 0},
		{"the terminal's answers", []string{hold, "\x1b[?1;2c", "\x1b[I", "c"}, "\x1b[?1;2c\x1b[I\x03", 1},
		{"text at once", []string{hold, "cd /", "c"}, "cd /c", 1},
		{"a paste", []string{hold, "\x1b[200~c\x1b[201~", "c"}, "\x1b[200~c\x1b[201~c", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var conn keptConn
			used := 0
			w := &shellReadinessConn{conn: &conn, keys: &shellKeys{used: func(hold int) {
				if hold != 7 {
					t.Errorf("hold %d was used", hold)
				}
				used++
			}}}
			for _, p := range tc.in {
				if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", p, n, err)
				}
			}
			if got := conn.String(); got != tc.want || used != tc.used {
				t.Errorf("sent %q, used Ctrl %d times; want %q, %d", got, used, tc.want, tc.used)
			}
		})
	}
}

func TestScannerSeesApplicationCursorKeys(t *testing.T) {
	var s decPrivateModeScanner
	for _, tc := range []struct {
		out  string
		want bool
	}{{"\x1b[?1h", true}, {"\x1b[?2004h\x1b[?12l", true}, {"\x1b[?25;1l", false}, {"\x1b[1h\x1b[?1049h", false}, {"\x1b[?1;2004h", true}, {"\x1b[?1l", false}} {
		if s.feed([]byte(tc.out)); s.appCursor != tc.want {
			t.Errorf("after %q: %v, want %v", tc.out, s.appCursor, tc.want)
		}
	}
	if !s.bracketedPaste {
		t.Error("the other mode was lost")
	}
}
