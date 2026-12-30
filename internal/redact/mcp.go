package redact

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"glitched-nova/internal/protocol"
)

// keyArgument matches the name of an argument whose value is a secret.
var keyArgument = regexp.MustCompile(`(?i)key|token|secret|password`)

// The parts of an address that may be secret, as it is written: it may be only
// a part of an argument, or no valid address.
var (
	urlUser  = regexp.MustCompile(`://([^/?#\s:]*):?([^/?#\s]*)@`)
	urlQuery = regexp.MustCompile(`[?&]([^=&#\s]+)=([^&#\s]*)`)
)

// MCPAddress returns the command or the URL of server for the eye, with the name
// of each key in its place. Don't save it.
func MCPAddress(server protocol.MCPServer) string {
	address := server.URL
	if server.Command != "" {
		address = server.Command + " " + strings.Join(server.Args, " ")
	}
	return strings.TrimSpace(Text(address, MCPKeys(server)))
}

// MCPKeys returns what may be secret in the configuration of server, by name,
// also as a server may write it in an address or in JSON.
func MCPKeys(server protocol.MCPServer) map[string]string {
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
	addHeader := func(name, v string) {
		add(name, v)
		if _, credentials, ok := strings.Cut(v, " "); ok { // "Bearer …"
			add(name, strings.TrimSpace(credentials))
		}
	}
	for name, v := range server.Headers {
		addHeader(name, v)
	}
	addURL(server.URL)
	for i, arg := range server.Args {
		if strings.Contains(arg, "://") {
			addURL(arg)
		}
		header, isHeader := strings.CutPrefix(arg, "--header=")
		if isHeader || i > 0 && (server.Args[i-1] == "--header" || server.Args[i-1] == "-H") {
			name, v, _ := strings.Cut(header, ":")
			addHeader(strings.TrimSpace(name), strings.TrimSpace(v))
			continue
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
