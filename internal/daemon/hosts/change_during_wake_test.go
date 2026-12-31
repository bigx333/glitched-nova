package hosts_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"

	"github.com/egoist/mygo/plugins/sqlite"
)

type savedSecret struct {
	token   string
	headers map[string]string
	header  string
}

// secretBook is the hub's saved tokens. saving runs once, before the next save.
type secretBook struct {
	saved  map[string]savedSecret
	saving func()
	fail   error
	kept   bool // a token was saved again before the undo
}

func (b *secretBook) save(id string, s savedSecret) error {
	if run := b.saving; run != nil {
		b.saving = nil
		run()
	}
	if b.fail != nil {
		return b.fail
	}
	b.saved[id] = s
	return nil
}

func (b *secretBook) config() hosts.Config {
	return hosts.Config{
		LocalHostID: "hub", LocalHostName: "Hub",
		SecretLookup: func(id string) (string, map[string]string, string, error) {
			s, ok := b.saved[id]
			if !ok {
				return "", nil, "", os.ErrNotExist
			}
			return s.token, s.headers, s.header, nil
		},
		SecretSave: func(id, token string, headers map[string]string, header string) error {
			return b.save(id, savedSecret{token, headers, header})
		},
		Logins:      func(string) (string, string, bool, error) { return "", "", false, nil },
		LoginProven: func(string, string) error { return nil },
		SecretSaveToken: func(id, token string) (func() (bool, error), error) {
			old, had := b.saved[id]
			s := old
			s.token = token
			return func() (bool, error) {
				if b.kept {
					return false, nil
				}
				if had {
					b.saved[id] = old
				} else {
					delete(b.saved, id)
				}
				return true, nil
			}, b.save(id, s)
		},
		SecretDelete: func(id string) error { delete(b.saved, id); return nil },
	}
}

// storedAndInMemory runs test with a manager that has a store and one without.
func storedAndInMemory(t *testing.T, test func(t *testing.T, mgr *hosts.Manager, book *secretBook, db *store.Store)) {
	for name, stored := range map[string]bool{"stored": true, "in memory": false} {
		t.Run(name, func(t *testing.T) {
			book := &secretBook{saved: map[string]savedSecret{}}
			cfg := book.config()
			var err error
			if stored {
				if cfg.Store, err = store.Open(t.Context(), store.Options{DataDir: hosts.DataDirForTest(t)}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = cfg.Store.Close() })
			}
			mgr, err := hosts.NewManager(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mgr.Close() })
			test(t, mgr, book, cfg.Store)
		})
	}
}

func addHost(t *testing.T, mgr *hosts.Manager, p protocol.HostAddParams) {
	t.Helper()
	p.ID, p.Name = "box", "Box"
	if _, err := mgr.AddHost(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

// An update of a machine is one step: another one waits, even while the token is
// being saved, and is then checked against what the first one wrote.
func TestUpdateHostIsOneStep(t *testing.T) {
	storedAndInMemory(t, func(t *testing.T, mgr *hosts.Manager, book *secretBook, _ *store.Store) {
		addHost(t, mgr, protocol.HostAddParams{HTTPURL: "https://box.test", Token: "old", ExtraHeaders: map[string]string{"X-Route": "old"}})
		no, yes, plain, token := false, true, "ws://box.test/ws", "new"
		if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", TLSRequired: &no}); err != nil {
			t.Fatal(err)
		}
		other := make(chan error, 1)
		book.saving = func() {
			go func() {
				_, err := mgr.UpdateHost(context.Background(), protocol.HostUpdateParams{ID: "box", WSURL: &plain})
				other <- err
			}()
			select {
			case err := <-other:
				t.Errorf("another update got in between: %v", err)
				other <- err
			case <-time.After(200 * time.Millisecond):
			}
		}
		h, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Token: &token, TLSRequired: &yes, ExtraHeaders: map[string]string{"X-Route": "new"}})
		if err != nil || !h.TLSRequired {
			t.Fatalf("the update: %v, TLS %t", err, h.TLSRequired)
		}
		if err := <-other; !errors.Is(err, hosts.ErrTLSDowngrade) {
			t.Errorf("the other update was not checked against the first: %v", err)
		}
		if s := book.saved["box"]; s.token != "new" || h.ExtraHeaders["X-Route"] != "new" {
			t.Errorf("saved %+v", s)
		}
	})
}

// An update that is refused, or can't be saved, changes neither record nor token.
func TestUpdateHostChangesAllOrNothing(t *testing.T) {
	storedAndInMemory(t, func(t *testing.T, mgr *hosts.Manager, book *secretBook, db *store.Store) {
		addHost(t, mgr, protocol.HostAddParams{HTTPURL: "http://box.test", Token: "old", ExtraHeaders: map[string]string{"X-Route": "old"}})
		if _, err := mgr.AddHost(t.Context(), protocol.HostAddParams{ID: "bare", Name: "Bare", HTTPURL: "http://bare.test"}); err != nil {
			t.Fatal(err)
		}
		name, token, yes := "New", "new", true
		check := func(what string, p protocol.HostUpdateParams) {
			t.Helper()
			p.ID, p.Token, p.Name, p.ExtraHeaders = "box", &token, &name, map[string]string{"X-Route": "new"}
			if _, err := mgr.UpdateHost(t.Context(), p); err == nil {
				t.Errorf("%s: no error", what)
			}
			h, err := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: "box"})
			if err != nil {
				t.Fatal(err)
			}
			if s := book.saved["box"]; h.Name != "Box" || h.ExtraHeaders["X-Route"] != "old" || s.token != "old" || s.headers["X-Route"] != "old" {
				t.Errorf("%s: record %s %v, saved %+v", what, h.Name, h.ExtraHeaders, s)
			}
		}
		check("refused", protocol.HostUpdateParams{TLSRequired: &yes})
		book.fail = errors.New("disk full")
		check("token not saved", protocol.HostUpdateParams{})
		book.fail = nil
		if db != nil {
			failUpdates(t, db)
			check("record not saved", protocol.HostUpdateParams{})
			if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "bare", Token: &token}); err == nil || len(book.saved) != 1 {
				t.Errorf("without a token before: %v, saved %v", err, book.saved)
			}
		}
	})
}

// If a token was saved again before the undo, it stays in memory as in the file,
// even if it is the same. It is used if the file can't be read.
func TestUndoLeavesALaterTokenInMemory(t *testing.T) {
	novad := startTestDaemon(t, "box")
	db, err := store.Open(t.Context(), store.Options{DataDir: hosts.DataDirForTest(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	book := &secretBook{saved: map[string]savedSecret{}, kept: true}
	cfg := book.config()
	cfg.Store = db
	cfg.SecretLookup = func(string) (string, map[string]string, string, error) { return "", nil, "", errors.New("unreadable") }
	mgr, err := hosts.NewManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	addHost(t, mgr, protocol.HostAddParams{HTTPURL: novad.URL(), Token: "old",
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "running"}})
	failUpdates(t, db)
	token := novad.Tokens().Full
	if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Token: &token}); err == nil {
		t.Fatal("the record was written")
	}
	if err := db.WithWriteLock(t.Context(), func(w *sqlite.DB) error {
		_, err := w.Transaction(t.Context(), []sqlite.Statement{{SQL: `DROP TRIGGER full`}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Connect(t.Context(), "box"); err != nil {
		t.Errorf("the later token is gone from memory: %v", err)
	}
}

func failUpdates(t *testing.T, db *store.Store) {
	t.Helper()
	if err := db.WithWriteLock(t.Context(), func(w *sqlite.DB) error {
		_, err := w.Transaction(t.Context(), []sqlite.Statement{{SQL: `CREATE TRIGGER full BEFORE UPDATE ON hosts BEGIN SELECT RAISE(ABORT, 'disk full'); END`}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The headers saved with a sandbox's token are its provider's and win over those
// in the record, so a new token must not bring old ones there. (With the sandbox's ID, the hub
// would manage the token.)
func TestNewTokenKeepsTheProvidersHeaders(t *testing.T) {
	storedAndInMemory(t, func(t *testing.T, mgr *hosts.Manager, book *secretBook, _ *store.Store) {
		addHost(t, mgr, protocol.HostAddParams{
			HTTPURL: "http://box.test", ExtraHeaders: map[string]string{"X-Route": "record"}, TokenHeader: "X-Record",
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "running"},
		})
		provider := map[string]string{"X-Provider": "right"}
		book.saved["box"] = savedSecret{"old", maps.Clone(provider), "X-Token"}
		token := "new"
		if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Token: &token}); err != nil {
			t.Fatal(err)
		}
		if s := book.saved["box"]; s.token != "new" || s.header != "X-Token" || !maps.Equal(s.headers, provider) {
			t.Errorf("saved %+v", s)
		}
	})
}

func TestManagerNeedsAWayToSaveJustTheToken(t *testing.T) {
	cfg := (&secretBook{}).config()
	cfg.SecretSaveToken = nil
	if mgr, err := hosts.NewManager(cfg); err == nil {
		_ = mgr.Close()
		t.Error("tokens would be saved in memory only")
	}
}

// What a host in memory points to is read without a lock, so a change must not
// write there. The race detector sees it otherwise.
func TestUpdateHostLeavesReadersAlone(t *testing.T) {
	mgr, err := hosts.NewManager(hosts.Config{LocalHostID: "hub", LocalHostName: "Hub"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	addHost(t, mgr, protocol.HostAddParams{Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "me@box.test"}})
	h, err := mgr.GetHost(t.Context(), protocol.HostGetParams{ID: "box"})
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan string)
	go func() { read <- h.SSH.Target }()
	name := "New"
	if _, err := mgr.UpdateHost(t.Context(), protocol.HostUpdateParams{ID: "box", Name: &name}); err != nil {
		t.Fatal(err)
	}
	if got := <-read; got != "me@box.test" {
		t.Errorf("read %q", got)
	}
}

// A sandbox that was removed or turned off during its wake gets no connection.
func TestWakeOfAHostThatIsGoneOrOffDoesNotConnect(t *testing.T) {
	for _, off := range []bool{true, false} {
		t.Run(map[bool]string{true: "off", false: "removed"}[off], func(t *testing.T) {
			novad := startTestDaemon(t, "box")
			db, err := store.Open(t.Context(), store.Options{DataDir: hosts.DataDirForTest(t)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			var looked atomic.Bool // a connection looks up the token before it dials
			mgr, err := hosts.NewManager(hosts.Config{
				LocalHostID: "hub", LocalHostName: "Hub", Store: db,
				SecretLookup: func(string) (string, map[string]string, string, error) {
					looked.Store(true)
					return novad.Tokens().Full, nil, "", nil
				},
				SandboxWaker: func(ctx context.Context, _ protocol.Host) (func(*protocol.Host), error) {
					if off {
						_, err := db.ChangeHost(ctx, "box", func(h *protocol.Host) (func() error, error) { h.Enabled = false; return nil, nil })
						return func(h *protocol.Host) { h.Status = protocol.HostStatusConnecting }, err
					}
					return func(*protocol.Host) {}, db.DeleteHost(ctx, "box")
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mgr.Close() })
			addHost(t, mgr, protocol.HostAddParams{HTTPURL: novad.URL(), Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "box", SandboxState: "stopped"}})
			want := hosts.ErrHostNotFound
			if off {
				want = hosts.ErrHostDisabled
			}
			if _, err := mgr.Connect(t.Context(), "box"); !errors.Is(err, want) || looked.Load() {
				t.Errorf("Connect = %v, want %v; went on to connect: %t", err, want, looked.Load())
			}
			if h, err := db.GetHost(t.Context(), "box"); off && (err != nil || h.Status != protocol.HostStatusOffline) {
				t.Errorf("the host is %s, %v", h.Status, err)
			}
		})
	}
}
