package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func (h *tokenHub) proves() bool {
	h.t.Helper()
	raw, err := os.ReadFile(h.path)
	var all map[string]struct{ Proves bool }
	if err == nil {
		err = json.Unmarshal(raw, &all)
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return all[h.hostID].Proves
}

// While the hub is connected, another program takes the address and says what novad
// says of itself. The hub dials again by itself, and that must send no login.
func TestARedialSendsNoLoginToWhoeverSaysNovadsID(t *testing.T) {
	for _, does := range []string{"claims to be old", "repeats an earlier answer", "knows no login", "fails", "is behind a proxy that finds nothing"} {
		t.Run(does, func(t *testing.T) {
			h := newTokenHub(t)
			var earlier atomic.Pointer[[]byte]
			behind := *h.box.handler.Load()
			record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				behind.ServeHTTP(rec, r)
				body := bytes.Clone(rec.Body.Bytes())
				earlier.Store(&body)
				w.WriteHeader(rec.Code)
				_, _ = w.Write(body)
			})
			h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == lifecycle.LoginProofPath && h.box.other.Load() == nil {
					record(w, r)
					return
				}
				behind.ServeHTTP(w, r)
			}))
			if err := h.reconnect(); err != nil {
				t.Fatal(err)
			}
			if !h.proves() {
				t.Fatal("the hub doesn't know that this novad can prove its login")
			}
			resp, err := http.Get(h.box.proxy.URL + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			health, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			var asked, logins atomic.Int32
			other := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("X-Nova-Token") != "" || r.URL.Path == "/ws" {
					logins.Add(1)
				}
				if r.URL.Path == "/healthz" {
					_, _ = w.Write(health)
					return
				}
				asked.Add(1)
				switch does {
				case "claims to be old":
					http.NotFound(w, r)
				case "repeats an earlier answer":
					_, _ = w.Write(*earlier.Load())
				case "knows no login":
					_, _ = w.Write([]byte("{}"))
				case "fails":
					w.WriteHeader(http.StatusBadGateway)
				default:
					http.Error(w, "no such sandbox", http.StatusNotFound)
				}
			})
			h.box.other.Store(&other)
			before, saved := h.box.bootstraps(), h.saved()
			h.box.proxy.CloseClientConnections()
			h.box.stop() // Its connection ends.
			waitUntil(t, "two redials", func() bool { return asked.Load() >= 2 })
			if res, err := h.cli.HostTest(t.Context(), protocol.HostTestParams{ID: h.hostID}); err == nil && res.OK {
				t.Error("the test of the connection didn't fail")
			}
			if does == "claims to be old" || does == "repeats an earlier answer" {
				waitUntil(t, "what to do", func() bool {
					row := (&deadBox{tokenHub: h}).row()
					return strings.Contains(row.LastError, "sent it no login. Stop the machine and start it again")
				})
			}
			if n := logins.Load(); n != 0 || h.box.bootstraps() != before || h.saved() != saved || !h.proves() {
				t.Errorf("%d logins, set up %d times, or what is saved changed", n, h.box.bootstraps()-before)
			}
			// The way out.
			h.box.other.Store(nil)
			h.sleep()
			if err := h.start(); err != nil || !h.proves() {
				t.Errorf("after a stop: %v", err)
			}
		})
	}
}

// A novad from before the proof is used as before, and nothing is noted of it. Once
// it has given a proof, it can't go back.
func TestAnOldNovadKeepsWorking(t *testing.T) {
	h := newTokenHub(t)
	h.box.old.Store(true)
	for range 2 {
		if err := h.reconnect(); err != nil || h.proves() {
			t.Fatalf("an old one: %v, or it counts as one that proves its login", err)
		}
	}
	h.box.old.Store(false)
	if err := h.reconnect(); err != nil || !h.proves() {
		t.Fatalf("a newer one: %v, or nobody noted its proof", err)
	}
	h.box.old.Store(true)
	if err := h.reconnect(); err == nil || !h.proves() {
		t.Fatalf("one that says it is old again: %v", err)
	}
}

// cutOff ends the hub's connection. It also connects by itself, so nothing answers
// it until the test serves what this returns.
func (h *tokenHub) cutOff() http.Handler {
	h.t.Helper()
	behind := *h.box.handler.Load()
	h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	h.disconnect()
	return behind
}

// The hub asks about both tokens, and sends only the one that novad has.
func TestAPendingTokenIsNotSentAround(t *testing.T) {
	const next = "made-up-next-token"
	for has, want := range map[string]savedToken{
		"the old one": {Next: next},
		"the new one": {Token: next, Renewed: true},
		"another one": {Next: next},
	} {
		t.Run(has, func(t *testing.T) {
			h := newTokenHub(t)
			behind := h.cutOff()
			if want.Token == "" {
				want.Token = h.old
			}
			h.save(savedToken{Token: h.old, Next: next})
			token := map[string]string{"the old one": h.old, "the new one": next, "another one": "made-up-other-token"}[has]
			h.box.setToken(token)
			var others atomic.Int32
			h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if login := r.Header.Get("Authorization"); login != "" && login != "Bearer "+token {
					others.Add(1)
				}
				behind.ServeHTTP(w, r)
			}))
			_, err := h.cli.HostConnect(t.Context(), h.hostID)
			if (err != nil) != (has == "another one") || h.saved() != want || others.Load() != 0 {
				t.Errorf("%v, %d other logins, or the wrong tokens are saved", err, others.Load())
			}
		})
	}
}

// The hub asks an old novad which of two tokens it takes. Nothing comes between the
// permission for that and the login, so no proof can either.
func TestAnOldNovadGetsNoLoginAfterAProof(t *testing.T) {
	h := newTokenHub(t)
	behind := h.cutOff()
	h.box.old.Store(true)
	h.save(savedToken{Token: h.old, Next: "made-up-next-token"})
	proven, _ := json.Marshal(map[string]any{h.hostID: map[string]any{"token": h.old, "next": "made-up-next-token", "proves": true}})
	var asked, logins, late atomic.Int32
	h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == lifecycle.LoginProofPath && logins.Load() == 0 && asked.Add(1) > 1 {
			h.write(proven) // Another connection had a proof.
		} else if r.Header.Get("Authorization") != "" {
			logins.Add(1)
			if asked.Load() > 1 {
				late.Add(1)
			}
		}
		behind.ServeHTTP(w, r)
	}))
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil || asked.Load() != 1 || late.Load() != 0 {
		t.Errorf("%v, asked %d times, %d logins after a proof", err, asked.Load(), late.Load())
	}
}

// The same while the hub asks an old novad which of two tokens it takes: after it has
// refused the first one, another login is saved.
func TestAnOldNovadGetsNoLoginThatIsSavedLater(t *testing.T) {
	h := newTokenHub(t)
	behind := h.cutOff()
	h.box.old.Store(true)
	const next, newer = "made-up-next-token", "made-up-newer-token"
	h.box.setToken(next)
	h.save(savedToken{Token: h.old, Next: next})
	var logins, others atomic.Int32
	h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if login := r.Header.Get("Authorization"); login != "" {
			logins.Add(1)
			if login != "Bearer "+h.old {
				others.Add(1)
			}
			h.save(savedToken{Token: newer, Next: newer})
		}
		behind.ServeHTTP(w, r)
	}))
	_, err := h.cli.HostConnect(t.Context(), h.hostID)
	if err == nil || logins.Load() != 1 || others.Load() != 0 || h.saved() != (savedToken{Token: newer, Next: newer}) {
		t.Errorf("%v, %d logins, %d of them later ones, or the wrong ones are saved", err, logins.Load(), others.Load())
	}
}

// The user changes only the address, while an old novad's answer about the first of two
// tokens is on its way. Whatever that says, no other login goes to the old address.
func TestAnOldNovadGetsNoLoginAfterAMove(t *testing.T) {
	const next = "made-up-next-token"
	for name, has := range map[string]string{"it refuses the first one": next, "it takes the first one": "", "it takes the second one": next} {
		t.Run(name, func(t *testing.T) {
			h := newTokenHub(t)
			behind := h.cutOff()
			h.box.old.Store(true)
			if has != "" {
				h.box.setToken(has)
			}
			before := savedToken{Token: h.old, Next: next}
			h.save(before)
			moveAt := int32(1)
			if name == "it takes the second one" {
				moveAt = 2
			}
			var logins atomic.Int32
			h.box.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" && logins.Add(1) == moveAt {
					elsewhere := "http://elsewhere.invalid"
					if _, err := h.cli.HostUpdate(r.Context(), protocol.HostUpdateParams{ID: h.hostID, HTTPURL: &elsewhere}); err != nil {
						t.Error(err)
					}
				}
				behind.ServeHTTP(w, r)
			}))
			if _, err := h.cli.HostConnect(t.Context(), h.hostID); err == nil || logins.Load() != moveAt || h.saved() != before {
				t.Errorf("%v, %d logins, want %d, or other ones are saved", err, logins.Load(), moveAt)
			}
		})
	}
}

// The hub has lost a sandbox's login, but novad there is well. A start sets it up again.
func TestAStartRepairsALostLogin(t *testing.T) {
	h := newTokenHub(t)
	h.resumeOutside()
	h.write([]byte("{}"))
	if err := h.start(); err != nil {
		t.Fatal(err)
	}
	if err := h.reconnect(); err != nil || h.saved().Token == "" || !h.proves() {
		t.Errorf("after the start: %v", err)
	}
}

// Nobody learns whether a login was revoked or never existed.
func TestARevokedLoginGivesNoProof(t *testing.T) {
	srv := startGitEnvServer(t, server.Config{DataDir: t.TempDir(), RemoteToken: "made-up-remote"})
	ask := func(login string) string {
		body, _ := json.Marshal(map[string]any{"login": lifecycle.LoginID(lifecycle.HashToken(login)), "nonce": make([]byte, 32)})
		resp, err := http.Post(srv.URL()+lifecycle.LoginProofPath, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.Status + string(raw)
	}
	rec, err := srv.Store().CreateRemoteToken(t.Context(), "laptop", "made-up-login", protocol.ScopeFull)
	if err != nil {
		t.Fatal(err)
	}
	unknown := ask("made-up-unknown")
	if got := ask("made-up-login"); !strings.Contains(got, "proof") {
		t.Errorf("a paired one: %s", got)
	}
	if err := srv.Store().RevokeRemoteToken(t.Context(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := ask("made-up-login"); got != unknown || strings.Contains(got, "proof") {
		t.Errorf("a revoked one: %s, an unknown one: %s", got, unknown)
	}
	for name, login := range map[string]string{"full": srv.Tokens().Full, "agent": srv.Tokens().Agent, "remote": "made-up-remote"} {
		if got := ask(login); !strings.Contains(got, "proof") {
			t.Errorf("the %s one: %s", name, got)
		}
	}
}
