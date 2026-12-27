//go:build !android && !ios

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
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

func TestParseNovaURL(t *testing.T) {
	cases := []struct {
		raw      string
		wantKind state.RouteKind
		wantID   string
		wantSec  string
		wantSub  string
	}{
		{"nova://new", state.RouteNew, "", "", ""},
		{"glitched-nova://new", state.RouteNew, "", "", ""},
		{"nova://thread/th-123", state.RouteThread, "th-123", "", ""},
		{"glitched-nova://thread/th-456", state.RouteThread, "th-456", "", ""},
		{"nova://threads", state.RouteThreads, "", "", ""},
		{"nova://issues", state.RouteIssues, "", "", ""},
		{"nova://issues/CAP-7", state.RouteIssueDetail, "CAP-7", "", ""},
		{"nova://pulls/42", state.RoutePullDetail, "42", "", ""},
		{"nova://automations/auto-9", state.RouteAutomationDetail, "auto-9", "", ""},
		{"nova://drive/vol-1/docs/plan.md", state.RouteDrive, "vol-1", "", "docs/plan.md"},
		{"nova://memory", state.RouteMemory, "", "", ""},
		{"nova://captain/cap-7", state.RouteThread, "cap-7", "", ""},
		{"nova://explore", state.RouteExplore, "", "", ""},
		{"nova://skills", state.RouteDrive, "", "skills", ""},
		{"nova://mcp", state.RouteDrive, "", "mcp", ""},
		{"nova://themes", state.RouteSettings, "", "appearance", ""},
		{"nova://settings/usage", state.RouteSettings, "", "usage", ""},
	}
	for _, tc := range cases {
		got, ok := parseNovaURL(tc.raw)
		if !ok {
			t.Fatalf("parseNovaURL(%q) returned ok=false", tc.raw)
		}
		if got.Kind != tc.wantKind || got.ID != tc.wantID || got.Section != tc.wantSec || got.SubPath != tc.wantSub {
			t.Fatalf("parseNovaURL(%q) = %+v, want kind=%q id=%q section=%q subPath=%q",
				tc.raw, got, tc.wantKind, tc.wantID, tc.wantSec, tc.wantSub)
		}
	}

	if _, ok := parseNovaURL("https://example.com/thread/1"); ok {
		t.Fatal("expected non-nova scheme to be rejected")
	}
	if _, ok := parseNovaURL("nova://captains"); ok {
		t.Fatal("expected nova://captains not to resolve to a page route")
	}
	if _, ok := parseNovaURL("nova://captains/new"); ok {
		t.Fatal("expected nova://captains/new not to resolve to a page route")
	}
	for _, raw := range []string{"nova://captains", "nova://captains/new", "nova://captain", "glitched-nova://captains/new"} {
		if !isNewCaptainURL(raw) {
			t.Fatalf("expected isNewCaptainURL(%q) == true", raw)
		}
	}
	for _, raw := range []string{"nova://captain/cap-7", "nova://threads", "https://example.com/captains"} {
		if isNewCaptainURL(raw) {
			t.Fatalf("expected isNewCaptainURL(%q) == false", raw)
		}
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
	if len(toolsSlice) != 12 {
		t.Fatalf("expected 12 eager core MCP tools from nova mcp CLI, got %d", len(toolsSlice))
	}
	foundTools := make(map[string]bool, len(toolsSlice))
	for _, rawTool := range toolsSlice {
		if toolMap, ok := rawTool.(map[string]any); ok {
			if name, ok := toolMap["name"].(string); ok {
				foundTools[name] = true
			}
		}
	}
	for _, want := range []string{"tool_search", "reply_actions", "show_visual", "html_preview", "html_render", "show_image"} {
		if !foundTools[want] {
			t.Fatalf("expected %q in eager MCP tools list, got %+v", want, foundTools)
		}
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

func TestCLIBrowserMCPSubcommand(t *testing.T) {
	// Verify --help documents nova browser-mcp.
	var helpOut, helpErr bytes.Buffer
	handled, err := dispatchCLI([]string{"--help"}, &helpOut, &helpErr)
	if !handled || err != nil {
		t.Fatalf("dispatchCLI(--help) = (%v, %v)", handled, err)
	}
	if !strings.Contains(helpOut.String(), "nova browser-mcp") {
		t.Fatalf("expected usage output to document nova browser-mcp, got:\n%s", helpOut.String())
	}

	// Verify browser-mcp stdio server initializes, lists all 9 browser_* tools,
	// and bridges calls over the local browser.sock + browser.token.
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "ipc-token"), []byte("full-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := browsermcp.Listen(dataDir)
	if err != nil {
		t.Fatalf("browsermcp.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		_ = browsermcp.Accept(ln, func(ctx context.Context, tool string, _ json.RawMessage) (browsermcp.Reply, error) {
			return browsermcp.Text("ok:" + tool + ":" + browsermcp.ThreadFromContext(ctx)), nil
		})
	}()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer

	doneCh := make(chan error, 1)
	go func() {
		err := runBrowserMCPCLI([]string{"-dir", dataDir, "-thread", "thr_browser"}, inR, outW, &stderr)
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
	if len(toolsSlice) != 9 {
		t.Fatalf("expected 9 browser MCP tools from nova browser-mcp, got %d", len(toolsSlice))
	}

	callResp := send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_tabs","arguments":{"action":"list"}}}`)
	if callResp["error"] != nil {
		t.Fatalf("tools/call error: %+v", callResp["error"])
	}
	callResMap, _ := callResp["result"].(map[string]any)
	contentSlice, _ := callResMap["content"].([]any)
	if len(contentSlice) == 0 {
		t.Fatalf("expected content in tools/call result, got %+v", callResMap)
	}
	firstBlock, _ := contentSlice[0].(map[string]any)
	if firstBlock["text"] != "ok:browser_tabs:thr_browser" {
		t.Fatalf("unexpected tools/call response text: %+v", firstBlock)
	}

	_ = inW.Close()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("runBrowserMCPCLI returned error: %v (stderr=%s)", err, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runBrowserMCPCLI did not exit on EOF")
	}
}

func TestCLIHubSubcommandsAndLaunchArgs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Verify parseGUILaunchArgs handles --hub flags and NOVA_HUB_URL env.
	t.Setenv(envHubURL, "https://env-vps.tailnet:3773")
	envCfg, _ := parseGUILaunchArgs(nil)
	if envCfg.hubURL != "https://env-vps.tailnet:3773" || envCfg.hubOverride() == nil {
		t.Fatalf("expected NOVA_HUB_URL to populate guiLaunchConfig, got %+v", envCfg)
	}
	flagCfg, err := parseGUILaunchArgs([]string{
		"--data-dir", "/tmp/x",
		"--hub", "https://flag-vps.tailnet:3773",
		"--hub-pair=NOVA-ABCD-EFGH",
		"--hub-token-env", "MY_TOK",
		"--hub-token-file=/tmp/tok",
		"--hub-token-header=X-Nova-Token",
	})
	if err != nil || flagCfg.hubURL != "https://flag-vps.tailnet:3773" ||
		flagCfg.hubPair != "NOVA-ABCD-EFGH" ||
		flagCfg.hubTokenEnv != "MY_TOK" ||
		flagCfg.hubTokenFile != "/tmp/tok" ||
		flagCfg.hubTokenHeader != "X-Nova-Token" {
		t.Fatalf("unexpected parsed GUI launch flags: %+v", flagCfg)
	}

	// Verify --help documents nova hub and --hub flags.
	var stdout, stderr bytes.Buffer
	handled, err := dispatchCLI([]string{"--help"}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("dispatchCLI(--help) = (%v, %v)", handled, err)
	}
	if !strings.Contains(stdout.String(), "nova hub") || !strings.Contains(stdout.String(), "--hub URL") {
		t.Fatalf("expected usage output to document hub commands and flags, got:\n%s", stdout.String())
	}

	// 2. Start a real in-process VPS server and mint a one-time pairing code.
	const remoteSecret = "cli-vps-remote-secret-token"
	vpsSrv, err := server.New(server.Config{
		DataDir:     t.TempDir(),
		ListenAddr:  "127.0.0.1:0",
		Version:     "0.1.0-cli-hub-test",
		BuildID:     "cli-hub-test",
		RemoteToken: remoteSecret,
		Registry:    provider.NewRegistry(provider.NewMockAdapter()),
		SkipLock:    true,
	})
	if err != nil {
		t.Fatalf("vps server.New: %v", err)
	}
	if err := vpsSrv.Start(ctx); err != nil {
		t.Fatalf("vps server.Start: %v", err)
	}
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = vpsSrv.Shutdown(sCtx)
	})

	adminCfg := protocol.BootstrapConfig{
		HTTPURL:         vpsSrv.URL(),
		WSURL:           vpsSrv.WSURL(),
		Token:           vpsSrv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	adminCli, err := client.New(client.Options{StaticConfig: &adminCfg})
	if err != nil {
		t.Fatalf("admin client.New: %v", err)
	}
	if err := adminCli.Connect(ctx); err != nil {
		t.Fatalf("admin client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = adminCli.Close() })

	pc, err := adminCli.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "CLI Test", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("HostPairCreate: %v", err)
	}

	cliDataDir := t.TempDir()

	// 3. nova hub list on empty dir -> only local is active.
	stdout.Reset()
	stderr.Reset()
	handled, err = dispatchCLI([]string{"hub", "list", "--data-dir", cliDataDir, "--json"}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("hub list failed: handled=%v err=%v stderr=%s", handled, err, stderr.String())
	}
	var listOut hubCLIListOutput
	if err := json.Unmarshal(stdout.Bytes(), &listOut); err != nil {
		t.Fatalf("decode hub list: %v\nraw=%s", err, stdout.String())
	}
	if listOut.ActiveHubID != client.LocalHubID || len(listOut.Hubs) != 1 || listOut.Hubs[0].ID != client.LocalHubID {
		t.Fatalf("unexpected initial hub list: %+v", listOut)
	}

	// 4. nova hub add with --pair and --use.
	stdout.Reset()
	stderr.Reset()
	handled, err = dispatchCLI([]string{
		"hub", "add",
		"--data-dir", cliDataDir,
		"--address", vpsSrv.URL(),
		"--pair", pc.Code,
		"--name", "prod-vps",
		"--use",
		"--json",
	}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("hub add (--pair) failed: handled=%v err=%v stderr=%s", handled, err, stderr.String())
	}
	var added hubCLIItem
	if err := json.Unmarshal(stdout.Bytes(), &added); err != nil {
		t.Fatalf("decode hub add: %v\nraw=%s", err, stdout.String())
	}
	if added.ID == "" || added.Name != "prod-vps" || added.Kind != client.HubKindRemote || !added.Active || added.HostID != pc.HostID {
		t.Fatalf("unexpected added hub item: %+v", added)
	}

	// Adding the active hub again, with another token, reports it as active.
	t.Setenv("CLI_HUB_TOKEN", remoteSecret)
	stdout.Reset()
	if _, err := dispatchCLI([]string{"hub", "add", "--data-dir", cliDataDir, "--address", vpsSrv.URL(), "--token-env", "CLI_HUB_TOKEN", "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("hub add again: %v", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &added); err != nil || !added.Active {
		t.Fatalf("the active hub, added again: %s (%v)", stdout.String(), err)
	}

	// Verify hubs.json never stores any plaintext token.
	rawHubsJSON, err := os.ReadFile(filepath.Join(cliDataDir, "hubs.json"))
	if err != nil {
		t.Fatalf("read hubs.json: %v", err)
	}
	if strings.Contains(string(rawHubsJSON), remoteSecret) {
		t.Fatal("hubs.json must never contain plaintext remote token")
	}

	// 5. nova hub list confirms prod-vps is active.
	stdout.Reset()
	stderr.Reset()
	handled, err = dispatchCLI([]string{"hub", "list", "--data-dir", cliDataDir, "--json"}, &stdout, &stderr)
	if !handled || err != nil {
		t.Fatalf("hub list #2 failed: %v", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &listOut); err != nil {
		t.Fatalf("decode hub list #2: %v", err)
	}
	if listOut.ActiveHubID != added.ID || len(listOut.Hubs) != 2 {
		t.Fatalf("unexpected hub list #2: %+v", listOut)
	}

	// 6. nova hub use local, then nova hub use prod-vps (flags after positional arg too).
	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{"hub", "use", "local", "--data-dir", cliDataDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("hub use local failed: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{"hub", "use", "--data-dir", cliDataDir, "prod-vps", "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("hub use prod-vps failed: %v", err)
	}

	// 7. nova hub add via --token-env deduplicates by HostID/address and updates cleanly.
	t.Setenv("NOVA_TEST_CLI_HUB_TOK", remoteSecret)
	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{
		"hub", "add",
		"--data-dir", cliDataDir,
		"--address", vpsSrv.URL(),
		"--token-env", "NOVA_TEST_CLI_HUB_TOK",
		"--name", "prod-vps-renamed",
		"--json",
	}, &stdout, &stderr); err != nil {
		t.Fatalf("hub add (--token-env) failed: %v stderr=%s", err, stderr.String())
	}
	var updated hubCLIItem
	if err := json.Unmarshal(stdout.Bytes(), &updated); err != nil {
		t.Fatalf("decode hub add update: %v", err)
	}
	if updated.ID != added.ID || updated.Name != "prod-vps-renamed" {
		t.Fatalf("expected deduplicated hub update with ID %s, got %+v", added.ID, updated)
	}

	// 8. nova hub remove local must fail; removing prod-vps-renamed resets active to local.
	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{"hub", "remove", "--data-dir", cliDataDir, "local"}, &stdout, &stderr); !errors.Is(err, client.ErrHubCannotDeleteLocal) {
		t.Fatalf("expected ErrHubCannotDeleteLocal, got %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{"hub", "remove", "prod-vps-renamed", "--data-dir", cliDataDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("hub remove failed: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if _, err := dispatchCLI([]string{"hub", "list", "--data-dir", cliDataDir, "--json"}, &stdout, &stderr); err != nil {
		t.Fatalf("hub list after remove failed: %v", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &listOut); err != nil {
		t.Fatalf("decode hub list #3: %v", err)
	}
	if listOut.ActiveHubID != client.LocalHubID || len(listOut.Hubs) != 1 {
		t.Fatalf("expected fallback to local hub after remove, got %+v", listOut)
	}
}

func TestDesktopHubSecretStoreUses0600File(t *testing.T) {
	dir := t.TempDir()
	store := newHubSecretStore(dir, true)
	if _, ok := store.(*client.FileHubSecretStore); !ok {
		t.Fatalf("expected desktop newHubSecretStore to return *client.FileHubSecretStore, got %T", store)
	}
	if err := store.Set("hub-1", "tok-secret-123"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := store.Get("hub-1")
	if err != nil || got != "tok-secret-123" {
		t.Fatalf("Get: got=%q err=%v", got, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "hub-secrets.json"))
	if err != nil {
		t.Fatalf("stat hub-secrets.json: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on hub-secrets.json, got %04o", perm)
	}
}

func TestCLIHubNamesWithSpacesNeedQuotes(t *testing.T) {
	dir := t.TempDir()
	store, _, err := openCLIHubStore(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	my, err := store.Save(client.HubProfile{Name: "My", Kind: client.HubKindRemote, Address: "https://my.example"}, "tok")
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"remove", "use"} {
		var out, errOut bytes.Buffer
		if _, err := dispatchCLI([]string{"hub", sub, "--data-dir", dir, "My", "server"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "quote") {
			t.Errorf("hub %s My server: %v", sub, err)
		}
	}
	if _, ok, err := store.Resolve(my.ID); err != nil || !ok {
		t.Errorf("the hub is gone: %v", err)
	}
}
