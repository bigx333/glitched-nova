package hosts_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// Machines with a novad from before the proof keep working, until it has given one.
func TestMachinesWithAnOldNovadKeepWorking(t *testing.T) {
	for name, sandbox := range map[string]*protocol.HostSandboxMeta{
		"a paired machine": nil,
		"Docker":           {ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "running"},
	} {
		t.Run(name, func(t *testing.T) {
			novad := startTestDaemon(t, "box")
			target, _ := url.Parse(novad.URL())
			proxy := httputil.NewSingleHostReverseProxy(target)
			var old atomic.Bool
			var logins atomic.Int32
			old.Store(true)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					logins.Add(1)
				}
				if r.URL.Path == lifecycle.LoginProofPath && old.Load() {
					http.NotFound(w, r)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			login := novad.Tokens().Full
			var proves atomic.Bool
			mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub",
				SecretLookup: func(string) (string, map[string]string, string, error) { return login, nil, "", nil },
				Logins:       func(string) (string, string, bool, error) { return login, "", proves.Load(), nil },
				LoginProven: func(_, token string) error {
					if token != login {
						t.Error("another login was proven")
					}
					proves.Store(true)
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mgr.Close() })
			host := protocol.HostAddParams{ID: novad.HostID(), Name: "Box", Transport: protocol.HostTransportDirect, HTTPURL: srv.URL, Sandbox: sandbox}
			if sandbox != nil {
				host.Kind = protocol.HostKindSandbox
			}
			if _, err := mgr.AddHost(t.Context(), host); err != nil {
				t.Fatal(err)
			}
			connect := func() error {
				_, _ = mgr.Disconnect(t.Context(), host.ID)
				logins.Store(0)
				_, err := mgr.Connect(t.Context(), host.ID)
				return err
			}
			if err := connect(); err != nil || proves.Load() || logins.Load() == 0 {
				t.Fatalf("an old one: %v, proven %v, %d logins", err, proves.Load(), logins.Load())
			}
			old.Store(false)
			if err := connect(); err != nil || !proves.Load() {
				t.Fatalf("a newer one: %v, proven %v", err, proves.Load())
			}
			old.Store(true)
			wayOut := "remove the machine and pair it again"
			if sandbox != nil {
				wayOut = "Stop the machine and start it again"
			}
			if err := connect(); !errors.Is(err, hosts.ErrNotProven) || !strings.Contains(err.Error(), wayOut) || logins.Load() != 0 {
				t.Errorf("one that says it is old again: %v, %d logins", err, logins.Load())
			}
		})
	}
}

// loginHub is a hub with one machine, whose logins a test can change at any moment.
type loginHub struct {
	*hosts.Manager
	novad *server.Server
	host  protocol.HostAddParams

	mu          sync.Mutex
	saved, next string
	proves      bool
	proven      func() // Called when the hub notes a proof.
	asked       func() // Called once, before the hub reads the logins.
	sent        []string
	conns       context.Context
	end         func()
}

// drop ends the connections.
func (h *loginHub) drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.end()
	h.conns, h.end = context.WithCancel(context.Background())
}

func newLoginHub(t *testing.T) *loginHub {
	h := &loginHub{novad: startTestDaemon(t, "box")}
	ssh := fakeSSH(t)
	h.saved = h.novad.Tokens().Full
	h.conns, h.end = context.WithCancel(context.Background())
	var err error
	h.Manager, err = hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: ssh,
		Logins: func(string) (string, string, bool, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if first := h.asked; first != nil {
				h.asked = nil
				first()
			}
			return h.saved, h.next, h.proves, nil
		},
		LoginProven: func(string, string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.proven != nil {
				h.proven()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.host = protocol.HostAddParams{ID: h.novad.HostID(), Name: "Box", Transport: protocol.HostTransportDirect}
	return h
}

// at is an address of novad. front sees each request first, and reports whether it
// answered that.
func (h *loginHub) at(t *testing.T, front func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
	target, _ := url.Parse(h.novad.URL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if login := r.Header.Get("Authorization"); login != "" {
			h.mu.Lock()
			h.sent = append(h.sent, strings.TrimPrefix(login, "Bearer "))
			h.mu.Unlock()
		}
		if front == nil || !front(w, r) {
			h.mu.Lock()
			conns := h.conns
			h.mu.Unlock()
			proxy.ServeHTTP(w, r.WithContext(conns))
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(h.drop)
	return srv
}

func (h *loginHub) logins() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sent)
}

func (h *loginHub) add(t *testing.T) {
	t.Helper()
	if _, err := h.AddHost(t.Context(), h.host); err != nil {
		t.Fatal(err)
	}
}

func socketOf(srv *httptest.Server) string { return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws" }

// The hub sends the login that was proven, whatever is saved by then.
func TestOnlyTheProvenLoginIsSent(t *testing.T) {
	for _, use := range []string{"connect", "redial", "test"} {
		t.Run(use, func(t *testing.T) {
			h := newLoginHub(t)
			real := h.saved
			srv := h.at(t, nil)
			h.host.HTTPURL = srv.URL
			h.add(t)
			if use == "redial" {
				if _, err := h.Connect(t.Context(), h.host.ID); err != nil {
					t.Fatal(err)
				}
			}
			h.mu.Lock()
			h.sent = nil
			// Novad has the pending one, and another is saved right after the proof.
			h.saved, h.next = "made-up-old-login", real
			h.proven = func() { h.saved, h.next = "made-up-newer-login", "" }
			h.mu.Unlock()
			switch use {
			case "connect":
				if _, err := h.Connect(t.Context(), h.host.ID); err != nil {
					t.Error(err)
				}
			case "test":
				if res, err := h.TestHost(t.Context(), protocol.HostTestParams{ID: h.host.ID}); err != nil || !res.OK {
					t.Errorf("%+v, %v", res, err)
				}
			default:
				h.drop()
				for end := time.Now().Add(20 * time.Second); len(h.logins()) == 0; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("no redial")
					}
				}
			}
			sent := h.logins()
			if len(sent) == 0 || slices.ContainsFunc(sent, func(login string) bool { return login != real }) {
				t.Errorf("%d logins, or another one than was proven", len(sent))
			}
		})
	}
}

// Each address that gets the login has to prove that it knows it, and only that one.
func TestEveryAddressProvesTheLogin(t *testing.T) {
	health := func(id string) []byte {
		raw, _ := json.Marshal(protocol.HealthStatus{Ready: true, HostID: id})
		return raw
	}
	for _, where := range []string{"another WebSocket address", "another path after a redirect"} {
		t.Run(where, func(t *testing.T) {
			h := newLoginHub(t)
			var asked atomic.Int32
			other := h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
				if where != "another WebSocket address" {
					if path, isReal := strings.CutPrefix(r.URL.Path, "/real"); isReal {
						r.URL.Path = path
						return false
					}
					if r.URL.Path == "/healthz" {
						asked.Add(1)
						http.Redirect(w, r, "/real/healthz", http.StatusTemporaryRedirect)
						return true
					}
				}
				asked.Add(1)
				if r.URL.Path == "/healthz" {
					_, _ = w.Write(health(h.novad.HostID()))
				} else {
					_, _ = w.Write([]byte("{}"))
				}
				return true
			})
			h.host.HTTPURL = other.URL
			if where == "another WebSocket address" {
				h.host.HTTPURL, h.host.WSURL = h.at(t, nil).URL, socketOf(other)
			}
			h.proven = func() { t.Error("noted a proof, but not all addresses gave one") }
			h.add(t)
			if _, err := h.Connect(t.Context(), h.host.ID); err == nil {
				t.Error("connected")
			}
			if res, err := h.TestHost(t.Context(), protocol.HostTestParams{ID: h.host.ID}); err == nil && res.OK {
				t.Error("the test passed")
			}
			if n := len(h.logins()); n != 0 || asked.Load() == 0 {
				t.Errorf("%d logins, asked %d times", n, asked.Load())
			}
		})
	}

	t.Run("a typed login, and only one address says it is old", func(t *testing.T) {
		for _, oldSocket := range []bool{true, false} {
			h := newLoginHub(t)
			tooOld := h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == lifecycle.LoginProofPath {
					http.NotFound(w, r)
				}
				return r.URL.Path == lifecycle.LoginProofPath
			})
			web, socket := h.at(t, nil), tooOld
			if !oldSocket {
				web, socket = tooOld, web
			}
			res, err := h.TestHost(t.Context(), protocol.HostTestParams{HTTPURL: web.URL, WSURL: socketOf(socket), Token: h.novad.Tokens().Full, Transport: protocol.HostTransportDirect})
			if err == nil && res.OK || len(h.logins()) != 0 {
				t.Errorf("old socket %v: %+v, %v, %d logins", oldSocket, res, err, len(h.logins()))
			}
		}
	})

	t.Run("the WebSocket address changes hands before a redial", func(t *testing.T) {
		h := newLoginHub(t)
		var gone atomic.Bool
		var asked atomic.Int32
		socket := h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
			if !gone.Load() {
				return false
			}
			if r.URL.Path == "/healthz" {
				_, _ = w.Write(health(h.novad.HostID()))
			} else {
				asked.Add(1)
				_, _ = w.Write([]byte("{}"))
			}
			return true
		})
		h.host.HTTPURL, h.host.WSURL = h.at(t, nil).URL, socketOf(socket)
		h.add(t)
		if _, err := h.Connect(t.Context(), h.host.ID); err != nil {
			t.Fatal(err)
		}
		gone.Store(true)
		h.mu.Lock()
		h.sent = nil
		h.mu.Unlock()
		h.drop()
		for end := time.Now().Add(20 * time.Second); asked.Load() < 2; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("no redial")
			}
		}
		if n := len(h.logins()); n != 0 {
			t.Errorf("%d logins", n)
		}
	})
}

// While one dial waits for the answer of a novad that says it is old, another one
// gets a proof. Then the first may not send a login any more.
func TestAProofMeanwhileEndsTheOldWay(t *testing.T) {
	h := newLoginHub(t)
	h.host.HTTPURL = h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != lifecycle.LoginProofPath {
			return false
		}
		h.mu.Lock()
		h.proves = true
		h.mu.Unlock()
		http.NotFound(w, r)
		return true
	}).URL
	h.add(t)
	if _, err := h.Connect(t.Context(), h.host.ID); !errors.Is(err, hosts.ErrNotProven) || len(h.logins()) != 0 {
		t.Errorf("%v, %d logins", err, len(h.logins()))
	}
}

// While a dial waits for the answer of an old novad, the user gives the machine another
// login, for another address. The old address gets neither that nor a pending one.
func TestANewLoginDoesNotGoToTheOldAddress(t *testing.T) {
	for _, which := range []string{"saved", "next"} {
		h := newLoginHub(t)
		h.host.HTTPURL = h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != lifecycle.LoginProofPath {
				return false
			}
			h.mu.Lock()
			if which == "saved" {
				h.saved = "made-up-login-elsewhere"
			} else {
				h.next = "made-up-login-elsewhere"
			}
			h.mu.Unlock()
			http.NotFound(w, r)
			return true
		}).URL
		h.add(t)
		if _, err := h.Connect(t.Context(), h.host.ID); !errors.Is(err, hosts.ErrHostChanged) || len(h.logins()) != 0 {
			t.Errorf("%s: %v, %d logins", which, err, len(h.logins()))
		}
	}
}

// The user changes address and login after a dial has read the address, but before it
// reads the login. So it has the new login from the start.
func TestALoginGoesOnlyWithItsAddress(t *testing.T) {
	old := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == lifecycle.LoginProofPath {
			http.NotFound(w, r)
		}
		return r.URL.Path == lifecycle.LoginProofPath
	}
	t.Run("another address", func(t *testing.T) {
		h := newLoginHub(t)
		h.host.HTTPURL = h.at(t, old).URL
		h.add(t)
		for use, dial := range map[string]func() error{
			"connect": func() error { _, err := h.Connect(t.Context(), h.host.ID); return err },
			"check":   func() error { return h.CheckLogin(t.Context(), h.host.ID) },
			"test": func() error {
				_, err := h.TestHost(t.Context(), protocol.HostTestParams{ID: h.host.ID})
				return err
			},
		} {
			if _, err := h.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: h.host.ID, HTTPURL: &h.host.HTTPURL}); err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			h.asked = func() {
				elsewhere := "http://elsewhere.invalid"
				if _, err := h.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: h.host.ID, HTTPURL: &elsewhere}); err != nil {
					t.Error(err)
				}
				h.saved = "made-up-login-elsewhere"
			}
			h.mu.Unlock()
			if err := dial(); !errors.Is(err, hosts.ErrHostChanged) || len(h.logins()) != 0 {
				t.Errorf("%s: %v, %d logins", use, err, len(h.logins()))
			}
		}
	})
	t.Run("the tunnel to the old one is still open", func(t *testing.T) {
		h := newLoginHub(t)
		h.host.Transport = protocol.HostTransportSSH
		h.host.SSH = &protocol.HostSSHConfig{Target: "me@box.test", RemotePort: portOf(t, h.at(t, old).URL)}
		h.add(t)
		peer, err := h.PeerClient(t.Context(), h.host.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: h.host.ID, SSH: &protocol.HostSSHConfig{Target: "me@elsewhere.test"}}); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.saved, h.sent = "made-up-login-elsewhere", nil
		h.mu.Unlock()
		if _, _, err := peer.DownloadAttachment(t.Context(), "made-up"); !errors.Is(err, hosts.ErrHostChanged) || len(h.logins()) != 0 {
			t.Errorf("a file: %v, %d logins", err, len(h.logins()))
		}
	})
}

// The hub doesn't know yet who the machine is, and learns that from no impostor.
func TestAFailedProofTeachesNoIdentity(t *testing.T) {
	h := newLoginHub(t)
	var who atomic.Value // Nobody answers while the machine is added.
	who.Store("nobody")
	h.host.ID = ""
	h.host.HTTPURL = h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
		if who.Load() == "novad" {
			return false
		}
		if who.Load() == "nobody" {
			http.Error(w, "nobody", http.StatusBadGateway)
		} else if r.URL.Path == "/healthz" {
			_, _ = w.Write([]byte(`{"ready":true,"hostId":"impostor"}`))
		} else {
			_, _ = w.Write([]byte("{}"))
		}
		return true
	}).URL
	box, err := h.AddHost(t.Context(), h.host)
	if err != nil {
		t.Fatal(err)
	}
	if box.ID == h.novad.HostID() || box.ID == "impostor" {
		t.Fatalf("the machine was added as %s", box.ID)
	}
	who.Store("impostor")
	if _, err := h.Connect(t.Context(), box.ID); err == nil {
		t.Fatal("connected to an impostor")
	}
	who.Store("novad")
	if _, err := h.Connect(t.Context(), box.ID); err != nil {
		t.Errorf("the real one: %v", err)
	}
}

// Files go over connections of their own, which can end at another program while the
// one for calls is still at novad.
func TestFilesNeedAProofToo(t *testing.T) {
	h := newLoginHub(t)
	var who atomic.Value
	who.Store("novad")
	h.host.HTTPURL = h.at(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch isFile := strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != lifecycle.LoginProofPath; {
		case who.Load() == "a redirect" && isFile:
			http.Redirect(w, r, "/elsewhere"+r.URL.Path, http.StatusTemporaryRedirect)
		case who.Load() != "another program":
			return false
		case r.URL.Path == "/healthz":
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: h.novad.HostID()})
		default:
			_, _ = w.Write([]byte("{}"))
		}
		return true
	}).URL
	h.add(t)
	peer, err := h.PeerClient(t.Context(), h.host.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		who    string
		logins int
	}{{"novad", 1}, {"another program", 0}, {"a redirect", 1}} {
		for what, get := range map[string]func() error{
			"attachment": func() error { _, _, err := peer.DownloadAttachment(t.Context(), "made-up"); return err },
			"artifact": func() error {
				_, _, err := peer.DownloadArtifact(t.Context(), "made-up", strings.Repeat("a", 64))
				return err
			},
			"shown artifact": func() error {
				rec := httptest.NewRecorder()
				err := peer.ProxyArtifactHTTP(t.Context(), rec, httptest.NewRequest(http.MethodGet, "/", nil), "made-up", strings.Repeat("a", 64))
				if err == nil && rec.Code != http.StatusOK {
					err = &client.HubHTTPError{StatusCode: rec.Code}
				}
				return err
			},
			"visual": func() error { _, _, err := peer.VisualDownload(t.Context(), "made-up", 0); return err },
			"upload": func() error {
				_, err := peer.UploadAttachment(t.Context(), "made-up", "a.txt", "text/plain", strings.NewReader("a"))
				return err
			},
		} {
			who.Store(tc.who)
			h.mu.Lock()
			h.sent = nil
			h.mu.Unlock()
			err := get()
			if answer, answered := errors.AsType[*client.HubHTTPError](err); tc.who == "novad" && what != "upload" && (!answered || answer.StatusCode != http.StatusNotFound) {
				t.Errorf("%s from novad: %v", what, err)
			} else if tc.who != "novad" && err == nil {
				t.Errorf("%s from %s: no error", what, tc.who)
			}
			if n := len(h.logins()); n != tc.logins {
				t.Errorf("%s from %s: %d logins, want %d", what, tc.who, n, tc.logins)
			}
		}
	}
	if peer.State() != client.StateConnected {
		t.Error("the connection for calls ended, so this shows nothing")
	}
}

// Without a login, novad can't be used, however well it answers.
func TestNoLoginIsNoLoginThatNovadTakes(t *testing.T) {
	h := newLoginHub(t)
	h.host.HTTPURL = h.at(t, nil).URL
	h.add(t)
	if err := h.CheckLogin(t.Context(), h.host.ID); err != nil {
		t.Errorf("with its login: %v", err)
	}
	h.mu.Lock()
	h.saved = ""
	h.mu.Unlock()
	if err := h.CheckLogin(t.Context(), h.host.ID); !errors.Is(err, hosts.ErrTokenRefused) {
		t.Errorf("without one: %v", err)
	}
}
