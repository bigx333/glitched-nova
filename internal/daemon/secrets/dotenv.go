package secrets

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
	left := maps.Clone(values)
	var out strings.Builder
	sc := bufio.NewScanner(strings.NewReader(string(b)))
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
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(left)) {
		out.WriteString(name + "=" + dotenvQuote(left[name]) + "\n")
	}
	return replace(path, out.String())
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
