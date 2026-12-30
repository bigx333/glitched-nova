package sandbox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBoatTellsWhoIsSignedIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me":
			fmt.Fprint(w, `{"ok":true,"user":{"id":"acc_1","login":"","email":"ann@example.com"}}`)
		case "/sandboxes/bx_1":
			fmt.Fprint(w, `{"ok":true,"sandbox":{"id":"bx_1","state":"running","access":"view"}}`)
		}
	}))
	defer srv.Close()
	a, creds := NewBoatAdapter(), map[string]string{CredAccessToken: "t", CredBaseURL: srv.URL}
	if account, name, err := a.Login(t.Context(), creds); account != "acc_1" || name != "ann@example.com" || err != nil {
		t.Errorf("Login = %q, %q, %v", account, name, err)
	}
	if inst, err := a.Get(t.Context(), creds, "bx_1"); err != nil || inst.ProviderMeta["access"] != "view" {
		t.Errorf("Get = %+v, %v", inst, err)
	}
}
