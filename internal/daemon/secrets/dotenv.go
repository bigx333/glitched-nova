package secrets

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
)

// EnvFile resolves the dotenv file rel inside workspace and verifies that it
// stays within workspace without traversing symlinks and that git ignores it,
// so secret values written there can never be accidentally committed.
func EnvFile(workspace, rel string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("env_file requires a non-empty workspace path")
	}
	canonWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("env_file: resolve workspace: %w", err)
	}
	canonWorkspace = filepath.Clean(canonWorkspace)

	if rel == "" || rel == "." || strings.ContainsRune(rel, 0) || filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("env_file %q must be a relative path inside the thread's workspace", rel)
	}
	cleanRel := filepath.Clean(rel)
	if cleanRel == "." {
		return "", fmt.Errorf("env_file %q must be a relative path inside the thread's workspace", rel)
	}

	parts := strings.Split(filepath.ToSlash(cleanRel), "/")
	cur := canonWorkspace
	deepestExisting := canonWorkspace
	remainingIdx := 0
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		isLeaf := i == len(parts)-1
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			return "", fmt.Errorf("env_file %q: %w", rel, err)
		}
		if isLeaf {
			if !fi.Mode().IsRegular() {
				return "", fmt.Errorf("env_file %q is not a regular file", rel)
			}
		} else if fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("env_file %q traverses a symlink", rel)
		} else if !fi.IsDir() {
			return "", fmt.Errorf("env_file %q has non-directory parent component", rel)
		}
		deepestExisting = cur
		remainingIdx = i + 1
	}

	resolvedAncestor, err := filepath.EvalSymlinks(deepestExisting)
	if err != nil {
		return "", fmt.Errorf("env_file %q: resolve path: %w", rel, err)
	}
	resolvedParts := append([]string{resolvedAncestor}, parts[remainingIdx:]...)
	resolved := filepath.Clean(filepath.Join(resolvedParts...))
	relCheck, err := filepath.Rel(canonWorkspace, resolved)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("env_file %q escapes workspace", rel)
	}

	cmd := exec.Command("git", "-C", canonWorkspace, "check-ignore", "-q", "--", cleanRel)
	cmd.Env = git.SafeEnv(os.Environ())
	switch err := cmd.Run(); {
	case err == nil:
		return resolved, nil
	case cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1:
		return "", fmt.Errorf("env_file %q is not ignored by git, so its values could be committed; add it to .gitignore first", rel)
	default:
		return "", fmt.Errorf("env_file %q: git could not verify whether it is ignored: %v", rel, err)
	}
}

var assignment = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=`)

// WriteDotenv sets values in the dotenv file at path: an assignment of
// each name already there is replaced in place (deduplicating repeated
// occurrences of updated keys), and new names are appended in sorted order.
// Comments and unrelated lines stay untouched.
func WriteDotenv(path string, values map[string]string) error {
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("env_file %q is not a regular file", path)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	content, err := formatDotenv(b, values)
	if err != nil {
		return err
	}
	return replace(path, content)
}

// WriteDotenvInWorkspace validates rel against workspace and gitignore, then
// reads and atomically replaces rel strictly through an os.Root handle bound to
// the canonical workspace directory so parent-directory symlink swaps cannot
// escape workspace during the write.
func WriteDotenvInWorkspace(workspace, rel string, values map[string]string) (string, error) {
	resolved, err := EnvFile(workspace, rel)
	if err != nil {
		return "", err
	}
	canonWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", fmt.Errorf("env_file: resolve workspace: %w", err)
	}
	canonWorkspace = filepath.Clean(canonWorkspace)
	cleanRel := filepath.Clean(rel)

	root, err := os.OpenRoot(canonWorkspace)
	if err != nil {
		return "", fmt.Errorf("env_file: open workspace root: %w", err)
	}
	defer root.Close()

	var existing []byte
	if f, err := root.Open(cleanRel); err == nil {
		fi, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return "", statErr
		}
		if !fi.Mode().IsRegular() {
			_ = f.Close()
			return "", fmt.Errorf("env_file %q is not a regular file", rel)
		}
		existing, err = io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	content, err := formatDotenv(existing, values)
	if err != nil {
		return "", err
	}

	parentRel := filepath.Dir(cleanRel)
	if parentRel != "." {
		if err := root.MkdirAll(parentRel, 0o755); err != nil {
			return "", err
		}
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpRel := cleanRel + ".tmp-" + hex.EncodeToString(rnd[:])
	tf, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := tf.WriteString(content)
	closeErr := tf.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = root.Remove(tmpRel)
		return "", err
	}
	if err := root.Rename(tmpRel, cleanRel); err != nil {
		_ = root.Remove(tmpRel)
		return "", err
	}
	return resolved, nil
}

func formatDotenv(existing []byte, values map[string]string) (string, error) {
	left := maps.Clone(values)
	var out strings.Builder
	sc := bufio.NewScanner(strings.NewReader(string(existing)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := assignment.FindStringSubmatch(line); m != nil {
			if v, ok := values[m[1]]; ok {
				if _, first := left[m[1]]; !first {
					continue
				}
				line = m[1] + "=" + dotenvQuote(v)
				delete(left, m[1])
			}
		}
		out.WriteString(line + "\n")
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	for _, name := range slices.Sorted(maps.Keys(left)) {
		out.WriteString(name + "=" + dotenvQuote(left[name]) + "\n")
	}
	return out.String(), nil
}

// dotenvQuote formats v so dotenv parsers read it back verbatim: single quotes
// preserve the value literally when it has no single quote or newlines; values
// with single quotes or newlines use double quotes with escapes.
func dotenvQuote(v string) string {
	if !strings.ContainsAny(v, "'\r\n") {
		return "'" + v + "'"
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "\n", `\n`, "\r", `\r`).Replace(v) + `"`
}
