package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestParseThreadLink(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		wantID string
		wantOK bool
	}{
		{name: "nova thread", input: "nova://thread/th-123", wantID: "th-123", wantOK: true},
		{name: "glitched-nova thread", input: "glitched-nova://thread/th-456", wantID: "th-456", wantOK: true},
		{name: "nova captain", input: "nova://captain/cap-7", wantID: "cap-7", wantOK: true},
		{name: "glitched-nova captain", input: "glitched-nova://captain/CAP-12", wantID: "CAP-12", wantOK: true},
		{name: "thread colon", input: "thread:th-9", wantID: "th-9", wantOK: true},
		{name: "thread colon code", input: "thread:THR-4", wantID: "THR-4", wantOK: true},
		{name: "thread double slash", input: "thread://th-10", wantID: "th-10", wantOK: true},
		{name: "conversation scheme", input: "conversation://conv-uuid-1", wantID: "conv-uuid-1", wantOK: true},
		{name: "case insensitive scheme and host", input: "NOVA://THREAD/th-MixedCase", wantID: "th-MixedCase", wantOK: true},
		{name: "case insensitive glitched-nova captain", input: "Glitched-Nova://Captain/cap-99", wantID: "cap-99", wantOK: true},
		{name: "case insensitive thread scheme", input: "THREAD:th-upper", wantID: "th-upper", wantOK: true},
		{name: "case insensitive conversation", input: "CONVERSATION://abc-123", wantID: "abc-123", wantOK: true},
		{name: "strips query fragment and trailing slash", input: "  nova://thread/th-42/?view=chat#bottom  ", wantID: "th-42", wantOK: true},
		{name: "strips query on thread colon", input: "thread:th-55?focus=1#msg-2", wantID: "th-55", wantOK: true},
		{name: "strips trailing slash on conversation", input: "conversation://c-88/", wantID: "c-88", wantOK: true},
		{name: "extra path segment takes first id", input: "nova://thread/th-77/messages", wantID: "th-77", wantOK: true},
		{name: "rejects empty nova thread", input: "nova://thread/", wantOK: false},
		{name: "rejects empty nova thread with query", input: "nova://thread/?a=1#frag", wantOK: false},
		{name: "rejects empty nova captain", input: "nova://captain", wantOK: false},
		{name: "rejects empty thread colon", input: "thread:", wantOK: false},
		{name: "rejects empty thread double slash", input: "thread:///", wantOK: false},
		{name: "rejects empty conversation", input: "conversation://", wantOK: false},
		{name: "rejects whitespace inside id", input: "nova://thread/th 123", wantOK: false},
		{name: "rejects nova issues", input: "nova://issues/ISS-1", wantOK: false},
		{name: "rejects http url", input: "https://example.com/thread/th-1", wantOK: false},
		{name: "rejects file link", input: "file:///tmp/thread.go", wantOK: false},
		{name: "rejects plain identifier", input: "th-123", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseThreadLink(tc.input)
			if ok != tc.wantOK || got != tc.wantID {
				t.Fatalf("ParseThreadLink(%q) = (%q, %v), want (%q, %v)", tc.input, got, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

func TestResolveThreadRef(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{
		{ID: "th-worker-1", Code: "THR-4", Title: "Worker 1"},
		{ID: "th-plain-2", Title: "Plain Thread"},
	}
	st.Captains = []protocol.Thread{
		{ID: "cap-main-1", Code: "CAP-12", Kind: protocol.ThreadKindCaptain, Title: "Main Captain"},
	}

	// Known bare IDs and case-insensitive Codes resolve to canonical IDs.
	knownCases := []struct {
		ref    string
		wantID string
		wantOK bool
	}{
		{ref: "th-worker-1", wantID: "th-worker-1", wantOK: true},
		{ref: "THR-4", wantID: "th-worker-1", wantOK: true},
		{ref: "thr-4", wantID: "th-worker-1", wantOK: true},
		{ref: "cap-main-1", wantID: "cap-main-1", wantOK: true},
		{ref: "CAP-12", wantID: "cap-main-1", wantOK: true},
		{ref: "cap-12", wantID: "cap-main-1", wantOK: true},
		{ref: "th-plain-2", wantID: "th-plain-2", wantOK: true},
		// Unknown bare code identifiers must NOT linkify.
		{ref: "unknownIdentifier", wantOK: false},
		{ref: "CAP-999", wantOK: false},
		{ref: "main.go", wantOK: false},
		{ref: "", wantOK: false},
	}

	for _, tc := range knownCases {
		gotID, ok := ResolveKnownThreadRef(st, tc.ref)
		if ok != tc.wantOK || gotID != tc.wantID {
			t.Errorf("ResolveKnownThreadRef(st, %q) = (%q, %v), want (%q, %v)", tc.ref, gotID, ok, tc.wantID, tc.wantOK)
		}
		gotMethodID, methodOK := st.ResolveKnownThreadRef(tc.ref)
		if methodOK != tc.wantOK || gotMethodID != tc.wantID {
			t.Errorf("st.ResolveKnownThreadRef(%q) = (%q, %v), want (%q, %v)", tc.ref, gotMethodID, methodOK, tc.wantID, tc.wantOK)
		}
	}

	// Explicit thread links resolve known Codes to canonical IDs AND fall back to raw ID for uncached/remote threads.
	explicitCases := []struct {
		ref    string
		wantID string
		wantOK bool
	}{
		{ref: "nova://thread/THR-4", wantID: "th-worker-1", wantOK: true},
		{ref: "nova://captain/cap-12", wantID: "cap-main-1", wantOK: true},
		{ref: "thread:cap-12", wantID: "cap-main-1", wantOK: true},
		{ref: "nova://thread/th-remote-999", wantID: "th-remote-999", wantOK: true},
		{ref: "glitched-nova://thread/th-older-88", wantID: "th-older-88", wantOK: true},
		{ref: "conversation://conv-remote-7", wantID: "conv-remote-7", wantOK: true},
		{ref: "th-worker-1", wantID: "th-worker-1", wantOK: true},
		{ref: "THR-4", wantID: "th-worker-1", wantOK: true},
		{ref: "ordinaryCodeSymbol", wantOK: false},
	}

	for _, tc := range explicitCases {
		gotID, ok := ResolveThreadRef(st, tc.ref)
		if ok != tc.wantOK || gotID != tc.wantID {
			t.Errorf("ResolveThreadRef(st, %q) = (%q, %v), want (%q, %v)", tc.ref, gotID, ok, tc.wantID, tc.wantOK)
		}
	}

	// Nil state still resolves explicit thread links, while rejecting bare refs.
	if id, ok := ResolveThreadRef(nil, "nova://thread/th-nil"); !ok || id != "th-nil" {
		t.Fatalf("ResolveThreadRef(nil, explicit) = (%q, %v), want (th-nil, true)", id, ok)
	}
	if _, ok := ResolveKnownThreadRef(nil, "th-worker-1"); ok {
		t.Fatalf("expected ResolveKnownThreadRef(nil, ...) to return false")
	}
}

func TestParseFileLink(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		wantPath string
		wantOK   bool
	}{
		{name: "relative file colon", input: "file:internal/ui/thread/timeline.go", wantPath: "internal/ui/thread/timeline.go", wantOK: true},
		{name: "relative with line", input: "file:internal/ui/thread/timeline.go:42", wantPath: "internal/ui/thread/timeline.go", wantOK: true},
		{name: "relative with line and col", input: "file:internal/ui/thread/timeline.go:42:10", wantPath: "internal/ui/thread/timeline.go", wantOK: true},
		{name: "relative with line range fragment", input: "file:internal/ui/thread/timeline.go#L10-L20", wantPath: "internal/ui/thread/timeline.go", wantOK: true},
		{name: "absolute file triple slash", input: "file:///Users/alice/repo/main.go", wantPath: "/Users/alice/repo/main.go", wantOK: true},
		{name: "absolute with fragment", input: "file:///Users/alice/repo/main.go#L10-L20", wantPath: "/Users/alice/repo/main.go", wantOK: true},
		{name: "absolute with line suffix", input: "file:///Users/alice/repo/main.go:88:3", wantPath: "/Users/alice/repo/main.go", wantOK: true},
		{name: "absolute with percent encoding", input: "file:///Users/alice/my%20file.go#L5", wantPath: "/Users/alice/my file.go", wantOK: true},
		{name: "localhost file url", input: "file://localhost/tmp/test.go:12", wantPath: "/tmp/test.go", wantOK: true},
		{name: "uppercase FILE scheme", input: "FILE:///tmp/a.go", wantPath: "/tmp/a.go", wantOK: true},
		{name: "windows drive letter preserved", input: "file:C:/repo/main.go:42", wantPath: "C:/repo/main.go", wantOK: true},
		{name: "rejects empty file colon", input: "file:", wantOK: false},
		{name: "rejects empty file slashes", input: "file:///", wantOK: false},
		{name: "rejects http", input: "https://example.com/a.go", wantOK: false},
		{name: "rejects nova thread", input: "nova://thread/th-1", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseFileLink(tc.input)
			if ok != tc.wantOK || got != tc.wantPath {
				t.Fatalf("ParseFileLink(%q) = (%q, %v), want (%q, %v)", tc.input, got, ok, tc.wantPath, tc.wantOK)
			}
		})
	}
}

func TestParseNovaEntityRoute(t *testing.T) {
	cases := []struct {
		input  string
		want   Route
		wantOK bool
	}{
		{input: "nova://issues/CAP-7", want: Route{Kind: RouteIssueDetail, ID: "CAP-7"}, wantOK: true},
		{input: "nova://issues", want: Route{Kind: RouteIssues}, wantOK: true},
		{input: "nova://pulls/42", want: Route{Kind: RoutePullDetail, ID: "42"}, wantOK: true},
		{input: "glitched-nova://drive/vol-1/docs/plan.md", want: Route{Kind: RouteDrive, ID: "vol-1", SubPath: "docs/plan.md"}, wantOK: true},
		{input: "nova://drive/vol-cap/NOTES.md?rev=2#sec", want: Route{Kind: RouteDrive, ID: "vol-cap", SubPath: "NOTES.md"}, wantOK: true},
		{input: "nova://memory", want: Route{Kind: RouteMemory}, wantOK: true},
		{input: "nova://thread/th-1", wantOK: false},
		{input: "https://example.com", wantOK: false},
	}

	for _, tc := range cases {
		got, ok := ParseNovaEntityRoute(tc.input)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("ParseNovaEntityRoute(%q) = (%+v, %v), want (%+v, %v)", tc.input, got, ok, tc.want, tc.wantOK)
		}
	}
}

// A link to a path opens the file, at its line (274).
func TestParseFileTarget(t *testing.T) {
	for dest, want := range map[string]struct {
		path string
		line int
	}{
		"src/app.go":                  {"src/app.go", 0},
		"src/app.go#L12":              {"src/app.go", 12},
		"src/app.go#L12-L20":          {"src/app.go", 12},
		"src/app.go:12":               {"src/app.go", 12},
		"app.go:12:3":                 {"app.go", 12},
		"README.md":                   {"README.md", 0},
		"src/Makefile":                {"src/Makefile", 0},
		".github/workflows/ci":        {".github/workflows/ci", 0},
		"/tmp/My%20File.txt#L3":       {"/tmp/My File.txt", 3},
		"file:src/app.go:7":           {"src/app.go", 7},
		"file:///tmp/main.go#L10-L20": {"/tmp/main.go", 10},
	} {
		if path, line, ok := ParseFileTarget(dest); !ok || path != want.path || line != want.line {
			t.Errorf("%s: %q %d %v", dest, path, line, ok)
		}
	}
	for _, dest := range []string{"", "#part", "example.com", "example.com/docs", "//host/x", "calc", `\\host\share\x.exe`, "https://x.dev/a.go", "javascript:alert(1)", "src/", "tel:123"} {
		if path, _, ok := ParseFileTarget(dest); ok {
			t.Errorf("%q opens the file %q", dest, path)
		}
	}
	if !IsWebLink("HTTPS://x.dev") || IsWebLink("calc") {
		t.Error("a web link is one in any case, and nothing else is")
	}
}
