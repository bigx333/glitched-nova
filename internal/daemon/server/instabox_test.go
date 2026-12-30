package server

import (
	"testing"

	"glitched-nova/internal/daemon/sandbox"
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

func TestInstaBoxCrewProvider(t *testing.T) {
	store := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, DisableEnv: true})
	s := &Server{sandboxes: sandbox.NewRegistry(store)}
	if _, ok := s.crewSandboxProvider(); ok {
		t.Fatal("unexpected configured account")
	}
	if _, err := s.sandboxes.SetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: protocol.SandboxProviderInstaBox, APIKey: "ibk_example"}); err != nil {
		t.Fatal(err)
	}
	if id, ok := s.crewSandboxProvider(); !ok || id != protocol.SandboxProviderInstaBox {
		t.Fatalf("crew provider %q, configured %t", id, ok)
	}
}
