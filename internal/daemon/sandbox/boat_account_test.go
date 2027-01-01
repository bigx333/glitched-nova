package sandbox

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestBoatAccount(t *testing.T) {
	for name, c := range map[string]struct {
		body   string
		want   protocol.SandboxAccount
		wallet float64
		few    bool
	}{
		"few":       {`{"starts":{"unlimited":false,"minute":{"limit":12,"used":0,"remaining":12},"day":{"limit":200,"used":163,"remaining":37}},"wallet":{"balanceDollars":4.2}}`, protocol.SandboxAccount{StartsPerDay: 200, StartsLeft: 37}, 4.2, true},
		"over":      {`{"starts":{"day":{"limit":200,"used":210,"remaining":-10}},"wallet":{"balanceDollars":-1}}`, protocol.SandboxAccount{StartsPerDay: 200}, -1, true},
		"unlimited": {`{"starts":{"unlimited":true,"day":null},"wallet":null}`, protocol.SandboxAccount{}, 0, false},
		"silent":    {`{"canStart":true}`, protocol.SandboxAccount{}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/limits" || r.Header.Get("X-Boat-Org") != "acme" {
					t.Errorf("asked %s %s for %q", r.Method, r.URL.Path, r.Header.Get("X-Boat-Org"))
				}
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			got, err := NewBoatAdapter().Account(t.Context(), map[string]string{CredAuthMethod: "oauth", CredAccessToken: "token", CredBaseURL: srv.URL, CredOrg: "acme"})
			if err != nil {
				t.Fatal(err)
			}
			var wallet float64
			if got.WalletDollars != nil {
				wallet = *got.WalletDollars
			}
			if got.StartsPerDay != c.want.StartsPerDay || got.StartsLeft != c.want.StartsLeft || wallet != c.wallet || got.FewStarts() != c.few {
				t.Errorf("got %+v, wallet %v", got, wallet)
			}
		})
	}
}
