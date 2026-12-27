package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidEnvNameAndThreadID(t *testing.T) {
	for _, valid := range []string{"A", "_", "OPENAI_API_KEY", "api_key_2", "_private123", "myVar", "ENV_VAR", "env_file"} {
		if !ValidEnvName(valid) {
			t.Errorf("ValidEnvName(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", "1KEY", "A-B", "A.B", "../x", "a/b", "env", "ENV", "Env", "eNv", "claude.env", "CLAUDE.ENV", "A B"} {
		if ValidEnvName(invalid) {
			t.Errorf("ValidEnvName(%q) = true, want false", invalid)
		}
	}

	for _, valid := range []string{"thr_123", "thread-abc", "550e8400-e29b-41d4-a716-446655440000", "th.1", "_local"} {
		if !ValidThreadID(valid) {
			t.Errorf("ValidThreadID(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"", ".", "..", "../escape", "a/b", `a\b`, ".hidden", "thr 1", "thr\x001", strings.Repeat("a", 256)} {
		if ValidThreadID(invalid) {
			t.Errorf("ValidThreadID(%q) = true, want false", invalid)
		}
	}
}

func TestPathHelpersAndInvalidThreadID(t *testing.T) {
	dataDir := t.TempDir()
	vaultDir := Under(dataDir)
	if vaultDir != filepath.Join(dataDir, "secrets") {
		t.Fatalf("Under(%q) = %q", dataDir, vaultDir)
	}
	v := New(vaultDir)
	th := "thr_alpha-1"
	if got, want := v.Dir(th), filepath.Join(vaultDir, th); got != want {
		t.Fatalf("Dir = %q, want %q", got, want)
	}
	if got, want := v.EnvScriptPath(th), filepath.Join(vaultDir, th, EnvScript); got != want {
		t.Fatalf("EnvScriptPath = %q, want %q", got, want)
	}
	if got, want := v.ClaudeEnvPath(th), filepath.Join(vaultDir, th, ClaudeEnv); got != want {
		t.Fatalf("ClaudeEnvPath = %q, want %q", got, want)
	}
	if got, want := v.FilePath(th, "OPENAI_API_KEY"), filepath.Join(vaultDir, th, "OPENAI_API_KEY"); got != want {
		t.Fatalf("FilePath = %q, want %q", got, want)
	}
	if got := v.FilePath(th, "ENV"); got != "" {
		t.Fatalf("FilePath(ENV) = %q, want empty", got)
	}
	if got := v.FilePath(th, "../escape"); got != "" {
		t.Fatalf("FilePath(../escape) = %q, want empty", got)
	}

	for _, bad := range []string{"", "..", "../escape", "a/b"} {
		if v.Dir(bad) != "" || v.EnvScriptPath(bad) != "" || v.ClaudeEnvPath(bad) != "" || v.FilePath(bad, "KEY") != "" {
			t.Errorf("path helpers accepted invalid thread ID %q", bad)
		}
		if _, err := v.Prepare(bad); !errors.Is(err, ErrInvalidThreadID) {
			t.Errorf("Prepare(%q) = %v, want ErrInvalidThreadID", bad, err)
		}
		if err := v.Put(bad, map[string]string{"KEY": "secret-val"}); !errors.Is(err, ErrInvalidThreadID) {
			t.Errorf("Put(%q) = %v, want ErrInvalidThreadID", bad, err)
		}
		if err := v.Forget(bad); !errors.Is(err, ErrInvalidThreadID) {
			t.Errorf("Forget(%q) = %v, want ErrInvalidThreadID", bad, err)
		}
		if err := v.Delete(bad); !errors.Is(err, ErrInvalidThreadID) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidThreadID", bad, err)
		}
		if got := v.Values(bad); got != nil {
			t.Errorf("Values(%q) = %v, want nil", bad, got)
		}
		if got := v.RedactValues(bad); got != nil {
			t.Errorf("RedactValues(%q) = %v, want nil", bad, got)
		}
	}
}

func TestPutWritesOwnerOnlyFilesAndAQuotedScript(t *testing.T) {
	v := New(t.TempDir())
	th := "thr_owner_only"
	odd := "a'b\"c$d `e` \x01"
	long := strings.Repeat("k", MaxSecret)
	if err := v.Put(th, map[string]string{"ODD": odd, "LONG": long}); err != nil {
		t.Fatal(err)
	}
	dir := v.Dir(th)
	for _, name := range []string{"", "ODD", "LONG", EnvScript, ClaudeEnv} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o600)
		if name == "" {
			want = 0o700 | os.ModeDir
		}
		if fi.Mode() != want {
			t.Errorf("%q has mode %v, want %v", name, fi.Mode(), want)
		}
	}
	if b, _ := os.ReadFile(v.FilePath(th, "ODD")); string(b) != odd {
		t.Errorf("ODD holds %q", b)
	}
	if got := New(v.dir).Values(th); got["ODD"] != odd || got["LONG"] != long || len(got) != 2 {
		t.Errorf("a new vault reads %d values back, ODD %q", len(got), got["ODD"])
	}
}

func TestClaudeEnvSourcingExportsSecretsInPOSIXShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	v := New(t.TempDir())
	th := "thr_shell_source"
	want := "sk-val'with\"quotes$and spaces"
	if err := v.Put(th, map[string]string{"API_KEY": want}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, "-c", `. "$1" && printf '%s' "$API_KEY"`, "_", v.ClaudeEnvPath(th))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sh sourcing claude.env failed: %v", err)
	}
	if string(out) != want {
		t.Fatalf("sourced API_KEY = %q, want %q", string(out), want)
	}
}

func TestClaudeEnvRestoresPoolTokenForNestedClaude(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	v := New(t.TempDir())
	th := "thr_pooled"
	if _, err := v.Prepare(th); err != nil {
		t.Fatal(err)
	}
	const managed, pool = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1", "NOVA_ACCOUNT_POOL_PARENT_TOKEN=pool"
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{managed, pool}, "pool"},
		{[]string{managed, pool, "ANTHROPIC_AUTH_TOKEN=own"}, "own"},
		{[]string{pool}, "unset"},
	} {
		cmd := exec.Command(sh, "-euc", `. "$1" && printf '%s' "${ANTHROPIC_AUTH_TOKEN-unset}"`, "_", v.ClaudeEnvPath(th))
		cmd.Env = c.env
		if out, err := cmd.Output(); err != nil || string(out) != c.want {
			t.Errorf("env %v: token = %q, %v; want %q", c.env, out, err, c.want)
		}
	}
}

func TestPutReplacesAndForgetDeletes(t *testing.T) {
	v := New(t.TempDir())
	th := "thr_lifecycle"
	if err := v.Put(th, map[string]string{"A": "first-value", "B": "kept-value", "C": "selective-forget"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(th, map[string]string{"A": "second-value"}); err != nil {
		t.Fatal(err)
	}
	// Selective forget of C keeps A and B intact, rewrites env script, and retains C in RedactValues.
	if err := v.Forget(th, "C"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.FilePath(th, "C")); !os.IsNotExist(err) {
		t.Errorf("selectively forgotten file C still exists: %v", err)
	}
	env, _ := os.ReadFile(v.EnvScriptPath(th))
	if string(env) != "export A='second-value'\nexport B='kept-value'\n" {
		t.Errorf("env is %q", env)
	}
	if got := v.Values(th); len(got) != 2 || got["A"] != "second-value" || got["B"] != "kept-value" {
		t.Errorf("Values after selective forget = %v", got)
	}
	// Full forget deletes the folder.
	if err := v.Forget(th); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(v.Dir(th)); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if len(v.Values(th)) != 0 {
		t.Error("a forgotten thread still has values")
	}
	// RedactValues retains previously held (rotated and forgotten) values
	// until Delete so active consumers never leak stale secrets.
	rv := v.RedactValues(th)
	var held []string
	for _, val := range rv {
		held = append(held, val)
	}
	for _, want := range []string{"first-value", "second-value", "kept-value", "selective-forget"} {
		if !slices.Contains(held, want) {
			t.Errorf("RedactValues after rotate+forget = %v, want %q retained", rv, want)
		}
	}
	if err := v.Put(th, map[string]string{"ENV": "collides-with-env-script"}); err == nil {
		t.Error("Vault.Put accepted ENV, which collides with EnvScript on case-insensitive volumes")
	}
	if err := v.Put(th, map[string]string{"env": "collides-with-env-script"}); err == nil {
		t.Error("Vault.Put accepted env, which collides with EnvScript")
	}
	if err := v.Delete(th); err != nil {
		t.Fatal(err)
	}
	if len(v.RedactValues(th)) != 0 {
		t.Errorf("RedactValues after Delete = %v, want empty", v.RedactValues(th))
	}
}

func TestForgetAfterRestartRetainsRedactValues(t *testing.T) {
	dir := t.TempDir()
	th := "thr_restart"
	if err := New(dir).Put(th, map[string]string{"KEY": "persisted-secret-value"}); err != nil {
		t.Fatal(err)
	}
	reopened := New(dir)
	if err := reopened.Forget(th); err != nil {
		t.Fatal(err)
	}
	rv := reopened.RedactValues(th)
	if rv["KEY"] != "persisted-secret-value" {
		t.Fatalf("RedactValues after restart+Forget = %v, want persisted-secret-value retained", rv)
	}
}

func TestLegacyENVFileRetainedOnCaseSensitiveVolume(t *testing.T) {
	dir := t.TempDir()
	th := "thr_legacy_env"
	v := New(dir)
	if _, err := v.Prepare(th); err != nil {
		t.Fatal(err)
	}
	envPath := v.EnvScriptPath(th)
	legacyPath := filepath.Join(v.Dir(th), "ENV")
	if err := os.WriteFile(legacyPath, []byte("legacy-env-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	envInfo, err := os.Lstat(envPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyInfo, err := os.Lstat(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(envInfo, legacyInfo) {
		t.Skip("case-insensitive filesystem; ENV and env are the same file")
	}
	reopened := New(dir)
	if got := reopened.RedactValues(th)["ENV"]; got != "legacy-env-secret" {
		t.Fatalf("RedactValues on legacy ENV file = %v, want legacy-env-secret", reopened.RedactValues(th))
	}
	if err := reopened.Put(th, map[string]string{"ENV": "new-value"}); err == nil {
		t.Fatal("Put accepted new ENV credential")
	}
}

func TestForgetFailsWithoutDeletingUnreadableSecret(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0000")
	}
	dir := t.TempDir()
	th := "thr_unreadable"
	if err := New(dir).Put(th, map[string]string{"KEY": "secret-must-not-vanish"}); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, th, "KEY")
	if err := os.Chmod(keyPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })

	reopened := New(dir)
	if err := reopened.Forget(th); err == nil {
		t.Fatal("Forget succeeded despite unreadable secret file")
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("unreadable secret file was deleted: %v", err)
	}
	if h := scanned(t, reopened); h.Complete {
		t.Fatalf("vault reported Complete=true after unreadable Forget: %+v", h)
	}
}

// scanned is v's Held once the vault has read every thread's folder.
func scanned(t *testing.T, v *Vault) Held {
	t.Helper()
	v.Held()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		v.mu.Lock()
		done := v.scanned
		v.mu.Unlock()
		if done {
			return v.Held()
		}
		if time.Now().After(deadline) {
			t.Fatal("the vault never read its threads' folders")
		}
	}
}

func TestHeldKeepsEveryThreadsValuesUntilDelete(t *testing.T) {
	v := New(t.TempDir())
	th, other := "thr_one", "thr_two"
	for _, value := range []string{"old-value", "new-value"} {
		if err := v.Put(th, map[string]string{"KEY": value}); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Put(other, map[string]string{"KEY": "other-value"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Forget(th); err != nil {
		t.Fatal(err)
	}
	if h := scanned(t, v); !h.Complete || len(h.Values) != 3 || !slices.Contains(h.Values, "old-value") || !slices.Contains(h.Values, "new-value") || !slices.Contains(h.Values, "other-value") {
		t.Errorf("after a replace and a forget, Held is %+v; want every thread's values, complete", h)
	}
	if err := v.Delete(th); err != nil {
		t.Fatal(err)
	}
	if h := v.Held(); !slices.Equal(h.Values, []string{"other-value"}) || !h.Complete {
		t.Errorf("after a delete, Held is %+v; want the other thread's value alone", h)
	}
}

func TestHeldNeverWaits(t *testing.T) {
	dir := t.TempDir()
	th := "thr_cold"
	if err := New(dir).Put(th, map[string]string{"KEY": "cold-value"}); err != nil {
		t.Fatal(err)
	}
	v := New(dir)
	v.mu.Lock()
	if h := v.Held(); len(h.Values) != 0 || h.Complete {
		t.Errorf("before the vault read the folders, Held is %+v; want nothing, incomplete", h)
	}
	v.mu.Unlock()
	if h := scanned(t, v); !h.Complete || !slices.Equal(h.Values, []string{"cold-value"}) {
		t.Errorf("once read, Held is %+v; want the value, complete", h)
	}
}

func TestHeldIsCompleteOnlyWhereEveryScriptAgrees(t *testing.T) {
	for _, c := range []struct {
		name     string
		change   func(dir string) error
		complete bool
	}{
		{"as Put left it", func(string) error { return nil }, true},
		{"a value newer than the script's", func(dir string) error { return os.WriteFile(filepath.Join(dir, "KEY"), []byte("newer"), 0o600) }, false},
		{"a value gone that the script holds", func(dir string) error { return os.Remove(filepath.Join(dir, "KEY")) }, false},
		{"the script gone", func(dir string) error { return os.Remove(filepath.Join(dir, EnvScript)) }, false},
		{"the script no file", func(dir string) error {
			_ = os.Remove(filepath.Join(dir, EnvScript))
			return os.Mkdir(filepath.Join(dir, EnvScript), 0o700)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			th, healthy := "thr_check", "thr_healthy"
			if err := New(dir).Put(th, map[string]string{"KEY": "value-1"}); err != nil {
				t.Fatal(err)
			}
			if err := New(dir).Put(healthy, map[string]string{"KEY": "healthy-value"}); err != nil {
				t.Fatal(err)
			}
			v := New(dir)
			if err := c.change(v.Dir(th)); err != nil {
				t.Fatal(err)
			}
			if h := scanned(t, v); h.Complete != c.complete || !slices.Contains(h.Values, "healthy-value") {
				t.Errorf("Held is %+v, want complete %v, the healthy thread's value too", h, c.complete)
			}
		})
	}
}

func TestAPutsValuesAreHeldBeforeAnAgentCanReadThem(t *testing.T) {
	v := New(t.TempDir())
	th := "thr_race"
	if err := v.Put(th, map[string]string{"KEY": "value-0"}); err != nil {
		t.Fatal(err)
	}
	scanned(t, v)
	file := v.FilePath(th, "KEY")
	stop, done := make(chan struct{}), make(chan struct{})
	var unheld []string
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			b, err := os.ReadFile(file)
			if h := v.Held(); err == nil && h.Complete && !slices.Contains(h.Values, string(b)) {
				unheld = append(unheld, string(b))
			}
		}
	}()
	for i := range 300 {
		if err := v.Put(th, map[string]string{"KEY": fmt.Sprintf("value-%d", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-done
	if len(unheld) > 0 {
		t.Errorf("an agent could read %d values a complete Held lacked, as %q", len(unheld), unheld[0])
	}
}

func TestPrepareReadsNothingForHeld(t *testing.T) {
	v := New(t.TempDir())
	if _, err := v.Prepare("thr_prep"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.scanned || v.held.Load() != nil {
		t.Error("Prepare read the vault for Held")
	}
}

func TestDeleteIsForGood(t *testing.T) {
	v := New(t.TempDir())
	th := "thr_deleted"
	if err := v.Delete(th); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(th, map[string]string{"KEY": "late"}); !errors.Is(err, ErrDeleted) {
		t.Errorf("a Put after Delete: %v, want ErrDeleted", err)
	}
	if _, err := v.Prepare(th); !errors.Is(err, ErrDeleted) {
		t.Errorf("a Prepare after Delete: %v, want ErrDeleted", err)
	}
	if err := v.Forget(th, "KEY"); !errors.Is(err, ErrDeleted) {
		t.Errorf("a selective Forget after Delete: %v, want ErrDeleted", err)
	}
	if _, err := os.Stat(v.Dir(th)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the deleted thread's folder: %v, want none", err)
	}
}

func TestPutRefusesANameThatIsNoVariable(t *testing.T) {
	v := New(t.TempDir())
	for _, bad := range []string{"../x", "env", "ENV", "claude.env", "1BAD", "A-B"} {
		if err := v.Put("thr_bad_name", map[string]string{bad: "value-123"}); err == nil {
			t.Fatalf("Put accepted invalid variable name %q", bad)
		}
	}
}

func TestPrepareKeepsWhatAHookAppended(t *testing.T) {
	v := New(t.TempDir())
	th := "thr_hook"
	dir, err := v.Prepare(th)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, ClaudeEnv), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("export HOOK=1\n")
	_ = f.Close()
	if err := v.Put(th, map[string]string{"A": "value-123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Prepare(th); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ClaudeEnv))
	if !strings.HasSuffix(string(b), "export HOOK=1\n") || !strings.HasPrefix(string(b), ". ") {
		t.Errorf("claude.env is %q", b)
	}
}

func TestEnvFileGitIgnoreEnforcement(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// 1. Non-git directory is rejected because git cannot verify ignore rules.
	nonGit := t.TempDir()
	if _, err := EnvFile(nonGit, ".env.local"); err == nil {
		t.Fatal("EnvFile accepted path in non-git directory")
	}

	// 2. Initialize a temporary git repo with .gitignore ignoring .env.local and secrets/*.env.
	repo := t.TempDir()
	initCmd := exec.Command("git", "-C", repo, "init", "-q")
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v (%s)", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env.local\nsecrets/*.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Ignored file succeeds.
	canonRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := EnvFile(repo, ".env.local")
	if err != nil {
		t.Fatalf("EnvFile(.env.local) unexpected error: %v", err)
	}
	if got != filepath.Join(canonRepo, ".env.local") {
		t.Fatalf("EnvFile(.env.local) = %q, want %q", got, filepath.Join(canonRepo, ".env.local"))
	}

	// Unignored file is rejected.
	if _, err := EnvFile(repo, ".env"); err == nil || !strings.Contains(err.Error(), "not ignored by git") {
		t.Fatalf("EnvFile(.env) = %v, want git-ignore error", err)
	}

	// Traversal, absolute, empty, and dot paths are rejected.
	for _, bad := range []string{"", ".", "../.env.local", filepath.Join(repo, ".env.local")} {
		if _, err := EnvFile(repo, bad); err == nil {
			t.Errorf("EnvFile(%q) succeeded, want error", bad)
		}
	}

	// Empty workspace is rejected.
	if _, err := EnvFile("", ".env.local"); err == nil {
		t.Error("EnvFile with empty workspace succeeded, want error")
	}

	// Symlink or directory at target path is rejected even if git-ignored.
	symTarget := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(symTarget, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symTarget, filepath.Join(repo, ".env.local")); err != nil {
		t.Fatal(err)
	}
	if _, err := EnvFile(repo, ".env.local"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("EnvFile on symlink = %v, want regular file error", err)
	}
}

func TestEnvFileRejectsParentDirectorySymlinkEscape(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v (%s)", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ignored_link/\nignored.env\nsub/.env.local\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	externalDir := t.TempDir()
	outsideFile := filepath.Join(externalDir, "outside.env")
	const original = "KEEP=original\n"
	if err := os.WriteFile(outsideFile, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(externalDir, filepath.Join(repo, "ignored_link")); err != nil {
		t.Fatal(err)
	}
	if _, err := EnvFile(repo, "ignored_link/outside.env"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("EnvFile(ignored_link/outside.env) = %v, want symlink error", err)
	}
	if _, err := EnvFile(repo, "ignored_link/new.env"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("EnvFile(ignored_link/new.env) = %v, want symlink error", err)
	}

	leafLink := filepath.Join(repo, "ignored.env")
	if err := os.Symlink(outsideFile, leafLink); err != nil {
		t.Fatal(err)
	}
	if _, err := EnvFile(repo, "ignored.env"); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("EnvFile(ignored.env) = %v, want regular file error", err)
	}
	if err := WriteDotenv(leafLink, map[string]string{"KEEP": "overwritten"}); err == nil {
		t.Fatal("WriteDotenv accepted symlink path, want error")
	}

	gotOutside, err := os.ReadFile(outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOutside) != original {
		t.Fatalf("outside.env modified: got %q, want %q", string(gotOutside), original)
	}

	subDir := filepath.Join(repo, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := EnvFile(repo, "sub/.env.local")
	if err != nil {
		t.Fatalf("EnvFile(sub/.env.local) unexpected error: %v", err)
	}
	if want := filepath.Join(canonRepo, "sub", ".env.local"); got != want {
		t.Fatalf("EnvFile(sub/.env.local) = %q, want %q", got, want)
	}
	if err := WriteDotenv(got, map[string]string{"API_KEY": "secret-123"}); err != nil {
		t.Fatalf("WriteDotenv(sub/.env.local): %v", err)
	}
	written, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "API_KEY='secret-123'\n" {
		t.Fatalf("sub/.env.local = %q", string(written))
	}
}

func TestVaultProjectAndGlobalSeeding(t *testing.T) {
	v := New(t.TempDir())
	projID := "proj_seed-1"

	if err := v.SeedThread("thr_empty", projID); err != nil {
		t.Fatalf("SeedThread on empty scopes: %v", err)
	}
	if _, err := os.Stat(v.Dir("thr_empty")); !os.IsNotExist(err) {
		t.Fatalf("SeedThread with empty scopes created thread dir: %v", err)
	}

	for _, bad := range []string{"", "..", "../escape", ".hidden", strings.Repeat("a", 252)} {
		if err := v.PutProject(bad, map[string]string{"KEY": "val"}); !errors.Is(err, ErrInvalidThreadID) {
			t.Errorf("PutProject(%q) = %v, want ErrInvalidThreadID", bad, err)
		}
		if bad != "" {
			if err := v.SeedThread("thr_ok", bad); !errors.Is(err, ErrInvalidThreadID) {
				t.Errorf("SeedThread(thr_ok, %q) = %v, want ErrInvalidThreadID", bad, err)
			}
		}
	}

	if err := v.PutGlobal(map[string]string{
		"GLOBAL_ONLY": "global-secret",
		"SHARED":      "global-shared",
		"OVERRIDDEN":  "global-overridden",
	}); err != nil {
		t.Fatalf("PutGlobal: %v", err)
	}
	if err := v.PutProject(projID, map[string]string{
		"PROJ_ONLY":  "project-secret",
		"SHARED":     "project-shared",
		"OVERRIDDEN": "project-overridden",
	}); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	th := "thr_seeded"
	if err := v.Put(th, map[string]string{"OVERRIDDEN": "thread-secret"}); err != nil {
		t.Fatalf("Put(thread): %v", err)
	}
	if err := v.SeedThread(th, projID); err != nil {
		t.Fatalf("SeedThread: %v", err)
	}

	want := map[string]string{
		"GLOBAL_ONLY": "global-secret",
		"PROJ_ONLY":   "project-secret",
		"SHARED":      "project-shared",
		"OVERRIDDEN":  "thread-secret",
	}
	got := v.Values(th)
	if len(got) != len(want) {
		t.Fatalf("Values(%s) = %v, want %v", th, got, want)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("Values[%q] = %q, want %q", k, got[k], w)
		}
		fi, err := os.Stat(v.FilePath(th, k))
		if err != nil {
			t.Fatalf("stat %s: %v", k, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s perm = %#o, want 0600", k, fi.Mode().Perm())
		}
	}
	for _, scriptPath := range []string{v.EnvScriptPath(th), v.ClaudeEnvPath(th)} {
		fi, err := os.Stat(scriptPath)
		if err != nil {
			t.Fatalf("stat %s: %v", scriptPath, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s perm = %#o, want 0600", scriptPath, fi.Mode().Perm())
		}
	}

	rv := v.RedactValues(th)
	for k, w := range want {
		if rv[k] != w {
			t.Errorf("RedactValues[%q] = %q, want %q", k, rv[k], w)
		}
	}

	if h := scanned(t, New(v.dir)); !h.Complete {
		t.Fatalf("reopened vault Held.Complete = false, want true (%+v)", h)
	}
}

func TestWriteDotenv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env.local")

	initial := strings.Join([]string{
		"# Database & API config",
		"UNRELATED=keep-me",
		"",
		"export OPENAI_API_KEY=old-key",
		"OPENAI_API_KEY=duplicate-old",
		"  SINGLE_QUOTED = old",
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := WriteDotenv(path, map[string]string{
		"OPENAI_API_KEY": "sk-new-secret-123",
		"SINGLE_QUOTED":  `it's a $secret "with" \slash`,
		"NEW_KEY":        "plain-value",
	}); err != nil {
		t.Fatalf("WriteDotenv: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("dotenv mode = %v, want 0600", fi.Mode())
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"# Database & API config",
		"UNRELATED=keep-me",
		"",
		"OPENAI_API_KEY='sk-new-secret-123'",
		`SINGLE_QUOTED="it's a \$secret \"with\" \\slash"`,
		"NEW_KEY='plain-value'",
		"",
	}, "\n")
	if string(b) != want {
		t.Fatalf("WriteDotenv output mismatch:\ngot:\n%s\nwant:\n%s", string(b), want)
	}

	// Creating a brand-new dotenv file works too.
	fresh := filepath.Join(dir, ".env.fresh")
	if err := WriteDotenv(fresh, map[string]string{"B_KEY": "val-b", "A_KEY": "val-a"}); err != nil {
		t.Fatalf("WriteDotenv(fresh): %v", err)
	}
	fb, _ := os.ReadFile(fresh)
	if string(fb) != "A_KEY='val-a'\nB_KEY='val-b'\n" {
		t.Fatalf("fresh dotenv = %q", string(fb))
	}
}

func TestRedact(t *testing.T) {
	values := map[string]string{"KEY": "sk-secret-12345", "PIN": "1234", "INNER": "secret-12"}
	for _, tc := range []struct{ in, want string }{
		{"use sk-secret-12345 now", "use [KEY] now"},
		{"pin 1234 stays", "pin 1234 stays"},
		{"secret-12 alone", "[INNER] alone"},
		{"twice sk-secret-12345sk-secret-12345", "twice [KEY][KEY]"},
		{"no secrets here", "no secrets here"},
	} {
		if got := Redact(tc.in, values); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactStreamCatchesAValueSplitAcrossDeltas(t *testing.T) {
	values := map[string]string{"KEY": "sk-secret-12345", "OTHER": "tok-abcdefgh"}
	var shown strings.Builder
	kept := ""
	for _, d := range []string{"the key is sk-se", "cret-1", "2345, done. sk-", "nothing tok-abc", "defgh!"} {
		out, k := RedactStream(kept+d, values, false)
		shown.WriteString(out)
		kept = k
	}
	out, _ := RedactStream(kept, values, true)
	shown.WriteString(out)
	if got, want := shown.String(), "the key is [KEY], done. sk-nothing [OTHER]!"; got != want {
		t.Errorf("shown %q, want %q", got, want)
	}
}

func TestRedactJSONFindsEscapedValues(t *testing.T) {
	values := map[string]string{"KEY": "a<b>\"c\\d-12345"}
	for _, raw := range []string{
		`{"command":"echo a\u003cb\u003e\"c\\d-12345"}`,
		`{"command":"echo \u0061<b>\"c\\d-12345"}`,
		`{"args":["x",{"a<b>\"c\\d-12345":1}]}`,
	} {
		got := string(RedactJSON(json.RawMessage(raw), values))
		if strings.Contains(got, "d-12345") || !strings.Contains(got, "[KEY]") || !json.Valid([]byte(got)) {
			t.Errorf("RedactJSON(%s) = %s", raw, got)
		}
	}
	for _, raw := range []string{"", "null", `{"a":  "b"}`, "not json"} {
		if got := string(RedactJSON(json.RawMessage(raw), values)); got != raw {
			t.Errorf("RedactJSON(%q) = %q, want it unchanged", raw, got)
		}
	}
	// Non-JSON raw bytes containing a secret still get redacted via fallback.
	rawSecret := `broken json with a<b>"c\d-12345 inside`
	if got := string(RedactJSON(json.RawMessage(rawSecret), values)); got != "broken json with [KEY] inside" {
		t.Errorf("RedactJSON(non-JSON secret) = %q", got)
	}
}

func TestRedactCutAndTail(t *testing.T) {
	vals := map[string]string{"KEY": "abcdefghijkl", "PIN": "1234"}
	for in, want := range map[string]string{
		"x abcdefgh...": "x [KEY]...", "x abcde...": "x abcde...", "x abcdefgh": "x abcdefgh", "abcdefghijkl...": "[KEY]...", "1234...": "1234...",
	} {
		if got := RedactCut(in, vals); got != want {
			t.Errorf("RedactCut(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"efghijkl x": "[KEY] x", "hijkl x": "hijkl x", "x efghijkl": "x efghijkl", "": ""} {
		if got := RedactTail(in, vals); got != want {
			t.Errorf("RedactTail(%q) = %q, want %q", in, got, want)
		}
	}
}
