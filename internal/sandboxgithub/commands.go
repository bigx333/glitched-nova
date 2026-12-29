package sandboxgithub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// requestTimeout is longer than novad takes to give up on the hub.
const requestTimeout = 30 * time.Second

// exitNeedsLogin is gh's own exit code for a missing login.
const exitNeedsLogin = 4

// setupProblem tells agents what not to do about a missing login.
const setupProblem = "This is a setup problem in Nova that the user has to fix. Report it, and don't ask for a token."

// IO is what a command reads, writes and inherits.
type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Environ        []string
}

func (c IO) getenv(key string) string {
	for i := len(c.Environ) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(c.Environ[i], key+"="); ok {
			return v
		}
	}
	return ""
}

// ownToken is a token that the user gave this session, which goes first.
func (c IO) ownToken() string {
	if t := strings.TrimSpace(c.getenv("GH_TOKEN")); t != "" {
		return t
	}
	return strings.TrimSpace(c.getenv("GITHUB_TOKEN"))
}

// Run runs the novad subcommand name, if it is one of this package.
func Run(ctx context.Context, name string, args []string, c IO) (code int, ok bool) {
	if name != credentialCommand && name != ghCommand {
		return 0, false
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	dataDir := fs.String("data-dir", "", "Data directory of the sandbox's novad")
	if err := fs.Parse(args); err != nil {
		return 2, true
	}
	if *dataDir == "" {
		fmt.Fprintf(c.Stderr, "novad %s: --data-dir is required\n", name)
		return 2, true
	}
	if name == ghCommand {
		return runGH(ctx, *dataDir, fs.Args(), c), true
	}
	return runCredential(ctx, *dataDir, fs.Arg(0), c), true
}

// fetch asks the sandbox's novad for the hub's login. Any failure is a state.
func fetch(ctx context.Context, dataDir string) Reply {
	stopped := Reply{Access: protocol.SandboxGitHubAccess{
		State:   protocol.GitHubAccessError,
		Message: "Nova's daemon in this sandbox does not answer.",
		Fix:     "Restart the sandbox in Nova.",
	}}
	info, err := lifecycle.ReadDaemonInfo(dataDir)
	if err != nil || info.Port <= 0 {
		return stopped
	}
	token, err := lifecycle.ReadToken(filepath.Join(dataDir, lifecycle.AgentTokenFileName))
	if err != nil {
		return stopped
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", info.Port, LocalLoginPath), nil)
	if err != nil {
		return stopped
	}
	req.Header.Set("Authorization", "Bearer "+token)
	// A proxy from the environment must not see the login.
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return stopped
	}
	defer resp.Body.Close()
	var r Reply
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r) != nil {
		return stopped
	}
	return r
}

func explain(w io.Writer, a protocol.SandboxGitHubAccess) {
	fmt.Fprintf(w, "nova: GitHub access isn't available in this sandbox. %s\nnova: %s\n", strings.TrimSpace(a.Message+" "+a.Fix), setupProblem)
}

// runCredential is git's credential helper for https://github.com.
func runCredential(ctx context.Context, dataDir, action string, c IO) int {
	if action != "get" {
		return 0 // Nothing is ever stored.
	}
	asked := map[string]string{}
	var input strings.Builder
	for lines := bufio.NewScanner(c.Stdin); lines.Scan() && lines.Text() != ""; {
		k, v, _ := strings.Cut(lines.Text(), "=")
		asked[k] = v
		input.WriteString(lines.Text() + "\n")
	}
	if asked["protocol"] != "https" || asked["host"] != "github.com" {
		return 0
	}
	token := c.ownToken()
	if token == "" {
		if laterHelper(ctx, c.Environ) {
			fmt.Fprintln(c.Stderr, "nova: Another credential helper is set for this command and could store the login, so Nova doesn't lend it. Leave out that helper to use Nova's.")
			return 0
		}
		r := fetch(ctx, dataDir)
		if token = r.Token; token == "" {
			if own := otherHelpers(ctx, dataDir, input.String(), c.Environ); own != "" {
				fmt.Fprint(c.Stdout, own)
				return 0
			}
			explain(c.Stderr, r.Access)
			if r.Access.State != protocol.GitHubAccessOff {
				// Without this git would ask on the terminal, and wait.
				fmt.Fprint(c.Stdout, "quit=1\n")
			}
			return 0
		}
	}
	fmt.Fprintf(c.Stdout, "username=x-access-token\npassword=%s\n", token)
	return 0
}

// isOwnHelper recognizes Nova's helper in git's config.
func isOwnHelper(value string) bool {
	return strings.Contains(value, " "+credentialCommand+" --data-dir ")
}

// laterHelper reports whether git asks another helper after Nova's, as with
// "git -c credential.helper=store". Git hands a login that worked to all.
func laterHelper(ctx context.Context, environ []string) bool {
	cmd := exec.CommandContext(ctx, "git", "config", "-z", "--get-regexp", `^credential\.(.*\.)?helper$`)
	cmd.Env = environ
	out, _ := cmd.Output()
	own, later := false, false
	for entry := range strings.SplitSeq(string(out), "\x00") {
		_, value, _ := strings.Cut(entry, "\n")
		if isOwnHelper(value) {
			own, later = true, false
		} else if value != "" {
			later = true
		}
	}
	return own && later
}

// otherHelpers asks the credential helpers that the sandbox's own git config
// has, which Nova's config hides. Other settings in environ stay, since they
// may keep a repository from running programs.
func otherHelpers(ctx context.Context, dataDir, input string, environ []string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "credential", "fill")
	config := Setup{DataDir: dataDir}.gitConfig()
	for _, e := range environ {
		k, v, _ := strings.Cut(e, "=")
		switch {
		case k == "GIT_ASKPASS" || k == "SSH_ASKPASS":
			continue
		case strings.HasPrefix(k, "GIT_CONFIG_VALUE_") && v == config:
			e = k + "=" + os.DevNull
		case strings.HasPrefix(k, "GIT_CONFIG_VALUE_") && isOwnHelper(v):
			e = k + "=" // This helper must not ask itself.
		}
		cmd.Env = append(cmd.Env, e)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "GIT_ASKPASS=", "SSH_ASKPASS=")
	cmd.Stdin = strings.NewReader(input + "\n")
	out, err := cmd.Output()
	if err != nil || !bytes.Contains(out, []byte("\npassword=")) {
		return ""
	}
	return string(out)
}

// runGH becomes the real gh, with the hub's login in its environment.
func runGH(ctx context.Context, dataDir string, args []string, c IO) int {
	bin := findGH(c.getenv("PATH"), Setup{DataDir: dataDir}.binDir())
	if bin == "" {
		fmt.Fprintln(c.Stderr, "gh: GitHub CLI is not installed in this sandbox (https://cli.github.com)")
		return 127
	}
	env := c.Environ
	hosts := ghHosts(c)
	if len(args) > 1 && args[0] == "auth" && args[1] == "token" && c.ownToken() == "" && hosts == "" {
		fmt.Fprintln(c.Stderr, "nova: The login that Nova lends to this sandbox isn't shown. git and gh use it by themselves.")
	}
	if c.ownToken() == "" && usesLogin(args) && !otherHost(append(slices.Clone(args), c.getenv("GH_REPO")), c.getenv("GH_HOST"), hosts) {
		r := fetch(ctx, dataDir)
		switch {
		case r.Token != "":
			env = append(slices.Clone(env), "GH_TOKEN="+r.Token)
		case strings.Contains(hosts, "github.com:"):
			// The sandbox has a login of its own.
		default:
			explain(c.Stderr, r.Access)
			if r.Access.State != protocol.GitHubAccessOff {
				return exitNeedsLogin
			}
		}
	}
	err := execGH(bin, append([]string{"gh"}, args...), lastWins(env))
	fmt.Fprintf(c.Stderr, "gh: %v\n", err)
	return 126
}

// execGH replaces this process. Tests put another one here.
var execGH = syscall.Exec

// lastWins drops earlier entries of a variable that env has twice.
func lastWins(env []string) []string {
	seen := map[string]bool{}
	var out []string
	for i := len(env) - 1; i >= 0; i-- {
		k, _, _ := strings.Cut(env[i], "=")
		if !seen[k] {
			seen[k] = true
			out = append(out, env[i])
		}
	}
	slices.Reverse(out)
	return out
}

// findGH finds gh on path, other than the wrapper in skip.
func findGH(path, skip string) string {
	wrapper, _ := os.Stat(filepath.Join(skip, "gh"))
	for _, dir := range append(filepath.SplitList(path), "/usr/local/bin", "/usr/bin") {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) == filepath.Clean(skip) {
			continue
		}
		bin := filepath.Join(dir, "gh")
		fi, err := os.Stat(bin)
		if err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 && !(wrapper != nil && os.SameFile(fi, wrapper)) {
			return bin
		}
	}
	return ""
}

// usesLogin reports whether gh args may need a login. Commands that change the
// sandbox's own login refuse to run with a token in the environment.
func usesLogin(args []string) bool {
	if len(args) == 0 || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return false
	}
	switch args[0] {
	case "help", "version", "--version", "completion", "alias", "config":
		return false
	case "auth":
		// "token" and "status --show-token" would print the login.
		return len(args) > 1 && (args[1] == "git-credential" || args[1] == "status" && !slices.ContainsFunc(args[2:], func(a string) bool {
			return strings.HasPrefix(a, "--show-token") || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "t")
		}))
	}
	return true
}

// otherHost reports whether gh might talk to another host with GH_TOKEN, which
// gh also sends to the ghe.com hosts of GitHub Enterprise Cloud.
func otherHost(args []string, ghHost, hosts string) bool {
	if ghHost != "" && !strings.EqualFold(ghHost, "github.com") {
		return true
	}
	if strings.Contains(strings.ToLower(hosts), ".ghe.com") {
		return true
	}
	for i, a := range args {
		if strings.HasSuffix(hostOf(a), ".ghe.com") {
			return true
		}
		host, ok := strings.CutPrefix(a, "--hostname=")
		if a == "--hostname" && i+1 < len(args) {
			host, ok = args[i+1], true
		}
		if ok && !strings.EqualFold(host, "github.com") {
			return true
		}
	}
	return false
}

// hostOf returns the host of an argument that is an address, or a repository
// as HOST/OWNER/REPO.
func hostOf(arg string) string {
	arg = strings.ToLower(arg)
	if flag, v, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(flag, "-") {
		arg = v
	}
	arg = strings.TrimPrefix(arg, "-r")
	if _, rest, ok := strings.Cut(arg, "://"); ok {
		arg = rest
	}
	if i := strings.IndexAny(arg, "/: \n"); i >= 0 {
		arg = arg[:i]
	}
	return arg[strings.LastIndexByte(arg, '@')+1:]
}

// ghHosts returns the file with gh's own logins in the sandbox.
func ghHosts(c IO) string {
	dir := c.getenv("GH_CONFIG_DIR")
	if dir == "" {
		if x := c.getenv("XDG_CONFIG_HOME"); x != "" {
			dir = filepath.Join(x, "gh")
		} else {
			dir = filepath.Join(c.getenv("HOME"), ".config", "gh")
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	return string(b)
}
