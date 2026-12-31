package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestJSONEndsIn(t *testing.T) {
	vals := map[string]string{"KEY": `made"up_value`, "PIN": "904177231186", "SHORT": "abcdefg"}
	for in, want := range map[string]bool{
		`{"a":"say made\"up","b":"x"}`:            true,
		`{"a":["x",{"made\"up_":1}]}`:             true,
		`{"n":90417723}`:                          true,
		`{"a":"{\"p\":\"made\\\"up\"}"}`:          true, // JSON in a text
		`"{\"p\":\"made\\\"up"`:                   true, // and cut
		`{"a":"made\"up it","b":"made\"","n":90}`: false,
		`{"a":"made\"up_","a":"x"}`:               true, // A parser keeps only the last.
		`{"a":"abcdef"}`:                          false,
		``:                                        false,
	} {
		if got := JSONEndsIn(json.RawMessage(in), vals); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}

// Secrets that overlap must not leave parts of each other.
func TestPartWithOverlappingSecrets(t *testing.T) {
	vals := map[string]string{"LONG": "frag123-ABCtailXYZ", "SHORT": "ABCtailX", "FIRST": "first-frag123", "KEY": "abcdefghijk"}
	for in, want := range map[string]string{
		"Run frag123-ABCtailX":    "Run [LONG]",
		"first-frag123-ABCt":      "[LONG]",
		"say first-frag123 frag1": "say [FIRST] frag1",
		"ABCtailX and frag123":    "[SHORT] and [LONG]",
		`error \u0061b`:           `error \u0061b`, // Only two bytes of KEY.
		`error \u0061bcdef`:       `error [KEY]`,
		"":                        "",
	} {
		for _, mark := range []string{"", "...", "…"} {
			if got := Part(in+mark, vals); got != want+mark {
				t.Errorf("%q: %q", in+mark, got)
			}
		}
		if got := Cut(in+"...", vals); got != want+"..." {
			t.Errorf("cut %q: %q", in, got)
		}
		if got := EndsIn(in, vals); got != (want != Text(in, vals)) {
			t.Errorf("%q ends in one: %v", in, got)
		}
	}
}

// A secret may have the characters of the mark.
func TestPartWithDotsInTheSecret(t *testing.T) {
	for in, want := range map[string]string{
		"Run abcde...":        "Run [KEY]",
		"Run abcde…f":         "Run [OTHER]",
		"Run abcde":           "Run abcde", // Five bytes, and no dots are added.
		"Run abcde...-rest":   "Run [KEY]",
		"Run abcde...-re...":  "Run [KEY]...",
		"Run abcdefghijk...":  "Run [DOTS]...",
		"Run abcdefghijk....": "Run [DOTS]...",
		"Run abcdefgh...":     "Run [DOTS]...",
	} {
		vals := map[string]string{"KEY": "abcde...-rest", "OTHER": "abcde…fgh", "DOTS": "abcdefghijk..."}
		if got := Part(in, vals); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if raw := json.RawMessage(`{"command":"login abcdefg..."}`); !JSONEndsIn(raw, map[string]string{"KEY": "abcdefghijk"}) {
		t.Error("the mark hides the beginning of a secret")
	}
}

// Whatever is cut wherever, no 6 bytes in a row of a secret stay.
func TestPartLeavesNoPieceOfTheSecretItEndsIn(t *testing.T) {
	vals := map[string]string{"A": "first-frag123", "B": "frag123-remaining-END", "C": "remaining", "D": "123-remainder"}
	for _, text := range []string{"x first-frag123-remaining-END", "first-frag123-remainder", "a frag123-remaining-END"} {
		for n := range len(text) + 1 {
			got := Part(text[:n], vals)
			for _, v := range vals {
				for i := range len(v) - minCut + 1 {
					if strings.Contains(got, v[i:i+minCut]) && EndsIn(text[:n], vals) {
						t.Fatalf("%q: %q has %q", text[:n], got, v[i:i+minCut])
					}
				}
			}
		}
	}
}

func TestCutInHidesWhatQuotesTheDocument(t *testing.T) {
	vals := map[string]string{"KEY": "prefix123_up_answe_REST", "WITHIN": "up_answer", "PART": "up_answe", "LINES": "start\ncontinued-rest", "SPACE": "correct horse", "HEADER": "Bearer sk-proj-other-token", "TOKEN": "sk-proj-current-token-1234"}
	for _, tc := range []struct{ raw, in, want string }{
		{`{"a":"login prefix123_up_answe"}`, "Run [login prefix123_up_answe] as prefix123_up_answe", "Run [login [KEY]] as [KEY]"},
		{`{"a":"login prefix123_up_answe…"}`, "prefix123_up_answe… up_answe", "[KEY]… [PART]"},
		{`{"a":"start\ncontinued"}`, `Run [start\ncontinued]`, "Run [[LINES]]"},
		{`{"a":"Bearer sk-proj-"}`, "as Bearer sk-proj-current-token-1234.", "as [HEADER]."},
		{`{"a":"login correct "}`, "login correct", "login [SPACE]"},
	} {
		if hide, found := CutIn(json.RawMessage(tc.raw), vals); !found || hide(tc.in) != tc.want {
			t.Errorf("%s: %v, %q", tc.raw, found, hide(tc.in))
		}
	}
	if _, found := CutIn(json.RawMessage(`{"a":"prefix123_up_answe_REST","b":"x"}`), vals); found {
		t.Error("a whole secret counts as cut")
	}
}

func TestTextWithOverlappingSecrets(t *testing.T) {
	if got := Text("x abcdefgh_ijklmnop y", map[string]string{"A": "abcdefgh_ij", "B": "h_ijklmnop"}); got != "x [A] y" {
		t.Error(got)
	}
}
