package hosts_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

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
					http.Error(w, "enough", http.StatusGone)
				}
			}))
			defer novad.Close()
			port := portOf(t, novad.URL)
			dir := t.TempDir()
			answer := fmt.Sprintf(`{"code":"%s","hostId":"%s","localAddress":"%s"}`, tc.code, tc.id, strings.ReplaceAll(tc.addr, "PORT", strconv.Itoa(port)))
			if err := os.WriteFile(filepath.Join(dir, "answer"), []byte("Welcome {to} box\n"+answer+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			ssh := filepath.Join(dir, "ssh.sh")
			testscript.Write(t, ssh, fmt.Sprintf("#!/bin/sh\n[ -z \"$1\" ] && exec cat %q\nexport GO_WANT_SSH_HELPER=1 NOVA_TEST_LOCAL_SOCKET=\"$1\" NOVA_TEST_REMOTE_PORT=\"$2\"\nexec %q -test.run=^TestSSHHelperProcess$\n", filepath.Join(dir, "answer"), os.Args[0]))
			mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub", SSHTunnels: hosts.NewSSHTunnelManager(hosts.WithSSHBinary(ssh), hosts.WithSSHArgsBuilder(func(socket string, cfg protocol.HostSSHConfig) []string {
				return []string{socket, strconv.Itoa(cfg.RemotePort)}
			}))})
			if err != nil {
				t.Fatal(err)
			}
			defer mgr.Close()
			host, err := mgr.AddHost(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@box", RemotePort: port}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = mgr.Connect(hosts.MaySignIn(t.Context()), host.ID)
			if err == nil || strings.Contains(err.Error(), "NOVA-") || (redeemed.Load() == 1) != tc.ok {
				t.Errorf("Connect = %v, and the code was used %d times", err, redeemed.Load())
			}
		})
	}
}
