package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

const (
	ibTestID     = "m_abcdefghijklmnopqrstuvwxyz"
	ibTestKey    = "ibk_testonly"
	ibTestOrigin = "https://27480-abcdefghijklmnopqrstuvwxyz.instabox.tech"
)

func testInstaBox(t *testing.T, handler http.HandlerFunc) (*InstaBoxAdapter, map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != ibTestKey {
			t.Error("missing API key")
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	a := NewInstaBoxAdapter()
	a.BaseURL = srv.URL + "/v1"
	return a, map[string]string{CredAPIKey: ibTestKey}
}

func TestInstaBoxLifecycle(t *testing.T) {
	const machinePath = "/v1/machines/" + ibTestID
	state := "running"
	a, creds := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Header.Get("Idempotency-Key") == "" {
			t.Error("mutation missing idempotency key")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/machines":
			var body struct {
				Name, TemplateID string
				Metadata         map[string]string
				VCPUs, MemMiB    int
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.TemplateID != "agent-browser" || body.Metadata[LabelManaged] != "true" || body.Metadata["project"] != "nova" || !strings.HasPrefix(body.Name, "new-thread-") || body.VCPUs != 2 || body.MemMiB != 4096 {
				t.Errorf("create body %+v", body)
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"id":"create","machineId":%q,"state":"queued"}`, ibTestID)
		case "GET " + machinePath:
			fmt.Fprintf(w, `{"id":%q,"name":"test","state":%q,"template":{"id":"agent-browser"},"spec":{"vcpus":2,"memMiB":4096},"runtime":{"ready":true},"metadata":{"project":"nova"}}`, ibTestID, state)
		case "POST " + machinePath + "/suspend":
			state = "suspended"
			fmt.Fprintf(w, `{"id":"stop","machineId":%q,"state":"running"}`, ibTestID)
		case "GET /v1/operations/stop":
			if r.URL.Query().Get("wait") == "" {
				t.Error("missing wait")
			}
			fmt.Fprintf(w, `{"id":"stop","machineId":%[1]q,"state":"succeeded","machine":{"id":%[1]q,"state":"suspended"}}`, ibTestID)
		case "POST " + machinePath + "/start":
			state = "running"
			fmt.Fprintf(w, `{"id":"start","machineId":%q,"state":"succeeded"}`, ibTestID)
		case "DELETE " + machinePath:
			if r.Header.Get("X-Confirm-Delete") != ibTestID {
				t.Error("missing confirmation")
			}
			fmt.Fprintf(w, `{"id":"delete","machineId":%q,"state":"succeeded"}`, ibTestID)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := t.Context()
	m, err := a.Create(ctx, creds, protocol.SandboxCreateParams{Name: "New Thread", Ephemeral: true, LaunchID: "launch-1", Size: "small", Labels: map[string]string{"project": "nova"}})
	if err != nil || m.State != StateStarting || m.ID != ibTestID {
		t.Fatalf("create %+v %v", m, err)
	}
	m, err = a.Get(ctx, creds, m.ID)
	if err != nil || m.State != StateRunning || m.Image != "agent-browser" || m.Size != "small" || m.Labels["project"] != "nova" || m.WorkDir != "/data/home" {
		t.Fatalf("get %+v %v", m, err)
	}
	m, err = a.Stop(ctx, creds, m.ID)
	if err != nil || m.State != StateStopped {
		t.Fatalf("stop %+v %v", m, err)
	}
	m, err = a.Start(ctx, creds, m.ID)
	if err != nil || m.State != StateRunning {
		t.Fatalf("start %+v %v", m, err)
	}
	if err := a.Delete(ctx, creds, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(ctx, creds, "name"); err == nil {
		t.Fatal("deleted by a reusable name")
	}
}

func TestInstaBoxList(t *testing.T) {
	a, creds := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("metadata") != LabelManaged+":true" {
			t.Error("listing machines outside Nova")
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			fmt.Fprintf(w, `{"machines":[{"id":%q,"state":"running","runtime":{"ready":false}}],"nextCursor":"a+b"}`, ibTestID)
		case "a+b":
			fmt.Fprint(w, `{"machines":[{"id":"m_zyxwvutsrqponmlkjihgfedcba","state":"suspended"}],"nextCursor":null}`)
		default:
			t.Error("bad cursor")
		}
	})
	items, err := a.List(t.Context(), creds)
	if err != nil || len(items) != 2 || items[0].State != StateStarting || items[1].State != StateStopped {
		t.Fatalf("list %+v %v", items, err)
	}
}

func TestInstaBoxBootstrapTransport(t *testing.T) {
	data := []byte{0, 1, 255}
	a, creds := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/machines/" + ibTestID + "/exec":
			var body struct {
				NoHistory bool
				Argv      []string
				Envs      map[string]string
				Cwd       string
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if !body.NoHistory || len(body.Argv) != 2 || body.Argv[1] != "$X a" || body.Envs["X"] != "ok" || body.Cwd != "/tmp" {
				t.Errorf("exec %+v", body)
			}
			fmt.Fprint(w, `{"exitCode":9,"stdout":"data","stderr":"err"}`)
		case "PUT /v1/machines/" + ibTestID + "/files":
			got, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(got, data) || r.URL.Query().Get("path") != "/tmp/a+b" || r.URL.Query().Get("mode") != "0600" {
				t.Error("invalid upload")
			}
			w.WriteHeader(http.StatusCreated)
		case "POST /v1/machines/" + ibTestID + "/ports":
			var body struct {
				Access      string
				RotateToken bool
				Port        int
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Access != "private" || !body.RotateToken || body.Port != DefaultNovadPort {
				t.Errorf("publish %+v", body)
			}
			fmt.Fprintf(w, `{"machineId":%q,"access":"private","url":%q,"token":"ibp_test","port":27480}`, ibTestID, ibTestOrigin)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := t.Context()
	result, err := a.Exec(ctx, creds, ibTestID, protocol.SandboxExecParams{Argv: []string{"echo", "$X a"}, Cwd: "/tmp", Env: map[string]string{"X": "ok"}})
	if err != nil || result.ExitCode != 9 || result.Stdout != "data" || result.Stderr != "err" {
		t.Fatalf("exec %+v %v", result, err)
	}
	if err := a.UploadFile(ctx, creds, ibTestID, "/tmp/a+b", data); err != nil {
		t.Fatal(err)
	}
	ep, err := a.Endpoint(ctx, creds, ibTestID, 0)
	if err != nil || ep.HTTPURL != ibTestOrigin || ep.WSURL != httpToWSURL(ibTestOrigin) || !ep.TLSRequired || ep.Headers["Cookie"] != "__Host-instabox_port_auth=ibp_test" || ep.TokenHeader != "X-Nova-Token" {
		t.Fatalf("endpoint %+v %v", ep, err)
	}
}

func TestInstaBoxRejectsUnsafeResponses(t *testing.T) {
	a, creds := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/machines" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":{"code":"invalid_key","message":%q}}`, ibTestKey)
			return
		}
		fmt.Fprintf(w, `{"machineId":%q,"access":"private","url":%q,"token":"ibp_secret","port":27480}`, ibTestID, ibTestOrigin+".invalid")
	})
	if _, err := a.ValidateCredentials(t.Context(), nil); !errors.Is(err, ErrMissingCredentials) {
		t.Fatal(err)
	}
	status, err := a.ValidateCredentials(t.Context(), creds)
	if !errors.Is(err, ErrUnauthorized) || status.Configured || strings.Contains(status.Error, ibTestKey) || strings.Contains(err.Error(), ibTestKey) {
		t.Fatal("unsafe credential failure")
	}
	if _, err := a.Endpoint(t.Context(), creds, ibTestID, 0); err == nil || strings.Contains(err.Error(), "ibp_secret") {
		t.Fatal("unsafe endpoint")
	}
}

func TestInstaBoxLaunchRetryGetsANewMachine(t *testing.T) {
	var firstKey, firstName string
	a, creds := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		key := r.Header.Get("Idempotency-Key")
		if key == firstKey || body.Name == firstName {
			t.Error("retry would reuse the deleted machine")
		}
		firstKey, firstName = key, body.Name
		fmt.Fprintf(w, `{"machineId":%q,"state":"queued"}`, ibTestID)
	})
	for range 2 {
		if _, err := a.Create(t.Context(), creds, protocol.SandboxCreateParams{Name: "Crew", LaunchID: "same-launch", Ephemeral: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstaBoxCredentials(t *testing.T) {
	store := NewSecretStoreWithOptions(SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, EnvLookup: func(k string) string {
		if k == "INSTABOX_API_KEY" {
			return ibTestKey
		}
		return ""
	}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-API-Key") {
		case "ibk_wrong_secret":
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":"unauthorized","message":"Invalid API key."}}`)
		case "ibk_narrow_secret":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":"missing_scope","requiredScopes":["machines:read"]}}`)
		case "ibk_later_secret":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"machines":[]}`)
		}
	}))
	defer srv.Close()
	a := NewInstaBoxAdapter()
	a.BaseURL = srv.URL + "/v1"
	r := NewRegistry(store, a)
	id := protocol.SandboxProviderInstaBox
	saved := func(want string) {
		t.Helper()
		if creds, err := r.ResolvedCreds(t.Context(), id); err != nil || creds[CredAPIKey] != want {
			t.Fatalf("another key is saved (%v)", err)
		}
	}
	saved(ibTestKey) // from the environment
	save := func(key string) (protocol.SandboxCredentialStatus, error) {
		status, err := r.SetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: id, APIKey: key, BaseURL: "https://example.invalid"})
		if key != "" && (strings.Contains(fmt.Sprint(err), key) || strings.Contains(fmt.Sprint(status), key)) {
			t.Error("the answer has the key")
		}
		return status, err
	}
	status, err := save("ibk_saved_secret")
	if err != nil || !status.Configured || status.BaseURL != "" || status.Error != "" || status.Valid == nil || !*status.Valid {
		t.Fatalf("a good key: %+v, %v", status, err)
	}
	if _, err := save(""); !errors.Is(err, ErrMissingCredentials) {
		t.Fatal("accepted empty key")
	}
	for key, want := range map[string]string{"ibk_wrong_secret": "Invalid API key", "ibk_narrow_secret": "machines:read"} {
		if _, err := save(key); err == nil || !strings.Contains(err.Error(), "not saved") || !strings.Contains(err.Error(), want) {
			t.Errorf("a refused key: %v", err)
		}
		saved("ibk_saved_secret")
	}
	if status, err = save("ibk_later_secret"); err != nil || !status.Configured || status.Valid != nil || !strings.Contains(status.Error, "Not checked") {
		t.Errorf("InstaBox has a problem: %+v, %v", status, err)
	}
	saved("ibk_later_secret")
	a.BaseURL = "http://127.0.0.1:1"
	if status, err = save("ibk_offline_secret"); err != nil || !status.Configured || !strings.Contains(status.Error, "Not checked") {
		t.Errorf("no connection: %+v, %v", status, err)
	}
	saved("ibk_offline_secret")
}

// A slow check of a key doesn't undo what the user did during it.
func TestSlowCredentialCheckUndoesNothing(t *testing.T) {
	const slow, quick = "ibk_slow_secret", "ibk_quick_secret"
	id := protocol.SandboxProviderInstaBox
	params := func(key string) protocol.SandboxSetCredentialsParams {
		return protocol.SandboxSetCredentialsParams{ProviderID: id, APIKey: key}
	}
	for name, test := range map[string]struct {
		meanwhile func(r *Registry, hangUp func()) error
		want      string
	}{
		"another key": {func(r *Registry, _ func()) error {
			_, err := r.SetCredentials(context.Background(), params(quick))
			return err
		}, quick},
		"removed":              {func(r *Registry, _ func()) error { return r.DeleteCredentials(id) }, ""},
		"the app has gone off": {func(_ *Registry, hangUp func()) error { hangUp(); return nil }, "ibk_old_secret"},
	} {
		t.Run(name, func(t *testing.T) {
			asked, answer := make(chan struct{}), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-API-Key") == slow {
					close(asked)
					<-answer
				}
				fmt.Fprint(w, `{"machines":[]}`)
			}))
			defer srv.Close()
			store := NewSecretStoreWithOptions(SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, EnvLookup: func(string) string { return "" }})
			if err := store.Set(id, map[string]string{CredAPIKey: "ibk_old_secret"}); err != nil {
				t.Fatal(err)
			}
			a := NewInstaBoxAdapter()
			a.BaseURL = srv.URL + "/v1"
			r := NewRegistry(store, a)
			ctx, hangUp := context.WithCancel(t.Context())
			defer hangUp()
			saved := make(chan error, 1)
			go func() {
				_, err := r.SetCredentials(ctx, params(slow))
				saved <- err
			}()
			<-asked
			err := test.meanwhile(r, hangUp)
			close(answer)
			if err != nil {
				t.Fatal(err)
			}
			if <-saved == nil {
				t.Error("the slow save says that it worked")
			}
			if creds, _ := store.Get(id); creds[CredAPIKey] != test.want {
				t.Error("another key is stored than the user's last choice")
			}
		})
	}
}
