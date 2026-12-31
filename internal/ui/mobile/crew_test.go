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
			a.wantRows("working", "busy helper deep")
			a.tap("Done crew, 1")
			a.wantRows("done", "done gone helper deep")
			if name := rowNamed(t, a.tt, "gone"); !a.tt.HasExactText("Archived") || !strings.HasSuffix(name, ", Archived") {
				t.Errorf("the archived one doesn't say so: %q; texts=%q", name, a.tt.Texts())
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

			// It asks again when the hub's threads change, but not when one is edited.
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

// The first roster may fail to come, and the machine may be away for a while.
func TestCrewPageReadsAgainWhenTheMachineIsBack(t *testing.T) {
	a, be := openCrewPhone(t, 390)
	sub := crewThread("unlisted", protocol.ThreadStatusIdle, 1)
	sub.Kind = protocol.ThreadKindSubagent
	be.crew = []protocol.Thread{sub}
	a.st.CaptainRosters = nil
	a.st.Captains[0].CaptainMeta.CrewIDs = []string{"unlisted"}
	a.st.Threads = nil
	a.st.Connection = state.ConnReconnecting
	a.st.Touch(state.DomainThreads, state.DomainConnection)
	a.settle()
	a.tap("Crew of Release Captain")
	if !a.tt.HasText("They show when the machine is back.") {
		t.Errorf("texts=%q", a.tt.Texts())
	}
	if n := crewCalls(be, protocol.MethodThreadChildren) + crewCalls(be, protocol.MethodThreadList) + crewCalls(be, protocol.MethodCaptainCrewList); n != 0 {
		t.Errorf("%d calls while offline", n)
	}

	a.st.Connection = state.ConnConnected
	a.st.Touch(state.DomainConnection)
	for range 5 {
		time.Sleep(4 * time.Millisecond)
		a.settle()
	}
	a.wantRows("back", "unlisted helper deep") // Nobody works, so it opens on the idle one.
	a.tap("Working crew, 0")
	a.wantRows("working", "helper deep")
	a.tap("Idle crew, 1")
	a.wantRows("idle", "unlisted helper deep")
	for _, method := range []string{protocol.MethodThreadChildren, protocol.MethodThreadList, protocol.MethodCaptainCrewList} {
		if n := crewCalls(be, method); n != 1 {
			t.Errorf("%d calls of %s once back", n, method)
		}
	}
	a.tap("Done crew, 0")
	a.wantRows("archived", "gone helper deep")

	// Its last crew leaves, and another subagent starts.
	be.mu.Lock()
	be.crew, be.children = nil, append(be.children, protocol.Thread{ID: "late", Title: "late", ParentThreadID: "cap-1", Kind: protocol.ThreadKindSubagent, HostID: "local"})
	be.mu.Unlock()
	a.st.Captains[0].CaptainMeta.CrewIDs = nil
	a.st.ThreadsSeq++
	a.st.Touch(state.DomainThreads)
	for range 5 {
		time.Sleep(4 * time.Millisecond)
		a.settle()
	}
	a.tap("Idle crew, 0")
	a.wantRows("left", "helper deep late")
	a.st.RemoveThread("late")
	a.settle()
	a.wantRows("deleted", "helper deep")

	// The hub's lists have neither of them, but their chats have titles.
	a.tap(rowNamed(t, a.tt, "helper"))
	if a.sh.ActiveThreadID != "helper" || !a.tt.HasExactText("helper") {
		t.Errorf("chat %q; texts=%q", a.sh.ActiveThreadID, a.tt.Texts())
	}
}

// A thread that only the archived crew has was brought back elsewhere.
func TestArchivedCrewBroughtBack(t *testing.T) {
	a, _ := openCrewPhone(t, 390)
	a.tap("Crew of Release Captain")
	if a.st.ThreadListed("gone") {
		t.Error("the hub doesn't keep sending an archived thread")
	}
	back, _ := a.st.KnownThread("gone")
	now := *back
	now.Archived = false
	a.tap("Done crew, 1")
	a.st.NoteArchived(now)
	a.settle()
	a.wantRows("brought back", "done helper deep")
	if th, ok := a.st.KnownThread("gone"); !ok || th.Archived || len(a.st.ArchivedCrewOf("cap-1").List) != 0 {
		t.Errorf("%+v, archived crew %v", th, a.st.ArchivedCrewOf("cap-1").List)
	}
}

// One that was brought back elsewhere may be in no list that the hub sends, as
// they are capped, and the Captain's crew are the same as before.
func TestArchivedCrewBroughtBackUnlisted(t *testing.T) {
	a, be := openCrewPhone(t, 390)
	a.tap("Crew of Release Captain")
	a.tap("Done crew, 1")
	be.mu.Lock()
	for i := range be.archivedCrew {
		be.archivedCrew[i].Archived = false
	}
	be.mu.Unlock()
	a.st.ThreadsSeq++
	a.st.Touch(state.DomainThreads)
	for range 5 {
		time.Sleep(4 * time.Millisecond)
		a.settle()
	}
	a.wantRows("brought back", "done helper deep")
}

func TestCaptainRowKeepsWhatMatters(t *testing.T) {
	a, _ := openCrewPhone(t, 320)
	a.set("calm", func(t *protocol.Thread) { t.NeedsAttention = true })
	if !a.tt.HasText("Crew needs you · 1 working") {
		t.Errorf("texts=%q", a.tt.Texts())
	}
	a.st.CaptainRosters["cap-2"] = nil
	a.st.Captains[1].CaptainMeta.CrewIDs = nil
	a.set("theirs", func(t *protocol.Thread) { t.Archived = true })
	a.tap("Crew of Docs Captain") // its archived crew are still there
}
