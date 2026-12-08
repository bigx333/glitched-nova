package accountpool

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

const (
	origUUID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	newUUID  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

func userIDOf(t *testing.T, body []byte) string {
	t.Helper()
	var req struct {
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	return req.Metadata.UserID
}

func TestParseClaudeRequestBodyEncodedUserID(t *testing.T) {
	user := `{"account_uuid":"` + origUUID + `","session_id":"s1","parent_session_id":"p1","device_id":"d"}`
	body, _ := json.Marshal(map[string]any{"model": "claude-sonnet-4", "stream": true, "metadata": map[string]string{"user_id": user}})
	p := ParseClaudeRequestBody(body)
	if p.Family != protocol.PoolFamilySonnet || p.AffinityID != "session:s1" || p.ParentAffinityID != "session:p1" {
		t.Fatalf("parsed = %+v", p)
	}
	rewritten := p.ForAccount(newUUID)
	var u map[string]string
	_ = json.Unmarshal([]byte(userIDOf(t, rewritten)), &u)
	if u["account_uuid"] != newUUID || u["device_id"] != "d" || !strings.Contains(string(rewritten), `"stream":true`) {
		t.Fatalf("rewritten = %s", rewritten)
	}
	if string(p.ForAccount(origUUID)) != string(body) || string(p.ForAccount("")) != string(body) {
		t.Fatal("same or empty uuid must keep the body byte for byte")
	}
}

func TestParseClaudeRequestBodyLegacyUserID(t *testing.T) {
	legacy := "user_abc_account_" + origUUID + "_session_" + newUUID
	body, _ := json.Marshal(map[string]any{"model": "claude-opus", "metadata": map[string]string{"user_id": legacy}})
	p := ParseClaudeRequestBody(body)
	if p.AffinityID != "session:"+newUUID || p.ParentAffinityID != "" {
		t.Fatalf("parsed = %+v", p)
	}
	other := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if got := userIDOf(t, p.ForAccount(other)); got != "user_abc_account_"+other+"_session_"+newUUID {
		t.Fatalf("rewritten = %s", got)
	}
}

func TestParseClaudeRequestBodyIgnoresInvalidUUIDAndJunk(t *testing.T) {
	user := `{"account_uuid":"invalid","session_id":"s","parent_session_id":"s"}`
	body, _ := json.Marshal(map[string]any{"metadata": map[string]string{"user_id": user}})
	p := ParseClaudeRequestBody(body)
	if p.ParentAffinityID != "" || string(p.ForAccount(newUUID)) != string(body) {
		t.Fatalf("parsed = %+v", p)
	}
	junk := ParseClaudeRequestBody([]byte("not json"))
	if junk.Family != protocol.PoolFamilyOther || junk.AffinityID != "" || string(junk.ForAccount(newUUID)) != "not json" {
		t.Fatalf("junk = %+v", junk)
	}
	ctrl, _ := json.Marshal(map[string]any{"metadata": map[string]string{"user_id": `{"session_id":"a\u0001b"}`}})
	if ParseClaudeRequestBody(ctrl).AffinityID != "" {
		t.Fatal("control characters must not become an affinity id")
	}
}

func TestParseCodexRequestBodyAffinitySources(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		header     http.Header
		wantID     string
		wantParent string
	}{
		{"thread header wins", `{"prompt_cache_key":"k"}`, http.Header{"Thread-Id": {"t1"}, "Session-Id": {"s1"}}, "session:t1", ""},
		{"turn metadata header", `{}`, http.Header{"X-Codex-Turn-Metadata": {`{"session_id":"s2","forked_from_thread_id":"f1"}`}}, "session:s2", "session:f1"},
		{"client metadata", `{"client_metadata":{"thread_id":"t3","x-codex-parent-thread-id":"p3"}}`, http.Header{}, "session:t3", "session:p3"},
		{"parent equal to session is dropped", `{}`, http.Header{"Session-Id": {"s4"}, "X-Codex-Parent-Thread-Id": {"s4"}}, "session:s4", ""},
		{"cache key fallback", `{"prompt_cache_key":"k5"}`, http.Header{"X-Codex-Parent-Thread-Id": {"p"}}, "cache:k5", ""},
		{"nothing", `{}`, http.Header{}, "", ""},
	}
	for _, c := range cases {
		p := ParseCodexRequestBody([]byte(c.body), c.header)
		if p.Family != protocol.PoolFamilyOther || p.AffinityID != c.wantID || p.ParentAffinityID != c.wantParent {
			t.Errorf("%s: got %q / %q", c.name, p.AffinityID, p.ParentAffinityID)
		}
		if string(p.ForAccount(newUUID)) != c.body {
			t.Errorf("%s: codex body must pass through", c.name)
		}
	}
}
