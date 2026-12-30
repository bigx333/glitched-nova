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
