package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"capy/internal/daemon/provider"
	"capy/internal/daemon/server"
	"capy/internal/protocol"
	"capy/internal/ui/state"
)

func TestCLIVersionAndStatus(t *testing.T) {
	var stdout, stderr bytes.Buffer
	handled, err := dispatchCLI([]string{"version"}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("dispatchCLI(version) = (%v, %v); stderr=%s", handled, err, stderr.String())
	}
	if !strings.Contains(stdout.String(), appVersion) || !strings.Contains(stdout.String(), "protocol v") {
		t.Fatalf("unexpected version output: %q", stdout.String())
	}

	// Probe an empty temp data dir -> not running, exit code 1, valid JSON.
	emptyDir := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	handled, err = dispatchCLI([]string{"status", "--data-dir", emptyDir, "--json"}, &stdout, &stderr)
	if !handled {
		t.Fatal("expected status subcommand to be handled")
	}
	var exitErr *cliExitError
	if !errors.As(err, &exitErr) || exitErr.code != 1 {
		t.Fatalf("expected exit code 1 for stopped daemon, got err=%v", err)
	}
	var stopped statusOutput
	if jerr := json.Unmarshal(stdout.Bytes(), &stopped); jerr != nil {
		t.Fatalf("decode stopped status json: %v\nraw=%s", jerr, stdout.String())
	}
	if stopped.Running || stopped.Ready {
		t.Fatalf("expected running=false ready=false, got %+v", stopped)
	}

	// Start a real in-process server writing daemon.json into a temp dir and probe it.
	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-cli-test",
		BuildID:    "cli-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	stdout.Reset()
	stderr.Reset()
	handled, err = dispatchCLI([]string{"status", "--data-dir", dataDir, "--json"}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("dispatchCLI(status) = (%v, %v); stderr=%s", handled, err, stderr.String())
	}
	var running statusOutput
	if jerr := json.Unmarshal(stdout.Bytes(), &running); jerr != nil {
		t.Fatalf("decode running status json: %v\nraw=%s", jerr, stdout.String())
	}
	if !running.Running || !running.Ready || running.Version != "0.1.0-cli-test" || running.ProtocolVersion != protocol.ProtocolVersion {
		t.Fatalf("unexpected running status: %+v", running)
	}
}

func TestParseCapyURL(t *testing.T) {
	cases := []struct {
		raw      string
		wantKind state.RouteKind
		wantID   string
		wantSec  string
		wantSub  string
	}{
		{"capy://new", state.RouteNew, "", "", ""},
		{"capy://thread/th-123", state.RouteThread, "th-123", "", ""},
		{"capy://threads", state.RouteThreads, "", "", ""},
		{"capy://issues", state.RouteIssues, "", "", ""},
		{"capy://issues/CAP-7", state.RouteIssueDetail, "CAP-7", "", ""},
		{"capy://pulls/42", state.RoutePullDetail, "42", "", ""},
		{"capy://automations/auto-9", state.RouteAutomationDetail, "auto-9", "", ""},
		{"capy://drive/vol-1/docs/plan.md", state.RouteDrive, "vol-1", "", "docs/plan.md"},
		{"capy://memory", state.RouteMemory, "", "", ""},
		{"capy://captains", state.RouteCaptains, "", "", ""},
		{"capy://explore", state.RouteExplore, "", "", ""},
		{"capy://settings/usage", state.RouteSettings, "", "usage", ""},
	}
	for _, tc := range cases {
		got, ok := parseCapyURL(tc.raw)
		if !ok {
			t.Fatalf("parseCapyURL(%q) returned ok=false", tc.raw)
		}
		if got.Kind != tc.wantKind || got.ID != tc.wantID || got.Section != tc.wantSec || got.SubPath != tc.wantSub {
			t.Fatalf("parseCapyURL(%q) = %+v, want kind=%q id=%q section=%q subPath=%q",
				tc.raw, got, tc.wantKind, tc.wantID, tc.wantSec, tc.wantSub)
		}
	}

	if _, ok := parseCapyURL("https://example.com/thread/1"); ok {
		t.Fatal("expected non-capy scheme to be rejected")
	}
}

func TestCLIMCPSubcommand(t *testing.T) {
	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-mcp-cli-test",
		BuildID:    "mcp-cli-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer

	doneCh := make(chan error, 1)
	go func() {
		err := runMCPCLI([]string{"--data-dir", dataDir, "--thread", "thr_cli", "--project", "proj_cli"}, inR, outW, &stderr)
		_ = outW.Close()
		doneCh <- err
	}()

	reader := bufio.NewReader(outR)
	send := func(line string) map[string]any {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
		raw, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read stdout: %v (stderr=%s)", err, stderr.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode response %q: %v", string(raw), err)
		}
		return resp
	}

	initResp := send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if initResp["error"] != nil {
		t.Fatalf("initialize error: %+v", initResp["error"])
	}

	listResp := send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if listResp["error"] != nil {
		t.Fatalf("tools/list error: %+v", listResp["error"])
	}
	resultMap, _ := listResp["result"].(map[string]any)
	toolsSlice, _ := resultMap["tools"].([]any)
	if len(toolsSlice) != 45 {
		t.Fatalf("expected 45 MCP tools from capy mcp CLI, got %d", len(toolsSlice))
	}

	_ = inW.Close()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("runMCPCLI returned error: %v (stderr=%s)", err, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runMCPCLI did not exit on EOF")
	}
}
