package workspace

import (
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
	text := secrets.Redact(err.Error(), mcpKeys(server))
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

// mcpKeys returns what may be secret in the configuration of server, by name.
func mcpKeys(server protocol.MCPServer) map[string]string {
	keys := make(map[string]string)
	add := func(name, value string) {
		keys[name] = value
		if esc := url.QueryEscape(value); esc != value {
			keys[name+" escaped"] = esc
		}
	}
	addURL := func(raw string) {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			return
		}
		add("URL user", u.User.Username())
		password, _ := u.User.Password()
		add("URL password", password)
		for name, values := range u.Query() {
			for _, v := range values {
				add("URL "+name, v)
			}
		}
	}
	for name, v := range server.Env {
		add(name, v)
	}
	for name, v := range server.Headers {
		add(name, v)
		if _, credentials, ok := strings.Cut(v, " "); ok { // "Bearer …"
			add(name+" value", strings.TrimSpace(credentials))
		}
	}
	addURL(server.URL)
	for i, arg := range server.Args {
		addURL(arg)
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
