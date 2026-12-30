package state

import (
	"strings"
	"testing"
)

func TestIsShellLanguage(t *testing.T) {
	positives := []string{
		"sh", "bash", "zsh", "shell", "console",
		"shellsession", "shell-session", "fish", "ksh",
		"dash", "ash", "csh", "tcsh", "terminal",
		"BASH", "Zsh", "  sh  ", "\tShell-Session\n", "TERMINAL",
	}
	for _, lang := range positives {
		if !IsShellLanguage(lang) {
			t.Errorf("IsShellLanguage(%q) = false, want true", lang)
		}
	}

	negatives := []string{
		"", "   ", "go", "python", "json", "yaml",
		"javascript", "typescript", "markdown", "bash-script",
		"powershell", "sql", "diff", "text",
	}
	for _, lang := range negatives {
		if IsShellLanguage(lang) {
			t.Errorf("IsShellLanguage(%q) = true, want false", lang)
		}
	}
}

func TestPrepareShellCommand(t *testing.T) {
	cases := []struct {
		name   string
		lang   string
		raw    string
		want   string
		wantOK bool
	}{
		{
			name:   "trailing newlines stripped",
			lang:   "bash",
			raw:    "go test ./...\n\n",
			want:   "go test ./...",
			wantOK: true,
		},
		{
			name:   "crlf and cr normalized",
			lang:   " ZSH ",
			raw:    "\r\necho one\r\necho two\recho three\r\n\r\n",
			want:   "echo one\necho two\necho three",
			wantOK: true,
		},
		{
			name:   "uniform dollar prompt stripped",
			lang:   "console",
			raw:    "$ git status\n$ git diff --stat\n",
			want:   "git status\ngit diff --stat",
			wantOK: true,
		},
		{
			name:   "uniform dollar prompt with blank lines",
			lang:   "shell",
			raw:    "$ \n$ echo first\n\n$ echo second\n$   \n",
			want:   "echo first\n\necho second",
			wantOK: true,
		},
		{
			name:   "heredoc with dollar line preserves prompts",
			lang:   "sh",
			raw:    "$ cat <<'EOF'\n$ hello\nEOF\n",
			want:   "$ cat <<'EOF'\n$ hello\nEOF",
			wantOK: true,
		},
		{
			name:   "heredoc without leading prompt preserves dollar body",
			lang:   "bash",
			raw:    "cat <<'EOF'\n$ keep me\nEOF\n",
			want:   "cat <<'EOF'\n$ keep me\nEOF",
			wantOK: true,
		},
		{
			name:   "unsafe control chars stripped and utf8 plus tab preserved",
			lang:   "sh",
			raw:    "printf '\x1b[31mhéllo\x07\x00\x0b\x0c\x7f\x1b[0m'\t# 日本語\n",
			want:   "printf '[31mhéllo[0m'\t# 日本語",
			wantOK: true,
		},
		{
			name:   "non shell language rejected",
			lang:   "go",
			raw:    "fmt.Println(\"hi\")\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "empty language rejected",
			lang:   "",
			raw:    "ls -la\n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "blank command rejected",
			lang:   "bash",
			raw:    "   \n\t\r\n  ",
			want:   "",
			wantOK: false,
		},
		{
			name:   "prompt only rejected",
			lang:   "console",
			raw:    "$ \n$   \n",
			want:   "",
			wantOK: false,
		},
		{
			name:   "control chars only rejected",
			lang:   "sh",
			raw:    "\x00\x1b\x07\x7f\r\n",
			want:   "",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PrepareShellCommand(tc.lang, tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("PrepareShellCommand(%q, %q) = (%q, %v), want (%q, %v)",
					tc.lang, tc.raw, got, ok, tc.want, tc.wantOK)
			}
			if strings.HasSuffix(got, "\n") || strings.HasSuffix(got, "\r") {
				t.Fatalf("PrepareShellCommand output ended with line break: %q", got)
			}
		})
	}
}

func TestFormatForPlainTerminal(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty",
			in:   "  \r\n\t  ",
			want: "",
		},
		{
			name: "single line unchanged",
			in:   "git status --short",
			want: "git status --short",
		},
		{
			name: "backslash continuations joined",
			in:   "go test \\\n  -race \\\n  ./...",
			want: "go test -race ./...",
		},
		{
			name: "consecutive backslash continuations",
			in:   "curl -s \\\n  \\\n  https://example.test",
			want: "curl -s https://example.test",
		},
		{
			name: "backslash continuation without preceding space",
			in:   "echo foo\\\n  bar",
			want: "echo foo bar",
		},
		{
			name: "even backslashes are not line continuation",
			in:   "echo \\\\\necho next",
			want: "echo \\\\ && echo next",
		},
		{
			name: "comments skipped and commands joined with and",
			in:   "# build first\ngo build ./...\n# then test\ngo test ./...\n",
			want: "go build ./... && go test ./...",
		},
		{
			name: "pipe and logical operators at an end are left to the shell",
			in:   "git log --oneline |\n  head -n 5\ncmd1 &&\n  cmd2 ||\n  cmd3",
			want: "eval \"$(printf 'git log --oneline |\\n  head -n 5\\ncmd1 &&\\n  cmd2 ||\\n  cmd3')\"",
		},
		{
			name: "semicolon brace paren and standalone keywords are left to the shell",
			in:   "echo one;\nif [ -f go.mod ]; then\n  echo ok\nelse\n  echo missing\nfor x in a b; do\n  echo $x\n{\n  echo grouped\n(\n  echo sub",
			want: "eval \"$(printf 'echo one;\\nif [ -f go.mod ]; then\\n  echo ok\\nelse\\n  echo missing\\nfor x in a b; do\\n  echo $x\\n{\\n  echo grouped\\n(\\n  echo sub')\"",
		},
		{
			name: "then preceded by semicolon is left to the shell",
			in:   "if true;then\necho yes",
			want: "eval \"$(printf 'if true;then\\necho yes')\"",
		},
		{
			name: "words ending in do or else are not keywords",
			in:   "echo sudo\necho something_else\necho done",
			want: "echo sudo && echo something_else && echo done",
		},
		{
			name: "comment only fallback keeps first non empty line",
			in:   "\n  # first comment  \r\n# second comment\n",
			want: "# first comment",
		},
		{
			name: "crlf and escape chars sanitized",
			in:   "echo \x1b[201~hi\r\necho bye\r",
			want: "echo [201~hi && echo bye",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FormatForPlainTerminal(tc.in)
			if got != tc.want {
				t.Fatalf("FormatForPlainTerminal(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("FormatForPlainTerminal(%q) contains line break: %q", tc.in, got)
			}
		})
	}
}

func TestEnsureShellTabCreatesOnSideLeafInDefaultLayout(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")

	tabID := st.EnsureShellTab("t1")
	if tabID == "" {
		t.Fatal("EnsureShellTab returned empty tabID")
	}
	side := l.Root.LastLeaf()
	if side == nil || side.ID != "side" {
		t.Fatalf("expected side leaf, got %+v", side)
	}
	if side.ActiveTabID != tabID {
		t.Fatalf("side.ActiveTabID = %q, want %q", side.ActiveTabID, tabID)
	}
	if l.ActivePaneID != side.ID {
		t.Fatalf("ActivePaneID = %q, want %q", l.ActivePaneID, side.ID)
	}
	active := side.ActiveTab()
	if active == nil || active.Kind != PaneShell || active.ID != tabID {
		t.Fatalf("active tab = %+v, want PaneShell %q", active, tabID)
	}
}

func TestEnsureShellTabSplitsSinglePaneLayout(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")
	if !st.CloseLeaf("t1", "side") {
		t.Fatal("failed to collapse to single pane")
	}
	if l.Root.LeafCount() != 1 {
		t.Fatalf("LeafCount = %d, want 1", l.Root.LeafCount())
	}

	tabID := st.EnsureShellTab("t1")
	if tabID == "" {
		t.Fatal("EnsureShellTab returned empty tabID")
	}
	if l.Root.LeafCount() != 2 {
		t.Fatalf("LeafCount = %d, want 2 after splitting single pane", l.Root.LeafCount())
	}
	right := l.Root.LastLeaf()
	if right == nil || right.ActiveTabID != tabID || l.ActivePaneID != right.ID {
		t.Fatalf("shell tab not focused in new split leaf: right=%+v activePane=%q", right, l.ActivePaneID)
	}
	if tab := right.ActiveTab(); tab == nil || tab.Kind != PaneShell {
		t.Fatalf("right active tab = %+v, want PaneShell", tab)
	}
}

func TestEnsureShellTabReusesExistingWithoutDuplicates(t *testing.T) {
	st := NewAppState(nil)
	firstID := st.EnsureShellTab("t1")
	l := st.LayoutForThread("t1")
	st.FocusPaneTab("t1", "side", "tab-diffs")
	st.FocusPaneTab("t1", "main", "tab-chat")

	secondID := st.EnsureShellTab("t1")
	if secondID != firstID {
		t.Fatalf("second EnsureShellTab = %q, want reused %q", secondID, firstID)
	}
	if got := countPaneKind(l.Root, PaneShell); got != 1 {
		t.Fatalf("PaneShell tab count = %d, want 1", got)
	}
	if l.ActivePaneID != "side" || l.Root.LastLeaf().ActiveTabID != firstID {
		t.Fatalf("reused shell tab not activated: activePane=%q sideActive=%q", l.ActivePaneID, l.Root.LastLeaf().ActiveTabID)
	}
}

func TestEnsureShellTabPriorityAndExpandedClearing(t *testing.T) {
	st := NewAppState(nil)
	l := st.LayoutForThread("t1")

	shellMain := st.OpenPaneTab("t1", "main", PaneTab{Kind: PaneShell, Title: "Main Shell"})
	st.FocusPaneTab("t1", "main", "tab-chat")
	shellSide1 := st.OpenPaneTab("t1", "side", PaneTab{Kind: PaneShell, Title: "Side Shell 1"})
	shellSide2 := st.OpenPaneTab("t1", "side", PaneTab{Kind: PaneShell, Title: "Side Shell 2"})

	st.ToggleExpandPane("t1", "main")
	if l.ExpandedPaneID != "main" {
		t.Fatalf("setup: ExpandedPaneID = %q, want main", l.ExpandedPaneID)
	}

	got := st.EnsureShellTab("t1")
	if got != shellSide2 {
		t.Fatalf("EnsureShellTab (priority 2) = %q, want active side shell %q", got, shellSide2)
	}
	if l.ExpandedPaneID != "" {
		t.Fatalf("ExpandedPaneID = %q, want cleared when chat was expanded", l.ExpandedPaneID)
	}

	st.FocusPaneTab("t1", "main", shellMain)
	if got := st.EnsureShellTab("t1"); got != shellMain {
		t.Fatalf("EnsureShellTab (priority 1) = %q, want active pane shell %q", got, shellMain)
	}

	st.ToggleExpandPane("t1", "main")
	if got := st.EnsureShellTab("t1"); got != shellMain || l.ExpandedPaneID != "main" {
		t.Fatalf("EnsureShellTab with own leaf expanded = (%q, expanded=%q), want (%q, main)", got, l.ExpandedPaneID, shellMain)
	}

	st.FocusPaneTab("t1", "main", "tab-chat")
	st.FocusPaneTab("t1", "side", "tab-overview")
	if got := st.EnsureShellTab("t1"); got != shellMain {
		t.Fatalf("EnsureShellTab (priority 3) = %q, want first depth-first shell %q (side1=%q)", got, shellMain, shellSide1)
	}
}

func TestEnsureShellTabIsolatesThreads(t *testing.T) {
	st := NewAppState(nil)
	tabA := st.EnsureShellTab("thread-a")
	tabB := st.EnsureShellTab("thread-b")
	if tabA == "" || tabB == "" || tabA == tabB {
		t.Fatalf("expected distinct shell tabs per thread, got a=%q b=%q", tabA, tabB)
	}
	if st.EnsureShellTab("thread-a") != tabA {
		t.Fatal("thread-a did not reuse its own shell tab")
	}
	if st.EnsureShellTab("thread-b") != tabB {
		t.Fatal("thread-b did not reuse its own shell tab")
	}
}

func TestStageAndTakeShellCommand(t *testing.T) {
	st := NewAppState(nil)

	if tabID, ok := st.StageShellCommand("", "echo hi"); ok || tabID != "" {
		t.Fatalf("StageShellCommand empty thread = (%q, %v), want empty/false", tabID, ok)
	}
	if tabID, ok := st.StageShellCommand("t1", "   \r\n\x1b  "); ok || tabID != "" {
		t.Fatalf("StageShellCommand blank = (%q, %v), want empty/false", tabID, ok)
	}
	if _, hasLayout := st.Layouts["t1"]; hasLayout {
		t.Fatal("rejected StageShellCommand should not create a thread layout")
	}

	tabID, ok := st.StageShellCommand("t1", "echo \x1b[31mhello\r\n\n")
	if !ok || tabID == "" {
		t.Fatalf("StageShellCommand failed: tabID=%q ok=%v", tabID, ok)
	}

	tabID2, ok := st.StageShellCommand("t1", "go test ./...\n")
	if !ok || tabID2 != tabID {
		t.Fatalf("second StageShellCommand = (%q, %v), want (%q, true)", tabID2, ok, tabID)
	}

	cmd, ok := st.TakeShellCommand("t1", tabID)
	if !ok || cmd != "go test ./..." {
		t.Fatalf("TakeShellCommand = (%q, %v), want (%q, true)", cmd, ok, "go test ./...")
	}
	if cmd, ok := st.TakeShellCommand("t1", tabID); ok || cmd != "" {
		t.Fatalf("second TakeShellCommand = (%q, %v), want drained", cmd, ok)
	}

	var nilState *AppState
	if tabID, ok := nilState.StageShellCommand("t1", "ls"); ok || tabID != "" {
		t.Fatalf("nil StageShellCommand = (%q, %v)", tabID, ok)
	}
	if cmd, ok := nilState.TakeShellCommand("t1", "tab"); ok || cmd != "" {
		t.Fatalf("nil TakeShellCommand = (%q, %v)", cmd, ok)
	}
}

func TestClosePaneTabAndCloseLeafClearPendingShellCommands(t *testing.T) {
	st := NewAppState(nil)

	tabA, ok := st.StageShellCommand("t1", "echo one")
	if !ok {
		t.Fatal("failed to stage t1 command")
	}
	tabOtherThread, ok := st.StageShellCommand("t2", "echo other")
	if !ok {
		t.Fatal("failed to stage t2 command")
	}

	if !st.ClosePaneTab("t1", "side", tabA) {
		t.Fatal("ClosePaneTab failed")
	}
	if cmd, ok := st.TakeShellCommand("t1", tabA); ok || cmd != "" {
		t.Fatalf("pending command survived ClosePaneTab: %q", cmd)
	}
	if cmd, ok := st.TakeShellCommand("t2", tabOtherThread); !ok || cmd != "echo other" {
		t.Fatalf("unrelated thread pending command affected: (%q, %v)", cmd, ok)
	}

	tabB, ok := st.StageShellCommand("t1", "echo leaf")
	if !ok {
		t.Fatal("failed to stage second t1 command")
	}
	if !st.CloseLeaf("t1", "side") {
		t.Fatal("CloseLeaf failed")
	}
	if cmd, ok := st.TakeShellCommand("t1", tabB); ok || cmd != "" {
		t.Fatalf("pending command survived CloseLeaf: %q", cmd)
	}

	tabC, ok := st.StageShellCommand("t3", "echo removed")
	if !ok {
		t.Fatal("failed to stage t3 command")
	}
	st.RemoveThread("t3")
	if cmd, ok := st.TakeShellCommand("t3", tabC); ok || cmd != "" {
		t.Fatalf("pending command survived RemoveThread: %q", cmd)
	}
}

func countPaneKind(n *TileNode, kind PaneKind) int {
	if n == nil {
		return 0
	}
	if n.IsSplit {
		return countPaneKind(n.First, kind) + countPaneKind(n.Second, kind)
	}
	count := 0
	for _, tab := range n.Tabs {
		if tab.Kind == kind {
			count++
		}
	}
	return count
}
