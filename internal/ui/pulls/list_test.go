package pulls

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestChecksInWords(t *testing.T) {
	check := func(conclusion string) protocol.PullCheck { return protocol.PullCheck{Conclusion: conclusion} }
	for _, c := range []struct {
		checks []string
		tone   theme.Tone
		icon   string
		label  string
	}{
		{nil, theme.ToneNeutral, "", ""},
		{[]string{""}, theme.ToneWarning, "clock", "0/1"},
		{[]string{"success", "pending"}, theme.ToneWarning, "clock", "1/2"},
		{[]string{"success", "skipped", "neutral"}, theme.ToneSuccess, "checkmark", "3/3"},
		{[]string{"FAILURE", "", "cancelled"}, theme.ToneDanger, "xmark", "2 failed"},
	} {
		var checks []protocol.PullCheck
		for _, w := range c.checks {
			checks = append(checks, check(w))
		}
		got := SummarizeChecks(checks)
		if got.Icon != c.icon || got.Label != c.label || c.label != "" && got.Tone != c.tone {
			t.Errorf("%q: %+v", c.checks, got)
		}
	}
	skipTone, skipIcon := CheckTone(check("skipped"))
	waitTone, waitIcon := CheckTone(check("pending"))
	if skipTone == waitTone || skipIcon == waitIcon {
		t.Errorf("a skipped check looks like a pending one: %v %s", skipTone, skipIcon)
	}
}

type slowPullsHub struct {
	state.BaseBackend
	asked  chan string
	answer chan struct{}
}

func (h *slowPullsHub) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	h.asked <- p.ProjectID
	<-h.answer
	return protocol.PRListResult{}, nil
}

// An answer makes the page look for lists that are missing, while other
// projects of the batch still wait their turn. Nothing else asks for those.
func TestWaitingProjectsAreNotAskedForTwice(t *testing.T) {
	hub := &slowPullsHub{asked: make(chan string, 100), answer: make(chan struct{})}
	defer close(hub.answer)
	st := state.NewAppState(hub)
	st.AttachWindow(&mygo.Window{}) // calls run in the background
	for i := range 7 {
		st.Projects = append(st.Projects, protocol.Project{ID: fmt.Sprint("p", i), RootPath: "/r"})
	}
	LoadMissing(st, time.Now())
	first := map[string]bool{}
	for range 3 { // at once
		select {
		case id := <-hub.asked:
			first[id] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("only asked for %v", first)
		}
	}
	LoadMissing(st, time.Now())
	select {
	case id := <-hub.asked:
		t.Fatalf("%s was asked for beside the batch it waits in", id)
	case <-time.After(100 * time.Millisecond):
	}
}
