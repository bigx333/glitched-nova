package cliupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/testscript"
)

// --- Helpers ---

func writeExec(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	testscript.Write(t, path, "#!/bin/sh\n")
	return path
}

func tempHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func symlink(t *testing.T, target, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return path
}

type fakeLookup struct {
	mu     sync.Mutex
	latest string
	err    error
	asked  atomic.Int32
	gate   chan struct{}
}

func (l *fakeLookup) Latest(ctx context.Context, s Source) (string, error) {
	l.asked.Add(1)
	if l.gate != nil {
		<-l.gate
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.latest, l.err
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestChecker(l Lookup, file string, ttl time.Duration, c *fakeClock) *Checker {
	ch := NewCheckerWithTTL(l, file, ttl)
	ch.now = c.now
	return ch
}

// --- Status & Name Tests ---

func TestStatusJSONRoundTrip(t *testing.T) {
	checked := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	want := Status{
		Provider:  "claude",
		Installed: "2.1.323",
		Latest:    "2.1.330",
		Checked:   checked,
		Available: true,
		Command:   []string{"/usr/local/bin/claude", "update"},
		Manual:    "",
		HostID:    "host-remote-1",
		HostName:  "devbox-eu",
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(raw)
	for _, key := range []string{`"provider":"claude"`, `"hostId":"host-remote-1"`, `"hostName":"devbox-eu"`, `"available":true`} {
		if !strings.Contains(s, key) {
			t.Errorf("JSON %s missing %s", s, key)
		}
	}
	var got Status
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Provider != want.Provider || got.Installed != want.Installed || got.Latest != want.Latest ||
		!got.Checked.Equal(want.Checked) || got.Available != want.Available ||
		!slices.Equal(got.Command, want.Command) || got.HostID != want.HostID || got.HostName != want.HostName {
		t.Errorf("round-trip mismatch: got %+v, want %+v", got, want)
	}
}

func TestName(t *testing.T) {
	cases := map[string]string{
		"claude":      "Claude Code",
		"codex":       "Codex",
		"antigravity": "Antigravity",
		"custom-cli":  "custom-cli",
	}
	for in, want := range cases {
		if got := Name(in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
}

// --- SemVer Newer Tests ---

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		installed, latest string
		newer, known      bool
	}{
		{"2.1.323", "2.1.330", true, true},
		{"2.1.330", "2.1.330", false, true},
		{"2.1.330", "2.1.323", false, true},
		{"1.9.9", "1.10.0", true, true},
		{"v0.170.0", "0.171.0", true, true},
		{"0.170.0", "v0.171.0", true, true},
		{"1.0.0+build.5", "1.0.0+build.6", false, true},
		{"1.0.0-alpha", "1.0.0-alpha.1", true, true},
		{"1.0.0-alpha.1", "1.0.0-alpha.beta", true, true},
		{"1.0.0-alpha.beta", "1.0.0-beta", true, true},
		{"1.0.0-beta", "1.0.0-beta.2", true, true},
		{"1.0.0-beta.2", "1.0.0-beta.11", true, true},
		{"1.0.0-beta.11", "1.0.0-rc.1", true, true},
		{"1.0.0-rc.1", "1.0.0", true, true},
		{"1.0.0", "1.0.0-rc.1", false, true},
		{"1.0.0", "1.0.1-0", true, true},
		{"1.0.0", "1.0.1+build.007", true, true},
		{"1.0.0", "02.0.0", false, false},
		{"1.0.0", "2.0.0+", false, false},
		{"1.0.0", "2.0.0+???", false, false},
		{"1.0.0", "2.0.0+a..b", false, false},
		{"1.0.0", "2.0.0-01", false, false},
		{"1.0.0", "18446744073709551616.0.0", false, false},
		{"1.0.0", "2.0.0-018446744073709551616", false, false},
		{"2.0.0-99999999999999999999", "2.0.0-100000000000000000000", false, false},
		{"2.0.0-18446744073709551614", "2.0.0-18446744073709551615", true, true},
		{"2.1.330 (Claude Code)", "2.1.331", false, false},
		{"1.2", "1.3.0", false, false},
		{"1.2.3", "latest", false, false},
		{"1.2.3", "1.2.4-", false, false},
		{"", "1.2.3", false, false},
		{"1.2.3", "", false, false},
	} {
		newer, known := Newer(c.installed, c.latest)
		if newer != c.newer || known != c.known {
			t.Errorf("Newer(%q, %q) = (%v, %v); want (%v, %v)", c.installed, c.latest, newer, known, c.newer, c.known)
		}
	}
}

// --- Detect Tests ---

func TestDetect(t *testing.T) {
	cantTell := "Glitched Nova can't tell how"
	for _, c := range []struct {
		name     string
		provider string
		layout   func(t *testing.T, home string) string
		settings string
		goos     string
		goarch   string
		source   Source
		command  func(home, path string) []string
		manual   string
	}{
		{
			name:     "claude native",
			provider: "claude",
			layout: func(t *testing.T, home string) string {
				return symlink(t, writeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323")), filepath.Join(home, ".local/bin/claude"))
			},
			source:  Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/latest", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "claude native on stable channel",
			provider: "claude",
			settings: `{"autoUpdatesChannel":"stable"}`,
			layout: func(t *testing.T, home string) string {
				return symlink(t, writeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323")), filepath.Join(home, ".local/bin/claude"))
			},
			source:  Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/stable", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "claude legacy local install",
			provider: "claude",
			settings: `{"autoUpdatesChannel":"nightly"}`,
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, ".claude/local/claude"))
			},
			source:  Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/latest", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "claude global npm",
			provider: "claude",
			settings: `{"autoUpdatesChannel":"stable"}`,
			layout: func(t *testing.T, home string) string {
				writeExec(t, filepath.Join(home, "node/bin/npm"))
				return symlink(t, writeExec(t, filepath.Join(home, "node/lib/node_modules/@anthropic-ai/claude-code/cli.js")), filepath.Join(home, "node/bin/claude"))
			},
			source: Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/stable", Field: "version"},
			command: func(home, path string) []string {
				return []string{filepath.Join(home, "node/bin/npm"), "install", "-g", "--prefix", filepath.Join(home, "node"), "@anthropic-ai/claude-code@stable"}
			},
		},
		{
			name:     "claude global npm inside native folder",
			provider: "claude",
			layout: func(t *testing.T, home string) string {
				writeExec(t, filepath.Join(home, ".local/share/claude/bin/npm"))
				return writeExec(t, filepath.Join(home, ".local/share/claude/lib/node_modules/@anthropic-ai/claude-code/cli.js"))
			},
			source: Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/latest", Field: "version"},
			command: func(home, path string) []string {
				prefix := filepath.Join(home, ".local/share/claude")
				return []string{filepath.Join(prefix, "bin/npm"), "install", "-g", "--prefix", prefix, "@anthropic-ai/claude-code@latest"}
			},
		},
		{
			name:     "claude in project node_modules",
			provider: "claude",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, "repo/node_modules/@anthropic-ai/claude-code/cli.js"))
			},
			source:  Source{URL: "https://registry.npmjs.org/@anthropic-ai%2fclaude-code/latest", Field: "version"},
			command: func(home, path string) []string { return []string{"npm", "install", "@anthropic-ai/claude-code@latest"} },
			manual:  "Claude Code is installed in a project's node_modules",
		},
		{
			name:     "codex standalone",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				return symlink(t, writeExec(t, filepath.Join(home, ".codex/packages/standalone/0.170.0/codex")), filepath.Join(home, ".local/bin/codex"))
			},
			source:  Source{URL: "https://releases.openai.com/codex/channels/latest", Field: "tag_name", Trim: "rust-v"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "codex global npm",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				writeExec(t, filepath.Join(home, "node/bin/npm"))
				return symlink(t, writeExec(t, filepath.Join(home, "node/lib/node_modules/@openai/codex/bin/codex.js")), filepath.Join(home, "node/bin/codex"))
			},
			source: Source{URL: "https://registry.npmjs.org/@openai%2fcodex/latest", Field: "version"},
			command: func(home, path string) []string {
				return []string{filepath.Join(home, "node/bin/npm"), "install", "-g", "--prefix", filepath.Join(home, "node"), "@openai/codex@latest"}
			},
		},
		{
			name:     "codex in project node_modules",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, "project/node_modules/@openai/codex/bin/codex.js"))
			},
			source:  Source{URL: "https://registry.npmjs.org/@openai%2fcodex/latest", Field: "version"},
			command: func(home, path string) []string { return []string{"npm", "install", "@openai/codex@latest"} },
			manual:  "Codex is installed in a project's node_modules",
		},
		{
			name:     "codex npm missing",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				return symlink(t, writeExec(t, filepath.Join(home, "node/lib/node_modules/@openai/codex/bin/codex.js")), filepath.Join(home, "node/bin/codex"))
			},
			source: Source{URL: "https://registry.npmjs.org/@openai%2fcodex/latest", Field: "version"},
			command: func(home, path string) []string {
				return []string{"npm", "install", "-g", "--prefix", filepath.Join(home, "node"), "@openai/codex@latest"}
			},
			manual: "Glitched Nova can't find the npm that installed Codex",
		},
		{
			name:     "antigravity native darwin arm64",
			provider: "antigravity",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, ".local/bin/agy"))
			},
			source:  Source{URL: "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/darwin_arm64.json", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "antigravity native linux amd64",
			provider: "antigravity",
			goos:     "linux",
			goarch:   "amd64",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, ".local/bin/agy"))
			},
			source:  Source{URL: "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "antigravity in Boat's image",
			provider: "antigravity",
			goos:     "linux",
			goarch:   "amd64",
			layout: func(t *testing.T, home string) string {
				wrapper, binary := boatAgyWrapper, boatAgy
				t.Cleanup(func() { boatAgyWrapper, boatAgy = wrapper, binary })
				boatAgy = writeExec(t, filepath.Join(home, "usr/lib/ascii-harnesses/bin/agy"))
				boatAgyWrapper = writeExec(t, filepath.Join(home, "usr/bin/agy"))
				return boatAgyWrapper
			},
			source:  Source{URL: "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json", Field: "version"},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "antigravity unsupported OS has no manifest",
			provider: "antigravity",
			goos:     "windows",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, ".local/bin/agy"))
			},
			command: func(home, path string) []string { return []string{path, "update"} },
		},
		{
			name:     "antigravity non-program directory",
			provider: "antigravity",
			layout: func(t *testing.T, home string) string {
				p := filepath.Join(home, ".local/bin/agy")
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				return p
			},
			command: func(home, path string) []string { return []string{path, "update"} },
			manual:  "isn't a program, so Glitched Nova won't run its updater",
		},
		{
			name:     "broken symlink",
			provider: "antigravity",
			layout: func(t *testing.T, home string) string {
				return symlink(t, filepath.Join(home, "missing"), filepath.Join(home, ".local/bin/agy"))
			},
			command: func(home, path string) []string { return []string{path, "update"} },
			manual:  "Antigravity isn't at",
		},
		{
			name:     "homebrew cask",
			provider: "claude",
			layout: func(t *testing.T, home string) string {
				writeExec(t, filepath.Join(home, "homebrew/bin/brew"))
				return symlink(t, writeExec(t, filepath.Join(home, "homebrew/Caskroom/claude-code/2.1.323/claude")), filepath.Join(home, "homebrew/bin/claude"))
			},
			source: Source{URL: "https://formulae.brew.sh/api/cask/claude-code.json", Field: "version"},
			command: func(home, path string) []string {
				return []string{filepath.Join(home, "homebrew/bin/brew"), "upgrade", "--cask", "claude-code"}
			},
		},
		{
			name:     "homebrew formula",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				writeExec(t, filepath.Join(home, "homebrew/bin/brew"))
				return symlink(t, writeExec(t, filepath.Join(home, "homebrew/Cellar/codex/0.170.0/bin/codex")), filepath.Join(home, "homebrew/bin/codex"))
			},
			source: Source{URL: "https://formulae.brew.sh/api/formula/codex.json", Field: "versions.stable"},
			command: func(home, path string) []string {
				return []string{filepath.Join(home, "homebrew/bin/brew"), "upgrade", "codex"}
			},
		},
		{
			name:     "homebrew missing brew",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, "homebrew/Cellar/codex/0.170.0/bin/codex"))
			},
			source:  Source{URL: "https://formulae.brew.sh/api/formula/codex.json", Field: "versions.stable"},
			command: func(home, path string) []string { return []string{"brew", "upgrade", "codex"} },
			manual:  "Glitched Nova can't find the Homebrew that installed Codex",
		},
		{
			name:     "unknown path",
			provider: "codex",
			layout: func(t *testing.T, home string) string {
				return writeExec(t, filepath.Join(home, "opt/codex"))
			},
			command: func(home, path string) []string { return []string{path, "update"} },
			manual:  cantTell + " Codex was installed",
		},
		{
			name:     "empty path not installed",
			provider: "claude",
			layout:   func(t *testing.T, home string) string { return "" },
			command:  func(home, path string) []string { return nil },
			manual:   cantTell + " Claude Code was installed",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := tempHome(t)
			path := c.layout(t, home)
			if c.settings != "" {
				settingsPath := filepath.Join(home, ".claude/settings.json")
				if err := os.MkdirAll(filepath.Dir(settingsPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(settingsPath, []byte(c.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			goos := c.goos
			if goos == "" {
				goos = "darwin"
			}
			goarch := c.goarch
			if goarch == "" {
				goarch = "arm64"
			}
			in := Detect(c.provider, path, home, "", goos, goarch)
			if in.Source != c.source {
				t.Errorf("source = %+v, want %+v", in.Source, c.source)
			}
			if want := c.command(home, path); !slices.Equal(in.Command, want) {
				t.Errorf("command = %q, want %q", in.Command, want)
			}
			if c.manual == "" && in.Manual != "" {
				t.Errorf("unexpected manual = %q", in.Manual)
			}
			if c.manual != "" && !strings.Contains(in.Manual, c.manual) {
				t.Errorf("manual = %q, want substring %q", in.Manual, c.manual)
			}
		})
	}
}

func TestDetectCustomConfigFolder(t *testing.T) {
	home := tempHome(t)

	// Claude with CLAUDE_CONFIG_DIR selecting stable channel while ~/.claude says latest.
	claudeDefault := filepath.Join(home, ".claude/settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeDefault), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeDefault, []byte(`{"autoUpdatesChannel":"latest"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workClaude := filepath.Join(home, "work-claude")
	if err := os.MkdirAll(workClaude, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workClaude, "settings.json"), []byte(`{"autoUpdatesChannel":"stable"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeBin := symlink(t, writeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323")), filepath.Join(home, ".local/bin/claude"))
	in := Detect("claude", claudeBin, home, workClaude, "darwin", "arm64")
	if !strings.HasSuffix(in.Source.URL, "/stable") || in.Manual != "" {
		t.Errorf("claude custom folder: %+v, want /stable with no manual reason", in)
	}

	// Codex standalone under custom CODEX_HOME.
	workCodex := filepath.Join(home, "work-codex")
	codexBin := symlink(t, writeExec(t, filepath.Join(workCodex, "packages/standalone/0.170.0/codex")), filepath.Join(home, ".local/bin/codex"))
	in = Detect("codex", codexBin, home, workCodex, "darwin", "arm64")
	if in.Source.Field != "tag_name" || in.Source.Trim != "rust-v" || in.Manual != "" {
		t.Errorf("codex custom folder: %+v, want releases source with no manual reason", in)
	}
	if inNoFolder := Detect("codex", codexBin, home, "", "darwin", "arm64"); inNoFolder.Manual == "" {
		t.Errorf("codex outside ~/.codex without folder: %+v, want Manual", inNoFolder)
	}
}

func TestDetectWritableAndSudoChecks(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission checks require non-root Unix")
	}

	t.Run("unwritable npm package requires sudo", func(t *testing.T) {
		home := tempHome(t)
		npmBin := writeExec(t, filepath.Join(home, "node/bin/npm"))
		pkgDir := filepath.Join(home, "node/lib/node_modules/@openai/codex")
		bin := symlink(t, writeExec(t, filepath.Join(pkgDir, "bin/codex.js")), filepath.Join(home, "node/bin/codex"))
		if err := os.Chmod(pkgDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(pkgDir, 0o755) })

		in := Detect("codex", bin, home, "", "linux", "amd64")
		wantCmd := []string{"sudo", npmBin, "install", "-g", "--prefix", filepath.Join(home, "node"), "@openai/codex@latest"}
		if !slices.Equal(in.Command, wantCmd) {
			t.Errorf("command = %q, want %q", in.Command, wantCmd)
		}
		if !strings.Contains(in.Manual, "administrator") || !strings.Contains(in.Manual, "sudo") {
			t.Errorf("manual = %q, want administrator/sudo message", in.Manual)
		}
		if in.Source.URL == "" {
			t.Error("source URL should still be populated when sudo is required")
		}
	})

	t.Run("unwritable npm parent directory requires sudo", func(t *testing.T) {
		home := tempHome(t)
		npmBin := writeExec(t, filepath.Join(home, "node/bin/npm"))
		parent := filepath.Join(home, "node/lib/node_modules/@openai")
		bin := writeExec(t, filepath.Join(parent, "codex/bin/codex.js"))
		if err := os.Chmod(parent, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

		in := Detect("codex", bin, home, "", "darwin", "arm64")
		wantCmd := []string{"sudo", npmBin, "install", "-g", "--prefix", filepath.Join(home, "node"), "@openai/codex@latest"}
		if !slices.Equal(in.Command, wantCmd) || !strings.Contains(in.Manual, "sudo") {
			t.Errorf("got (%q, %q), want sudo command and manual reason", in.Command, in.Manual)
		}
	})

	t.Run("unwritable homebrew prefix never prepends sudo", func(t *testing.T) {
		home := tempHome(t)
		brewBin := writeExec(t, filepath.Join(home, "homebrew/bin/brew"))
		cellar := filepath.Join(home, "homebrew/Cellar")
		bin := writeExec(t, filepath.Join(cellar, "codex/0.170.0/bin/codex"))
		if err := os.Chmod(cellar, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(cellar, 0o755) })

		in := Detect("codex", bin, home, "", "darwin", "arm64")
		wantCmd := []string{brewBin, "upgrade", "codex"}
		if !slices.Equal(in.Command, wantCmd) {
			t.Errorf("command = %q, want %q (no sudo)", in.Command, wantCmd)
		}
		if !strings.Contains(in.Manual, "another user's") {
			t.Errorf("manual = %q, want another user's message", in.Manual)
		}
	})
}

// --- HTTP Lookup Tests (pure offline via custom RoundTripper) ---

func TestHTTPLatest(t *testing.T) {
	var seenAgent, seenAccept string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenAgent = r.Header.Get("User-Agent")
			seenAccept = r.Header.Get("Accept")
			switch r.URL.Path {
			case "/ok":
				body := `{"tag_name":"rust-v0.171.0","versions":{"stable":"0.171.0"}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			case "/notfound":
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Status:     "404 Not Found",
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("missing")),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("not json")),
				}, nil
			}
		}),
	}
	h := HTTP{Client: client}

	for _, s := range []Source{
		{URL: "https://example.invalid/ok", Field: "tag_name", Trim: "rust-v"},
		{URL: "https://example.invalid/ok", Field: "versions.stable"},
	} {
		got, err := h.Latest(context.Background(), s)
		if err != nil || got != "0.171.0" {
			t.Errorf("Latest(%+v) = (%q, %v); want (0.171.0, nil)", s, got, err)
		}
	}
	if seenAgent != "glitched-nova" {
		t.Errorf("User-Agent = %q, want glitched-nova", seenAgent)
	}
	if seenAccept != "application/json" {
		t.Errorf("Accept = %q, want application/json", seenAccept)
	}
	if _, err := h.Latest(context.Background(), Source{URL: "https://example.invalid/ok", Field: "missing.field"}); err == nil {
		t.Error("expected error for missing JSON field")
	}
	if _, err := h.Latest(context.Background(), Source{URL: "https://example.invalid/notfound", Field: "version"}); err == nil {
		t.Error("expected error for non-200 response")
	}
	if _, err := h.Latest(context.Background(), Source{URL: "https://example.invalid/badjson", Field: "version"}); err == nil {
		t.Error("expected error for malformed JSON")
	}
	if _, err := h.Latest(context.Background(), Source{}); err == nil {
		t.Error("expected error for empty Source")
	}
}

// --- Checker Tests ---

func TestCheckerTTLCacheForceAndPersistence(t *testing.T) {
	install := Install{
		Source:  Source{URL: "https://registry.example/claude/latest", Field: "version"},
		Command: []string{"claude", "update"},
	}
	l := &fakeLookup{latest: "2.1.330"}
	clk := &fakeClock{t: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}
	cacheFile := filepath.Join(t.TempDir(), "cli-versions.json")
	ch := newTestChecker(l, cacheFile, DefaultTTL, clk)
	ctx := context.Background()

	st := ch.CheckHost(ctx, "host-1", "macbook", "claude", "2.1.323", install, false)
	if st.Provider != "claude" || st.HostID != "host-1" || st.HostName != "macbook" ||
		st.Installed != "2.1.323" || st.Latest != "2.1.330" || !st.Available || !st.Checked.Equal(clk.now()) {
		t.Fatalf("first check got %+v", st)
	}
	if l.asked.Load() != 1 {
		t.Fatalf("asked = %d, want 1", l.asked.Load())
	}

	// Within 6h TTL, cached value is reused without hitting Lookup.
	clk.advance(DefaultTTL - time.Minute)
	st = ch.Check(ctx, "claude", "2.1.323", install, false)
	if st.Latest != "2.1.330" || l.asked.Load() != 1 {
		t.Errorf("within TTL: latest=%q asked=%d, want cached with asked=1", st.Latest, l.asked.Load())
	}

	// force=true bypasses fresh cache.
	l.mu.Lock()
	l.latest = "2.1.331"
	l.mu.Unlock()
	st = ch.Check(ctx, "claude", "2.1.323", install, true)
	if st.Latest != "2.1.331" || !st.Available || l.asked.Load() != 2 {
		t.Errorf("forced: %+v asked=%d, want 2.1.331 with asked=2", st, l.asked.Load())
	}

	// After TTL elapses, next non-forced check refreshes automatically.
	clk.advance(DefaultTTL)
	l.mu.Lock()
	l.latest = "2.1.332"
	l.mu.Unlock()
	st = ch.Check(ctx, "claude", "2.1.332", install, false)
	if st.Latest != "2.1.332" || st.Available || l.asked.Load() != 3 {
		t.Errorf("after TTL: %+v asked=%d, want 2.1.332 available=false asked=3", st, l.asked.Load())
	}

	// A brand-new Checker reading the same cache file reuses the persisted entry.
	restarted := newTestChecker(l, cacheFile, DefaultTTL, clk)
	st = restarted.Check(ctx, "claude", "2.1.323", install, false)
	if st.Latest != "2.1.332" || !st.Available || l.asked.Load() != 3 {
		t.Errorf("persisted cache: %+v asked=%d, want 2.1.332 asked=3", st, l.asked.Load())
	}

	// A different provider gets its own cache key.
	st = restarted.Check(ctx, "codex", "0.170.0", install, false)
	if l.asked.Load() != 4 || st.Provider != "codex" {
		t.Errorf("different provider: %+v asked=%d, want asked=4", st, l.asked.Load())
	}
}

func TestCheckerOfflineAndNilLookup(t *testing.T) {
	install := Install{
		Source:  Source{URL: "https://registry.example/claude/latest", Field: "version"},
		Command: []string{"claude", "update"},
	}
	l := &fakeLookup{err: errors.New("dial tcp: offline")}
	clk := &fakeClock{t: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}
	ch := newTestChecker(l, "", DefaultTTL, clk) // memory-only cache
	ctx := context.Background()

	st := ch.Check(ctx, "claude", "2.1.323", install, false)
	if st.Latest != "" || st.Available || st.Installed != "2.1.323" {
		t.Errorf("offline first check: %+v", st)
	}
	clk.advance(time.Hour)
	ch.Check(ctx, "claude", "2.1.323", install, false)
	if l.asked.Load() != 1 {
		t.Errorf("failed lookup should be cached for TTL; got %d lookups", l.asked.Load())
	}

	// Once a version succeeds, a subsequent forced failure retains the last known Latest.
	l.mu.Lock()
	l.err = nil
	l.latest = "2.1.330"
	l.mu.Unlock()
	ch.Check(ctx, "claude", "2.1.323", install, true)

	l.mu.Lock()
	l.err = errors.New("offline again")
	l.mu.Unlock()
	st = ch.Check(ctx, "claude", "2.1.323", install, true)
	if st.Latest != "2.1.330" || !st.Available {
		t.Errorf("failure after known version: %+v, want prior Latest preserved", st)
	}

	// Nil lookup never queries and preserves Manual/Command.
	nilChecker := NewChecker(nil, "")
	manualInstall := Install{Source: install.Source, Command: []string{"sudo", "claude", "update"}, Manual: "needs sudo"}
	st = nilChecker.Check(ctx, "claude", "2.1.323", manualInstall, true)
	if st.Latest != "" || st.Available || st.Manual != "needs sudo" || !slices.Equal(st.Command, manualInstall.Command) {
		t.Errorf("nil lookup check: %+v", st)
	}
}

func TestCheckerConcurrentDeduplication(t *testing.T) {
	install := Install{
		Source:  Source{URL: "https://registry.example/claude/latest", Field: "version"},
		Command: []string{"claude", "update"},
	}
	l := &fakeLookup{latest: "2.1.330", gate: make(chan struct{})}
	ch := NewChecker(l, filepath.Join(t.TempDir(), "cli-versions.json"))

	// Also launch one caller whose context cancels while waiting; the shared
	// lookup must still complete for the remaining waiters.
	cancelCtx, cancel := context.WithCancel(context.Background())
	var cancelDone sync.WaitGroup
	var canceledStatus Status
	cancelDone.Go(func() {
		canceledStatus = ch.Check(cancelCtx, "claude", "2.1.323", install, true)
	})

	var wg sync.WaitGroup
	results := make([]Status, 4)
	for i := range results {
		wg.Go(func() {
			results[i] = ch.Check(context.Background(), "claude", "2.1.323", install, true)
		})
	}

	deadline := time.Now().Add(2 * time.Second)
	for l.asked.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)

	cancel()
	cancelDone.Wait()
	if canceledStatus.Latest != "" {
		t.Errorf("canceled caller got Latest=%q, want empty", canceledStatus.Latest)
	}

	close(l.gate)
	wg.Wait()

	if n := l.asked.Load(); n != 1 {
		t.Errorf("concurrent checks made %d lookups, want 1", n)
	}
	for i, st := range results {
		if st.Latest != "2.1.330" || !st.Available {
			t.Errorf("waiter %d got %+v, want Latest=2.1.330 Available=true", i, st)
		}
	}
}

// --- Runner / RunUpdate Tests ---

func TestRunUpdateSuccessEnvAndErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command tests require POSIX sh")
	}

	out, err := RunUpdate(context.Background(), []string{"sh", "-c", "printf 'out:%s\n' \"$NOVA_TEST_ENV\"; printf 'err:ok\n' >&2"}, []string{"NOVA_TEST_ENV=works"})
	if err != nil {
		t.Fatalf("RunUpdate failed: %v (output=%q)", err, out)
	}
	if !strings.Contains(out, "out:works") || !strings.Contains(out, "err:ok") {
		t.Errorf("output = %q, want both stdout with env override and stderr", out)
	}

	// Non-zero exit preserves output and returns wrapped error.
	out, err = RunUpdate(context.Background(), []string{"sh", "-c", "printf 'boom'; exit 3"}, nil)
	if err == nil {
		t.Fatal("expected error for non-zero exit")
	}
	if out != "boom" {
		t.Errorf("output = %q, want boom", out)
	}

	// Empty command fails cleanly.
	if _, err := RunUpdate(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error for empty command")
	}
}

func TestRunnerBoundedOutputTail(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command tests require POSIX sh")
	}

	r := Runner{Timeout: 5 * time.Second, MaxOutput: 12}
	out, err := r.Run(context.Background(), []string{"sh", "-c", "printf '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ'"}, nil)
	if err != nil {
		t.Fatalf("Runner.Run failed: %v", err)
	}
	if out != "OPQRSTUVWXYZ" {
		t.Errorf("tail output = %q, want OPQRSTUVWXYZ", out)
	}

	// Verify tailBuffer directly at the default 64 KiB boundary.
	tb := &tailBuffer{limit: DefaultMaxOutput}
	chunk := strings.Repeat("a", 40<<10)
	tailMarker := strings.Repeat("Z", 1024)
	_, _ = tb.Write([]byte(chunk))
	_, _ = tb.Write([]byte(chunk))
	_, _ = tb.Write([]byte(tailMarker))
	got := tb.String()
	if len(got) != DefaultMaxOutput {
		t.Fatalf("tailBuffer len = %d, want %d", len(got), DefaultMaxOutput)
	}
	if !strings.HasSuffix(got, tailMarker) {
		t.Errorf("tailBuffer did not preserve trailing marker")
	}
}

func TestRunnerTimeoutKillsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group test requires Unix")
	}

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := `sleep 30 & echo $! > "` + pidFile + `"; echo ready; wait`
	r := Runner{Timeout: 200 * time.Millisecond, WaitDelay: 250 * time.Millisecond}

	start := time.Now()
	out, err := r.Run(context.Background(), []string{"sh", "-c", script}, nil)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded (out=%q)", err, out)
	}
	if elapsed > 3*time.Second {
		t.Errorf("timeout took %s, expected fast process-group cleanup", elapsed)
	}

	// Verify spawned child process was terminated when its process group was killed.
	if b, readErr := os.ReadFile(pidFile); readErr == nil {
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(b)))
		if parseErr == nil && pid > 0 {
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if proc, _ := os.FindProcess(pid); proc != nil {
					if err := signalZero(pid); err != nil {
						return // process is gone
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Errorf("child process %d survived process-group kill", pid)
		}
	}
}

func TestRunnerContextCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell command test requires POSIX sh")
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()

	r := Runner{Timeout: 10 * time.Second, WaitDelay: 250 * time.Millisecond}
	_, err := r.Run(ctx, []string{"sh", "-c", "sleep 30"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
