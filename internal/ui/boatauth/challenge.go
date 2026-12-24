// Package boatauth handles the handoff from Nova to the Boat sign-in page
// on desktop and mobile. The hub owns the sign-in attempt and polls Boat.
package boatauth

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

func ValidEmail(email string) bool {
	user, domain, ok := strings.Cut(strings.TrimSpace(email), "@")
	return ok && user != "" && !strings.ContainsAny(domain, "@ \t\r\n") && !strings.ContainsAny(user, " \t\r\n") &&
		strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}

// FlowError ignores late failures from an earlier attempt and the previous
// session's revoked status while a new code is pending.
func FlowError(cred protocol.SandboxCredentialStatus, flowID uint64) string {
	if flowID != 0 && cred.OAuthFlowID > flowID {
		return "A newer Boat sign-in replaced this one. Start again to continue."
	}
	if !cred.OAuthPending && (flowID == 0 || flowID == cred.OAuthFlowID) {
		return cred.OAuthError
	}
	return ""
}

type Challenge struct {
	Code      string
	URL       string
	ExpiresAt *time.Time
	Opened    *ui.Signal[bool]
	Copied    *ui.Signal[bool]
	Error     *ui.Signal[string]
}

func NewChallenge(res protocol.SandboxOAuthStatusResult) *Challenge {
	url := res.VerificationURI
	if url == "" {
		url = res.AuthURL
	}
	return &Challenge{
		Code: strings.TrimSpace(res.UserCode), URL: url, ExpiresAt: res.CodeExpiresAt,
		Opened: ui.NewSignal(false), Copied: ui.NewSignal(false), Error: ui.NewSignal(""),
	}
}

func (ch *Challenge) DisplayCode() string {
	if len(ch.Code) == 6 {
		return ch.Code[:3] + " " + ch.Code[3:]
	}
	return ch.Code
}

func (ch *Challenge) shouldCopy() bool {
	return ch.Code != "" && !ch.Opened.Get() && ch.Error.Get() == ""
}

func (ch *Challenge) ActionLabel() string {
	switch {
	case ch.Opened.Get():
		return "Reopen sign-in page"
	case ch.shouldCopy():
		return "Copy code & open browser"
	default:
		return "Open sign-in page"
	}
}

// Continue copies only on the first handoff. Reopening the browser must
// leave anything the user copied in the meantime alone.
func (ch *Challenge) Continue(current *ui.Signal[*Challenge]) {
	if current.Peek() != ch {
		return
	}
	if ui.Untrack(ch.shouldCopy) {
		ch.Copy(func() {
			if current.Peek() == ch {
				ch.open()
			}
		})
		return
	}
	ch.open()
}

func (ch *Challenge) open() {
	ui.Current().OpenURLThen(ch.URL, func(err error) {
		if err != nil {
			ch.Error.Set("Couldn’t open your browser. Check your default browser and try again.")
			return
		}
		ch.Error.Set("")
		ch.Opened.Set(true)
	})
}

func (ch *Challenge) Copy(then func()) {
	c := ui.Current()
	c.WriteClipboardThen(ch.Code, func(err error) {
		if err != nil {
			ch.Error.Set("Couldn’t copy the code. Enter it by hand on the sign-in page.")
			return
		}
		ch.Error.Set("")
		ch.Copied.Set(true)
		c.After(2*time.Second, func() { ch.Copied.Set(false) })
		if then != nil {
			then()
		}
	})
}
