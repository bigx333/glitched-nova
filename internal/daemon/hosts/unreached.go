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

// unreachedError is a call that didn't get through to a machine. Users and agents
// read its text, so that doesn't say how the hub reaches the machine. Everything
// else about it is as in the error it wraps.
type unreachedError struct {
	error
	text string
}

func (e *unreachedError) Error() string { return e.text }
func (e *unreachedError) Unwrap() error { return e.error }

// unreached is err for whoever wanted to reach host. The log has the
// full text, without logins and queries.
func unreached(host protocol.Host, err error) error {
	var known *unreachedError
	var answer *protocol.RPCError
	if err == nil || errors.As(err, &known) || errors.As(err, &answer) || errors.Is(err, context.Canceled) || errors.Is(err, ErrManagerClosed) {
		return err
	}
	slog.Warn("machine not reached", "host", host.ID, "err", client.WithoutURLSecrets(err.Error()))
	name := cmp.Or(strings.TrimSpace(host.Name), strings.TrimSpace(host.Hostname), host.ID)
	if errors.Is(err, ErrHostIdentityMismatch) {
		return &unreachedError{err, name + " answers as another machine than the one that was added, so the hub refuses to connect. If that is right, remove it and add it again"}
	}
	text := name + " can't be reached from the hub"
	if why := client.WhyUnreached(err); why != "" {
		text += ": " + why
	}
	return &unreachedError{err, text}
}
