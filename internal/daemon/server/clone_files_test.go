package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// Nova clones into {dataDir}/clones by default, so the Files pane must be able
// to read a project there: on the hub, and through it on a remote host.
func TestFilesOfClonedProjectAreReadable(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hub, remote := startTestServer(t), startTestServer(t)
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	pair, err := newConnectedClient(t, remote, remote.Tokens().Full, protocol.ScopeFull).
		HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "remote", Transport: protocol.HostTransportDirect, Address: remote.URL(), PairCode: pair.Code,
	})
	if err != nil {
		t.Fatal(err)
	}
	var shot bytes.Buffer
	if err := png.Encode(&shot, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	repo := initTempGitRepo(t)

	for name, hostID := range map[string]string{"local": "", "remote": host.ID} {
		t.Run(name, func(t *testing.T) {
			var clone protocol.ProjectCloneResult
			if err := cli.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{HostID: hostID, RemoteURL: repo}, &clone); err != nil {
				t.Fatal(err)
			}
			const shotPath = ".nova/artifacts/thr_1/shot.png"
			abs := filepath.Join(clone.Path, filepath.FromSlash(shotPath))
			if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, shot.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}

			var list protocol.FSListResult
			if err := cli.Call(ctx, protocol.MethodFSList, protocol.FSListParams{HostID: hostID, RootPath: clone.Path, Depth: 4}, &list); err != nil {
				t.Fatalf("fs.list: %v", err)
			}
			for _, want := range []string{"README.md", shotPath} {
				if !slices.ContainsFunc(list.Entries, func(e protocol.FileEntry) bool { return e.Path == want }) {
					t.Errorf("fs.list has no %s: %+v", want, list.Entries)
				}
			}
			var text, img protocol.FileContent
			if err := cli.Call(ctx, protocol.MethodFSRead, protocol.FSReadParams{HostID: hostID, RootPath: clone.Path, RelPath: "README.md"}, &text); err != nil || text.Kind != "text" || text.Content == "" {
				t.Errorf("fs.read of text = %+v, %v", text, err)
			}
			if err := cli.Call(ctx, protocol.MethodFSRead, protocol.FSReadParams{HostID: hostID, RootPath: clone.Path, RelPath: shotPath}, &img); err != nil || img.Base64 != base64.StdEncoding.EncodeToString(shot.Bytes()) {
				t.Errorf("fs.read of image = %+v, %v", img, err)
			}
			var found protocol.SearchResult
			if err := cli.Call(ctx, protocol.MethodSearchFiles, protocol.SearchFilesParams{HostID: hostID, RootPath: clone.Path, Query: "readme"}, &found); err != nil || !slices.Contains(found.Files, "README.md") {
				t.Errorf("search.files = %+v, %v", found.Files, err)
			}
		})
	}
}
