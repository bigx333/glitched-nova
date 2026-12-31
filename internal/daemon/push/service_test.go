package push

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/push/fakegoogle"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

type fixture struct {
	*Service
	google *fakegoogle.Server
	st     *store.Store
	dir    string
	clock  time.Time
	lost   error  // the hub can't look a thread up
	during func() // runs as the hub looks one up
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{google: fakegoogle.New(t), dir: t.TempDir()}
	st, err := store.Open(t.Context(), store.Options{DataDir: f.dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.st = st
	f.Service = f.restart()
	if err := f.SetKeys(f.google.Keys()); err != nil {
		t.Fatal(err)
	}
	f.register(t, "phone", "address")
	return f
}

func (f *fixture) restart() *Service {
	s := New(f.st, f.dir, Hooks{
		Text: func(_ context.Context, ev store.PushEvent) (string, string, bool, error) {
			if f.during != nil {
				f.during()
				f.during = nil
			}
			if ev.RequestID != "" {
				return notice.NeedsAnswer, "", true, f.lost
			}
			title, tell := notice.RunEnd(ev.RunStatus, ev.StartedBy, false)
			return title, "", tell, f.lost
		},
	})
	s.UseGoogle(f.google.URL)
	s.now = func() time.Time { return f.clock }
	s.fcm.now = s.now
	return s
}

func (f *fixture) register(t *testing.T, id, token string) {
	t.Helper()
	f.registerPhone(t, protocol.PushRegisterParams{PhoneID: id, Name: "Pixel", System: "android", Token: token, HubRef: "hub 1"})
}

func (f *fixture) registerPhone(t *testing.T, p protocol.PushRegisterParams) {
	t.Helper()
	if err := f.Register(t.Context(), p, ""); err != nil {
		t.Fatal(err)
	}
	// The store dates registrations with wall time. A push goes only to
	// phones already registered when the question was asked.
	if now := time.Now(); now.After(f.clock) {
		f.clock = now
	}
}

func (f *fixture) ask(t *testing.T, id string) protocol.RuntimeRequest {
	r := protocol.RuntimeRequest{ID: id, ThreadID: "th", Title: "secret question"}
	f.Asked(t.Context(), "", r, f.clock)
	return r
}

func (f *fixture) end(t *testing.T, run string, status protocol.RunStatus) {
	f.Ended(t.Context(), "", "th", protocol.RunEndDelta{RunID: run, Status: status, Error: "secret error"})
}

// sent has all that is due sent, and compares what Google got with want.
func (f *fixture) sent(t *testing.T, when string, want ...string) {
	t.Helper()
	f.sendDue(t.Context())
	got := f.google.Take()
	if len(got) != len(want) {
		t.Fatalf("%s: %q, want %q", when, got, want)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) || strings.Contains(got[i], "secret") {
			t.Fatalf("%s: %q, want %q", when, got, want)
		}
	}
}

func (f *fixture) phone(t *testing.T) (p protocol.PushPhone, ok bool) {
	t.Helper()
	status, err := f.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Phones) == 0 {
		return p, false
	}
	return status.Phones[0], true
}

func TestEachEventIsSentOnce(t *testing.T) {
	f := newFixture(t)
	f.ask(t, "r1")
	f.ask(t, "r1")
	f.sent(t, "a question", `{"message":{"android":{"notification":{"channel_id":"mygo","icon":"mygo_notification","tag":"nova://thread/th?hub=hub+1\u0026push=question"},"priority":"HIGH","ttl":"3600s"},"data":{"link":"nova://thread/th?hub=hub+1\u0026push=question"},"notification":{"title":"Needs your answer"},"token":"address"}}`)
	f.Service = f.restart()
	f.ask(t, "r1")
	f.end(t, "run1", protocol.RunStatusCompleted)
	f.end(t, "run2", protocol.RunStatusAborted)
	f.sent(t, "after a restart", "Finished")
	f.end(t, "run3", protocol.RunStatusFailed)
	f.sent(t, "a failure", "Failed")
	if n := f.google.Logins(); n != 2 {
		t.Errorf("%d logins, one for each start would do", n)
	}
	f.clock = f.clock.Add(time.Hour)
	f.end(t, "run4", protocol.RunStatusFailed)
	f.sent(t, "with an old login", "Failed")
	if n := f.google.Logins(); n != 3 {
		t.Errorf("%d logins, the old one was no longer good", n)
	}
}

func TestPhoneRegisteredAfterTheFixtureClockStarted(t *testing.T) {
	f := newFixture(t)
	f.clock = time.Now().Add(-time.Minute) // Setup outlasted the clock used for pushes.
	f.register(t, "second", "another")
	f.ask(t, "after both registrations")
	f.sent(t, "both phones", "Needs your answer", "Needs your answer")
}

func TestWhatNeedsNoPush(t *testing.T) {
	f := newFixture(t)
	f.Answered(t.Context(), f.ask(t, "answered"))
	f.sent(t, "answered")
	f.Asked(t.Context(), "", protocol.RuntimeRequest{ID: "before", ThreadID: "th"}, f.clock.Add(-time.Minute))
	f.sent(t, "from before the phone")
	f.ask(t, "removed")
	if err := f.RemoveKeys(); err != nil {
		t.Fatal(err)
	}
	f.sent(t, "without a key")
}

func TestItTriesAgain(t *testing.T) {
	f := newFixture(t)
	f.google.Refuse(503, "120", "")
	f.ask(t, "r1")
	f.sent(t, "refused")
	if p, _ := f.phone(t); !strings.Contains(p.Problem, "right now") {
		t.Errorf("the problem is %q", p.Problem)
	}
	f.google.Refuse(0, "", "")
	f.clock = f.clock.Add(119 * time.Second)
	f.sent(t, "earlier than Google wants")
	f.clock = f.clock.Add(time.Second)
	f.Service = f.restart()
	f.sent(t, "later", "Needs your answer")
	if p, _ := f.phone(t); p.Problem != "" {
		t.Errorf("the problem is still %q", p.Problem)
	}

	// A newer one of the same kind and thread takes its place, as on the phone,
	// and none comes after an hour.
	f.google.Refuse(500, "", "")
	f.ask(t, "r2")
	f.sent(t, "refused")
	f.google.Refuse(0, "", "")
	f.ask(t, "r3")
	f.sent(t, "a newer one", "Needs your answer")
	f.clock = f.clock.Add(time.Minute)
	f.sent(t, "the older one")
	f.google.Refuse(500, "", "")
	f.ask(t, "r4")
	f.sent(t, "refused")
	f.google.Refuse(0, "", "")
	f.end(t, "run", protocol.RunStatusFailed)
	f.sent(t, "one of the other kind", "Failed")
	f.clock = f.clock.Add(time.Minute)
	f.sent(t, "the question still", "Needs your answer")
	f.lost = context.DeadlineExceeded
	f.end(t, "late", protocol.RunStatusCompleted)
	for range 12 {
		f.sent(t, "the machine is away")
		f.clock = f.clock.Add(10 * time.Minute)
	}
	f.lost = nil
	f.sent(t, "too late")
}

func TestChangesWhileItSends(t *testing.T) {
	f := newFixture(t)
	f.during = func() { f.Answered(t.Context(), protocol.RuntimeRequest{ID: "r1", ThreadID: "th"}) }
	f.ask(t, "r1")
	f.sent(t, "answered meanwhile")
	f.during = func() { f.register(t, "phone", "second") }
	f.ask(t, "r2")
	f.sent(t, "a new address", `"token":"second"`)
	f.google.OnSend = func() { f.register(t, "phone", "third") }
	f.ask(t, "r3")
	f.sent(t, "a new address, too late", `"token":"second"`, `"token":"third"`)
	for _, status := range []int{503, 400} {
		token := fmt.Sprint("after ", status)
		f.google.Refuse(status, "3600", "")
		f.google.OnSend = func() {
			f.register(t, "phone", token)
			f.google.OnSend = func() { f.google.Accept() }
		}
		f.ask(t, token)
		f.sent(t, "a new address after a refusal", `"token":"`+token+`"`)
	}
	f.google.Refuse(403, "", `{"error":{"details":[{"errorCode":"SENDER_ID_MISMATCH"}]}}`)
	f.google.OnSend = func() {
		_ = f.SetKeys(f.google.Keys())
		f.google.OnSend = func() { f.google.Accept() }
	}
	f.ask(t, "new key")
	f.sent(t, "a new key", "Needs your answer")
	f.during = func() { f.clock = f.clock.Add(time.Hour) }
	f.ask(t, "late")
	f.sent(t, "too late meanwhile")
	f.during = func() { _ = f.RemoveKeys() }
	f.ask(t, "r4")
	f.sent(t, "the key is removed")
}

func TestPhonesThatAreGone(t *testing.T) {
	const detail = `{"error":{"details":[{"@type":"x","errorCode":%q},{"fieldViolations":[{"field":%q}]}]}}`
	for _, c := range []struct {
		name         string
		status       int
		code, field  string
		stays, final bool
	}{
		{"uninstalled", 404, "UNREGISTERED", "", false, false},
		{"another project", 403, "SENDER_ID_MISMATCH", "", false, false},
		{"no address", 400, "INVALID_ARGUMENT", "message.token", false, false},
		{"our mistake", 400, "INVALID_ARGUMENT", "message.data", true, true},
		{"the key", 403, "", "", true, false},
		{"the project", 404, "", "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.google.Refuse(c.status, "", strings.Replace(strings.Replace(detail, "%q", `"`+c.code+`"`, 1), "%q", `"`+c.field+`"`, 1))
			f.ask(t, "r1")
			f.sent(t, "refused")
			if _, stays := f.phone(t); stays != c.stays {
				t.Fatalf("the phone stays: %v", stays)
			}
			f.google.Refuse(0, "", "")
			f.clock = f.clock.Add(time.Minute)
			if c.stays && !c.final {
				f.sent(t, "again", "Needs your answer")
			} else {
				f.sent(t, "again")
			}
		})
	}

	f := newFixture(t)
	f.register(t, "installed again", "address")
	if p, _ := f.phone(t); p.ID != "installed again" {
		t.Errorf("two phones have one address: %+v", p)
	}
	f.clock = f.clock.Add(61 * 24 * time.Hour)
	f.sent(t, "two months later")
	if _, stays := f.phone(t); stays {
		t.Error("the phone stays though it never came back")
	}
}

func TestKeysStayOnTheHub(t *testing.T) {
	f := newFixture(t)
	info, err := os.Stat(filepath.Join(f.dir, keysFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", info, err)
	}
	good := f.google.Keys()
	for name, c := range map[string]struct{ old, new, want string }{
		"app":     {"dev.glitched.nova", "com.example.nova", "dev.glitched.nova"},
		"project": {`"project_id":"nova-test"}`, `"project_id":"else"}`, "different projects"},
		"key":     {"BEGIN PRIVATE", "BEGIN", "can't be read"},
		"account": {"service_account", "user", "service account"},
	} {
		bad := protocol.PushSetKeysParams{GoogleServices: strings.ReplaceAll(good.GoogleServices, c.old, c.new), ServiceAccount: strings.ReplaceAll(good.ServiceAccount, c.old, c.new)}
		if err := f.SetKeys(bad); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	status, err := f.restart().Status(t.Context())
	if want := (protocol.PushFirebase{ProjectID: "nova-test", AppID: "1:42:android:1", APIKey: "public-key", SenderID: "42"}); err != nil || status.Firebase == nil || *status.Firebase != want || status.KeyID != "key-1" {
		t.Fatalf("%+v, %v", status, err)
	}
	if err := f.RemoveKeys(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, keysFile)); !os.IsNotExist(err) {
		t.Fatal("the file is still there")
	}

	// Settings can replace or remove a key that the hub can't use.
	if err := os.WriteFile(filepath.Join(f.dir, keysFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := f.restart()
	if status, err := broken.Status(t.Context()); err != nil || status.Firebase != nil || !strings.Contains(status.KeyProblem, "Enter it again") {
		t.Fatalf("%+v, %v", status, err)
	}
	if err := broken.RemoveKeys(); err != nil {
		t.Fatal(err)
	}
	if status, err := broken.Status(t.Context()); err != nil || status.KeyProblem != "" {
		t.Fatalf("%+v, %v", status, err)
	}
}
