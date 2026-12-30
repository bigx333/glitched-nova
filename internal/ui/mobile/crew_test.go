package mobile

import (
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

func crewCalls(be *mockMobileBackend, method string) (n int) {
	be.mu.Lock()
	defer be.mu.Unlock()
	for _, c := range be.rpcCalls {
		if c.Method == method {
			n++
		}
	}
	return n
}

// openCrewOf shows the Agents tab of a phone with two Captains. cap-1 has crew
// working, done and archived, and a subagent of its own; cap-2 has one crew.
func openCrewPhone(t *testing.T, width float32) (*agentsTab, *mockMobileBackend) {
	t.Helper()
	const idle, working = protocol.ThreadStatusIdle, protocol.ThreadStatusWorking
	done := crewThread("done", idle, 3)
	done.Disposition = protocol.DispositionSettled
	theirs := crewThread("theirs", working, 1)
	theirs.CaptainID = "cap-2"
	gone := crewThread("gone", idle, 9)
	gone.Archived, gone.Kind = true, protocol.ThreadKindSubagent
	below := func(id, parent string, kind protocol.ThreadKind) protocol.Thread {
		return protocol.Thread{ID: id, Title: id, ParentThreadID: parent, Kind: kind, HostID: "local", Status: idle}
	}
	be := &mockMobileBackend{archivedCrew: []protocol.Thread{gone, crewThread("busy", working, 1)}, children: []protocol.Thread{below("helper", "cap-1", protocol.ThreadKindSubagent)}}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads = []protocol.Thread{crewThread("busy", working, 1), crewThread("calm", idle, 2), done, theirs, below("side", "busy", protocol.ThreadKindSideThread)}
	st.Subagents = []protocol.Thread{below("deep", "helper", protocol.ThreadKindSubagent)}
	st.Captains[0].CaptainMeta.CrewIDs = []string{"busy", "calm", "done"}
	st.Captains = append(st.Captains, protocol.Thread{ID: "cap-2", Title: "Docs Captain", Kind: protocol.ThreadKindCaptain, HostID: "local", CaptainMeta: &protocol.CaptainMeta{CrewIDs: []string{"theirs"}}})
	st.CaptainRosters = map[string][]protocol.Thread{"cap-1": slices.Clone(st.Threads[:3]), "cap-2": {theirs}}
	sh := NewShell()
	sh.ActiveTab = TabAgents
	a := &agentsTab{t: t, st: st, sh: sh, tt: ui.NewTester(func() { RootView(st, sh) }, width, 1600)}
	t.Cleanup(a.tt.Close)
	a.settle()
	return a, be
}

func (a *agentsTab) tap(label string) {
	a.t.Helper()
	tapByLabel(a.t, a.tt, label)
	for range 5 { // The hub answers from another goroutine.
		time.Sleep(4 * time.Millisecond)
		a.settle()
	}
}

func TestCrewOfOneCaptain(t *testing.T) {
	for _, width := range []float32{320, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			a, be := openCrewPhone(t, width)
			if !a.tt.HasText("3 crew · 1 working") {
				t.Errorf("the Captain's row doesn't count who works; texts=%q", a.tt.Texts())
			}
			a.tap("Crew of Release Captain")
			a.wantRows("all", "busy calm done helper deep")
			a.tap("Done crew, 2")
			a.wantRows("done", "done gone helper deep")
			if !a.tt.HasExactText("Archived") {
				t.Errorf("the archived one doesn't say so; texts=%q", a.tt.Texts())
			}
			for _, r := range a.tt.AccessAll() {
				if r.Role == ui.RoleButton && (r.Bounds.X < 0 || r.Bounds.X+r.Bounds.W > width+0.5 || r.Bounds.H < HitMin) {
					t.Errorf("%q at %+v", r.Name, r.Bounds)
				}
			}

			// Its chat has a title, and the way back leads to the same list.
			a.tap(rowNamed(t, a.tt, "gone"))
			if a.sh.ActiveThreadID != "gone" || !a.tt.HasExactText("gone") {
				t.Errorf("chat %q; texts=%q", a.sh.ActiveThreadID, a.tt.Texts())
			}
			a.tap("Back")
			a.wantRows("back", "done gone helper deep")

			// Crew only become archived by leaving, so nothing else asks again.
			lists := crewCalls(be, protocol.MethodThreadList)
			a.set("busy", func(t *protocol.Thread) { t.Title = "busier" })
			if n := crewCalls(be, protocol.MethodThreadList); n != lists {
				t.Errorf("asked for archived crew %d times more", n-lists)
			}
		})
	}
}

func rowNamed(t *testing.T, tt *ui.Tester, title string) string {
	t.Helper()
	for _, r := range tt.AccessAll() {
		if r.Role == ui.RoleButton && strings.HasPrefix(r.Name, title+", ") {
			return r.Name
		}
	}
	t.Fatalf("no row %q", title)
	return ""
}

// A thread that is no Captain has the tree alone, which its menu opens.
func TestSubagentsOfAThread(t *testing.T) {
	a, be := openCrewPhone(t, 390)
	be.children = nil
	a.sh.openThread(a.st, "busy")
	a.settle()
	a.tap("Thread menu")
	a.tap("Subagents & tasks")
	a.wantRows("tree", "side")
	if a.tt.HasExactText("Crew") || !a.tt.HasText("Side thread") {
		t.Errorf("texts=%q", a.tt.Texts())
	}

	be.mu.Lock()
	be.children = []protocol.Thread{{ID: "new", Title: "new", ParentThreadID: "busy", Kind: protocol.ThreadKindSubagent, HostID: "local"}}
	be.mu.Unlock()
	a.st.ThreadsSeq++
	a.st.Touch(state.DomainThreads)
	for range 5 {
		time.Sleep(4 * time.Millisecond)
		a.settle()
	}
	a.wantRows("a new one", "new side")
}

func TestCrewPageTellsWhatFailed(t *testing.T) {
	a, be := openCrewPhone(t, 390)
	be.crewErr = errors.New("the machine is away")
	a.tap("Crew of Release Captain")
	for _, want := range []string{"Couldn't load archived crew: the machine is away", "Couldn't load all of them: the machine is away"} {
		if !a.tt.HasText(want) {
			t.Errorf("missing %q; texts=%q", want, a.tt.Texts())
		}
	}
	calls := crewCalls(be, protocol.MethodThreadChildren)
	a.settle()
	if n := crewCalls(be, protocol.MethodThreadChildren); n != calls {
		t.Errorf("a failed call was repeated %d times", n-calls)
	}
}
