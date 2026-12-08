// Package poolcli implements the `pool` subcommand shared by nova and novad.
// It talks to a running daemon through the narrow Client interface so every
// command runs against a fake in tests.
package poolcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// Client is the subset of *client.Client the pool commands call.
type Client interface {
	PoolStatus(ctx context.Context) (*protocol.PoolStatus, error)
	PoolConfigGet(ctx context.Context) (*protocol.PoolConfig, error)
	PoolConfigSet(ctx context.Context, p protocol.PoolConfigUpdate) (*protocol.PoolConfig, error)
	PoolAccountList(ctx context.Context) (*protocol.PoolAccountListResult, error)
	PoolAccountAdd(ctx context.Context, p protocol.PoolAccountAddParams) (*protocol.PoolAccountAddResult, error)
	PoolAccountRemove(ctx context.Context, id string) (*protocol.PoolAccountRemoveResult, error)
	PoolAccountEnable(ctx context.Context, id string) (*protocol.PoolAccountSummary, error)
	PoolAccountDisable(ctx context.Context, id string) (*protocol.PoolAccountSummary, error)
	PoolAccountSetPriority(ctx context.Context, p protocol.PoolAccountSetPriorityParams) (*protocol.PoolAccountSummary, error)
	PoolAccountReorder(ctx context.Context, p protocol.PoolAccountReorderParams) (*protocol.PoolAccountListResult, error)
	PoolAccountRefreshUsage(ctx context.Context, id string) (*protocol.PoolAccountSummary, error)
	PoolLoginClaudeStart(ctx context.Context) (*protocol.PoolClaudeLoginStartResult, error)
	PoolLoginClaudeComplete(ctx context.Context, p protocol.PoolClaudeLoginCompleteParams) (*protocol.PoolAccountSummary, error)
	PoolLoginCodexStart(ctx context.Context) (*protocol.PoolCodexLoginStartResult, error)
	PoolLoginCodexPoll(ctx context.Context, sessionID string) (*protocol.PoolCodexLoginPollResult, error)
	PoolLoginCodexCancel(ctx context.Context, sessionID string) (*protocol.PoolCodexLoginCancelResult, error)
	PoolRoutingSet(ctx context.Context, p protocol.PoolRoutingSetParams) (*protocol.PoolAvailability, error)
	PoolBypassSet(ctx context.Context, p protocol.PoolBypassSetParams) (*protocol.PoolBypassStatus, error)
	PoolBypassGet(ctx context.Context, threadID string) (*protocol.PoolBypassStatus, error)
	PoolTokenRotate(ctx context.Context, hostID string) (*protocol.PoolHubTokenSummary, error)
}

var _ Client = (*client.Client)(nil)

// Dialer connects to the daemon selected by --data-dir and --dev. The
// returned func releases the connection.
type Dialer func(ctx context.Context, dataDir string, dev bool) (Client, func(), error)

// Env carries the process I/O and the daemon dialer.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Dial   Dialer
	// PollInterval spaces Codex login polls. Zero means defaultPollInterval.
	PollInterval time.Duration
}

// defaultPollInterval matches the OAuth device-code default interval.
const defaultPollInterval = 5 * time.Second

const dialTimeout = 10 * time.Second

// DialDaemon connects to the local daemon the same way `nova pair` does.
func DialDaemon(ctx context.Context, dataDir string, dev bool) (Client, func(), error) {
	mode := lifecycle.ModeProd
	if dev {
		mode = lifecycle.ModeDev
	}
	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{Mode: mode, DataDir: dataDir, EphemeralPort: true})
	if err != nil {
		return nil, nil, err
	}
	info, err := lifecycle.ReadDaemonInfo(paths.DataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("read daemon info (%s): %w (is novad running?)", paths.DataDir, err)
	}
	tok, err := lifecycle.ReadToken(paths.TokenFile)
	if err != nil {
		return nil, nil, fmt.Errorf("read daemon token (%s): %w", paths.TokenFile, err)
	}
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL:         info.HTTPURL,
		WSURL:           info.WSURL,
		Token:           tok,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		return nil, nil, fmt.Errorf("init daemon client: %w", err)
	}
	connectCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if err := cli.Connect(connectCtx); err != nil {
		_ = cli.Close()
		return nil, nil, fmt.Errorf("connect to novad (%s): %w", paths.DataDir, err)
	}
	return cli, func() { _ = cli.Close() }, nil
}

const usageLines = `pool status                                 Show pool routing, tokens, and accounts
pool account list                           List pooled accounts and observed quota
pool account add --provider P (--import | --login | --api-key K | --api-key-stdin) [--label L] [--priority N]
pool account login-complete --session S (--code C | --code-stdin)
pool account login-poll --session S         Wait for a Codex device login
pool account remove|enable|disable|refresh <id>
pool account priority <id> <n>
pool account reorder <claude|codex> <id>...
pool routing <claude|codex> [--on | --off]
pool config [set <key> <value>]
pool bypass <thread-id> [--off]
pool token rotate [host-id]`

type flagKind int

const (
	boolFlag flagKind = iota
	valueFlag
)

var allFlags = map[string]flagKind{
	"data-dir": valueFlag, "dev": boolFlag, "json": boolFlag, "help": boolFlag, "h": boolFlag,
	"provider": valueFlag, "import": boolFlag, "login": boolFlag, "api-key": valueFlag, "api-key-stdin": boolFlag,
	"label": valueFlag, "priority": valueFlag, "session": valueFlag, "code": valueFlag, "code-stdin": boolFlag,
	"on": boolFlag, "off": boolFlag,
}

var globalFlags = map[string]bool{"data-dir": true, "dev": true, "json": true, "help": true, "h": true}

type parsedArgs struct {
	pos   []string
	vals  map[string]string
	bools map[string]bool
}

func (p parsedArgs) has(name string) bool {
	_, v := p.vals[name]
	return v || p.bools[name]
}

func parseArgs(args []string) (parsedArgs, error) {
	p := parsedArgs{vals: map[string]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" || isInteger(a) {
			p.pos = append(p.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		kind, ok := allFlags[name]
		if !ok {
			return p, fmt.Errorf("unknown flag %s", a)
		}
		if kind == boolFlag {
			b := true
			if hasVal {
				var err error
				if b, err = strconv.ParseBool(val); err != nil {
					return p, fmt.Errorf("flag %s: %w", a, err)
				}
			}
			p.bools[name] = b
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return p, fmt.Errorf("flag --%s needs a value", name)
			}
			i++
			val = args[i]
		}
		p.vals[name] = val
	}
	return p, nil
}

func isInteger(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

type command struct {
	path          []string
	usage         string
	flags         []string
	minArgs       int
	maxArgs       int
	unboundedArgs bool
	run           func(ctx context.Context, inv *invocation) error
}

var commands = []command{
	{path: []string{"status"}, usage: "pool status [--json]", minArgs: 0, maxArgs: 0, run: runStatus},
	{path: []string{"account", "list"}, usage: "pool account list [--json]", minArgs: 0, maxArgs: 0, run: runAccountList},
	{path: []string{"account", "ls"}, usage: "pool account list [--json]", minArgs: 0, maxArgs: 0, run: runAccountList},
	{path: []string{"account", "add"}, usage: "pool account add --provider <claude|codex> (--import | --login | --api-key <key> | --api-key-stdin) [--label <text>] [--priority <n>] [--json]",
		flags: []string{"provider", "import", "login", "api-key", "api-key-stdin", "label", "priority"}, minArgs: 0, maxArgs: 0, run: runAccountAdd},
	{path: []string{"account", "login-complete"}, usage: "pool account login-complete --session <id> (--code <val> | --code-stdin) [--json]",
		flags: []string{"session", "code", "code-stdin"}, minArgs: 0, maxArgs: 0, run: runLoginComplete},
	{path: []string{"account", "login-poll"}, usage: "pool account login-poll --session <id> [--json]", flags: []string{"session"}, minArgs: 0, maxArgs: 0, run: runLoginPoll},
	{path: []string{"account", "remove"}, usage: "pool account remove <id> [--json]", minArgs: 1, maxArgs: 1, run: runAccountRemove},
	{path: []string{"account", "rm"}, usage: "pool account remove <id> [--json]", minArgs: 1, maxArgs: 1, run: runAccountRemove},
	{path: []string{"account", "enable"}, usage: "pool account enable <id> [--json]", minArgs: 1, maxArgs: 1, run: runAccountToggle(true)},
	{path: []string{"account", "disable"}, usage: "pool account disable <id> [--json]", minArgs: 1, maxArgs: 1, run: runAccountToggle(false)},
	{path: []string{"account", "priority"}, usage: "pool account priority <id> <n> [--json]", minArgs: 2, maxArgs: 2, run: runAccountPriority},
	{path: []string{"account", "reorder"}, usage: "pool account reorder <claude|codex> <id>... [--json]", minArgs: 2, unboundedArgs: true, run: runAccountReorder},
	{path: []string{"account", "refresh"}, usage: "pool account refresh <id> [--json]", minArgs: 1, maxArgs: 1, run: runAccountRefresh},
	{path: []string{"routing"}, usage: "pool routing <claude|codex> [--on | --off] [--json]", flags: []string{"on", "off"}, minArgs: 1, maxArgs: 1, run: runRouting},
	{path: []string{"config", "set"}, usage: "pool config set <routingMode|switchThreshold|anthropicUpstreamBaseUrl|codexUpstreamBaseUrl|parentMode> <value> [--json]", minArgs: 2, maxArgs: 2, run: runConfigSet},
	{path: []string{"config"}, usage: "pool config [--json]", minArgs: 0, maxArgs: 0, run: runConfigGet},
	{path: []string{"bypass"}, usage: "pool bypass <thread-id> [--off] [--json]", flags: []string{"off"}, minArgs: 1, maxArgs: 1, run: runBypass},
	{path: []string{"token", "rotate"}, usage: "pool token rotate [host-id] [--json]", minArgs: 0, maxArgs: 1, run: runTokenRotate},
}

func matchCommand(pos []string) (*command, []string) {
	for i := range commands {
		cmd := &commands[i]
		if len(pos) < len(cmd.path) {
			continue
		}
		matched := true
		for j, word := range cmd.path {
			if pos[j] != word {
				matched = false
				break
			}
		}
		if matched {
			return cmd, pos[len(cmd.path):]
		}
	}
	return nil, nil
}

func printUsage(w io.Writer, bin string) {
	fmt.Fprintf(w, "Usage:\n")
	for _, line := range strings.Split(usageLines, "\n") {
		fmt.Fprintf(w, "  %s %s\n", bin, line)
	}
	fmt.Fprintf(w, "\nGlobal flags: --data-dir D, --dev, --json, --help\n")
	fmt.Fprintf(w, "Config keys: routingMode (sequential|weekly-reset|load-balance), switchThreshold (0-1], anthropicUpstreamBaseUrl, codexUpstreamBaseUrl, parentMode (proxy|isolate)\n")
}

type invocation struct {
	bin    string
	env    Env
	parsed parsedArgs
	args   []string
	json   bool
	client Client
}

func (inv *invocation) out() io.Writer { return inv.env.Stdout }

func (inv *invocation) emit(v any, text string) error {
	if inv.json {
		enc := json.NewEncoder(inv.out())
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := io.WriteString(inv.out(), text)
	return err
}

// Run executes `pool <args...>`. bin names the binary in help text.
func Run(ctx context.Context, bin string, args []string, env Env) error {
	p, err := parseArgs(args)
	if err != nil {
		printUsage(env.Stderr, bin)
		return err
	}
	cmd, rest := matchCommand(p.pos)
	if p.bools["help"] || p.bools["h"] {
		if cmd != nil {
			fmt.Fprintf(env.Stdout, "Usage: %s %s\n", bin, cmd.usage)
		} else {
			printUsage(env.Stdout, bin)
		}
		return nil
	}
	if cmd == nil {
		printUsage(env.Stderr, bin)
		if len(p.pos) == 0 {
			return errors.New("pool: missing command")
		}
		return fmt.Errorf("pool: unknown command %q", strings.Join(p.pos, " "))
	}
	allowed := map[string]bool{}
	for _, f := range cmd.flags {
		allowed[f] = true
	}
	for name := range p.vals {
		if !allowed[name] && !globalFlags[name] {
			return fmt.Errorf("%s: flag --%s is not supported", cmd.usage, name)
		}
	}
	for name := range p.bools {
		if !allowed[name] && !globalFlags[name] {
			return fmt.Errorf("%s: flag --%s is not supported", cmd.usage, name)
		}
	}
	if len(rest) < cmd.minArgs || (!cmd.unboundedArgs && len(rest) > cmd.maxArgs) {
		return fmt.Errorf("usage: %s %s", bin, cmd.usage)
	}
	inv := &invocation{bin: bin, env: env, parsed: p, args: rest, json: p.bools["json"]}
	c, release, err := env.Dial(ctx, p.vals["data-dir"], p.bools["dev"])
	if err != nil {
		return err
	}
	defer release()
	inv.client = c
	return cmd.run(ctx, inv)
}

func parseProvider(raw string) (protocol.PoolProvider, error) {
	p := protocol.PoolProvider(strings.ToLower(strings.TrimSpace(raw)))
	if !p.Valid() {
		return "", fmt.Errorf("provider must be claude or codex, got %q", raw)
	}
	return p, nil
}

func readSecret(ctx context.Context, r io.Reader, what string) (string, error) {
	if r == nil {
		return "", fmt.Errorf("no stdin to read %s from", what)
	}
	type readResult struct {
		data []byte
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		b, err := io.ReadAll(r)
		ch <- readResult{data: b, err: err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return "", fmt.Errorf("read %s from stdin: %w", what, res.err)
		}
		s := strings.TrimSpace(string(res.data))
		if s == "" {
			return "", fmt.Errorf("%s from stdin is empty", what)
		}
		return s, nil
	}
}

type okAccount struct {
	OK      bool                         `json:"ok"`
	Account *protocol.PoolAccountSummary `json:"account"`
}

func runStatus(ctx context.Context, inv *invocation) error {
	st, err := inv.client.PoolStatus(ctx)
	if err != nil {
		return err
	}
	return inv.emit(st, formatStatus(st))
}

func runAccountList(ctx context.Context, inv *invocation) error {
	res, err := inv.client.PoolAccountList(ctx)
	if err != nil {
		return err
	}
	return inv.emit(res, formatAccounts(res.Accounts))
}

func runAccountAdd(ctx context.Context, inv *invocation) error {
	p := inv.parsed
	provider, err := parseProvider(p.vals["provider"])
	if err != nil {
		return err
	}
	sources := 0
	for _, f := range []string{"import", "login", "api-key", "api-key-stdin"} {
		if p.has(f) {
			sources++
		}
	}
	if sources != 1 {
		return errors.New("pool account add: pass exactly one of --import, --login, --api-key, --api-key-stdin")
	}
	if p.bools["login"] {
		if p.has("label") || p.has("priority") {
			return errors.New("pool account add: --login does not take --label or --priority")
		}
		return startLogin(ctx, inv, provider)
	}
	params := protocol.PoolAccountAddParams{Provider: provider, SourceKind: protocol.PoolAccountSourceImport, Label: strings.TrimSpace(p.vals["label"])}
	if raw, ok := p.vals["priority"]; ok {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("--priority must be a whole number, got %q", raw)
		}
		params.Priority = &n
	}
	if !p.bools["import"] {
		if provider != protocol.PoolProviderClaude {
			return errors.New("pool account add: API keys require --provider claude")
		}
		params.SourceKind = protocol.PoolAccountSourceAPIKey
		params.APIKey = strings.TrimSpace(p.vals["api-key"])
		if p.bools["api-key-stdin"] {
			if params.APIKey, err = readSecret(ctx, inv.env.Stdin, "API key"); err != nil {
				return err
			}
		}
		if params.APIKey == "" {
			return errors.New("pool account add: API key is empty")
		}
	}
	res, err := inv.client.PoolAccountAdd(ctx, params)
	if err != nil {
		return err
	}
	return inv.emit(okAccount{OK: true, Account: &res.Account}, fmt.Sprintf("Added %s (%s).\n", res.Account.Label, res.Account.ID))
}

func startLogin(ctx context.Context, inv *invocation, provider protocol.PoolProvider) error {
	if provider == protocol.PoolProviderCodex {
		s, err := inv.client.PoolLoginCodexStart(ctx)
		if err != nil {
			return err
		}
		return inv.emit(map[string]any{"ok": true, "login": s}, strings.Join([]string{
			"Open this URL to sign in to Codex:",
			s.VerificationURI,
			"",
			"Enter this code: " + s.UserCode,
			"Session ID: " + s.SessionID,
			"",
			"After authorizing, wait for the account to be added with:",
			inv.bin + " pool account login-poll --session " + s.SessionID,
		}, "\n")+"\n")
	}
	s, err := inv.client.PoolLoginClaudeStart(ctx)
	if err != nil {
		return err
	}
	return inv.emit(map[string]any{"ok": true, "login": s}, strings.Join([]string{
		"Open this URL to sign in to Claude:",
		s.AuthorizeURL,
		"",
		"Session ID: " + s.SessionID,
		"",
		"After signing in, pipe the code shown on the final page into:",
		`printf '%s\n' "$CLAUDE_AUTH_CODE" | ` + inv.bin + " pool account login-complete --session " + s.SessionID + " --code-stdin",
	}, "\n")+"\n")
}

func sessionFlag(p parsedArgs) (string, error) {
	s := strings.TrimSpace(p.vals["session"])
	if s == "" {
		return "", errors.New("--session is required")
	}
	return s, nil
}

func runLoginComplete(ctx context.Context, inv *invocation) error {
	session, err := sessionFlag(inv.parsed)
	if err != nil {
		return err
	}
	_, hasCode := inv.parsed.vals["code"]
	if hasCode == inv.parsed.bools["code-stdin"] {
		return errors.New("pool account login-complete: pass exactly one of --code, --code-stdin")
	}
	code := strings.TrimSpace(inv.parsed.vals["code"])
	if inv.parsed.bools["code-stdin"] {
		if code, err = readSecret(ctx, inv.env.Stdin, "code"); err != nil {
			return err
		}
	}
	if code == "" {
		return errors.New("pool account login-complete: code is empty")
	}
	acct, err := inv.client.PoolLoginClaudeComplete(ctx, protocol.PoolClaudeLoginCompleteParams{SessionID: session, Pasted: code})
	if err != nil {
		return err
	}
	return inv.emit(okAccount{OK: true, Account: acct}, fmt.Sprintf("Added %s (%s).\n", acct.Label, acct.ID))
}

func runLoginPoll(ctx context.Context, inv *invocation) error {
	session, err := sessionFlag(inv.parsed)
	if err != nil {
		return err
	}
	interval := inv.env.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	acct, err := pollCodexLogin(ctx, inv.client, session, interval)
	if err != nil {
		return err
	}
	return inv.emit(okAccount{OK: true, Account: acct}, fmt.Sprintf("Added %s (%s).\n", acct.Label, acct.ID))
}

func pollCodexLogin(ctx context.Context, c Client, session string, interval time.Duration) (*protocol.PoolAccountSummary, error) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelCodexLogin(ctx, c, session)
			return nil, ctx.Err()
		case <-timer.C:
		}
		res, err := c.PoolLoginCodexPoll(ctx, session)
		if err != nil {
			if ctx.Err() != nil {
				cancelCodexLogin(ctx, c, session)
			}
			return nil, err
		}
		switch res.Status {
		case protocol.PoolLoginComplete:
			if res.Account == nil {
				return nil, errors.New("codex login completed without an account")
			}
			return res.Account, nil
		case protocol.PoolLoginError:
			return nil, fmt.Errorf("codex login failed: %s", res.Message)
		}
		timer.Reset(interval)
	}
}

func cancelCodexLogin(ctx context.Context, c Client, session string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = c.PoolLoginCodexCancel(cctx, session)
}

func runAccountRemove(ctx context.Context, inv *invocation) error {
	id := inv.args[0]
	res, err := inv.client.PoolAccountRemove(ctx, id)
	if err != nil {
		return err
	}
	if !res.Removed {
		return fmt.Errorf("account %s does not exist", id)
	}
	return inv.emit(map[string]any{"ok": true, "removed": id}, fmt.Sprintf("Removed %s.\n", id))
}

func runAccountToggle(enable bool) func(context.Context, *invocation) error {
	return func(ctx context.Context, inv *invocation) error {
		id := inv.args[0]
		toggle, verb := inv.client.PoolAccountDisable, "Disabled"
		if enable {
			toggle, verb = inv.client.PoolAccountEnable, "Enabled"
		}
		acct, err := toggle(ctx, id)
		if err != nil {
			return err
		}
		return inv.emit(okAccount{OK: true, Account: acct}, fmt.Sprintf("%s %s.\n", verb, id))
	}
}

func runAccountPriority(ctx context.Context, inv *invocation) error {
	n, err := strconv.Atoi(strings.TrimSpace(inv.args[1]))
	if err != nil {
		return fmt.Errorf("invalid value %q for <n>: expected a whole number", inv.args[1])
	}
	acct, err := inv.client.PoolAccountSetPriority(ctx, protocol.PoolAccountSetPriorityParams{AccountID: inv.args[0], Priority: n})
	if err != nil {
		return err
	}
	return inv.emit(okAccount{OK: true, Account: acct}, fmt.Sprintf("Set %s priority to %d.\n", acct.Label, acct.Priority))
}

func runAccountReorder(ctx context.Context, inv *invocation) error {
	provider, err := parseProvider(inv.args[0])
	if err != nil {
		return err
	}
	ids := inv.args[1:]
	if _, err := inv.client.PoolAccountReorder(ctx, protocol.PoolAccountReorderParams{Provider: provider, AccountIDs: ids}); err != nil {
		return err
	}
	return inv.emit(map[string]any{"ok": true, "provider": provider, "accountIds": ids}, fmt.Sprintf("Updated %s account order.\n", provider))
}

func runAccountRefresh(ctx context.Context, inv *invocation) error {
	acct, err := inv.client.PoolAccountRefreshUsage(ctx, inv.args[0])
	if err != nil {
		return err
	}
	return inv.emit(okAccount{OK: true, Account: acct}, fmt.Sprintf("Refreshed usage for %s.\n", inv.args[0]))
}

func runRouting(ctx context.Context, inv *invocation) error {
	provider, err := parseProvider(inv.args[0])
	if err != nil {
		return err
	}
	if inv.parsed.bools["on"] && inv.parsed.bools["off"] {
		return errors.New("pool routing: pass at most one of --on, --off")
	}
	enabled := !inv.parsed.bools["off"]
	if _, err := inv.client.PoolRoutingSet(ctx, protocol.PoolRoutingSetParams{Provider: provider, Enabled: enabled}); err != nil {
		return err
	}
	verb := "Disabled"
	if enabled {
		verb = "Enabled"
	}
	return inv.emit(map[string]any{"ok": true, "provider": provider, "enabled": enabled}, fmt.Sprintf("%s %s pool routing.\n", verb, provider))
}

func runConfigGet(ctx context.Context, inv *invocation) error {
	cfg, err := inv.client.PoolConfigGet(ctx)
	if err != nil {
		return err
	}
	return inv.emit(map[string]any{"ok": true, "config": cfg}, formatConfig(*cfg))
}

func parseConfigUpdate(key, value string) (protocol.PoolConfigUpdate, error) {
	var u protocol.PoolConfigUpdate
	value = strings.TrimSpace(value)
	switch key {
	case "routingMode":
		m := protocol.PoolRoutingMode(value)
		if !m.Valid() {
			return u, fmt.Errorf("routingMode must be sequential|weekly-reset|load-balance, got %q", value)
		}
		u.RoutingMode = &m
	case "parentMode":
		m := protocol.PoolParentMode(value)
		if !m.Valid() {
			return u, fmt.Errorf("parentMode must be proxy or isolate, got %q", value)
		}
		u.ParentMode = &m
	case "switchThreshold":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || !(f > 0 && f <= 1) {
			return u, fmt.Errorf("switchThreshold must be a number above 0 and at most 1, got %q", value)
		}
		u.SwitchThreshold = &f
	case "anthropicUpstreamBaseUrl":
		u.AnthropicUpstreamBaseURL = &value
	case "codexUpstreamBaseUrl":
		u.CodexUpstreamBaseURL = &value
	default:
		return u, fmt.Errorf("config key must be routingMode, switchThreshold, anthropicUpstreamBaseUrl, codexUpstreamBaseUrl, or parentMode, got %q", key)
	}
	return u, nil
}

func runConfigSet(ctx context.Context, inv *invocation) error {
	u, err := parseConfigUpdate(inv.args[0], inv.args[1])
	if err != nil {
		return err
	}
	cfg, err := inv.client.PoolConfigSet(ctx, u)
	if err != nil {
		return err
	}
	return inv.emit(map[string]any{"ok": true, "config": cfg}, formatConfig(*cfg))
}

func runBypass(ctx context.Context, inv *invocation) error {
	res, err := inv.client.PoolBypassSet(ctx, protocol.PoolBypassSetParams{ThreadID: inv.args[0], Bypassed: !inv.parsed.bools["off"]})
	if err != nil {
		return err
	}
	verb := "Disabled"
	if res.Bypassed {
		verb = "Enabled"
	}
	return inv.emit(map[string]any{"ok": true, "threadId": res.ThreadID, "bypassed": res.Bypassed}, fmt.Sprintf("%s pool bypass for %s.\n", verb, res.ThreadID))
}

func runTokenRotate(ctx context.Context, inv *invocation) error {
	host := "local"
	if len(inv.args) == 1 {
		host = inv.args[0]
	}
	tok, err := inv.client.PoolTokenRotate(ctx, host)
	if err != nil {
		return err
	}
	name := tok.HostName
	if name == "" {
		name = tok.HostID
	}
	return inv.emit(map[string]any{"ok": true, "token": tok}, fmt.Sprintf("Rotated the pool token for %s.\n", name))
}
