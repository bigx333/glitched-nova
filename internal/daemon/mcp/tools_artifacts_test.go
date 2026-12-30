package mcp_test

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

func TestMCPArtifactTools(t *testing.T) {
	srv, dataDir := startTestDaemon(t)
	full := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	th, err := full.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Evidence"})
	if err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: dataDir, ThreadID: th.ID, Client: agent})
	if err = os.WriteFile(filepath.Join(th.WorktreePath, "report.txt"), []byte("Passed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, rpc := h.callTool("artifact_save", map[string]any{"path": "report.txt", "thread_id": "other"}); rpc.Error == nil {
		t.Fatal("saved for another thread")
	}
	res, rpc := h.callTool("artifact_save", map[string]any{"path": "report.txt"})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("save %v %v", rpc.Error, res)
	}
	a := decodeToolJSON[protocol.ArtifactGetResult](t, res).Artifact
	if a.ID == "" || a.Kind != protocol.ArtifactFile || a.ThreadID != th.ID {
		t.Fatalf("saved %+v", a)
	}
	res, rpc = h.callTool("artifact_attach_pr", map[string]any{"pr_number": 7, "artifact_ids": []string{a.ID}, "pr_url": "https://github.com/example/repo/pull/7"})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("attach %v %v", rpc.Error, res)
	}
	res, rpc = h.callTool("artifact_list", map[string]any{"pr_number": 7, "kind": "file"})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("list %v %v", rpc.Error, res)
	}
	list := decodeToolJSON[protocol.ArtifactListResult](t, res)
	if len(list.Artifacts) != 1 || list.Artifacts[0].ID != a.ID || list.Artifacts[0].PRNumber != 7 {
		t.Fatalf("linked %+v", list)
	}
	res, rpc = h.callTool("artifact_save", map[string]any{"path": "../report.txt"})
	if rpc.Error == nil && !res.IsError {
		t.Fatal("accepted traversal")
	}
}
