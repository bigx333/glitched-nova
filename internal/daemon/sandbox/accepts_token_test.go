package sandbox

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
)

// A proxy in front of novad can want a login in Authorization. That is novad's
// own header if the token has no other, and then nothing else may answer in it.
func TestAcceptsTokenKeepsTheProxysLogin(t *testing.T) {
	novad := func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"X-Nova-Token", "Authorization"} {
			if token := strings.TrimPrefix(r.Header.Get(name), "Bearer "); token == "right" || token == "another" {
				_, _ = w.Write([]byte(`{"ticket":"made-up"}`))
				return
			}
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
	proxy := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic made-up" {
			http.Error(w, "the proxy wants its login", http.StatusUnauthorized)
			return
		}
		novad(w, r)
	}
	refuses := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "unauthorized", http.StatusUnauthorized) }
	for _, tc := range []struct {
		name                string
		serve               http.HandlerFunc
		tokenHeader, header string
		value, token        string
		accepted, unclear   bool
	}{
		{"proxy, right token", proxy, "X-Nova-Token", "Authorization", "Basic made-up", "right", true, false},
		{"proxy, wrong token", proxy, "X-Nova-Token", "Authorization", "Basic made-up", "wrong", false, true},
		{"proxy that refuses its login", refuses, "X-Nova-Token", "Authorization", "Basic expired", "right", false, true},
		{"no proxy, wrong token", novad, "", "Cookie", "made-up", "wrong", false, false},
		{"another login in the token's header", novad, "", "Authorization", "Bearer another", "right", true, false},
		{"another login beside the wrong token", novad, "X-Login", "X-Nova-Token", "another", "wrong", false, true},
		{"another login in novad's other header", novad, "", "X-Nova-Token", "another", "wrong", false, true},
	} {
		// These novads are from before the proof.
		serve := tc.serve
		tc.serve = func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == lifecycle.LoginProofPath {
				http.NotFound(w, r)
				return
			}
			serve(w, r)
		}
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.serve)
			defer srv.Close()
			ok, err := AcceptsToken(t.Context(), srv.Client(), EndpointInfo{HTTPURL: srv.URL, TokenHeader: tc.tokenHeader, Headers: map[string]string{tc.header: tc.value}}, tc.token, false)
			if ok != tc.accepted || (err != nil) != tc.unclear {
				t.Errorf("accepted: %t, %v", ok, err)
			}
		})
	}
}
