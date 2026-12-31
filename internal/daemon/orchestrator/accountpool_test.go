package orchestrator

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

type recordingStartAdapter struct {
	*provider.MockAdapter
	mu   sync.Mutex
	reqs []provider.SessionRequest
}

func (a *recordingStartAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.reqs = append(a.reqs, req)
	a.mu.Unlock()
	return a.MockAdapter.StartSession(ctx, req, ctrl)
}

func (a *recordingStartAdapter) started() []provider.SessionRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.reqs)
}

type fakePoolRouter struct {
	mu        sync.Mutex
	signature string
	calls     []string

	noAccounts error
}

func (r *fakePoolRouter) WaitForAccounts(context.Context, provider.ProviderAdapter, string) error {
	return r.noAccounts
}

func (r *fakePoolRouter) PoolOf(context.Context, string, string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.signature == "direct" {
		return ""
	}
	return "pool"
}

func (r *fakePoolRouter) SessionRouting(_ context.Context, providerID, threadID string) (map[string]string, []string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, providerID+"/"+threadID)
	if r.signature == "direct" {
		return nil, nil, "direct"
	}
	return map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:1/api/pool", "ANTHROPIC_AUTH_TOKEN": r.signature},
		[]string{"-c", "model_provider=\"nova-account-pool\""}, r.signature
}

func (r *fakePoolRouter) set(sig string) {
	r.mu.Lock()
	r.signature = sig
	r.mu.Unlock()
}

func TestEngineInjectsPoolRoutingAndRestartsOnSignatureChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st := openTestStore(t)
	adapter := &recordingStartAdapter{MockAdapter: provider.NewMockAdapter()}
	engine, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engine.Shutdown(ctx) }()
	router := &fakePoolRouter{signature: "tok-1"}
	engine.SetAccountPoolRouter(router)

	dir := t.TempDir()
	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "P", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "T", ProviderID: adapter.DriverID(), ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"ANTHROPIC_BASE_URL": "https://user.example", "KEEP_ME": "1"} {
		if _, err := st.SetEnvVar(ctx, protocol.ProjectEnvSetParams{Scope: protocol.EnvScopeProject, ScopeID: proj.ID, Key: key, Value: value}); err != nil {
			t.Fatal(err)
		}
	}

	router.noAccounts = errors.New("no accounts yet")
	if _, err := engine.ensureSession(ctx, thread, adapter, "mock-fast", dir, "", "", ""); !errors.Is(err, router.noAccounts) || len(adapter.started()) != 0 {
		t.Fatalf("without accounts: %v, %d started", err, len(adapter.started()))
	}
	router.noAccounts = nil

	first, err := engine.ensureSession(ctx, thread, adapter, "mock-fast", dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	reqs := adapter.started()
	if len(reqs) != 1 {
		t.Fatalf("starts = %d, want 1", len(reqs))
	}
	env := reqs[0].Env
	if env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:1/api/pool" || env["ANTHROPIC_AUTH_TOKEN"] != "tok-1" || env["KEEP_ME"] != "1" {
		t.Fatalf("env = %v", env)
	}
	if !slices.Equal(reqs[0].ExtraArgs, []string{"-c", "model_provider=\"nova-account-pool\""}) {
		t.Fatalf("extra args = %v", reqs[0].ExtraArgs)
	}
	if want := adapter.DriverID() + "/" + thread.ID; router.calls[0] != want {
		t.Fatalf("router call = %q, want %q", router.calls[0], want)
	}

	again, err := engine.ensureSession(ctx, thread, adapter, "mock-fast", dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if again != first || len(adapter.started()) != 1 {
		t.Fatal("unchanged routing signature must reuse the live session")
	}

	router.set("direct")
	direct, err := engine.ensureSession(ctx, thread, adapter, "mock-fast", dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	reqs = adapter.started()
	if direct == first || len(reqs) != 2 {
		t.Fatalf("signature change must start a fresh session; starts = %d", len(reqs))
	}
	if reqs[1].Env["ANTHROPIC_BASE_URL"] != "https://user.example" || len(reqs[1].ExtraArgs) != 0 {
		t.Fatalf("direct session env = %v args = %v", reqs[1].Env, reqs[1].ExtraArgs)
	}
}
