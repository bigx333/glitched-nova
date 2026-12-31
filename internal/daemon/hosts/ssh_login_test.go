package hosts_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// signInManager returns a hub whose ssh has answer for every command.
func signInManager(t *testing.T, db *store.Store, answer string) *hosts.Manager {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "answer"), []byte("Welcome {to} box\n"+answer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ssh := filepath.Join(dir, "ssh.sh")
	testscript.Write(t, ssh, fmt.Sprintf("#!/bin/sh\n[ -z \"$1\" ] && exec cat %q\nexport GO_WANT_SSH_HELPER=1 NOVA_TEST_LOCAL_SOCKET=\"$1\" NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %q -test.run=^TestSSHHelperProcess$\n", filepath.Join(dir, "answer"), os.Args[0]))
	mgr, err := hosts.NewManager(hosts.Config{Store: db, LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: hosts.NewSSHTunnelManager(hosts.WithSSHBinary(ssh), hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
		return []string{socket, strconv.Itoa(cfg.RemotePort)}
	}))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

// The hub hands on only a code in the exact form, and only to the novad that
// made it: the same ID, at the end of the tunnel.
func TestSignInChecksWhatCameOverSSH(t *testing.T) {
	const good = "NOVA-ABCD-2345"
	for _, tc := range []struct {
		name, code, id, addr string
		ok                   bool
	}{
		{"the right one", good, "real", "http://127.0.0.1:PORT", true},
		{"one that listens on all addresses", good, "real", "http://[::]:PORT", true},
		{"another ID", good, "other", "http://127.0.0.1:PORT", false},
		{"another port", good, "real", "http://127.0.0.1:1", false},
		{"another address", good, "real", "http://100.64.0.1:PORT", false},
		{"no address", good, "real", "", false},
		{"no code", "", "real", "http://127.0.0.1:PORT", false},
		{"more than a code", good + "x", "real", "http://127.0.0.1:PORT", false},
		{"a second line", good + `\n` + good, "real", "http://127.0.0.1:PORT", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var redeemed atomic.Int32
			novad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/healthz":
					_, _ = fmt.Fprint(w, `{"ready":true,"pid":7,"hostId":"real"}`)
				case "/api/pair/redeem":
					redeemed.Add(1)
					body, _ := io.ReadAll(r.Body)
					http.Error(w, string(body), http.StatusGone)
				}
			}))
			defer novad.Close()
			port := portOf(t, novad.URL)
			mgr := signInManager(t, nil, fmt.Sprintf(`{"code":"%s","hostId":"%s","localAddress":"%s"}`, tc.code, tc.id, strings.ReplaceAll(tc.addr, "PORT", strconv.Itoa(port))))
			host, err := mgr.AddHost(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@box", RemotePort: port}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = mgr.Connect(hosts.MaySignIn(t.Context()), host.ID)
			if err == nil || strings.Contains(err.Error(), "NOVA-") || (redeemed.Load() == 1) != tc.ok || tc.ok && !strings.Contains(err.Error(), "status 410") {
				t.Errorf("Connect = %v, and the code was used %d times", err, redeemed.Load())
			}
		})
	}
}

// While the hub signs in, somebody gives the machine another address. The login
// of the old one isn't saved for it, and neither is its ID.
func TestALoginIsOnlyForTheAddressItCameFrom(t *testing.T) {
	var mgr *hosts.Manager
	var id string
	novad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = fmt.Fprint(w, `{"ready":true,"pid":7,"hostId":"real"}`)
			return
		}
		if _, err := mgr.UpdateHost(r.Context(), protocol.HostUpdateParams{ID: id, SSH: &protocol.HostSSHConfig{Target: "me@other"}}); err != nil {
			t.Error(err)
		}
		_, _ = fmt.Fprint(w, `{"hostId":"real","token":"of the old one"}`)
	}))
	defer novad.Close()
	port := portOf(t, novad.URL)
	db, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mgr = signInManager(t, db, fmt.Sprintf(`{"code":"NOVA-ABCD-2345","hostId":"real","localAddress":"http://127.0.0.1:%d"}`, port))
	host, err := mgr.AddHost(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@box", RemotePort: port}})
	if err != nil {
		t.Fatal(err)
	}
	id = host.ID
	if _, err := mgr.Connect(hosts.MaySignIn(t.Context()), id); err == nil || !strings.Contains(err.Error(), "changed in the meantime") {
		t.Errorf("Connect = %v", err)
	}
	if got, err := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: id}); err != nil || got.HasToken || got.MachineID != "" || got.SSH.Target != "me@other" {
		t.Errorf("the record is %+v, %v", got, err)
	}
}

// Whoever answers can send the token back in place of what a WebSocket expects.
func TestNoErrorHasTheToken(t *testing.T) {
	const token = "a-token-that-nobody-may-see"
	novad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = fmt.Fprint(w, `{"ready":true,"pid":7,"hostId":"real"}`)
		case "/api/pair/redeem":
			_, _ = fmt.Fprintf(w, `{"hostId":"real","token":%q}`, token)
		default:
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", "websocket")
			w.Header().Set("Sec-WebSocket-Accept", token)
			w.WriteHeader(http.StatusSwitchingProtocols)
		}
	}))
	defer novad.Close()
	port := portOf(t, novad.URL)
	mgr := signInManager(t, nil, fmt.Sprintf(`{"code":"NOVA-ABCD-2345","hostId":"real","localAddress":"http://127.0.0.1:%d"}`, port))
	host, err := mgr.AddHost(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@box", RemotePort: port}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.Connect(hosts.MaySignIn(t.Context()), host.ID)
	got, gerr := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: host.ID})
	if err == nil || gerr != nil || !strings.Contains(err.Error(), "isn't one of Nova") || strings.Contains(err.Error()+got.LastError, token) {
		t.Errorf("Connect = %v, and the record is %+v, %v", err, got, gerr)
	}
}
