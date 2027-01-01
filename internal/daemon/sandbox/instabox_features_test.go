package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestInstaBoxFork(t *testing.T) {
	const forkID = "m_yyyyyyyyyyyyyyyyyyyyyyyyyy"
	answer := forkID
	a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name     string
			Metadata map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/v1/machines/"+ibTestID+"/fork" || r.Header.Get("Idempotency-Key") == "" || body.Name != "fork" || body.Metadata[LabelManaged] != "true" {
			t.Errorf("%s %s %+v", r.Method, r.URL, body)
		}
		fmt.Fprintf(w, `{"machineId":%q}`, answer)
	})
	if fork, err := a.Fork(t.Context(), c, ibTestID, "Fork"); err != nil || fork.ID != forkID || fork.State != StateStarting {
		t.Fatal(fork, err)
	}
	answer = ibTestID // Deleting a failed fork must never hit the source.
	if _, err := a.Fork(t.Context(), c, ibTestID, "Fork"); err == nil {
		t.Fatal("took the source for its fork")
	}
	if _, err := a.Create(t.Context(), c, protocol.SandboxCreateParams{SnapshotID: "sn_abc"}); !errors.Is(err, ErrNotSupported) {
		t.Fatal(err)
	}
}

func TestInstaBoxViewer(t *testing.T) {
	for _, surface := range []string{"desktop", "browser", "elsewhere"} {
		t.Run(surface, func(t *testing.T) {
			const path = "/v1/machines/" + ibTestID
			a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch r.URL.Path {
				case path + "/desktop":
					if body["action"] != "start" {
						t.Error(body)
					}
					fmt.Fprint(w, `{"installed":true,"running":true}`)
				case path + "/exec":
					if surface != "browser" || !strings.Contains(fmt.Sprint(body["cmd"]), "chromium") {
						t.Error(body)
					}
					fmt.Fprint(w, `{"exitCode":0}`)
				case path + "/desktop/stream":
					if body["viewOnly"] != false || body["ttlSeconds"] != float64(60) {
						t.Error(body)
					}
					host := "dashboard.instabox.sh"
					if surface == "elsewhere" {
						host += ".invalid"
					}
					fmt.Fprintf(w, `{"url":"https://%s/desktop/%s#token=test","expiresAt":"%s"}`, host, ibTestID, time.Now().Add(time.Minute).UTC().Format(time.RFC3339))
				default:
					t.Error(r.URL)
					w.WriteHeader(404)
				}
			})
			ask, wantLink := surface, true
			if surface == "elsewhere" {
				ask, wantLink = "desktop", false
			}
			if link, err := a.StreamURL(t.Context(), c, ibTestID, ask); (err == nil && link != "") != wantLink {
				t.Fatal(link, err)
			}
		})
	}
	a, c := testInstaBox(t, func(http.ResponseWriter, *http.Request) { t.Error("asked InstaBox") })
	if _, err := a.StreamURL(t.Context(), c, ibTestID, "watch"); err == nil {
		t.Fatal("watch isn't offered")
	}
}

// ibMachine is a machine at a fake InstaBox. It notes each change that is asked for.
type ibMachine struct {
	state string
	fail  map[string]string // error code by action, once
	slow  map[string]string // state in which an action leaves the machine
	asked []string
}

func (m *ibMachine) serve(w http.ResponseWriter, r *http.Request) {
	machine := func() string { return fmt.Sprintf(`{"id":%q,"state":%q}`, ibTestID, m.state) }
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/operations/") {
		fmt.Fprintf(w, `{"id":"op","machineId":%q,"state":"running"}`, ibTestID)
		return
	}
	if r.Method == http.MethodGet {
		fmt.Fprint(w, machine())
		if m.state == "suspending" {
			m.state = "suspended"
		}
		return
	}
	action := path.Base(r.URL.Path)
	m.asked = append(m.asked, action)
	after := map[string]string{"start": "running", "suspend": "suspended", "stop": "stopped"}[action]
	if (action == "stop" || action == "suspend") && m.state != "running" {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":{"code":"invalid_state","message":"The machine is not running."}}`)
		return
	}
	if code := m.fail[action]; code != "" {
		delete(m.fail, action)
		m.state = "stopped"
		fmt.Fprintf(w, `{"id":"op","machineId":%q,"state":"failed","error":{"code":%q}}`, ibTestID, code)
		return
	}
	if state := m.slow[action]; state != "" {
		m.state = state
		fmt.Fprintf(w, `{"id":"op","machineId":%q,"state":"running"}`, ibTestID)
		return
	}
	if after != "" {
		m.state = after
	}
	fmt.Fprintf(w, `{"id":"op","machineId":%q,"state":"succeeded","machine":%s}`, ibTestID, machine())
}

func TestInstaBoxStates(t *testing.T) {
	was := instaBoxPoll
	instaBoxPoll = time.Millisecond
	t.Cleanup(func() { instaBoxPoll = was })
	start := func(a *InstaBoxAdapter, c map[string]string) (protocol.SandboxInstance, error) {
		return a.Start(t.Context(), c, ibTestID)
	}
	stop := func(a *InstaBoxAdapter, c map[string]string) (protocol.SandboxInstance, error) {
		return a.Stop(t.Context(), c, ibTestID)
	}
	fresh := func(a *InstaBoxAdapter, c map[string]string) (protocol.SandboxInstance, error) {
		return a.StartFresh(t.Context(), c, ibTestID, 0)
	}
	lease := func(a *InstaBoxAdapter, c map[string]string) (protocol.SandboxInstance, error) {
		return protocol.SandboxInstance{}, a.KeepAlive(t.Context(), c, ibTestID, 300)
	}
	for _, tt := range []struct {
		name  string
		m     ibMachine
		do    func(*InstaBoxAdapter, map[string]string) (protocol.SandboxInstance, error)
		asked []string
		state string // "" for an error
	}{
		{"a pause keeps the programs", ibMachine{state: "running"}, stop, []string{"suspend"}, StateStopped},
		{"already paused", ibMachine{state: "suspended"}, stop, []string{"suspend"}, StateStopped},
		{"can't pause while it starts", ibMachine{state: "starting"}, stop, []string{"suspend"}, ""},
		{"resume", ibMachine{state: "suspended"}, start, []string{"start"}, StateRunning},
		{"start while it runs", ibMachine{state: "running"}, start, nil, StateRunning},
		{"start while it pauses", ibMachine{state: "suspending"}, start, []string{"start"}, StateRunning},
		{"the memory is lost", ibMachine{state: "suspended", fail: map[string]string{"start": "restore_failed"}}, start, []string{"start", "start"}, StateRunning},
		{"no room", ibMachine{state: "suspended", fail: map[string]string{"start": "capacity_exceeded"}}, start, []string{"start"}, ""},
		{"fresh from a pause", ibMachine{state: "suspended"}, fresh, []string{"start", "stop", "start"}, StateRunning},
		{"fresh while it runs", ibMachine{state: "running"}, fresh, []string{"stop", "start"}, StateRunning},
		{"fresh from a stop", ibMachine{state: "stopped"}, fresh, []string{"start"}, StateRunning},
		{"no lease for a paused one", ibMachine{state: "suspended"}, lease, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, c := testInstaBox(t, tt.m.serve)
			inst, err := tt.do(a, c)
			if (err != nil) != (tt.state == "") || err == nil && inst.State != tt.state || !slices.Equal(tt.m.asked, tt.asked) {
				t.Fatalf("state %q, asked %q, err %v; want %q, %q", inst.State, tt.m.asked, err, tt.state, tt.asked)
			}
		})
	}
}

func TestInstaBoxSlowPause(t *testing.T) {
	m := ibMachine{state: "running", slow: map[string]string{"suspend": "stopping"}}
	a, c := testInstaBox(t, m.serve)
	_, err := a.act(t.Context(), c, ibTestID, "suspend", 0)
	if !errors.Is(err, errInstaBoxPending) || m.state != "stopping" {
		t.Fatal(m.state, err)
	}
	// Another stop meets the one that is under way.
	if inst, err := a.Stop(t.Context(), c, ibTestID); err != nil || inst.State != StateStopping {
		t.Fatal(inst.State, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := a.Start(ctx, c, ibTestID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestInstaBoxLease(t *testing.T) {
	for _, keepsLonger := range []bool{false, true} { // InstaBox's docs leave it open.
		var ends time.Time
		idle := "1800"
		a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				fmt.Fprintf(w, `{"id":%q,"state":"running","autoSuspendAfterSeconds":%s}`, ibTestID, idle)
				return
			}
			if r.URL.Path != "/v1/machines/"+ibTestID+"/activity-leases/nova" {
				t.Error(r.Method, r.URL)
			}
			if r.Method == http.MethodDelete {
				ends = time.Time{}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var body struct{ TTLSeconds int }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if at := time.Now().Add(time.Duration(body.TTLSeconds) * time.Second); !keepsLonger || at.After(ends) {
				ends = at
			}
			fmt.Fprintf(w, `{"id":"nova","machineId":%q,"expiresAt":%q}`, ibTestID, ends.Format(time.RFC3339Nano))
		})
		for _, tt := range []struct {
			asked int
			idle  string
			want  time.Duration
		}{
			{2 * 60 * 60, "1800", time.Hour}, // at work
			{5 * 60, "1800", 30 * time.Second},
			{60 * 60, "1800", 30 * time.Minute},
			{60 * 60, "null", time.Hour},
			{60 * 60, "300", 55 * time.Minute},
		} {
			idle = tt.idle
			err := a.KeepAlive(t.Context(), c, ibTestID, tt.asked)
			if left := time.Until(ends); err != nil || (left-tt.want).Abs() > 10*time.Second && !(keepsLonger && (left-tt.want).Abs() <= time.Minute) {
				t.Errorf("asked for %d s with a pause after %s s: lease of %v, %v; want %v", tt.asked, tt.idle, left, err, tt.want)
			}
		}
	}
}

func TestInstaBoxSaysWhy(t *testing.T) {
	var status int
	var body string
	a, c := testInstaBox(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
	list := func() error { _, err := a.List(t.Context(), c); return err }
	exec := func() error {
		_, err := a.Exec(t.Context(), c, ibTestID, protocol.SandboxExecParams{Command: "true"})
		return err
	}
	for _, tt := range []struct {
		name   string
		do     func() error
		status int
		body   string
		want   string
		hidden string
	}{
		{"a limit", list, 429, `{"error":{"code":"rate_limited","message":"200 new machines an hour is the limit."}}`, "200 new machines an hour", "\x00"},
		{"a scope", list, 403, `{"error":{"code":"missing_scope","message":"Forbidden","requiredScopes":["machines:delete"]}}`, "machines:delete", "\x00"},
		{"the key", list, 403, `{"error":{"code":"forbidden","message":"Key ` + ibTestKey + ` is blocked"}}`, "is blocked", ibTestKey},
		{"a command", exec, 400, `{"error":{"code":"bad_request","message":"can't run TOKEN=hunter2"}}`, "Bad Request", "hunter2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body = tt.status, tt.body
			if err := tt.do(); err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), tt.hidden) {
				t.Fatalf("%v; want %q without %q", err, tt.want, tt.hidden)
			}
		})
	}
}

// Only a clear no may open a sandbox again that is closed for its deletion.
func TestInstaBoxDeleteAnswers(t *testing.T) {
	for _, tt := range []struct {
		name         string
		status       int
		answer       string
		poll         int
		failed, gone bool
	}{
		{"refused", 409, `{"error":{"code":"operation_conflict","message":"m"}}`, 0, true, false},
		{"failed", 200, `{"id":"op","machineId":"` + ibTestID + `","state":"failed","error":{"code":"internal"}}`, 0, true, false},
		{"a server error", 502, `{}`, 0, false, false},
		{"not there", 404, `{"error":{"code":"not_found","message":"m"}}`, 0, true, true},
		{"accepted, then unclear", 200, `{"id":"op","machineId":"` + ibTestID + `","state":"running"}`, 404, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.answer)
					return
				}
				w.WriteHeader(tt.poll)
			})
			err := a.Delete(t.Context(), c, ibTestID)
			if err == nil || DeleteFailed(err) != tt.failed || errors.Is(err, ErrSandboxNotFound) != tt.gone {
				t.Fatalf("%v: failed %v, gone %v", err, DeleteFailed(err), errors.Is(err, ErrSandboxNotFound))
			}
		})
	}
}

// After its longest run a machine rests, and InstaBox says until when.
func TestInstaBoxCooldown(t *testing.T) {
	until := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `{"id":%q,"state":"suspended"}`, ibTestID)
			return
		}
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(409)
		fmt.Fprintf(w, `{"error":{"code":"machine_cooldown","message":"It ran for 480 minutes.","retryAt":%q}}`, until.Format(time.RFC3339))
	})
	refusal := func() *APIError {
		_, err := a.Start(t.Context(), c, ibTestID)
		e, ok := errors.AsType[*APIError](err)
		if !ok {
			t.Fatal(err)
		}
		return e
	}
	e := refusal()
	if text, retry := e.Explain(); !e.RetryAt.Equal(until) || !retry || !strings.Contains(text, "rest until "+protocol.UTCMinute(until)+": It ran for 480 minutes.") {
		t.Fatalf("%v: %q, retry %v", e.RetryAt, text, retry)
	}
	until = time.Now().Add(-time.Minute) // By the hub's clock, which is ahead.
	if wait := time.Until(refusal().RetryAt); wait < 2*time.Second {
		t.Fatalf("asks again after %v", wait)
	}
}

func TestInstaBoxLogin(t *testing.T) {
	orgs := `[{"id":"org_1","name":"Nova"}]`
	a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/orgs" {
			t.Error(r.URL)
		}
		fmt.Fprintf(w, `{"orgs":%s}`, orgs)
	})
	if id, name, err := a.Login(t.Context(), c); err != nil || id != "org_1" || !strings.Contains(name, "Nova") {
		t.Fatal(id, name, err)
	}
	for _, orgs = range []string{`[]`, `[{"id":"org_1"},{"id":"org_2"}]`} {
		if id, _, err := a.Login(t.Context(), c); err == nil {
			t.Fatal("took a workspace from", orgs, id)
		}
	}
}

type loginRecords map[string]string

func (l loginRecords) SandboxLogin(_ context.Context, id string) (account, name string, err error) {
	return l[id], l[id], nil
}
func (l loginRecords) SetSandboxLogin(_ context.Context, id, account, _ string) error {
	l[id] = account
	return nil
}
func (l loginRecords) SandboxesWithoutLogin(context.Context, protocol.SandboxProviderID) ([]string, error) {
	return nil, nil
}

// InstaBox says "not found" about the machines of any other workspace than the key's.
func TestInstaBoxKeyOfAnotherWorkspace(t *testing.T) {
	gone := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("X-API-Key"), "ibk_"), "_")
		switch {
		case r.URL.Path == "/v1/orgs":
			fmt.Fprintf(w, `{"orgs":[{"id":%q,"name":%q}]}`, org, org)
		case r.Method == http.MethodPost:
			fmt.Fprintf(w, `{"machineId":%q}`, ibTestID)
		case org != "ann" || gone:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found","message":"No such machine."}}`)
		default:
			fmt.Fprintf(w, `{"id":%q,"state":"running"}`, ibTestID)
		}
	}))
	defer srv.Close()
	a := NewInstaBoxAdapter()
	a.BaseURL = srv.URL + "/v1"
	store := NewSecretStoreWithOptions(SecretStoreOptions{DataDir: t.TempDir(), DisableKeychain: true, DisableEnv: true})
	reg := NewRegistry(store, a)
	reg.Logins = loginRecords{}
	key := func(k string) {
		t.Helper()
		if _, err := reg.SetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: a.ID(), APIKey: k}); err != nil {
			t.Fatal(err)
		}
	}
	get := func() error { _, err := reg.Get(t.Context(), a.ID(), ibTestID); return err }
	key("ibk_ann_1")
	if _, err := reg.Create(t.Context(), protocol.SandboxCreateParams{ProviderID: a.ID(), Name: "box"}); err != nil {
		t.Fatal(err)
	}
	key("ibk_bob_1")
	if err := get(); !errors.Is(err, ErrOtherLogin) || errors.Is(err, ErrSandboxNotFound) || !strings.Contains(err.Error(), `save an API key of the workspace "ann"`) {
		t.Fatalf("with bob's key: %v", err)
	}
	if err := reg.Delete(t.Context(), a.ID(), ibTestID); !errors.Is(err, ErrOtherLogin) {
		t.Fatalf("bob's delete: %v", err)
	}
	key("ibk_ann_2")
	if err := get(); err != nil {
		t.Fatalf("with a new key of ann: %v", err)
	}
	gone = true
	if err := get(); !errors.Is(err, ErrSandboxNotFound) {
		t.Fatalf("deleted at InstaBox: %v", err)
	}
}

func TestInstaBoxAccount(t *testing.T) {
	for body, want := range map[string]protocol.SandboxAccount{
		`{"allocatedDiskGiB":40,"storedBytes":7,"limits":{"maxStoredGiB":200}}`: {DiskGiB: 40, DiskLimitGiB: 200},
		`{"allocatedDiskGiB":40,"limits":{"maxStoredGiB":0}}`:                   {DiskGiB: 40},
		`{"storedBytes":7,"limits":{"maxStoredGiB":200}}`:                       {}, // from an older server
	} {
		a, c := testInstaBox(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" {
				t.Error(r.Method, r.URL)
			}
			fmt.Fprint(w, body)
		})
		if got, err := a.Account(t.Context(), c); err != nil || got != want {
			t.Errorf("%s: %+v, %v", body, got, err)
		}
	}
}
