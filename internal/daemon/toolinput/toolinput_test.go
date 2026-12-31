package toolinput

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/redact"
)

func TestKeepFitsAndStaysJSON(t *testing.T) {
	long := strings.Repeat("é", 9000)
	keep := func(input string) (stored, short string) {
		kept, short := Filter("mcp__x__y", true, input, input[:min(len(input), 190)]+"...")
		return Stored(kept), short
	}
	for _, input := range []string{
		`{"file_path":"/a/b.go","content":"` + long + `"}`,
		`{"to":"thr_1","message":"` + long + `","state":"final"}`,
		`{"items":[` + strings.TrimSuffix(strings.Repeat(`{"text":"`+strings.Repeat("x", 90)+`"},`, 400), ",") + `]}`,
		`{"a":"` + strings.Repeat(`\"\\`, 4000) + `"}`,
	} {
		got, short := keep(input)
		if len(got) > maxStored || got != "" && !json.Valid([]byte(got)) {
			t.Errorf("stored %d bytes, valid %v: %.60s", len(got), json.Valid([]byte(got)), got)
		}
		if len(short) > maxSummary || short != "" && !json.Valid([]byte(short)) {
			t.Errorf("short form %d bytes: %s", len(short), short)
		}
	}
	// What comes after a long text is still there.
	_, short := keep(`{"message":"` + long + `","to":"thr_1"}`)
	if !strings.Contains(short, `"to":"thr_1"`) {
		t.Errorf("short form lost the end: %s", short)
	}
}

func TestKeepLeavesTheOrderAndSmallInputs(t *testing.T) {
	const in = `{"z":"a < b && c","a":[1,2.50,null,true],"m":{"y":1,"b":{}}}`
	if kept, _ := Filter("Bash", false, in, "a"); kept != in || Stored(kept) != in {
		t.Errorf("kept %s", kept)
	}
}

// A cut through a secret would leave a half that nothing recognizes.
func TestKeepNeverLeavesPartOfASecret(t *testing.T) {
	const secret = "sk-live-0123456789abcdefghijklmnopqrstuvwxyz"
	values := map[string]string{"API_KEY": secret}
	for _, limit := range []int{24, 32, 100, maxSummary, 3072, maxStored} {
		for before := max(0, limit-80); before < limit+10; before++ {
			text := strings.Repeat("x", before) + secret + strings.Repeat("y", 3*maxStored)
			raw, _ := json.Marshal(map[string]string{"command": text, "z": "end"})
			for tool, mcp := range map[string]bool{"mcp__x__y": true, "Bash": false} {
				input, short := Filter(tool, mcp, string(redact.JSON(raw, values)), redact.Cut(text[:197]+"...", values))
				for _, kept := range []string{Stored(input), short} {
					if strings.Contains(kept, secret[:3]) {
						t.Fatalf("%s: part of a secret after %d bytes is kept: %q", tool, before, kept[max(0, len(kept)-90):])
					}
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
		"mcp__x__login":                         `{"user":"me","password":"hunter2","pin":74123,"passcode":74123}`,
		"mcp__x__call":                          `{"headers":{"apiKey":"hunter2","Authorization":"hunter2"}}`,
		"mcp__x__nested":                        `{"body":"{\"accessToken\":\"hunter2\"}"}`,
	} {
		// The whole input, a beginning of it, and the end of the call, which
		// has only the adapter's summary.
		for _, c := range [][2]string{{input, input}, {input[:len(input)-2], input[:len(input)-2]}, {"", input}} {
			kept, short := Filter(name, false, c[0], c[1])
			if all := kept + short + Stored(kept); strings.Contains(all, typed) || strings.Contains(all, "74123") {
				t.Errorf("%s keeps what was typed: %s %s", name, kept, short)
			}
		}
	}
	if kept, _ := Filter("mcp__x__ask", true, `{"max_tokens":500,"pin":true}`, "{"); kept != `{"max_tokens":500,"pin":true}` {
		t.Errorf("settings are no secrets: %s", kept)
	}
}

// Agents' own messages go into the journal.
func TestRawHidesWhatIsTyped(t *testing.T) {
	for _, message := range []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hi"},{"type":"tool_use","name":"mcp__nova-browser__browser_type","input":{"text":"hunter2"}}]}}`,
		`{"params":{"item":{"type":"mcpToolCall","server":"nova","tool":"request_credentials","arguments":{"reason":"hunter2"}}}}`,
		`{"name":"mcp__nova__tool_call","input":{"name":"browser_type","arguments":{"text":"hunter2"}}}`,
		`{"name":"mcp__x__login","input":{"password":"hunter2"}}`,
	} {
		if got := string(Raw(json.RawMessage(message))); strings.Contains(got, "hunter2") || !json.Valid([]byte(got)) {
			t.Errorf("%s", got)
		}
	}
	const other = `{"name":"Bash","input":{"command":"a && b"}}`
	if got := string(Raw(json.RawMessage(other))); got != other {
		t.Errorf("%s", got)
	}
}

func TestShortFormIsTheMainArgument(t *testing.T) {
	for _, tc := range []struct{ tool, input, summary, want string }{
		{"Bash", `{"command":"ls","description":"List"}`, "ls", "ls"},
		{"mcp__nova__issue_create", `{"title":"Timer","description":"Long"}`, "Long", `{"title":"Timer","description":"Long"}`},
		{"TodoWrite", `{"todos":[]}`, `{"todos":[]}`, `{"todos":[]}`},
		{"Edit files", "", "a.go, b.go", "a.go, b.go"},
		{"Read", `{"file_path":"/w/a.go","pattern":"x"}`, "/w/a.go", "/w/a.go"},
		{"read", `{"filePath":"/w/a.go"}`, "/w/a.go", "/w/a.go"},
		{"Edit", `{"file_path":"/w/a.go","old_string":"x"}`, "/w/a.go", "/w/a.go"},
		{"LS", `{"path":"/w/src"}`, "/w/src", "/w/src"},
		{"list", `{"path":"/w/src","query":"x"}`, "/w/src", "/w/src"},
		// Claude Code and OpenCode, Cursor, Antigravity
		{"Grep", `{"pattern":"total","output_mode":"content"}`, "total", "total"},
		{"Grep", `{"path":"/w/src","pattern":"total","-n":true}`, "/w/src", `{"pattern":"total","path":"/w/src"}`},
		{"glob", `{"pattern":"**/*.js","path":"/w"}`, "/w", `{"pattern":"**/*.js","path":"/w"}`},
		{"glob", `{"globPattern":"*.go","targetDirectory":"/w"}`, "{", `{"pattern":"*.go","path":"/w"}`},
		{"glob", `{"pattern":"{a,b}/*.ts"}`, "{a,b}/*.ts", `{"pattern":"{a,b}/*.ts"}`},
		{"search", `{"SearchPath":"/w","Query":"total"}`, "{", `{"pattern":"total","path":"/w"}`},
		{"Grep", `{"path":"/w/src"}`, "/w/src", "/w/src"},
		{"Grep", `{"pattern":"src","path":"src"}`, "src", `{"pattern":"src","path":"src"}`},
	} {
		if _, short := Filter(tc.tool, false, tc.input, tc.summary); short != tc.want {
			t.Errorf("%s: %s, want %s", tc.tool, short, tc.want)
		}
	}
}

func TestBrokenArgumentsWithinArgumentsAreHidden(t *testing.T) {
	in, _ := Filter("mcp__nova__tool_call", true, `{"name":"x","arguments_json":"{\"password\":\"hunter\""}`, "")
	if strings.Contains(in, "hunter") || !strings.Contains(in, hidden) {
		t.Error(in)
	}
	in, _ = Filter("mcp__x__call", true, `{"input":"[{\"password\":\"hunter\"}]"}`, "")
	if strings.Contains(in, "hunter") || !strings.Contains(in, hidden) {
		t.Error(in)
	}
	for _, call := range []string{
		`{"NAME":"request_credentials","ARGUMENTS":{"reason":"hunter"}}`,
		`{"calls":[{"name":"type","arguments":"{\"text\":\"hunter\"}"}]}`,
		`{"arguments_json":"{\"name\":\"type_text\",\"arguments\":{\"text\":\"hunter\"}}"}`,
	} {
		if in, _ = Filter("mcp__nova__tool_call", true, call, ""); strings.Contains(in, "hunter") || !strings.Contains(in, hidden) {
			t.Error(in)
		}
	}
	// Other texts may well begin so, and stay as they are.
	for _, want := range []string{
		`{"file_path":"a.js","new_string":"{ a: 1"}`,
		`{"input":"{ console.log(1) }"}`,
		`{"steps":[{"name":"type","input":"heading"}]}`,
		`{"new_string":"[{\"name\":\"type\",\"input\":\"text\"}]"}`,
		`{"file_path":"a.json","new_string":"{\n  \"a\": [1, 2]\n}\n"}`,
	} {
		if in, _ = Filter("mcp__x__call", true, want, ""); in != want {
			t.Errorf("%s reads %s", want, in)
		}
	}
}

func TestCallsInMessages(t *testing.T) {
	for message, kept := range map[string]bool{
		`{"content":[{"type":"tool_use","name":"mcp__browser__type","input":{"text":"hunter"}}]}`:                      false,
		`{"content":[{"type":"tool_use","name":"mcp__nova__tool_call","input":{"name":"type","arguments":"hunter"}}]}`: false,
		`{"content":[{"type":"tool_use","name":"mcp__x__run","input":{"steps":[{"name":"type","input":"hunter"}]}}]}`:  true,
	} {
		if got := strings.Contains(string(Raw([]byte(message))), "hunter"); got != kept {
			t.Errorf("%s: kept %v", message, got)
		}
	}
}
