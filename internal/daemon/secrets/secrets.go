// Package secrets is the vault of credentials users give agents: a folder
// per thread, outside every workspace, on the host that runs the thread.
// Nothing in it is logged, committed or sent anywhere but to the agent's
// own commands, which read its files.
package secrets

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// EnvScript is the name of the script in a thread's folder that exports
// every value it holds.
const EnvScript = "env"

// ClaudeEnv is the script Claude Code sources before each Bash command, as
// CLAUDE_ENV_FILE: it sources EnvScript. Claude's hooks may append to it,
// so it is written once and never rewritten.
const ClaudeEnv = "claude.env"

// restorePoolToken lets a `claude` run from an account-pool thread's shell use
// the pool too: in host-managed mode Claude Code strips the token from the
// environment of its tools.
const restorePoolToken = `if [ -n "${CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST:-}" ]; then export ANTHROPIC_AUTH_TOKEN="${ANTHROPIC_AUTH_TOKEN:-${NOVA_ACCOUNT_POOL_PARENT_TOKEN:-}}"; fi` + "\n"

// MaxSecret is the maximum recommended size in bytes for a single secret value.
const MaxSecret = 16 << 10

// ErrDeleted is returned for a deleted thread, which the vault keeps nothing of.
var ErrDeleted = errors.New("secrets: the thread is deleted")

// ErrInvalidThreadID is returned when a thread ID is not a safe path component.
var ErrInvalidThreadID = errors.New("secrets: invalid thread ID")

var (
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	threadIDRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,254}$`)
)

// ValidEnvName reports whether name may name a secret environment variable:
// it must match ^[A-Za-z_][A-Za-z0-9_]*$ and must not collide (even
// case-insensitively on macOS APFS) with EnvScript ("env") or ClaudeEnv ("claude.env").
func ValidEnvName(name string) bool {
	if !envNameRe.MatchString(name) {
		return false
	}
	if strings.EqualFold(name, EnvScript) || strings.EqualFold(name, ClaudeEnv) {
		return false
	}
	return true
}

// ValidThreadID reports whether threadID is a safe single path component for a
// per-thread vault folder.
func ValidThreadID(threadID string) bool {
	if !threadIDRe.MatchString(threadID) {
		return false
	}
	if threadID == "." || threadID == ".." || strings.ContainsAny(threadID, "/\\\x00") {
		return false
	}
	return filepath.IsLocal(threadID)
}

// Vault keeps each thread's values in Dir/<threadID>.
type Vault struct {
	dir string

	mu      sync.Mutex
	loaded  map[string]map[string]string
	ever    map[string]map[string][]string // every value each thread held while the vault was in use, by name
	deleted map[string]bool                // threads Delete deleted, which hold nothing more
	unsure  map[string]bool                // threads whose values the vault can't all tell
	scanned bool                           // the vault has read every thread's folder
	scan    sync.Once
	held    atomic.Pointer[Held] // read without mu
}

// Held is what the vault's threads have held, as the provider log checks
// lines against: every value any of them held while the vault was in
// use, those since replaced or forgotten too, as an agent may still hold
// one, or find it in a workspace another thread's was written to.
// Complete is that the vault has read every thread's folder, can read all
// of its values, and found its environment script agrees, and is writing
// none. Values from before the vault was in use can't be known.
type Held struct {
	Values   []string
	Complete bool
}

// Under returns the vault's folder inside a daemon data directory.
func Under(dataDir string) string { return filepath.Join(dataDir, "secrets") }

// New creates a Vault rooted at dir.
func New(dir string) *Vault {
	return &Vault{
		dir:     dir,
		loaded:  map[string]map[string]string{},
		ever:    map[string]map[string][]string{},
		deleted: map[string]bool{},
		unsure:  map[string]bool{},
	}
}

// Dir returns threadID's vault folder, or "" if threadID is invalid.
func (v *Vault) Dir(threadID string) string {
	if !ValidThreadID(threadID) {
		return ""
	}
	return filepath.Join(v.dir, threadID)
}

// EnvScriptPath returns the path to threadID's POSIX env export script,
// or "" if threadID is invalid.
func (v *Vault) EnvScriptPath(threadID string) string {
	dir := v.Dir(threadID)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, EnvScript)
}

// ClaudeEnvPath returns the path to threadID's CLAUDE_ENV_FILE script,
// or "" if threadID is invalid.
func (v *Vault) ClaudeEnvPath(threadID string) string {
	dir := v.Dir(threadID)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, ClaudeEnv)
}

// FilePath returns the path to a single secret file for name in threadID's
// vault folder, or "" if threadID or name is invalid.
func (v *Vault) FilePath(threadID, name string) string {
	dir := v.Dir(threadID)
	if dir == "" || !ValidEnvName(name) {
		return ""
	}
	return filepath.Join(dir, name)
}

// Prepare makes threadID's folder with an empty EnvScript and ClaudeEnv, if
// it has none, and returns the folder.
func (v *Vault) Prepare(threadID string) (string, error) {
	if !ValidThreadID(threadID) {
		return "", fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.prepareLocked(threadID)
}

func (v *Vault) prepareLocked(threadID string) (string, error) {
	if v.deleted[threadID] {
		return "", ErrDeleted
	}
	dir := v.Dir(threadID)
	if dir == "" {
		return "", fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	for name, content := range map[string]string{
		EnvScript: "",
		ClaudeEnv: ". " + quote(filepath.Join(dir, EnvScript)) + "\n" + restorePoolToken,
	} {
		err := create(filepath.Join(dir, name), content)
		if errors.Is(err, fs.ErrExist) {
			err = regular(filepath.Join(dir, name))
		}
		if err != nil {
			return "", err
		}
	}
	return dir, nil
}

const (
	globalVaultID      = "_global"
	projectVaultPrefix = "_proj_"
)

func projectVaultID(projectID string) (string, error) {
	id := projectVaultPrefix + projectID
	if !ValidThreadID(projectID) || !ValidThreadID(id) {
		return "", fmt.Errorf("%w: %q", ErrInvalidThreadID, projectID)
	}
	return id, nil
}

// Put keeps values for threadID, each replacing what the thread held under
// its name, and rewrites EnvScript with all of them.
func (v *Vault) Put(threadID string, values map[string]string) error {
	if !ValidThreadID(threadID) {
		return fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.putLocked(threadID, values)
}

// PutProject stores project-scoped credentials in the vault under _proj_<projectID>.
func (v *Vault) PutProject(projectID string, values map[string]string) error {
	id, err := projectVaultID(projectID)
	if err != nil {
		return err
	}
	return v.Put(id, values)
}

// PutGlobal stores global credentials in the vault under _global.
func (v *Vault) PutGlobal(values map[string]string) error {
	return v.Put(globalVaultID, values)
}

// SeedThread copies any existing global then project credentials into threadID's
// vault without overwriting keys already set on threadID.
func (v *Vault) SeedThread(threadID, projectID string) error {
	if !ValidThreadID(threadID) {
		return fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	var projID string
	if projectID != "" {
		var err error
		projID, err = projectVaultID(projectID)
		if err != nil {
			return err
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.deleted[threadID] {
		return ErrDeleted
	}
	existing, err := v.valuesLocked(threadID)
	if err != nil {
		return err
	}

	merged := map[string]string{}
	for _, scopeID := range []string{globalVaultID, projID} {
		if scopeID == "" {
			continue
		}
		vals, err := v.valuesLocked(scopeID)
		if err != nil {
			if errors.Is(err, ErrDeleted) {
				continue
			}
			return err
		}
		for k, val := range vals {
			if ValidEnvName(k) {
				merged[k] = val
			}
		}
	}
	for k := range existing {
		delete(merged, k)
	}
	if len(merged) == 0 {
		return nil
	}
	return v.putLocked(threadID, merged)
}

func (v *Vault) putLocked(threadID string, values map[string]string) (err error) {
	if v.deleted[threadID] {
		return ErrDeleted
	}
	for name := range values {
		if !ValidEnvName(name) {
			return fmt.Errorf("secrets: %q is not a valid environment variable name", name)
		}
	}
	dir, err := v.prepareLocked(threadID)
	if err != nil {
		return err
	}
	all, err := v.valuesLocked(threadID)
	if err != nil {
		return err
	}
	all = maps.Clone(all)
	if h := v.held.Load(); h != nil {
		v.held.Store(&Held{Values: h.Values})
	}
	defer func() {
		if err != nil {
			delete(v.loaded, threadID)
		}
		v.checkLocked(threadID)
		v.publishLocked()
	}()
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		v.everLocked(threadID, name, value)
		if err := replace(filepath.Join(dir, name), value); err != nil {
			return err
		}
		all[name] = value
	}
	if err := replace(filepath.Join(dir, EnvScript), script(all)); err != nil {
		return err
	}
	v.loaded[threadID] = all
	return nil
}

// Values returns threadID's current values by name; empty for a thread that
// holds none or has an invalid ID. The returned map is owned by the vault:
// callers must not mutate it.
func (v *Vault) Values(threadID string) map[string]string {
	if !ValidThreadID(threadID) {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	all, _ := v.valuesLocked(threadID)
	return all
}

// RedactValues returns every value threadID currently holds or previously
// held while the vault was in use (including rotated or forgotten values),
// for output redaction.
func (v *Vault) RedactValues(threadID string) map[string]string {
	if !ValidThreadID(threadID) {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	cur, _ := v.valuesLocked(threadID)
	ever := v.ever[threadID]
	if len(cur) == 0 && len(ever) == 0 {
		return nil
	}
	out := make(map[string]string, len(cur)+len(ever))
	for k, val := range cur {
		out[k] = val
	}
	for k, vals := range ever {
		for i, val := range vals {
			if existing, ok := out[k]; !ok {
				out[k] = val
			} else if existing != val {
				out[fmt.Sprintf("%s#%d", k, i+1)] = val
			}
		}
	}
	return out
}

func (v *Vault) valuesLocked(threadID string) (map[string]string, error) {
	if v.deleted[threadID] {
		return nil, ErrDeleted
	}
	if all, ok := v.loaded[threadID]; ok {
		return all, nil
	}
	dir := v.Dir(threadID)
	if dir == "" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	all := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	envInfo, _ := os.Lstat(filepath.Join(dir, EnvScript))
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == EnvScript || e.Name() == ClaudeEnv {
			continue
		}
		if !ValidEnvName(e.Name()) {
			// A vault written by an earlier build on a case-sensitive volume
			// may hold a legacy ENV file distinct from EnvScript; keep reading
			// it so redaction never drops existing secrets on upgrade.
			if !strings.EqualFold(e.Name(), EnvScript) {
				continue
			}
			info, err := e.Info()
			if err != nil || (envInfo != nil && os.SameFile(info, envInfo)) {
				continue
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		all[e.Name()] = string(b)
		v.everLocked(threadID, e.Name(), string(b))
	}
	v.loaded[threadID] = all
	return all, nil
}

// Held is what the vault's threads have held, as last known, which it
// reads without waiting on the vault: none, incomplete, until the vault
// has read every thread's folder, which the first call starts.
func (v *Vault) Held() Held {
	v.scan.Do(func() { go v.scanAll(false) })
	if h := v.held.Load(); h != nil {
		return *h
	}
	return Held{}
}

// HeldByAll is Held once the vault has read every thread's folder.
func (v *Vault) HeldByAll() Held {
	v.scanAll(true)
	return v.Held()
}

// scanAll reads every thread's folder, for Held, or only if none has yet.
func (v *Vault) scanAll(once bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if once && v.scanned {
		return
	}
	defer v.publishLocked()
	entries, err := os.ReadDir(v.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, e := range entries {
		if ValidThreadID(e.Name()) && e.IsDir() && !v.deleted[e.Name()] {
			v.checkLocked(e.Name())
		}
	}
	v.scanned = true
}

// checkLocked has the vault note whether it can tell all threadID's values:
// whether it can read them, and its environment script exports them.
func (v *Vault) checkLocked(threadID string) {
	if v.deleted[threadID] {
		delete(v.unsure, threadID)
		return
	}
	all, err := v.valuesLocked(threadID)
	if err == nil {
		path := filepath.Join(v.Dir(threadID), EnvScript)
		var b []byte
		if err = regular(path); err == nil {
			b, err = os.ReadFile(path)
		}
		if errors.Is(err, fs.ErrNotExist) && len(all) == 0 {
			err = nil
		} else if err == nil && string(b) != script(all) {
			err = errors.New("secrets: the environment script disagrees")
		}
	}
	if err != nil {
		v.unsure[threadID] = true
	} else {
		delete(v.unsure, threadID)
	}
}

// publishLocked has Held say what the vault knows now.
func (v *Vault) publishLocked() {
	h := Held{Complete: v.scanned && len(v.unsure) == 0}
	for _, held := range v.ever {
		for _, values := range held {
			h.Values = append(h.Values, values...)
		}
	}
	v.held.Store(&h)
}

// script is EnvScript exporting all.
func script(all map[string]string) string {
	var env strings.Builder
	for _, name := range slices.Sorted(maps.Keys(all)) {
		fmt.Fprintf(&env, "export %s=%s\n", name, quote(all[name]))
	}
	return env.String()
}

// everLocked adds value to what threadID has held under name.
func (v *Vault) everLocked(threadID, name, value string) {
	held := v.ever[threadID]
	if held == nil {
		held = map[string][]string{}
		v.ever[threadID] = held
	}
	if !slices.Contains(held[name], value) {
		held[name] = append(held[name], value)
	}
}

// Forget removes secret files for threadID after recording any on-disk values
// in v.ever so active consumers still redact them (even after a restart).
// When names is empty, it deletes threadID's entire folder and everything in it.
// When names are provided, it removes only those secret files and rewrites
// EnvScript with the remaining values. If reading the folder fails, Forget
// returns the error without deleting anything so no unread secret is lost.
func (v *Vault) Forget(threadID string, names ...string) error {
	if !ValidThreadID(threadID) {
		return fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(names) > 0 {
		if v.deleted[threadID] {
			return ErrDeleted
		}
		for _, name := range names {
			if !ValidEnvName(name) {
				return fmt.Errorf("secrets: %q is not a valid environment variable name", name)
			}
		}
		defer v.publishLocked()
		defer v.checkLocked(threadID)
		all, err := v.valuesLocked(threadID)
		if err != nil {
			return err
		}
		all = maps.Clone(all)
		dir := v.Dir(threadID)
		changed := false
		for _, name := range names {
			if _, ok := all[name]; ok {
				delete(all, name)
				changed = true
			}
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				delete(v.loaded, threadID)
				return err
			}
		}
		envPath := filepath.Join(dir, EnvScript)
		if _, statErr := os.Lstat(envPath); statErr == nil || changed {
			if _, dirErr := os.Stat(dir); dirErr == nil {
				if err := replace(envPath, script(all)); err != nil {
					delete(v.loaded, threadID)
					return err
				}
			}
		}
		v.loaded[threadID] = all
		return nil
	}

	defer v.publishLocked()
	defer v.checkLocked(threadID)
	if _, err := v.valuesLocked(threadID); err != nil && !errors.Is(err, ErrDeleted) {
		return err
	}
	delete(v.loaded, threadID)
	return os.RemoveAll(v.Dir(threadID))
}

// Delete forgets threadID, and every value it has held, for good: for a
// thread that is deleted, which nothing speaks for anymore. The vault
// keeps nothing more of it.
func (v *Vault) Delete(threadID string) error {
	if !ValidThreadID(threadID) {
		return fmt.Errorf("%w: %q", ErrInvalidThreadID, threadID)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	defer v.publishLocked()
	v.deleted[threadID] = true
	delete(v.loaded, threadID)
	delete(v.ever, threadID)
	delete(v.unsure, threadID)
	return os.RemoveAll(v.Dir(threadID))
}

// quote formats s as a single POSIX shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// regular fails where path is anything but a regular file, such as a FIFO
// whose reading would block.
func regular(path string) error {
	fi, err := os.Lstat(path)
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("secrets: %s is not a regular file", path)
	}
	return err
}

// create writes a new file only the user can read, and fails if path already
// exists, whatever it is.
func create(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// replace puts content at path through a new 0600 file renamed over it, so a
// reader sees the old file or the new one, never a partial write or a symlink target.
func replace(path, content string) error {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	tmp := path + ".tmp-" + hex.EncodeToString(b)
	if err := create(tmp, content); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
