package workspace

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

// keyArgument matches the name of an argument whose value is a secret.
var keyArgument = regexp.MustCompile(`(?i)key|token|secret|password`)

// withoutKeys hides the keys of server in err. A server may repeat them in its
// stderr or its answer, and the text is stored and shown in the apps.
func withoutKeys(server protocol.MCPServer, err error) error {
	if err == nil {
		return nil
	}
	text := secrets.RedactCut(err.Error(), mcpKeys(server))
	if text == err.Error() {
		return err
	}
	return &cleanError{text, err}
}

// cleanError says text for err.
type cleanError struct {
	text string
	err  error
}

func (e *cleanError) Error() string { return e.text }
func (e *cleanError) Unwrap() error { return e.err }

// The parts of an address that may be secret, as it is written: it may be only
// a part of an argument, or no valid address.
var (
	urlUser  = regexp.MustCompile(`://([^/?#\s:]*):?([^/?#\s]*)@`)
	urlQuery = regexp.MustCompile(`[?&]([^=&#\s]+)=([^&#\s]*)`)
)

// mcpKeys returns what may be secret in the configuration of server, by name,
// also as a server may write it in an address or in JSON.
func mcpKeys(server protocol.MCPServer) map[string]string {
	keys := make(map[string]string)
	add := func(name, value string) {
		html, _ := json.Marshal(value) // "&" as \u0026
		inHTML := string(html[1 : len(html)-1])
		inJSON := strings.NewReplacer(`\u0026`, "&", `\u003c`, "<", `\u003e`, ">").Replace(inHTML)
		slashes := strings.NewReplacer("/", `\/`)
		for _, v := range []string{value, url.QueryEscape(value), url.PathEscape(value), url.User(value).String(), inHTML, inJSON, slashes.Replace(inHTML), slashes.Replace(inJSON)} {
			as := name
			for n := 2; keys[as] != "" && keys[as] != v; n++ {
				as = fmt.Sprintf("%s %d", name, n)
			}
			keys[as] = v
		}
	}
	addURL := func(text string) {
		addPart := func(name, v string) {
			add(name, v)
			if plain, err := url.QueryUnescape(v); err == nil {
				add(name, plain)
			}
			if plain, err := url.PathUnescape(v); err == nil {
				add(name, plain)
			}
		}
		for _, m := range urlUser.FindAllStringSubmatch(text, -1) {
			addPart("URL user", m[1])
			addPart("URL password", m[2])
		}
		for _, m := range urlQuery.FindAllStringSubmatch(text, -1) {
			addPart(m[1], m[2])
		}
	}
	for name, v := range server.Env {
		add(name, v)
	}
	for name, v := range server.Headers {
		add(name, v)
		if _, credentials, ok := strings.Cut(v, " "); ok { // "Bearer …"
			add(name, strings.TrimSpace(credentials))
		}
	}
	addURL(server.URL)
	for i, arg := range server.Args {
		if strings.Contains(arg, "://") {
			addURL(arg)
		}
		name, v, ok := strings.Cut(arg, "=")
		if !ok && strings.HasPrefix(arg, "-") && i+1 < len(server.Args) {
			v = server.Args[i+1]
		}
		if keyArgument.MatchString(name) {
			add(strings.TrimLeft(name, "-"), v)
		}
	}
	return keys
}

// maxMCPError is how much of a server's own words goes into an error.
const maxMCPError = 16 << 10

// cutMCPError shortens what a server said, with "..." for the rest, which tells
// withoutKeys that the cut may have gone through a key.
func cutMCPError(said []byte) string {
	if len(said) >= maxMCPError {
		return string(said[:maxMCPError]) + "..."
	}
	return strings.TrimSpace(string(said))
}
