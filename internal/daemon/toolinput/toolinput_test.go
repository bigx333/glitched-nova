package toolinput

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/redact"
)

func TestKeepFitsAndStaysJSON(t *testing.T) {
	long := strings.Repeat("é", 9000)
	for _, input := range []string{
		`{"file_path":"/a/b.go","content":"` + long + `"}`,
		`{"to":"thr_1","message":"` + long + `","state":"final"}`,
		`{"items":[` + strings.TrimSuffix(strings.Repeat(`{"text":"`+strings.Repeat("x", 90)+`"},`, 400), ",") + `]}`,
		`{"a":"` + strings.Repeat(`\"\\`, 4000) + `"}`,
	} {
		meta, short := Keep("mcp__x__y", input, input[:190]+"...")
		if got := FromMeta(meta); len(got) > maxStored || got != "" && !json.Valid([]byte(got)) {
			t.Errorf("stored %d bytes, valid %v: %.60s", len(got), json.Valid([]byte(got)), got)
		}
		if len(short) > maxSummary || short != "" && !json.Valid([]byte(short)) {
			t.Errorf("short form %d bytes: %s", len(short), short)
		}
	}
	// What comes after a long text is still there.
	_, short := Keep("mcp__nova__message_agent", `{"message":"`+long+`","to":"thr_1"}`, `{"message":"éé...`)
	if !strings.Contains(short, `"to":"thr_1"`) {
		t.Errorf("short form lost the end: %s", short)
	}
}

func TestKeepLeavesTheOrderAndSmallInputs(t *testing.T) {
	const in = `{"z":"a < b && c","a":[1,2.50,null,true],"m":{"y":1,"b":{}}}`
	if meta, _ := Keep("Bash", in, "a"); FromMeta(meta) != in {
		t.Errorf("stored %s", FromMeta(meta))
	}
}

// A cut through a secret would leave a half that nothing recognizes.
func TestKeepNeverLeavesPartOfASecret(t *testing.T) {
	const secret = "sk-live-0123456789abcdefghijklmnopqrstuvwxyz"
	values := map[string]string{"API_KEY": secret}
	for _, limit := range []int{24, 32, 100, maxSummary, 3072, maxStored} {
		for before := max(0, limit-80); before < limit+10; before++ {
			text := strings.Repeat("x", before) + secret + strings.Repeat("y", 3*maxStored)
			raw, _ := json.Marshal(map[string]string{"text": text, "z": "end"})
			meta, short := Keep("mcp__x__y", string(redact.JSON(raw, values)), "{")
			for _, kept := range []string{string(meta), short} {
				if strings.Contains(kept, secret[:6]) {
					t.Fatalf("part of a secret after %d bytes is kept: %q", before, kept[max(0, len(kept)-90):])
				}
			}
		}
	}
}

func TestKeepNothingOfWhatIsTyped(t *testing.T) {
	const typed = "hunter2"
	for name, input := range map[string]string{
		"mcp__nova__request_credentials":        `{"credentials":[{"name":"hunter2"}]}`,
		"request_credentials":                   `{"reason":"hunter2"}`,
		"request_credentials (nova MCP Server)": `{"reason":"hunter2"}`,
		"mcp__nova-browser__browser_type":       `{"ref":"s1e3","text":"hunter2"}`,
		"mcp__computer__type_text":              `{"text":"hunter2"}`,
		"mcp__computer__set_value":              `{"value":"hunter2"}`,
		"mcp__nova__tool_call":                  `{"name":"request_credentials","arguments":{"reason":"hunter2"}}`,
		"tool_call":                             `{"arguments_json":"{\"text\":\"hunter2\"}","name":"browser_type"}`,
		"mcp__x__login":                         `{"user":"me","password":"hunter2"}`,
		"mcp__x__call":                          `{"headers":{"apiKey":"hunter2","Authorization":"hunter2"}}`,
		"mcp__x__nested":                        `{"body":"{\"accessToken\":\"hunter2\"}"}`,
	} {
		// The whole input, a beginning of it, and the end of the call, which
		// has only the adapter's summary.
		for _, c := range [][2]string{{input, input}, {input[:len(input)-2], input[:len(input)-2]}, {"", input}} {
			if meta, short := Keep(name, c[0], c[1]); strings.Contains(string(meta)+short, typed) {
				t.Errorf("%s keeps what was typed: %s %s", name, meta, short)
			}
		}
	}
	if meta, _ := Keep("mcp__x__ask", `{"max_tokens":500}`, "{"); FromMeta(meta) != `{"max_tokens":500}` {
		t.Errorf("a number of tokens is no secret: %s", meta)
	}
}
