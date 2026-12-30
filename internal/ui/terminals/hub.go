package terminals

import (
	"context"
	"io"
)

// Place is where a new shell starts.
type Place struct {
	HostID   string // "" for the hub's own machine
	ThreadID string // of the thread it belongs to, if any
	Root     string // its folder, or "" for the user's home there
}

// Hub is a state.Backend that can open shells. Use the one of
// AppState.PinHub: a shell stays with the hub it was opened on.
type Hub interface {
	// OpenShell attaches to the shell id, or to a new one at p for "". The ID
	// it returns is set even if it fails, once there is a shell.
	OpenShell(ctx context.Context, id string, p Place) (io.ReadWriteCloser, string, error)
}
