package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// HubRedirectError is a hub's redirect to an address that nobody chose. It isn't
// followed: a request to a hub can carry its token or a pairing code.
type HubRedirectError struct {
	From, To string // Without path and query, which may hold a secret.
}

func (e *HubRedirectError) Error() string {
	return fmt.Sprintf("%s redirects to %s, which is another address. Nova doesn't send your login there. If you trust that address, use it as the machine's address.", e.From, e.To)
}

// StayOnHub returns base with one rule more for redirects: they may lead to
// another path on the hub, and from http to https on the same host name, which
// is what a proxy in front of a hub does. Every client that sends a hub's token
// or a pairing code has to come from here.
func StayOnHub(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: defaultHubTimeout}
	}
	cp := *base
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := checkHubRedirect(via[0].URL, via[len(via)-1].URL, req.URL); err != nil {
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

// checkHubRedirect judges a redirect from last to to, of a request that was made
// to first.
func checkHubRedirect(first, last, to *url.URL) error {
	secure := strings.EqualFold(to.Scheme, "https")
	if strings.EqualFold(last.Scheme, "https") && !secure {
		return ErrHubTLSDowngrade
	}
	upgraded := secure && strings.EqualFold(first.Scheme, "http")
	if strings.EqualFold(first.Hostname(), to.Hostname()) && (upgraded || portOf(first) == portOf(to)) {
		return nil
	}
	return &HubRedirectError{From: first.Scheme + "://" + first.Host, To: to.Scheme + "://" + to.Host}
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

// PlainRedirectError returns the refused redirect in err by itself, as the text
// around it has the full address that the hub named. Other errors stay.
func PlainRedirectError(err error) error {
	if refused, ok := errors.AsType[*HubRedirectError](err); ok {
		return refused
	}
	return err
}
