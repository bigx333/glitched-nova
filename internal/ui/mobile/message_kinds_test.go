package mobile

import (
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const kindsThread = "th-kinds"

// messageKind is something a chat can hold, and what both apps must show of it.
type messageKind struct {
	name string
	add  func(st *state.AppState, at time.Time)
	want []string
}

func addMessage(m protocol.Message) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		m := m
		m.ThreadID, m.CreatedAt, m.UpdatedAt = kindsThread, at, at
		if m.ID == "" {
			m.ID = "m-kind"
		}
		if m.Status == "" {
			m.Status = "complete"
		}
		st.ActiveMessages[kindsThread] = append(st.ActiveMessages[kindsThread], m)
	}
}

func addItem(it protocol.TurnItem) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		it := it
		it.ID, it.ThreadID, it.CreatedAt, it.UpdatedAt = "it-kind", kindsThread, at, at
		if it.Phase == "" {
			it.Phase = protocol.TurnPhaseDone
		}
		st.ActiveTurnItems[kindsThread] = append(st.ActiveTurnItems[kindsThread], it)
	}
}

func addQueued(qm protocol.QueuedMessage) func(*state.AppState, time.Time) {
	return func(st *state.AppState, at time.Time) {
		qm.ID, qm.ThreadID, qm.CreatedAt = "q-kind", kindsThread, at
		st.QueuedMessages[kindsThread] = []protocol.QueuedMessage{qm}
	}
}

func crewReport(status, title string) protocol.TurnItem {
	return protocol.TurnItem{Kind: protocol.TurnItemKindNotification, Title: title,
		InputSummary: `{"fromThreadId":"th-1","state":"` + status + `","summary":"What the crew says"}`}
}

const user, agent, system = protocol.RoleUser, protocol.RoleAssistant, protocol.RoleSystem

func messageKinds() []messageKind {
	return []messageKind{
		{"user", addMessage(protocol.Message{Role: user, Text: "Typed text"}), []string{"Typed text", "5m ago"}},
		{"user with a linked thread", addMessage(protocol.Message{Role: user, Text: "[Broken build](thread:th-9)\n\nLook at this"}), []string{"Broken build", "Look at this", "5m ago"}},
		{"user with only a linked thread", addMessage(protocol.Message{Role: user, Text: "[Broken build](thread:th-9)"}), []string{"Broken build", "5m ago"}},
		{"user with a file", addMessage(protocol.Message{Role: user, Attachments: []protocol.Attachment{{ID: "att-1", Filename: "notes.pdf", MimeType: "application/pdf"}}}), []string{"notes.pdf", "5m ago"}},
		{"user waiting for the step to end", addMessage(protocol.Message{Role: user, Text: "Typed text", SteerPending: true}), []string{"Typed text", "Waiting for the agent's current step to finish", "Interrupt now"}},
		{"agent", addMessage(protocol.Message{Role: agent, Text: "Answered text", ModelID: "claude-sonnet-4-5"}), []string{"Answered text", "Claude Sonnet 4.5", "5m ago"}},
		{"agent with reasoning", addMessage(protocol.Message{Role: agent, Text: "Answered text", Reasoning: "Because"}), []string{"Thinking", "Answered text"}},
		{"agent with only reasoning", addMessage(protocol.Message{Role: agent, Reasoning: "Because"}), []string{"Thinking", "5m ago"}},
		{"agent without text", addMessage(protocol.Message{Role: agent, ModelID: "claude-sonnet-4-5"}), []string{"Claude Sonnet 4.5", "5m ago"}},
		{"agent with a file", addMessage(protocol.Message{Role: agent, Text: "Answered text", Parts: []protocol.ContentPart{{Type: "mention", Path: "docs/plan.md"}}}), []string{"docs/plan.md"}},
		{"agent stopped", addMessage(protocol.Message{Role: agent, Text: "Answered", Status: "aborted"}), []string{"Stopped"}},
		{"agent error", addMessage(protocol.Message{Role: agent, Text: "It broke", Status: "error"}), []string{"It broke"}},
		{"compaction", addMessage(protocol.Message{Role: system, Text: "A long summary"}), []string{"Context compacted"}},
		{"compaction by the agent", addMessage(protocol.Message{Role: agent, Text: "A long summary", Parts: []protocol.ContentPart{{Type: "compact"}}}), []string{"Context compacted"}},
		{"failed crew report", addItem(crewReport("failed", "Crew failed: Build")), []string{"Crew failed: Build", "Failed", "What the crew says"}},
		{"crew needs you", addItem(crewReport("needs_you", "Agent update: Build")), []string{"Agent update: Build", "Needs you", "What the crew says"}},
		{"message to an agent", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "message_agent", Title: "message_agent"}), []string{"1 tool action"}},
		{"visual error", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "html_render", Phase: protocol.TurnPhaseFailed, Error: "The page is too big"}), []string{"The page is too big"}},
		{"html visual", addItem(protocol.TurnItem{Kind: protocol.TurnItemMCPTool, ToolName: "html_render", OutputPreview: `{"kind":"html_visual","title":"Build size","fileUrl":"file:///tmp/none.html"}`}), []string{"Build size"}},
		{"running subagent", addItem(protocol.TurnItem{Kind: protocol.TurnItemSubagent, Title: "Looking around", Phase: protocol.TurnPhaseRunning}), []string{"Looking around"}},
		{"queued", addQueued(protocol.QueuedMessage{Mode: "queue", Text: "Later text"}), []string{"Later text"}},
		{"waiting for the machine", addQueued(protocol.QueuedMessage{Mode: protocol.QueuedMessageModeWaiting, Text: "Later text"}), []string{"Waiting for the machine to wake (1)", "Later text"}},
		{"not delivered", addQueued(protocol.QueuedMessage{Mode: protocol.QueuedMessageModeWaiting, Text: "Later text", Error: "out of credits"}), []string{"Not delivered (1)", "out of credits", "Later text", "Retry"}},
		{"unsent", func(st *state.AppState, _ time.Time) {
			st.SaveUnsentMessage(kindsThread, state.UnsentMessage{CommandID: "c", Text: "Lost text"})
		}, []string{"Lost text"}},
	}
}

// kindsState is a chat of a question and then what kinds add.
func kindsState(now time.Time, kinds ...messageKind) *state.AppState {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Backend = state.BaseBackend{} // has no other messages
	st.UpsertThread(protocol.Thread{ID: kindsThread, Title: "Every kind", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "claude-sonnet-4-5", UpdatedAt: now})
	for i, k := range kinds {
		n := len(st.ActiveMessages[kindsThread])
		k.add(st, now.Add(-5*time.Minute-time.Duration(30-i)*time.Second))
		for j := n; j < len(st.ActiveMessages[kindsThread]); j++ {
			st.ActiveMessages[kindsThread][j].ID += "-" + k.name
		}
		for j := range st.ActiveTurnItems[kindsThread] {
			if it := &st.ActiveTurnItems[kindsThread][j]; it.ID == "it-kind" {
				it.ID += "-" + k.name
			}
		}
	}
	return st
}

func desktopKinds(t *testing.T, h float32, kinds ...messageKind) *ui.Tester {
	t.Helper()
	var st *state.AppState
	tt := ui.NewTester(func() {
		if st == nil {
			st = kindsState(ui.Current().Now(), kinds...)
		}
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, kindsThread)
	}, 920, h)
	tt.Frame()
	tt.Frame()
	return tt
}

func phoneKinds(t *testing.T, h float32, kinds ...messageKind) *ui.Tester {
	t.Helper()
	var st *state.AppState
	sh := NewShell()
	tt := ui.NewTester(func() {
		if st == nil {
			st = kindsState(ui.Current().Now(), kinds...)
			sh.MessagesLoaded[kindsThread], sh.MachinesFetched, sh.HubsFetched = true, true, true
			sh.openThread(st, kindsThread)
		}
		RootView(st, sh)
	}, 390, h)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	tt.Frame()
	return tt
}

// The phone shows everything of a message that the desktop shows.
func TestPhoneShowsEveryMessageKind(t *testing.T) {
	for _, k := range messageKinds() {
		t.Run(k.name, func(t *testing.T) {
			for _, app := range []struct {
				name string
				open func(*testing.T, float32, ...messageKind) *ui.Tester
			}{{"desktop", desktopKinds}, {"phone", phoneKinds}} {
				tt := app.open(t, 900, k)
				texts := tt.Texts()
				tt.Close()
				for _, want := range k.want {
					if !slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, want) }) {
						t.Errorf("the %s lacks %q", app.name, want)
					}
				}
			}
		})
	}
}

// TestDrawEveryMessageKind writes a chat of every kind, as both apps draw it,
// to the directory in NOVA_MESSAGE_KINDS.
func TestDrawEveryMessageKind(t *testing.T) {
	dir := os.Getenv("NOVA_MESSAGE_KINDS")
	if dir == "" {
		t.Skip("NOVA_MESSAGE_KINDS is not set")
	}
	kinds := slices.DeleteFunc(messageKinds(), func(k messageKind) bool { return k.name == "waiting for the machine" || k.name == "queued" })
	for name, open := range map[string]func(*testing.T, float32, ...messageKind) *ui.Tester{"desktop": desktopKinds, "phone": phoneKinds} {
		tt := open(t, 2600, kinds...)
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
		f.Close()
		tt.Close()
	}
}
