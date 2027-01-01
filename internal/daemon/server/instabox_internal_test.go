package server

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestInstaBoxProxyCookieStaysOutOfHostRecords(t *testing.T) {
	var host protocol.Host
	ep := sandbox.EndpointInfo{HTTPURL: "https://example.invalid", TokenHeader: "X-Nova-Token", Headers: map[string]string{"Cookie": "__Host-instabox_port_auth=private", "X-Route": "edge"}}
	applySandboxEndpointToHost(&host, ep)
	if host.HTTPURL != ep.HTTPURL || host.TokenHeader != ep.TokenHeader || len(host.ExtraHeaders) != 1 || host.ExtraHeaders["X-Route"] != "edge" {
		t.Fatal("host must keep routing information without exposing the proxy cookie")
	}
	if ep.Headers["Cookie"] == "" {
		t.Fatal("lost the credential for the secret store")
	}
}

func TestCrewSandboxProvider(t *testing.T) {
	const boat, instaBox, docker = protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker
	db, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, c := range []struct {
		chosen protocol.SandboxProviderID
		setUp  []protocol.SandboxProviderID
		want   protocol.SandboxProviderID
		refuse string
	}{
		{},
		{setUp: []protocol.SandboxProviderID{instaBox}, want: instaBox},
		{setUp: []protocol.SandboxProviderID{boat}, want: boat},
		{setUp: []protocol.SandboxProviderID{docker, boat}, want: boat},
		{setUp: []protocol.SandboxProviderID{docker, boat, instaBox}, want: instaBox},
		{chosen: boat, setUp: []protocol.SandboxProviderID{instaBox, boat}, want: boat},
		{chosen: instaBox, setUp: []protocol.SandboxProviderID{instaBox, docker}, want: instaBox},
		{chosen: instaBox, setUp: []protocol.SandboxProviderID{boat}, refuse: "InstaBox"},
		{chosen: boat, setUp: []protocol.SandboxProviderID{instaBox}, refuse: "boat.dev"},
		{chosen: docker, setUp: []protocol.SandboxProviderID{boat}, want: docker},
		{chosen: "gone", setUp: []protocol.SandboxProviderID{boat}, refuse: "gone"},
	} {
		secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, DisableEnv: true})
		for _, id := range c.setUp {
			if err := secrets.Set(id, map[string]string{sandbox.CredAPIKey: "example", sandbox.CredAuthMethod: "oauth", sandbox.CredAccessToken: "example", sandbox.CredRefreshToken: "example"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.UpdatePreferences(t.Context(), json.RawMessage(`{"crewSandboxProvider":"`+string(c.chosen)+`"}`)); err != nil {
			t.Fatal(err)
		}
		s := &Server{store: db, sandboxes: sandbox.NewRegistry(secrets)}
		got, automatic, err := s.crewSandboxProvider(t.Context())
		if got != c.want || automatic != (c.chosen == "") || (err != nil) != (c.refuse != "") || err != nil && !strings.Contains(err.Error(), "set to "+c.refuse+",") {
			t.Errorf("%q with %v set up = %q, %v", c.chosen, c.setUp, got, err)
		}
	}
}
