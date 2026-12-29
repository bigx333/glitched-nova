package git

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// ghTokenTimeout leaves time for the user to answer a keychain prompt that
	// `gh auth token` may raise.
	ghTokenTimeout = 10 * time.Second
	ghUserTimeout  = 5 * time.Second
	// githubUserTTL is how long the account of an unchanged token is reused.
	githubUserTTL = 15 * time.Minute
	// githubUserRetry is how long a failed account lookup is not repeated, so
	// that git works offline without a wait each time.
	githubUserRetry = time.Minute
)

// GitHubLogin is a github.com login that sandboxes may borrow.
type GitHubLogin struct {
	Token   string `json:"-"`
	Account string // Empty when GitHub could not be asked.
	Name    string // Commit identity.
	Email   string
}

// String keeps the token out of anything that formats a login.
func (l GitHubLogin) String() string { return fmt.Sprintf("GitHubLogin(%s)", l.Account) }

// GoString is String for %#v.
func (l GitHubLogin) GoString() string { return l.String() }

// GitHubLoginError says why there is no login and what the user can do.
type GitHubLoginError struct {
	State   protocol.GitHubAccessState
	Message string
	Fix     string
}

func (e *GitHubLoginError) Error() string { return strings.TrimSpace(e.Message + " " + e.Fix) }

type githubUser struct {
	tokenHash [sha256.Size]byte
	account   string
	name      string
	email     string
	rejected  bool
	until     time.Time
}

// WithToolLookup finds gh with resolve when it is not on the process PATH, as
// in a daemon that a desktop app started. gh then runs with the PATH of path.
func WithToolLookup(resolve func(name string) (string, error), path func() string) PullsOption {
	return func(c *PullsClient) { c.resolveTool, c.toolPath = resolve, path }
}

// findGH returns the gh binary, and the PATH it needs when that is not the
// process's own.
func (c *PullsClient) findGH() (bin, path string, err error) {
	bin, err = exec.LookPath(c.ghBin)
	if err == nil {
		return bin, "", nil
	}
	if c.resolveTool == nil || strings.ContainsRune(c.ghBin, os.PathSeparator) {
		return "", "", ErrGHNotFound
	}
	if bin, err = c.resolveTool(c.ghBin); err != nil {
		return "", "", ErrGHNotFound
	}
	if c.toolPath != nil {
		path = c.toolPath()
	}
	return bin, path, nil
}

// GitHubLogin returns the github.com login of this machine: the one of gh, or
// GH_TOKEN or GITHUB_TOKEN. It asks gh each time, so a changed login counts at
// once. Without a login the error is a *GitHubLoginError.
func (c *PullsClient) GitHubLogin(ctx context.Context) (GitHubLogin, error) {
	tok, err := c.githubToken(ctx)
	if err != nil {
		return GitHubLogin{}, err
	}
	u := c.githubUser(ctx, tok)
	if u.rejected {
		return GitHubLogin{}, &GitHubLoginError{
			State:   protocol.GitHubAccessRejected,
			Message: "GitHub refused the login of " + hubMachine() + ": it has expired or was revoked.",
			Fix:     `Run "gh auth login" in a terminal on ` + hubName() + ` to sign in again.`,
		}
	}
	return GitHubLogin{Token: tok, Account: u.account, Name: u.name, Email: u.email}, nil
}

// GitHubLoginStamp changes when gh's stored login does. It only looks at a
// file, so it can be polled without waking the user's keychain.
func (c *PullsClient) GitHubLoginStamp() string {
	fi, err := os.Stat(filepath.Join(GHConfigDir(), "hosts.yml"))
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d/%d", fi.ModTime().UnixNano(), fi.Size())
}

// GHConfigDir is where gh keeps its settings on macOS and Linux.
func GHConfigDir() string {
	if dir := os.Getenv("GH_CONFIG_DIR"); dir != "" {
		return dir
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "gh")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gh")
}

// hubName is the name of this machine, the hub. The app may run on another.
func hubName() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	return "the hub"
}

func hubMachine() string {
	if name := hubName(); name != "the hub" {
		return "the hub (" + name + ")"
	}
	return "the hub"
}

func (c *PullsClient) githubToken(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ghTokenTimeout)
	defer cancel()
	out, err := c.runGHWithEnv(ctx, "", noEnterpriseEnv, "auth", "token", "--hostname", "github.com")
	if err == nil {
		if tok := validToken(string(out)); tok != "" {
			return tok, nil
		}
	}
	if tok := envGitHubToken(); tok != "" {
		return tok, nil
	}
	var failed *GHError
	switch {
	case errors.Is(err, ErrGHNotFound):
		return "", &GitHubLoginError{
			State:   protocol.GitHubAccessNoCLI,
			Message: "GitHub CLI (gh) was not found on " + hubMachine() + ".",
			Fix:     `Install it from https://cli.github.com, then run "gh auth login" in a terminal on ` + hubName() + `. If it is installed already, restart the Nova daemon on ` + hubName() + `.`,
		}
	case ctx.Err() != nil:
		return "", &GitHubLoginError{
			State:   protocol.GitHubAccessTimeout,
			Message: "GitHub CLI (gh) did not answer on " + hubMachine() + ".",
			Fix:     `Unlock the keychain and allow gh to use it if it asks, or run "gh auth token" in a terminal on ` + hubName() + ` to see what it waits for.`,
		}
	case err == nil, errors.Is(err, ErrGHNotAuthenticated), errors.As(err, &failed) && failed.ExitCode > 0:
		return "", &GitHubLoginError{
			State:   protocol.GitHubAccessSignedOut,
			Message: "GitHub CLI (gh) isn't signed in to github.com on " + hubMachine() + ".",
			Fix:     `Run "gh auth login" in a terminal on ` + hubName() + `.`,
		}
	}
	return "", &GitHubLoginError{
		State:   protocol.GitHubAccessError,
		Message: "GitHub CLI (gh) could not be started on " + hubMachine() + ".",
		Fix:     `Check that "gh auth status" works in a terminal on ` + hubName() + `.`,
	}
}

// githubUser returns the account and commit identity of tok, falling back to
// the git config of this machine for the identity.
func (c *PullsClient) githubUser(ctx context.Context, tok string) githubUser {
	hash := sha256.Sum256([]byte(tok))
	c.githubUserMu.Lock()
	defer c.githubUserMu.Unlock()
	if c.lastUser.tokenHash == hash && time.Now().Before(c.lastUser.until) {
		return c.lastUser
	}
	next := githubUser{tokenHash: hash, until: time.Now().Add(githubUserRetry)}
	apiCtx, cancel := context.WithTimeout(ctx, ghUserTimeout)
	defer cancel()
	// Ask about exactly this token: gh may have a newer login by now.
	env := map[string]string{"GH_TOKEN": tok}
	for k, v := range noEnterpriseEnv {
		env[k] = v
	}
	out, err := c.runGHWithEnv(apiCtx, "", env, "api", "--hostname", "github.com", "user")
	if err == nil {
		var u struct {
			Login string  `json:"login"`
			ID    int64   `json:"id"`
			Email *string `json:"email"`
		}
		if json.Unmarshal(out, &u) == nil {
			next.account = identityValue(u.Login)
			next.name = next.account
			if u.Email != nil {
				next.email = identityValue(*u.Email)
			}
			if next.email == "" && u.ID > 0 && next.name != "" {
				next.email = fmt.Sprintf("%d+%s@users.noreply.github.com", u.ID, next.name)
			}
		}
		if next.account != "" {
			next.until = time.Now().Add(githubUserTTL)
		}
	} else if msg := err.Error(); strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "Bad credentials") {
		next.rejected = true
	} else if c.lastUser.tokenHash == hash && c.lastUser.account != "" {
		// GitHub is out of reach, but the token is still that account's.
		next.account, next.name, next.email = c.lastUser.account, c.lastUser.name, c.lastUser.email
	}
	if c.runner != nil && !next.rejected {
		if next.name == "" {
			next.name = c.gitConfigValue(ctx, "user.name")
		}
		if next.email == "" {
			next.email = c.gitConfigValue(ctx, "user.email")
		}
	}
	if ctx.Err() == nil {
		c.lastUser = next
	}
	return next
}
