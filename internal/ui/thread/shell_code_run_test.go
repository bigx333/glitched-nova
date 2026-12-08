package thread_test

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const sendToTerminalLabel = "Send to terminal"

func shellRunChatTester(t *testing.T, tid string, msgs []protocol.Message) (*ui.Tester, *state.AppState) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{
		ID:     tid,
		Title:  "Shell Run Thread",
		Status: protocol.ThreadStatusIdle,
	})
	st.ActiveMessages[tid] = msgs
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	tt.Frame()
	return tt, st
}

type labeledControl struct {
	center      ui.Point
	description string
	disabled    bool
}

func findControlsByLabel(tt *ui.Tester, label string) []labeledControl {
	tree := tt.Access()
	if tree == nil {
		return nil
	}
	var out []labeledControl
	for _, n := range tree.Nodes {
		if n.Label != label {
			continue
		}
		out = append(out, labeledControl{
			center: ui.Point{
				X: float32(n.Bounds.X + n.Bounds.W/2),
				Y: float32(n.Bounds.Y + n.Bounds.H/2),
			},
			description: n.Description,
			disabled:    n.States&(1<<1) != 0,
		})
	}
	return out
}

func shellTabsInLayout(st *state.AppState, tid string) []state.PaneTab {
	layout := st.LayoutForThread(tid)
	var out []state.PaneTab
	var walk func(n *state.TileNode)
	walk = func(n *state.TileNode) {
		if n == nil {
			return
		}
		if n.IsSplit {
			walk(n.First)
			walk(n.Second)
			return
		}
		for _, tab := range n.Tabs {
			if tab.Kind == state.PaneShell {
				out = append(out, tab)
			}
		}
	}
	walk(layout.Root)
	return out
}

func activeTabInLayout(st *state.AppState, tid string) *state.PaneTab {
	layout := st.LayoutForThread(tid)
	leaf := layout.Root.FindNode(layout.ActivePaneID)
	if leaf == nil || leaf.IsSplit {
		return nil
	}
	return leaf.ActiveTab()
}

func TestShellCodeRunButtonStagesBashBlockAndOpensShellTab(t *testing.T) {
	const tid = "thr-shell-run-single"
	tt, st := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-agent-1",
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text:     "Run the test suite:\n\n```bash\n$ go test ./internal/ui/state/...\n```\n",
		},
	})

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 %q button, got %d; texts=%q", sendToTerminalLabel, len(buttons), tt.Texts())
	}
	if buttons[0].disabled {
		t.Fatal("expected play button on closed bash block to be enabled")
	}
	if buttons[0].description != "Send to terminal (does not run)" {
		t.Fatalf("tooltip = %q, want %q", buttons[0].description, "Send to terminal (does not run)")
	}
	if !tt.HasText("Copy") {
		t.Fatalf("expected Copy button beside play button; texts=%q", tt.Texts())
	}

	tt.ClickAt(buttons[0].center)

	shellTabs := shellTabsInLayout(st, tid)
	if len(shellTabs) != 1 {
		t.Fatalf("expected 1 Shell tab opened, got %d", len(shellTabs))
	}
	active := activeTabInLayout(st, tid)
	if active == nil || active.ID != shellTabs[0].ID || active.Kind != state.PaneShell {
		t.Fatalf("expected opened Shell tab to be focused, got active=%+v", active)
	}

	got, ok := st.TakeShellCommand(tid, shellTabs[0].ID)
	if !ok {
		t.Fatal("expected staged shell command after clicking play button")
	}
	if want := "go test ./internal/ui/state/..."; got != want {
		t.Fatalf("staged command = %q, want %q", got, want)
	}

	if err := tt.Click("Copy"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	if gotClip := tt.Clipboard(); gotClip != "$ go test ./internal/ui/state/...\n" {
		t.Fatalf("clipboard = %q, want raw code block", gotClip)
	}

	tt.Advance(2100 * time.Millisecond)
}

func TestShellCodeRunMultipleBlocksReuseSingleShellTab(t *testing.T) {
	const tid = "thr-shell-run-multi"
	tt, st := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-agent-multi",
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text: "Step 1:\n\n```bash\necho first\n```\n\n" +
				"Step 2:\n\n```sh\necho second\n```\n\n" +
				"Step 3:\n\n```zsh\necho third\n```\n",
		},
	})

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 3 {
		t.Fatalf("expected 3 %q buttons for bash/sh/zsh blocks, got %d; texts=%q", sendToTerminalLabel, len(buttons), tt.Texts())
	}

	tt.ClickAt(buttons[0].center)
	tabsAfterFirst := shellTabsInLayout(st, tid)
	if len(tabsAfterFirst) != 1 {
		t.Fatalf("expected 1 Shell tab after first click, got %d", len(tabsAfterFirst))
	}
	firstTabID := tabsAfterFirst[0].ID
	cmd1, ok := st.TakeShellCommand(tid, firstTabID)
	if !ok || cmd1 != "echo first" {
		t.Fatalf("first staged command = (%q, %v), want (%q, true)", cmd1, ok, "echo first")
	}

	tt.ClickAt(buttons[1].center)
	tabsAfterSecond := shellTabsInLayout(st, tid)
	if len(tabsAfterSecond) != 1 || tabsAfterSecond[0].ID != firstTabID {
		t.Fatalf("expected second click to reuse Shell tab %q, got %+v", firstTabID, tabsAfterSecond)
	}
	cmd2, ok := st.TakeShellCommand(tid, firstTabID)
	if !ok || cmd2 != "echo second" {
		t.Fatalf("second staged command = (%q, %v), want (%q, true)", cmd2, ok, "echo second")
	}
}

func TestShellCodeRunOmittedOnNonShellBlocks(t *testing.T) {
	const tid = "thr-shell-run-nonshell"
	tt, _ := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-agent-code",
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text: "```go\nfmt.Println(\"hi\")\n```\n\n" +
				"```json\n{\"ok\": true}\n```\n\n" +
				"```\nplain unlabeled block\n```\n",
		},
	})

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 0 {
		t.Fatalf("expected 0 %q buttons on go/json/unlabeled blocks, got %d", sendToTerminalLabel, len(buttons))
	}
	if !tt.HasText("Copy") {
		t.Fatalf("expected Copy buttons on non-shell blocks; texts=%q", tt.Texts())
	}
}

func TestShellCodeRunOmittedOnUserMessages(t *testing.T) {
	const tid = "thr-shell-run-user"
	tt, _ := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-user-bash",
			ThreadID: tid,
			Role:     protocol.RoleUser,
			Status:   "complete",
			Text:     "Here is what I ran:\n\n```bash\nls -la\n```\n",
		},
	})

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 0 {
		t.Fatalf("expected 0 %q buttons on user message bash block, got %d", sendToTerminalLabel, len(buttons))
	}
	if !tt.HasText("Copy") {
		t.Fatalf("expected Copy button on user message bash block; texts=%q", tt.Texts())
	}
}

func TestShellCodeRunDisabledWhileStreamingUnclosedFence(t *testing.T) {
	const tid = "thr-shell-run-stream"
	tt, st := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-agent-stream",
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "streaming",
			Text:     "Try running:\n\n",
		},
	})

	st.ActiveMessages[tid][0].Text = "Try running:\n\n```bash\ngo test ./internal/ui/panes/..."
	st.Touch(state.DomainMessages)
	tt.Advance(250 * time.Millisecond)

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 %q button during streaming, got %d; texts=%q", sendToTerminalLabel, len(buttons), tt.Texts())
	}
	if !buttons[0].disabled {
		t.Fatal("expected play button to be disabled while bash fence is still open")
	}

	tt.ClickAt(buttons[0].center)
	if tabs := shellTabsInLayout(st, tid); len(tabs) != 0 {
		t.Fatalf("clicking disabled streaming play button opened Shell tabs: %+v", tabs)
	}

	st.ActiveMessages[tid][0].Text = "Try running:\n\n```bash\ngo test ./internal/ui/panes/...\n```\n"
	st.ActiveMessages[tid][0].Status = "complete"
	st.Touch(state.DomainMessages)
	tt.Advance(250 * time.Millisecond)

	buttons = findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 %q button after fence closed, got %d", sendToTerminalLabel, len(buttons))
	}
	if buttons[0].disabled {
		t.Fatal("expected play button to be enabled once bash fence closed")
	}

	tt.ClickAt(buttons[0].center)
	tabs := shellTabsInLayout(st, tid)
	if len(tabs) != 1 {
		t.Fatalf("expected 1 Shell tab after clicking closed block, got %d", len(tabs))
	}
	got, ok := st.TakeShellCommand(tid, tabs[0].ID)
	if !ok || got != "go test ./internal/ui/panes/..." {
		t.Fatalf("staged command = (%q, %v), want (%q, true)", got, ok, "go test ./internal/ui/panes/...")
	}
}

func TestShellCodeRunDisabledOnBlankBashBlock(t *testing.T) {
	const tid = "thr-shell-run-blank"
	tt, st := shellRunChatTester(t, tid, []protocol.Message{
		{
			ID:       "m-agent-blank",
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text:     "```bash\n   \n\t\n```\n",
		},
	})

	buttons := findControlsByLabel(tt, sendToTerminalLabel)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 %q button on blank bash block, got %d; texts=%q", sendToTerminalLabel, len(buttons), tt.Texts())
	}
	if !buttons[0].disabled {
		t.Fatal("expected play button to be disabled on blank bash block")
	}

	tt.ClickAt(buttons[0].center)
	if tabs := shellTabsInLayout(st, tid); len(tabs) != 0 {
		t.Fatalf("clicking disabled blank bash play button opened Shell tabs: %+v", tabs)
	}
}
