package redact

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// An address says what the server is, and has the name of a key in its place.
func TestMCPAddressHasNoKeys(t *testing.T) {
	for want, srv := range map[string]protocol.MCPServer{
		"npx -y @x/docs --folder plain-folder": {Command: "npx", Args: []string{"-y", "@x/docs", "--folder", "plain-folder"}},
		"npx --api-key [api-key] --token=[token] --authorization [authorization] [API_KEY]": {Command: "npx", Env: map[string]string{"API_KEY": "fake-environment"},
			Args: []string{"--api-key", "fake-argument", "--token=fake-token", "--authorization", "fake-authorization", "fake-environment"}},
		"npx mcp-remote https://x.example/mcp --header Authorization:[Authorization]": {Command: "npx", Args: []string{"mcp-remote", "https://x.example/mcp", "--header", "Authorization:Bearer fake-credentials"}},
		"npx --header=X-Api-Key: [X-Api-Key]":                                         {Command: "npx", Args: []string{"--header=X-Api-Key: fake-header"}},
		"https://[URL user]:[URL password]@x.example/mcp?key=[key]":                   {URL: "https://fake-user:fake%20password@x.example/mcp?key=fake-query"},
		"npx keycloak:latest-version --password=[password]":                           {Command: "npx", Args: []string{"keycloak:latest-version", "--password=fake phrase: with a colon "}},
		"https://x.example/mcp":                                                       {URL: "https://x.example/mcp", Headers: map[string]string{"Authorization": "Bearer fake-credentials"}},
	} {
		if got := MCPAddress(srv); got != want {
			t.Errorf("says %q, want %q", got, want)
		}
	}
}
