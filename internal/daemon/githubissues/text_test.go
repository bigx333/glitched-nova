package githubissues

import (
	"strings"
	"testing"
)

const testMarker = "0f0e0d0c-0b0a-4908-8706-050403020100"

func TestMentions(t *testing.T) {
	t.Parallel()
	const z = "\u200b"
	for in, want := range map[string]string{
		"@bob":                                    "@" + z + "bob",
		"hi @bob, (@org/team) **@x**":             "hi @" + z + "bob, (@" + z + "org/team) **@" + z + "x**",
		"_@bob_ and /@bob":                        "_@" + z + "bob_ and /@" + z + "bob",
		"me@example.com @ 5, a @ b":               "me@example.com @ 5, a @ b",
		"https://npmjs.com/package/@x/y @bob":     "https://npmjs.com/package/@" + z + "x/y @" + z + "bob",
		"<https://a.b/>@bob [t](https://a.b)@bob": "<https://a.b/>@" + z + "bob [t](https://a.b)@" + z + "bob",
		"run `npm i @types/node`":                 "run `npm i @" + z + "types/node`",
		// Code
		"```ts @bob\n@Component\n``` \n@bob": "```ts @" + z + "bob\n@Component\n``` \n@" + z + "bob",
		"````\n@x\n`````":                    "````\n@x\n`````",
		// Not plainly code
		"~~~\n```\n@x\n```\n~~~":               "~~~\n```\n@" + z + "x\n```\n~~~",
		"````\n```\n@x\n```\n````":             "````\n```\n@" + z + "x\n```\n````",
		"```\na\n ```\n@bob\n```\nb\n```":      "```\na\n ```\n@" + z + "bob\n```\nb\n```",
		"```\na\n```\u00a0\n```\n@bob\n```":    "```\na\n```\u00a0\n```\n@" + z + "bob\n```",
		"```\na\r```\r@bob\n```":               "```\na\r```\r@" + z + "bob\n```",
		"```\n@bob":                            "```\n@" + z + "bob",
		"- ```\n  x\n  ```\n@bob\n```\ny\n```": "- ```\n  x\n  ```\n@" + z + "bob\n```\ny\n```",
		"<div>\n```\n@bob\n```\n</div>":        "<div>\n```\n@" + z + "bob\n```\n</div>",
		"- a\n  ```\n@bob\n  ```":              "- a\n  ```\n@" + z + "bob\n  ```",
	} {
		if got := disarm(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
		if got := readable(outgoing(in, testMarker)); got != in {
			t.Errorf("%q came back as %q", in, got)
		}
	}
}

func TestReadableAfterAnEditOnGitHub(t *testing.T) {
	t.Parallel()
	sent := outgoing("Ask @bob\n\nLast line", testMarker)
	if !strings.Contains(sent, markerOf(testMarker)) {
		t.Fatalf("no marker in %q", sent)
	}
	for edit, want := range map[string]string{
		sent:                                   "Ask @bob\n\nLast line",
		strings.ReplaceAll(sent, "\n", "\r\n"): "Ask @bob\n\nLast line",
		sent + "\n\nMore for @eve":             "Ask @bob\n\nLast line\n\nMore for @eve",
		"First\n\n" + sent:                     "First\n\nAsk @bob\n\nLast line",
		strings.ReplaceAll(sent, "\n\n"+markerOf(testMarker), ""):        "Ask @bob\n\nLast line",
		strings.Replace(sent, "Last", "Final", 1):                        "Ask @bob\n\nFinal line",
		sent + "\n\n" + markerOf("11111111-2222-4333-8444-555555555555"): "Ask @bob\n\nLast line",
	} {
		if got := readable(edit); got != want {
			t.Errorf("%q\n got %q\nwant %q", edit, got, want)
		}
	}
	if got := outgoing("", testMarker); readable(got) != "" {
		t.Errorf("an empty text became %q", got)
	}
}
