package main

import (
	"context"
	"errors"
	"net"
	"strings"

	"glitched-nova/internal/portcarry"
)

// CarryPort carries the port of a server on another machine over to this one
// (263): hostID is a host of the hub's, or "" for the hub itself.
func (b *clientBackend) CarryPort(ctx context.Context, hostID string, port int) (int, func(), error) {
	cli, err := b.ready()
	if err != nil {
		return 0, nil, err
	}
	c, err := portcarry.Listen(ctx, port, func(ctx context.Context) (net.Conn, error) {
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
		return 0, nil, err
	}
	return c.Port(), c.Close, nil
}
