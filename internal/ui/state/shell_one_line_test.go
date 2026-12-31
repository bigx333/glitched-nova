package state

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSimpleCommandsAreJoined(t *testing.T) {
	for in, want := range map[string]string{
		"cd ui\ngo test ./...":                          "cd ui && go test ./...",
		"# one\ncd ui\n\n  # two\nls -l":                "cd ui && ls -l",
		"curl -s 'a&b' \\\n  | jq \".x\"\nls 2>&1 | wc": "curl -s 'a&b' | jq \".x\" && ls 2>&1 | wc",
		"docker run \\\n-it \\\n  x\necho \"$HOME\"":    "docker run -it x && echo \"$HOME\"",
		"# foo \\\necho kept":                           "echo kept",
		"echo 'a # b' \"c # d\"\necho '100%' 日本":        "echo 'a # b' \"c # d\" && echo '100%' 日本",
		"echo a > f\ncat < f":                           "echo a > f && cat < f",
	} {
		if got := FormatForPlainTerminal(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

// These aren't joined, so the shell has to read them from the line.
var notJoined = []string{
	"\\\n\necho a",
	"echo a | [[ -p /dev/stdin\n]]\necho b",
	"echo a: \\>&\nwait",
	"printf '<%s>' foo\\ \\\n  bar",
	"echo a |# b\n  tr a-z A-Z\necho c",
	"cat <<'EOF'\nx; echo RAN; y\nEOF", // dash runs a part of it in eval $'…'
	"echo a # one\necho b",
	"echo a \\\n  b\\\nc \\\n  # d\necho e",
	"echo \"a \\\n  b\"\necho c",
	"echo a |\n  # to upper\n  tr a-z A-Z\necho b",
	"false\ntrue && echo a || echo b",
	"false\necho $?",
	"for x in a \"b c\"\ndo\n  echo $x # each\n  echo -\ndone\necho end",
	"for ((i=0; i<2; i++)); do\n  echo $i\ndone | sort -r",
	"if [ -d / ]; then\n  echo a\nelif true; then\n  echo b\nelse\n  echo c\nfi",
	"while read -r l; do\n  echo \"<$l>\"\ndone < <(echo a\necho b)",
	"f() {\n  echo \"$1\"\n}\n\nf a",
	"(\n  cd /\n  pwd\n)\necho a",
	"x=(a # one\n  b\n  'c d')\necho \"${#x[@]} ${x[2]}\"",
	"(set -e\nfalse\necho a)\necho b",
	"set -u\ncd /\npwd",
	"echo a |\\\ncat\necho b\\\n>&2 \\\n\n",
	"trap 'echo failed' ERR\ncd /none 2>/dev/null\npwd >&2",
	"command -v cd\necho a",
	"x=()\nx+=(a)\necho $x",
	"echo \"$(\n  echo a\n  echo ')'\n)\"\necho b",
	"echo $((1<<3)) $(( (1+2)*3 ))\necho b",
	"cat <<<'a b' 2>&1\necho b >&2",
	"[[ a == a && b =~ ^(b|if)$ ]]\necho $?",
	"echo {a,b} } done if {}\necho \"${x:-a}\" ${y:-'}'}",
	"echo a\\ \\\\\necho `echo b`\\'",
	"echo a &>/dev/null\n! false\necho b",
	"cat <<EOF\nhello\nEOF",
	"cat <<-'EOF' > f\n\thello\n\tEOF\necho a",
	"git commit -m \"$(cat <<'EOF'\nTitle\n\nBody\nEOF\n)\"",
	"echo 'a\nb'",
	"echo \"a\nb\"",
	"echo 'a \\\n  b'",
	"python3 -c '\nprint(1)\n'",
	"echo `echo a\necho b`",
	"echo $'it\\'s'\necho b",
	"echo it's\necho b",
	"echo \"${x:-it's}\"\necho b",
	"echo ${x:-a\nb}",
	"echo $((1 +\n2))",
	"[[ a == a\n&& b == b ]]",
	"case a in\n  a) echo a ;;\nesac",
	"echo a\n| cat",
	"cat <\\\n<EOF\necho no\nEOF",
	"false\ntrue |\\\n| echo no",
	"echo \"$\\\n(echo a\necho b)\"",
	"!\necho a",
	"echo a\n)",
	"echo a\nfi",
	"$ ls\nfile",
	"for x in a b\n  echo $x\nend",
	"begin\n  echo a\nend",
	"ls *(#qN)\nls (#i)a",
	"echo '100%' %d 'a\\\\b' é\nprintf '%s\\\\n' \"!x\" '!!' x; echo 日本",
	"cd /\nX=5\nif true; then\n  pwd\n  echo $X\nfi",
	"false\ncase $? in\n  1) echo one ;;\nesac",
	"echo a &\nwait\necho b",
	"[ -d /none ] && echo there\necho next",
}

func TestOneLineDoesTheSame(t *testing.T) {
	for _, in := range notJoined {
		if got := FormatForPlainTerminal(in); strings.ContainsAny(got, "\r\n\t") || !strings.HasPrefix(got, "eval ") {
			t.Errorf("%q is sent as %q", in, got)
		}
	}
	for _, shell := range [][]string{{"bash", "--norc"}, {"zsh", "-f"}, {"dash", "-u"}} {
		path, err := exec.LookPath(shell[0])
		if err != nil {
			t.Log("no " + shell[0] + " to ask")
			continue
		}
		run := func(cmd string) string {
			c := exec.Command(path, shell[1], "-c", cmd)
			c.Dir = t.TempDir()
			out, err := c.Output()
			files, _ := filepath.Glob(c.Dir + "/*")
			if err != nil {
				out = append(out, err.Error()...)
			}
			for i := range files {
				files[i] = filepath.Base(files[i])
			}
			return string(out) + strings.Join(files, " ")
		}
		bash3 := strings.HasPrefix(run("echo $BASH_VERSION"), "3.")
		for _, in := range notJoined {
			before, after := run(in), run(FormatForPlainTerminal(in))
			if shell[0] == "dash" && strings.Contains(in, "&>") {
				// To dash that is "&" and ">", so what comes next doesn't wait.
				before, after = sortedLines(before), sortedLines(after)
			}
			// The bash of macOS exits with 2 for a syntax error, but with 1 for one in eval.
			if i := strings.LastIndex(before, "exit status 2"); i >= 0 && bash3 && exec.Command(path, shell[1], "-n", "-c", in).Run() != nil {
				before = before[:i] + "exit status 1" + before[i+len("exit status 2"):]
			}
			if before != after {
				t.Errorf("%s: %q\nsays %q\nand %q", shell[0], in, before, after)
			}
		}
	}
}

func sortedLines(s string) string {
	lines := strings.Split(s, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
