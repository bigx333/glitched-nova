package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
)

// addressLogin matches an address up to its host. Its last form is a password
// with a "/" in it, which must not look like a port and a path.
var addressLogin = regexp.MustCompile(`^((?:(?i:remote):\s*)?([A-Za-z][A-Za-z0-9+.-]*)://)([^/?#:@\[]*)(?:[^/?#]*|:\d*[^\d/?#@].*?)@`)

var webSlashes = regexp.MustCompile(`(?i)^\s*((?:remote:\s*)?https?:)/{3,}`)

// WithoutLogin returns the address of a repository without the user name and
// password or token in it. The user of an ssh address stays: git needs it, and
// it is no secret.
func WithoutLogin(address string) string {
	helper, address := CutRemoteHelper(address)
	m := addressLogin.FindStringSubmatch(address)
	if m == nil {
		return helper + address
	}
	if strings.Contains(strings.ToLower(m[2]), "ssh") {
		m[1] += m[3] + "@"
	}
	return helper + m[1] + address[len(m[0]):]
}

// CutRemoteHelper cuts what names a Git remote helper off an address, as "http::"
// of "http::https://example.com/app". A web address gets its usual two slashes, as
// Git takes more.
func CutRemoteHelper(address string) (helper, rest string) {
	if i := strings.Index(address, "::"); i >= 0 && !strings.ContainsAny(address[:i], "/@?#[") {
		helper, address = address[:i+2], address[i+2:]
	}
	return helper, webSlashes.ReplaceAllString(address, "$1//")
}

// What is decoded may come from an older novad, or be saved by one, with a login.
func decodeWithoutLogin(raw []byte, into any, address ...*string) error {
	err := json.Unmarshal(raw, into)
	for _, a := range address {
		*a = WithoutLogin(*a)
	}
	return err
}

func (p *Project) UnmarshalJSON(raw []byte) error {
	type plain Project
	return decodeWithoutLogin(raw, (*plain)(p), &p.RepoIdentity)
}

func (r *ProjectRepo) UnmarshalJSON(raw []byte) error {
	type plain ProjectRepo
	return decodeWithoutLogin(raw, (*plain)(r), &r.RemoteURL)
}

func (c *CheckoutInfo) UnmarshalJSON(raw []byte) error {
	type plain CheckoutInfo
	return decodeWithoutLogin(raw, (*plain)(c), &c.RemoteURL, &c.RepoIdentity)
}

func (r *ProjectInspectDirResult) UnmarshalJSON(raw []byte) error {
	type plain ProjectInspectDirResult
	return decodeWithoutLogin(raw, (*plain)(r), &r.RemoteURL)
}
