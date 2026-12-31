package mobile

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type agentsTab struct {
	t  *testing.T
	st *state.AppState
	sh *Shell
	tt *ui.Tester
}

func openAgentsTab(t *testing.T, width float32, threads ...protocol.Thread) *agentsTab {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads = threads
	st.Captains[0].CaptainMeta.CrewIDs = nil
	sh := NewShell()
	sh.ActiveTab = TabAgents
	a := &agentsTab{t: t, st: st, sh: sh, tt: ui.NewTester(func() { RootView(st, sh) }, width, 4000)}
	t.Cleanup(a.tt.Close)
	a.settle()
	return a
}

func (a *agentsTab) settle() { advanceFrames(a.tt, 400*time.Millisecond) }

func crewThread(id string, status protocol.ThreadStatus, minutes int) protocol.Thread {
	return protocol.Thread{ID: id, Title: id, CaptainID: "cap-1", HostID: "local", Status: status, UpdatedAt: time.Now().Add(-time.Duration(minutes) * time.Minute)}
}

func (a *agentsTab) set(id string, change func(*protocol.Thread)) {
	a.t.Helper()
	i := slices.IndexFunc(a.st.Threads, func(t protocol.Thread) bool { return t.ID == id })
	change(&a.st.Threads[i])
	a.st.Touch(state.DomainThreads)
	a.settle()
}

// rows returns the titles of the rows shown, top to bottom.
func (a *agentsTab) rows() []string {
	var rows []ui.AccessInfo
	for _, r := range a.tt.AccessAll() {
		if r.Role == ui.RoleButton && strings.Contains(r.Name, ", Remote hub") {
			rows = append(rows, r)
		}
	}
	slices.SortStableFunc(rows, func(x, y ui.AccessInfo) int { return int(x.Bounds.Y - y.Bounds.Y) })
	var out []string
	for _, r := range rows {
		title, _, _ := strings.Cut(r.Name, ",")
		out = append(out, title)
	}
	return out
}

func (a *agentsTab) wantRows(when, want string) {
	a.t.Helper()
	if got := strings.Join(a.rows(), " "); got != want {
		a.t.Errorf("%s: rows %q, want %q", when, got, want)
	}
}

func TestAgentsTabGroupsCrew(t *testing.T) {
	const idle, working = protocol.ThreadStatusIdle, protocol.ThreadStatusWorking
	done := crewThread("done", idle, 1)
	done.Disposition = protocol.DispositionSettled
	alone := crewThread("alone", working, 3)
	alone.CaptainID = ""
	quiet := crewThread("quiet", idle, 3)
	quiet.CaptainID = ""
	gone := crewThread("gone", working, 1)
	gone.Archived = true
	a := openAgentsTab(t, 393, crewThread("i-old", idle, 50), crewThread("w-old", working, 40), done, crewThread("i-new", idle, 5), crewThread("w-new", working, 2), crewThread("needs", protocol.ThreadStatusWaiting, 90), alone, quiet, gone)

	// Crew of the kind subagent or known only from a roster count too, but only
	// once. A subagent that crew started has a section of its own.
	sub := crewThread("sub", working, 60)
	sub.Kind = protocol.ThreadKindSubagent
	review, rested := sub, sub
	review.ID, review.Title, review.ParentThreadID = "review", "review", "far"
	rested.ID, rested.Title, rested.ParentThreadID, rested.Status = "rested", "rested", "far", idle
	far, stale := crewThread("far", working, 70), crewThread("gone", working, 1)
	a.st.Subagents = []protocol.Thread{sub, review, rested}
	a.st.CaptainRosters = map[string][]protocol.Thread{"cap-1": {far, sub, review, stale, crewThread("w-new", idle, 2)}}
	a.st.UpsertThread(a.st.Captains[0])                 // now in both lists
	for _, tab := range []int{TabMore, TabAgents} { // the order starts anew
		a.sh.ActiveTab = tab
		a.sh.touch()
		a.settle()
	}

	const above = "alone Release Captain "
	const below = " review"
	a.wantRows("opened", above+"needs w-new w-old sub far"+below)
	// The Captain's row, the headings, the filter and the badge agree.
	if got := tabBadgeCount(a.st, TabAgents); got != "5" || !a.tt.HasText("Crew needs you · 4 working") || !a.tt.HasExactText("2 · 1 working") {
		t.Errorf("badge %q; texts=%q", got, a.tt.Texts())
	}
	if !a.tt.HasExactText("8") || a.tt.HasText("All crew") {
		t.Errorf("the heading counts all, whom the filter no longer offers; texts=%q", a.tt.Texts())
	}
	for _, f := range []struct{ tab, want string }{
		{"Idle crew, 3", "needs i-new i-old"},
		{"Done crew, 1", "needs done"},
		{"Working crew, 4", "needs w-new w-old sub far"},
	} {
		tapByLabel(t, a.tt, f.tab)
		a.settle()
		a.wantRows(f.tab, above+f.want+below)
	}

	// The filter lasts while a thread is open and on other tabs.
	tapByLabel(t, a.tt, "Done crew, 1")
	a.settle()
	a.sh.openThread(a.st, "far")
	a.settle()
	if _, ok := a.tt.AccessByRole(ui.RoleButton, "Stop run"); !ok || !a.tt.HasExactText("far") {
		t.Errorf("the chat of crew known only from a roster lacks its title or Stop; texts=%q", a.tt.Texts())
	}
	a.sh.ActiveThreadID = ""
	a.sh.touch()
	a.settle()
	a.wantRows("back", above+"needs done"+below)

	a.set("needs", func(t *protocol.Thread) { t.Status = idle })
	a.set("done", func(t *protocol.Thread) { t.Disposition = "" })
	a.wantRows("none", "alone Release Captain"+below)
	if !a.tt.HasText("No done crew.") {
		t.Errorf("an empty group does not say so; texts=%q", a.tt.Texts())
	}
}

func TestAgentsTabPagesCrew(t *testing.T) {
	var crew []protocol.Thread
	for i := range 40 {
		crew = append(crew, crewThread(fmt.Sprintf("c%02d", i), protocol.ThreadStatusIdle, i))
	}
	a := openAgentsTab(t, 320, crew...)
	count := func(want int) {
		t.Helper()
		if got := len(a.rows()) - 1; got != want { // but for the Captain
			t.Errorf("%d rows, want %d", got, want)
		}
	}
	count(8) // Nobody works, so it opens on the idle ones.
	tapByLabel(t, a.tt, "Working crew, 0")
	a.settle()
	count(0)
	if !a.tt.HasText("No working crew.") {
		t.Errorf("nobody works, and the list doesn't say so; texts=%q", a.tt.Texts())
	}
	tapByLabel(t, a.tt, "Idle crew, 40")
	a.settle()
	count(8)

	// All that need the user show, on any page.
	for i := 28; i < 40; i++ {
		a.st.Threads[i].NeedsAttention = true
	}
	a.st.Touch(state.DomainThreads)
	a.settle()
	count(12)
	for i := 28; i < 40; i++ {
		if !slices.Contains(a.rows(), fmt.Sprintf("c%02d", i)) {
			t.Errorf("c%02d needs the user but does not show", i)
		}
		a.st.Threads[i].NeedsAttention = false
	}
	a.st.Touch(state.DomainThreads)
	a.settle()

	tapByLabel(t, a.tt, "Show more (32 left)")
	a.settle()
	count(28)
	tapByLabel(t, a.tt, "Show more (12 left)")
	a.settle()
	count(40)
	tapByLabel(t, a.tt, "Show less")
	a.settle()
	count(8)
}

func TestAgentsTabUpdatesOnlyWhatChanged(t *testing.T) {
	var crew []protocol.Thread
	for i := range 100 {
		crew = append(crew, crewThread(fmt.Sprintf("c%03d", i), protocol.ThreadStatusWorking, i))
	}
	a := openAgentsTab(t, 393, crew...)
	// ids returns the element of each tab and row by its name.
	ids := func() map[string]uint64 {
		out := map[string]uint64{}
		for _, e := range a.tt.AccessAll() {
			if name, _, _ := strings.Cut(e.Name, ","); e.Role == ui.RoleTab || e.Role == ui.RoleButton {
				out[name] = e.ID
			}
		}
		return out
	}
	before := ids()
	for _, i := range []int{1, 50} { // one shown, one not
		a.st.Threads[i].UpdatedAt = time.Now()
		a.st.Touch(state.DomainThreads)
		a.tt.Frame()
	}
	a.st.Hosts = append(a.st.Hosts, protocol.Host{ID: "other", Name: "other", Kind: protocol.HostKindMachine})
	a.st.Touch(state.DomainData)
	a.settle()
	if after := ids(); !maps.Equal(before, after) {
		t.Errorf("updates that show nowhere rebuilt parts of the tab: %v, then %v", before, after)
	}
	a.set("c001", func(t *protocol.Thread) { t.Title = "renamed" })
	after := ids()
	delete(before, "c001")
	delete(after, "renamed")
	if !maps.Equal(before, after) {
		t.Errorf("one row's title rebuilt others: %v, then %v", before, after)
	}

	// A row that changes group moves, and the others stay as they are.
	a.set("c005", func(t *protocol.Thread) { t.NeedsAttention = true })
	after = ids()
	if !a.tt.HasText("Crew needs you") {
		t.Error("the Captain's row doesn't say that its crew needs the user")
	}
	for _, name := range []string{"c000", "c002", "c007"} {
		if before[name] != after[name] {
			t.Errorf("%s was rebuilt when another row moved", name)
		}
	}
	a.wantRows("needs you", "Release Captain c005 c000 renamed c002 c003 c004 c006 c007")
	if !a.tt.HasExactText("renamed") {
		t.Error("a shown row no longer updates")
	}
}

// Counts of three digits still fit the smallest phone, with 44-point targets.
func TestAgentsTabFitsASmallPhone(t *testing.T) {
	var crew []protocol.Thread
	for i := range 480 {
		th := crewThread(fmt.Sprintf("c%03d", i), protocol.ThreadStatusIdle, i)
		if i%3 == 0 {
			th.Status = protocol.ThreadStatusWorking
		} else if i%3 == 1 {
			th.Disposition = protocol.DispositionSettled
		}
		crew = append(crew, th)
	}
	a := openAgentsTab(t, 320, crew...)
	tapByLabel(t, a.tt, "Show more (152 left)")
	a.settle()

	var end float32
	words := map[string]float32{}
	for _, name := range []string{"Working crew, 160", "Idle crew, 160", "Done crew, 160"} {
		tab, ok := a.tt.AccessByRole(ui.RoleTab, name)
		if !ok {
			t.Fatalf("no tab %q", name)
		}
		if tab.Bounds.W < HitMin || tab.Bounds.H < HitMin || tab.Bounds.X < end-0.5 || tab.Bounds.X+tab.Bounds.W > 320-ScreenMargin+0.5 {
			t.Errorf("%s at %+v, after %v", name, tab.Bounds, end)
		}
		end = tab.Bounds.X + tab.Bounds.W
		word, _, _ := strings.Cut(name, " ")
		text, ok := a.tt.Find(word)
		if !ok || text.X < tab.Bounds.X || text.X+text.W > end {
			t.Errorf("%q at %+v leaves its tab %+v", word, text, tab.Bounds)
		}
		words[word] = text.W
	}
	for _, name := range []string{"Show more (132 left)", "Show less"} {
		b, ok := a.tt.AccessByRole(ui.RoleButton, name)
		if !ok || b.Bounds.H < HitMin || b.Bounds.W < HitMin || b.Bounds.X+b.Bounds.W > 320-ScreenMargin+0.5 {
			t.Errorf("%s: %+v", name, b.Bounds)
		}
	}

	// None is cut short: given room, they are as wide.
	a.tt.Resize(700, 4000)
	a.settle()
	for word, w := range words {
		if text, _ := a.tt.Find(word); text.W > w+0.5 {
			t.Errorf("%q is cut to %v of %v", word, w, text.W)
		}
	}
}

func TestAgentsTabTellsWhyCrewFailed(t *testing.T) {
	failed := crewThread("failed", protocol.ThreadStatusError, 5)
	failed.LastError = "codex initialize: the agent quit with exit status 1: database is locked"
	a := openAgentsTab(t, 393, failed)
	if want := "Error · database is locked"; !a.tt.HasText(want) {
		t.Errorf("the row lacks %q; texts=%q", want, a.tt.Texts())
	}
}

// Each state has words, and no row says that a thread is a subagent or runs.
func TestAgentsTabSaysWhatCrewDo(t *testing.T) {
	const idle, working = protocol.ThreadStatusIdle, protocol.ThreadStatusWorking
	ago := func(d time.Duration) *time.Time { at := time.Now().Add(-d); return &at }
	of := func(id string, status protocol.ThreadStatus, change func(*protocol.Thread)) protocol.Thread {
		th := crewThread(id, status, 1)
		th.ModelID = "gpt-5-codex"
		change(&th)
		return th
	}
	a := openAgentsTab(t, 390,
		of("step", working, func(t *protocol.Thread) {
			t.Todos = []protocol.TodoItem{{Title: "Read", Status: "completed"}, {Title: "Fix the counts", Status: "in_progress"}}
		}),
		of("long", working, func(t *protocol.Thread) { t.LastRunStartedAt = ago(12*time.Minute + time.Second) }),
		of("back", protocol.ThreadStatusBackground, func(*protocol.Thread) {}),
		of("mail", idle, func(t *protocol.Thread) {
			t.LastRunStatus, t.WaitingMessage = protocol.RunStatusCompleted, protocol.MessageComing
		}),
		of("asks", protocol.ThreadStatusWaiting, func(t *protocol.Thread) { t.AttentionReason = "Which color?" }),
		of("fine", idle, func(t *protocol.Thread) {
			t.LastRunStatus, t.LastTurnEndedAt = protocol.RunStatusCompleted, ago(2*time.Hour+time.Minute)
		}),
		of("held", idle, func(t *protocol.Thread) {
			t.LastRunStatus, t.WaitingMessage = protocol.RunStatusCompleted, protocol.MessageHeld
		}),
		of("boss", idle, func(t *protocol.Thread) { t.LastRunStatus, t.AsksCaptain = protocol.RunStatusCompleted, true }),
		of("stop", idle, func(t *protocol.Thread) {
			t.LastRunStatus, t.LastTurnEndedAt = protocol.RunStatusAborted, ago(3*time.Hour+time.Minute)
		}),
		of("oops", protocol.ThreadStatusError, func(t *protocol.Thread) { t.LastError = "database is locked" }),
		of("new", idle, func(*protocol.Thread) {}))
	want := func(rows map[string]string) {
		t.Helper()
		for title, line := range rows {
			if name := rowNamed(t, a.tt, title); !strings.HasPrefix(name, title+", "+line+", ") {
				t.Errorf("row %q, want %q", name, line)
			}
		}
	}
	want(map[string]string{
		"step": "Working, Fix the counts", "long": "Working for 12m", "back": "In background, Waiting for background work",
		"mail": "Working, Has a new message", "asks": "Needs you · Which color?",
	})
	tapByLabel(t, a.tt, "Done crew, 1")
	a.settle()
	want(map[string]string{"fine": "Done, Finished 2h ago", "asks": "Needs you · Which color?"})
	tapByLabel(t, a.tt, "Idle crew, 6")
	a.settle()
	want(map[string]string{
		"held": "Idle, Has a message that wasn't sent", "boss": "Idle, Waiting for its Captain", "stop": "Idle, Stopped 3h ago",
		"oops": "Error · database is locked", "new": "Idle, Not started",
	})
	a.st.Captains[0].Status = idle // The word for a Captain at work stays.
	a.st.Touch(state.DomainThreads)
	a.settle()
	for _, text := range a.tt.Texts() {
		if strings.Contains(text, "Subagent") || strings.Contains(text, "Running") || strings.Contains(strings.ToLower(text), "codex") {
			t.Errorf("a row says %q", text)
		}
	}

	// A new message has it work again.
	a.st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaRunStart, ThreadID: "fine", RunStart: &protocol.RunStartDelta{RunID: "r2"}}})
	a.settle()
	tapByLabel(t, a.tt, "Working crew, 5")
	a.settle()
	want(map[string]string{"fine": "Working"})
	a.st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: "fine", RunEnd: &protocol.RunEndDelta{RunID: "r2", Status: protocol.RunStatusCompleted}}})
	a.settle()
	tapByLabel(t, a.tt, "Done crew, 1")
	a.settle()
	want(map[string]string{"fine": "Done, Finished just now"})
}
