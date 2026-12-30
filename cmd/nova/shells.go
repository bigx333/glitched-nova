package main

import (
	"context"
	"fmt"
	"io"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/terminals"
)

var _ terminals.Hub = (*clientBackend)(nil)

// OpenShell attaches to a shell of the hub's, or to a new one (terminals.Hub).
func (b *clientBackend) OpenShell(ctx context.Context, id string, p terminals.Place) (io.ReadWriteCloser, string, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, "", err
	}
	if id == "" {
		sess, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
			HostID: p.HostID, ThreadID: p.ThreadID, Cwd: p.Root, Cols: 120, Rows: 32,
		})
		if err != nil {
			return nil, "", fmt.Errorf("create terminal session: %w", err)
		}
		id = sess.ID
	}
	// Its size comes with the first layout.
	conn, err := cli.OpenTerminalConn(ctx, client.TerminalConnOptions{TerminalID: id})
	if err != nil {
		return nil, id, err // no nil *TerminalConn in the interface
	}
	return conn, id, nil
}
