package thread_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// placeBackend has the messages of two chats.
type placeBackend struct {
	pagedBackend
	chats map[string][]protocol.Message
}

func (b *placeBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	return protocol.MessageListResult{Messages: b.chats[p.ThreadID]}, nil
}

// The hub's copy of a message has another ID than the one shown until then.
func (b *placeBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{Message: &protocol.Message{ID: "sent", ThreadID: p.ThreadID, Role: protocol.RoleUser, Status: "complete", Text: p.Text, CreatedAt: time.Now()}}, nil
}

type placeChat struct {
	*testing.T
	st   *state.AppState
	tt   *ui.Tester
	open *ui.Signal[string]
}

func newPlaceChat(t *testing.T) *placeChat {
	b := &placeBackend{chats: map[string][]protocol.Message{}}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Threads = []protocol.Thread{{ID: "t", Title: "Long", Status: protocol.ThreadStatusIdle}, {ID: "u", Title: "Other", Status: protocol.ThreadStatusIdle}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "t"})
	for _, id := range []string{"t", "u"} {
		var msgs []protocol.Message
		for i := range 30 {
			role := protocol.RoleUser
			text := fmt.Sprintf("Question %d of %s", i, id)
			if i%2 == 1 {
				role, text = protocol.RoleAssistant, fmt.Sprintf("Answer %d of %s.%s", i, id, strings.Repeat("\n\nMore words that wrap where the window is narrow, as they are many.", 5))
			}
			msgs = append(msgs, protocol.Message{ID: fmt.Sprintf("%s%02d", id, i), ThreadID: id, Role: role, Status: "complete", Text: text, CreatedAt: time.Now().Add(time.Duration(i-60) * time.Minute)})
		}
		b.chats[id] = msgs
	}
	p := &placeChat{T: t, st: st, open: ui.NewSignal("t")}
	p.tt = ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		ui.DynamicOn(p.open.Get, func(id string) { thread.ChatView(st, id) })
	}, 700, 800)
	t.Cleanup(p.tt.Close)
	p.settle()
	return p
}

func (p *placeChat) settle() {
	for range 60 {
		p.tt.Advance(16 * time.Millisecond)
	}
}

func (p *placeChat) y(text string) float32 {
	p.Helper()
	r, ok := p.tt.Find(text)
	if !ok {
		p.Fatalf("%q doesn't show; texts=%q", text, p.tt.Texts())
	}
	return r.Y
}

func (p *placeChat) shows(text string) bool {
	r, ok := p.tt.Find(text)
	return ok && r.Y >= 0 && r.Y < 800
}

func (p *placeChat) scroll(dy float32) {
	p.tt.Scroll(ui.Point{X: 350, Y: 300}, 0, dy)
	p.settle()
}

func (p *placeChat) switchTo(id string) {
	p.open.Set(id)
	p.settle()
}

func (p *placeChat) message(id string, role protocol.MessageRole, text string) {
	p.st.Dispatch(func() {
		msgs := p.st.ActiveMessages["t"]
		m := protocol.Message{ID: id, ThreadID: "t", Role: role, Status: "streaming", Text: text, CreatedAt: time.Now()}
		if n := len(msgs); n > 0 && msgs[n-1].ID == id {
			msgs = msgs[:n-1]
		}
		p.st.ActiveMessages["t"] = append(append([]protocol.Message(nil), msgs...), m)
		p.st.TouchThreadMessages("t")
		p.st.Touch(state.DomainMessages, state.DomainData)
	})
}

func (p *placeChat) send(text string) {
	p.st.PostMessage(protocol.MessageSendParams{ThreadID: "t", Text: text}, nil, false, true)
	p.settle()
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 1.5 }

func TestSentMessageStaysAtTheTopWhileItsReplyGrows(t *testing.T) {
	p := newPlaceChat(t)
	p.send("Do this please")
	top := p.y("Do this please")
	if top > 200 {
		t.Fatalf("the message is at %v", top)
	}
	words := "Working on it."
	for i := range 6 {
		p.message("r", protocol.RoleAssistant, words)
		p.tt.Frame()
		if y := p.y("Do this please"); !near(y, top) {
			t.Fatalf("in the frame of part %d the message is at %v, was at %v", i, y, top)
		}
		p.settle()
		if y := p.y("Do this please"); !near(y, top) {
			t.Fatalf("after part %d the message is at %v, was at %v", i, y, top)
		}
		words += "\n\nA line."
	}
	if _, ok := p.tt.Find("Scroll to latest"); ok {
		t.Error("the way to the end shows at the end")
	}
	// Longer than the view, its end shows.
	p.message("r", protocol.RoleAssistant, words+strings.Repeat("\n\nA line.", 60)+"\n\nThe very end.")
	p.settle()
	if !p.shows("The very end.") {
		t.Error("the end of a long reply doesn't show")
	}
	// Someone who scrolls up stays there.
	p.scroll(-300)
	var at []string
	for _, s := range p.tt.Texts() {
		if p.shows(s) {
			at = append(at, s)
		}
	}
	p.message("r", protocol.RoleAssistant, words+strings.Repeat("\n\nA line.", 90)+"\n\nThe very end.")
	p.settle()
	if p.shows("The very end.") {
		t.Errorf("the reply pulled the view down from %q", at)
	}
}

func TestScrolledUpBesideAShortReplyStays(t *testing.T) {
	p := newPlaceChat(t)
	p.send("Do this please")
	p.message("r", protocol.RoleAssistant, "One.\n\nTwo.\n\nThree.")
	p.settle()
	p.scroll(-120)
	y := p.y("Do this please")
	for _, text := range []string{"One.\n\nTwo.\n\nThree.\n\nFour.", "One.", "One." + strings.Repeat("\n\nMore.", 80)} {
		p.message("r", protocol.RoleAssistant, text)
		p.settle()
		if got := p.y("Do this please"); !near(got, y) {
			t.Errorf("with a reply of %d the message is at %v, was at %v", len(text), got, y)
		}
	}
}

// Someone who had scrolled up only a little is still where they read as the reply grows,
// also after another chat.
func TestChatOpensWhereItWasReadBesideAGrowingReply(t *testing.T) {
	p := newPlaceChat(t)
	p.send("Do this please")
	p.message("r", protocol.RoleAssistant, "One."+strings.Repeat("\n\nSome more.", 40))
	p.settle()
	p.scroll(-120) // less than a quarter of the view
	first, _ := p.tt.Find("Some more.")
	p.message("r", protocol.RoleAssistant, "One."+strings.Repeat("\n\nSome more.", 40)+strings.Repeat("\n\nEven more.", 60))
	p.settle()
	if now, _ := p.tt.Find("Some more."); !near(now.Y, first.Y) {
		t.Fatalf("the reply moved what is read from %v to %v", first.Y, now.Y)
	}
	p.switchTo("u")
	p.switchTo("t")
	if now, _ := p.tt.Find("Some more."); !near(now.Y, first.Y) {
		t.Errorf("the chat opens with it at %v, it was at %v", now.Y, first.Y)
	}
}

func TestChatOpensWhereItWasRead(t *testing.T) {
	p := newPlaceChat(t)
	if !p.shows("Question 28 of t") {
		t.Fatal("a chat opens somewhere else than at its end")
	}
	p.scroll(-1500)
	var text string
	for i := 28; i >= 0; i -= 2 {
		if s := fmt.Sprintf("Question %d of t", i); p.shows(s) {
			text = s
			break
		}
	}
	y := p.y(text)
	p.switchTo("u")
	if !p.shows("Question 28 of u") {
		t.Error("another chat doesn't open at its end")
	}
	// Meanwhile a reply came, and older messages above.
	p.message("new", protocol.RoleAssistant, "Something new")
	old := protocol.Message{ID: "old", ThreadID: "t", Role: protocol.RoleUser, Status: "complete", Text: "Long ago", CreatedAt: time.Now().Add(-5 * time.Hour)}
	p.st.ActiveMessages["t"] = append([]protocol.Message{old}, p.st.ActiveMessages["t"]...)
	p.switchTo("t")
	if got := p.y(text); !near(got, y) {
		t.Errorf("%q is at %v, was at %v", text, got, y)
	}
	if _, ok := p.tt.Find("Scroll to latest"); !ok {
		t.Fatal("no way to the end")
	}
	if err := p.tt.Click("Scroll to latest"); err != nil {
		t.Fatal(err)
	}
	p.settle()
	p.switchTo("u")
	p.switchTo("t")
	if !p.shows("Something new") {
		t.Error("a chat left at its end doesn't open there")
	}
}

func TestResizeKeepsThePlace(t *testing.T) {
	p := newPlaceChat(t)
	p.send("Do this please")
	p.message("r", protocol.RoleAssistant, "One.")
	p.settle()
	top := p.y("Do this please")
	for _, size := range [][2]float32{{700, 500}, {450, 500}, {900, 900}, {700, 800}} {
		p.tt.Resize(size[0], size[1])
		p.settle()
		if y := p.y("Do this please"); y < 50 || y > top+1 {
			t.Errorf("at %v the message is at %v, was at %v", size, y, top)
		}
	}
	p.scroll(-1500)
	part := func() (string, float32) {
		row := p.st.ChatPlaceOf("t")[0]
		return row.Key, row.Y / row.Height
	}
	key, at := part()
	if at > -0.1 {
		t.Fatalf("no row goes over the top of the view: %q at %v", key, at)
	}
	for _, w := range []float32{420, 900, 700} {
		p.tt.Resize(w, 800)
		p.settle()
		if k, y := part(); k != key || math.Abs(float64(y-at)) > 0.03 {
			t.Errorf("%v wide, the view starts at %v of %q, was at %v of %q", w, y, k, at, key)
		}
	}
}

func TestStepsOfAReplyLeaveTheSentMessage(t *testing.T) {
	p := newPlaceChat(t)
	p.send("Do this please")
	top := p.y("Do this please")
	p.message("r", protocol.RoleAssistant, "Working on it.")
	p.st.Dispatch(func() {
		for i := range 3 {
			p.st.ActiveTurnItems["t"] = append(p.st.ActiveTurnItems["t"], protocol.TurnItem{ID: fmt.Sprint("i", i), ThreadID: "t", MessageID: "r", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: fmt.Sprint("go test ", i), InputSummary: "go test", CreatedAt: time.Now()})
		}
		p.st.TouchThreadMessages("t")
		p.st.Touch(state.DomainMessages, state.DomainData)
	})
	p.settle()
	if y := p.y("Do this please"); !near(y, top) {
		t.Errorf("with steps the message is at %v, was at %v", y, top)
	}
	var group string
	for _, s := range p.tt.Texts() {
		if strings.HasPrefix(s, "Ran 3 commands") && p.y(s) > top && p.y(s) < 500 {
			group = s
		}
	}
	if group == "" {
		t.Fatalf("no group of steps; texts=%q", p.tt.Texts())
	}
	for _, when := range []string{"open", "closed"} {
		if err := p.tt.Click(group); err != nil {
			t.Fatal(err)
		}
		for range 30 {
			p.tt.Advance(16 * time.Millisecond)
			if y := p.y("Do this please"); !near(y, top) {
				t.Fatalf("with the group %s the message is at %v, was at %v", when, y, top)
			}
		}
	}
}

func TestNotificationAndLinkInAnOpenChat(t *testing.T) {
	p := newPlaceChat(t)
	p.scroll(-1500)
	if p.st.ChatPlaceOf("t") == nil {
		t.Fatal("the place isn't kept")
	}
	p.st.ShowNewest("t") // as a click on a notification does
	p.settle()
	if !p.shows("Question 28 of t") || p.st.ChatPlaceOf("t") != nil {
		t.Error("the open chat doesn't go to its newest message")
	}
	p.st.JumpToMessage("t", "t04")
	p.settle()
	if !p.shows("Question 4 of t") {
		t.Fatal("the link doesn't lead to its message")
	}
	p.switchTo("u")
	p.switchTo("t")
	if !p.shows("Question 28 of t") {
		t.Error("a chat that only a link scrolled doesn't open at its newest message")
	}
}

// Two panes may show one chat. The one that was scrolled last says where it is.
func TestPaneAtTheEndLeavesThePlaceOfAnother(t *testing.T) {
	for _, first := range []bool{true, false} {
		p := newPlaceChat(t)
		tt := ui.NewTester(func() {
			theme.ApplyTheme(false, style.Color{})
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				for range 2 {
					ui.Column().Style(style.Grow(1), style.Basis(0), style.Height(style.Fill)).Children(func() { thread.ChatView(p.st, "t") })
				}
			})
		}, 1200, 800)
		t.Cleanup(tt.Close)
		settle := func() {
			for range 60 {
				tt.Advance(16 * time.Millisecond)
			}
		}
		settle()
		x := float32(300)
		if !first {
			x = 900
		}
		tt.Scroll(ui.Point{X: x, Y: 300}, 0, -1500)
		settle()
		p.message("new", protocol.RoleAssistant, "Something new")
		settle()
		if p.st.ChatPlaceOf("t") == nil {
			t.Errorf("the first pane scrolled %v: the other one dropped its place", first)
		}
	}
}
