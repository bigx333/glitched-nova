package thread_test

import (
	"context"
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
