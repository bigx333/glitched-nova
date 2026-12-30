package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// TestHelperMCPStdioServer acts as a real subprocess stdio MCP server when invoked
// with NOVA_TEST_MCP_STDIO=1 by TestMCPHostStdioAndHTTPSSE.
func TestHelperMCPStdioServer(t *testing.T) {
	if os.Getenv("NOVA_TEST_MCP_STDIO") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		if len(req.ID) == 0 {
			continue // notification
		}
		var resp map[string]any
		switch req.Method {
		case "initialize":
			resp = map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"protocolVersion": mcpProtocolVersion,
					"serverInfo":      map[string]any{"name": "fake-stdio-mcp", "version": "1.0.0"},
					"instructions":    "Use echo_tool to echo text.",
				},
			}
		case "tools/list":
			resp = map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "echo_tool",
							"description": "Echoes message back",
							"inputSchema": map[string]any{"type": "object"},
							"annotations": map[string]any{"readOnlyHint": true},
						},
					},
				},
			}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			msg, _ := p.Arguments["message"].(string)
			resp = map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": "echo:" + msg},
					},
					"isError": false,
				},
			}
		default:
			resp = map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			}
		}
		out, _ := json.Marshal(resp)
		fmt.Println(string(out))
	}
	os.Exit(0)
}

func TestFSPathJailTraversalOptimisticSHAAndFIFO(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	dataDir := filepath.Join(root, ".nova-data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "escape-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wfs := NewFS(WithDataDir(dataDir))
	ctx := context.Background()

	// Normal CRUD + optimistic SHA check.
	if err := wfs.Mkdir(ctx, root, "src/sub"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	wr, err := wfs.WriteFile(ctx, root, "src/sub/hello.txt", "line1\nline2\n", "")
	if err != nil || wr.SHA256 == "" {
		t.Fatalf("WriteFile: %+v err=%v", wr, err)
	}
	rc, err := wfs.ReadFile(ctx, root, "src/sub/hello.txt", 0)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if rc.Kind != "text" || rc.Content != "line1\nline2\n" || rc.TotalLines != 2 || rc.SHA256 != wr.SHA256 {
		t.Fatalf("unexpected FileContent: %+v", rc)
	}

	// Wrong expectedSHA must fail with ErrConflict.
	if _, err := wfs.WriteFile(ctx, root, "src/sub/hello.txt", "conflict", "0000000000000000"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// Matching expectedSHA succeeds.
	wr2, err := wfs.WriteFile(ctx, root, "src/sub/hello.txt", "updated\n", wr.SHA256)
	if err != nil || wr2.SHA256 == wr.SHA256 {
		t.Fatalf("expected updated WriteFile, got %+v err=%v", wr2, err)
	}

	// Binary read returns kind="binary" with base64.
	pngHeader := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x01}
	if err := os.WriteFile(filepath.Join(root, "icon.png"), pngHeader, 0o644); err != nil {
		t.Fatal(err)
	}
	binRes, err := wfs.ReadFile(ctx, root, "icon.png", 0)
	if err != nil || binRes.Kind != "binary" || binRes.Base64 == "" {
		t.Fatalf("expected binary read, got %+v err=%v", binRes, err)
	}

	// Cursor .mdc rule files are text even on hosts whose MIME database maps
	// .mdc to KDE raw camera images.
	if err := os.MkdirAll(filepath.Join(root, ".cursor", "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cursor", "rules", "safety.mdc"), []byte("Never force push main."), 0o644); err != nil {
		t.Fatal(err)
	}
	mdcRes, err := wfs.ReadFile(ctx, root, ".cursor/rules/safety.mdc", 0)
	if err != nil || mdcRes.Kind != "text" || mdcRes.Content != "Never force push main." {
		t.Fatalf("expected .mdc text read, got %+v err=%v", mdcRes, err)
	}

	// Rewriting an existing executable preserves its permission bits.
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(root, "tool.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, "tool.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := wfs.WriteFile(ctx, root, "tool.sh", "#!/bin/sh\nexit 1\n", ""); err != nil {
			t.Fatalf("WriteFile executable: %v", err)
		}
		info, err := os.Stat(filepath.Join(root, "tool.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o755 {
			t.Fatalf("expected mode 0755 after atomic rewrite, got %#o", got)
		}
	}

	// Path traversal, symlink escape, .git, GIT~1, UNC, and dataDir must all be rejected.
	badPaths := []struct {
		rel     string
		wantErr error
	}{
		{"../outside/secret.txt", ErrPathEscape},
		{"escape-link", ErrPathEscape},
		{".git/HEAD", ErrForbiddenPath},
		{".GIT/HEAD", ErrForbiddenPath},
		{"GIT~1/config", ErrForbiddenPath},
		{"//evil-host/share/file", ErrForbiddenPath},
		{".nova-data/state.db", ErrForbiddenPath},
	}
	for _, tc := range badPaths {
		if _, err := wfs.ReadFile(ctx, root, tc.rel, 0); !errors.Is(err, tc.wantErr) {
			t.Errorf("ReadFile(%q): expected %v, got %v", tc.rel, tc.wantErr, err)
		}
	}

	// ListEntries must hide .git and daemon dataDir.
	entries, err := wfs.ListEntries(ctx, root, "", 2)
	if err != nil {
		t.Fatalf("ListEntries: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Path, ".git") || strings.Contains(e.Path, ".nova-data") {
			t.Fatalf("ListEntries leaked forbidden entry: %+v", e)
		}
	}

	// FIFO non-blocking check on Unix: reading a named pipe must NOT hang!
	if runtime.GOOS != "windows" {
		fifoPath := filepath.Join(root, "pipe.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			_, rErr := wfs.ReadFile(ctx, root, "pipe.fifo", 0)
			done <- rErr
		}()
		select {
		case rErr := <-done:
			if !errors.Is(rErr, ErrNotRegularFile) {
				t.Fatalf("expected ErrNotRegularFile on FIFO, got %v", rErr)
			}
		case <-time.After(1 * time.Second):
			t.Fatalf("ReadFile hung on FIFO named pipe!")
		}
	}

	// Rename & DeleteFile.
	if err := wfs.Rename(ctx, root, "src/sub/hello.txt", "src/sub/renamed.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := wfs.DeleteFile(ctx, root, "src/sub/renamed.txt"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
}

func TestFSScratchAndManagedWorktreeAllowedAndJailed(t *testing.T) {
	dataDir := t.TempDir()
	scratchRoot := filepath.Join(dataDir, "scratch", "scratch-abc")
	otherScratch := filepath.Join(dataDir, "scratch", "other")
	worktreeRoot := filepath.Join(dataDir, "worktrees", "repo", "wt-1")
	cloneRoot := filepath.Join(dataDir, "clones", "repo")
	secretsDir := filepath.Join(dataDir, "secrets")

	for _, d := range []string{scratchRoot, otherScratch, worktreeRoot, cloneRoot, secretsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.db"), []byte("sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherScratch, "secret.txt"), []byte("other-scratch"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "token"), []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink escape attempts inside scratch-abc pointing to daemon state and sibling scratch.
	if err := os.Symlink(filepath.Join(dataDir, "state.db"), filepath.Join(scratchRoot, "link-state")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(otherScratch, "secret.txt"), filepath.Join(scratchRoot, "link-other")); err != nil {
		t.Fatal(err)
	}

	wfs := NewFS(WithDataDir(dataDir))
	ctx := context.Background()

	// {dataDir}/scratch/<slug>, {dataDir}/worktrees/<repo>/<slug> and {dataDir}/clones/<repo> must allow full CRUD & tree listing.
	for _, tc := range []struct {
		name string
		root string
	}{
		{"scratch", scratchRoot},
		{"worktree", worktreeRoot},
		{"clone", cloneRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := wfs.Mkdir(ctx, tc.root, "nested/dir"); err != nil {
				t.Fatalf("Mkdir: %v", err)
			}
			wr, err := wfs.WriteFile(ctx, tc.root, "nested/dir/notes.md", "hello\nworld\n", "")
			if err != nil || wr.SHA256 == "" {
				t.Fatalf("WriteFile: %+v err=%v", wr, err)
			}
			rc, err := wfs.ReadFile(ctx, tc.root, "nested/dir/notes.md", 0)
			if err != nil || rc.Content != "hello\nworld\n" {
				t.Fatalf("ReadFile: %+v err=%v", rc, err)
			}
			entries, err := wfs.ListEntries(ctx, tc.root, "", 3)
			if err != nil {
				t.Fatalf("ListEntries: %v", err)
			}
			found := false
			for _, e := range entries {
				if e.Path == "nested/dir/notes.md" {
					found = true
				}
				if e.Name == "link-state" || e.Name == "link-other" {
					t.Fatalf("ListEntries leaked escaping symlink: %+v", e)
				}
			}
			if !found {
				t.Fatalf("ListEntries missing nested/dir/notes.md: %+v", entries)
			}
			if err := wfs.DeleteFile(ctx, tc.root, "nested/dir/notes.md"); err != nil {
				t.Fatalf("DeleteFile: %v", err)
			}
		})
	}

	// Escapes from scratch-abc to sibling scratch or daemon state must fail with ErrPathEscape.
	for _, rel := range []string{"../other/secret.txt", "../../state.db", "link-state", "link-other"} {
		if _, err := wfs.ReadFile(ctx, scratchRoot, rel, 0); !errors.Is(err, ErrPathEscape) {
			t.Errorf("ReadFile(scratchRoot, %q): expected ErrPathEscape, got %v", rel, err)
		}
	}

	// Forbidden roots under dataDir must still fail with ErrForbiddenPath.
	forbiddenRoots := []string{
		dataDir,
		filepath.Join(dataDir, "scratch"),
		filepath.Join(dataDir, "worktrees"),
		filepath.Join(dataDir, "worktrees", "repo"),
		filepath.Join(dataDir, "clones"),
		secretsDir,
	}
	for _, badRoot := range forbiddenRoots {
		if _, err := wfs.ListEntries(ctx, badRoot, "", 2); !errors.Is(err, ErrForbiddenPath) {
			t.Errorf("ListEntries(%q): expected ErrForbiddenPath, got %v", badRoot, err)
		}
	}
	if _, err := wfs.ReadFile(ctx, filepath.Join(dataDir, "scratch"), "other/secret.txt", 0); !errors.Is(err, ErrForbiddenPath) {
		t.Errorf("ReadFile(dataDir/scratch, other/secret.txt): expected ErrForbiddenPath, got %v", err)
	}
}

// The guard protects the hub's secrets: opening one clone must open nothing
// else in the data directory, by its path, through "..", or through a link.
func TestManagedCloneOpensNothingElseInDataDir(t *testing.T) {
	dataDir := t.TempDir()
	clone := filepath.Join(dataDir, ClonesDirName, "repo")
	const secret = "NOVA_SENTINEL"
	// Paths in dataDir, each a file with the secret.
	private := []string{
		"remote-token",
		"ipc-token",
		"nova.sqlite",
		"nova.sqlite-wal",
		"nova.sqlite-shm",
		"secrets/thr_1/env",
		"visuals/vis_1/index.html",
		"clones/other/private.txt",
	}
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(secret), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		t.Helper()
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range private {
		write(filepath.Join(dataDir, filepath.FromSlash(rel)))
	}
	write(filepath.Join(clone, "main.go"))
	write(filepath.Join(clone, ".git", "config"))
	write(filepath.Join(clone, ".git", "hooks", "x"))

	wfs := NewFS(WithDataDir(dataDir))
	search := NewSearchService(WithSearchDataDir(dataDir))
	ctx := context.Background()
	// refused checks that no operation reaches root/rel.
	refused := func(root, rel string, want error) {
		t.Helper()
		check := func(op string, err error) {
			t.Helper()
			if !errors.Is(err, want) {
				t.Errorf("%s(%q, %q) = %v, want %v", op, root, rel, err, want)
			}
		}
		_, err := wfs.ReadFile(ctx, root, rel, 0)
		check("ReadFile", err)
		_, err = wfs.ListEntries(ctx, root, rel, 1)
		check("ListEntries", err)
		_, err = wfs.Stat(ctx, root, rel)
		check("Stat", err)
		_, err = wfs.WriteFile(ctx, root, rel, "overwritten", "")
		check("WriteFile", err)
		check("Mkdir", wfs.Mkdir(ctx, root, rel))
		check("DeleteFile", wfs.DeleteFile(ctx, root, rel))
	}

	if fc, err := wfs.ReadFile(ctx, clone, "main.go", 0); err != nil || fc.Content != secret {
		t.Fatalf("ReadFile in the clone = %+v, %v", fc, err)
	}

	// As the root itself, or through a link among the clones.
	link(filepath.Join(dataDir, "secrets"), filepath.Join(dataDir, ClonesDirName, "to-secrets"))
	link(dataDir, filepath.Join(dataDir, ClonesDirName, "to-data"))
	for _, root := range []string{"", ClonesDirName, "secrets", "secrets/thr_1", "visuals", "visuals/vis_1", "clones/to-secrets", "clones/to-data", "clones/repo/..", "clones/repo/../../secrets", "clones/repo/.git", "clones/repo/.git/hooks"} {
		abs := dataDir + "/" + root // not joined, which would drop the ".."
		refused(abs, "x", ErrForbiddenPath)
		if _, err := wfs.ListEntries(ctx, abs, "", 4); !errors.Is(err, ErrForbiddenPath) {
			t.Errorf("ListEntries(%q) = %v, want ErrForbiddenPath", abs, err)
		}
		if res, err := search.SearchContent(ctx, protocol.SearchContentParams{RootPath: abs, Query: secret}); !errors.Is(err, ErrForbiddenPath) {
			t.Errorf("SearchContent(%q) = %+v, %v, want ErrForbiddenPath", abs, res.Matches, err)
		}
	}

	// From a root above the data directory, which would span the clones.
	above, inData := filepath.Dir(dataDir), filepath.Base(dataDir)+"/"
	refused(above, inData+"clones/repo/main.go", ErrForbiddenPath)
	write(filepath.Join(dataDir, "scratch", "one", "x"))
	link(filepath.Join(dataDir, "scratch", "one"), filepath.Join(clone, "to-scratch"))
	refused(above, inData+"clones/repo/to-scratch/x", ErrForbiddenPath)
	if err := wfs.Rename(ctx, above, inData+"clones/repo/main.go", inData+"clones/other/main.go"); !errors.Is(err, ErrForbiddenPath) {
		t.Errorf("Rename between clones = %v, want ErrForbiddenPath", err)
	}

	// From inside the clone.
	for i, rel := range private {
		refused(clone, "../../"+rel, ErrPathEscape)
		file, dir := fmt.Sprintf("link-%d", i), fmt.Sprintf("dir-%d", i)
		target := filepath.Join(dataDir, filepath.FromSlash(rel))
		link(target, filepath.Join(clone, file))
		link(filepath.Dir(target), filepath.Join(clone, dir))
		refused(clone, file, ErrPathEscape)
		refused(clone, dir+"/"+filepath.Base(target), ErrPathEscape)
	}
	for _, rel := range []string{".git", ".git/config", ".GIT/config", "GIT~1/config"} {
		refused(clone, rel, ErrForbiddenPath)
	}

	// Neither the tree nor a search shows any of them.
	entries, err := wfs.ListEntries(ctx, clone, "", 5)
	if err != nil || len(entries) != 1 || entries[0].Path != "main.go" {
		t.Errorf("ListEntries(clone) = %+v, %v, want main.go only", entries, err)
	}
	res, err := search.SearchContent(ctx, protocol.SearchContentParams{RootPath: clone, Query: secret, Globs: []string{"main.go", ".git/**"}})
	if err != nil || len(res.Matches) != 1 || res.Matches[0].Path != "main.go" {
		t.Errorf("SearchContent(clone) = %+v, %v, want main.go only", res.Matches, err)
	}
	for _, rel := range private {
		if got, err := os.ReadFile(filepath.Join(dataDir, filepath.FromSlash(rel))); err != nil || string(got) != secret {
			t.Errorf("%s was changed: %q, %v", rel, got, err)
		}
	}
}

// A relative root counts from the daemon's working directory, which can be its
// data directory, and must meet the same guard as the absolute one.
func TestRelativeRootsMeetDataDirGuard(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(dataDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("NOVA_SENTINEL"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("remote-token")
	write("secrets/env")
	write("clones/repo/main.go")
	if err := os.Symlink(filepath.Join(dataDir, "clones"), filepath.Join(dataDir, "clones/repo/link")); err != nil {
		t.Fatal(err)
	}
	// The working directory is a link to the data directory, as $PWD can say.
	cwd := dataDir + "-link"
	if err := os.Symlink(dataDir, cwd); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	ctx := context.Background()
	for _, configured := range []string{dataDir, "."} {
		wfs := NewFS(WithDataDir(configured))
		search := NewSearchService(WithSearchDataDir(configured))
		check := func(op, root string, err error) {
			t.Helper()
			if !errors.Is(err, ErrForbiddenPath) {
				t.Errorf("data dir %q: %s from root %q = %v, want ErrForbiddenPath", configured, op, root, err)
			}
		}
		for _, tc := range []struct{ root, rel string }{
			{"secrets", "env"},
			{"clones/../secrets", "env"},
			{"../data/secrets", "env"},
			{".", "remote-token"},
			{"clones/repo/link/../secrets", "env"},
		} {
			_, err := wfs.ReadFile(ctx, tc.root, tc.rel, 0)
			check("ReadFile", tc.root, err)
			_, err = wfs.ListEntries(ctx, tc.root, "", 1)
			check("ListEntries", tc.root, err)
			_, err = wfs.Stat(ctx, tc.root, tc.rel)
			check("Stat", tc.root, err)
			_, err = wfs.CreateFile(ctx, tc.root, "new", "x")
			check("CreateFile", tc.root, err)
			_, err = wfs.WriteFile(ctx, tc.root, "new", "x", "")
			check("WriteFile", tc.root, err)
			check("Mkdir", tc.root, wfs.Mkdir(ctx, tc.root, "dir"))
			check("Rename", tc.root, wfs.Rename(ctx, tc.root, tc.rel, "moved"))
			check("DeleteFile", tc.root, wfs.DeleteFile(ctx, tc.root, tc.rel))
			_, err = search.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: tc.root})
			check("SearchFiles", tc.root, err)
			_, err = search.SearchContent(ctx, protocol.SearchContentParams{RootPath: tc.root, Query: "NOVA"})
			check("SearchContent", tc.root, err)
		}
		// No root is not the working directory.
		if entries, err := wfs.ListEntries(ctx, "", "", 1); err == nil {
			t.Errorf("ListEntries without a root = %+v", entries)
		}
		if fc, err := wfs.ReadFile(ctx, "", "remote-token", 0); err == nil {
			t.Errorf("ReadFile without a root = %+v", fc)
		}
		if fc, err := wfs.ReadFile(ctx, "clones/repo", "main.go", 0); err != nil || fc.Content != "NOVA_SENTINEL" {
			t.Errorf("ReadFile in a clone by a relative root = %+v, %v", fc, err)
		}
	}
}

func TestFsWatchHubDebouncedHeadlessNotifications(t *testing.T) {
	root := t.TempDir()
	hub := NewFsWatchHub(
		WithWatchDebounce(40*time.Millisecond),
		WithWatchMaxBurst(200*time.Millisecond),
		WithWatchScanInterval(25*time.Millisecond),
	)
	defer hub.Close()

	sub1, err := hub.Watch(root)
	if err != nil {
		t.Fatalf("Watch #1: %v", err)
	}
	defer sub1.Close()

	sub2, err := hub.Watch(root)
	if err != nil {
		t.Fatalf("Watch #2: %v", err)
	}
	defer sub2.Close()

	if hub.WatchedRootCount() != 1 {
		t.Fatalf("expected shared watch root count 1, got %d", hub.WatchedRootCount())
	}

	if err := os.WriteFile(filepath.Join(root, "changed.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case delta := <-sub1.Events():
		found := false
		for _, p := range delta.Paths {
			if p == "changed.go" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected changed.go in FSChangeDelta, got %+v", delta)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for FSChangeDelta on sub1")
	}

	select {
	case delta := <-sub2.Events():
		if len(delta.Paths) == 0 {
			t.Fatalf("expected non-empty delta on sub2")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for FSChangeDelta on sub2")
	}
}

// What Nova writes itself is reported even before the first scan has seen it.
func TestFsWatchHubReportsNotifyBeforeFirstScan(t *testing.T) {
	root := t.TempDir()
	hub := NewFsWatchHub(WithWatchDebounce(time.Millisecond))
	defer hub.Close()
	sub, err := hub.Subscribe(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	hub.Notify(root, "early.txt")
	select {
	case delta := <-sub.Events():
		if !slices.Equal(delta.Paths, []string{"early.txt"}) {
			t.Fatalf("paths = %q", delta.Paths)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the write before the scan is not reported")
	}
}

// The client that writes may name the root another way than the one that watches.
func TestFsWatchHubNotifyFindsRootByOtherNames(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "project")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	hub := NewFsWatchHub(WithWatchDebounce(time.Millisecond))
	defer hub.Close()
	sub, err := hub.Subscribe(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	for _, name := range []string{"./project", "link", root + "/", " " + root} {
		hub.Notify(name, "a.txt")
		select {
		case <-sub.Events():
		case <-time.After(30 * time.Second):
			t.Fatalf("a write below %q is not reported", name)
		}
	}
}

// A write in the data directory is reported only where clients may open it.
func TestFsWatchHubNotifyHidesBlockedDataDir(t *testing.T) {
	root := t.TempDir()
	hub := NewFsWatchHub(WithWatchDataDir(filepath.Join(root, "data")), WithWatchDebounce(time.Millisecond))
	defer hub.Close()
	sub, err := hub.Subscribe(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	hub.Notify(root, "data/secrets/env", "data/scratch/note/a.txt")
	select {
	case delta := <-sub.Events():
		if !slices.Equal(delta.Paths, []string{"data/scratch/note/a.txt"}) {
			t.Fatalf("paths = %q", delta.Paths)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the write in the scratch folder is not reported")
	}
}

// A first scan that nobody waits for anymore must not walk on.
func TestFsWatchHubScanEndsWithLastSubscriber(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, leave := range map[string]func(*FsWatchHub, *WatchSubscription){
		"subscription closed": func(_ *FsWatchHub, s *WatchSubscription) { s.Close() },
		"hub closed":          func(h *FsWatchHub, _ *WatchSubscription) { h.Close() },
	} {
		hub := NewFsWatchHub()
		defer hub.Close()
		sub, err := hub.Subscribe(root)
		if err != nil {
			t.Fatal(err)
		}
		leave(hub, sub)
		sub.Scan()
		if len(sub.root.snapshot) != 0 {
			t.Errorf("%s: the scan went on and found %v", name, sub.root.snapshot)
		}
	}
}

// Watching a folder above the data directory must not tell what is in it.
func TestFsWatchHubHidesDataDirBelowRoot(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	hub := NewFsWatchHub(WithWatchDataDir(dataDir), WithWatchDebounce(time.Millisecond), WithWatchScanInterval(5*time.Millisecond))
	defer hub.Close()
	sub, err := hub.Watch(root)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	// The visible file comes last, so a scan that finds it finds the others.
	for _, name := range []string{"data/secrets/env", "data/nova.db", "visible.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for timeout := time.After(30 * time.Second); ; {
		select {
		case delta := <-sub.Events():
			for _, p := range delta.Paths {
				if strings.HasPrefix(p, "data") {
					t.Fatalf("paths = %q", delta.Paths)
				}
			}
			if slices.Contains(delta.Paths, "visible.txt") {
				return
			}
		case <-timeout:
			t.Fatal("visible.txt is not reported")
		}
	}
}

func TestSearchFilesLRUAndContentSearch(t *testing.T) {
	root1 := t.TempDir()
	root2 := t.TempDir()
	root3 := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root1, "internal", "auth"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root1, "internal", "auth", "token_store.go"), []byte("package auth\n// NeedleMatch here\nfunc LoadToken() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root1, "README.md"), []byte("needleMatch in docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root2, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root3, "c.txt"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc := NewSearchService(WithMaxLiveIndexes(2), WithRipgrepBinary(""))
	ctx := context.Background()

	// Fuzzy file search.
	fRes, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{
		RootPath: root1,
		Query:    "toksto",
		Limit:    10,
	})
	if err != nil {
		t.Fatalf("SearchFiles: %v", err)
	}
	if len(fRes.Files) == 0 || fRes.Files[0] != "internal/auth/token_store.go" {
		t.Fatalf("expected token_store.go as top fuzzy match, got %+v", fRes.Files)
	}

	// Verify LRU cap = 2 evicts oldest when indexing 3 roots.
	_, _ = svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: root2, Query: "b"})
	_, _ = svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: root3, Query: "c"})
	if svc.LiveIndexCount() != 2 {
		t.Fatalf("expected LiveIndexCount == 2, got %d", svc.LiveIndexCount())
	}

	// Pure-Go content search (case-insensitive + glob filter).
	cRes, err := svc.SearchContent(ctx, protocol.SearchContentParams{
		RootPath:      root1,
		Query:         "needlematch",
		Globs:         []string{"**/*.go"},
		CaseSensitive: false,
	})
	if err != nil {
		t.Fatalf("SearchContent pure-Go: %v", err)
	}
	if len(cRes.Matches) != 1 || cRes.Matches[0].Path != "internal/auth/token_store.go" || cRes.Matches[0].Line != 2 {
		t.Fatalf("unexpected pure-Go SearchContent matches: %+v", cRes.Matches)
	}

	// Also test default SearchService (uses rg if installed on host, else pure-Go).
	defaultSvc := NewSearchService()
	cRes2, err := defaultSvc.SearchContent(ctx, protocol.SearchContentParams{
		RootPath:      root1,
		Query:         "LoadToken",
		CaseSensitive: true,
	})
	if err != nil {
		t.Fatalf("SearchContent default: %v", err)
	}
	if len(cRes2.Matches) != 1 || cRes2.Matches[0].Line != 3 {
		t.Fatalf("unexpected default SearchContent matches: %+v", cRes2.Matches)
	}
}

func TestSearchDataDirIsolation(t *testing.T) {
	parentDir := t.TempDir()
	dataDir := filepath.Join(parentDir, "nova-data")
	secretsDir := filepath.Join(dataDir, "secrets", "t1")
	scratchRoot := filepath.Join(dataDir, "scratch", "demo")
	worktreeRoot := filepath.Join(dataDir, "worktrees", "repo", "wt1")
	cloneRoot := filepath.Join(dataDir, "clones", "repo")
	workspaceDir := filepath.Join(parentDir, "workspace")

	for _, dir := range []string{secretsDir, scratchRoot, worktreeRoot, cloneRoot, workspaceDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const (
		tokenSentinel  = "NOVA_SENTINEL_IPC_TOKEN_VALUE"
		secretSentinel = "NOVA_SENTINEL_THREAD_SECRET"
		sharedSentinel = "NOVA_SENTINEL_SHARED_QUERY"
	)

	files := map[string]string{
		filepath.Join(dataDir, "ipc-token"):        tokenSentinel + "\n" + sharedSentinel + "\n",
		filepath.Join(secretsDir, "env.sh"):        secretSentinel + "\n" + sharedSentinel + "\n",
		filepath.Join(scratchRoot, "hello.txt"):    "hello from scratch demo\n",
		filepath.Join(worktreeRoot, "main.go"):     "package main\n// worktree marker\n",
		filepath.Join(cloneRoot, "cloned.go"):      "package cloned\n// clone marker\n",
		filepath.Join(workspaceDir, "sibling.txt"): sharedSentinel + "\n",
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(filepath.Join(dataDir, "ipc-token"), filepath.Join(workspaceDir, "leak-token.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dataDir, "ipc-token"), filepath.Join(scratchRoot, "leak-token.txt")); err != nil {
		t.Fatal(err)
	}

	modes := []struct {
		name string
		opts []SearchOption
	}{
		{name: "pure-go", opts: []SearchOption{WithSearchDataDir(dataDir), WithRipgrepBinary("")}},
		{name: "default", opts: []SearchOption{WithSearchDataDir(dataDir)}},
	}

	ctx := context.Background()
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			svc := NewSearchService(mode.opts...)

			forbiddenRoots := []string{
				dataDir,
				filepath.Join(dataDir, "secrets"),
				filepath.Join(dataDir, "scratch"),
				filepath.Join(dataDir, "worktrees"),
				filepath.Join(dataDir, "worktrees", "repo"),
				filepath.Join(dataDir, "clones"),
				"",
				"//evil-host/share",
			}
			for _, badRoot := range forbiddenRoots {
				if _, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: badRoot, Query: "ipc"}); !errors.Is(err, ErrForbiddenPath) {
					t.Errorf("SearchFiles(%q): expected ErrForbiddenPath, got %v", badRoot, err)
				}
				if _, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: badRoot, Query: tokenSentinel}); !errors.Is(err, ErrForbiddenPath) {
					t.Errorf("SearchContent(%q): expected ErrForbiddenPath, got %v", badRoot, err)
				}
				if _, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: badRoot, Query: ""}); !errors.Is(err, ErrForbiddenPath) {
					t.Errorf("SearchContent(%q, empty query): expected ErrForbiddenPath, got %v", badRoot, err)
				}
			}

			sf, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: scratchRoot, Query: "hello"})
			if err != nil {
				t.Fatalf("SearchFiles(scratchRoot): %v", err)
			}
			if len(sf.Files) != 1 || sf.Files[0] != "hello.txt" {
				t.Fatalf("unexpected scratch SearchFiles result: %+v", sf.Files)
			}
			sc, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: scratchRoot, Query: "hello from scratch"})
			if err != nil || len(sc.Matches) != 1 || sc.Matches[0].Path != "hello.txt" {
				t.Fatalf("unexpected scratch SearchContent result: %+v err=%v", sc.Matches, err)
			}

			wf, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: worktreeRoot, Query: "main"})
			if err != nil {
				t.Fatalf("SearchFiles(worktreeRoot): %v", err)
			}
			if len(wf.Files) != 1 || wf.Files[0] != "main.go" {
				t.Fatalf("unexpected worktree SearchFiles result: %+v", wf.Files)
			}
			wc, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: worktreeRoot, Query: "worktree marker"})
			if err != nil || len(wc.Matches) != 1 || wc.Matches[0].Path != "main.go" {
				t.Fatalf("unexpected worktree SearchContent result: %+v err=%v", wc.Matches, err)
			}

			cf, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: cloneRoot, Query: "cloned"})
			if err != nil || len(cf.Files) != 1 || cf.Files[0] != "cloned.go" {
				t.Fatalf("unexpected clone SearchFiles result: %+v err=%v", cf.Files, err)
			}
			cc, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: cloneRoot, Query: "clone marker"})
			if err != nil || len(cc.Matches) != 1 || cc.Matches[0].Path != "cloned.go" {
				t.Fatalf("unexpected clone SearchContent result: %+v err=%v", cc.Matches, err)
			}

			pf, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: parentDir, Query: ""})
			if err != nil {
				t.Fatalf("SearchFiles(parentDir): %v", err)
			}
			sawSibling := false
			for _, f := range pf.Files {
				if f == "workspace/sibling.txt" {
					sawSibling = true
				}
				if strings.HasPrefix(f, "nova-data/") || f == "nova-data" {
					t.Fatalf("SearchFiles(parentDir) leaked dataDir file: %q", f)
				}
			}
			if !sawSibling {
				t.Fatalf("SearchFiles(parentDir) missed workspace/sibling.txt: %+v", pf.Files)
			}

			for _, globs := range [][]string{nil, {"**/*"}, {"nova-data/**"}} {
				res, err := svc.SearchContent(ctx, protocol.SearchContentParams{
					RootPath: parentDir,
					Query:    tokenSentinel,
					Globs:    globs,
				})
				if err != nil {
					t.Fatalf("SearchContent(parentDir, tokenSentinel, globs=%v): %v", globs, err)
				}
				if len(res.Matches) != 0 {
					t.Fatalf("SearchContent(parentDir, globs=%v) leaked dataDir matches: %+v", globs, res.Matches)
				}

				resSec, err := svc.SearchContent(ctx, protocol.SearchContentParams{
					RootPath: parentDir,
					Query:    secretSentinel,
					Globs:    globs,
				})
				if err != nil {
					t.Fatalf("SearchContent(parentDir, secretSentinel, globs=%v): %v", globs, err)
				}
				if len(resSec.Matches) != 0 {
					t.Fatalf("SearchContent(parentDir, globs=%v) leaked secrets matches: %+v", globs, resSec.Matches)
				}
			}

			parentShared, err := svc.SearchContent(ctx, protocol.SearchContentParams{
				RootPath: parentDir,
				Query:    sharedSentinel,
				Globs:    []string{"**/*"},
			})
			if err != nil {
				t.Fatalf("SearchContent(parentDir, sharedSentinel): %v", err)
			}
			if len(parentShared.Matches) != 1 || parentShared.Matches[0].Path != "workspace/sibling.txt" {
				t.Fatalf("expected only workspace/sibling.txt match, got %+v", parentShared.Matches)
			}

			for _, ws := range []string{workspaceDir, scratchRoot} {
				leakRes, err := svc.SearchContent(ctx, protocol.SearchContentParams{
					RootPath: ws,
					Query:    tokenSentinel,
				})
				if err != nil {
					t.Fatalf("SearchContent(%q, symlink check): %v", ws, err)
				}
				if len(leakRes.Matches) != 0 {
					t.Fatalf("SearchContent(%q) leaked dataDir content via symlink: %+v", ws, leakRes.Matches)
				}
			}

			if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
				upperDataDir := filepath.Join(filepath.Dir(dataDir), strings.ToUpper(filepath.Base(dataDir)))
				if fi1, err1 := os.Stat(dataDir); err1 == nil {
					if fi2, err2 := os.Stat(upperDataDir); err2 == nil && os.SameFile(fi1, fi2) {
						if _, err := svc.SearchFiles(ctx, protocol.SearchFilesParams{RootPath: upperDataDir}); !errors.Is(err, ErrForbiddenPath) {
							t.Fatalf("SearchFiles(%q) case-variant err = %v, want ErrForbiddenPath", upperDataDir, err)
						}
						if _, err := svc.SearchContent(ctx, protocol.SearchContentParams{RootPath: upperDataDir, Query: tokenSentinel}); !errors.Is(err, ErrForbiddenPath) {
							t.Fatalf("SearchContent(%q) case-variant err = %v, want ErrForbiddenPath", upperDataDir, err)
						}
					}
				}
			}
		})
	}
}

func TestPortsParseLsofAndProbe(t *testing.T) {
	sample := strings.Join([]string{
		"p1234",
		"cnode",
		"n127.0.0.1:5173 (LISTEN)",
		"n[::1]:3000 (LISTEN)",
		"n192.168.1.50:9999 (LISTEN)",
		"p5678",
		"cgo",
		"n*:8080 (LISTEN)",
	}, "\n")

	parsed := ParseLsofListenOutput(sample)
	if len(parsed) != 3 {
		t.Fatalf("expected 3 localhost ports (excluding 192.168.1.50), got %+v", parsed)
	}
	if parsed[0].Port != 5173 || parsed[0].URL != "http://127.0.0.1:5173" || parsed[0].PID != 1234 {
		t.Fatalf("unexpected first parsed port: %+v", parsed[0])
	}
	if parsed[1].Port != 3000 || parsed[1].Host != "localhost" {
		t.Fatalf("unexpected second parsed port: %+v", parsed[1])
	}
	if parsed[2].Port != 8080 || parsed[2].Command != "go" {
		t.Fatalf("unexpected third parsed port: %+v", parsed[2])
	}
}

func TestSkillsFrontmatterDiscoveryAndSave(t *testing.T) {
	projectRoot := t.TempDir()
	globalRoot := t.TempDir()

	agentSkillDir := filepath.Join(projectRoot, ".agents", "skills", "go-style")
	claudeSkillDir := filepath.Join(projectRoot, ".claude", "skills", "review")
	globalSkillDir := filepath.Join(globalRoot, "global-helper")
	for _, d := range []string{agentSkillDir, claudeSkillDir, globalSkillDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(agentSkillDir, "SKILL.md"), []byte(`---
name: Go Style
description: Idiomatic Go conventions
globs:
  - "**/*.go"
  - "go.mod"
alwaysApply: true
---

# Go Style Guide
Always handle errors explicitly.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(claudeSkillDir, "SKILL.md"), []byte(`---
name: PR Review
description: Strict diff review
globs: "*.ts, *.tsx"
always_apply: false
---

Check regressions first.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(globalSkillDir, "SKILL.md"), []byte(`---
name: Global Helper
description: User global skill
---

Global guidance.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewSkillStore(WithGlobalSkillRoots(globalRoot))
	skills, err := store.Discover(projectRoot, "proj-1")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(skills) != 3 {
		t.Fatalf("expected 3 discovered skills, got %d: %+v", len(skills), skills)
	}

	byName := make(map[string]protocol.Skill, len(skills))
	for _, sk := range skills {
		byName[sk.Name] = sk
	}
	goSk := byName["Go Style"]
	if !goSk.AlwaysApply || len(goSk.Globs) != 2 || goSk.Scope != "project" || !strings.Contains(goSk.Content, "Always handle errors") {
		t.Fatalf("unexpected Go Style skill: %+v", goSk)
	}
	prSk := byName["PR Review"]
	if prSk.AlwaysApply || len(prSk.Globs) != 2 || prSk.Globs[0] != "*.ts" {
		t.Fatalf("unexpected PR Review skill: %+v", prSk)
	}
	if byName["Global Helper"].Scope != "global" {
		t.Fatalf("expected global scope for Global Helper")
	}

	// SaveSkill round-trip.
	if err := MakeSkillDir(projectRoot, filepath.Join(projectRoot, ".agents", "skills", "saved-skill")); err != nil {
		t.Fatal(err)
	}
	saved, err := SaveSkill(filepath.Join(projectRoot, ".agents", "skills"), protocol.Skill{
		Name:        "Saved Skill",
		Description: "Persisted via SaveSkill",
		Scope:       "project",
		Globs:       []string{"*.md"},
		AlwaysApply: true,
		Content:     "Saved body.",
	})
	if err != nil || saved.Name != "Saved Skill" || !saved.AlwaysApply {
		t.Fatalf("SaveSkill: %+v err=%v", saved, err)
	}
}

func TestSkillsDiscoveryGlitchedNovaPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dataDir := t.TempDir()
	projectRoot := t.TempDir()

	writeSkill := func(root, slug, name string) {
		t.Helper()
		dir := filepath.Join(root, slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: Test skill\n---\n\nBody.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSkill(filepath.Join(home, ".glitched-nova", "skills"), "home-nova", "Home Nova")
	writeSkill(filepath.Join(home, ".agents", "skills"), "home-agents", "Home Agents")
	writeSkill(filepath.Join(home, ".claude", "skills"), "home-claude", "Home Claude")
	writeSkill(filepath.Join(dataDir, "skills"), "data-nova", "Data Nova")
	writeSkill(filepath.Join(projectRoot, ".glitched-nova", "skills"), "proj-nova", "Project Nova")

	store := NewSkillStore(WithExtraGlobalSkillRoots(
		filepath.Join(dataDir, "skills"),
		filepath.Join(home, ".glitched-nova", "skills"), // duplicate path must be deduplicated
	))
	skills, err := store.Discover(projectRoot, "proj-nova")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}

	got := make(map[string]string, len(skills))
	for _, sk := range skills {
		if _, dup := got[sk.Name]; dup {
			t.Fatalf("duplicate skill %q returned in %+v", sk.Name, skills)
		}
		got[sk.Name] = sk.Scope
	}
	want := map[string]string{
		"Home Nova":    "global",
		"Home Agents":  "global",
		"Home Claude":  "global",
		"Data Nova":    "global",
		"Project Nova": "project",
	}
	for name, scope := range want {
		if got[name] != scope {
			t.Fatalf("skill %q scope = %q, want %q (all=%+v)", name, got[name], scope, got)
		}
	}
}

func TestDriveBlobVersioningAndRestore(t *testing.T) {
	ds := NewDriveStore(t.TempDir())

	// Content-addressed blob dedup & attachment save.
	att, err := ds.SaveAttachment("thread-1", "report.txt", "", []byte("attachment-data"))
	if err != nil || att.SHA256 == "" || att.Size != 15 {
		t.Fatalf("SaveAttachment: %+v err=%v", att, err)
	}
	blob, err := ds.GetBlob(att.SHA256)
	if err != nil || string(blob) != "attachment-data" {
		t.Fatalf("GetBlob: %q err=%v", string(blob), err)
	}

	// Volume versioning & rollback.
	vol, err := ds.CreateVolume(protocol.DriveScopeProject, "proj-1", "Shared Docs")
	if err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	if _, v1, err := ds.Write(vol.ID, "docs/spec.md", []byte("version one"), "initial spec"); err != nil || v1.Version != 1 {
		t.Fatalf("Write v1: %+v err=%v", v1, err)
	}
	if _, v2, err := ds.Write(vol.ID, "docs/spec.md", []byte("version two"), "revise spec"); err != nil || v2.Version != 2 {
		t.Fatalf("Write v2: %+v err=%v", v2, err)
	}

	// Read historical v1 vs latest v2.
	r1, err := ds.Read(vol.ID, "docs/spec.md", 1)
	if err != nil || r1.Content != "version one" {
		t.Fatalf("Read v1: %+v err=%v", r1, err)
	}
	rLatest, err := ds.Read(vol.ID, "docs/spec.md", 0)
	if err != nil || rLatest.Content != "version two" {
		t.Fatalf("Read latest: %+v err=%v", rLatest, err)
	}

	// Delete creates v3; Restore(v1) creates v4 matching v1.
	v3, err := ds.Delete(vol.ID, "docs/spec.md", "remove spec")
	if err != nil || v3.Version != 3 || v3.FileCount != 0 {
		t.Fatalf("Delete: %+v err=%v", v3, err)
	}
	restoredVol, v4, err := ds.Restore(vol.ID, 1)
	if err != nil || v4.Version != 4 || restoredVol.FileCount != 1 {
		t.Fatalf("Restore: vol=%+v ver=%+v err=%v", restoredVol, v4, err)
	}
	rRestored, err := ds.Read(vol.ID, "docs/spec.md", 0)
	if err != nil || rRestored.Content != "version one" {
		t.Fatalf("Read restored: %+v err=%v", rRestored, err)
	}
	versions, err := ds.Versions(vol.ID)
	if err != nil || len(versions) != 4 {
		t.Fatalf("Versions: %+v err=%v", versions, err)
	}
}

func TestMemoryCRUDForgetAndRestore(t *testing.T) {
	ms := NewMemoryStore(t.TempDir())

	created, err := ms.Save(protocol.MemorySaveParams{
		Scope:       protocol.MemoryScopeProject,
		ProjectID:   "proj-1",
		File:        "architecture.md",
		Title:       "Architecture Notes",
		Description: "Key runtime choices",
		Body:        "Daemon runs pure Go.",
	})
	if err != nil || created.ID == "" {
		t.Fatalf("Save create: %+v err=%v", created, err)
	}

	// Edit existing topic.
	updated, err := ms.Save(protocol.MemorySaveParams{
		ID:          created.ID,
		Scope:       protocol.MemoryScopeProject,
		ProjectID:   "proj-1",
		File:        "architecture.md",
		Title:       "Architecture Notes",
		Description: "Updated description",
		Body:        "Daemon runs pure Go with WAL SQLite.",
	})
	if err != nil || !strings.Contains(updated.Body, "WAL SQLite") {
		t.Fatalf("Save edit: %+v err=%v", updated, err)
	}

	got, err := ms.Get(created.ID)
	if err != nil || got.Description != "Updated description" {
		t.Fatalf("Get: %+v err=%v", got, err)
	}

	// Forget hides from default List, visible with IncludeForgotten.
	if _, err := ms.Forget(created.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	visible, err := ms.List(protocol.MemoryListParams{Scope: protocol.MemoryScopeProject, ProjectID: "proj-1"})
	if err != nil || len(visible) != 0 {
		t.Fatalf("expected 0 visible after Forget, got %+v err=%v", visible, err)
	}
	all, err := ms.List(protocol.MemoryListParams{Scope: protocol.MemoryScopeProject, ProjectID: "proj-1", IncludeForgotten: true})
	if err != nil || len(all) != 1 || !all[0].Forgotten {
		t.Fatalf("expected 1 forgotten topic, got %+v err=%v", all, err)
	}

	// Restore brings it back.
	if _, err := ms.Restore(created.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	visible2, err := ms.List(protocol.MemoryListParams{Query: "WAL SQLite"})
	if err != nil || len(visible2) != 1 {
		t.Fatalf("expected 1 restored topic matching query, got %+v err=%v", visible2, err)
	}

	// Permanent Delete.
	if err := ms.Delete(created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := ms.Get(created.ID); !errors.Is(err, ErrMemoryNotFound) {
		t.Fatalf("expected ErrMemoryNotFound after Delete, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestMCPHostStdioAndHTTPSSE(t *testing.T) {
	host := NewMCPHost()
	defer host.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Real stdio MCP subprocess (self-invoking TestHelperMCPStdioServer).
	stdioServer := protocol.MCPServer{
		ID:        "mcp-stdio-1",
		Name:      "Fake Stdio MCP",
		Transport: protocol.MCPTransportStdio,
		Command:   os.Args[0],
		Args:      []string{"-test.run=^TestHelperMCPStdioServer$"},
		Env:       map[string]string{"NOVA_TEST_MCP_STDIO": "1"},
		Enabled:   true,
	}

	probed, err := host.Probe(ctx, stdioServer)
	if err != nil {
		t.Fatalf("Probe stdio: %v", err)
	}
	if probed.Status != "ready" || len(probed.Tools) != 1 || probed.Tools[0].Name != "echo_tool" || !probed.Tools[0].ReadOnly {
		t.Fatalf("unexpected Probe result: %+v", probed)
	}
	if probed.Instructions != "Use echo_tool to echo text." {
		t.Fatalf("unexpected instructions: %q", probed.Instructions)
	}

	callRes, err := host.CallTool(ctx, stdioServer, "echo_tool", json.RawMessage(`{"message":"hello-mcp"}`))
	if err != nil {
		t.Fatalf("CallTool stdio: %v", err)
	}
	if callRes.IsError || !strings.Contains(string(callRes.Content), "echo:hello-mcp") {
		t.Fatalf("unexpected CallTool result: %+v", callRes)
	}

	// 2. Streamable HTTP/SSE MCP server via custom RoundTripper (zero port-binding needed in sandbox!).
	host.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rawBody, _ := io.ReadAll(req.Body)
			var rpcReq struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(rawBody, &rpcReq)
			hdr := make(http.Header)
			hdr.Set("MCP-Session-Id", "sess-42")

			switch rpcReq.Method {
			case "initialize":
				hdr.Set("Content-Type", "application/json")
				payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"%s","instructions":"SSE server"}}`, rpcReq.ID, mcpProtocolVersion)
				return &http.Response{StatusCode: 200, Header: hdr, Body: io.NopCloser(strings.NewReader(payload))}, nil
			case "notifications/initialized":
				hdr.Set("Content-Type", "application/json")
				return &http.Response{StatusCode: 202, Header: hdr, Body: io.NopCloser(strings.NewReader(""))}, nil
			case "tools/list":
				// Return SSE stream response to test text/event-stream parsing!
				hdr.Set("Content-Type", "text/event-stream")
				sse := fmt.Sprintf("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"tools\":[{\"name\":\"ping\",\"description\":\"Ping tool\"}]}}\n\n", rpcReq.ID)
				return &http.Response{StatusCode: 200, Header: hdr, Body: io.NopCloser(strings.NewReader(sse))}, nil
			case "tools/call":
				hdr.Set("Content-Type", "text/event-stream")
				sse := fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"pong\"}]}}\n\n", rpcReq.ID)
				return &http.Response{StatusCode: 200, Header: hdr, Body: io.NopCloser(strings.NewReader(sse))}, nil
			default:
				return &http.Response{StatusCode: 404, Header: hdr, Body: io.NopCloser(strings.NewReader("not found"))}, nil
			}
		}),
	}

	httpServer := protocol.MCPServer{
		ID:        "mcp-http-1",
		Name:      "Fake SSE MCP",
		Transport: protocol.MCPTransportHTTP,
		URL:       "http://mcp.local/rpc",
		Headers:   map[string]string{"X-Test": "1"},
		Enabled:   true,
	}
	httpProbed, err := host.Probe(ctx, httpServer)
	if err != nil {
		t.Fatalf("Probe http/sse: %v", err)
	}
	if httpProbed.Status != "ready" || len(httpProbed.Tools) != 1 || httpProbed.Tools[0].Name != "ping" {
		t.Fatalf("unexpected HTTP/SSE Probe: %+v", httpProbed)
	}
	httpCall, err := host.CallTool(ctx, httpServer, "ping", nil)
	if err != nil || !strings.Contains(string(httpCall.Content), "pong") {
		t.Fatalf("unexpected HTTP/SSE CallTool: %+v err=%v", httpCall, err)
	}
}

func TestMCPServerThatEndedIsStartedAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host := NewMCPHost()
	defer host.CloseAll()
	srv := protocol.MCPServer{ID: "s", Transport: protocol.MCPTransportStdio, Command: os.Args[0],
		Args: []string{"-test.run=^TestHelperMCPStdioServer$"}, Env: map[string]string{"NOVA_TEST_MCP_STDIO": "1"}}
	call := func() error {
		_, err := host.CallTool(ctx, srv, "echo_tool", json.RawMessage(`{"message":"x"}`))
		return err
	}
	if err := call(); err != nil {
		t.Fatal(err)
	}
	conn := host.pool["s"].conn.(*stdioMCPConn)
	_ = conn.cmd.Process.Kill()
	<-conn.readDone
	if err := call(); err != nil {
		t.Fatalf("after its program was killed: %v", err)
	}
}

func TestMCPServerThatForgotTheSessionGetsANewOne(t *testing.T) {
	var sessions, calls int
	known := ""
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "initialize" {
			sessions++
			known = fmt.Sprintf("s%d", sessions)
			w.Header().Set("MCP-Session-Id", known)
		} else if r.Header.Get("MCP-Session-Id") != known {
			http.Error(w, "no such session", http.StatusNotFound)
			return
		}
		if req.Method == "tools/call" {
			calls++
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[],"content":[]}}`, req.ID)
	}))
	defer web.Close()
	host := NewMCPHost()
	defer host.CloseAll()
	srv := protocol.MCPServer{ID: "h", Transport: protocol.MCPTransportHTTP, URL: web.URL}
	for i := range 2 {
		if _, err := host.CallTool(t.Context(), srv, "x", nil); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		known = "restarted"
	}
	if sessions != 2 || calls != 2 {
		t.Fatalf("%d sessions, %d calls; want 2 and 2", sessions, calls)
	}
}

// Sandboxes have no lsof.
func TestPortsFromProc(t *testing.T) {
	dir, folder := t.TempDir(), t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	line := func(addr, state, inode string) string {
		return "   0: " + addr + " 00000000:0000 " + state + " 00000000:00000000 00:00000000 00000000     0        0 " + inode + " 1 0000000000000000 100 0 0 10 0\n"
	}
	head := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	write("net/tcp", head+line("00000000:0C33", "0A", "11")+line("0100007F:1F90", "01", "12")+line("0A00020A:0050", "0A", "13"))
	write("net/tcp6", head+line("00000000000000000000000001000000:1538", "0A", "14"))
	write("42/stat", "42 (python3 (dev)) S 7 42 42 0 -1")
	write("7/stat", "7 (sh) S 1 7 7 0 -1")
	if err := os.MkdirAll(filepath.Join(dir, "42", "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"42/fd/3": "socket:[11]", "42/cwd": folder} {
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	s := &PortScanner{lsofBin: "no-lsof-here", psBin: "ps", procDir: dir}
	ports, err := s.List(t.Context(), "", []int{7})
	if err != nil || len(ports) != 2 {
		t.Fatalf("%+v, %v; want ports 3123 and 5432", ports, err)
	}
	if p := ports[0]; p.Port != 3123 || p.PID != 42 || p.Command != "python3 (dev)" || p.Cwd != folder || !p.Workspace || p.URL != "http://127.0.0.1:3123" {
		t.Fatalf("the shell's server: %+v", p)
	}
	if p := ports[1]; p.Port != 5432 || p.Host != "localhost" || p.Workspace {
		t.Fatalf("the other one: %+v", p)
	}
}

func TestMCPStdioEnvScrubsDaemonTokens(t *testing.T) {
	t.Setenv("NOVA_REMOTE_TOKEN", "dummy")
	t.Setenv("NOVA_HUB_TOKEN", "dummy")
	t.Setenv("NOVA_MCP_KEEP", "base-ok")

	env := buildStdioMCPEnv(os.Environ(), map[string]string{
		"EXPLICIT_VAR":     "server-val",
		"NOVA_AGENT_TOKEN": "scoped-agent",
	})
	got := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			got[k] = v
		}
	}
	for _, blocked := range []string{"NOVA_REMOTE_TOKEN", "NOVA_HUB_TOKEN"} {
		if _, present := got[blocked]; present {
			t.Fatalf("expected %s to be scrubbed from stdio MCP env", blocked)
		}
	}
	if got["NOVA_MCP_KEEP"] != "base-ok" {
		t.Fatalf("expected NOVA_MCP_KEEP=base-ok, got %q", got["NOVA_MCP_KEEP"])
	}
	if got["EXPLICIT_VAR"] != "server-val" {
		t.Fatalf("expected EXPLICIT_VAR=server-val, got %q", got["EXPLICIT_VAR"])
	}
	if got["NOVA_AGENT_TOKEN"] != "scoped-agent" {
		t.Fatalf("expected NOVA_AGENT_TOKEN=scoped-agent, got %q", got["NOVA_AGENT_TOKEN"])
	}
}

func TestFsWatchHubConcurrentUnwatchDuringDelivery(t *testing.T) {
	dir := t.TempDir()
	hub := NewFsWatchHub(
		WithWatchScanInterval(10*time.Millisecond),
		WithWatchDebounce(1*time.Millisecond),
		WithWatchMaxBurst(5*time.Millisecond),
	)

	var stop atomic.Bool
	var wg sync.WaitGroup

	// Rapidly mutate files and inject Notify bursts so flushDue delivers continuously.
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := filepath.Join(dir, fmt.Sprintf("f-%d.txt", id))
			for i := 0; !stop.Load(); i++ {
				_ = os.WriteFile(p, []byte(fmt.Sprintf("%d", i)), 0o644)
				hub.Notify(dir, fmt.Sprintf("f-%d.txt", id))
			}
		}(w)
	}

	// Concurrently subscribe, drain, and close subscriptions while deliveries are in flight.
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				sub, err := hub.Watch(dir)
				if err != nil {
					t.Errorf("Watch: %v", err)
					return
				}
				time.Sleep(time.Duration((id+i)%6) * time.Millisecond)
				select {
				case <-sub.Events():
				default:
				}
				sub.Close()
				sub.Close()
			}
		}(g)
	}

	time.Sleep(250 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	hub.Close()

	// Watch on a closed hub returns a closed subscription that tolerates Close().
	subAfter, err := hub.Watch(dir)
	if err != nil {
		t.Fatalf("Watch after Close: %v", err)
	}
	select {
	case _, ok := <-subAfter.Events():
		if ok {
			t.Fatal("expected closed channel from Watch after hub.Close")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closed channel from Watch after hub.Close")
	}
	subAfter.Close()
	subAfter.Close()
}

func TestDeleteAndRenameTakeTheLinkItself(t *testing.T) {
	ctx, root, f := context.Background(), t.TempDir(), NewFS()
	if err := os.MkdirAll(filepath.Join(root, "src", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"dir": "src", "file": "src/a.txt", "way": "src"} {
		if err := os.Symlink(to, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.DeleteFile(ctx, root, "dir/"); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(ctx, root, "file", "moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "dir")); !os.IsNotExist(err) {
		t.Errorf("the link is still there: %v", err)
	}
	if to, err := os.Readlink(filepath.Join(root, "moved")); err != nil || to != "src/a.txt" {
		t.Errorf("the link did not move: %q, %v", to, err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, "src", "a.txt")); err != nil || string(raw) != "a" {
		t.Errorf("what the links lead to changed: %q, %v", raw, err)
	}
	// Through a link further up it is still what the path names.
	if err := f.DeleteFile(ctx, root, "way/deep"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "src", "deep")); !os.IsNotExist(err) {
		t.Errorf("way/deep is still there: %v", err)
	}
	if err := f.DeleteFile(ctx, root, "."); err == nil {
		t.Error("the workspace itself was deleted")
	}
}

func TestCreateFileNeverReplaces(t *testing.T) {
	ctx, root, f := context.Background(), t.TempDir(), NewFS()
	if _, err := f.CreateFile(ctx, root, "new/a.txt", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new", "a.txt"), []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.CreateFile(ctx, root, "new/a.txt", ""); !errors.Is(err, store.ErrAlreadyExists) {
		t.Errorf("creating over a file: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "new", "a.txt")); string(raw) != "text" {
		t.Errorf("the file has %q", raw)
	}
}

func TestMemorySaveKeepsOtherTopicsAndNewerText(t *testing.T) {
	ms := NewMemoryStore(t.TempDir())
	first, err := ms.Save(protocol.MemorySaveParams{ID: "one", File: "topic-1.md", Title: "One", Body: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ms.Forget("one"); err != nil {
		t.Fatal(err)
	}
	second, err := ms.Save(protocol.MemorySaveParams{ID: "two", File: "topic-1.md", Title: "Two", Body: "second"})
	if err != nil || second.File != "topic-1-2.md" {
		t.Errorf("the second topic: %+v, %v", second, err)
	}
	if got, err := ms.Get("one"); err != nil || strings.TrimSpace(got.Body) != "first" {
		t.Errorf("the forgotten topic: %+v, %v", got, err)
	}

	// An edit replaces only the text it was made from.
	base := second.UpdatedAt
	saved, err := ms.Save(protocol.MemorySaveParams{ID: "two", File: second.File, Title: "Two", Body: "agent", BaseUpdatedAt: &base})
	if err != nil || saved.File != second.File {
		t.Fatalf("an edit of the current topic: %+v, %v", saved, err)
	}
	if _, err := ms.Save(protocol.MemorySaveParams{ID: "two", File: second.File, Title: "Two", Body: "user", BaseUpdatedAt: &base}); !errors.Is(err, store.ErrConflict) {
		t.Errorf("an edit of an older topic: %v", err)
	}
	_ = first
}

// A watcher that is too far behind learns that changes are missing.
func TestWatcherFarBehindLearnsOfMissingChanges(t *testing.T) {
	hub := NewFsWatchHub()
	defer hub.Close()
	sub, err := hub.Subscribe(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	room := cap(sub.ch)
	for i := range room + 3 {
		sub.deliver(protocol.FSChangeDelta{Paths: []string{fmt.Sprint(i)}})
	}
	for i := range room {
		got := <-sub.Events()
		if want := fmt.Sprint(i + 3); got.Paths[0] != want {
			t.Fatalf("batch %d is %v, want %s", i, got.Paths, want)
		}
		if dropped := i >= room-3; got.Overflow != dropped {
			t.Fatalf("batch %d: Overflow = %v", i, got.Overflow)
		}
	}
}
