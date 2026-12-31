package client

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
)

// HubRedirectError is a hub's redirect to an address that nobody chose. It isn't
// followed: a request to a hub can carry its token or a pairing code.
type HubRedirectError struct {
	From, To string // Without path and query, which may hold a secret.
}

func (e *HubRedirectError) Error() string {
	return fmt.Sprintf("%s redirects to %s, which is another address. Nova doesn't send your login there. If you trust that address, use it as the machine's address.", e.From, e.To)
}

// StayOnHub returns base with one rule more: a redirect may lead to another path
// on the hub, and from http to https on their usual ports, which is what a proxy
// in front of a hub does. Every client that sends a hub's token or a pairing
// code has to come from here.
func StayOnHub(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: defaultHubTimeout}
	}
	cp := *base
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := checkHubRedirect(via[len(via)-1].URL, req.URL); err != nil {
			return err
		}
		if base.CheckRedirect != nil {
			return base.CheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cp
}

func checkHubRedirect(from, to *url.URL) error {
	wasSecure, secure := strings.EqualFold(from.Scheme, "https"), strings.EqualFold(to.Scheme, "https")
	if wasSecure && !secure {
		return ErrHubTLSDowngrade
	}
	if sameHostName(from.Hostname(), to.Hostname()) {
		if wasSecure == secure && portOf(from) == portOf(to) || !wasSecure && secure && portOf(from) == "80" && portOf(to) == "443" {
			return nil
		}
	}
	return &HubRedirectError{From: originOf(from), To: originOf(to)}
}

// sameHostName ignores case, except in the zone of an IPv6 address, which names
// a network interface.
func sameHostName(a, b string) bool {
	a, zoneA, _ := strings.Cut(a, "%")
	b, zoneB, _ := strings.Cut(b, "%")
	return strings.EqualFold(a, b) && zoneA == zoneB
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

// originOf is u without its path and query, for a message.
func originOf(u *url.URL) string {
	if host := u.Hostname(); IsSSHAddress(host) {
		_, machine, _ := strings.Cut(host[:len(host)-len(sshDomain)], ".")
		return "ssh://" + machine
	}
	return u.Scheme + "://" + u.Host
}

// sshDomain is a domain that can't exist. Hosts in it are the ends of SSH tunnels,
// which only the hub's own transport reaches.
const sshDomain = ".ssh.invalid"

// IsSSHAddress reports whether host is the end of an SSH tunnel.
func IsSSHAddress(host string) bool { return strings.HasSuffix(strings.ToLower(host), sshDomain) }

// SSHAddress is the host for tunnels to an ssh target, below a name of their own.
// Messages show the machine from it.
func SSHAddress(target string) string {
	machine := target[strings.LastIndex(target, "@")+1:]
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, machine) + sshDomain
}

// shortHubURL is raw without its path and query, for a message.
func shortHubURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return originOf(u)
	}
	return "the hub"
}

// WhyUnreached says why a request didn't get through to a machine, without where
// that is. It is "" if err isn't about the connection.
func WhyUnreached(err error) string {
	var slow net.Error
	var name *net.DNSError
	var certificate *tls.CertificateVerificationError
	var moved *HubRedirectError
	switch {
	case errors.Is(err, ErrHubTLSDowngrade):
		return "it redirects to an unencrypted connection, which Nova refuses"
	case errors.As(err, &moved):
		return "it redirects to another address, which Nova refuses"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.As(err, &certificate):
		return "its certificate isn't valid"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &slow) && slow.Timeout():
		return "it timed out"
	case errors.As(err, &name):
		return "its name wasn't found"
	case IsTransportOrUnavailableError(err):
		return "the connection failed"
	}
	return ""
}

// HubRequestError is the error of a request to a hub without the paths and
// queries that net/http puts into it, of the request and of a redirect. They
// can hold a secret.
func HubRequestError(err error) error {
	if refused, ok := errors.AsType[*HubRedirectError](err); ok {
		return refused
	}
	if errors.Is(err, ErrHubTLSDowngrade) {
		return ErrHubTLSDowngrade
	}
	failed, ok := errors.AsType[*url.Error](err)
	if !ok {
		return err
	}
	clean := *failed
	clean.URL = shortHubURL(failed.URL)
	if strings.Contains(failed.Err.Error(), "Location header") {
		clean.Err = errors.New("it redirects to an invalid address")
	}
	return &clean
}

// A login or query may have quotes in it, so only what closes the text around an
// address stays.
var (
	urlLogin = regexp.MustCompile(`(\w://)[^\s/?#]*@`)
	urlQuery = regexp.MustCompile(`(\w://[^\s?#]*)[?#]\S*?(["'<>()\[\],.:;]*(?:\s|$))`)
)

// WithoutURLSecrets takes logins, queries and fragments, which can hold tokens,
// out of the URLs in text.
func WithoutURLSecrets(text string) string {
	return urlQuery.ReplaceAllString(urlLogin.ReplaceAllString(text, "$1"), "$1$2")
}
