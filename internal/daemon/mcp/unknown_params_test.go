package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestToolsRefuseUnknownParameters(t *testing.T) {
	s, err := NewServer(Config{ThreadID: "thr_1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range s.toolOrder {
		ran := false
		tool := s.tools[name]
		tool.handler = func(context.Context, json.RawMessage) (any, error) { ran = true; return nil, nil }
		_, err := tool.call(context.Background(), json.RawMessage(`{"no_such_parameter":1}`))
		var invalid *invalidArgsError
		if ran || !errors.As(err, &invalid) || !strings.Contains(err.Error(), `"no_such_parameter" for `+name) {
			t.Errorf("%s: ran %v, %v", name, ran, err)
		}
		if _, err := tool.call(context.Background(), json.RawMessage(`{}`)); !ran || err != nil {
			t.Errorf("%s without parameters: ran %v, %v", name, ran, err)
		}
	}

	archive := s.tools["thread_archive"]
	_, err = archive.call(context.Background(), json.RawMessage(`{"id":"thr_2","force":true,"archived":true}`))
	want := `unknown parameters "force", "id" for thread_archive, so nothing was done; it takes archived, thread_id`
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	_, err = s.handleToolCall(context.Background(), json.RawMessage(`{"name":"thread_archive","arguments":{"id":"thr_2"}}`))
	if err == nil || !strings.Contains(err.Error(), `unknown parameter "id" for thread_archive`) {
		t.Errorf("through tool_call: %v", err)
	}

	// As before, the case of a name doesn't matter.
	ran := false
	archive.handler = func(context.Context, json.RawMessage) (any, error) { ran = true; return nil, nil }
	if _, err := archive.call(context.Background(), json.RawMessage(`{"threadID":"thr_2"}`)); err != nil || !ran {
		t.Errorf("threadID: ran %v, %v", ran, err)
	}
}

func TestToolsRefuseUnknownNamesInNestedObjects(t *testing.T) {
	s, err := NewServer(Config{ThreadID: "thr_1"})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name, args string) (ran bool, err error) {
		tool := s.tools[name]
		tool.handler = func(context.Context, json.RawMessage) (any, error) { ran = true; return nil, nil }
		_, err = tool.call(context.Background(), json.RawMessage(args))
		return ran, err
	}
	for _, c := range []struct{ tool, args, want string }{
		{"todos_set", `{"todos":[{"title":"A"},{"title":"B","state":"completed"}]}`,
			`unknown parameter "state" in todos[1] for todos_set, so nothing was done; todos[1] takes id, status, title`},
		{"clarify_questions", `{"questions":[{"prompt":"Which?","options":["A",{"label":"B","value":1,"hint":""}]}]}`,
			`unknown parameters "hint", "value" in questions[0].options[1] for clarify_questions, so nothing was done; questions[0].options[1] takes description, id, label, recommended`},
		{"clarify_questions", `{"options":[{"label":"A","default":true}]}`, `unknown parameter "default" in options[0] for`},
		{"request_credentials", `{"reason":"r","fields":[{"name":"KEY","optional":true}]}`, `unknown parameter "optional" in fields[0] for`},
		{"reply_actions", `{"actions":[{"label":"L","prompt":"P","target":"thread","provider":"codex"}]}`, `actions[0] takes cwd, label, model, prompt, target`},
	} {
		if ran, err := call(c.tool, c.args); ran || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ran %v\ngot  %v\nwant %s", c.args, ran, err, c.want)
		}
	}
	for _, c := range [][2]string{
		{"todos_set", `{"todos":[{"ID":"1","Title":"A","status":"pending"}]}`},
		{"todos_set", `{"todos":null}`},
		{"clarify_questions", `{"title":"T","options":["A",{"label":"B","recommended":true}],"allow_other":true}`},
		{"clarify_questions", `{"questions":[{"prompt":"Which?","multiSelect":true,"allowOther":false,"options":["A"]}]}`},
		{"reply_actions", `{"actions":[{"label":"L","prompt":"P","target":"thread","modelId":"m"}]}`},
		{"show_visual", `{"title":"T","spec":{"anything":{"goes":1}}}`}, // It checks the spec itself.
		{"tool_call", `{"name":"todos_set","arguments":{"anything":1}}`},
	} {
		if ran, err := call(c[0], c[1]); !ran || err != nil {
			t.Errorf("%s %s: ran %v, %v", c[0], c[1], ran, err)
		}
	}
	_, err = s.handleToolCall(context.Background(), json.RawMessage(`{"name":"todos_set","arguments":{"todos":[{"text":"A"}]}}`))
	if err == nil || !strings.Contains(err.Error(), `unknown parameter "text" in todos[0] for todos_set`) {
		t.Errorf("through tool_call: %v", err)
	}
}
