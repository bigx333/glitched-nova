package thread_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// findChat is a chat of 30 messages, in pages of 10 if paged.
func findChat(t *testing.T, change func(b *findBackend)) (*placeChat, *findBackend) {
	b := &findBackend{page: 30}
	p := newPlaceChat(t)
	b.msgs = slices.Clone(p.st.ActiveMessages["t"])
	change(b)
	p.st.Dispatch(func() {
		p.st.Backend = b
		p.st.ActiveMessages["t"] = nil
		p.st.Touch(state.DomainMessages, state.DomainData)
	})
	p.switchTo("u")
	p.st.ReadMessagesAgain("t")
	p.switchTo("t")
	return p, b
}

type findBackend struct {
	pagedBackend
	page  int
	reads int
	input string // of any call
}

func (b *findBackend) Call(ctx context.Context, method string, params, result any) error {
	if res, ok := result.(*protocol.ThreadReadToolInputResult); ok {
		res.Input = b.input
		return nil
	}
	return b.pagedBackend.Call(ctx, method, params, result)
}

func (b *findBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.ThreadID != "t" {
		return protocol.MessageListResult{}, nil
	}
	end := len(b.msgs)
	if p.BeforeID != "" {
		if b.reads++; b.fail != nil {
			return protocol.MessageListResult{}, b.fail
		}
		end = slices.IndexFunc(b.msgs, func(m protocol.Message) bool { return m.ID == p.BeforeID })
	}
	from := max(0, end-b.page)
	return protocol.MessageListResult{Messages: slices.Clone(b.msgs[from:end]), TurnItems: b.items, HasMore: from > 0}, nil
}

func (p *placeChat) find(query string) {
	p.Helper()
	p.tt.Key(ui.Cmd, ui.KeyF)
	p.settle()
	if !p.tt.Focused("Find in chat") {
		p.Fatalf("the field of the search doesn't have the focus; texts=%q", p.tt.Texts())
	}
	p.tt.Type(query)
	p.settle()
}

func (p *placeChat) says(status string) {
	p.Helper()
	if !p.shows(status) {
		p.Fatalf("the search doesn't say %q; texts=%q", status, p.tt.Texts())
	}
}

func TestFindGoesThroughTheMatches(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		for i := range b.msgs {
			if i%10 == 3 { // three replies, taller than the view
				b.msgs[i].Text = strings.Repeat("A line.\n\n", 60) + fmt.Sprintf("The **nee**dle of %d", i) + strings.Repeat("\n\nA line.", 60)
			}
		}
	})
	p.scroll(-900)
	var read string
	for _, s := range p.tt.Texts() {
		if (strings.HasPrefix(s, "Question") || strings.HasPrefix(s, "Answer")) && p.shows(s) && p.y(s) > 100 {
			read = s
		}
	}
	at := p.y(read)

	p.find("NEEDLE")
	for i, want := range []struct {
		key    ui.Key
		mods   ui.Modifiers
		status string
		text   string
	}{
		{0, 0, "3 of 3", "The needle of 23"},
		{ui.KeyEnter, 0, "1 of 3", "The needle of 3"},
		{ui.KeyDown, 0, "2 of 3", "The needle of 13"},
		{ui.KeyUp, 0, "1 of 3", "The needle of 3"},
		{ui.KeyEnter, ui.Shift, "3 of 3", "The needle of 23"},
	} {
		if want.key != 0 {
			p.tt.Key(want.mods, want.key)
			p.settle()
		}
		p.says(want.status)
		if !p.shows(want.text) {
			t.Fatalf("step %d: %q isn't in view", i, want.text)
		}
	}
	// The reader looks around, and the search leaves the chat there.
	p.scroll(400)
	if p.shows("The needle of 23") {
		t.Fatal("the match holds the view")
	}
	p.scroll(-400)
	p.tt.Type("s")
	p.settle()
	p.says("No matches")

	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	if _, open := p.tt.Find("Find in chat"); open {
		t.Error("Escape doesn't close the search")
	}
	if y := p.y(read); !near(y, at) {
		t.Errorf("closed, %q is at %v, was at %v", read, y, at)
	}
}

func TestFindLoadsEarlierMessages(t *testing.T) {
	p, b := findChat(t, func(b *findBackend) {
		b.page = 6
		b.msgs[1].Text = "The needle at the start"
		b.msgs[27].Text = "The needle near the end"
	})
	p.find("needle")
	p.says("2 of 2")
	if !p.shows("The needle near the end") || b.reads != 4 {
		t.Errorf("the newest match isn't in view, or %d pages were read", b.reads)
	}
	p.tt.Key(0, ui.KeyEnter)
	p.settle()
	p.says("1 of 2")
	if !p.shows("The needle at the start") {
		t.Error("a match in an earlier page isn't in view")
	}
	// The place in the chat isn't the search's: it opens at its end again.
	p.switchTo("u")
	p.switchTo("t")
	if !p.shows("The needle near the end") {
		t.Errorf("left while searching, it opens elsewhere; texts=%q", p.tt.Texts())
	}
}

func TestFindSaysWhatItCouldNotSearch(t *testing.T) {
	p, b := findChat(t, func(b *findBackend) { b.page, b.fail = 6, errors.New("disk full") })
	p.find("Question 0 of")
	p.says("No matches")
	if !p.tt.HasText("Earlier messages couldn't be loaded: disk full") {
		t.Errorf("it doesn't say what is missing; texts=%q", p.tt.Texts())
	}
	if b.reads != 1 {
		t.Errorf("it asked %d times", b.reads)
	}
	b.fail = nil
	p.tt.Type(" t")
	p.settle()
	p.says("1 of 1")
}

func TestFindOpensWhatIsCollapsed(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		at := b.msgs[4].CreatedAt
		b.msgs[5].Reasoning = "A thought needle"
		b.msgs[5].RunID = "r"
		for i := range 3 {
			b.items = append(b.items, protocol.TurnItem{ID: fmt.Sprint("call", i), ThreadID: "t", RunID: "r", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone,
				Title: fmt.Sprint("Step ", i), InputSummary: "go test", OutputPreview: fmt.Sprint("first line\nthe needle in output ", i), CreatedAt: at.Add(time.Duration(i+1) * time.Second)})
		}
	})
	p.find("needle")
	for i, want := range []string{"A thought needle", "the needle in output 0", "the needle in output 1", "the needle in output 2"} {
		p.tt.Key(0, ui.KeyEnter)
		p.settle()
		found := slices.ContainsFunc(p.tt.Texts(), func(s string) bool { return strings.Contains(s, "needle") && p.shows(s) })
		if !found {
			t.Fatalf("match %d (%q) isn't in view; texts=%q", i, want, p.tt.Texts())
		}
	}
	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	p.scroll(-20000)
	for _, s := range p.tt.Texts() {
		if strings.Contains(s, "needle") || s == "Step 0" {
			t.Errorf("%q still shows after the search", s)
		}
	}
}

// Another pane has keys of its own.
func TestFindIsTheChatsOnlyWhileItsPaneIsActive(t *testing.T) {
	p, _ := findChat(t, func(*findBackend) {})
	p.st.Dispatch(func() {
		p.st.OpenPaneTab("t", "", state.PaneTab{ID: "sh", Kind: state.PaneShell, Title: "Shell"})
	})
	p.settle()
	p.tt.Key(ui.Cmd, ui.KeyF)
	p.settle()
	if _, open := p.tt.Find("Find in chat"); open {
		t.Error("Ctrl+F in a shell searches the chat")
	}
}

// After its first match only the reader moves the chat.
func TestFindLeavesTheReaderWhereTheyScroll(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		b.msgs[3].Text = strings.Repeat("A line.\n\n", 80) + "The only needle" + strings.Repeat("\n\nA line.", 80)
	})
	p.find("needle")
	p.says("1 of 1")
	p.scroll(700)
	if p.shows("The only needle") {
		t.Fatal("the match holds the view")
	}
	p.tt.Key(0, ui.KeyEnter)
	p.settle()
	if !p.shows("The only needle") {
		t.Error("Enter doesn't lead back to the only match")
	}

	p.tt.Type("work")
	p.settle()
	p.says("No matches")
	p.scroll(300)
	before := p.tt.Texts()
	p.message("r", protocol.RoleAssistant, "This is needlework")
	p.settle()
	p.says("1 match")
	if p.shows("This is needlework") || !slices.Equal(before[len(before)-3:], p.tt.Texts()[len(p.tt.Texts())-3:]) {
		t.Error("a reply that comes in with a match takes the reader there")
	}
	p.tt.Key(0, ui.KeyEnter)
	p.settle()
	p.says("1 of 1")
}

// The composer stops a run with Escape, but first closes the search.
func TestEscapeInTheComposerClosesTheSearch(t *testing.T) {
	p, _ := findChat(t, func(*findBackend) {})
	p.st.Dispatch(func() {
		th := p.st.Threads[0]
		th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "r"
		p.st.UpsertThread(th)
	})
	p.find("Question")
	p.tt.ClickAt(ui.Point{X: 300, Y: 690})
	p.settle()
	if p.tt.Focused("Find in chat") {
		t.Fatal("the composer doesn't have the focus")
	}
	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	if _, open := p.tt.Find("Find in chat"); open {
		t.Error("the search is still open")
	}
	if th, _ := p.st.FindThread("t"); th.Status != protocol.ThreadStatusWorking {
		t.Errorf("the run is %s", th.Status)
	}
}

// Closed in the frame of a jump, the chat goes back and not on to the match.
func TestFindClosedOnTheWayGoesBack(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) { b.msgs[1].Text = "The needle at the start" })
	p.find("needle")
	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	end := p.tt.Texts()
	p.tt.Key(ui.Cmd, ui.KeyF)
	p.settle()
	p.tt.Type("needle")
	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	if !slices.Equal(end, p.tt.Texts()) {
		t.Errorf("it shows %q, at the end was %q", p.tt.Texts(), end)
	}
}

func TestFindShowsWhatACallCutsOff(t *testing.T) {
	command := strings.Repeat("word ", 60) + "needle"
	p, _ := findChat(t, func(b *findBackend) {
		b.msgs[5].RunID = "r"
		b.items = []protocol.TurnItem{{ID: "call", ThreadID: "t", RunID: "r", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone,
			Title: "Step", InputSummary: command, CreatedAt: b.msgs[4].CreatedAt.Add(time.Second)}}
	})
	p.find("needle")
	p.says("1 of 1")
	if !p.shows(command) {
		t.Errorf("the call isn't open; texts=%q", p.tt.Texts())
	}

	p, _ = findChat(t, func(b *findBackend) {
		b.msgs[5].RunID = "r"
		b.items = []protocol.TurnItem{{ID: "call", ThreadID: "t", RunID: "r", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone,
			ToolName: "Bash", InputSummary: command, CreatedAt: b.msgs[4].CreatedAt.Add(time.Second)}}
	})
	p.find("needle")
	p.says("1 of 1")
	if !slices.ContainsFunc(p.tt.Texts(), func(s string) bool { return strings.HasPrefix(s, "…") && strings.HasSuffix(s, "needle") }) {
		t.Errorf("the end of the title doesn't show; texts=%q", p.tt.Texts())
	}
}

// What an opened call shows is found as it is shown, not as the hub has it.
func TestFindInWhatACallShows(t *testing.T) {
	lines := "needle at the start" + strings.Repeat("\nline", 40)
	for name, c := range map[string]struct {
		item  protocol.TurnItem
		query string
		text  string // that shows with the match, or "" if there is none
	}{
		"title":         {protocol.TurnItem{ToolName: "Read", InputSummary: `{"file_path":"cmd/nova/gui.go"}`, TouchedPaths: []string{"cmd/nova/gui.go"}}, "nova/gui", "Read cmd/nova/gui.go"},
		"edit":          {protocol.TurnItem{ToolName: "Edit", InputSummary: `{"file_path":"a.go","old_string":"hay","new_string":"the needle"}`}, "needle", "+ the needle"},
		"field":         {protocol.TurnItem{ToolName: "mcp__shop__order", InputSummary: `{"item_name":"a needle"}`}, "needle", "a needle"},
		"label":         {protocol.TurnItem{ToolName: "mcp__shop__order", InputSummary: `{"needle_size":"4"}`}, "needle size", "Needle size"},
		"syntax":        {protocol.TurnItem{ToolName: "mcp__shop__order", InputSummary: `{"needle_size":"4"}`}, "needle_size", ""},
		"result":        {protocol.TurnItem{ToolName: "mcp__shop__order", OutputPreview: `{"found":"a needle"}`}, "needle", "a needle"},
		"folded output": {protocol.TurnItem{ToolName: "Bash", Kind: protocol.TurnItemCommand, InputSummary: "make", OutputPreview: lines}, "needle", lines},
		"no news":       {protocol.TurnItem{ToolName: "Edit", InputSummary: `{"file_path":"a.go"}`, OutputPreview: "The file a.go has been updated successfully."}, "successfully", ""},
		"second file":   {protocol.TurnItem{ToolName: "Edit", InputSummary: `{"file_path":"a.go"}`, TouchedPaths: []string{"a.go", "lib/needle.go"}}, "needle", "lib/needle.go"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := findChat(t, func(b *findBackend) {
				b.msgs[5].RunID = "r"
				it := c.item
				it.ID, it.ThreadID, it.RunID, it.Phase, it.CreatedAt = "call", "t", "r", protocol.TurnPhaseDone, b.msgs[4].CreatedAt.Add(time.Second)
				if it.Kind == "" {
					it.Kind = protocol.TurnItemMCPTool
				}
				b.items = []protocol.TurnItem{it}
			})
			p.find(c.query)
			if c.text == "" {
				p.says("No matches")
				return
			}
			p.says("1 of 1")
			if !p.shows(c.text) {
				t.Errorf("%q doesn't show; texts=%q", c.text, p.tt.Texts())
			}
			p.tt.Key(0, ui.KeyEscape)
			p.settle()
			if _, open := p.tt.Find(c.text); open {
				t.Errorf("%q still shows after the search", c.text)
			}
		})
	}
}

// The arguments load as the search opens a call, and may have more matches.
func TestFindStaysAtItsMatchAsArgumentsLoad(t *testing.T) {
	for name, c := range map[string]struct{ summary, input, text, status string }{
		"more before it":   {`{"first":"a needle...","second":"the last needle"}`, `{"first":"` + strings.Repeat("a needle ", 6) + `","second":"the last needle"}`, "the last needle", "7 of 7"},
		"a list before":    {`{"first":"needle","second":"needle"}`, `{"items":["needle","needle"],"first":"needle","second":"needle"}`, "needle", "4 of 4"},
		"text comes after": {`{"first":"needle","second":"a needle..."}`, `{"first":"needle","second":"a needle and a needle"}`, "a needle and a needle", "2 of 3"},
		"an edit":          {`{"old_string":"hay","new_string":"a needle"}`, `{"old_string":"hay\nneedle\nhay","new_string":"a needle"}`, "+ a needle", "2 of 2"},
		"the same twice":   {`{"first":"a needle","second":"a needle"}`, `{"first":"a needle","second":"a needle","third":"hay"}`, "a needle", "2 of 2"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := findChat(t, func(b *findBackend) {
				b.input = c.input
				b.msgs[5].RunID = "r"
				tool := "mcp__shop__order"
				if name == "an edit" {
					tool = "Edit"
				}
				b.items = []protocol.TurnItem{{ID: "call", ThreadID: "t", RunID: "r", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: tool,
					InputSummary: c.summary, CreatedAt: b.msgs[4].CreatedAt.Add(time.Second)}}
			})
			p.find("needle")
			p.says(c.status)
			if !p.shows(c.text) {
				t.Errorf("the match doesn't show; texts=%q", p.tt.Texts())
			}
		})
	}
}

// What loads above a match doesn't push it out of view.
func TestFindShowsItsMatchAfterArgumentsLoad(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		b.msgs[5].RunID = "r"
		b.items = []protocol.TurnItem{{ID: "call", ThreadID: "t", RunID: "r", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "mcp__shop__order",
			InputSummary: `{"second":"a needle"}`, CreatedAt: b.msgs[4].CreatedAt.Add(time.Second)}}
	})
	p.find("needle")
	if p.says("1 of 1"); !p.shows("a needle") || p.tt.HasText("First") {
		t.Fatalf("texts=%q", p.tt.Texts())
	}
	p.st.Dispatch(func() {
		p.st.SetToolInput(state.ItemKey{ThreadID: "t", ItemID: "call"}, state.ToolInput{JSON: `{"first":"` + strings.Repeat("line\\n", 80) + `","second":"a needle"}`, Ended: true})
	})
	p.settle()
	if !p.tt.HasText("First") || !p.shows("a needle") {
		t.Errorf("the match doesn't show any more; texts=%q", p.tt.Texts())
	}
}

// A search opens the readable call, and leaves it as the reader had it.
func TestFindInACallThatShowsRaw(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		b.msgs[29].RunID = "r"
		b.items = []protocol.TurnItem{{ID: "call", ThreadID: "t", RunID: "r", Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone, ToolName: "mcp__shop__order",
			InputSummary: `{"needle_size":"4"}`, CreatedAt: b.msgs[28].CreatedAt.Add(time.Second)}}
	})
	for _, label := range []string{"Used a tool", "Order · shop", "Raw: Order · shop"} {
		if err := p.tt.Click(label); err != nil {
			t.Fatalf("%v; texts=%q", err, p.tt.Texts())
		}
		p.settle()
	}
	p.find("needle size")
	p.says("1 of 1")
	if !p.shows("Needle size") {
		t.Errorf("the match doesn't show; texts=%q", p.tt.Texts())
	}
	if err := p.tt.Click("Raw: Order · shop"); err != nil { // the reader's own click counts no less
		t.Fatal(err)
	}
	p.settle()
	p.tt.Key(0, ui.KeyEscape)
	p.settle()
	if !p.shows(`{"needle_size":"4"}`) {
		t.Errorf("the call isn't raw again; texts=%q", p.tt.Texts())
	}
}

func TestFindInAPlanAndTheAnswerToIt(t *testing.T) {
	p, _ := findChat(t, func(b *findBackend) {
		plan := planItem("t", "deny", "Scroll the needle", protocol.TurnPhaseDone)
		plan.Meta, _ = json.Marshal(protocol.PlanCall{Plan: "## A **nee**dle\n\n" + strings.Repeat("A line.\n\n", 60) + "The last needle", Decision: "deny", Note: "Scroll the needle"})
		plan.CreatedAt = b.msgs[10].CreatedAt.Add(time.Millisecond)
		b.items = append(b.items, plan)
	})
	p.find("needle")
	p.says("3 of 3")
	for _, want := range []struct{ status, text string }{{"3 of 3", "Scroll the needle"}, {"2 of 3", "The last needle"}, {"1 of 3", "A needle"}} {
		p.says(want.status)
		if !p.shows(want.text) {
			t.Fatalf("%s: %q isn't in view", want.status, want.text)
		}
		p.tt.Key(0, ui.KeyUp)
		p.settle()
	}
}

func TestFindWithEarlierSteps(t *testing.T) {
	p, _ := findChat(t, func(*findBackend) {})
	p.st.Dispatch(func() {
		p.st.EarlierSteps["t"] = []protocol.EarlierItems{{TurnItemCursor: protocol.TurnItemCursor{RunID: "r", FirstID: "step"}, Rows: 30, Calls: 30}}
		p.st.Touch(state.DomainMessages, state.DomainData)
	})
	p.find("missing-needle")
	p.says("No matches in loaded steps")
	p.says("Only loaded steps were searched.")
}
