package protocol

import (
	"reflect"
	"strings"
	"testing"
)

func TestFormatThreadLinkMarkdown(t *testing.T) {
	cases := []struct {
		name string
		ref  LinkedThreadRef
		want string
	}{
		{"plain", LinkedThreadRef{ThreadID: "thr_1", Title: "Fix login"}, "[Fix login](thread:thr_1)"},
		{"escapes brackets and backslash", LinkedThreadRef{ThreadID: "thr_1", Title: `a [b] \c`}, `[a \[b\] \\c](thread:thr_1)`},
		{"collapses newlines and controls", LinkedThreadRef{ThreadID: "thr_1", Title: "one\n two\t\x00three"}, "[one two three](thread:thr_1)"},
		{"empty thread title", LinkedThreadRef{ThreadID: "thr_1", Title: "  "}, "[Thread](thread:thr_1)"},
		{"empty captain title", LinkedThreadRef{ThreadID: "cap_1", IsCaptain: true}, "[Captain](thread:cap_1)"},
		{"empty id", LinkedThreadRef{Title: "x"}, ""},
		{"id with space", LinkedThreadRef{ThreadID: "thr 1", Title: "x"}, ""},
		{"id with paren", LinkedThreadRef{ThreadID: "thr)1", Title: "x"}, ""},
		{"id with bracket", LinkedThreadRef{ThreadID: "thr]1", Title: "x"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatThreadLinkMarkdown(tc.ref); got != tc.want {
				t.Fatalf("FormatThreadLinkMarkdown(%+v) = %q, want %q", tc.ref, got, tc.want)
			}
		})
	}
}

func TestComposeMessageWithLinkedThreads(t *testing.T) {
	a := LinkedThreadRef{ThreadID: "thr_a", Title: "Alpha"}
	b := LinkedThreadRef{ThreadID: "cap_b", Title: "Beta", IsCaptain: true}
	cases := []struct {
		name string
		text string
		refs []LinkedThreadRef
		want string
	}{
		{"no refs keeps text", "  hello  ", nil, "  hello  "},
		{"only invalid refs keeps text", "hello", []LinkedThreadRef{{ThreadID: "bad id"}}, "hello"},
		{"links then trimmed text", "  look at these\n", []LinkedThreadRef{a, b}, "[Alpha](thread:thr_a) [Beta](thread:cap_b)\n\nlook at these"},
		{"links only", "   ", []LinkedThreadRef{a}, "[Alpha](thread:thr_a)"},
		{"dedupes by id keeping order", "x", []LinkedThreadRef{b, a, {ThreadID: "cap_b", Title: "Other"}}, "[Beta](thread:cap_b) [Alpha](thread:thr_a)\n\nx"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ComposeMessageWithLinkedThreads(tc.text, tc.refs); got != tc.want {
				t.Fatalf("Compose = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSplitMessageLinkedThreads(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		wantRefs []LinkedThreadRef
		wantBody string
	}{
		{"plain text", "hello\nworld", nil, "hello\nworld"},
		{"links and body", "[Alpha](thread:thr_a) [Beta](thread:cap_b)\n\n  indented body\nmore", []LinkedThreadRef{{ThreadID: "thr_a", Title: "Alpha"}, {ThreadID: "cap_b", Title: "Beta"}}, "  indented body\nmore"},
		{"links only", "[Alpha](thread:thr_a)", []LinkedThreadRef{{ThreadID: "thr_a", Title: "Alpha"}}, ""},
		{"unescapes title", `[a \[b\] \\c](thread:thr_1)` + "\n\nx", []LinkedThreadRef{{ThreadID: "thr_1", Title: `a [b] \c`}}, "x"},
		{"crlf", "[A](thread:t1)\r\n\r\nbody", []LinkedThreadRef{{ThreadID: "t1", Title: "A"}}, "body"},
		{"text after link on first line", "[A](thread:t1) please read", nil, "[A](thread:t1) please read"},
		{"other link scheme", "[A](https://x.dev)\n\nbody", nil, "[A](https://x.dev)\n\nbody"},
		{"glued links", "[A](thread:t1)[B](thread:t2)", nil, "[A](thread:t1)[B](thread:t2)"},
		{"link mid message", "see\n[A](thread:t1)", nil, "see\n[A](thread:t1)"},
		{"empty", "", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refs, body := SplitMessageLinkedThreads(tc.text)
			if !reflect.DeepEqual(refs, tc.wantRefs) || body != tc.wantBody {
				t.Fatalf("Split(%q) = (%+v, %q), want (%+v, %q)", tc.text, refs, body, tc.wantRefs, tc.wantBody)
			}
		})
	}
}

func TestComposeSplitRoundTrip(t *testing.T) {
	refs := []LinkedThreadRef{{ThreadID: "thr_a", Title: "Odd ] [ \\ title"}, {ThreadID: "thr_b", Title: "Two"}}
	gotRefs, body := SplitMessageLinkedThreads(ComposeMessageWithLinkedThreads("body\n\ntext", refs))
	if !reflect.DeepEqual(gotRefs, refs) || body != "body\n\ntext" {
		t.Fatalf("round trip = (%+v, %q)", gotRefs, body)
	}
}

func TestExtractThreadLinkIDs(t *testing.T) {
	text := "[A](thread:t1) [B](thread://t2) see [C](nova://thread/t3) and [D](glitched-nova://thread/t4)\n" +
		"[E](nova://captain/c5) [F](glitched-nova://captain/c6), ping @thread:t7. Again [A2](thread:t1) and @thread:t2\n" +
		"[web](https://example.com) [file](file:///tmp/x) [bad](thread:)"
	want := []string{"t1", "t2", "t3", "t4", "c5", "c6", "t7"}
	if got := ExtractThreadLinkIDs(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractThreadLinkIDs = %v, want %v", got, want)
	}
	if got := ExtractThreadLinkIDs("no links here"); len(got) != 0 {
		t.Fatalf("ExtractThreadLinkIDs(no links) = %v, want none", got)
	}
}

func TestExtractThreadLinkIDsSkipsCodeAndMidWordMentions(t *testing.T) {
	text := strings.Join([]string{
		"Inline `[Code](thread:t-inline)` and `@thread:t-inline-m` stay literal.",
		"Multiline `example",
		"@thread:t-multiline and [Wrap](thread:t-multiline-link)` stays literal.",
		"Mid-word foo@thread:t-mid and escaped \\[Esc](thread:t-esc) stay literal.",
		"```markdown",
		"[Fenced](thread:t-fence)",
		"@thread:t-fence-m",
		"```",
		"~~~",
		"[Tilde](nova://thread/t-tilde)",
		"~~~",
		"Real [Live](thread:t-real) and (@thread:t-real-m).",
	}, "\n")
	want := []string{"t-real", "t-real-m"}
	if got := ExtractThreadLinkIDs(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractThreadLinkIDs = %v, want %v", got, want)
	}
}

func TestParseThreadLinkTarget(t *testing.T) {
	cases := []struct {
		dest    string
		wantRef string
		wantMsg string
		wantOK  bool
	}{
		{"thread:thr_1#msg_9", "thr_1", "msg_9", true},
		{"nova://thread/thr_1#msg_9", "thr_1", "msg_9", true},
		{"thread:thr_1?message=msg_9", "thr_1", "msg_9", true},
		{"thread:thr_1", "thr_1", "", true},
		{"https://example.com#msg_9", "", "", false},
	}
	for _, tc := range cases {
		ref, msg, ok := ParseThreadLinkTarget(tc.dest)
		if ref != tc.wantRef || msg != tc.wantMsg || ok != tc.wantOK {
			t.Fatalf("ParseThreadLinkTarget(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.dest, ref, msg, ok, tc.wantRef, tc.wantMsg, tc.wantOK)
		}
	}
}
