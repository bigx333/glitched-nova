package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// What the providers get when a sandbox's novad starts: the secrets are in the
// environment of that one command, and in nothing that a provider keeps or that
// other programs on the machine can read.
func TestLaunchKeepsSecretsOutOfTheCommand(t *testing.T) {
	const remote, github = "made-up-remote-token", "gho_made_up_github_login"
	launchEnv := map[string]string{"GH_TOKEN": github, "NOVA_MADE_UP": "made-up-setting"}
	secrets := []string{remote, github, "made-up-setting"}
	for _, s := range secrets[:3] {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(s)))
	}

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.URL.String()+" "+string(body))
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/commands"):
			_, _ = w.Write([]byte(`{"ok":true,"type":"command.finished","success":true,"exitCode":0,"stdout":"nova-token-staged"}`))
		case strings.HasSuffix(r.URL.Path, "/containers/sbx_1/exec"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"exec_1"}`))
		case strings.HasSuffix(r.URL.Path, "/exec/exec_1/start"):
			_, _ = w.Write(append([]byte{1, 0, 0, 0, 0, 0, 0, byte(len(tokenStaged))}, tokenStaged...))
		case strings.HasSuffix(r.URL.Path, "/exec/exec_1/json"):
			_, _ = w.Write([]byte(`{"ExitCode":0}`))
		default: // the endpoint, which comes after the launch
			http.Error(w, `{"message":"enough"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for name, adapter := range map[string]Adapter{
		"boat":   &BoatAdapter{BaseURL: srv.URL, HTTPClient: srv.Client()},
		"docker": &DockerAdapter{SocketPath: srv.URL, HTTPClient: srv.Client()},
	} {
		t.Run(name, func(t *testing.T) {
			bodies = nil
			inst := protocol.SandboxInstance{ID: "sbx_1", ProviderID: adapter.ID(), Arch: "amd64"}
			_, _ = BootstrapNovadWithEnv(context.Background(), adapter, map[string]string{CredAccessToken: "made-up"}, inst, writeFakeNovad(t), remote, DefaultNovadPort, launchEnv)
			launches, writes := 0, 0
			for _, body := range bodies {
				got, rest := splitLaunchEnv(t, body)
				if strings.Contains(rest, "nohup") {
					launches++
					if got[lifecycle.EnvRemoteToken] != "" || got["GH_TOKEN"] != github || got["NOVA_MADE_UP"] != "made-up-setting" {
						t.Errorf("the launch has the wrong variables: %v", got)
					}
				}
				if got[lifecycle.EnvRemoteToken] == remote {
					writes++
				}
				for _, secret := range secrets {
					if strings.Contains(rest, secret) {
						t.Errorf("%q is outside the environment: %s", secret, rest)
					}
				}
			}
			if launches != 1 || writes != 1 {
				t.Errorf("%d launches and %d writes of the token in %q", launches, writes, bodies)
			}
		})
	}
}

// splitLaunchEnv takes the environment out of a request of either provider.
func splitLaunchEnv(t *testing.T, request string) (env map[string]string, rest string) {
	t.Helper()
	path, body, _ := strings.Cut(request, " ")
	env = map[string]string{}
	var fields map[string]any
	if body == "" {
		return env, path
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	if vars, ok := fields["env"].(map[string]any); ok { // Boat
		for k, v := range vars {
			env[k], _ = v.(string)
		}
	}
	if vars, ok := fields["Env"].([]any); ok { // Docker
		for _, kv := range vars {
			k, v, _ := strings.Cut(kv.(string), "=")
			env[k] = v
		}
	}
	delete(fields, "env")
	delete(fields, "Env")
	left, _ := json.Marshal(fields)
	return env, path + " " + string(left)
}
