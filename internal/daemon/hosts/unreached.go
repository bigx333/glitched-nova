package hosts

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strings"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

// unreachedError is a failure on the way to a machine. Users and agents read its
// text, so that doesn't say how the hub reaches the machine. Everything else
// about it is as in the error it wraps. Only what fails there becomes one: not
// the machine's answer, nor what goes wrong on the hub.
type unreachedError struct {
	error
	text   string
	logged bool
}

func (e *unreachedError) Error() string { return e.text }
func (e *unreachedError) Unwrap() error { return e.error }

// unreached is err, a failure on the way to host, for whoever wanted to go there.
func unreached(host protocol.Host, err error) *unreachedError {
	if errors.Is(err, context.Canceled) { // By the caller, or as nobody waits any more.
		return &unreachedError{err, context.Canceled.Error(), true}
	}
	name := cmp.Or(strings.TrimSpace(host.Name), strings.TrimSpace(host.Hostname), host.ID)
	text := name + " can't be reached from the hub"
	if errors.Is(err, ErrHostIdentityMismatch) {
		text = name + " answers as another machine than the one that was added, so the hub refuses to connect. If that is right, remove it and add it again"
	} else if why := client.WhyUnreached(err); why != "" {
		text += ": " + why
	} else if host.Kind != protocol.HostKindSandbox { // Which has no full text there.
		text += ". Settings > Machines & sandboxes shows why"
	}
	return &unreachedError{err, text, false}
}

// log writes the full text to the hub's log once, without logins and queries.
func (e *unreachedError) log(hostID string) {
	if !e.logged {
		e.logged = true
		slog.Warn("machine not reached", "host", hostID, "err", client.WithoutURLSecrets(e.error.Error()))
	}
}

// fullError is err for the machine's settings, where the user looks for the cause.
func fullError(err error) error {
	if u, ok := errors.AsType[*unreachedError](err); ok {
		return u.error
	}
	return err
}
