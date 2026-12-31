package push

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	googleTokens = "https://oauth2.googleapis.com/token"
	googleFCM    = "https://fcm.googleapis.com"
	fcmScope     = "https://www.googleapis.com/auth/firebase.messaging"
	// keepFor is how long an event is news, for the hub and for Google.
	keepFor = time.Hour
)

// message is a notification for one phone.
type message struct {
	to, title, body string
	link            string // what a tap opens, and which older one it replaces
	ttl             time.Duration
	seen            time.Time // when the phone last registered
}

// sendError says what to do after a notification wasn't taken.
type sendError struct {
	text  string        // for the user
	gone  bool          // the phone doesn't have that address any more
	final bool          // another try won't help
	after time.Duration // Google or Apple asks to wait that long
}

func (e *sendError) Error() string { return e.text }

// fcm sends through Firebase Cloud Messaging's HTTP v1 API.
type fcm struct {
	tokenURL, sendURL string // others in tests
	http              *http.Client
	now               func() time.Time

	mu      sync.Mutex
	access  string
	forKey  *keys
	expires time.Time
}

func newFCM() *fcm {
	return &fcm{tokenURL: googleTokens, sendURL: googleFCM, now: time.Now, http: &http.Client{
		Timeout: 20 * time.Second,
		// It would take the access token along.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// send needs an access token from login.
func (f *fcm) send(ctx context.Context, k *keys, access string, m message) error {
	notification := map[string]string{"title": m.title}
	if m.body != "" {
		notification["body"] = m.body
	}
	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"token":        m.to,
		"notification": notification,
		"android": map[string]any{
			"priority": "HIGH", // Also while the phone sleeps.
			"ttl":      strconv.Itoa(int(m.ttl.Seconds())) + "s",
			// The channel and the icon of those that the app shows itself. Without
			// them, Android takes a channel "Miscellaneous" and the launcher's icon.
			"notification": map[string]string{"tag": m.link, "channel_id": "mygo", "icon": "mygo_notification"},
		},
		"data": map[string]string{"link": m.link},
	}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.sendURL+"/v1/projects/"+url.PathEscape(k.Firebase.ProjectID)+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	res, raw, err := f.do(req)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusOK {
		return nil
	}
	return f.refused(res, raw)
}

// refused reads why Google didn't take a notification.
func (f *fcm) refused(res *http.Response, raw []byte) error {
	var reply struct {
		Error struct {
			Details []struct {
				Code   string `json:"errorCode"`
				Fields []struct {
					Field string `json:"field"`
				} `json:"fieldViolations"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &reply)
	code, badToken := "", false
	for _, d := range reply.Error.Details {
		if d.Code != "" {
			code = d.Code
		}
		for _, v := range d.Fields {
			badToken = badToken || v.Field == "message.token"
		}
	}
	switch {
	case code == "UNREGISTERED", code == "SENDER_ID_MISMATCH", badToken:
		return &sendError{text: "The phone no longer takes notifications from this hub. Open the app on it once.", gone: true}
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		f.mu.Lock()
		f.access = ""
		f.mu.Unlock()
		return &sendError{text: "Google refused the hub's key. Check that the service account may send messages with Firebase Cloud Messaging, and that this API is on."}
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode >= 500:
		return &sendError{text: "Google can't take notifications right now.", after: f.retryAfter(res)}
	case res.StatusCode == http.StatusNotFound:
		return &sendError{text: "Google doesn't know the Firebase project of the hub's key."}
	}
	return &sendError{text: "Google refused the notification (" + strconv.Itoa(res.StatusCode) + ").", final: true}
}

func (f *fcm) retryAfter(res *http.Response) time.Duration {
	v := res.Header.Get("Retry-After")
	if s, err := strconv.Atoi(v); err == nil {
		return time.Duration(s) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return at.Sub(f.now())
	}
	return 0
}

// login trades the key for an access token, which holds for an hour.
func (f *fcm) login(ctx context.Context, k *keys) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.access != "" && f.forKey == k && now.Before(f.expires) {
		return f.access, nil
	}
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": k.KeyID})
	claims, _ := json.Marshal(map[string]any{"iss": k.ClientEmail, "scope": fcmScope, "aud": googleTokens, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	b64 := base64.RawURLEncoding.EncodeToString
	signed := b64(head) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k.rsa, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {signed + "." + b64(sig)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, raw, err := f.do(req)
	if err != nil {
		return "", err
	}
	var reply struct {
		Access  string `json:"access_token"`
		Seconds int    `json:"expires_in"`
	}
	switch {
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode >= 500:
		return "", &sendError{text: "Google can't take notifications right now.", after: f.retryAfter(res)}
	case res.StatusCode != http.StatusOK, json.Unmarshal(raw, &reply) != nil, reply.Access == "":
		return "", &sendError{text: "Google didn't accept the hub's key. It may have been deleted, or the hub's clock is wrong."}
	}
	f.access, f.forKey, f.expires = reply.Access, k, now.Add(time.Duration(reply.Seconds)*time.Second-time.Minute)
	return f.access, nil
}

func (f *fcm) do(req *http.Request) (*http.Response, []byte, error) {
	res, err := f.http.Do(req)
	if err != nil {
		return nil, nil, &sendError{text: "The hub can't reach Google."}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, nil, &sendError{text: "The hub can't reach Google."}
	}
	return res, raw, nil
}
