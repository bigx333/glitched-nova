// Package push sends notifications from the hub to the user's phones, straight
// to Google, also while the app is closed. They hold no text of a chat.
package push

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	keysFile = "push-secrets.json"
	// androidPackage is the app that google-services.json has to be for.
	androidPackage = "dev.glitched.nova"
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
		if c.Info.Android.Package == androidPackage && c.Info.AppID != "" && len(c.APIKeys) > 0 {
			k.Firebase = protocol.PushFirebase{ProjectID: app.Project.ID, AppID: c.Info.AppID, APIKey: c.APIKeys[0].Key, SenderID: app.Project.Number}
		}
	}
	if k.Firebase.APIKey == "" {
		return nil, fail("The Firebase project has no Android app with the package name %s. Add it there and download google-services.json again.", androidPackage)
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

// keyFile holds the keys, in a file that only the hub's user can read.
type keyFile struct {
	path string

	mu     sync.Mutex
	loaded bool
	keys   *keys
}

func newKeyFile(dataDir string) *keyFile {
	return &keyFile{path: filepath.Join(dataDir, keysFile)}
}

// get returns the keys, or nil if there are none.
func (f *keyFile) get() (*keys, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loaded {
		return f.keys, nil
	}
	raw, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		f.loaded = true
		return nil, nil
	}
	k := &keys{}
	if err != nil || json.Unmarshal(raw, k) != nil || k.parse() != nil {
		return nil, fail("The hub can't read its key for notifications. Enter it again.")
	}
	f.loaded, f.keys = true, k
	return k, nil
}

// set saves the keys, or deletes them if k is nil.
func (f *keyFile) set(k *keys) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var err error
	if k == nil {
		if err = os.Remove(f.path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		var raw []byte
		if raw, err = json.Marshal(k); err == nil {
			err = lifecycle.WriteFileAtomic(f.path, slices.Concat(raw, []byte("\n")), 0o600)
		}
	}
	if err == nil {
		f.loaded, f.keys = true, k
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
