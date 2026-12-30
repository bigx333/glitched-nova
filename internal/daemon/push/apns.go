package push

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"time"

	"glitched-nova/internal/notice"
)

const (
	appleServer     = "https://api.push.apple.com"
	appleTestServer = "https://api.sandbox.push.apple.com" // for apps that Xcode installed
	// appleLogin is how long a login is used. Apple takes none that is older than
	// an hour, and no new one within 20 minutes.
	appleLogin    = 40 * time.Minute
	appleLoginMin = 20 * time.Minute
)

// apns sends through the Apple Push Notification service.
type apns struct {
	servers [2]string // others in tests
	tls     *tls.Config
	now     func() time.Time

	mu       sync.Mutex
	sessions map[string]*appleSession // by the ID of the key
}

// appleSession is what the hub has with Apple for one key. Apple ties a
// connection to the key that it began with.
type appleSession struct {
	http  *http.Client
	login string
	since time.Time
	test  map[string]bool // the addresses that belong to the test server
}

func newAPNs() *apns {
	return &apns{servers: [2]string{appleServer, appleTestServer}, now: time.Now, sessions: make(map[string]*appleSession)}
}

// begin returns what a request with a key needs.
func (a *apns) begin(k *appleKey) (*appleSession, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	s := a.sessions[k.id]
	if s == nil {
		// One of another key may still be sending, or come back.
		maps.DeleteFunc(a.sessions, func(_ string, old *appleSession) bool { return now.Sub(old.since) >= time.Hour })
		s = &appleSession{test: make(map[string]bool), http: &http.Client{
			Timeout:       20 * time.Second,
			Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: a.tls, ForceAttemptHTTP2: true, IdleConnTimeout: 90 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // It would take the login along.
		}}
		a.sessions[k.id] = s
	}
	if s.login == "" || now.Sub(s.since) >= appleLogin {
		head, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": k.KeyID})
		claims, _ := json.Marshal(map[string]any{"iss": k.TeamID, "iat": now.Unix()})
		b64 := base64.RawURLEncoding.EncodeToString
		signed := b64(head) + "." + b64(claims)
		sum := sha256.Sum256([]byte(signed))
		r, t, err := ecdsa.Sign(rand.Reader, k.ec, sum[:])
		if err != nil {
			return nil, "", err
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		t.FillBytes(sig[32:])
		s.login, s.since = signed+"."+b64(sig), now
	}
	return s, s.login, nil
}

// send delivers to the server that the phone's app belongs to. Only trying
// tells which one that is. A key may be for one of them only.
func (a *apns) send(ctx context.Context, k *appleKey, m message) error {
	until := a.now().Add(m.ttl)
	s, login, err := a.begin(k)
	if err != nil {
		return err
	}
	a.mu.Lock()
	first := 0
	if s.test[m.to] {
		first = 1
	}
	a.mu.Unlock()
	status, reason, gone, err := a.post(ctx, s.http, login, a.servers[first], m, until)
	if err != nil {
		return err
	}
	if other := 1 - first; reason == "BadDeviceToken" || reason == "BadEnvironmentKeyIdInToken" {
		if !a.now().Before(until) {
			return &sendError{text: "Apple took too long to answer."}
		}
		was := reason
		if status, reason, gone, err = a.post(ctx, s.http, login, a.servers[other], m, until); err != nil {
			return err
		}
		switch {
		case status == http.StatusOK:
			a.mu.Lock()
			s.test[m.to] = other == 1
			a.mu.Unlock()
		case reason != was && (reason == "BadDeviceToken" || reason == "BadEnvironmentKeyIdInToken"):
			return &sendError{text: "The hub's Apple key and the app on this phone don't belong together: one is for Apple's test server (Sandbox), the other for Production. Create a key for the other one."}
		}
	}
	if status == http.StatusOK {
		return nil
	}
	return a.refused(s, m, status, reason, gone)
}

func (a *apns) post(ctx context.Context, client *http.Client, login, server string, m message, until time.Time) (status int, reason string, gone time.Time, err error) {
	alert := map[string]string{"title": m.title}
	if m.body != "" {
		alert["body"] = short(m.body, 200) // Apple takes 4 KB at most.
	}
	body, err := json.Marshal(map[string]any{"aps": map[string]any{"alert": alert, "sound": "default"}, "link": m.link})
	if err != nil {
		return 0, "", gone, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/3/device/"+m.to, bytes.NewReader(body))
	if err != nil {
		return 0, "", gone, err
	}
	for name, v := range map[string]string{
		"Authorization": "bearer " + login, "Content-Type": "application/json",
		"Apns-Topic": appID, "Apns-Push-Type": "alert", "Apns-Priority": "10",
		"Apns-Expiration": strconv.FormatInt(until.Unix(), 10),
	} {
		req.Header.Set(name, v)
	}
	if m.link != "" {
		req.Header.Set("Apns-Collapse-Id", notice.AppleID(m.link))
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, "", gone, &sendError{text: "The hub can't reach Apple."}
	}
	defer res.Body.Close()
	var reply struct {
		Reason    string
		Timestamp int64 // in milliseconds
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if err != nil && res.StatusCode != http.StatusOK && res.StatusCode < 500 {
		return 0, "", gone, &sendError{text: "The hub can't reach Apple."}
	}
	_ = json.Unmarshal(raw, &reply)
	return res.StatusCode, reply.Reason, time.UnixMilli(reply.Timestamp), nil
}

// refused reads why Apple didn't take a notification.
// gone is since when the address isn't valid, if that is why.
func (a *apns) refused(s *appleSession, m message, status int, reason string, gone time.Time) error {
	switch {
	case status == http.StatusGone && m.seen.After(gone) && gone.UnixMilli() > 0:
		return &sendError{text: "Apple doesn't know yet that the phone is back."}
	case status == http.StatusGone, reason == "BadDeviceToken":
		return &sendError{text: "The phone no longer takes notifications from this hub. Open the app on it once.", gone: true}
	case reason == "DeviceTokenNotForTopic":
		return &sendError{text: "The app on this phone isn't " + appID + ", which the hub sends to.", final: true}
	case reason == "BadTopic", reason == "TopicDisallowed", reason == "Forbidden":
		return &sendError{text: "The hub's Apple key may not send to the app " + appID + ".", final: reason == "Forbidden"}
	case status == http.StatusForbidden:
		s.http.CloseIdleConnections()
		a.mu.Lock()
		if reason == "ExpiredProviderToken" && a.now().Sub(s.since) >= appleLoginMin {
			s.login = ""
		}
		a.mu.Unlock()
		return &sendError{text: "Apple didn't accept the hub's key. It may have been revoked, the key ID or team ID may be wrong, or the hub's clock."}
	case status == http.StatusTooManyRequests:
		return &sendError{text: "Apple can't take notifications right now."}
	case status >= 500:
		return &sendError{text: "Apple can't take notifications right now.", after: 15 * time.Minute} // as Apple asks
	}
	return &sendError{text: "Apple refused the notification (" + cmp.Or(reason, strconv.Itoa(status)) + ").", final: true}
}
