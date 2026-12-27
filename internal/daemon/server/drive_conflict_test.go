package server_test

import (
	"errors"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestDriveWriteReplacesOnlyTheVersionItWasMadeFrom(t *testing.T) {
	ctx := t.Context()
	srv := startTestServer(t)
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	var vol protocol.DriveVolume
	if err := user.Call(ctx, protocol.MethodDriveVolumeCreate, protocol.DriveVolumeCreateParams{Scope: protocol.DriveScopeUser, Name: "Notes"}, &vol); err != nil {
		t.Fatal(err)
	}
	write := func(text string, base *string) (protocol.DriveEntry, error) {
		var e protocol.DriveEntry
		err := user.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{VolumeID: vol.ID, Path: "a.md", Content: text, BaseSHA256: base}, &e)
		return e, err
	}
	isConflict := func(err error) bool {
		var rpcErr *protocol.RPCError
		return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict
	}
	first, err := write("one", new(string))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := write("again", new(string)); !isConflict(err) {
		t.Errorf("a new file over one that is there: %v", err)
	}
	if _, err := write("agent", &first.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := write("user", &first.SHA256); !isConflict(err) {
		t.Errorf("an edit of an older version: %v", err)
	}
	if _, err := write("user", nil); err != nil {
		t.Errorf("replacing on purpose: %v", err)
	}
}
