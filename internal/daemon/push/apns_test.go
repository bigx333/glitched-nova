package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
)

const iPhone = "00fc13adff785122b4ad28809a3420982341241421348097878e577c991de8f0"

// fakeApple stands in for Apple's two servers.
type fakeApple struct {
	t       *testing.T
	key     *ecdsa.PrivateKey
	home    string // the server that the phone's app belongs to
	keyFor  string // the server that the key is for, or "" for both
	refuse  int
	reason  string
	sent    []string
	asked   []string
	logins  map[string]bool
	remotes map[string]bool
}

func newFakeApple(t *testing.T, f *fixture) *fakeApple {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeApple{t: t, key: key, home: "real", logins: map[string]bool{}, remotes: map[string]bool{}}
	trust := x509.NewCertPool()
	for i, name := range []string{"real", "test"} {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.serve(name, w, r) }))
		server.EnableHTTP2 = true
		server.StartTLS()
		t.Cleanup(server.Close)
		trust.AddCert(server.Certificate())
		f.apns.servers[i] = server.URL
	}
	f.apns.tls = &tls.Config{RootCAs: trust}
	f.apns.now = func() time.Time { return f.clock }
	return a
}

func (a *fakeApple) keys() protocol.PushSetKeysParams {
	der, _ := x509.MarshalPKCS8PrivateKey(a.key)
	return protocol.PushSetKeysParams{Apple: &protocol.PushAppleKey{TeamID: "DEF123GHIJ", KeyID: "ABC123DEFG", PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}}
}

func (a *fakeApple) serve(server string, w http.ResponseWriter, r *http.Request) {
	a.asked = append(a.asked, server)
	a.remotes[r.RemoteAddr] = true
	no := func(status int, reason string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"reason":%q}`, reason)
	}
	login := strings.TrimPrefix(r.Header.Get("Authorization"), "bearer ")
	a.logins[login] = true
	part := strings.Split(login, ".")
	if r.ProtoMajor != 2 || r.Method != http.MethodPost || len(part) != 3 {
		a.t.Errorf("%s %s with %q", r.Proto, r.Method, login)
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(part[2])
	sum := sha256.Sum256([]byte(part[0] + "." + part[1]))
	head, _ := base64.RawURLEncoding.DecodeString(part[0])
	claims, _ := base64.RawURLEncoding.DecodeString(part[1])
	if len(sig) != 64 || !ecdsa.Verify(&a.key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) ||
		string(head) != `{"alg":"ES256","kid":"ABC123DEFG"}` || !strings.Contains(string(claims), `"iss":"DEF123GHIJ"`) {
		no(http.StatusForbidden, "InvalidProviderToken")
		return
	}
	switch {
	case a.refuse != 0:
		no(a.refuse, a.reason)
	case a.keyFor != "" && a.keyFor != server:
		no(http.StatusForbidden, "BadEnvironmentKeyIdInToken")
	case server != a.home:
		no(http.StatusBadRequest, "BadDeviceToken")
	default:
		body, _ := io.ReadAll(r.Body)
		h := r.Header
		a.sent = append(a.sent, strings.Join([]string{r.URL.Path, h.Get("Apns-Topic"), h.Get("Apns-Push-Type"), h.Get("Apns-Priority"), h.Get("Apns-Expiration"), h.Get("Apns-Collapse-Id"), string(body)}, " "))
	}
}

// got returns what was sent, and which servers were asked, since the last call.
func (a *fakeApple) got() (sent []string, asked string) {
	sent, asked = a.sent, strings.Join(a.asked, " ")
	a.sent, a.asked = nil, nil
	return sent, asked
}

func newAppleFixture(t *testing.T) (*fixture, *fakeApple) {
	t.Helper()
	f := newFixture(t)
	if err := f.st.RemovePushPhone(t.Context(), "phone", ""); err != nil {
		t.Fatal(err)
	}
	a := newFakeApple(t, f)
	if err := f.SetKeys(a.keys()); err != nil {
		t.Fatal(err)
	}
	if err := f.Register(t.Context(), protocol.PushRegisterParams{PhoneID: "iphone", Name: "iPhone", System: "ios", Token: iPhone, HubRef: "hub 1"}, ""); err != nil {
		t.Fatal(err)
	}
	return f, a
}

func (f *fixture) appleSends(t *testing.T, a *fakeApple, when string, count int, servers string) {
	t.Helper()
	f.sendDue(t.Context())
	if sent, asked := a.got(); len(sent) != count || asked != servers {
		t.Fatalf("%s: sent %q, asked %q; want %d from %q", when, sent, asked, count, servers)
	}
}

func TestIPhonesGetThemFromApple(t *testing.T) {
	f, a := newAppleFixture(t)
	f.register(t, "phone", "address") // An Android phone gets the same from Google.
	f.ask(t, "r1")
	f.sent(t, "a question", "Nova needs your input")
	link := notice.PushLink("th", "hub 1", true)
	quoted, _ := json.Marshal(link)
	want := strings.Join([]string{"/3/device/" + iPhone, "dev.glitched.nova", "alert", "10", strconv.FormatInt(f.clock.Add(time.Hour).Unix(), 10), notice.AppleID(link),
		`{"aps":{"alert":{"title":"Nova needs your input"},"sound":"default"},"link":` + string(quoted) + `}`}, " ")
	if sent, asked := a.got(); len(sent) != 1 || sent[0] != want || asked != "real" {
		t.Fatalf("asked %q, sent %q, want %q", asked, sent, want)
	}
	if len(notice.AppleID(link)) > 64 {
		t.Error("Apple takes IDs of 64 bytes at most")
	}

	// One login does for 40 minutes, on one connection.
	f.clock = f.clock.Add(39 * time.Minute)
	f.end(t, "run 1", protocol.RunStatusFailed)
	f.appleSends(t, a, "39 minutes later", 1, "real")
	if len(a.logins) != 1 || len(a.remotes) != 1 {
		t.Errorf("%d logins, %d connections", len(a.logins), len(a.remotes))
	}
	f.clock = f.clock.Add(time.Minute)
	f.end(t, "run 2", protocol.RunStatusFailed)
	f.appleSends(t, a, "40 minutes later", 1, "real")
	if len(a.logins) != 2 {
		t.Errorf("%d logins after 40 minutes", len(a.logins))
	}

	// Another key needs a connection of its own.
	if err := f.SetKeys(a.keys()); err != nil {
		t.Fatal(err)
	}
	if err := f.Test(t.Context(), "iphone"); err != nil {
		t.Fatal(err)
	}
	if sent, _ := a.got(); len(sent) != 1 || !strings.Contains(sent[0], "Notifications from your hub work") || len(a.remotes) != 2 {
		t.Errorf("the test: %q on connection %d", sent, len(a.remotes))
	}
}

func TestAppleHasTwoServers(t *testing.T) {
	f, a := newAppleFixture(t)
	a.home = "test"
	f.ask(t, "r1")
	f.appleSends(t, a, "an app from Xcode", 1, "real test")
	f.ask(t, "r2")
	f.appleSends(t, a, "the next one", 1, "test")
	a.home = "real"
	f.ask(t, "r3")
	f.appleSends(t, a, "now from the store", 1, "test real")

	// The key is for the other server than the app.
	for _, c := range []struct{ app, key string }{{"real", "test"}, {"test", "real"}} {
		a.home, a.keyFor = c.app, c.key
		err := f.Test(t.Context(), "iphone")
		if p, stays := f.phone(t); err == nil || !strings.Contains(err.Error(), "Sandbox") || !stays || p.Problem != err.Error() {
			t.Errorf("the app is for %s, the key for %s: %v, %+v", c.app, c.key, err, p)
		}
		a.got()
	}
	a.home, a.keyFor = "test", "test"
	f.ask(t, "r4")
	f.appleSends(t, a, "both for the test server", 1, "real test")

	a.home, a.keyFor = "neither", ""
	f.ask(t, "r5")
	f.appleSends(t, a, "an address that is none", 0, "test real")
	if _, stays := f.phone(t); stays {
		t.Error("the phone stays")
	}
}

func TestAppleRefuses(t *testing.T) {
	for _, c := range []struct {
		status int
		reason string
		stays  bool
		again  time.Duration // 0 for never
		says   string
	}{
		{410, "Unregistered", false, 0, ""},
		{410, "ExpiredToken", false, 0, ""},
		{400, "DeviceTokenNotForTopic", true, 0, "isn't dev.glitched.nova"},
		{400, "TopicDisallowed", true, firstPause, "may not send"},
		{403, "Forbidden", true, 0, "may not send"},
		{403, "ExpiredProviderToken", true, firstPause, "clock"},
		{413, "PayloadTooLarge", true, 0, "PayloadTooLarge"},
		{429, "TooManyRequests", true, firstPause, "right now"},
		{503, "Shutdown", true, firstPause, "right now"},
		{500, "InternalServerError", true, 15 * time.Minute, "right now"},
	} {
		t.Run(c.reason, func(t *testing.T) {
			f, a := newAppleFixture(t)
			a.refuse, a.reason = c.status, c.reason
			f.ask(t, "r1")
			f.appleSends(t, a, "refused", 0, "real")
			if p, stays := f.phone(t); stays != c.stays || !strings.Contains(p.Problem, c.says) {
				t.Fatalf("the phone stays: %v, with %q", stays, p.Problem)
			}
			a.refuse = 0
			if c.again > 0 {
				f.clock = f.clock.Add(c.again - time.Second)
				f.appleSends(t, a, "too early", 0, "")
				f.clock = f.clock.Add(time.Second)
				f.appleSends(t, a, "again", 1, "real")
				if logins := len(a.logins); logins != 1 && c.reason != "ExpiredProviderToken" || logins != 2 && c.reason == "ExpiredProviderToken" {
					t.Errorf("%d logins", logins)
				}
				return
			}
			f.clock = f.clock.Add(50 * time.Minute)
			f.appleSends(t, a, "never again", 0, "")
		})
	}
}

// The hub has a key for one system, for both or for none.
func TestEachSystemHasItsKey(t *testing.T) {
	f, a := newAppleFixture(t)
	status := func(f *Service) (google, apple bool) {
		t.Helper()
		s, err := f.Status(t.Context())
		if err != nil || s.KeyProblem != "" {
			t.Fatalf("%+v, %v", s, err)
		}
		if s.Apple != nil && *s.Apple != (protocol.PushApple{KeyID: "ABC123DEFG", TeamID: "DEF123GHIJ"}) {
			t.Errorf("Apple's key is %+v", s.Apple)
		}
		return s.Firebase != nil, s.Apple != nil
	}
	if google, apple := status(f.restart()); !google || !apple {
		t.Errorf("after a restart: Google %v, Apple %v", google, apple)
	}
	if err := f.RemoveKeys(); err != nil {
		t.Fatal(err)
	}
	if google, apple := status(f.restart()); google || !apple {
		t.Errorf("without Google's: Google %v, Apple %v", google, apple)
	}
	f.register(t, "phone", "address")
	f.ask(t, "r1")
	f.sent(t, "an Android phone without a key")
	if sent, _ := a.got(); len(sent) != 1 {
		t.Errorf("the iPhone got %q", sent)
	}
	if err := f.Test(t.Context(), "phone"); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("a test without a key: %v", err)
	}
	if err := f.st.RemovePushPhone(t.Context(), "iphone", ""); err != nil {
		t.Fatal(err)
	}
	if f.Active(t.Context()) {
		t.Error("there is no phone that the hub has a key for")
	}
	if err := f.RemoveAppleKey(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, keysFile)); !os.IsNotExist(err) {
		t.Error("the file is still there")
	}

	good := a.keys().Apple
	for name, bad := range map[string]protocol.PushAppleKey{
		"key ID":  {KeyID: "abc", TeamID: good.TeamID, PrivateKey: good.PrivateKey},
		"team ID": {KeyID: good.KeyID, PrivateKey: good.PrivateKey},
		"key":     {KeyID: good.KeyID, TeamID: good.TeamID, PrivateKey: "secret"},
		"RSA":     {KeyID: good.KeyID, TeamID: good.TeamID, PrivateKey: rsaKey(t, f)},
	} {
		if err := f.SetKeys(protocol.PushSetKeysParams{Apple: &bad}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.Register(t.Context(), protocol.PushRegisterParams{PhoneID: "x", System: "ios", Token: "../else"}, ""); err == nil {
		t.Error("the hub takes an address that is none")
	}
}

func rsaKey(t *testing.T, f *fixture) string {
	t.Helper()
	var account struct {
		Key string `json:"private_key"`
	}
	if err := json.Unmarshal([]byte(f.google.Keys().ServiceAccount), &account); err != nil {
		t.Fatal(err)
	}
	return account.Key
}

// A hub from before Apple's key has the same file, without that.
func TestKeysFromBeforeApple(t *testing.T) {
	f := newFixture(t)
	raw, err := os.ReadFile(filepath.Join(f.dir, keysFile))
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Firebase                       protocol.PushFirebase
		KeyID, ClientEmail, PrivateKey string
	}
	if err := json.Unmarshal(raw, &old); err != nil || old.Firebase.ProjectID != "nova-test" || old.KeyID != "key-1" || old.PrivateKey == "" || strings.Contains(string(raw), "apple") {
		t.Fatalf("%v in a file that an older hub reads: %q", err, raw)
	}
}
