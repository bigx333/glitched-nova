package state

import (
	"os/exec"
	"testing"
)

// Each of these does the same on one line, which bash is asked as well.
var oneLiners = []struct{ in, want string }{
	{"cd /\npwd", "cd / && pwd"},
	{"echo a # one\necho b", "echo a && echo b"},
	{"echo 'a # b' \"c # d\" e#f\necho $#", "echo 'a # b' \"c # d\" e#f && echo $#"},
	{"# foo \\\necho kept", "echo kept"},
	{"echo a \\\n  b\\\nc \\\n  # d\necho e", "echo a bc && echo e"},
	{"echo \"a \\\n  b\"\necho c", "echo \"a   b\" && echo c"},
	{"echo a |\n  # to upper\n  tr a-z A-Z\necho b", "echo a | tr a-z A-Z && echo b"},
	{"echo a &\nwait\necho b", "echo a & wait && echo b"},
	{"X=1\nX=2 &\nwait\necho $X", "X=1; X=2 & wait && echo $X"},
	{"[ -d /none ] && echo there\necho next", "[ -d /none ] && echo there; echo next"},
	{"false\ntrue && echo a || echo b", "false; true && echo a || echo b"},
	{"false\necho $?", "false; echo $?"},
	{"for x in a \"b c\"\ndo\n  echo $x # each\n  echo -\ndone\necho end", "for x in a \"b c\"; do echo $x; echo -; done; echo end"},
	{"for ((i=0; i<2; i++)); do\n  echo $i\ndone | sort -r", "for ((i=0; i<2; i++)); do echo $i; done | sort -r"},
	{"if [ -d / ]; then\n  echo a\nelif true; then\n  echo b\nelse\n  echo c\nfi", "if [ -d / ]; then echo a; elif true; then echo b; else echo c; fi"},
	{"while read -r l; do\n  echo \"<$l>\"\ndone < <(echo a\necho b)", "while read -r l; do echo \"<$l>\"; done < <(echo a; echo b)"},
	{"f() {\n  echo \"$1\"\n}\n\nf a", "f() { echo \"$1\"; }; f a"},
	{"f ()\n{\n  echo $1 &\n}\nf a\nwait", "f () { echo $1 & }; f a && wait"},
	{"(\n  cd /\n  pwd\n)\necho a", "( cd /; pwd ); echo a"},
	{"x=(a # one\n  b\n  'c d')\necho \"${#x[@]} ${x[2]}\"", "x=(a b 'c d') && echo \"${#x[@]} ${x[2]}\""},
	{"(set -e\nfalse\necho a)\necho b", "(set -e; false; echo a); echo b"},
	{"set -u\ncd /\npwd", "set -u; cd /; pwd"},
	{"echo a |\\\ncat\necho b\\\n>&2 \\\n\n", "echo a |cat && echo b>&2"},
	{"trap 'echo failed' ERR\ncd /none 2>/dev/null\npwd >&2", "trap 'echo failed' ERR; cd /none 2>/dev/null; pwd >&2"},
	{"command -v cd\necho a", "command -v cd && echo a"},
	{"x=()\nx+=(a)\necho $x", "x=() && x+=(a) && echo $x"},
	{"echo \"$(\n  echo a\n  echo ')'\n)\"\necho b", "echo \"$( echo a; echo ')' )\" && echo b"},
	{"echo $((1<<3)) $(( (1+2)*3 ))\necho b", "echo $((1<<3)) $(( (1+2)*3 )) && echo b"},
	{"cat <<<'a b' 2>&1\necho b >&2", "cat <<<'a b' 2>&1 && echo b >&2"},
	{"[[ a == a && b =~ ^(b|if)$ ]]\necho $?", "[[ a == a && b =~ ^(b|if)$ ]]; echo $?"},
	{"echo {a,b} } done if {}\necho \"${x:-a}\" ${y:-'}'}", "echo {a,b} } done if {} && echo \"${x:-a}\" ${y:-'}'}"},
	{"echo a\\ \\\\\necho `echo b`\\'", "echo a\\ \\\\ && echo `echo b`\\'"},
	{"echo 日本\necho 'é'", "echo 日本 && echo 'é'"},
	{"echo a &>/dev/null\n! false\necho b", "echo a &>/dev/null && ! false && echo b"},
}

func TestOneLineDoesTheSame(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Log("no bash to ask")
	}
	for _, tc := range oneLiners {
		got, ok := FormatForPlainTerminal(tc.in)
		if !ok || got != tc.want {
			t.Errorf("%q\n got %q, %v\nwant %q", tc.in, got, ok, tc.want)
			continue
		}
		if bash == "" {
			continue
		}
		run := func(cmd string) string {
			out, err := exec.Command(bash, "--norc", "-c", cmd).CombinedOutput()
			if err != nil {
				t.Errorf("%q: %v\n%s", cmd, err, out)
			}
			return string(out)
		}
		if before, after := run(tc.in), run(got); before != after {
			t.Errorf("%q\nsays %q\n%q\nsays %q", tc.in, before, got, after)
		}
	}
}

func TestOneLineSendsNothingUnsure(t *testing.T) {
	for _, in := range []string{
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
		"builtin -- alias a='echo b'\na",
		"command -p alias a='echo b'\na",
		"unalias a\na",
		"!\necho a",
		"echo a\n)",
		"echo a\nfi",
		"$ ls\nfile",
		"alias ll='ls -l'\nll",
		"shopt -s extglob\nls !(a)",
		"for x in a b\n  echo $x\nend",
		"begin\n  echo a\nend",
		"ls *(#qN)\nls (#i)a",
	} {
		if got, ok := FormatForPlainTerminal(in); ok || got != "" {
			t.Errorf("%q is sent as %q", in, got)
		}
	}
}

func TestOneLineEndsWithoutABackslash(t *testing.T) {
	for in, want := range map[string]string{"echo a \\\n\n": "echo a ", "echo a\\\\": "echo a\\\\", "echo a\\ ": "echo a\\ "} {
		if got, ok := FormatForPlainTerminal(in); !ok || got != want {
			t.Errorf("%q is sent as %q, %v", in, got, ok)
		}
	}
}

func TestCommandToSend(t *testing.T) {
	st := NewAppState(nil)
	if got, ok := st.CommandToSend("sh", "$ cd ui\n$ ls\n"); !ok || got != "cd ui && ls" || len(st.Toasts) != 0 {
		t.Errorf("sent %q, %v, toasts %+v", got, ok, st.Toasts)
	}
	const heredoc = "cat <<EOF\nrm -rf /\nEOF"
	if got, ok := st.CommandToSend("sh", heredoc); ok || len(st.Toasts) != 1 || st.Toasts[0].Title != CommandNotSentTitle {
		t.Errorf("sent %q, %v, toasts %+v", got, ok, st.Toasts)
	}
	if tab, ok := st.StageShellCommand("t1", heredoc); ok || tab != "" {
		t.Errorf("staged in %q", tab)
	}
}
