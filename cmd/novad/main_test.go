package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/cliflags"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/sandboxgithub"
)

func TestVersionAndHelp(t *testing.T) {
	var out, errBuf bytes.Buffer
	if err := run([]string{"version"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(out.String(), "novad ") || !strings.Contains(out.String(), "protocol v") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	out.Reset()
	if err := run([]string{"help"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("help failed: %v", err)
	}
	if !strings.Contains(out.String(), "--remote-token-file") || !strings.Contains(out.String(), "--listen") {
		t.Fatalf("unexpected help output: %q", out.String())
	}
}

func TestResolveDaemonStartupFailClosedAndRemoteTokens(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(lifecycle.EnvRemoteToken, "")

	// Non-loopback without remote token MUST fail closed.
	df, err := parseDaemonFlags([]string{"--data-dir", dir, "--listen", "0.0.0.0:27480"}, io.Discard, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("parseDaemonFlags: %v", err)
	}
	if _, _, _, err := resolveDaemonStartup(df); err == nil {
		t.Fatalf("expected error for non-loopback listen without remote token")
	}

	// Non-loopback with --remote-token-file succeeds and loads the token.
	tokPath := filepath.Join(dir, "remote.tok")
	if err := lifecycle.WriteRemoteToken(tokPath, "remote-secret-from-file"); err != nil {
		t.Fatalf("WriteRemoteToken: %v", err)
	}
	dfFile, err := parseDaemonFlags([]string{"--data-dir", dir, "--listen", "0.0.0.0:27480", "--remote-token-file", tokPath}, io.Discard, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("parseDaemonFlags file: %v", err)
	}
	_, listenAddr, tokens, err := resolveDaemonStartup(dfFile)
	if err != nil {
		t.Fatalf("resolveDaemonStartup file: %v", err)
	}
	if listenAddr != "0.0.0.0:27480" || tokens == nil || tokens.Full != "remote-secret-from-file" || tokens.Agent == "" {
		t.Fatalf("unexpected file startup: listen=%q tokens=%+v", listenAddr, tokens)
	}

	// Non-loopback with --remote-token-env succeeds.
	t.Setenv("MY_NOVA_REMOTE_TOK", "remote-secret-from-env")
	dfEnv, err := parseDaemonFlags([]string{"--data-dir", dir, "--listen", "100.64.0.10:27480", "--remote-token-env", "MY_NOVA_REMOTE_TOK"}, io.Discard, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("parseDaemonFlags env: %v", err)
	}
	_, listenAddr, tokens, err = resolveDaemonStartup(dfEnv)
	if err != nil {
		t.Fatalf("resolveDaemonStartup env: %v", err)
	}
	if listenAddr != "100.64.0.10:27480" || tokens == nil || tokens.Full != "remote-secret-from-env" {
		t.Fatalf("unexpected env startup: listen=%q tokens=%+v", listenAddr, tokens)
	}

	// Loopback without remote token succeeds (leaves tokens nil so server rotates ephemeral local tokens).
	dfLocal, err := parseDaemonFlags([]string{"--data-dir", dir, "--port", "0"}, io.Discard, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("parseDaemonFlags local: %v", err)
	}
	_, listenAddr, tokens, err = resolveDaemonStartup(dfLocal)
	if err != nil {
		t.Fatalf("resolveDaemonStartup local: %v", err)
	}
	if listenAddr != "127.0.0.1:0" || tokens != nil {
		t.Fatalf("unexpected local startup: listen=%q tokens=%+v", listenAddr, tokens)
	}
}

func TestRunDaemonUnsetsRemoteTokenEnv(t *testing.T) {
	t.Setenv("CUSTOM_NOVA_TOKEN", "dummy-tok")
	t.Setenv(lifecycle.EnvRemoteToken, "dummy-default-tok")

	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := runDaemon([]string{
		"--data-dir", filepath.Join(blocker, "data"),
		"--listen", "0.0.0.0:27480",
		"--remote-token-env", "CUSTOM_NOVA_TOKEN",
	}, &stdout, &stderr)
	if err == nil {
		t.Fatalf("expected EnsureDataDir error when data-dir parent is a file")
	}
	if _, ok := os.LookupEnv("CUSTOM_NOVA_TOKEN"); ok {
		t.Fatalf("expected CUSTOM_NOVA_TOKEN to be unset after runDaemon startup")
	}
	if _, ok := os.LookupEnv(lifecycle.EnvRemoteToken); ok {
		t.Fatalf("expected %s to be unset after runDaemon startup", lifecycle.EnvRemoteToken)
	}
}

func TestDaemonRefusesMissingRemoteTokenFile(t *testing.T) {
	t.Setenv(lifecycle.EnvRemoteToken, "")
	dir := t.TempDir()
	_, _, _, err := resolveDaemonStartup(daemonFlags{dataDir: dir, port: 0, remoteTokenFile: filepath.Join(dir, "typo"), remoteTokenEnv: lifecycle.EnvRemoteToken})
	if err == nil || !strings.Contains(err.Error(), "read remote token") {
		t.Fatalf("a token file that isn't there: %v", err)
	}
	if _, _, _, err := resolveDaemonStartup(daemonFlags{dataDir: dir, port: 0, remoteTokenEnv: lifecycle.EnvRemoteToken}); err != nil {
		t.Fatalf("no remote access configured: %v", err)
	}
}

func TestSecondDaemonKeepsTokensOfTheFirst(t *testing.T) {
	dir := t.TempDir()
	lock, err := lifecycle.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	want, err := lifecycle.RotateTokens(dir)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := lifecycle.WriteToken(tokenFile, "another-token"); err != nil {
		t.Fatal(err)
	}
	err = runDaemon([]string{"--data-dir", dir, "--remote-token-file", tokenFile}, io.Discard, io.Discard)
	var exit *cliExitError
	if !errors.As(err, &exit) || exit.code != lifecycle.ExitCodeAlreadyOwned {
		t.Fatalf("second daemon: %v", err)
	}
	if got, err := lifecycle.ReadTokens(dir); err != nil || got != want {
		t.Fatalf("the second daemon replaced the tokens of the first (%v)", err)
	}
}

func TestCommandsRefuseWhatTheyDoNotUnderstand(t *testing.T) {
	t.Setenv(lifecycle.EnvDataDir, t.TempDir()) // never the user's own
	for _, args := range [][]string{
		{"stop", "dev"}, {"status", "dev", "--json"}, {"pair", "x"}, {"daemon", "stop"}, {"mcp", "x"},
		{"stop", "--data-dir", ""}, {"status", "--data-dir="}, {"pair", "--data-dir", " "}, {"daemon", "--data-dir", ""},
		{"mcp", "--data-dir", ""}, {"pool", "status", "--data-dir", ""},
	} {
		err := run(args, strings.NewReader(""), io.Discard, io.Discard)
		if err == nil || !(strings.Contains(err.Error(), "unexpected argument") || strings.Contains(err.Error(), "needs a folder")) {
			t.Errorf("novad %q: %v", args, err)
		}
	}
	for _, cmd := range []string{"stop", "status", "pair", "daemon", "mcp"} {
		var stdout, stderr bytes.Buffer
		err := cliflags.Done(run([]string{cmd, "--help"}, strings.NewReader(""), &stdout, &stderr))
		if err != nil || !strings.Contains(stdout.String(), "data-dir") || stderr.Len() != 0 {
			t.Errorf("novad %s --help: %v, stdout %q, stderr %q", cmd, err, stdout.String(), stderr.String())
		}
	}
}

func TestSetUpSandboxGitHubOnlyInManagedSandboxes(t *testing.T) {
	t.Setenv(sandboxgithub.EnvEnable, "")
	dir := t.TempDir()
	if setup, err := setUpSandboxGitHub(dir); setup != nil || err != nil {
		t.Fatalf("on an ordinary machine: %v, %v", setup, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("wrote %v on an ordinary machine", entries)
	}
	t.Setenv(sandboxgithub.EnvEnable, "1")
	setup, err := setUpSandboxGitHub(dir)
	if err != nil || setup == nil {
		t.Fatalf("in a managed sandbox: %v, %v", setup, err)
	}
	if _, set := os.LookupEnv(sandboxgithub.EnvEnable); set {
		t.Error("children inherit the flag")
	}
}
