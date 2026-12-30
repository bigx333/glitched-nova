// Package push sends notifications from the hub to the user's phones, straight
// to Google or Apple, also while the app is closed. They hold no text of a chat.
package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	keysFile = "push-secrets.json"
	// appID is the app, for Google and for Apple.
	appID = "dev.glitched.nova"
)

// Error is a failure in words for the user. It never holds a key or an address.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func fail(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// keys are what the hub needs to send to Android phones.
type keys struct {
	Firebase    protocol.PushFirebase `json:"firebase"`
	KeyID       string                `json:"keyId"`
	ClientEmail string                `json:"clientEmail"`
	PrivateKey  string                `json:"privateKey"`

	rsa *rsa.PrivateKey
}

func readKeys(p protocol.PushSetKeysParams) (*keys, error) {
	var app struct {
		Project struct {
			Number string `json:"project_number"`
			ID     string `json:"project_id"`
		} `json:"project_info"`
		Clients []struct {
			Info struct {
				AppID   string `json:"mobilesdk_app_id"`
				Android struct {
					Package string `json:"package_name"`
				} `json:"android_client_info"`
			} `json:"client_info"`
			APIKeys []struct {
				Key string `json:"current_key"`
			} `json:"api_key"`
		} `json:"client"`
	}
	if json.Unmarshal([]byte(p.GoogleServices), &app) != nil || app.Project.ID == "" || app.Project.Number == "" {
		return nil, fail("The first file isn't the google-services.json of a Firebase project.")
	}
	var account struct {
		Type       string `json:"type"`
		ProjectID  string `json:"project_id"`
		KeyID      string `json:"private_key_id"`
		PrivateKey string `json:"private_key"`
		Email      string `json:"client_email"`
	}
	if json.Unmarshal([]byte(p.ServiceAccount), &account) != nil || account.Type != "service_account" || account.Email == "" {
		return nil, fail("The second file isn't the key of a service account.")
	}
	if account.ProjectID != app.Project.ID {
		return nil, fail("The two files are from different projects: %s and %s.", app.Project.ID, account.ProjectID)
	}
	k := &keys{KeyID: account.KeyID, ClientEmail: account.Email, PrivateKey: account.PrivateKey}
	for _, c := range app.Clients {
		if c.Info.Android.Package == appID && c.Info.AppID != "" && len(c.APIKeys) > 0 {
			k.Firebase = protocol.PushFirebase{ProjectID: app.Project.ID, AppID: c.Info.AppID, APIKey: c.APIKeys[0].Key, SenderID: app.Project.Number}
		}
	}
	if k.Firebase.APIKey == "" {
		return nil, fail("The Firebase project has no Android app with the package name %s. Add it there and download google-services.json again.", appID)
	}
	return k, k.parse()
}

func (k *keys) parse() error {
	block, _ := pem.Decode([]byte(k.PrivateKey))
	if block != nil {
		if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			k.rsa, _ = key.(*rsa.PrivateKey)
		}
	}
	if k.rsa == nil {
		return fail("The private key of the service account can't be read. Create a new one in Firebase.")
	}
	return nil
}

// appleKey is what the hub needs to send to iPhones.
type appleKey struct {
	TeamID     string `json:"teamId"`
	KeyID      string `json:"keyId"`
	PrivateKey string `json:"privateKey"`

	ec *ecdsa.PrivateKey // nil if the key can't be used
	id string            // the same for the same key, entered again
}

var appleIDs = regexp.MustCompile(`^[A-Z0-9]{10}$`)

func readAppleKey(p protocol.PushAppleKey) (*appleKey, error) {
	k := &appleKey{TeamID: strings.TrimSpace(p.TeamID), KeyID: strings.TrimSpace(p.KeyID), PrivateKey: p.PrivateKey}
	return k, k.parse()
}

func (k *appleKey) parse() error {
	if !appleIDs.MatchString(k.KeyID) || !appleIDs.MatchString(k.TeamID) {
		return fail("The key ID and the team ID have 10 capital letters and digits each.")
	}
	if block, _ := pem.Decode([]byte(k.PrivateKey)); block != nil {
		if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			if ec, ok := key.(*ecdsa.PrivateKey); ok && ec.Curve == elliptic.P256() {
				public, _ := x509.MarshalPKIXPublicKey(&ec.PublicKey)
				k.ec, k.id = ec, k.TeamID+k.KeyID+string(public)
			}
		}
	}
	if k.ec == nil {
		return fail("This isn't the .p8 file of an Apple key.")
	}
	return nil
}

// unreadable is said of a key that the hub has and can't use.
var unreadable = fail("The hub can't read its key for notifications. Enter it again.")

// keySet has the keys of the hub, or nil for one that it doesn't have. One that
// it can't use is there as well, so that a change of the other keeps it.
type keySet struct {
	google  *keys
	apple   *appleKey
	problem error // The file made no sense.
}

// of returns the key for a phone's system, or nil if there is none to use.
func (s keySet) of(system string) any {
	switch {
	case system == protocol.PushSystemIOS && s.apple != nil && s.apple.ec != nil:
		return s.apple
	case system == protocol.PushSystemAndroid && s.google != nil && s.google.rsa != nil:
		return s.google
	}
	return nil
}

// savedKeys is keySet in the file. Google's was there first.
type savedKeys struct {
	keys
	Apple *appleKey `json:"apple,omitempty"`
}

// keyFile holds the keys, in a file that only the hub's user can read.
type keyFile struct {
	path string

	mu     sync.Mutex
	loaded bool
	keys   keySet
}

func newKeyFile(dataDir string) *keyFile {
	return &keyFile{path: filepath.Join(dataDir, keysFile)}
}

func (f *keyFile) get() (keySet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.load()
}

// while calls fn if key is still the one for a system. It can't be changed
// until fn returns.
func (f *keyFile) while(system string, key any, fn func() error) (is bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if set, _ := f.load(); set.of(system) != key {
		return false, nil
	}
	return true, fn()
}

// load reads the file once. A key is the same pointer until it is changed.
func (f *keyFile) load() (keySet, error) {
	if f.loaded {
		return f.keys, nil
	}
	var set keySet
	raw, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return set, fail("The hub can't open the file with its keys for notifications.")
	default:
		var saved savedKeys
		if json.Unmarshal(raw, &saved) != nil {
			set.problem = unreadable
		}
		if saved.keys != (keys{}) {
			set.google = &saved.keys
			_ = set.google.parse()
		}
		if set.apple = saved.Apple; set.apple != nil {
			_ = set.apple.parse()
		}
	}
	f.loaded, f.keys = true, set
	return set, nil
}

// change saves what fn makes of the keys.
func (f *keyFile) change(fn func(*keySet)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	set, err := f.load()
	if err != nil {
		return err
	}
	fn(&set)
	set.problem = nil
	if set == (keySet{}) {
		if err = os.Remove(f.path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		saved := savedKeys{Apple: set.apple}
		if set.google != nil {
			saved.keys = *set.google
		}
		var raw []byte
		if raw, err = json.Marshal(saved); err == nil {
			err = lifecycle.WriteFileAtomic(f.path, slices.Concat(raw, []byte("\n")), 0o600)
		}
	}
	if err == nil {
		f.loaded, f.keys = true, set
	}
	return err
}

func short(s string, max int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}
