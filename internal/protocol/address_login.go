package protocol

import (
	"encoding/json"
	"regexp"
	"strings"
)

// addressLogin matches an address up to its host. Its last form is a password
// with a "/" in it, which must not look like a port and a path.
var addressLogin = regexp.MustCompile(`^((?i:remote:\s*)?(?:[\w-]+::)?([A-Za-z][A-Za-z0-9+.-]*)://)([^/?#:@\[]*)(?:[^/?#]*|:\d*[^\d/?#@].*?)@`)

// webQuery matches a web address with a query or fragment. Elsewhere "?" and "#"
// are part of the path.
var webQuery = regexp.MustCompile(`^((?i:remote:\s*)?(?:[\w-]+::)?(?i:https?)://[^?#]*)[?#].*`)

// WithoutLogin returns the address of a repository without the user name and
// password or token in it. A web address also loses its query and fragment, which
// can hold one. The user of an ssh address stays: git needs it, and it is no secret.
func WithoutLogin(address string) string {
	if m := addressLogin.FindStringSubmatch(address); m != nil {
		if strings.Contains(strings.ToLower(m[2]), "ssh") {
			m[1] += m[3] + "@"
		}
		address = m[1] + address[len(m[0]):]
	}
	return webQuery.ReplaceAllString(address, "$1")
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
