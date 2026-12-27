//go:build !android && !ios

package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/lifecycle"
)

func TestCommandLineRefusesWhatItDoesNotUnderstand(t *testing.T) {
	t.Setenv(lifecycle.EnvDataDir, t.TempDir()) // never the user's own
	for _, args := range [][]string{
		{"stauts"}, {"stop", "dev"}, {"status", "dev", "--json"}, {"pair", "x"}, {"daemon", "stop"}, {"hub", "list", "x"},
		{"stop", "--data-dir", ""}, {"hub", "list", "--data-dir", ""}, {"pool", "status", "--data-dir", ""},
	} {
		handled, err := dispatchCLI(args, io.Discard, io.Discard)
		if !handled || err == nil {
			t.Errorf("nova %q = %v, %v; want an error", args, handled, err)
		}
	}
	for _, args := range [][]string{nil, {"--dev"}, {"nova://thread/x"}, {"-psn_0_123"}} {
		if handled, err := dispatchCLI(args, io.Discard, io.Discard); handled || err != nil {
			t.Errorf("nova %q = %v, %v; want the app", args, handled, err)
		}
	}
	for _, args := range [][]string{{"status"}, {"hub", "add"}, {"daemon"}} {
		var stdout, stderr bytes.Buffer
		_, err := dispatchCLI(append(args, "--help"), &stdout, &stderr)
		if err != nil || !strings.Contains(stdout.String(), "data-dir") || stderr.Len() != 0 {
			t.Errorf("nova %q --help: %v, stdout %q, stderr %q", args, err, stdout.String(), stderr.String())
		}
	}
}

func TestAppRefusesArgumentsItDoesNotUnderstand(t *testing.T) {
	for _, args := range [][]string{
		{"--datadir", "/tmp/try"}, {"--data-dir"}, {"--data-dir", ""}, {"--data-dir="}, {"--port", "x"}, {"--dev", "status"},
	} {
		if cfg, err := parseGUILaunchArgs(args); err == nil {
			t.Errorf("nova %q opens the app with %+v", args, cfg)
		}
	}
	cfg, err := parseGUILaunchArgs([]string{"-NSDocumentRevisionsDebugMode", "YES", "-psn_0_42", "nova://thread/x", "--data-dir", "/tmp/try"})
	if err != nil || cfg.dataDir != "/tmp/try" {
		t.Fatalf("arguments of macOS: %+v, %v", cfg, err)
	}
}
