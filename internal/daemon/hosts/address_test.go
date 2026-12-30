package hosts

import (
	"net/http"
	"net/url"
	"testing"
)

func TestLoginClientStaysAtItsServer(t *testing.T) {
	for _, tc := range []struct {
		hops             []string
		login, sameRoute bool // whether each client follows the last hop
	}{
		{[]string{"http://box/a", "http://box/b"}, true, false},
		{[]string{"http://box/a?to=b", "http://box/a?to=c"}, true, false},
		{[]string{"http://box/a", "https://BOX/a"}, true, true},
		{[]string{"http://box/a", "https://box:443/a"}, true, true},
		{[]string{"https://box:443/a", "https://box/a"}, true, true},
		{[]string{"http://box:8080/a", "https://box:8080/a"}, false, false},
		{[]string{"http://box:8080/a", "https://box/a"}, false, false},
		{[]string{"http://box/a", "https://box/a", "http://box/a"}, false, false},
		{[]string{"http://box/a", "http://box:443/a"}, false, false},
		{[]string{"https://box/a", "https://files.box/a"}, false, false},
	} {
		var via []*http.Request
		for _, hop := range tc.hops {
			req, err := http.NewRequest(http.MethodGet, hop, nil)
			if err != nil {
				t.Fatal(err)
			}
			via = append(via, req)
		}
		m := &Manager{httpClient: &http.Client{}}
		last := len(via) - 1
		for samePath, want := range map[bool]bool{false: tc.login, true: tc.sameRoute} {
			if err := m.loginClient(samePath).CheckRedirect(via[last], via[:last]); (err == nil) != want {
				t.Errorf("%v, same path only %t: %v", tc.hops, samePath, err)
			}
		}
	}
}

func TestParseAddress(t *testing.T) {
	for raw, health := range map[string]string{
		"http://box":                 "http://box/healthz",
		"wss://Box:8443/a/ws?key=1":  "https://Box:8443/a/healthz?key=1",
		"ws://[::1]:80/ws":           "http://[::1]:80/healthz",
		"https://box/a%20b":          "https://box/a%20b/healthz",
		"ws://box/a//ws":             "",
		"ws://box//ws":               "",
		"ws://box/a/../b/ws":         "",
		"ws://box/a%2Fb/ws":          "",
		"ws://box/socket":            "",
		"http://box/a/ws":            "",
		"ws://somebody:made@box/ws":  "",
		"http://box/#somewhere-else": "",
	} {
		a, err := parseAddress(raw)
		if (err != nil) != (health == "") {
			t.Errorf("%s: %v", raw, err)
		}
		if err != nil {
			continue
		}
		if got := a.url("http", "/healthz"); got != health {
			t.Errorf("%s: %s, want %s", raw, got, health)
		}
		if u, _ := url.Parse(raw); u.Scheme[0] == 'w' && a.url("ws", "/ws") != raw {
			t.Errorf("%s became %s", raw, a.url("ws", "/ws"))
		}
	}
}
