package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A repository's own config, unlike the user's, may come from anywhere: an
// archive, a shared disk, or an agent that may only write files. It must not
// choose the programs that git starts when Nova looks at the repository.
//
//   - Hooks, core.fsmonitor, gc and work in submodules nobody asked for are off.
//   - Other settings that name programs count only from the user's and the
//     system's config. Where the repository has one, git gets the user's value
//     again, or its own default.
//   - A few values of a repository are harmless and common, so they stay: the
//     filters of Git LFS and git-crypt, ssh with a key of its own, and
//     credential helpers that git finds by name.
//
// Known limit: the config is read just before git starts. Whoever can write it
// at that very moment can still get a filter in, but none of guardAlways.

type askedContextKey struct{}

// Asked marks git commands that the user asked for by name, such as a commit.
// They do what they would do in the user's terminal, hooks and filters
// included. Every other command is Nova's own and is guarded.
func Asked(ctx context.Context) context.Context {
	return context.WithValue(ctx, askedContextKey{}, true)
}

func isAsked(ctx context.Context) bool {
	asked, _ := ctx.Value(askedContextKey{}).(bool)
	return asked
}

type gitSetting struct{ key, value string }

// guardAlways holds for every command of Nova's own.
var guardAlways = []gitSetting{
	{"core.fsmonitor", "false"},
	{"core.hooksPath", "/dev/null"},
	// fetch and commit tidy up in the background, with programs of their own.
	{"gc.auto", "0"},
	{"maintenance.auto", "false"},
	{"log.showSignature", "false"},
	{"submodule.recurse", "false"},
	{"fetch.recurseSubmodules", "false"},
	{"push.recurseSubmodules", "no"},
}

// quietVerbs read no setting that names a program, once guardAlways holds and
// no missing object is fetched.
var quietVerbs = map[string]bool{
	"--version": true, "cat-file": true, "check-attr": true, "check-ignore": true, "check-ref-format": true,
	"config": true, "for-each-ref": true, "init": true, "ls-files": true, "merge-base": true, "remote": true,
	"rev-list": true, "rev-parse": true, "symbolic-ref": true, "update-index": true,
}

// submoduleVerbs look into submodules, each of which has its own config.
var submoduleVerbs = map[string]bool{"add": true, "apply": true, "checkout": true, "commit": true, "diff": true, "status": true}

type guard struct {
	settings    []gitSetting
	env         map[string]string
	uploadPack  bool
	receivePack bool
}

// SafeEnv adds the settings that keep a repository from running programs to
// env. It is enough for commands that only list files, such as ls-files and
// check-ignore.
func SafeEnv(env []string) []string {
	return guard{settings: guardAlways}.environ(env)
}

// environ returns env with the guard's settings after those already in it.
func (g guard) environ(env []string) []string {
	out := make([]string, 0, len(env)+2*len(g.settings)+len(g.env)+1)
	n := 0
	for _, entry := range env {
		if v, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			n, _ = strconv.Atoi(v)
			continue
		}
		out = append(out, entry)
	}
	for k, v := range g.env {
		out = append(out, k+"="+v)
	}
	for _, s := range g.settings {
		i := strconv.Itoa(n)
		out = append(out, "GIT_CONFIG_KEY_"+i+"="+s.key, "GIT_CONFIG_VALUE_"+i+"="+s.value)
		n++
	}
	return append(out, "GIT_CONFIG_COUNT="+strconv.Itoa(n))
}

// guardCommand returns the arguments and environment for running git args in
// dir without trusting the repository there.
func guardCommand(ctx context.Context, gitBin, dir string, env, args []string) ([]string, []string, error) {
	at := 0
	for at+1 < len(args) && args[at] == "-c" {
		at += 2
	}
	verb := ""
	if at < len(args) {
		verb = args[at]
	}
	g := guard{settings: guardAlways, env: map[string]string{"GIT_NO_LAZY_FETCH": "1"}}
	if !quietVerbs[verb] {
		dirs := []string{dir}
		if verb == "worktree" && len(args) > at+2 && args[at+1] == "remove" {
			// It asks for the status of the worktree, which may have settings of its own.
			if fi, err := os.Stat(args[len(args)-1]); err == nil && fi.IsDir() {
				dirs = append(dirs, args[len(args)-1])
			}
		}
		var err error
		if g, err = readGuard(ctx, gitBin, dirs, env, submoduleVerbs[verb]); err != nil {
			return nil, nil, err
		}
	}
	if verb == "add" && !slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "GIT_OBJECT_DIRECTORY=") }) {
		// Refuse to store files whose filter was turned off: they could be
		// secrets that the filter encrypts. The user can allow the filter in
		// their own config.
		for i, s := range g.settings {
			if strings.HasPrefix(s.key, "filter.") && strings.HasSuffix(s.key, ".required") {
				g.settings[i].value = "true"
			}
		}
	}

	var options []string
	switch verb {
	case "diff", "diff-tree", "log":
		options = []string{"--no-ext-diff", "--no-textconv"}
	case "fetch", "ls-remote":
		if g.uploadPack {
			options = []string{"--upload-pack=git-upload-pack"}
		}
	case "push":
		if g.receivePack {
			options = []string{"--receive-pack=git-receive-pack"}
		}
	}
	if at < len(args) {
		args = slices.Concat(args[:at+1], options, args[at+1:])
	}
	return args, g.environ(env), nil
}

// configEntry is one entry of git config --list.
type configEntry struct {
	ours       bool // From the user's or the system's config.
	key, value string
}

var errOldGit = errors.New("Nova needs git 2.31 or newer")

// readGuard reads the config of dirs, and of the submodules checked out in
// them if asked, and answers it.
func readGuard(ctx context.Context, gitBin string, dirs, env []string, submodules bool) (guard, error) {
	own := SafeEnv(env)
	run := func(dir string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, gitBin, args...)
		cmd.Dir = dir
		cmd.Env = own
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			code := -1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			}
			return nil, &GitError{Args: args, Dir: dir, ExitCode: code, Stderr: stderr.String(), Err: err}
		}
		return stdout.Bytes(), nil
	}
	var all []configEntry
	seen := map[string]bool{}
	for i := 0; i < len(dirs); i++ {
		dir := dirs[i]
		if canon := canonicalPath(dir); seen[canon] {
			continue
		} else {
			seen[canon] = true
		}
		raw, err := run(dir, "config", "--list", "--show-scope", "-z")
		if err != nil {
			return guard{}, err
		}
		found := parseConfigList(raw)
		// An older git ignores what it is given this way, and with it the guard.
		if !slices.ContainsFunc(found, func(e configEntry) bool { return e.key == "core.hookspath" && e.value == "/dev/null" }) {
			return guard{}, errOldGit
		}
		for _, e := range found {
			if !e.ours && !utf8.ValidString(e.key) && namesProgram(e.key) {
				return guard{}, errors.New("this repository's config has a program under a name that isn't UTF-8")
			}
		}
		all = append(all, found...)
		if submodules {
			// Outside a repository there are none.
			index, err := run(dir, "ls-files", "--stage", "-z", "--", ":/")
			if err != nil {
				continue
			}
			for _, entry := range bytes.Split(index, []byte{0}) {
				if !bytes.HasPrefix(entry, []byte("160000 ")) {
					continue
				}
				if _, path, ok := strings.Cut(string(entry), "\t"); ok {
					sub := filepath.Join(dir, path)
					if _, err := os.Lstat(filepath.Join(sub, ".git")); err == nil {
						dirs = append(dirs, sub)
					}
				}
			}
		}
	}
	return answerConfig(all), nil
}

// parseConfigList reads git config --list --show-scope -z: a scope, then a
// name and value.
func parseConfigList(raw []byte) []configEntry {
	words := strings.Split(string(raw), "\x00")
	var out []configEntry
	for i := 0; i+1 < len(words); i += 2 {
		key, value, _ := strings.Cut(words[i+1], "\n")
		ours := words[i] == "system" || words[i] == "global" || words[i] == "command"
		out = append(out, configEntry{ours: ours, key: key, value: value})
	}
	return out
}

// configKeyParts splits a key into its section, what is between, and the name.
// Git gives the outer two in lower case.
func configKeyParts(key string) (section, sub, name string) {
	first, last := strings.IndexByte(key, '.'), strings.LastIndexByte(key, '.')
	if first < 0 {
		return key, "", ""
	}
	if last > first {
		sub = key[first+1 : last]
	}
	return key[:first], sub, key[last+1:]
}

// defaultProgram is what git gets instead of a repository's key when the user
// has no value for it. ok is false for a setting that names no program.
func defaultProgram(key string) (value string, ok bool) {
	section, sub, name := configKeyParts(key)
	switch section {
	case "core":
		switch name {
		case "sshcommand":
			return "ssh", true
		case "askpass", "alternaterefscommand":
			return "", true
		case "editor":
			return ":", true
		case "pager":
			return "cat", true
		}
	case "sequence":
		return ":", name == "editor"
	case "filter":
		return "", name == "clean" || name == "smudge" || name == "process"
	case "merge":
		return "false", name == "driver" // A driver that fails leaves a conflict.
	case "gpg":
		switch name {
		case "program":
			switch sub {
			case "ssh":
				return "ssh-keygen", true
			case "x509":
				return "gpgsm", true
			}
			return "gpg", true
		case "defaultkeycommand":
			return "false", true
		}
	case "lfs":
		switch {
		case name == "path" && strings.HasPrefix(sub, "customtransfer."),
			(name == "clean" || name == "smudge") && strings.HasPrefix(sub, "extension."):
			return "false", true
		case name == "standalonetransferagent":
			return "", true
		}
	}
	return "", false
}

func namesProgram(key string) bool {
	section, _, _ := configKeyParts(key)
	_, ok := defaultProgram(key)
	return ok || section == "hook" || section == "credential"
}

// harmlessProgram returns a repository's own value that may stay, as git gets it.
func harmlessProgram(key, value string) (string, bool) {
	if strings.HasPrefix(key, "filter.") {
		return knownFilter(value)
	}
	if key == "core.sshcommand" {
		return plainSSH(value)
	}
	return "", false
}

// plainWord matches what the shell and ssh take for one word that names a file
// or a number.
var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./=%~@+-]+$`)

// knownFilter accepts the filters of Git LFS and git-crypt, whose installers
// may write them to a repository's config. Git gets the bare name, so the
// program is the one on the user's PATH.
func knownFilter(value string) (string, bool) {
	words := strings.Split(strings.TrimSpace(value), " ")
	program := strings.Trim(words[0], `"`)
	program = program[strings.LastIndexByte(program, '/')+1:]
	if program != "git-lfs" && program != "git-crypt" {
		return "", false
	}
	for _, w := range words[1:] {
		if !plainWord.MatchString(w) {
			return "", false
		}
	}
	words[0] = program
	return strings.Join(words, " "), true
}

// plainSSH accepts ssh with nothing but a key file, a port and which keys to try.
func plainSSH(value string) (string, bool) {
	value = strings.TrimSpace(value)
	words := strings.Fields(value)
	if len(words) == 0 || words[0] != "ssh" {
		return "", false
	}
	for i := 1; i < len(words); i += 2 {
		if i+1 == len(words) {
			return "", false
		}
		next := strings.Trim(words[i+1], `"'`)
		switch words[i] {
		case "-i", "-p":
			if !plainWord.MatchString(next) || strings.HasPrefix(next, "-") {
				return "", false
			}
		case "-o":
			if !slices.Contains([]string{"IdentitiesOnly=yes", "IdentitiesOnly=no", "IdentityAgent=none", "BatchMode=yes"}, next) {
				return "", false
			}
		default:
			return "", false
		}
	}
	return value, true
}

// namedHelper matches the name of an installed git credential-…, or the empty
// value that clears the list.
var namedHelper = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*)?$`)

// answerConfig returns the answer to everything that repositories configured.
func answerConfig(all []configEntry) guard {
	g := guard{settings: slices.Clone(guardAlways), env: map[string]string{}}
	ours := map[string]string{}
	for _, e := range all {
		if e.ours {
			ours[e.key] = e.value
		}
	}

	type kept struct {
		value string
		ok    bool
	}
	programs := map[string]kept{}
	var order []string // Keys of programs and names of hooks, as they came.
	var hooks []string
	helpers := false
	for _, e := range all {
		section, sub, name := configKeyParts(e.key)
		// The user's own hooks aren't for Nova's commands either.
		if section == "hook" && sub != "" && !slices.Contains(hooks, sub) {
			hooks = append(hooks, sub)
		}
		if e.ours {
			continue
		}
		if _, ok := defaultProgram(e.key); ok {
			before, again := programs[e.key]
			value, fine := harmlessProgram(e.key, e.value)
			// One harmless value doesn't cover for another repository's.
			programs[e.key] = kept{value, fine && (!again || before.ok)}
			if !again {
				order = append(order, e.key)
			}
		}
		switch {
		case section == "credential" && name == "helper":
			helpers = true
		case section == "remote" && name == "uploadpack":
			// Git takes the first of these, so a later setting doesn't help.
			// It would also fetch missing objects without the option.
			g.uploadPack = true
			g.env["GIT_NO_LAZY_FETCH"] = "1"
		case section == "remote" && name == "receivepack":
			g.receivePack = true
		case e.key == "core.gitproxy":
			g.env["GIT_PROXY_COMMAND"] = ""
		case section == "protocol":
			// ext:: addresses are commands.
			if _, again := programs["protocol.ext.allow"]; !again {
				programs["protocol.ext.allow"] = kept{}
				order = append(order, "protocol.ext.allow")
			}
		}
	}
	for _, key := range order {
		value := programs[key].value
		if !programs[key].ok {
			var own bool
			if value, own = ours[key]; !own {
				if value, own = defaultProgram(key); !own {
					value = "never"
				}
			}
		}
		g.settings = append(g.settings, gitSetting{key, value})
		// A required filter fails without its program, also where Nova only looks.
		if section, sub, name := configKeyParts(key); section == "filter" && name != "smudge" && value == "" {
			g.settings = append(g.settings, gitSetting{"filter." + sub + ".required", "false"})
		}
	}
	for _, name := range hooks {
		g.settings = append(g.settings, gitSetting{"hook." + name + ".enabled", "false"})
	}
	if helpers {
		g.settings = append(g.settings, gitSetting{"credential.helper", ""})
		for _, e := range all {
			section, _, name := configKeyParts(e.key)
			if section == "credential" && name == "helper" && (e.ours || namedHelper.MatchString(e.value)) {
				g.settings = append(g.settings, gitSetting{e.key, e.value})
			}
		}
	}
	return g
}

// PushLFS sends the Git LFS files of commit to origin. Nova's own pushes run
// no hooks, and the pre-push hook is what sends them otherwise.
func (r *Runner) PushLFS(ctx context.Context, dir, commit string) error {
	filter, err := r.RunText(ctx, dir, PriorityBackground, nil, "config", "--get", "filter.lfs.clean")
	if err != nil {
		return nil // Not set.
	}
	if _, ok := knownFilter(filter); !ok {
		return nil
	}
	_, _, err = r.Run(ctx, dir, PriorityBackground, nil, "lfs", "push", "origin", commit)
	return err
}
