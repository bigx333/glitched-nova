package mobile

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/threads"
)

// mobileGalleryEnv names the output directory. The gallery test skips without it.
const mobileGalleryEnv = "NOVA_MOBILE_UI_GALLERY"

// Phone size in points: iPhone 15 / 16, with its status bar and home
// indicator insets.
const (
	galWidth  = 390
	galHeight = 844
	galScale  = 3
)

type galFixture int

const (
	galFull       galFixture = iota // galSeed: every bucket, chat, agent, and machine
	galEmpty                        // a paired hub with no threads, captains, or machines
	galOnboarding                   // no hub paired yet
)

// mobileGallery is one mounted phone: the real RootView over a fixture
// AppState and Shell, inside a headless tester.
type mobileGallery struct {
	t    *testing.T
	st   *state.AppState
	sh   *Shell
	be   *mockMobileBackend
	hubs *mockMobileHubs
	tt   *ui.Tester
}

type mobileScene struct {
	name    string
	fixture galFixture
	setup   func(g *mobileGallery) // runs after the first frame
	view    func()                 // replaces RootView, for a scene that is not a screen
}

func openTab(tab int) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.ActiveTab = tab }
}

func openMachines(g *mobileGallery) { g.sh.OpenMachines() }

func openSettings(slug string, y float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.openPage(settingsPage(slug), "")
		g.settle()
		g.sh.scroll.ScrollTo(0, y)
	}
}

func openProjects(slug string, item bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		id := fillProjects(g.st, perHub(g.sh, pages.NewPages))
		if !item {
			id = ""
		}
		g.sh.openPage(settingsPage(slug), id)
	}
}

func openMachineItem(id string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		fillMachines(g.st)
		g.sh.openPage(machinesPage, id)
	}
}

func openFilledSettings(slug string, y float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		fillSettings(g.st)
		openSettings(slug, y)(g)
	}
}

// needsYouScene adds a Captain with a question to the waiting threads, and
// opens the Needs you list.
func needsYouScene(open bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.st.Captains[1].Status = protocol.ThreadStatusWaiting
		g.st.ActiveRequests["cap-gal-docs"] = []protocol.RuntimeRequest{{
			ID: "rq-gal-cap", ThreadID: "cap-gal-docs", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
			Title: "Publish the new docs site today?", Questions: []protocol.ClarifyQuestion{{ID: "q", Prompt: "Publish?", Options: []protocol.ClarifyOption{{ID: "y", Label: "Publish"}}}},
		}}
		g.sh.NeedsYouSheetOpen = open
	}
}

func searchScene(width float32, query string, keyboard bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, 844)
		g.settle()
		g.tap("Search")
		g.settle()
		g.tt.Type(query)
		if keyboard {
			g.tt.SetInsets(47, 0, 336, 0)
		}
	}
}

func inboxBucket(bucket string) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.ActivityBucket = bucket; g.sh.Sync() }
}

func scrollInbox(g *mobileGallery) { g.sh.InboxScroll.ScrollTo(0, 330) }

// groupsScene shows threads with branches, changes, folders and automations.
func groupsScene(width float32, by state.ThreadGrouping, then func(*mobileGallery)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.st.Folders = []protocol.Folder{{ID: "fld", Name: "Release"}, {ID: "none", Name: "Empty"}}
		g.st.Sidebar.ThreadGrouping = by
		for i := range g.st.Threads {
			th := &g.st.Threads[i]
			th.Branch = []string{"feat/phone-lists-like-the-sidebar", "main", ""}[i%3]
			th.DiffStat = &protocol.DiffStat{Additions: []int{1284, 7, 0}[i%3], Deletions: []int{312, 0, 0}[i%3]}
			th.Pinned = i%4 == 1
			if i%3 == 0 {
				th.FolderID = "fld"
			}
			if i%5 == 4 {
				th.Kind = protocol.ThreadKindAutomation
			}
		}
		g.st.Touch(state.DomainThreads, state.DomainSidebar)
		g.tt.Resize(width, galHeight)
		g.settle()
		if then != nil {
			then(g)
			g.settle()
		}
	}
}

// subagentsScene has subagents under two threads of the Inbox.
func subagentsScene(width float32, open bool) func(*mobileGallery) {
	return groupsScene(width, state.GroupFlat, func(g *mobileGallery) {
		first := newInboxView(g.st, g.sh, g.tt.Now()).items[1].id
		second := newInboxView(g.st, g.sh, g.tt.Now()).items[2].id
		sub := func(id, parent, title string, status protocol.SubagentStatus, ts protocol.ThreadStatus) {
			g.st.UpsertThread(protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, ParentThreadID: parent, Title: title, Status: ts, HostID: g.st.Threads[0].HostID,
				CreatedAt: g.tt.Now().Add(time.Duration(len(g.st.Subagents)) * time.Second), Subagent: &protocol.SubagentSummary{Path: id, Status: status, Placement: protocol.SubagentPlacementFresh}})
		}
		sub("1", first, "Read how the desktop's sidebar nests its rows, and list what differs", protocol.SubagentStatusWorking, protocol.ThreadStatusWorking)
		sub("1.1", "1", "Measure the rows", protocol.SubagentStatusDone, protocol.ThreadStatusIdle)
		sub("1.1.1", "1.1", "Compare the two palettes in dark", protocol.SubagentStatusFailed, protocol.ThreadStatusError)
		sub("2", first, "Pick a color", protocol.SubagentStatusWaiting, protocol.ThreadStatusWaiting)
		sub("3", second, "Look for more", protocol.SubagentStatusDone, protocol.ThreadStatusIdle)
		if open {
			perHub(g.sh, newGroupsUI).subagents[first] = true
		}
		g.st.Touch(state.DomainThreads)
		g.sh.touch()
	})
}

// orderScene has the sheet that orders the settled threads, with a finger that
// drags one if asked to.
func orderScene(width float32, drag string) func(*mobileGallery) {
	return groupsScene(width, state.GroupFlat, func(g *mobileGallery) {
		for _, th := range g.st.Threads {
			if at, ok := groupToOrder(g.st, th); ok && at.bucket == bucketSettled {
				o := perHub(g.sh, newOrderUI)
				o.group.Set(at)
				o.open.Set(true)
				g.settle()
				if drag != "" {
					r, _ := g.tt.Find(at.rows(g.st)[0].title)
					p := ui.Point{X: r.X + 20, Y: r.Y + r.H/2}
					g.tt.FingerDown(p)
					advanceFrames(g.tt, 700*time.Millisecond)
					g.tt.FingerMove(ui.Point{X: p.X, Y: p.Y + 60})
					g.tt.FingerMove(ui.Point{X: p.X, Y: p.Y + 80})
				}
				return
			}
		}
	})
}

func inboxSearch(q string) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.SearchQuery = q }
}

// openChat pushes a thread's chat screen and scrolls it to the latest message.
func archivedScene(width float32) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, galHeight)
		g.st.UpdateThreadCopies(galChat, func(th *protocol.Thread) { th.Archived = true })
		openChat(galChat)(g)
	}
}

// openedScene is a Captain's chat with its instructions and a summary open.
func openedScene(w, h float32) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(w, h)
		at := time.Now().Add(-time.Hour)
		g.st.ActiveMessages[galChat] = []protocol.Message{
			{ID: "boot", ThreadID: galChat, Role: protocol.RoleUser, Status: "complete", CreatedAt: at, Text: state.CaptainBootstrapPrefix + " for project `nova` on branch `main`.\n\nFollow your built-in Captain orchestration instructions:\n1. Briefly inspect the workspace and project layout.\n2. Check your Captain Drive documents (`NOTES.md`, `AGENTS.md`, `CREW.md`) and initialize them if needed.\n3. Introduce yourself concisely."},
			{ID: "sum", ThreadID: galChat, Role: protocol.RoleSystem, Status: "complete", CreatedAt: at.Add(time.Minute), Text: "## Done so far\n\n- Merged **#12** and acme/nova#13\n- Changed `cmd/main.go`\n\n| Check | Result |\n| --- | --- |\n| Tests | pass |\n\n```sh\ngo test ./...\n```"},
		}
		g.sh.ensureMaps()
		g.sh.ExpandedItems["captain-bootstrap-boot"], g.sh.ExpandedItems["summary-sum"] = true, true
		openChat(galChat)(g)
	}
}

// largerText makes the phone's text scale times larger for the test. The app
// doesn't follow the system's text size yet.
func largerText(t *testing.T, scale float32) {
	usual := typeScale
	t.Cleanup(func() { typeScale = usual })
	for i := range typeScale {
		typeScale[i].Size *= scale
	}
}

// statusScene opens a chat on a Boat machine in the state vm, with changes in
// its folder.
func statusScene(width float32, id, vm string, scale float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, galHeight)
		if scale != 1 {
			largerText(g.t, scale)
		}
		h, _ := g.st.HostByID("host-gal-boat")
		boat := *h
		boat.Sandbox = &protocol.HostSandboxMeta{SandboxID: "sb-gal-1", ProviderID: protocol.SandboxProviderBoat, SandboxState: vm}
		g.st.UpsertHost(boat)
		g.st.UpdateThreadCopies(id, func(th *protocol.Thread) {
			th.HostID, th.Branch, th.WorktreeMode, th.WorktreePath = boat.ID, "main", "checkout", "/work/nova"
			th.Effort, th.DiffStat = protocol.EffortMedium, &protocol.DiffStat{Additions: 128, Deletions: 14}
		})
		openChat(id)(g)
	}
}

// modelScene shows the models of a provider among many, some of which can't be
// used.
func modelScene(width, scale float32, family string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, galHeight)
		if scale != 1 {
			largerText(g.t, scale)
		}
		if family != "claude" {
			g.st.SetProviders(manyProviders())
		}
		withSheet(galChat, func(s *Shell) { s.ModelSheetOpen = true })(g)
		g.sh.Sync()
		g.settle()
		g.sh.modelFamily.Set(family)
	}
}

// manyProviders are more than fit in the sheet, one with more models than fit,
// one that isn't signed in and one that isn't there.
func manyProviders() []protocol.ProviderInfo {
	open := protocol.ProviderInfo{ID: "opencode", Name: "OpenCode", Available: true, Authenticated: true}
	for i := range 24 {
		open.Models = append(open.Models, protocol.ModelInfo{ID: fmt.Sprint("m", i), ProviderID: "opencode", Name: fmt.Sprintf("Model %d with a longer name", i), Enabled: true, SupportsEffort: true})
	}
	return append(galProviders()[:2],
		protocol.ProviderInfo{ID: "antigravity", Name: "Antigravity", Available: true},
		open,
		protocol.ProviderInfo{ID: "grok", Name: "Grok", Error: "grok: executable file not found in $PATH"},
		protocol.ProviderInfo{ID: "cursor", Name: "Cursor", Available: true, Authenticated: true},
		protocol.ProviderInfo{ID: "copilot", Name: "Copilot", Available: true, Error: "Not logged in"},
		protocol.ProviderInfo{ID: "kimi", Name: "Kimi", Available: true, Authenticated: true},
		protocol.ProviderInfo{ID: "qwen", Name: "Qwen", Available: true, Authenticated: true})
}

func openChat(id string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.openThread(g.st, id)
		g.settle()
		g.sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
	}
}

// galTodos is a list of eight items of which done are finished; one of the
// eight is canceled.
func galTodos(done int) []protocol.TodoItem {
	titles := []string{
		"Read the review queue code", "List open pull requests per project",
		"Group them by who has to act next, so that a pull request waiting for its author does not hide one that waits for a reviewer",
		"Add keyboard navigation", "Write the tests", "Render the screens in light and dark", "Open the pull request",
	}
	var out []protocol.TodoItem
	for i, title := range titles {
		status := "pending"
		if i < done {
			status = "completed"
		} else if i == done {
			status = "in_progress"
		}
		out = append(out, protocol.TodoItem{ID: fmt.Sprint(i), Title: title, Status: status})
	}
	return append(out, protocol.TodoItem{ID: "c", Title: "Port the old queue", Status: "canceled"})
}

func galNoTodos(g *mobileGallery) { g.showTodos(galWorking, nil, false) }

func galTodoScene(id string, done int, open bool) func(*mobileGallery) {
	return func(g *mobileGallery) { g.showTodos(id, galTodos(done), open) }
}

// showTodos opens the chat of thread id with todos, and the whole list if open.
func (g *mobileGallery) showTodos(id string, todos []protocol.TodoItem, open bool) {
	g.st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Todos = todos })
	openChat(id)(g)
	g.settle()
	g.sh.TodoSheetOpen = open
}

// messageKindsScene is a chat of every kind of message, scrolled to y.
func messageKindsScene(y float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		addKinds(g.st, g.tt.Now(), messageKinds()...)
		messagesLoaded(g.st, g.sh, kindsThread)
		openChat(kindsThread)(g)
		g.settle()
		g.sh.ChatScroll.ScrollTo(0, y)
	}
}

// chatAt opens the long markdown chat and scrolls the first text that starts
// with prefix to just under the header.
func chatAt(prefix string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.openThread(g.st, galChat)
		g.settle()
		g.sh.ChatScroll.ScrollTo(0, 0)
		g.scrollTo(g.sh.ChatScroll, prefix)
	}
}

// withSheet opens a thread chat, then raises a sheet over it.
func galOffers(g *mobileGallery, draft string, w, h, keyboard float32) {
	g.be.files = []string{"internal/ui/mobile/composer.go", "internal/ui/thread/composer.go", "README.md"}
	g.st.Skills = []protocol.Skill{{ID: "s1", Name: "Release notes", Description: "Write the notes of a release from its commits", Enabled: true}}
	openChat(galChat)(g)
	g.tt.Resize(w, h)
	top := float32(47)
	if w < 375 {
		top = 20 // The small phones have no notch.
	}
	g.tt.SetInsets(top, 0, keyboard, 0)
	g.settle()
	link := g.st.Threads[len(g.st.Threads)-1]
	g.sh.linkThread(g.st, galChat, "", link.ID)
	g.sh.setDraftText(draft)
}

func withSheet(id string, open func(*Shell)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		openChat(id)(g)
		g.settle()
		open(g.sh)
	}
}

// galContents opens the contents of a long chat, of which not all is loaded.
func galContents(width, height float32, role thread.ContentsRole, earlier ...func(*earlierMessages)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		at := time.Now().Add(-5 * time.Hour)
		var msgs []protocol.Message
		for i, ask := range []string{
			"Find out why the sync stops after an hour",
			"The logs are in the same folder as last time. Look at the ones from Tuesday first, then compare them with those of the machine that works, and tell me what differs",
			"Yes, do that",
			"Add a test for it",
			"https://example.com/a/very/long/address/without/any/space/in/it/that/does/not/fit/on/a/line",
			"Now the same for the other one",
			"Ship it",
		} {
			msgs = append(msgs,
				protocol.Message{ID: fmt.Sprint("ask-", i), ThreadID: galChat, Role: protocol.RoleUser, Status: "complete", Text: ask, CreatedAt: at.Add(time.Duration(i) * time.Minute)},
				protocol.Message{ID: fmt.Sprint("reply-", i), ThreadID: galChat, RunID: fmt.Sprint(i), Role: protocol.RoleAssistant, Status: "complete", Text: "Done with this part. " + strings.Repeat("The rest follows from what the logs say. ", i+1), CreatedAt: at.Add(time.Duration(i)*time.Minute + time.Second)})
		}
		g.st.ActiveMessages[galChat] = msgs
		g.st.NoteEarlierMessages(galChat)
		g.tt.Resize(width, height)
		openChat(galChat)(g)
		g.settle()
		for _, change := range earlier {
			change(&g.sh.chatView.earlier)
		}
		g.sh.openContents(g.st, g.sh.chatView)
		g.sh.contents.role.Set(role)
	}
}

func projectSheet(mode int) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.startNewThread(g.st)
		g.settle()
		g.sh.ProjectSheetMode = mode
		g.sh.ProjectSheetOpen = true
		if mode == 3 {
			g.sh.CloneURLInput = "github.com/acme/nova-api"
		}
	}
}

// swipeRow drags the row titled title by dx points: negative reveals the
// trailing actions (Snooze, Archive), positive the leading one (Settle).
func swipeRow(title string, dx float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.settle()
		r, ok := g.tt.Find(title)
		if !ok {
			g.t.Fatalf("no row %q; texts=%q", title, g.tt.Texts())
		}
		x, y := float32(galWidth)/2, r.Y+r.H/2
		g.tt.FingerDown(ui.Point{X: x, Y: y})
		g.tt.Frame()
		for i := 1; i <= 10; i++ {
			g.tt.FingerMove(ui.Point{X: x + dx*float32(i)/10, Y: y})
			g.tt.Advance(16 * time.Millisecond)
		}
		g.tt.FingerUp(ui.Point{X: x + dx, Y: y})
		g.tt.Frame()
	}
}

func pendingLaunch(failed bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		now := time.Now()
		id := g.st.NextPendingLaunchID()
		g.st.StartPendingLaunch(&state.PendingLaunch{
			ID:            id,
			Kind:          protocol.ThreadKindCaptain,
			Title:         "Cloud Captain",
			HostID:        "cloud:boat",
			HostLabel:     "Cloud · boat.dev",
			ProjectID:     "proj-nova",
			ProjectName:   "glitched-nova",
			Branch:        "main",
			ProviderID:    "claude",
			ModelID:       "claude-opus-4-6",
			InitialPrompt: "Audit deployment health across the fleet",
			StartedAt:     now.Add(-14 * time.Second),
			Steps: []state.LaunchStep{
				{Key: "sandbox", Label: "Setting up boat.dev sandbox", Detail: "Booting VM", Status: state.LaunchStepDone, StartedAt: now.Add(-14 * time.Second)},
				{Key: "clone", Label: "Cloning glitched-nova", Detail: "main · 412 MB", Status: state.LaunchStepRunning, StartedAt: now.Add(-6 * time.Second)},
				{Key: "create_thread", Label: "Starting Captain", Status: state.LaunchStepPending},
			},
			RetryFn: func() {},
		})
		if failed {
			g.st.FailPendingLaunch(id, "boat sandbox healthz unreachable")
		}
		g.sh.openThread(g.st, id)
	}
}

// deleteQuestionScene asks on a chat what goes with its thread.
func deleteQuestionScene(w, h float32, ask protocol.SandboxDeletePreview) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(w, h)
		openChat(galChat)(g)
		g.settle()
		g.st.ConfirmSandboxDeletes("this thread", []protocol.SandboxDeletePreview{ask}, func(protocol.ThreadDeleteParams) {})
	}
}

// deleteWorkScene asks on a chat about the work that goes with its subagents.
func deleteWorkScene(w, h float32) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(w, h)
		openChat(galChat)(g)
		g.settle()
		g.st.ConfirmWorkLoss("this thread", askWork, protocol.ThreadDeleteParams{}, func(protocol.ThreadDeleteParams) {})
	}
}

// usageScene opens the Agents tab with the usage of n accounts, and their
// details if open.
func usageScene(width float32, n int, open bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		list := usageOnAll()[:n]
		g.st.Backend = &usageHub{mockMobileBackend: g.be, list: list}
		g.st.Hosts = append(g.st.Hosts, usageHosts...)
		g.st.RateLimits = nil
		g.st.SetRateLimits(list)
		g.sh.ActiveTab = TabAgents
		g.tt.Resize(width, galHeight)
		g.settle()
		if open {
			g.tap("Usage limits")
		}
	}
}

// usagePooledScene shows two accounts of the hub's pool, one without usage.
func usagePooledScene(open bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		list := pooledUsage()
		g.st.Backend = &usageHub{mockMobileBackend: g.be, list: list}
		g.st.RateLimits = nil
		g.st.SetRateLimits(list)
		g.sh.ActiveTab = TabAgents
		g.settle()
		if open {
			g.tap("Usage limits")
		}
	}
}

// issuesScene opens the Issues tab with issues.
func issuesScene(issues []protocol.Issue, then func(*mobileGallery)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		now := time.Now()
		g.st.Backend = &phoneIssueHub{mockMobileBackend: g.be, issues: issues, comments: map[string][]protocol.IssueComment{"i0": {
			{ID: "c1", Author: "Release Captain", Body: "I can reproduce it with 300 threads. The list is measured **twice** per frame.", CreatedAt: now.Add(-3 * time.Hour)},
			{ID: "c2", Author: "local", Body: "Please fix it before the next build.\n\n- Keep the scroll position\n- Check the light theme", CreatedAt: now.Add(-4 * time.Minute)},
		}}}
		g.st.SetIssues(issues)
		g.st.IssueStates = phoneIssueStates()
		if slices.ContainsFunc(issues, func(iss protocol.Issue) bool { return len(iss.LabelIDs) > 0 }) {
			g.st.IssueLabels = phoneIssueLabels()
		}
		g.sh.ActiveTab = TabIssues
		g.sh.Sync()
		g.settle()
		if then != nil {
			then(g)
		}
	}
}

// automationsScene opens the Automations page, or one of them.
func automationsScene(id string, then func(*mobileGallery)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		now := g.tt.Now()
		g.st.Backend = &automationHub{mockMobileBackend: g.be, runs: []protocol.AutomationRun{
			{ID: "r3", ThreadID: galChat, Trigger: "manual", Status: protocol.AutomationRunRunning, StartedAt: now.Add(-3 * time.Minute)},
			{ID: "r2", ThreadID: galChat, Trigger: "schedule", Status: protocol.AutomationRunSucceeded, StartedAt: now.Add(-26 * time.Hour)},
			{ID: "r1", Trigger: "schedule", Status: protocol.AutomationRunFailed, Error: "The model claude-sonnet-4-5 is not available: sign in to Claude Code on the hub again.", StartedAt: now.Add(-50 * time.Hour)},
		}}
		g.st.Automations = phoneAutomations(now)
		for i, t := range state.AutomationTemplates[:2] {
			g.st.Automations[i].Name, g.st.Automations[i].Description, g.st.Automations[i].Prompt = t.Name, t.Description, t.Prompt
			g.st.Automations[i].ProjectID = "proj-nova"
		}
		g.sh.openPage(automationsPage, id)
		g.settle()
		if then != nil {
			then(g)
		}
	}
}

// pullScenes are the Pull requests page and one pull request.
func pullScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth, 430} {
		scene := func(name, open string, then func(*mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("pulls-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				now := g.tt.Now()
				hub := &phonePullHub{mockMobileBackend: g.be, pulls: phonePulls(now, "acme/glitched-nova"), comments: phonePullComments(now), files: phonePullFiles()}
				hub.pulls[0].LinkedThreadID = galChat
				g.st.Backend, g.st.Pulls = hub, hub.pulls
				for i := range g.st.Projects {
					g.st.Projects[i].Repos = []protocol.ProjectRepo{{RepoFullName: "acme/glitched-nova", LocalPath: "/srv/nova"}}
				}
				g.tt.Resize(w, galHeight)
				g.sh.openPage(pullsPage, open)
				g.settle()
				if then != nil {
					then(g)
				}
			}})
		}
		const first = "acme/glitched-nova#41"
		scroll := func(y float32) func(*mobileGallery) {
			return func(g *mobileGallery) { g.sh.scroll.ScrollTo(0, y); g.settle(); g.sh.scroll.ScrollTo(0, y) }
		}
		scene("list", "", nil)
		scene("artifacts", first, func(g *mobileGallery) {
			g.st.Backend = &pullFilesHub{phonePullHub: g.st.Backend.(*phonePullHub)}
			g.sh.openPage(pullsPage, "")
			g.settle()
			g.sh.openPage(pullsPage, first)
			g.settle()
			g.sh.scroll.ScrollTo(0, 1000)
			g.settle()
			g.sh.scroll.ScrollTo(0, 1000)
		})
		linked := func(closed bool) func(*mobileGallery) {
			return func(g *mobileGallery) {
				g.st.Pulls[1].LinkedThreadID, g.st.Pulls[3].LinkedThreadID = galChat, galChat
				g.st.Issues, g.st.IssueStates = phoneIssues(), phoneIssueStates()
				g.st.Issues[0].LinkedThreadIDs = []string{galChat}
				g.sh.openPage(linkedPage, galChat)
				g.settle()
				if closed {
					g.tap("Show 1 merged/closed")
				}
			}
		}
		scene("linked", "", linked(false))
		scene("linked-closed", "", linked(true))
		scene("linked-lacking", "", func(g *mobileGallery) {
			g.st.Pulls, g.st.IssueStates, g.st.Issues = nil, nil, nil
			g.st.IssuesFailed(errors.New("the database is locked"))
			g.st.Backend.(*phonePullHub).failFor = map[string]error{
				g.st.Projects[0].ID: errors.New(protocol.RepoFolderMissing),
				g.st.Projects[1].ID: errors.New("gh is signed out"),
			}
			for _, p := range g.st.Projects {
				*g.st.ProjectPullsSync(p.ID) = state.ProjectPullsSync{}
			}
			g.sh.openPage(linkedPage, galWorking)
		})
		scene("linked-captain", "", func(g *mobileGallery) {
			g.st.Pulls[1].LinkedThreadID = "far"
			g.st.CaptainRosters = map[string][]protocol.Thread{galCaptain: {{ID: "far", Title: "Fix the relay benchmark"}}}
			g.st.Backend = &crewHub{phonePullHub: g.st.Backend.(*phonePullHub), childrenErr: errNoCrew}
			g.st.SetIssues(nil)
			g.sh.openPage(linkedPage, galCaptain)
		})
		scene("linked-none", "", func(g *mobileGallery) {
			g.st.SetIssues(nil)
			g.sh.openPage(linkedPage, galWorking)
		})
		scene("more", "", func(g *mobileGallery) {
			g.st.Issues, g.st.IssueStates = phoneIssues(), phoneIssueStates()
			g.sh.openTab(TabMore)
		})
		scene("list-all", "", func(g *mobileGallery) { perHub(g.sh, newPullsUI).Filter.Set(pulls.FilterAll) })
		scene("one", first, nil)
		scene("one-checks", first, scroll(700))
		scene("one-end", first, scroll(math.MaxFloat32))
		scene("files", pullPlace(first, pullFiles), nil)
		conflicting := func(g *mobileGallery) {
			g.st.Backend.(*phonePullHub).pulls[0].Mergeable, g.st.Pulls[0].Mergeable = "CONFLICTING", "CONFLICTING"
			g.st.Touch(state.DomainData)
		}
		scene("conflicts-list", "", conflicting)
		scene("conflicts", first, func(g *mobileGallery) { conflicting(g); scroll(1500)(g) })
		scene("new", pullPlace("", pullNew), nil)
		scene("file", pullPlace(first, pullFile+phonePullFiles()[0].Path), nil)
		if w != galWidth {
			continue
		}
		scene("offline", "", func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting })
		scene("empty", "", func(g *mobileGallery) { g.st.Pulls = nil })
		scene("missing", "", func(g *mobileGallery) {
			g.st.Backend.(*phonePullHub).failFor = map[string]error{g.st.Projects[0].ID: errors.New(protocol.RepoFolderMissing)}
			pulls.Refresh(g.st, g.tt.Now())
		})
		scene("problem", "", func(g *mobileGallery) {
			g.st.Pulls = nil
			g.st.Backend.(*phonePullHub).fail = errors.New("gh: could not connect to api.github.com")
			pulls.Refresh(g.st, g.tt.Now())
		})
		scene("new-keyboard", pullPlace("", pullNew), func(g *mobileGallery) { g.tt.SetInsets(47, 0, 336, 0) })
		scene("guide", pullPlace(first, pullGuide), nil)
		scene("chat-keyboard", first, func(g *mobileGallery) {
			perHub(g.sh, newPullsUI).chat.Set(true)
			g.tt.SetInsets(47, 0, 336, 0)
		})
		scene("review", first, func(g *mobileGallery) { perHub(g.sh, newPullsUI).review.Set(true) })
		scene("review-keyboard", first, func(g *mobileGallery) {
			perHub(g.sh, newPullsUI).review.Set(true)
			g.tt.SetInsets(47, 0, 336, 0)
		})
		scene("comment-keyboard", first, func(g *mobileGallery) {
			perHub(g.sh, newPullsUI).Drafts(first).Comment.Set("One more thing")
			g.tt.SetInsets(47, 0, 336, 0)
		})
		scene("merge", first, func(g *mobileGallery) {
			perHub(g.sh, newPullsUI).AskMerge(g.st, first)
		})
	}
	return out
}

// threadsScenes are the Threads page of More.
func threadsScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth, 430} {
		scene := func(name string, then func(g *mobileGallery, m *threadsUI)) {
			out = append(out, mobileScene{name: fmt.Sprintf("threads-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				hub := &phoneThreadHub{mockMobileBackend: g.be, threads: g.st.Threads}
				for i, title := range []string{"Upgrade the Go toolchain and every dependency that waited for it", "Fix the login redirect"} {
					hub.threads = append(hub.threads, protocol.Thread{ID: fmt.Sprint("old", i), Title: title, ProjectID: "proj-nova", Archived: true, UpdatedAt: g.tt.Now().Add(-time.Duration(50+i*90) * time.Hour)})
				}
				g.st.Backend = hub
				g.st.Folders = []protocol.Folder{{ID: "f1", Name: "Release"}, {ID: "f2", Name: "Things for later that nobody has looked at yet"}}
				g.st.Tags = []protocol.Tag{{ID: "g1", Name: "phone"}, {ID: "g2", Name: "waits for the next release", Color: "#e5484d"}, {ID: "g3", Name: "later"}}
				for i := range hub.threads {
					th := &hub.threads[i]
					th.Code = fmt.Sprint("NOVA-", 100+i)
					th.ModelID = cmp.Or(th.ModelID, "claude-opus-5-6")
					if i%2 == 0 {
						th.FolderID, th.Tags = "f1", []string{"g1", "g2", "g3"}[:1+i%3]
					}
				}
				g.st.Threads = slices.Clone(hub.threads[:len(g.st.Threads)])
				g.tt.Resize(w, galHeight)
				g.sh.openPage(threadsPage, "")
				g.settle()
				m := perHub(g.sh, newThreadsUI)
				then(g, m)
			}})
		}
		selected := func(g *mobileGallery, m *threadsUI) {
			m.selecting.Set(true)
			for _, th := range m.Shown(g.st)[:2] {
				m.Selected.Add(th.ID)
			}
			g.settle()
		}
		scene("list", func(*mobileGallery, *threadsUI) {})
		scene("projects", func(_ *mobileGallery, m *threadsUI) { m.Grouping.Set(threads.ByProject) })
		scene("archived", func(_ *mobileGallery, m *threadsUI) { m.ViewTab.Set(threads.ViewArchived) })
		scene("select", selected)
		scene("captains", func(g *mobileGallery, _ *threadsUI) { g.tap("Agents"); g.sh.AgentsScroll.ScrollTo(0, 300) })
		scene("more", func(g *mobileGallery, m *threadsUI) { selected(g, m); g.tap("More for selected") })
		scene("filter", func(g *mobileGallery, m *threadsUI) {
			m.TagFilter.Set("g1")
			m.FolderFilter.Set("f2")
			g.settle()
			g.tap("Filter · 2")
		})
		if w == galWidth {
			scene("empty", func(_ *mobileGallery, m *threadsUI) { m.ViewTab.Set(threads.ViewPinned); m.Search.Set("zebra") })
		}
	}
	return out
}

// captainIssuesScenes are the issues of a Captain, and none.
func captainIssuesScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth} {
		for name, n := range map[string]int{"list": 9, "none": 0} {
			out = append(out, mobileScene{name: fmt.Sprintf("captain-issues-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				g.st.Issues, g.st.IssueStates = galIssues(n), phoneIssueStates()
				for i := range g.st.Issues {
					g.st.Issues[i].CaptainID = galCaptain
				}
				g.tt.Resize(w, galHeight)
				g.sh.openPage(captainIssuesPage, galCaptain)
				g.settle()
			}})
		}
	}
	return out
}

// diffsScenes are what a thread changed.
func diffsScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth, 430} {
		scene := func(name, file string, then func(*mobileGallery, *diffsHub, *diffsUI)) {
			out = append(out, mobileScene{name: fmt.Sprintf("diffs-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				hub := &diffsHub{mockMobileBackend: g.be, files: phoneDiffFiles(), fail: make(map[string]error),
					status: protocol.GitStatus{Unpushed: 2, Modified: []string{"a", "b", "c"}},
					draft:  protocol.PullDraft{Branch: "feat/place", Base: "main", Title: "Keep the place in the list", Body: "- Measure it once\n- Keep the place when a row grows", Local: true, Known: true, Commits: 2, Uncommitted: 3}}
				g.st.Backend = hub
				g.tt.Resize(w, galHeight)
				g.sh.openPage(diffsPage, galChat+file)
				g.settle()
				if then != nil {
					then(g, hub, perHub(g.sh, newDiffsUI))
				}
			}})
		}
		sheet := func(name string, keyboard float32) func(*mobileGallery, *diffsHub, *diffsUI) {
			return func(g *mobileGallery, _ *diffsHub, d *diffsUI) {
				d.sheets[name].Set(true)
				g.tt.SetInsets(47, 0, keyboard, 0)
			}
		}
		scene("list", "", nil)
		scene("file", "?"+phoneDiffFiles()[0].Path, nil)
		queued := func(g *mobileGallery, _ *diffsHub, d *diffsUI) {
			r, name := d.review(galChat), phoneDiffFiles()[0].Path
			for _, text := range []string{"The list should keep its place when the hub changes too, not only when the user comes back.", "Name it."} {
				r.StartAtTop(name)
				r.Draft().Set(text)
				r.Queue()
			}
		}
		scene("queued", "?"+phoneDiffFiles()[0].Path, queued)
		scene("queued-list", "", queued)
		scene("unfinished", "?"+phoneDiffFiles()[0].Path, func(g *mobileGallery, h *diffsHub, d *diffsUI) {
			queued(g, h, d)
			d.review(galChat).StartAtTop(phoneDiffFiles()[0].Path)
			d.review(galChat).Draft().Set("Half a thought")
		})
		scene("comment", "?"+phoneDiffFiles()[0].Path, func(g *mobileGallery, h *diffsHub, d *diffsUI) {
			d.review(galChat).StartAtTop(phoneDiffFiles()[0].Path)
			sheet(diffsNote, 336)(g, h, d)
		})
		scene("commit", "", sheet(diffsCommit, 336))
		scene("pr", "", func(g *mobileGallery, h *diffsHub, d *diffsUI) {
			d.of(galChat).SuggestPR(g.st, g.st.RunAsync, galChat)
			sheet(diffsPR, 336)(g, h, d)
		})
		out = append(out, mobileScene{name: fmt.Sprintf("diffs-card-%.0f", w), setup: func(g *mobileGallery) {
			g.tt.Resize(w, galHeight)
			paths := []string{"/srv/work/README.md", "/srv/work/internal/ui/mobile/a_file_with_a_really_long_name_that_wraps_test.go", "/tmp/notes.txt"}
			for i, paths := range [][]string{paths[:1], paths, append(paths, "c.go", "d.go", "e.go")} {
				addItem(protocol.TurnItem{Kind: protocol.TurnItemFileEdit, Title: "Edit", TouchedPaths: paths, RunID: fmt.Sprint("r", i)})(g.st, g.tt.Now())
				items := g.st.ActiveTurnItems[kindsThread]
				items[len(items)-1].ID = fmt.Sprint("edit-", i)
				addMessage(protocol.Message{ID: fmt.Sprint("m-", i), Role: agent, Text: "These are done.", RunID: fmt.Sprint("r", i)})(g.st, g.tt.Now())
			}
			g.st.UpsertThread(protocol.Thread{ID: kindsThread, Title: "Changed files", ProjectID: "proj-1", WorktreePath: "/srv/work", UpdatedAt: g.tt.Now()})
			messagesLoaded(g.st, g.sh, kindsThread)
			openChat(kindsThread)(g)
		}})
		if w != galWidth {
			continue
		}
		scene("scope", "", sheet(diffsScope, 34))
		scene("failed", "", func(_ *mobileGallery, _ *diffsHub, d *diffsUI) {
			d.of(galChat).ActionErr.Set("Committed 0123456, push failed: remote rejected (protected branch)")
		})
		scene("none", "", func(g *mobileGallery, hub *diffsHub, d *diffsUI) {
			hub.files = nil
			d.of(galChat).Load(g.st, phoneRunCall(g.st), galChat)
		})
	}
	return out
}

func exploreScene(tab int, id string, then func(*mobileGallery)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.st.Backend = &exploreHub{mockMobileBackend: g.be}
		g.st.Skills, g.st.MCPServers, g.st.SkillRegistryResults = phoneSkills(), phoneServers(), phoneRegistry()
		g.st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "sol-loop", Scope: "global", UpdateAvailable: true}}
		openExplore(g.tt, g.sh, tab, id)
		if then != nil {
			then(g)
		}
		g.settle()
	}
}

// memoryScenes are the Memory page and a topic on it.
func memoryScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth, 430} {
		scene := func(name, open string, then func(*mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("memory-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				g.st.MemoryTopics = phoneTopics(g.tt.Now(), g.st.Projects[0].ID)
				g.st.MemoryTopics[0].SourceThreadID = galChat
				g.tt.Resize(w, galHeight)
				g.sh.openPage(memoryPage, open)
				g.settle()
				if then != nil {
					then(g)
				}
			}})
		}
		edit := func(g *mobileGallery) {
			perHub(g.sh, newMemoryUI).Draft(g.st, g.st.MemoryTopics[0]).Title.Set("Go and MyGo coding style, changed")
		}
		scene("list", "", nil)
		scene("list-all", "", func(g *mobileGallery) { perHub(g.sh, newMemoryUI).ShowForgotten.Set(true); edit(g); g.st.Notify() })
		scene("topic", "m1", nil)
		scene("topic-edited", "m1", edit)
		scene("topic-end", "m1", func(g *mobileGallery) {
			g.sh.scroll.ScrollTo(0, math.MaxFloat32)
			g.settle()
			g.sh.scroll.ScrollTo(0, math.MaxFloat32)
		})
		scene("topic-preview", "m1", func(g *mobileGallery) { _ = g.tt.Click("Preview") })
		scene("new", "", func(g *mobileGallery) {
			perHub(g.sh, newMemoryUI).ScopeFilter.Set(string(protocol.MemoryScopeProject))
			_ = g.tt.Click("New topic")
			g.settle()
			g.sh.scroll.ScrollTo(0, math.MaxFloat32)
		})
		if w == galWidth {
			scene("empty", "", func(g *mobileGallery) { g.st.MemoryTopics = nil })
			scene("offline", "", func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting })
		}
	}
	return out
}

// driveScenes are the Drive page, a volume's files and its versions.
func driveScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth, 430} {
		scene := func(name, open string, then func(*mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("drive-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				seedPhoneDrive(g.st, g.tt.Now())
				g.st.Backend = &phoneDriveHub{mockMobileBackend: &mockMobileBackend{}, now: g.tt.Now()}
				g.sh.LastThreadID = galChat
				g.tt.Resize(w, galHeight)
				g.sh.openPage(drivePage, open)
				g.settle()
				if then != nil {
					then(g)
				}
			}})
		}
		scene("volumes", "", nil)
		scene("files", "one", nil)
		scene("folder", "one/notes", nil)
		scene("file", "one//plan.md", nil)
		scene("file-edited", "one//plan.md", func(g *mobileGallery) {
			f := perHub(g.sh, newDriveUI).fileAt(parseDriveAt("one//plan.md"))
			f.raw.Set(true)
			f.code.Buffer.Set("# Plan\n\nAsk before a **release**, and say what isn't finished by then.\n")
		})
		scene("gone", "one//plan.md", func(g *mobileGallery) {
			perHub(g.sh, newDriveUI).fileAt(parseDriveAt("one//plan.md")).code.Buffer.Set("# Plan\n\nMine.\n")
			g.st.Backend.(*phoneDriveHub).gone = []string{"plan.md"}
			g.st.DriveVolumes[0].CurrentVersion++
			g.st.Notify()
			g.settle()
			g.sh.openPage(drivePage, "one")
		})
		scene("file-go", "one//notes/tools/main.go", nil)
		scene("new-file", "one/notes", func(g *mobileGallery) { _ = g.tt.Click("New file") })
		scene("history", "one", func(g *mobileGallery) { perHub(g.sh, newDriveUI).history.Set(true) })
		scene("new", "", func(g *mobileGallery) { _ = g.tt.Click("New volume") })
		if w == galWidth {
			scene("none", "", func(g *mobileGallery) { perHub(g.sh, newDriveUI).ScopeFilter.Set(protocol.DriveScopeThread) })
			scene("empty", "two", nil)
			scene("problem", "bad", nil)
			scene("file-problem", "one//tool.bin", nil)
		}
	}
	return out
}

func openGalIssue(g *mobileGallery) {
	g.sh.issues.open.Set("i0")
	g.settle()
}

// openCrew shows the crew page of a thread, with threads of every kind on it.
func openCrew(width float32, threadID, tap string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, 844)
		now := time.Now()
		sub := func(id, title, parent string, kind protocol.ThreadKind, status protocol.ThreadStatus) protocol.Thread {
			return protocol.Thread{ID: id, Title: title, ParentThreadID: parent, Kind: kind, Status: status, ProviderID: "codex", ModelID: "gpt-5-codex", HostID: "local", ProjectID: "proj-nova", UpdatedAt: now}
		}
		gone := sub("th-gal-gone", "Compare the two signing services", galCaptain, protocol.ThreadKindSubagent, protocol.ThreadStatusIdle)
		gone.CaptainID, gone.Archived = galCaptain, true
		g.be.archivedCrew = []protocol.Thread{gone}
		for _, root := range []string{galCaptain, galWorking} {
			g.st.UpsertThread(sub("sub1"+root, "Review the change to the release script", root, protocol.ThreadKindSubagent, protocol.ThreadStatusWorking))
			g.st.UpsertThread(sub("sub2"+root, "Run the slow tests", "sub1"+root, protocol.ThreadKindSubagent, protocol.ThreadStatusIdle))
			g.st.UpsertThread(sub("sub3"+root, "Read the logs of the last three runs on the small machine", "sub2"+root, protocol.ThreadKindSubagent, protocol.ThreadStatusWaiting))
			g.st.UpsertThread(sub("side"+root, "Why is the build slow?", root, protocol.ThreadKindSideThread, protocol.ThreadStatusIdle))
		}
		g.st.CaptainRosters = map[string][]protocol.Thread{galCaptain: slices.DeleteFunc(slices.Clone(g.st.Threads), func(t protocol.Thread) bool { return t.CaptainID != galCaptain }), "cap-gal-docs": {}}
		g.sh.openPage(crewPage, threadID)
		g.settle()
		if tap != "" {
			g.tap(tap)
		}
	}
}

// agentsCrew shows the crew on the Agents tab: some twenty of them in every
// state, of whom a few work and one needs the user, or nobody.
func agentsCrew(width float32, atWork bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.tt.Resize(width, 1800) // all of it
		seedAgentsCrew(g.st, atWork)
		g.sh.ActiveTab = TabAgents
		g.settle()
	}
}

func seedAgentsCrew(st *state.AppState, atWork bool) {
	st.Threads = slices.DeleteFunc(st.Threads, func(t protocol.Thread) bool { return t.CaptainID != "" })
	st.Subagents, st.CaptainRosters = nil, nil
	st.Sandboxes = galSandboxes()
	titles := []string{"Make the Agents screen trustworthy", "Sync project folders with the hub", "Phone: message box keeps the draft", "Check the installer on a clean Mac", "Text that nobody can reach", "Ask before the release", "Fix the flaky scroll test"}
	for i := range 20 {
		at := time.Now().Add(-time.Duration(i*i*7+3) * time.Minute)
		th := protocol.Thread{ID: fmt.Sprint("crew", i), Title: titles[i%len(titles)], CaptainID: galCaptain, ProviderID: "codex", ModelID: "gpt-5-codex", HostID: "local", Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusCompleted, LastTurnEndedAt: &at, LastMessageAt: &at, LastRunStartedAt: &at, UpdatedAt: at}
		if i%3 != 2 {
			th.HostID = "host-gal-boat"
		}
		switch {
		case i == 5 && atWork:
			th.Status, th.NeedsAttention, th.AttentionReason = protocol.ThreadStatusWaiting, true, "Publish the release now, or wait for the Mac build?"
		case i < 4 && atWork:
			th.Status = protocol.ThreadStatusWorking
			if i < 2 {
				th.Todos = []protocol.TodoItem{{Title: []string{"Update the tests whose labels changed", "Run the suite"}[i], Status: "in_progress"}}
			}
		case i == 7:
			th.Status, th.LastError, th.LastRunStatus = protocol.ThreadStatusError, "codex initialize: the agent quit with exit status 1: database is locked", protocol.RunStatusFailed
		case i == 8:
			th.LastRunStatus = protocol.RunStatusAborted
		case i == 9:
			th.AsksCaptain = true
		}
		st.Threads = append(st.Threads, th)
	}
	if atWork {
		st.Subagents = []protocol.Thread{{ID: "review", Title: "Review the hub part", Kind: protocol.ThreadKindSubagent, CaptainID: galCaptain, ParentThreadID: "crew0", ProviderID: "codex", HostID: "host-gal-boat", Status: protocol.ThreadStatusWorking}}
	}
	st.Touch(state.DomainThreads, state.DomainData)
}

func galIssues(n int) []protocol.Issue {
	titles := []string{"The thread list stutters while a Captain's crew is running on many machines at once", "Paste an image into the composer", "Say why a sandbox could not start", "Rename a project"}
	states := []string{"doing", "todo", "todo", "done"}
	projects := []string{"proj-nova", "", "proj-nova", "proj-site"}
	out := make([]protocol.Issue, 0, n)
	for i := range n {
		k := i % len(titles)
		out = append(out, protocol.Issue{
			ID: fmt.Sprint("i", i), Code: fmt.Sprint("CAP-", 93-i), Title: titles[k], StateID: states[k], ProjectID: projects[k],
			Priority: protocol.IssuePriority((i + 1) % 5), Assignee: "Release Captain",
			Description:     "Scrolling the inbox drops frames while the crew works.\n\n1. Start a Captain with **six** crew threads\n2. Scroll the inbox\n\nExpected: it stays smooth. `renderThreadRow` runs for every row.",
			LinkedThreadIDs: []string{galChat}, LinkedPRURLs: []string{"https://github.com/acme/glitched-nova/pull/244"},
		})
	}
	if n > 0 {
		out[0].GitHub = &protocol.IssueGitHub{Number: 12, URL: "https://github.com/acme/glitched-nova/issues/12", Author: "octocat", Problem: "The description is too long for GitHub, which allows 65,536 characters."}
	}
	return out
}

// galLabeled are issues with labels, once and twice.
func galLabeled(n int) []protocol.Issue {
	out := galIssues(n)
	for i := range out {
		out[i].LabelIDs = []string{"bug", "ui"}[:1+i%2]
		out[i].UpdatedAt = time.Now().Add(-3 * time.Hour)
	}
	return out
}

// galRelated are issues of which the first relates to two others.
func galRelated() []protocol.Issue {
	out := galLabeled(4)
	out[0].Relations = []protocol.IssueRelation{
		{ID: "r1", IssueID: "i0", TargetIssueID: "i2", TargetCode: "CAP-91", TargetTitle: out[2].Title, Kind: protocol.IssueRelationBlockedBy},
		{ID: "r2", IssueID: "i0", TargetIssueID: "gone", TargetCode: "CAP-12", TargetTitle: "Measure the rows of long lists only once", Kind: protocol.IssueRelationDuplicate},
	}
	return out
}

// composerScenes are the composer's states on a small and a usual phone.
func composerScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, galWidth} {
		for _, sc := range []struct {
			name, chat, draft string
			hold              bool
		}{
			{"empty", galChat, "", false},
			{"text", galChat, "Also run the tests", false},
			{"working", galWorking, "", false},
			{"working-text", galWorking, "Also run the tests", false},
			{"working-long-text", galWorking, "Also run the tests, and tell me which of them are slow. Then look at why the build takes so long.", false},
			{"working-held", galWorking, "Also run the tests", true},
		} {
			out = append(out, mobileScene{name: fmt.Sprintf("composer-%s-%.0f", sc.name, w), setup: func(g *mobileGallery) {
				g.tt.Resize(w, 640)
				for i := range g.st.Providers {
					g.st.Providers[i].Capabilities.SteerInFlight = true
				}
				openChat(sc.chat)(g)
				g.sh.DraftText = sc.draft
				g.settle()
				if sc.hold {
					holdByLabel(g.t, g.tt, "Send message")
				}
			}})
		}
	}
	return append(out, attachmentScenes()...)
}

// threadMenuScenes are the menu of a thread, on a small phone too.
func threadMenuScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, 390} {
		scene := func(name, id string, then func(*mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("menu-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				g.tt.Resize(w, 640)
				openChat(id)(g)
				if then != nil {
					then(g)
				}
			}})
		}
		open := func(g *mobileGallery) { g.tap("Thread menu") }
		tap := func(labels ...string) func(*mobileGallery) {
			return func(g *mobileGallery) {
				open(g)
				for _, l := range labels {
					g.settle() // the sheet slides up
					g.tap(l)
				}
			}
		}
		scene("bar", galWorking, nil)
		scene("bar-captain", galCaptain, nil)
		scene("bar-tab", galWorking, func(g *mobileGallery) {
			g.sh.ActiveThreadID, g.sh.ActiveTab = "", TabChat
			g.sh.Sync()
			g.settle()
		})
		scene("working", galWorking, open)
		scene("captain", galCaptain, open)
		scene("captain-project", galCaptain, func(g *mobileGallery) {
			open(g)
			g.settle()
			pressRow(g.t, g.tt, "Move to Project")
		})
		scene("rename", galWorking, tap("Rename…"))
		scene("bar-captain-tab", galCaptain, func(g *mobileGallery) {
			g.sh.ActiveThreadID, g.sh.ActiveTab, g.sh.LastThreadID = "", TabChat, galCaptain
			g.sh.Sync()
			g.settle()
		})
		for tab, name := range map[int]string{TabInbox: "inbox", TabAgents: "agents"} {
			scene("pinned-"+name, galWorking, func(g *mobileGallery) {
				for i := range g.st.Threads {
					g.st.Threads[i].Pinned = i%2 == 0
				}
				g.sh.ActiveThreadID, g.sh.ActiveTab = "", tab
				g.st.Touch(state.DomainThreads)
				g.sh.Sync()
				g.settle()
			})
		}
		scene("rename-keyboard", galWorking, func(g *mobileGallery) {
			tap("Rename…")(g)
			g.tt.SetInsets(47, 0, 336, 0)
			g.settle()
		})
		folders := func(then func(*mobileGallery)) func(*mobileGallery) {
			return func(g *mobileGallery) {
				g.st.Folders = []protocol.Folder{{ID: "f1", Name: "Release"}, {ID: "f2", Name: "Things to look at once the next version is out"}}
				then(g)
			}
		}
		scene("folder", galWorking, folders(func(g *mobileGallery) {
			open(g)
			g.settle()
			pressRow(g.t, g.tt, "Move to Folder")
		}))
		scene("todos", galWorking, func(g *mobileGallery) { g.showTodos(galWorking, galTodos(4), true) })
		scene("todos-first", galWorking, func(g *mobileGallery) { g.showTodos(galWorking, nil, true) })
		scene("asleep", galWorking, func(g *mobileGallery) {
			seedGalPlaces(g.st)
			for i := range g.st.Hosts {
				if sb := g.st.Hosts[i].Sandbox; sb != nil {
					sb.SandboxState = "stopped"
				}
			}
			for i := range g.st.Sandboxes {
				g.st.Sandboxes[i].State = "stopped"
			}
			g.sh.ActiveThreadID, g.sh.ActiveTab = "", TabAgents
			g.sh.Sync()
		})
		scene("project", galWorking, tap("Move to Project"))
		scene("host-entry", galWorking, func(g *mobileGallery) {
			g.tt.Resize(w, 900)
			open(g)
		})
		scene("host", galWorking, func(g *mobileGallery) {
			g.tt.Resize(w, 900)
			tap("Move to Machine / Sandbox")(g)
		})
		scene("delete", galCaptain, tap("Delete"))
		scene("moved", galWorking, func(g *mobileGallery) {
			g.st.PushToastAction(state.ToastSuccess, "Thread moved", "Moved to boat-worker · Only in the old thread: earlier messages, text of long messages, attachments", "Open", func() {})
			g.settle()
		})
		scene("not-moved", galWorking, func(g *mobileGallery) {
			g.st.PushToast(state.ToastError, "Failed to move thread", `the conversation didn't arrive, so the old thread stays active. The new one is now called "Empty: Fix the flaky login test", and you can archive it: forbidden: that machine doesn't take messages from here`)
			g.settle()
		})
	}
	return out
}

// messageScenes are what holding a message opens, on a small phone too.
func messageScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, 390} {
		scene := func(name, message string, then func(*mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("message-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				g.tt.Resize(w, 640)
				openChat(galChat)(g)
				msgs := g.st.ActiveMessages[galChat]
				i := slices.IndexFunc(msgs, func(m protocol.Message) bool { return string(m.Role) == message })
				if message == string(protocol.RoleUser) {
					msgs[i].ActiveVersion, msgs[i].VersionCount = 2, 3
				}
				g.sh.openMessage(g.st, galChat, msgs[i].ID)
				if then != nil {
					g.settle()
					then(g)
				}
			}})
		}
		tap := func(label string) func(*mobileGallery) { return func(g *mobileGallery) { g.tap(label) } }
		scene("user", string(protocol.RoleUser), nil)
		scene("agent", string(protocol.RoleAssistant), nil)
		scene("text", string(protocol.RoleAssistant), tap("Select text"))
		scene("edit", string(protocol.RoleUser), tap("Edit"))
		scene("edit-keyboard", string(protocol.RoleUser), func(g *mobileGallery) {
			g.tap("Edit")
			g.tt.SetInsets(47, 0, 336, 0)
			g.settle()
		})
	}
	return out
}

// attachmentScenes show picked files in the composer, on a phone whose
// keyboard is open, and in a sent message.
func attachmentScenes() []mobileScene {
	thumb, err := ui.DecodeBitmapScaled(testPhoto(400, 300), 256)
	if err != nil {
		panic(err)
	}
	photo := func(name string) DraftFile {
		return DraftFile{Attachment: protocol.Attachment{ID: "att-" + name, Filename: name, MimeType: "image/png"}, thumb: thumb}
	}
	notes := DraftFile{Attachment: protocol.Attachment{ID: "att-notes", Filename: "release-notes-2026.pdf", MimeType: "application/pdf"}}
	uploading, waiting, failed := photo("harbor.png"), photo("market.png"), photo("panorama.png")
	uploading.Attachment.ID, waiting.Attachment.ID, waiting.thumb, failed.Attachment.ID = "", "", nil, ""
	uploading.Path, waiting.Path, failed.Path = "harbor.png", "market.png", "panorama.png"
	failed.Err = "it is larger than 16 MB"
	var out []mobileScene
	for _, w := range []float32{320, galWidth} {
		scene := func(name, chat, draft string, setup func(g *mobileGallery)) {
			out = append(out, mobileScene{name: fmt.Sprintf("attach-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				g.tt.Resize(w, 640)
				openChat(chat)(g)
				g.sh.DraftText = draft
				setup(g)
				g.settle()
			}})
		}
		files := func(files ...DraftFile) func(g *mobileGallery) {
			return func(g *mobileGallery) {
				for i := range files {
					files[i].HubID = g.st.ActiveHub.ID
				}
				g.sh.RestoreDraftFiles(files)
				g.sh.files().Set(slices.Collect(func(yield func(DraftFile) bool) {
					for _, f := range g.sh.DraftFiles() {
						if f.Err == "The upload was interrupted." {
							f.Err = ""
						}
						if !yield(f) {
							return
						}
					}
				}))
			}
		}
		scene("sheet", galChat, "", func(g *mobileGallery) {
			g.settle()
			g.tap("Attach photos or files")
		})
		scene("picked", galChat, "", files(photo("beach.png"), notes))
		scene("uploading", galWorking, "What do you see here?", files(photo("beach.png"), uploading, waiting))
		scene("send-waits", galWorking, "What do you see here?", func(g *mobileGallery) {
			g.sh.cancelUpload = func() {} // harbor.png stays on its way
			files(photo("beach.png"), uploading)(g)
			g.settle()
			g.sh.waitToSend(&sendWait{threadID: galWorking, text: "What do you see here?"})
		})
		scene("failed", galChat, "What do you see here?", files(photo("beach.png"), failed, notes))
		scene("keyboard", galWorking, "What do you see here?\nAnd which one is the best?", func(g *mobileGallery) {
			g.tt.Resize(w, 400)
			files(photo("beach.png"), failed)(g)
		})
		scene("queued", galWorking, "", func(g *mobileGallery) {
			image := func(id string) protocol.Attachment {
				a := protocol.Attachment{ID: id, Filename: id + ".png", MimeType: "image/png"}
				thread.CacheAttachmentThumb(a, thumb)
				return a
			}
			g.st.Backend = &uploadBackend{mockMobileBackend: g.be}
			g.st.QueuedMessages[galWorking] = []protocol.QueuedMessage{
				{ID: "q-1", ThreadID: galWorking, Text: "Then make the header look like this one", Attachments: []protocol.Attachment{image("beach")}},
				{ID: "q-2", ThreadID: galWorking, Attachments: []protocol.Attachment{image("harbor"), notes.Attachment, image("pier"), image("market")}},
			}
			g.st.Touch(state.DomainData)
		})
		scene("file", galChat, "", func(g *mobileGallery) {
			g.st.Backend = &uploadBackend{mockMobileBackend: g.be, texts: map[string]string{"notes": "# Release notes\n\n- Files of a message **open** on the phone.\n- So do images that aren't sent yet.\n"}}
			g.sh.openAttachment(galChat, protocol.Attachment{ID: "notes", Filename: "release-notes-2026.md"})
			g.settle()
		})
		scene("sent", galChat, "", func(g *mobileGallery) {
			g.st.Backend = &uploadBackend{mockMobileBackend: g.be}
			files(photo("beach.png"), photo("harbor.png"), photo("market.png"), photo("pier.png"), notes)(g)
			for _, f := range g.sh.DraftFiles() {
				thread.CacheAttachmentThumb(f.Attachment, f.thumb)
			}
			atts := g.sh.draftAttachments()
			g.sh.clearDraft()
			g.sh.postMessage(g.st, protocol.MessageSendParams{ThreadID: galChat, Text: "What do you see here?", AttachmentIDs: attachmentIDs(atts)}, atts, false)
			g.sh.postMessage(g.st, protocol.MessageSendParams{ThreadID: galChat, AttachmentIDs: attachmentIDs(atts[:1])}, atts[:1], false)
		})
	}
	return out
}

// gallerySetup shows the setup of a chat's project.
func gallerySetup(setup protocol.ProjectSetup, then func(*mobileGallery)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		hub := &setupHub{mockMobileBackend: g.be}
		if setup.ProjectID != "" {
			hub.setup = &setup
		}
		g.st.Backend = hub
		g.sh.openPage(setupPage, galChat)
		g.settle()
		if then != nil {
			then(g)
		}
	}
}

func mobileGalleryScenes() []mobileScene {
	return append(append(append(append(append(append(composerScenes(), append(threadMenuScenes(), messageScenes()...)...), pullScenes()...), diffsScenes()...), fileScenes()...), append(append(append(captainIssuesScenes(), memoryScenes()...), driveScenes()...), threadsScenes()...)...), []mobileScene{
		// Onboarding (no hub).
		{name: "onboarding", fixture: galOnboarding},
		{name: "onboarding-pair-error", fixture: galOnboarding, setup: func(g *mobileGallery) {
			g.sh.HubURL = galHubAddr
			g.sh.HubName = "Nova VPS"
			g.settle()
			g.tap("Connect")
		}},
		{name: "onboarding-link-320", fixture: galOnboarding, setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.sh.OfferHub(g.st, "Nova VPS", galHubAddr, "NOVA-1234-5678")
			g.settle()
		}},
		{name: "machines-link", setup: func(g *mobileGallery) {
			g.sh.OfferHub(g.st, "Nova VPS", galHubAddr, "NOVA-1234-5678")
			g.settle()
		}},
		{name: "onboarding-token", fixture: galOnboarding, setup: func(g *mobileGallery) {
			g.sh.HubConnectMode = 1
			g.sh.HubURL = galHubAddr
			g.sh.HubToken = "nova_tok_3f9a7c21"
			g.sh.HubName = "Nova VPS"
		}},

		// Inbox.
		{name: "inbox"},
		{name: "inbox-subagents", setup: subagentsScene(320, false)},
		{name: "inbox-subagents-open", setup: subagentsScene(320, true)},
		{name: "inbox-subagents-wide", setup: subagentsScene(430, true)},
		{name: "inbox-order", setup: orderScene(320, "")},
		{name: "inbox-order-wide", setup: orderScene(430, "")},
		{name: "inbox-order-drag", setup: orderScene(320, "drag")},
		{name: "inbox-groups-flat", setup: groupsScene(320, state.GroupFlat, nil)},
		{name: "inbox-groups-projects", setup: groupsScene(320, state.GroupProjects, nil)},
		{name: "inbox-groups-projects-wide", setup: groupsScene(galWidth, state.GroupProjects, nil)},
		{name: "inbox-groups-folders", setup: groupsScene(320, state.GroupFolders, scrollInbox)},
		{name: "inbox-groups-scrolled", setup: groupsScene(320, state.GroupProjects, scrollInbox)},
		{name: "inbox-groups-working", setup: groupsScene(320, state.GroupFlat, inboxBucket(bucketWorking))},
		{name: "inbox-groups-settled", setup: groupsScene(320, state.GroupFlat, inboxBucket(bucketSettled))},
		{name: "inbox-groups-sheet", setup: groupsScene(320, state.GroupFlat, func(g *mobileGallery) { g.tap("Group threads by") })},
		{name: "inbox-groups-agents", setup: groupsScene(320, state.GroupFlat, openTab(TabAgents))},
		{name: "inbox-groups-agents-projects", setup: groupsScene(320, state.GroupProjects, openTab(TabAgents))},
		{name: "inbox-working", setup: inboxBucket(bucketWorking)},
		{name: "inbox-snoozed", setup: inboxBucket(bucketSnoozed)},
		{name: "inbox-settled", setup: inboxBucket(bucketSettled)},
		{name: "inbox-search", setup: inboxSearch("relay")},
		{name: "inbox-search-subagent", setup: func(g *mobileGallery) {
			subagentsScene(320, false)(g)
			inboxSearch("palettes")(g)
		}},
		{name: "inbox-search-empty", setup: inboxSearch("kubernetes")},
		{name: "inbox-empty", fixture: galEmpty},
		{name: "inbox-empty-working", fixture: galEmpty, setup: inboxBucket(bucketWorking)},
		{name: "inbox-swipe-actions", setup: swipeRow("Write onboarding guide", -200)},
		{name: "inbox-swipe-settle", setup: swipeRow("Write onboarding guide", 120)},
		{name: "inbox-reconnecting", setup: func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting }},
		{name: "inbox-cli-update-icon", setup: func(g *mobileGallery) { g.st.ApplyCLIUpdates(galCLIUpdates(), false) }},
		{name: "snooze-sheet", setup: func(g *mobileGallery) {
			g.sh.SnoozeTargetThreadID = "th-gal-ratelimit"
			g.sh.SnoozeSheetOpen = true
		}},
		{name: "needs-you-list", setup: needsYouScene(true)},
		{name: "needs-you-bar", setup: needsYouScene(false)},
		{name: "needs-you-bar-machines", setup: openMachines},
		{name: "needs-you-list-empty", fixture: galEmpty, setup: func(g *mobileGallery) { g.sh.NeedsYouSheetOpen = true }},
		{name: "chat-plan", setup: planScene("", "")},
		{name: "chat-plan-access", setup: func(g *mobileGallery) {
			planScene("", "")(g)
			g.st.ActiveRequests[galChat][0].FullAccessProblem = "Claude Code was started without it. It can have it from your next message on."
			g.settle()
			g.tap(thread.AccessName + ": " + state.AccessSupervised)
		}},
		{name: "chat-plan-approved", setup: planScene("allow", "")},
		{name: "chat-plan-changes", setup: planScene("deny", "Leave the line numbers out, and scroll beyond 120 columns.")},
		{name: "chat-answers", setup: answersScene(false)},
		{name: "chat-answers-dismissed", setup: answersScene(true)},
		{name: "needs-you-chat", setup: openChat(galClarify)},
		{name: "toast", setup: func(g *mobileGallery) {
			g.st.PushToast(state.ToastSuccess, "Settled. Provisionally.", "Per-token rate limiting moved to Settled.")
		}},
		{name: "fault-toast", setup: func(g *mobileGallery) { galLongToast(g) }},
		{name: "fault-toast-whole", setup: func(g *mobileGallery) { galLongToast(g); g.settle(); g.tap("Clone failed") }},
		{name: "fault-disconnected", setup: func(g *mobileGallery) {
			g.st.Connection, g.st.ConnectionError = state.ConnDisconnected, "dial tcp 100.64.0.7:3773: connect: connection refused"
		}},
		{name: "fault-options", setup: func(g *mobileGallery) { galLongOptions(g) }},
		{name: "fault-github", setup: func(g *mobileGallery) { galGitHubProblem(g) }},
		{name: "fault-models", setup: func(g *mobileGallery) {
			g.st.ThreadErrors[galFailed] = "claude not found in PATH"
			openChat(galFailed)(g)
		}},
		{name: "fault-cli", setup: func(g *mobileGallery) {
			g.st.ApplyCLIUpdates(galCLIUpdates(), false)
			g.settle()
			g.st.ShowCLIUpdatePopup, g.sh.CLIUpdateSheetOpen = true, true
		}},
		{name: "fault-toast-320", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); galLongToast(g) }},
		{name: "fault-toast-whole-320", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); galLongToast(g); g.settle(); g.tap("Clone failed") }},
		{name: "fault-disconnected-320", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.st.Connection, g.st.ConnectionError = state.ConnDisconnected, "dial tcp 100.64.0.7:3773: connect: connection refused"
		}},
		{name: "fault-options-320", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); galLongOptions(g) }},
		{name: "fault-github-320", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); galGitHubProblem(g) }},
		{name: "fault-models-320", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.st.ThreadErrors[galFailed] = "claude not found in PATH"
			openChat(galFailed)(g)
		}},
		{name: "fault-cli-320", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.st.ApplyCLIUpdates(galCLIUpdates(), false)
			g.settle()
			g.st.ShowCLIUpdatePopup, g.sh.CLIUpdateSheetOpen = true, true
		}},

		// Chat.
		{name: "chat-new", setup: func(g *mobileGallery) { g.sh.startNewThread(g.st) }},
		{name: "chat-new-project", setup: func(g *mobileGallery) {
			g.sh.startNewThread(g.st)
			g.sh.DraftProjectID = g.st.Projects[0].ID
		}},
		{name: "chat-new-small", setup: newChatScene(320, 640)},
		{name: "chat-new-large", setup: newChatScene(430, 932)},
		{name: "chat-new-setup-small", setup: func(g *mobileGallery) {
			newChatScene(320, 640)(g)
			g.st.Projects, g.st.ProjectsListed = nil, true
			g.st.Touch(state.DomainData)
		}},
		{name: "chat-new-unanswered", setup: unansweredScene(390, 844, false)},
		{name: "chat-new-unanswered-small", setup: unansweredScene(320, 640, false)},
		{name: "chat-new-unanswered-large", setup: unansweredScene(430, 932, false)},
		{name: "projects-unanswered-small", setup: unansweredScene(320, 640, true)},
		{name: "projects-disabled", setup: disabledScene(390, 844)},
		{name: "projects-disabled-small", setup: disabledScene(320, 640)},
		{name: "projects-disabled-large", setup: disabledScene(430, 932)},
		{name: "work-sheet", setup: workScene(390, 844, "")},
		{name: "work-sheet-small", setup: workScene(320, 640, "")},
		{name: "work-sheet-search", setup: workScene(320, 640, "dark")},
		{name: "thread-work", setup: threadWorkScene(390, 844, true)},
		{name: "thread-work-large", setup: threadWorkScene(430, 932, true)},
		{name: "thread-work-small", setup: threadWorkScene(320, 640, true)},
		{name: "thread-work-chat-small", setup: threadWorkScene(320, 640, false)},
		{name: "work-picked-small", setup: func(g *mobileGallery) {
			workScene(320, 640, "")(g)
			g.sh.pickWork(g.st, func(w *WorkPick) { w.Branch = "feature/a-long-name-for-a-branch" })
			g.sh.workSheet.Set(false)
		}},
		{name: "chat-tab-new", setup: openTab(TabChat)},
		{name: "chat-tab-thread", setup: func(g *mobileGallery) {
			g.sh.LastThreadID = galChat
			g.sh.ActiveTab = TabChat
			g.settle()
			g.sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
		}},
		{name: "chat", setup: openChat(galChat)},
		{name: "chat-opened", setup: openedScene(390, 844)},
		{name: "chat-opened-small", setup: openedScene(320, 844)},
		{name: "chat-opened-large", setup: openedScene(430, 932)},
		{name: "chat-archived", setup: archivedScene(galWidth)},
		{name: "chat-archived-small", setup: archivedScene(320)},
		{name: "chat-top", setup: chatAt("Tables in long chats")},
		{name: "chat-code", setup: chatAt("Code")},
		{name: "chat-table", setup: chatAt("Results")},
		{name: "chat-kinds", setup: messageKindsScene(0)},
		{name: "chat-kinds-end", setup: messageKindsScene(math.MaxFloat32)},
		{name: "chat-load-failed", setup: func(g *mobileGallery) {
			messagesAnswered(g.st, g.sh, hubAnswer{err: errors.New("the machine is not answering")}, galChat)
			g.st.ActiveMessages[galChat] = nil
			openChat(galChat)(g)
		}},
		{name: "chat-newer-failed", setup: func(g *mobileGallery) {
			messagesAnswered(g.st, g.sh, hubAnswer{err: errors.New("the machine is not answering")}, galChat)
			openChat(galChat)(g)
		}},
		{name: "chat-saved", setup: func(g *mobileGallery) {
			messagesAnswered(g.st, g.sh, hubAnswer{res: protocol.MessageListResult{Unchanged: true, Cached: true}}, galChat)
			openChat(galChat)(g)
		}},
		// What a / or an @ in the composer offers, with the keyboard open.
		{name: "composer-slash", setup: func(g *mobileGallery) { galOffers(g, "/", 390, 844, 336) }},
		{name: "composer-slash-small", setup: func(g *mobileGallery) { galOffers(g, "/", 320, 640, 260) }},
		{name: "composer-slash-crowded", setup: func(g *mobileGallery) {
			galOffers(g, "/", 320, 700, 253)
			id := g.sh.ActiveThreadID
			for _, q := range []string{"q-1", "q-2"} {
				g.st.QueuedMessages[id] = append(g.st.QueuedMessages[id], protocol.QueuedMessage{ID: q, ThreadID: id, Text: "Then run the tests"})
			}
			g.sh.files().Set([]DraftFile{{Attachment: protocol.Attachment{ID: "a-1", Filename: "notes.txt"}, Chat: g.sh.DraftChat, key: 1}})
			g.st.TouchThreadMessages(id)
		}},
		{name: "composer-mention", setup: func(g *mobileGallery) { galOffers(g, "Look at @", 390, 844, 336) }},
		{name: "composer-mention-small", setup: func(g *mobileGallery) { galOffers(g, "Look at @", 320, 640, 260) }},
		{name: "composer-chip", setup: func(g *mobileGallery) {
			g.sh.chips.Add("internal/ui/mobile/composer.go")
			galOffers(g, "Look at @internal/ui/mobile/composer.go and @", 390, 844, 336)
		}},
		{name: "chat-working", setup: openChat(galWorking)},
		{name: "chat-background", setup: func(g *mobileGallery) {
			seedBackground(g)
			openChat(galWorking)(g)
		}},
		{name: "inbox-background", setup: func(g *mobileGallery) {
			seedBackground(g)
			inboxBucket(bucketWorking)(g)
		}},
		{name: "chat-tools-open", setup: func(g *mobileGallery) {
			openChat(galWorking)(g)
			g.settle()
			g.tap("Read a file, searched once, ran 2 commands, edited a file, 1 other action · 1 failed · 1 running")
		}},
		{name: "chat-tool-call", setup: func(g *mobileGallery) {
			openChat(galWorking)(g)
			g.settle()
			g.tap("Read a file, searched once, ran 2 commands, edited a file, 1 other action · 1 failed · 1 running")
			g.settle()
			items := g.st.ActiveTurnItems[galWorking]
			i := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == "gt-3" })
			items[i].DurationMs, items[i].InputSummary = 12400, "go test -count=1 -run TestPulls ./internal/ui/pages/"
			items[i].TouchedPaths = []string{"internal/ui/pages/pulls_test.go"}
			items[i].OutputPreview = "--- FAIL: TestPullsQueueOrder (0.02s)\n    pulls_test.go:88: queue is [41 40], want [40 41]\nFAIL\tglitched-nova/internal/ui/pages\t3.412s"
			g.sh.openToolCall(galWorking, "gt-3")
			g.st.Touch(state.DomainData)
		}},
		{name: "chat-error", setup: openChat(galFailed)},
		{name: "chat-setup-progress", setup: pendingLaunch(false)},
		{name: "chat-setup-failed", setup: pendingLaunch(true)},
		{name: "chat-captain-notifications", setup: func(g *mobileGallery) {
			openChat(galCaptain)(g)
			g.settle()
			g.tap("Crew failed: Sign Android bundle")
			g.settle()
			g.sh.ChatScroll.ScrollTo(0, math.MaxFloat32)
		}},
		{name: "chat-captain-error", setup: openChat(galCapError)},

		// The agent's to-dos.
		{name: "todos-none", setup: galNoTodos},
		{name: "todos-some", setup: galTodoScene(galWorking, 4, false)},
		{name: "todos-some-open", setup: galTodoScene(galWorking, 4, true)},
		{name: "todos-left-open", setup: func(g *mobileGallery) {
			g.showTodos(galWorking, galTodos(4), true)
			g.st.UpdateThreadCopies(galWorking, func(th *protocol.Thread) { th.Status, th.ActiveRunID = protocol.ThreadStatusIdle, "" })
		}},
		{name: "todos-all-done", setup: galTodoScene(galWorking, 7, false)},
		{name: "todos-all-done-open", setup: galTodoScene(galWorking, 7, true)},
		{name: "todos-captain", setup: galTodoScene(galCaptain, 2, false)},
		{name: "todos-long-open", setup: func(g *mobileGallery) {
			more := galTodos(4)
			for i := range 24 {
				more = append(more, protocol.TodoItem{ID: fmt.Sprint("m", i), Title: fmt.Sprintf("Check screen %d of the phone app again", i+1), Status: "pending"})
			}
			g.showTodos(galWorking, more, true)
		}},
		{name: "todos-keyboard", setup: func(g *mobileGallery) {
			g.tt.SetInsets(47, 0, 336, 0)
			g.showTodos(galWorking, galTodos(4), false)
		}},
		{name: "composer-draft", setup: func(g *mobileGallery) {
			openChat(galChat)(g)
			g.sh.DraftText = "Also add a benchmark for the issue detail page and note the device in the PR."
		}},
		{name: "composer-suggestion", setup: func(g *mobileGallery) {
			g.st.SetPromptSuggestion(galChat, &protocol.PromptSuggestionDelta{ThreadID: galChat, RunID: "run-gal-chat", Text: "Merge #214 once CI is green"})
			openChat(galChat)(g)
		}},

		// Takeovers.
		{name: "takeover-permission", setup: openChat(galPerm)},
		{name: "takeover-clarify", setup: openChat(galClarify)},
		{name: "takeover-clarify-selected", setup: func(g *mobileGallery) {
			openChat(galClarify)(g)
			g.settle()
			g.tap("Composite (project_id, updated_at)")
		}},
		{name: "takeover-env", setup: openChat(galEnv)},
		{name: "takeover-permission-small", setup: func(g *mobileGallery) {
			g.st.ActiveRequests[galPerm][0].TargetPath = "/workspace/app/node_modules"
			g.st.ActiveRequests[galPerm][0].Reason = "It deletes files outside of Git."
			openChat(galPerm)(g)
			g.tt.Resize(320, 640)
		}},
		{name: "takeover-permission-once", setup: func(g *mobileGallery) {
			g.st.ActiveRequests[galPerm][0].OnceOnly = true
			openChat(galPerm)(g)
			g.tt.Resize(320, 640)
		}},
		{name: "takeover-env-small", setup: func(g *mobileGallery) {
			openChat(galEnv)(g)
			g.tt.Resize(320, 640)
		}},
		{name: "takeover-minimized", setup: func(g *mobileGallery) {
			g.sh.TakeoverMinimized[galPerm] = true
			openChat(galPerm)(g)
		}},

		// The context and the limits of a thread.
		{name: "context-meter-small", setup: func(g *mobileGallery) {
			seedGalContext(g)
			openChat(galChat)(g)
			g.tt.Resize(320, 640)
		}},
		{name: "context-sheet", setup: func(g *mobileGallery) {
			seedGalContext(g)
			withSheet(galChat, func(s *Shell) {
				s.contextOf.Set(contextTarget{galChat, g.st.HubEpoch()})
				s.contextSheet.Set(true)
			})(g)
		}},
		{name: "context-sheet-small", setup: func(g *mobileGallery) {
			seedGalContext(g)
			withSheet(galChat, func(s *Shell) {
				s.contextOf.Set(contextTarget{galChat, g.st.HubEpoch()})
				s.contextSheet.Set(true)
			})(g)
			g.tt.Resize(320, 640)
		}},

		{name: "contents-sheet", setup: galContents(390, 844, thread.ContentsUser)},
		{name: "contents-sheet-small", setup: galContents(320, 640, thread.ContentsUser)},
		{name: "contents-sheet-agent-small", setup: galContents(320, 640, thread.ContentsAgent)},
		{name: "contents-sheet-failed-small", setup: galContents(320, 640, thread.ContentsUser, func(e *earlierMessages) {
			e.failed = state.ErrOlderMessagesOffline.Error
		})},
		{name: "contents-sheet-loading-small", setup: galContents(320, 640, thread.ContentsUser, func(e *earlierMessages) {
			e.loading = func() bool { return true }
		})},

		// The composer of a chat on a sandbox, and the row below it.
		{name: "status-captain-360", setup: statusScene(360, galCaptain, "running", 1)},
		{name: "status-captain-430", setup: statusScene(430, galCaptain, "running", 1)},
		{name: "status-captain-long-360", setup: statusScene(360, galCaptain, "stopping", 1)},
		{name: "status-captain-text-360", setup: statusScene(360, galCaptain, "stopped", 1.3)},
		{name: "status-captain-320", setup: statusScene(320, galCaptain, "running", 1)},
		{name: "status-chat-360", setup: statusScene(360, galChat, "starting", 1)},
		{name: "status-chat-430", setup: statusScene(430, galChat, "starting", 1)},
		{name: "status-chat-text-360", setup: statusScene(360, galChat, "stopping", 1.3)},

		// Composer sheets.
		{name: "model-sheet", setup: withSheet(galChat, func(s *Shell) { s.ModelSheetOpen = true })},
		{name: "model-sheet-320", setup: modelScene(320, 1, "claude")},
		{name: "model-sheet-360", setup: modelScene(360, 1, "claude")},
		{name: "model-sheet-430", setup: modelScene(430, 1, "claude")},
		{name: "model-sheet-long-320", setup: modelScene(320, 1, "opencode")},
		{name: "model-sheet-long-text-320", setup: modelScene(320, 1.3, "opencode")},
		{name: "model-sheet-long-360", setup: modelScene(360, 1, "opencode")},
		{name: "model-sheet-search-360", setup: func(g *mobileGallery) {
			modelScene(360, 1, "opencode")(g)
			g.settle()
			tapByLabel(g.t, g.tt, "Search models")
			g.tt.Type("model 1")
		}},
		{name: "model-sheet-no-effort-360", setup: func(g *mobileGallery) {
			modelScene(360, 1, "claude")(g)
			g.settle()
			tapByLabel(g.t, g.tt, "Claude Haiku 4.5")
		}},
		{name: "model-sheet-sign-in-360", setup: modelScene(360, 1, "antigravity")},
		{name: "model-sheet-unavailable-360", setup: modelScene(360, 1, "grok")},
		{name: "access-sheet", setup: withSheet(galChat, func(s *Shell) { s.AccessSheetOpen = true })},
		{name: "access-sheet-plan-320", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			th, _ := g.st.FindThread(galChat)
			th.PermissionMode = protocol.PermissionPlan
			withSheet(galChat, func(s *Shell) { s.AccessSheetOpen = true })(g)
		}},
		{name: "captain-access-sheet", setup: withSheet(galCaptain, func(s *Shell) { s.AccessSheetOpen = true })},
		{name: "project-sheet-projects", setup: projectSheet(0)},
		{name: "project-sheet-github", setup: projectSheet(1)},
		{name: "project-sheet-browse", setup: projectSheet(2)},
		{name: "project-sheet-clone", setup: projectSheet(3)},
		{name: "setup-suggested", setup: func(g *mobileGallery) {
			projectSheet(2)(g)
			g.settle()
			g.sh.remotePathSig.Set("/srv/repos/nova-web")
			g.sh.ProjectInspectResult = &protocol.ProjectInspectDirResult{Path: "/srv/repos/nova-web", Exists: true, IsDir: true, IsGitRepo: true, Branch: "main",
				DetectedStack: []string{"Node", "TypeScript"}, SuggestedInstallScript: "pnpm install --frozen-lockfile", SuggestedRunScript: "pnpm dev", SuggestedSetupNote: "Found pnpm-lock.yaml"}
			g.sh.touch()
			g.settle()
			g.sh.ProjectBrowseScroll.ScrollTo(0, 420)
		}},
		{name: "setup", setup: gallerySetup(protocol.ProjectSetup{ProjectID: "proj-nova", InstallScript: "go mod download && npm ci", RunScript: "go run ./cmd/server",
			LastStatus: "failed", LastLog: "=== install ===\nnpm error code EUSAGE\nnpm error `npm ci` can only install packages when your package.json and package-lock.json are in sync.\nerror: exit status 1"}, nil)},
		{name: "setup-running-320", setup: gallerySetup(protocol.ProjectSetup{ProjectID: "proj-nova", InstallScript: "go mod download", LastStatus: "succeeded"}, func(g *mobileGallery) {
			perHub(g.sh, newSetupUI).of(galChat).Running.Set(true)
			g.tt.Resize(320, 640)
		})},
		{name: "setup-elsewhere", setup: gallerySetup(protocol.ProjectSetup{ProjectID: "proj-nova", InstallScript: "go mod download"}, func(g *mobileGallery) {
			th, _ := g.st.FindThread(galChat)
			i := projectIndex(g.st, "proj-nova")
			th.HostID, g.st.Projects[i].HostID = "vm-1", ""
			g.st.Touch(state.DomainThreads)
		})},
		{name: "setup-none", setup: gallerySetup(protocol.ProjectSetup{}, nil)},

		// Agents.
		{name: "agents", setup: openTab(TabAgents)},
		{name: "agents-crew-390", setup: agentsCrew(galWidth, true)},
		{name: "agents-crew-320", setup: agentsCrew(320, true)},
		{name: "agents-crew-360", setup: agentsCrew(360, true)},
		{name: "agents-crew-430", setup: agentsCrew(430, true)},
		{name: "agents-crew-280", setup: agentsCrew(280, true)}, // as 360 with text a third larger
		{name: "agents-crew-nobody-works-390", setup: agentsCrew(galWidth, false)},
		{name: "agents-crew-nobody-works-320", setup: agentsCrew(320, false)},
		{name: "agents-crew-places", setup: func(g *mobileGallery) {
			seedGalPlaces(g.st)
			g.sh.ActiveTab = TabAgents
			g.settle()
			g.sh.AgentsScroll.ScrollTo(0, math.MaxFloat32)
		}},
		{name: "inbox-crew-places", setup: func(g *mobileGallery) {
			seedGalPlaces(g.st)
			g.sh.ActivityBucket = bucketWorking
		}},
		{name: "agents-320", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 844)
			g.sh.ActiveTab = TabAgents
			g.settle()
			g.sh.AgentsScroll.ScrollTo(0, 800)
		}},
		{name: "agents-390", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabAgents
			g.settle()
			g.sh.AgentsScroll.ScrollTo(0, 800)
		}},
		{name: "crew-390", setup: openCrew(galWidth, galCaptain, "")},
		{name: "crew-320", setup: openCrew(320, galCaptain, "")},
		{name: "crew-done-390", setup: openCrew(galWidth, galCaptain, "Done crew, 2")},
		{name: "crew-done-320", setup: openCrew(320, galCaptain, "Done crew, 2")},
		{name: "crew-thread-390", setup: openCrew(galWidth, galWorking, "")},
		{name: "crew-thread-320", setup: openCrew(320, galWorking, "")},
		{name: "crew-empty", setup: openCrew(320, "cap-gal-docs", "")},
		{name: "agents-empty", fixture: galEmpty, setup: openTab(TabAgents)},
		{name: "agents-setup-progress", setup: func(g *mobileGallery) {
			pendingLaunch(false)(g)
			g.sh.ActiveThreadID = ""
			g.sh.ActiveTab = TabAgents
		}},
		{name: "new-captain-sheet", setup: func(g *mobileGallery) {
			for i := range g.st.SandboxProviders {
				g.st.SandboxProviders[i].Credentials.Configured = true
			}
			for i := range g.st.Hosts {
				g.st.Hosts[i].Enabled = true
			}
			g.st.Projects = append(g.st.Projects, protocol.Project{ID: "proj-boat", HostID: "host-gal-boat", Name: "on-the-boat", RootPath: "/workspace/app"})
			g.sh.ActiveTab = TabAgents
			g.settle()
			openMobileNewCaptainSheet(g.st, g.sh)
		}},
		{name: "captain-form-390", setup: captainScene(390, false)},
		{name: "captain-form-320", setup: captainScene(320, false)},
		{name: "captain-model-360", setup: func(g *mobileGallery) {
			captainScene(360, false)(g)
			g.sh.modelSheetSig.Set(true)
		}},
		{name: "captain-access-360", setup: func(g *mobileGallery) {
			captainScene(360, false)(g)
			g.sh.accessSheetSig.Set(true)
		}},
		{name: "captain-refused-390", setup: refusedScene(390)},
		{name: "captain-refused-320", setup: refusedScene(320)},
		{name: "captain-refused-keyboard", setup: keyboardScene},
		{name: "sheet-toast", setup: func(g *mobileGallery) {
			g.sh.openPage(drivePage, "")
			g.settle()
			perHub(g.sh, newDriveUI).newSheet.Set(true)
			g.st.PushToast(state.ToastError, "Create volume failed", "A volume with this name is there already.")
		}},
		{name: "captain-refused-toast", setup: func(g *mobileGallery) {
			captainScene(390, false)(g)
			g.st.PushToast(state.ToastError, "Create file failed", "The name is taken.")
		}},
		{name: "captain-work-390", setup: captainScene(390, true)},
		{name: "captain-work-320", setup: captainScene(320, true)},
		{name: "new-captain-no-sandbox", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabAgents
			g.settle()
			openMobileNewCaptainSheet(g.st, g.sh)
		}},

		// Machines.
		{name: "explore-skills", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); exploreScene(exploreInstalled, "", nil)(g) }},
		{name: "explore-skill", setup: exploreScene(exploreInstalled, exploreSkill+"s1", nil)},
		{name: "explore-skill-remove", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			exploreScene(exploreInstalled, exploreSkill+"s1", func(g *mobileGallery) { g.st.ConfirmRemoveSkill("s1", nil) })(g)
		}},
		{name: "explore-skill-removed", setup: exploreScene(exploreInstalled, exploreSkill+"s1", func(g *mobileGallery) {
			g.st.ConfirmRemoveSkill("s1", func() { g.sh.goBack(g.st) })
			g.st.Modal.OnConfirm()
			g.st.Modal = nil
		})},
		{name: "explore-directory", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); exploreScene(exploreDirectory, "", nil)(g) }},
		{name: "explore-offline", setup: exploreScene(exploreInstalled, "", func(g *mobileGallery) {
			g.st.Connection, g.st.Skills = state.ConnReconnecting, nil
			g.st.Touch(state.DomainConnection, state.DomainData)
		})},
		{name: "explore-mcp", setup: exploreScene(exploreServers, "", nil)},
		{name: "explore-mcp-one", setup: exploreScene(exploreServers, exploreServer+"m2", nil)},
		{name: "explore-mcp-off", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			exploreScene(exploreServers, exploreServer+"m1", func(g *mobileGallery) { g.st.MCPServers[0].Enabled = false; g.st.Notify() })(g)
		}},
		{name: "explore-mcp-form", setup: exploreScene(exploreServers, "", func(g *mobileGallery) {
			g.tt.SetInsets(47, 0, 336, 0)
			perHub(g.sh, newExploreUI).form.Set(true)
		})},
		{name: "automations", setup: automationsScene("", nil)},
		{name: "automations-320", setup: func(g *mobileGallery) { g.tt.Resize(320, 640); automationsScene("", nil)(g) }},
		{name: "automations-empty", setup: automationsScene("", func(g *mobileGallery) { g.st.Automations = []protocol.Automation{} })},
		{name: "automations-offline", setup: automationsScene("", func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting })},
		{name: "automation-one", setup: automationsScene("a1", nil)},
		{name: "automation-runs", setup: automationsScene("a1", func(g *mobileGallery) { g.sh.scroll.ScrollTo(0, 9999) })},
		{name: "automation-new", setup: automationsScene("", func(g *mobileGallery) { perHub(g.sh, newAutomationsUI).openForm(g.st, "new") })},
		{name: "automation-form-keyboard", setup: automationsScene("a1", func(g *mobileGallery) {
			g.tt.SetInsets(47, 0, 336, 0)
			perHub(g.sh, newAutomationsUI).openForm(g.st, "a1")
			perHub(g.sh, newAutomationsUI).problem.Set("The hub refused the schedule.")
		})},
		{name: "automation-models", setup: automationsScene("a1", func(g *mobileGallery) {
			perHub(g.sh, newAutomationsUI).openForm(g.st, "a1")
			perHub(g.sh, newAutomationsUI).models.Set(true)
		})},
		{name: "issues", setup: issuesScene(galIssues(4), nil)},
		{name: "issues-board", setup: issuesScene(galLabeled(12), func(g *mobileGallery) { g.sh.ShowIssuesBoard(true) })},
		{name: "issues-board-320", setup: issuesScene(galLabeled(12), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.st.Issues[1].Assignee = "Release Captain with a long name"
			g.sh.ShowIssuesBoard(true)
		})},
		{name: "issues-board-picking-320", setup: issuesScene(galLabeled(12), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.sh.ShowIssuesBoard(true)
			g.sh.issues.picking.start("i1")
		})},
		{name: "issues-board-empty-column", setup: issuesScene(galLabeled(1), func(g *mobileGallery) {
			g.st.Connection = state.ConnReconnecting
			g.sh.issues.board.column.Set("done")
			g.sh.ShowIssuesBoard(true)
		})},
		{name: "issues-board-move", setup: issuesScene(galLabeled(12), func(g *mobileGallery) {
			g.sh.ShowIssuesBoard(true)
			g.settle()
			g.tap("Move " + g.st.Issues[1].Code)
		})},
		{name: "issues-long", setup: issuesScene(galIssues(40), func(g *mobileGallery) {
			g.sh.issues.project.Set("proj-nova")
		})},
		{name: "issues-empty", setup: issuesScene(nil, nil)},
		{name: "issues-loading", setup: func(g *mobileGallery) { g.sh.ActiveTab = TabIssues }},
		{name: "issues-failed", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabIssues
			g.st.IssuesFailed(protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method", false))
		}},
		{name: "issues-offline", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabIssues
			g.st.Connection = state.ConnReconnecting
		}},
		{name: "issues-offline-list", setup: issuesScene(galIssues(2), func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting })},
		{name: "issues-no-match", setup: issuesScene(galIssues(2), func(g *mobileGallery) { g.sh.issues.search.Set("zebra") })},
		{name: "issue", setup: issuesScene(galIssues(2), openGalIssue)},
		{name: "issue-comments", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			openGalIssue(g)
			g.tt.Scroll(ui.Point{X: galWidth / 2, Y: 400}, 0, 2000)
		})},
		{name: "issue-keyboard", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.tt.SetInsets(47, 0, 300, 0)
			openGalIssue(g)
			g.sh.issues.talk.Drafts(g.st, "i0").Comment.Set("It also happens on a narrow phone, with the keyboard open.")
		})},
		{name: "issue-refused", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			openGalIssue(g)
			g.st.Backend.(*phoneIssueHub).fail = errors.New("The hub refused the change.")
			g.st.MoveIssue("i0", "done")
		})},
		{name: "issue-state-sheet", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			openGalIssue(g)
			g.sh.issues.stateSheet.Set(true)
		})},
		{name: "issue-priority-sheet", setup: issuesScene(galLabeled(2), func(g *mobileGallery) {
			openGalIssue(g)
			g.sh.issues.prioritySheet.Set(true)
		})},
		{name: "issue-labels-sheet", setup: issuesScene(galLabeled(2), func(g *mobileGallery) {
			openGalIssue(g)
			g.sh.issues.labelsSheet.Set(true)
		})},
		{name: "issue-labels-320", setup: issuesScene(galLabeled(2), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			openGalIssue(g)
		})},
		{name: "issues-labels-320", setup: issuesScene(galLabeled(4), func(g *mobileGallery) { g.tt.Resize(320, 640) })},
		{name: "issues-filter-320", setup: issuesScene(galLabeled(4), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.sh.issues.filters.label.Set("bug")
			g.sh.issues.filters.priority.Set(int(protocol.IssuePriorityHigh))
			g.sh.issues.filters.open.Set(true)
		})},
		{name: "issues-filtered", setup: issuesScene(galLabeled(4), func(g *mobileGallery) { g.sh.issues.filters.label.Set("bug") })},
		{name: "issue-relations-320", setup: issuesScene(galRelated(), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			openGalIssue(g)
			g.tt.Scroll(ui.Point{X: 160, Y: 400}, 0, 560)
		})},
		{name: "issue-relate-320", setup: issuesScene(galRelated(), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			openGalIssue(g)
			g.sh.issues.relate.open.Set(true)
		})},
		{name: "issue-relate", setup: issuesScene(galRelated(), func(g *mobileGallery) {
			openGalIssue(g)
			g.sh.issues.relate.open.Set(true)
		})},
		{name: "issue-new-end-320", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			openIssueForm(g.st, g.sh.issues, "")
			g.settle()
			g.tt.Scroll(ui.Point{X: 160, Y: 400}, 0, 2000)
		})},
		{name: "issues-picking-320", setup: issuesScene(galLabeled(4), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.sh.issues.picking.start("i1")
		})},
		{name: "issues-picking-sheet-320", setup: issuesScene(galLabeled(4), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.sh.issues.picking.start("i1")
			g.sh.issues.picking.sheet.Set(true)
		})},
		{name: "issues-picking", setup: issuesScene(galLabeled(4), func(g *mobileGallery) { g.sh.issues.picking.start("i1") })},
		{name: "issue-new", setup: issuesScene(galIssues(2), func(g *mobileGallery) { openIssueForm(g.st, g.sh.issues, "") })},
		{name: "issue-edit-keyboard", setup: issuesScene(galIssues(2), func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.tt.SetInsets(47, 0, 300, 0)
			openGalIssue(g)
			openIssueForm(g.st, g.sh.issues, "i0")
			g.sh.issues.forms[g.sh.issues.formFor.Peek()].problem.Set("The hub refused the change.")
		})},
		{name: "shells", setup: shellScene("", nil)},
		{name: "shells-offline", setup: shellScene("", func(g *mobileGallery) { g.st.Connection = state.ConnReconnecting })},
		{name: "shell", setup: shellScene(listedShell+"term_a", nil)},
		{name: "shell-keyboard", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.tt.SetInsets(47, 0, 300, 0)
		})},
		{name: "shell-menu", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			perHub(g.sh, newShellsUI).menu.Set(true)
		})},
		{name: "shell-small", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) { g.tt.Resize(320, 640) })},
		{name: "shell-ctrl", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) {
			perHub(g.sh, newShellsUI).open[listedShell+"term_a"].HoldCtrl(true)
		})},
		{name: "shell-find", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.tt.SetInsets(47, 0, 300, 0)
			sh := perHub(g.sh, newShellsUI).open[listedShell+"term_a"]
			sh.finding.Set(true)
			g.settle()
			sh.query.Set("ui")
		})},
		{name: "shell-link", setup: shellScene(listedShell+"term_a", func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			g.tt.SetInsets(47, 0, 300, 0)
			g.settle()
			perHub(g.sh, newShellsUI).open[listedShell+"term_a"].Link.Set("internal/ui/row.go:42")
		})},
		{name: "chat-command", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 640)
			th := g.st.Threads[0].ID
			g.st.ActiveMessages[th] = []protocol.Message{{ID: "cmd", ThreadID: th, Role: protocol.RoleAssistant, Status: "complete", Text: "Run this once it is built:\n\n```bash\ngo test ./internal/ui/mobile\n```\n\n```go\nfmt.Println(42)\n```", CreatedAt: time.Now(), UpdatedAt: time.Now()}}
			g.sh.openThread(g.st, th)
		}},
		{name: "shell-gone", setup: shellScene(listedShell+"term_x", nil)},
		{name: "preview", setup: previewScene("", nil)},
		{name: "preview-keyboard", setup: previewScene("", func(g *mobileGallery, hub *previewHub) {
			hub.ports = nil
			g.tt.SetInsets(47, 0, 300, 0)
			perHub(g.sh, newPreviewUI).typed.Set("3000")
		})},
		{name: "preview-connecting", setup: previewScene("?3000", func(_ *mobileGallery, hub *previewHub) { hub.gate = make(chan struct{}) })},
		{name: "preview-failed", setup: previewScene("?3000", func(_ *mobileGallery, hub *previewHub) {
			hub.fail = errors.New("nothing answers at that port, or the machine can't be reached")
		})},
		{name: "more", setup: openTab(TabMore)},
		{name: "machines", setup: openMachines},
		{name: "settings-general", setup: openSettings("general", 0)},
		{name: "settings-general-end", setup: openSettings("general", 5000)},
		{name: "settings-appearance", setup: openSettings("appearance", 0)},
		{name: "settings-appearance-end", setup: openSettings("appearance", 5000)},
		{name: "settings-notifications", setup: openSettings("notifications", 0)},
		{name: "settings-projects-github", setup: func(g *mobileGallery) {
			g.st.Backend = &phoneSyncHub{mockMobileBackend: g.be}
			openProjects("projects", true)(g)
			g.settle()
			g.tap("Sync issues with GitHub: " + g.st.Projects[0].Name)
			g.settle()
			g.tap("Existing ones too")
		}},
		{name: "search-390", setup: searchScene(390, "", false)},
		{name: "search-320", setup: searchScene(320, "a", false)},
		{name: "search-keyboard-390", setup: searchScene(390, "a", true)},
		{name: "search-keyboard-320", setup: searchScene(320, "kind:settings", true)},
		{name: "search-none", setup: searchScene(320, "kind:issue zzzq", true)},
		{name: "search-button-inbox", setup: func(g *mobileGallery) { g.tt.Resize(320, 844); openTab(TabInbox)(g) }},
		{name: "search-button-chat", setup: func(g *mobileGallery) { g.tt.Resize(320, 844); openTab(TabChat)(g) }},
		{name: "search-button-agents", setup: func(g *mobileGallery) { g.tt.Resize(320, 844); openTab(TabAgents)(g) }},
		{name: "search-button-issues", setup: func(g *mobileGallery) { g.tt.Resize(320, 844); openTab(TabIssues)(g) }},
		{name: "search-button-more", setup: func(g *mobileGallery) { g.tt.Resize(320, 844); openTab(TabMore)(g) }},
		{name: "search-button-captain", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 844)
			openTab(TabChat)(g)
			g.sh.LastThreadID = g.st.Captains[0].ID
		}},
		{name: "settings-appearance-narrow", setup: func(g *mobileGallery) {
			g.tt.Resize(320, 844)
			openSettings("appearance", 5000)(g)
		}},
		{name: "settings-models", setup: openFilledSettings("models", 0)},
		{name: "settings-models-end", setup: openFilledSettings("models", 900)},
		{name: "settings-models-sheet", setup: func(g *mobileGallery) {
			openFilledSettings("models", 0)(g)
			perHub(g.sh, newSettingsUI).models.Set(true)
		}},
		{name: "settings-accounts", setup: openFilledSettings("accounts", 0)},
		{name: "settings-accounts-list", setup: openFilledSettings("accounts", 780)},
		{name: "settings-accounts-end", setup: openFilledSettings("accounts", 5000)},
		{name: "settings-usage", setup: openFilledSettings("usage", 0)},
		{name: "settings-usage-end", setup: openFilledSettings("usage", 5000)},
		{name: "settings-instructions", setup: openFilledSettings("instructions", 0)},
		{name: "settings-instructions-held", setup: func(g *mobileGallery) {
			g.st.Preferences.HeldFromSandboxes = []protocol.HeldText{{Name: "Crew prompt", Why: "Line 3 has something that looks like a password or a key."}}
			openFilledSettings("instructions", 300)(g)
		}},
		{name: "settings-instructions-edit", setup: func(g *mobileGallery) {
			perHub(g.sh, pages.NewPages).Settings.CaptainPromptMode.Set(1)
			openFilledSettings("instructions", 380)(g)
		}},
		{name: "settings-profile", setup: openFilledSettings("profile", 0)},
		{name: "settings-threads", setup: openFilledSettings("threads", 0)},
		{name: "settings-git", setup: openFilledSettings("git", 0)},
		{name: "settings-issue-states", setup: openFilledSettings("issue-states", 0)},
		{name: "settings-issue-states-edit", setup: func(g *mobileGallery) {
			ss := perHub(g.sh, pages.NewPages).Settings
			ss.EditingStateID.Set(phoneIssueStates()[1].ID)
			ss.EditingStateName.Set(phoneIssueStates()[1].Name)
			openFilledSettings("issue-states", 5000)(g)
		}},
		{name: "settings-custom-theme", setup: func(g *mobileGallery) {
			openSettings("appearance", 0)(g)
			_ = g.tt.Click("Custom")
			g.settle()
			g.sh.scroll.ScrollTo(0, 420)
		}},
		{name: "settings-background-image", setup: func(g *mobileGallery) {
			g.st.Preferences.BackgroundMode = theme.BgEffectImage
			openSettings("appearance", 5000)(g)
		}},
		{name: "machines-hub", setup: func(g *mobileGallery) {
			g.sh.OpenMachines()
			g.settle()
			g.sh.MachinesScroll.ScrollTo(0, 5000)
		}},
		{name: "machines-empty", fixture: galEmpty, setup: openMachines},
		{name: "hub-pair-sheet", setup: func(g *mobileGallery) {
			g.sh.OpenMachines()
			g.settle()
			g.sh.HubPairSheetOpen = true
		}},
		{name: "settings-projects", setup: openProjects("projects", false)},
		{name: "settings-project", setup: openProjects("projects", true)},
		{name: "settings-project-end", setup: func(g *mobileGallery) {
			openProjects("projects", true)(g)
			g.settle()
			g.sh.scroll.ScrollTo(0, 5000)
		}},
		{name: "settings-project-add", setup: func(g *mobileGallery) {
			openProjects("projects", false)(g)
			g.settle()
			g.sh.addProject()
		}},
		{name: "settings-project-folder-gone", setup: func(g *mobileGallery) {
			g.st.Backend = &folderHub{Backend: g.st.Backend}
			openProjects("projects", true)(g)
		}},
		{name: "settings-project-folder", setup: func(g *mobileGallery) {
			g.st.Backend = &folderHub{Backend: g.st.Backend}
			openProjects("projects", true)(g)
			g.settle()
			g.sh.changeFolder(g.st.Projects[0])
			g.settle()
			g.sh.remotePathSig.Set(newFolder)
		}},
		{name: "settings-import", setup: openProjects("import", false)},
		{name: "settings-shortcuts", setup: func(g *mobileGallery) {
			perHub(g.sh, pages.NewPages).Settings.RebindingAction.Set("tab.new")
			openProjects("shortcuts", false)(g)
		}},
		{name: "new-sandbox", setup: func(g *mobileGallery) {
			ss := perHub(g.sh, pages.NewPages).Settings
			ss.NewSandboxName.Set("review-runner")
			ss.NewSandboxRepoURL.Set("https://github.com/acme/glitched-nova")
			openMachineItem(newSandboxItem)(g)
		}},
		{name: "machine-peer", setup: openMachineItem(machineItem + "host:peer")},
		{name: "machine-sandbox", setup: openMachineItem(sandboxItem + "sbx")},
		{name: "machine-add", setup: openMachineItem(addMachineItem)},
		{name: "machine-boat", setup: openMachineItem(boatItem)},
		{name: "machine-boat-advanced", setup: func(g *mobileGallery) {
			openMachineItem(boatItem)(g)
			g.settle()
			g.tap("Advanced")
		}},
		{name: "machine-boat-email", setup: func(g *mobileGallery) {
			g.st.SandboxProviders = nil
			g.sh.openPage(machinesPage, boatItem)
		}},
		{name: "machine-boat-code", setup: func(g *mobileGallery) {
			g.st.SandboxProviders = nil
			g.sh.openPage(machinesPage, boatItem)
			perHub(g.sh, pages.NewPages).Settings.BoatChallenge.Set(boatauth.NewChallenge(protocol.SandboxOAuthStatusResult{UserCode: "482910", VerificationURI: "https://boat.dev/claim"}))
		}},
		{name: "machine-add-tailscale", setup: func(g *mobileGallery) {
			foundPeers(perHub(g.sh, pages.NewPages))
			openMachineItem(addMachineItem)(g)
			g.settle()
			g.sh.scroll.ScrollTo(0, 5000)
		}},
		{name: "machines-end", setup: func(g *mobileGallery) {
			perHub(g.sh, pages.NewPages).Settings.ExpandedSandboxProvider.Set(protocol.SandboxProviderDocker)
			fillMachines(g.st)
			g.sh.OpenMachines()
			g.settle()
			g.sh.MachinesScroll.ScrollTo(0, 5000)
		}},
		{name: "cli-update-sheet", setup: func(g *mobileGallery) {
			g.st.ApplyCLIUpdates(galCLIUpdates(), false)
			g.settle()
			g.st.ShowCLIUpdatePopup = true
			g.sh.CLIUpdateSheetOpen = true
		}},

		{name: "usage", setup: usageScene(galWidth, 2, false)},
		{name: "usage-many", setup: usageScene(galWidth, 8, false)},
		{name: "usage-many-320", setup: usageScene(320, 8, false)},
		{name: "usage-pooled", setup: usagePooledScene(false)},
		{name: "usage-pooled-sheet", setup: usagePooledScene(true)},
		{name: "usage-none", setup: usageScene(galWidth, 0, true)},
		{name: "usage-sheet", setup: usageScene(galWidth, 2, true)},
		{name: "usage-sheet-many-320", setup: usageScene(320, 8, true)},

		// The phone primitives of style.go in their states.
		{name: "kitchen-sink-controls", view: kitchenSink(sinkControls), setup: func(g *mobileGallery) {
			r, _ := g.tt.Find("Pressed")
			g.tt.FingerDown(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
		}},
		{name: "kitchen-sink-rows", view: kitchenSink(sinkRows)},
		{name: "kitchen-sink-fields", view: kitchenSink(sinkFields), setup: func(g *mobileGallery) {
			r, _ := g.tt.Find("Focused")
			tapRect(g.tt, ui.Rect{X: r.X, Y: r.Y + r.H + LabelGap, W: 200, H: FieldHeight})
		}},
		{name: "kitchen-sink-sheet", view: kitchenSink(sinkSheet)},

		// Questions.
		{name: "confirm-work", setup: deleteWorkScene(galWidth, galHeight)},
		{name: "confirm-work-320", setup: deleteWorkScene(320, 568)},
		{name: "confirm-sandbox", setup: deleteQuestionScene(galWidth, galHeight, askCurrent)},
		{name: "confirm-sandbox-320", setup: deleteQuestionScene(320, 568, askCurrent)},
		{name: "confirm-history-loss", setup: deleteQuestionScene(galWidth, galHeight, askLoss)},
		{name: "confirm-history-loss-320", setup: deleteQuestionScene(320, 568, askLoss)},
	}...)
}

const (
	sinkControls = iota
	sinkRows
	sinkFields
	sinkSheet
)

// kitchenSink returns a view of one page of the phone kitchen sink: every
// primitive of style.go in its states.
func kitchenSink(page int) func() {
	sh := NewShell()
	sh.ensureSignals(nil)
	mode, bucket := ui.NewSignal(0), ui.NewSignal(1)
	empty := ui.NewSignal("")
	url := ui.NewSignal("https://nova-vps.tailnet:3773")
	token := ui.NewSignal("nova_tok_3f9a7c21")
	focused := ui.NewSignal("NOVA-8421")
	query := ui.NewSignal("relay")
	on, sheet := ui.NewSignal(true), ui.NewSignal(true)
	plus := strokeIcon(func(path *ui.Path, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
		path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
	})
	section := func(title string, body func()) {
		ui.Column().Style(style.Width(style.Fill)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: title})
			body()
		})
	}
	row := func(body func()) {
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(body)
	}
	return func() {
		p := theme.Current()
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 24, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				switch page {
				case sinkControls:
					section("Buttons", func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
							Button(nil, ButtonSpec{Variant: ButtonPrimary, Label: "Primary"}).Style(style.Width(style.Fill))
							ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								Button(nil, ButtonSpec{Variant: ButtonPrimary, Label: "Pressed"}).Style(style.Grow(1), style.Basis(0))
								Button(nil, ButtonSpec{Variant: ButtonPrimary, Label: "Connecting…", Loading: true, Disabled: true}).Style(style.Grow(1), style.Basis(0))
							})
							ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								Button(nil, ButtonSpec{Label: "Secondary"}).Style(style.Grow(1), style.Basis(0))
								Button(nil, ButtonSpec{Variant: ButtonTonal, Icon: "sparkles", Label: "Tonal"}).Style(style.Grow(1), style.Basis(0))
							})
							ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								Button(nil, ButtonSpec{Variant: ButtonGhost, Label: "Ghost"}).Style(style.Grow(1), style.Basis(0))
								Button(nil, ButtonSpec{Variant: ButtonDanger, Label: "Danger"}).Style(style.Grow(1), style.Basis(0))
								Button(nil, ButtonSpec{Variant: ButtonDangerFilled, Label: "Delete"}).Style(style.Grow(1), style.Basis(0))
							})
						})
					})
					section("Compact buttons", func() {
						row(func() {
							Button(nil, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: "Update"})
							Button(nil, ButtonSpec{Variant: ButtonTonal, Tone: theme.ToneWarning, Compact: true, Label: "When idle"})
							Button(nil, ButtonSpec{Compact: true, Label: "Copy"})
							Button(nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Show"})
							Button(nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: "Close"})
							Button(nil, ButtonSpec{Compact: true, Icon: "plus", AccessLabel: "Add"})
						})
					})
					section("Segmented", func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
							ui.DynamicOn(mode.Get, func(m int) {
								Segmented("sink-mode", m, []Segment{{Label: "Pair with code"}, {Label: "URL + Token"}}, func(i int) { mode.Set(i) })
							})
							ui.DynamicOn(bucket.Get, func(b int) {
								Segmented("sink-bucket", b, []Segment{
									{Label: "Inbox", Count: "7"}, {Label: "Working", Count: "6"}, {Label: "Snoozed", Count: "2"}, {Label: "Settled", Count: "14"},
								}, func(i int) { bucket.Set(i) })
							})
						})
					})
					section("Choice chips", func() {
						row(func() {
							ChoiceChip(nil, ChoiceChipSpec{Label: "Nova VPS", Selected: true})
							ChoiceChip(nil, ChoiceChipSpec{Label: "gpu-node"})
							ChoiceChip(nil, ChoiceChipSpec{Label: "Anthropic", Leading: func() { theme.ProviderTile("claude", 18) }})
							ChoiceChip(nil, ChoiceChipSpec{Label: "Cloud"})
						})
					})
					section("Chips", func() {
						row(func() {
							Chip(theme.ChipSpec{Tone: theme.ToneAccent, Label: "High"})
							Chip(theme.ChipSpec{Tone: theme.ToneSuccess, Label: "Added"})
							Chip(theme.ChipSpec{Tone: theme.ToneWarning, Label: "Needs you"})
							Chip(theme.ChipSpec{Tone: theme.ToneDanger, Label: "Failed"})
							Chip(theme.ChipSpec{Hue: theme.BoltGlow, Icon: "bolt", Label: "Fast"})
							Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: "12"})
							Chip(theme.ChipSpec{Kind: theme.ChipDot, Tone: theme.ToneInfo, Label: "backend"})
						})
					})
				case sinkRows:
					section("Group", func() {
						Group(func() {
							GroupRow(nil, GroupRowSpec{Leading: func() { IconTile("folder", nil) }, Title: "glitched-nova", Subtitle: "~/code/glitched-nova · main", Chevron: true})
							GroupRow(nil, GroupRowSpec{Leading: func() { theme.ProviderTile("claude", 28) }, Title: "Claude Opus 4.6", Subtitle: "Anthropic", Checked: true})
							GroupRow(nil, GroupRowSpec{Leading: func() { StatusGlyph(StatusNeedsYou) }, Title: "Deploy Captain", Value: "Waiting"})
							GroupRow(nil, GroupRowSpec{Title: "Check for CLI updates", Subtitle: "Check connected machines for provider CLI updates once a day.", Static: true, Trailing: func() { umobile.Switch(on, "Check for CLI updates") }})
							GroupRow(nil, GroupRowSpec{Title: "acme/widget", Subtitle: "Updated 2h ago", Static: true, Trailing: func() {
								Button(nil, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: "Clone"})
							}})
						})
					})
					section("Status glyphs and floating button", func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Center)).Children(func() {
							for s := StatusIdle; s <= StatusFailed; s++ {
								StatusGlyph(s)
							}
							ui.Box().Style(style.Grow(1))
							FloatingButton("New thread", plus)
						})
					})
					section("Type", func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
							Label(LargeTitle, "LargeTitle 28", style.Color{})
							Label(SheetTitle, "SheetTitle 20", style.Color{})
							Label(NavTitle, "NavTitle 17", style.Color{})
							Label(RowTitle, "RowTitle 16", style.Color{})
							Label(Body, "Body 15: descriptions and running text", style.Color{})
							Label(Meta, "Meta 13: meta lines", style.Color{})
							Label(MetaStrong, "MetaStrong 13: chips and compact buttons", style.Color{})
							Label(Caption, "Caption 12: section labels", style.Color{})
							Label(Mono, "Mono 13.5: brew upgrade nova", style.Color{})
						})
					})
				case sinkFields:
					section("Fields", func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(16)).Children(func() {
							Field("sink-empty", empty, FieldSpec{Label: "Hub name (optional)"}).Placeholder("My hub")
							Field("sink-url", url, FieldSpec{Label: "Hub URL"})
							Field("sink-focused", focused, FieldSpec{Label: "Focused"})
							Field("sink-token", token, FieldSpec{Label: "Access token", Trailing: func() {
								Button(nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Show"})
							}}).Password(true)
							Field("sink-search", query, FieldSpec{
								Leading: func() { theme.Icon("magnifyingglass", 18, p.TextMuted) },
								Trailing: func() {
									Button(nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear"})
								},
							}).Placeholder("Search threads")
						})
					})
					section("Notices", func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
							Notice(theme.ToneDanger, "Enter your NOVA-XXXX-XXXX pairing code.")
							Notice(theme.ToneWarning, "Runs are active on this server. Schedule the update for when it is idle.")
							Notice(theme.ToneSuccess, "Connected to Nova VPS.")
						})
					})
				case sinkSheet:
					EmptyState(theme.EmptyStateSpec{
						Icon:  "bubble.left.and.bubble.right",
						Title: "Inbox zero",
						Body:  "Nothing needs you. Start a thread and it shows up here.",
						Action: func() {
							Button(nil, ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Start a thread"})
						},
					})
				}
			})
		})
		if page == sinkSheet {
			Sheet(sh, sheet, SheetSpec{Detents: []float32{0.46}, Title: "Snooze thread", Subtitle: "It comes back to your inbox at the time you pick."}, func() {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, ScreenMargin, 16, ScreenMargin), style.Gap(16)).Children(func() {
					Group(func() {
						GroupRow(nil, GroupRowSpec{Title: "Later today", Value: "6:00 PM"})
						GroupRow(nil, GroupRowSpec{Title: "Tomorrow", Value: "9:00 AM", Checked: true})
					})
					ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
						Button(nil, ButtonSpec{Variant: ButtonGhost, Label: "Cancel"}).Style(style.Grow(1), style.Basis(0))
						Button(nil, ButtonSpec{Variant: ButtonPrimary, Label: "Snooze"}).Style(style.Grow(1), style.Basis(0))
					})
				})
			})
		}
	}
}

// TestMobileUIGallery renders every scene in dark and light to
// $NOVA_MOBILE_UI_GALLERY/<nn>-<scene>-<dark|light>.png. Run it through
// scripts/mobile-ui-gallery.sh.
func TestMobileUIGallery(t *testing.T) {
	outDir := os.Getenv(mobileGalleryEnv)
	if outDir == "" {
		t.Skip("set " + mobileGalleryEnv + "=<dir> to render the mobile UI gallery")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Local = time.UTC

	only := os.Getenv(mobileGalleryEnv + "_ONLY")
	for i, sc := range mobileGalleryScenes() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		for _, mode := range []string{"dark", "light"} {
			name := fmt.Sprintf("%02d-%s-%s.png", i+1, sc.name, mode)
			t.Run(strings.TrimSuffix(name, ".png"), func(t *testing.T) {
				g := newMobileGallery(t, sc.fixture, mode == "dark", sc.view)
				if sc.setup != nil {
					sc.setup(g)
				}
				g.settle()
				g.write(filepath.Join(outDir, name))
			})
		}
	}
}

func newMobileGallery(t *testing.T, fx galFixture, dark bool, view func()) *mobileGallery {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := state.NewAppState(be)
	st.Hubs = hubs
	st.Sound.SetMuted(true)
	switch fx {
	case galFull:
		galSeed(st, be, hubs)
	case galEmpty:
		galConnect(st, hubs)
	case galOnboarding:
		// The active profile is the default local hub, which is offline, so
		// onboarding shows and lists the other saved hub. A remote active
		// profile would skip onboarding.
		hubs.saved = []state.HubProfileView{state.DefaultLocalHubProfile(), galSavedHubs()[1]}
		hubs.saved[0].Active = true
		st.ActiveHub = state.DefaultLocalHubProfile()
		st.Connection = state.ConnDisconnected
		st.SetProviders(galProviders())
	}
	st.ThemeMode = map[bool]string{true: "dark", false: "light"}[dark]
	st.DarkMode = dark

	sh := NewShell()
	// Machines data is already in the fixture; skip the fetch so an empty
	// fixture stays empty.
	sh.MachinesFetched = true
	// The fixture is what the hub has: its empty answer must not clear it.
	for id := range st.ActiveMessages {
		messagesLoaded(st, sh, id)
	}

	root := func() { RootView(st, sh) }
	if view != nil {
		root = func() {
			c := ui.Current()
			_ = theme.ApplyThemeWithOverrides(dark, theme.Overrides{})
			canvasFn := func() style.Color { return theme.Current().Canvas }
			c.Root().Style(style.Background(canvasFn))
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(canvasFn)).Children(func() { view() })
		}
	}
	tt := ui.NewTester(root, galWidth, galHeight)
	t.Cleanup(tt.Close)
	tt.SetInsets(47, 0, 34, 0)
	tt.SetScale(galScale)
	tt.SetDark(dark)
	g := &mobileGallery{t: t, st: st, sh: sh, be: be, hubs: hubs, tt: tt}
	g.settle()
	return g
}

// settle runs frames until backend callbacks land and sheet, toast, and
// scroll animations finish. Backend calls finish on goroutines, so give them
// real time too.
func (g *mobileGallery) settle() {
	g.sh.Sync()
	g.st.Notify()
	for range 6 {
		g.tt.Frame()
		time.Sleep(5 * time.Millisecond)
		g.tt.Advance(250 * time.Millisecond)
	}
	g.tt.Frame()
}

func (g *mobileGallery) tap(label string) {
	g.t.Helper()
	r, ok := g.tt.Find(label)
	if !ok {
		g.t.Fatalf("no element %q; texts=%q", label, g.tt.Texts())
	}
	tapRect(g.tt, r)
}

// scrollTo scrolls the first text starting with prefix to just under the top
// bar. It works for any scroll view tracked by sc. A list makes only the rows
// in view, so it looks for the text a screen at a time.
func (g *mobileGallery) scrollTo(sc *ui.ScrollState, prefix string) {
	g.t.Helper()
	g.settle()
	for {
		for _, s := range g.tt.Texts() {
			if !strings.HasPrefix(s, prefix) {
				continue
			}
			r, ok := g.tt.Find(s)
			if !ok {
				continue
			}
			const top = 47 + 56 // status bar inset + top bar
			sc.ScrollTo(0, max(sc.Y()+r.Y-top-8, 0))
			return
		}
		y := sc.Y()
		sc.ScrollTo(0, y+galHeight/2)
		g.settle()
		if sc.Y() <= y {
			g.t.Fatalf("no text with prefix %q; texts=%q", prefix, g.tt.Texts())
		}
	}
}

func (g *mobileGallery) write(path string) {
	g.t.Helper()
	f, err := os.Create(path)
	if err != nil {
		g.t.Fatal(err)
	}
	defer f.Close()
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(f, g.tt.Image()); err != nil {
		g.t.Fatal(err)
	}
}

// seedGalContext gives the chat a full context and an account at its limit.
func seedGalContext(g *mobileGallery) {
	g.st.UpdateThreadCopies(galChat, func(th *protocol.Thread) {
		th.ContextUsage = &protocol.ContextUsage{UsedTokens: 141_000, LimitTokens: 200_000, PercentUsed: 70.5, CompactAtTokens: 167_000, Segments: []protocol.ContextSegment{
			{ID: "system_prompt", Label: "System prompt", Tokens: 3_100}, {ID: "tools", Label: "Tools", Tokens: 14_800},
			{ID: "tool_calls", Label: "Tool calls & results", Tokens: 81_000}, {ID: "messages", Label: "Messages", Tokens: 42_100},
		}}
	})
	reset, full := time.Now().Add(2*time.Hour), 100.0
	th, _ := g.st.FindThread(galChat)
	g.st.SetRateLimits([]protocol.ProviderRateLimits{{HostID: th.HostID, ProviderID: th.ProviderID,
		Windows: []protocol.RateLimitWindow{{ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)", WindowDurationMins: 300, UsedPercent: &full, ResetsAt: &reset, Status: protocol.RateLimitStatusRejected}}}})
}

// unansweredScene is a new chat on a machine that didn't tell the hub its
// projects, or the sheet of projects over it.
func unansweredScene(w, h float32, sheet bool) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		newChatScene(w, h)(g)
		id := "host-gal-gpu"
		g.st.ShowProjects(g.st.StartProjectRead(), protocol.ProjectListResult{Projects: g.st.ProjectsForHost(""), Answered: []string{}})
		g.sh.DraftHostID, g.sh.DraftProjectID = id, ""
		if sheet {
			g.sh.ProjectSheetOpen = true
			g.sh.projectSheetSig.Set(true)
		}
		g.st.Touch(state.DomainData)
	}
}

// disabledScene is that sheet once the picked machine was disabled.
func disabledScene(w, h float32) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		unansweredScene(w, h, true)(g)
		h, _ := g.st.HostByID("host-gal-gpu")
		h.Enabled = false
		g.st.UpsertHost(*h)
	}
}

func galLongToast(g *mobileGallery) {
	g.st.PushToast(state.ToastError, "Clone failed", "fatal: unable to access 'https://github.com/octocat/hello-world.git/': Could not resolve host github.com. Check the network of the machine that clones the repository, and then try again.")
}

func galGitHubProblem(g *mobileGallery) {
	g.st.UpsertHost(protocol.Host{ID: "sbx", Name: "build", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline,
		Capabilities: []string{"git"},
		Sandbox:      &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "build", SandboxState: "running"}})
	g.be.githubAccess = protocol.SandboxGitHubAccess{State: protocol.GitHubAccessSignedOut, Message: "gh isn't signed in on laptop.", Fix: `Run "gh auth login" in a terminal there.`}
	g.st.UpsertThread(protocol.Thread{ID: galChat, Title: "Build", HostID: "sbx", Status: protocol.ThreadStatusIdle, UpdatedAt: time.Now()})
	openChat(galChat)(g)
}

func galLongOptions(g *mobileGallery) {
	q := &g.st.ActiveRequests[galClarify][0].Questions[0]
	q.Options[0].Description = "Covers the list of a project in the order that it shows. It takes about 90 MB more, and each write of a thread updates it too, so a busy hub writes a little slower."
	q.Options[1].Description = "Smaller, but the list still has to be sorted."
	openChat(galClarify)(g)
}

const galleryPlan = "## Wrap long code lines\n\nThe chat cuts off code that is wider than the column. Lines should wrap up to 200 columns and scroll beyond that.\n\n### Steps\n\n1. Add `WrapCode` to `markdown.Options`, on by default.\n2. In `code.go`, measure the longest line first: Wrap up to 200 columns, scroll beyond.\n3. Keep the line numbers beside the first row of a wrapped line.\n\n### Checks\n\n- `go test ./internal/ui/markdown`\n- Pictures of a wide block, light and dark"

// planScene has the agent of a thread hand in a plan, answered with decision
// and note.
func planScene(decision, note string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		tid := galChat
		meta, _ := json.Marshal(protocol.PlanCall{Plan: galleryPlan, Decision: decision, Note: note})
		phase := protocol.TurnPhaseRunning
		for i := range g.st.Hosts {
			g.st.Hosts[i].Capabilities = append(g.st.Hosts[i].Capabilities, protocol.CapabilityPlanAccess)
		}
		g.st.ActiveRequests[tid] = nil
		if decision == "" {
			g.st.ActiveRequests[tid] = []protocol.RuntimeRequest{{ID: "req-plan", ThreadID: tid, ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: galleryPlan, RawInput: true, OnceOnly: true}}
		} else {
			phase = protocol.TurnPhaseDone
		}
		msgs := g.st.ActiveMessages[tid]
		last := &msgs[len(msgs)-1]
		last.Text = "I have read the code. This is the plan."
		g.st.ActiveTurnItems[tid] = append(g.st.ActiveTurnItems[tid], protocol.TurnItem{ID: "ti-plan", ThreadID: tid, ToolCallID: "call-plan", Kind: protocol.TurnItemToolCall, Phase: phase, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: last.CreatedAt.Add(time.Second)})
		openChat(tid)(g)
	}
}

// answersScene has the user answer or dismiss questions of the agent.
func answersScene(dismissed bool) func(*mobileGallery) {
	return func(g *mobileGallery) {
		tid := galChat
		asked := protocol.AskedCall{Dismissed: dismissed, Asked: []protocol.AskedQuestion{{Question: "Which index should the sidebar use?"}, {Question: "What else belongs in this change?"}}}
		if !dismissed {
			asked.Asked[0].Answers = []string{"Partial index on active threads"}
			asked.Asked[1].Answers = []string{"A test with 5,000 threads", "Keep the old index until the next release, so that a hub can go back"}
		}
		meta, _ := json.Marshal(asked)
		g.st.ActiveRequests[tid] = nil
		msgs := g.st.ActiveMessages[tid]
		last := &msgs[len(msgs)-1]
		last.Text = "I have read the code. Two things are for you to decide."
		g.st.ActiveTurnItems[tid] = append(g.st.ActiveTurnItems[tid], protocol.TurnItem{ID: "ti-ask", ThreadID: tid, Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseDone, ToolName: protocol.ToolAskUser, Meta: meta, CreatedAt: last.CreatedAt.Add(time.Second)})
		openChat(tid)(g)
	}
}
