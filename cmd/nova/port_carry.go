package main

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"

	"glitched-nova/internal/portcarry"
)

// CarryPort carries the port of a server on another machine over to this one
// (263): hostID is a host of the hub's, or "" for the hub itself.
func (b *clientBackend) CarryPort(ctx context.Context, hostID string, port int) (int, func(), error) {
	c, err := carryPort(ctx, b, hostID, port, portcarry.Listen)
	if err != nil {
		return 0, nil, err
	}
	return c.Port(), c.Close, nil
}

// GuardPort carries a web server's port over for one web view alone. address
// is where that has to go for a page, once each time.
func (b *clientBackend) GuardPort(ctx context.Context, hostID string, port int) (address func(page url.URL) string, stop func(), err error) {
	g, err := carryPort(ctx, b, hostID, port, portcarry.Guard)
	if err != nil {
		return nil, nil, err
	}
	return g.Address, g.Close, nil
}

func carryPort[T any](ctx context.Context, b *clientBackend, hostID string, port int,
	listen func(context.Context, int, func(context.Context) (net.Conn, error)) (T, error)) (T, error) {
	var none T
	cli, err := b.ready()
	if err != nil {
		return none, err
	}
	c, err := listen(ctx, port, func(ctx context.Context) (net.Conn, error) {
		ws, err := cli.DialPath(ctx, portcarry.Path(hostID, port))
		if err != nil {
			return nil, err
		}
		return portcarry.Conn(ctx, ws), nil
	})
	if err != nil {
		switch msg := err.Error(); {
		case strings.Contains(msg, "got 404"):
			err = errors.New("the Nova on that machine is too old for this. Update it, then try again")
		case strings.Contains(msg, "got 502"):
			err = errors.New("nothing answers at that port, or the machine can't be reached")
		}
		return none, err
	}
	return c, nil
}
