package thread_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// inputHub gives the arguments of calls.
type inputHub struct {
	mockBackend
	input string
	asked int
}

func (h *inputHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodThreadReadToolInput {
		h.asked++
		*result.(*protocol.ThreadReadToolInputResult) = protocol.ThreadReadToolInputResult{Input: h.input}
		return nil
	}
	return h.mockBackend.Call(ctx, method, params, result)
}

func toolRowChat(t *testing.T, hub state.Backend, width float32, items ...protocol.TurnItem) (*state.AppState, *ui.Tester) {
	t.Helper()
	const tid = "thr-rows"
	st := state.NewAppState(hub)
	now := time.Now()
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "go", CreatedAt: now},
		{ID: "a", ThreadID: tid, RunID: "r", Role: protocol.RoleAssistant, Status: "complete", Text: "Done", CreatedAt: now},
	}
	for i := range items {
		items[i].ThreadID, items[i].RunID, items[i].MessageID, items[i].Ordinal, items[i].CreatedAt = tid, "r", "a", i, now
	}
	st.ActiveTurnItems[tid] = items
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, width, 1000)
	t.Cleanup(tt.Close)
	tt.Frame()
	return st, tt
}

func clickText(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
}

// The text of a call gives way to how it failed and to its time, whatever the
// width of the window.
func TestToolRowKeepsItsTime(t *testing.T) {
	exit := 1
	folder := strings.Repeat("folder/", 40)
	for _, width := range []float32{420, 640, 920, 1600} {
		_, tt := toolRowChat(t, &mockBackend{}, width, protocol.TurnItem{
			ID: "e", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseFailed, ToolName: "Edit", Title: "Edit",
			InputSummary: folder + "timeline.go", ExitCode: &exit, DurationMs: 129400,
		})
		clickText(t, tt, "Edited a file · 1 failed · 129.4s")
		var end float32 // of the part before
		for _, part := range []string{"/timeline.go", "exit 1", "129.4s"} {
			r, ok := tt.Find(part)
			if !ok || r.W < 20 || r.X+0.5 < end || r.X+r.W > width {
				t.Errorf("%v: %q is at %+v (found %v), after what ends at %v", width, part, r, ok, end)
			}
			end = r.X + r.W
		}
	}
}

// An opened call asks the hub for its arguments, and shows them without JSON
// until "Raw" is pressed.
func TestOpenedToolCall(t *testing.T) {
	hub := &inputHub{input: `{"teamId":"[TOKEN]","note":"All of the text that the list has only a part of"}`}
	_, tt := toolRowChat(t, hub, 920, protocol.TurnItem{
		ID: "m", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "mcp__linear__list_team_members", Title: "mcp__linear__list_team_members",
		InputSummary: `{"teamId":"[TOKEN]","note":"All of…"}`, OutputPreview: `{"members":[{"name":"Ada"}]}`, DurationMs: 40,
	})
	clickText(t, tt, "Used a tool")
	if hub.asked != 0 {
		t.Error("the arguments of a closed call are loaded")
	}
	const title = "List team members · linear"
	if tt.HasText("mcp__") || tt.HasText("40ms") {
		t.Errorf("the row shows a raw name or a time that says nothing: %q", tt.Texts())
	}
	clickText(t, tt, title)
	tt.Frame()
	for _, want := range []string{"Team", "[TOKEN]", "Note", "All of the text that the list has only a part of", "Result", "Members", "• Name: Ada", "Took 40ms"} {
		if !tt.HasExactText(want) {
			t.Errorf("no %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText(`{"`) || tt.HasText("mcp__") || tt.HasText("Load full output") {
		t.Errorf("the readable form shows raw data: %q", tt.Texts())
	}
	clickText(t, tt, "Raw: "+title)
	for _, want := range []string{"mcp__linear__list_team_members", hub.input, `{"members":[{"name":"Ada"}]}`} {
		if !tt.HasExactText(want) {
			t.Errorf("raw: no %q; texts=%q", want, tt.Texts())
		}
	}
	clickText(t, tt, "Readable: "+title)
	clickText(t, tt, title)
	clickText(t, tt, title)
	if hub.asked != 1 {
		t.Errorf("asked %d times", hub.asked)
	}
}

func TestToDoUpdatesAreOneRow(t *testing.T) {
	todo := func(id string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: "TodoWrite", Title: "TodoWrite", OutputPreview: "Todos have been modified successfully."}
	}
	hub := &inputHub{input: `{"todos":[{"content":"Find it","status":"completed"},{"content":"Fix it","status":"pending"}]}`}
	_, tt := toolRowChat(t, hub, 920, todo("1"), todo("2"), todo("3"))
	n := 0
	clickText(t, tt, "Updated to-dos") // the group
	for _, s := range tt.Texts() {
		if s == "Updated to-dos" {
			n++
		}
	}
	if n != 2 { // the group and one row
		t.Errorf("%d lines: %q", n, tt.Texts())
	}
}

// A call that the user refused didn't fail, and wasn't made either.
func TestDeniedCallSaysSo(t *testing.T) {
	_, tt := toolRowChat(t, &mockBackend{}, 640, protocol.TurnItem{
		ID: "d", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, ToolName: "Bash", InputSummary: "make deploy", Error: protocol.DeniedByUser,
	})
	clickText(t, tt, "Ran a command · 1 denied")
	if !tt.HasText("denied") || tt.HasText("failed") {
		t.Errorf("shows %q", tt.Texts())
	}
}

// Agents give the text of a failed command as its output and as its error. It
// shows once, as the error. The hub has only the start of a long error, so that
// is taken from the output.
func TestFailedCallShowsItsErrorOnce(t *testing.T) {
	long := strings.Repeat("a line of the build\n", 400) + "the last line"
	for name, tc := range map[string]struct {
		output, live, failed, want string
	}{
		"same":        {"Exit code 3\nboom", "", "Exit code 3\nboom", "boom"},
		"cut":         {long[:497] + "...", long, long[:497] + "...", "the last line"},
		"old hub":     {long[len(long)-4096:], "", long, "the last line"},
		"in a letter": {"\uFFFD" + long[len(long)-4096:], "", "é" + long[len(long)-4096:], "the last line"},
		"alike":       {long[:497] + "...", long, "..." + long[:400] + "why", "why"},
		"different":   {"compiling\nboom", "", "exit code 3", "exit code 3"},
		"no output":   {"", "", "boom", "boom"},
	} {
		st, tt := toolRowChat(t, &mockBackend{}, 920, protocol.TurnItem{
			ID: "f", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, ToolName: "Bash", InputSummary: "make", OutputPreview: tc.output, Error: tc.failed,
		})
		if tc.live != "" {
			st.CommandOutputs = map[state.ItemKey]state.CommandOutput{{ThreadID: "thr-rows", ItemID: "f"}: {Text: tc.live}}
		}
		clickText(t, tt, "Ran a command · 1 failed")
		clickText(t, tt, "Ran make")
		tt.Frame()
		texts := strings.Join(tt.Texts(), "\n")
		if n := strings.Count(texts, tc.want); n != 1 {
			t.Errorf("%s: %q stands there %d times: %q", name, tc.want, n, tt.Texts())
		}
		if name == "different" && !strings.Contains(texts, "compiling") {
			t.Errorf("the output is gone: %q", tt.Texts())
		}
		if (name == "cut" || name == "old hub" || name == "in a letter") && (strings.Count(texts, "a line of the build") > 12 || !tt.HasText("more lines")) {
			t.Errorf("all of a long error shows: %d lines", strings.Count(texts, "a line of the build"))
		}
	}
}

// A stopped call says so once, also if its output is the same text.
func TestStoppedCallShowsItsReasonOnce(t *testing.T) {
	for _, output := range []string{protocol.ToolStopped, "compiling"} {
		_, tt := toolRowChat(t, &mockBackend{}, 920, protocol.TurnItem{
			ID: "s", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseFailed, ToolName: "Bash", InputSummary: "make", OutputPreview: output, Error: protocol.ToolStopped,
		})
		clickText(t, tt, "Ran a command · 1 stopped")
		clickText(t, tt, "Ran make")
		tt.Frame()
		texts := strings.Join(tt.Texts(), "\n")
		if strings.Count(texts, protocol.ToolStopped) != 1 || !strings.Contains(texts, output) || strings.Contains(texts, "failed") {
			t.Errorf("output %q: shows %q", output, tt.Texts())
		}
	}
}

type earlierCallsHub struct {
	state.BaseBackend
	asked *protocol.TurnItemCursor
	items []protocol.TurnItem
}

func (h *earlierCallsHub) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.BeforeItems == nil {
		return protocol.MessageListResult{Unchanged: true}, nil
	}
	h.asked = p.BeforeItems
	return protocol.MessageListResult{TurnItems: h.items}, nil
}

func TestLoadEarlierSteps(t *testing.T) {
	hub := &earlierCallsHub{}
	gap := protocol.EarlierItems{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "a1", BeforeItemID: "a3"}, MessageID: "a", Rows: 2, Calls: 2, Failed: 1}
	st, tt := toolRowChat(t, hub, 720,
		protocol.TurnItem{ID: "a3", Kind: protocol.TurnItemCommand, Title: "Step three", Phase: protocol.TurnPhaseRunning})
	st.Dispatch(func() {
		st.EarlierSteps["thr-rows"] = []protocol.EarlierItems{gap}
		st.Touch(state.DomainMessages, state.DomainData)
	})
	tt.Frame()
	first := st.ActiveTurnItems["thr-rows"][0]
	first.ID, first.Title, first.Phase, first.Ordinal = "a1", "Step one", protocol.TurnPhaseFailed, 0
	second := first
	second.ID, second.Title, second.Phase = "a2", "Step two", protocol.TurnPhaseDone
	hub.items = []protocol.TurnItem{first, second}
	clickText(t, tt, "3 tool calls · 1 failed · 1 running")
	if hub.asked != nil {
		t.Fatal("opening the group loaded older calls")
	}
	clickText(t, tt, "Load earlier steps")
	tt.Frame()
	if hub.asked == nil || *hub.asked != gap.TurnItemCursor {
		t.Fatalf("requested %+v", hub.asked)
	}
	if len(st.ActiveMessages["thr-rows"]) != 2 || !tt.HasText("Ran 3 commands · 1 failed · 1 running") || tt.HasText("Load earlier steps") {
		t.Fatalf("after loading: %q", tt.Texts())
	}
	var y float32
	for _, label := range []string{"Step one", "Step two", "Step three"} {
		box, ok := tt.Find(label)
		if !ok || box.Y <= y {
			t.Fatalf("missing or misplaced %q: %q", label, tt.Texts())
		}
		y = box.Y
	}
}
