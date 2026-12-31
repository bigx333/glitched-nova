package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

// A secret with quotes, slashes or & reads otherwise within JSON, and encoders
// differ in how they write it.
func TestSecretsWithinJSON(t *testing.T) {
	const secret = `pa"ss\wo<rd&12345`
	values := map[string]string{"KEY": secret}
	inner, _ := json.Marshal(map[string]string{"text": secret + " end"})
	odd := strings.ReplaceAll(string(inner), `\"ss`, `\u0022ss`)
	for _, in := range []string{string(inner), odd} {
		outer, _ := json.Marshal(map[string]string{"arguments_json": in})
		for _, s := range []string{in, string(outer)} {
			if got := string(JSON(json.RawMessage(s), values)); !json.Valid([]byte(got)) || !strings.Contains(got, "[KEY]") || strings.Contains(got, "12345") {
				t.Errorf("%s reads %s", s, got)
			}
		}
	}
}

func TestSecretsInTextWithJSON(t *testing.T) {
	values := map[string]string{"KEY": `pa"ss\wo<rd&12345`, "PEM": "first line\nsecond line"}
	line, _ := json.Marshal(map[string]string{"text": values["KEY"]})
	for in, want := range map[string]string{
		"OK\n" + string(line) + "\nend":                        "OK\n" + `{"text":"[KEY]"}` + "\nend",
		`[1] ` + values["KEY"]:                                 "[1] [KEY]",
		`["` + "x" + `"] ` + values["PEM"]:                     `["x"] [PEM]`,
		"```json\n{\n  \"text\": " + string(line) + "\n}\n```": "```json\n{\n  \"text\": {\"text\":\"[KEY]\"}\n}\n```",
		"  indented\n{not json":                                "  indented\n{not json",
	} {
		if got := Text(in, values); got != want {
			t.Errorf("%q reads %q, not %q", in, got, want)
		}
	}
	// What follows a document is no part of it, and stays.
	if got := string(JSON(json.RawMessage(string(line)+" and "+values["KEY"]), values)); !strings.HasSuffix(got, " and [KEY]") {
		t.Error(got)
	}
}

// However a secret is written and cut into pieces, a stream shows none of it.
func TestSecretsInAStreamOfJSON(t *testing.T) {
	const secret = "pa\"ss\\wo<rd&é😀1\n2345"
	values := map[string]string{"KEY": secret}
	texts := []string{secret}
	for range 3 {
		last := texts[len(texts)-1]
		b, _ := json.Marshal(last)
		texts = append(texts, strings.Trim(string(b), `"`))
	}
	texts = append(texts, `pa\u0022ss\\wo\u003Crd\u0026\u00e9\ud83d\ude001\u000a2345`)
	for _, written := range texts {
		in := "before " + written + " after"
		for size := 1; size <= len(in); size++ {
			got, kept := "", ""
			for i := 0; i < len(in); i += size {
				shown, k := Stream(kept+in[i:min(i+size, len(in))], values, false)
				got, kept = got+shown, k
			}
			shown, _ := Stream(kept, values, true)
			if got += shown; got != "before [KEY] after" {
				t.Fatalf("%s in pieces of %d reads %q", written, size, got)
			}
		}
		for n := len("before ") + 40; n < len("before ")+len(written); n++ {
			if got := Cut(in[:n]+"...", values); got != "before [KEY]..." {
				t.Errorf("cut to %q reads %q", in[:n], got)
			}
		}
	}
	for _, s := range []string{`C:\new\path\`, `\\\`, `\u12`, `\ud83d\u0041`, "pa"} {
		if got := Text(s, values); got != s {
			t.Errorf("%q reads %q", s, got)
		}
	}
}

func BenchmarkText(b *testing.B) {
	values := map[string]string{"A": `pa"ss\wo<rd&12345`, "B": "sk-ant-0123456789", "C": "ghp_0123456789"}
	s := strings.Repeat(`{"path":"C:\\new","text":"some \"words\" of a page"}`+"\n", 20000)
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		Text(s, values)
	}
}

func TestSecretThatEndsWithABackslash(t *testing.T) {
	values := map[string]string{"KEY": `pass-12345\`}
	inner, _ := json.Marshal(map[string]string{"key": values["KEY"], "password": "other"})
	outer, _ := json.Marshal(map[string]string{"arguments_json": string(inner)})
	var got struct {
		In string `json:"arguments_json"`
	}
	if err := json.Unmarshal(JSON(outer, values), &got); err != nil || got.In != `{"key":"[KEY]","password":"other"}` {
		t.Errorf("%q, %v", got.In, err)
	}
}

func TestStreamOfASecretThatEndsWithABackslash(t *testing.T) {
	values := map[string]string{"KEY": `pass-12345\`}
	const in = `{"key":"pass-12345\\","b":1}`
	for size := 1; size <= len(in); size++ {
		got, kept := "", ""
		for i := 0; i < len(in); i += size {
			shown, k := Stream(kept+in[i:min(i+size, len(in))], values, false)
			got, kept = got+shown, k
		}
		shown, _ := Stream(kept, values, true)
		if got += shown; got != `{"key":"[KEY]","b":1}` {
			t.Errorf("in pieces of %d it reads %s", size, got)
		}
	}
}

func TestTailThatBeginsWithinAnEscape(t *testing.T) {
	values := map[string]string{"KEY": `start"latepassword123`}
	for _, written := range []string{`start\"latepassword123`, `start\u0022latepassword123`, `start\\\\u0022latepassword123`} {
		for i := range len(written) - minCut {
			if got := Tail(written[i:]+" failed", values); got != "[KEY] failed" {
				t.Errorf("%q reads %q", written[i:], got)
			}
		}
	}
	emoji := map[string]string{"KEY": "start😀latepassword123"}
	pair := `start\\\\ud83d\\\\ude00latepassword123`
	for i := range len(pair) - minCut {
		if got := Tail(pair[i:], emoji); got != "[KEY]" {
			t.Errorf("%q reads %q", pair[i:], got)
		}
	}
	if got := Tail("dead beef failed", values); got != "dead beef failed" {
		t.Error(got)
	}
}
