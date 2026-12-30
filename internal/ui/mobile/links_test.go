package mobile

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A link in a chat opens the page that it opens on the desktop, and Back leads
// to the chat again.
func TestPhoneLinksInAChat(t *testing.T) {
	for _, tc := range []struct {
		link  string
		tab   int
		page  PageRef
		issue string
		stays bool // the way back is the tab's own
	}{
		{link: "nova://issue/i-1", tab: TabIssues, issue: "i-1"},
		{link: "nova://issue/CAP-7", tab: TabIssues, issue: "CAP-7"},
		{link: "nova://issues", tab: TabIssues, stays: true},
		{link: "nova://automations", tab: TabMore, page: PageRef{Key: automationsPage}},
		{link: "nova://automation/a-1", tab: TabMore, page: PageRef{automationsPage, "a-1"}},
		{link: "nova://skills", tab: TabMore, page: PageRef{Key: explorePage}},
		{link: "nova://mcp", tab: TabMore, page: PageRef{Key: explorePage}},
		{link: "nova://settings/git", tab: TabMore, page: PageRef{Key: settingsPage("git")}},
		{link: "nova://settings", tab: TabMore, page: PageRef{Key: settingsPage("general")}},
		{link: "nova://settings/no-such-section", tab: TabMore, stays: true},
		{link: "nova://memory", tab: TabMore, page: PageRef{Key: memoryPage}},
		{link: "nova://drive/one/notes/a.md", tab: TabMore, page: PageRef{drivePage, "one//notes/a.md"}},
		{link: "nova://pull/unknown", tab: TabMore, page: PageRef{Key: pullsPage}},
	} {
		t.Run(tc.link, func(t *testing.T) {
			st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
			st.Issues = []protocol.Issue{{ID: "i-1", Title: "One issue"}}
			st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "See [the target](" + tc.link + ").", CreatedAt: time.Unix(1, 0)}}
			sh := NewShell()
			messagesLoaded(st, sh, "th-1")
			sh.openThread(st, "th-1")
			tt := newPhoneTester(t, st, sh)
			a, ok := tt.AccessByRole(ui.RoleLink, "the target")
			if !ok {
				t.Fatal("no link in the chat")
			}
			tt.ClickAt(a.Bounds.Center())
			advanceFrames(tt, 300*time.Millisecond)
			if sh.ActiveTab != tc.tab || sh.Page != tc.page || sh.issues.open.Peek() != tc.issue || sh.ActiveThreadID != "" {
				t.Fatalf("led to tab %d, page %+v, issue %q, thread %q", sh.ActiveTab, sh.Page, sh.issues.open.Peek(), sh.ActiveThreadID)
			}
			if tc.link == "nova://mcp" && perHub(sh, newExploreUI).tab.Peek() != exploreServers {
				t.Error("the link to the MCP servers shows the skills")
			}
			if tc.stays {
				return
			}
			back(tt)
			if sh.ActiveThreadID != "th-1" {
				t.Errorf("Back led to tab %d, page %+v", sh.ActiveTab, sh.Page)
			}
		})
	}
}

// The levels are those of the provider, as on the desktop.
func TestPhoneEffortLevelsOfTheProvider(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Providers[0].Capabilities.EffortLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	st.Threads[0].Effort = protocol.EffortXHigh
	st.Touch(state.DomainData)
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.openThread(st, "th-1")
	tt := newPhoneTester(t, st, sh)
	tapByLabel(t, tt, "Model Claude Sonnet 4.5 · Extra high")
	advanceFrames(tt, 700*time.Millisecond)

	shown := func() (levels []string, selected string) {
		for _, a := range tt.AccessAll() {
			if slices.Contains([]string{"Minimal", "Low", "Medium", "High", "Extra high", "Max"}, a.Name) && a.Focusable {
				levels = append(levels, a.Name)
				if a.Selected || a.Checked {
					selected = a.Name
				}
			}
		}
		return levels, selected
	}
	if levels, selected := shown(); !slices.Equal(levels, []string{"Minimal", "Low", "Medium", "High", "Extra high", "Max"}) || selected != "Extra high" {
		t.Fatalf("levels %q, selected %q", levels, selected)
	}
	tapByLabel(t, tt, "Minimal")
	advanceFrames(tt, 300*time.Millisecond)
	if _, selected := shown(); selected != "Minimal" || st.Threads[0].Effort != protocol.EffortMinimal {
		t.Errorf("selected %q, the thread has %q", selected, st.Threads[0].Effort)
	}
}

func openProjectSheet(t *testing.T, st *state.AppState, thread string) (*Shell, *ui.Tester) {
	t.Helper()
	sh := NewShell()
	messagesLoaded(st, sh, thread)
	sh.openThread(st, thread)
	tt := newPhoneTester(t, st, sh)
	sh.ProjectSheetOpen = true
	sh.projectSheetSig.Set(true)
	advanceFrames(tt, time.Second)
	return sh, tt
}

// "Project & host" in a chat moves its thread, as its menu does.
func TestPhoneProjectSheetMovesTheThread(t *testing.T) {
	updates := func(be *mockMobileBackend) []protocol.ThreadUpdateParams {
		be.mu.Lock()
		defer be.mu.Unlock()
		return slices.Clone(be.updated)
	}
	t.Run("scratch", func(t *testing.T) {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		sh, tt := openProjectSheet(t, st, "th-1")
		tapByLabel(t, tt, "Scratch workspace, Run without attaching a project directory")
		advanceFrames(tt, 600*time.Millisecond)
		up := updates(be)
		if len(up) != 1 || up[0].ID != "th-1" || up[0].ProjectID == nil || *up[0].ProjectID != "" || up[0].WorktreeMode == nil || *up[0].WorktreeMode != "scratch" {
			t.Fatalf("asked the hub for %+v", up)
		}
		if sh.ProjectSheetOpen {
			t.Error("the sheet is still open")
		}
	})
	t.Run("project", func(t *testing.T) {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "other", RootPath: "/srv/other", DefaultBranch: "trunk"})
		_, tt := openProjectSheet(t, st, "th-1")
		tapByLabel(t, tt, "other, /srv/other")
		advanceFrames(tt, 600*time.Millisecond)
		if up := updates(be); len(up) != 0 {
			t.Fatalf("asked the hub before the folder was chosen: %+v", up)
		}
		tapByLabel(t, tt, "New worktree")
		advanceFrames(tt, 600*time.Millisecond)
		up := updates(be)
		if len(up) != 1 || *up[0].ProjectID != "proj-2" || *up[0].WorktreeMode != "worktree" || *up[0].BaseBranch != "trunk" {
			t.Fatalf("asked the hub for %+v", up)
		}
	})
	t.Run("a project that was added before", func(t *testing.T) {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "other", RootPath: "/srv/other"})
		sh, tt := openProjectSheet(t, st, "th-1")
		attachDiscoveredCheckout(st, sh, &st.Threads[0], "", protocol.CheckoutInfo{Path: "/srv/other"})
		advanceFrames(tt, 600*time.Millisecond)
		if up := updates(be); len(up) != 0 || !tt.HasText("New worktree") {
			t.Fatalf("asked the hub for %+v; shows %q", up, tt.Texts())
		}
	})
	t.Run("a new one", func(t *testing.T) {
		for _, closed := range []bool{false, true} {
			be := &mockMobileBackend{}
			st := seededAppState(be, &mockMobileHubs{})
			sh, tt := openProjectSheet(t, st, "th-1")
			session := sh.startProjectAction(st, "acme/new")
			if closed {
				sh.projectSheetSig.Set(false)
				advanceFrames(tt, 600*time.Millisecond)
			}
			sh.endProjectAction(st, session, nil)
			upsertAndSelectProject(st, sh, &st.Threads[0], protocol.Project{ID: "new", Name: "New one", RootPath: "/srv/new"}, session, false, state.ProjectSetupOutcome{})
			advanceFrames(tt, 600*time.Millisecond)
			if up := updates(be); len(up) != 0 || tt.HasText("New worktree") == closed {
				t.Errorf("closed %v: asked the hub for %+v; shows %q", closed, up, tt.Texts())
			}
		}
	})
	t.Run("a new one for the next chat", func(t *testing.T) {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		sh, tt := openProjectSheet(t, st, "")
		was, session := sh.DraftProjectID, sh.startProjectAction(st, "acme/new")
		sh.projectSheetSig.Set(false)
		advanceFrames(tt, 600*time.Millisecond)
		sh.endProjectAction(st, session, nil)
		upsertAndSelectProject(st, sh, nil, protocol.Project{ID: "new", Name: "New one"}, session, false, state.ProjectSetupOutcome{})
		if sh.DraftProjectID != was {
			t.Errorf("the closed sheet put the next chat in %q", sh.DraftProjectID)
		}
	})
	t.Run("host", func(t *testing.T) {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		st.Hosts = append(st.Hosts, protocol.Host{ID: "gpu", Name: "GPU box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true})
		sh, tt := openProjectSheet(t, st, "th-1")
		draft := sh.DraftHostID
		tapByLabel(t, tt, "Prod VPS, Move to Machine / Sandbox")
		advanceFrames(tt, 600*time.Millisecond)
		if pg := sh.threadMenu.page.Peek(); !sh.threadMenu.open.Peek() || pg.title != "Move to Machine / Sandbox" || !slices.ContainsFunc(pg.rows, func(r threadMenuRow) bool { return r.key == "host-gpu" }) {
			t.Fatalf("the menu shows %+v", pg)
		}
		if sh.DraftHostID != draft {
			t.Errorf("the next new thread runs on %q", sh.DraftHostID)
		}
	})
	t.Run("captain", func(t *testing.T) {
		st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
		st.Captains[0].ProjectID = "proj-1"
		_, tt := openProjectSheet(t, st, "cap-1")
		if tt.HasText("Scratch workspace") || tt.HasText("Move to Machine / Sandbox") || !tt.HasText("capy-swarm") {
			t.Errorf("shows %q", tt.Texts())
		}
	})
	t.Run("a Captain's project", func(t *testing.T) {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "other", RootPath: "/srv/other", DefaultBranch: "trunk"})
		sh, tt := openProjectSheet(t, st, "cap-1")
		tapByLabel(t, tt, "other, /srv/other")
		advanceFrames(tt, 600*time.Millisecond)
		if up := updates(be); len(up) != 0 {
			t.Fatalf("asked the hub before the folder was chosen: %+v", up)
		}
		tapByLabel(t, tt, "Current checkout")
		advanceFrames(tt, 600*time.Millisecond)
		if up := updates(be); len(up) != 1 || up[0].ID != "cap-1" || *up[0].ProjectID != "proj-2" || *up[0].WorktreeMode != "checkout" {
			t.Fatalf("asked the hub for %+v", up)
		}
		// Its menu offers it too, as on the desktop.
		sh.openThreadMenu(st, "cap-1")
		advanceFrames(tt, 600*time.Millisecond)
		if !tt.HasText("Move to Project") || !tt.HasText("Rename…") {
			t.Errorf("the menu shows %q", tt.Texts())
		}
	})
}

// A thread on the hub without a project shows so, whatever is picked for the
// next new thread.
func TestPhoneThreadShowsItsOwnPlace(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.Threads[0].ProjectID, st.Threads[0].HostID = "", ""
	sh := NewShell()
	sh.DraftProjectID, sh.DraftHostID = "proj-1", "elsewhere"
	if _, _, _, _, _, host, project := activeComposerConfig(st, sh, &st.Threads[0]); host != "" || project != "" {
		t.Errorf("host %q, project %q", host, project)
	}
}

func TestPhonePullOpensOnGitHub(t *testing.T) {
	hub, st, sh, tt := pullsPhone(t)
	hub.pulls[1].URL = "https://github.com/owner/repo/pull/42"
	st.Pulls[1].URL = hub.pulls[1].URL
	pr := &st.Pulls[1]
	st.Touch(state.DomainData)
	sh.openPage(pullsPage, pr.ID)
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "Open on GitHub")
	if got := tt.OpenedURLs(); !slices.Equal(got, []string{pr.URL}) {
		t.Errorf("opened %q", got)
	}
	pr.URL = "mailto:someone@example.com"
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantNoTexts(t, tt, "Open on GitHub")
}

// A link names an issue by its code too, also before the issues are read.
func TestPhoneLinkToAnIssueByItsCode(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.IssueStates = nil // not read yet
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)
	if !sh.OpenLink(st, "nova://issue/CAP-7") {
		t.Fatal("the link was not followed")
	}
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Loading issues…")
	st.IssueStates = []protocol.IssueState{{ID: "todo", Name: "Todo"}} // they come on their own
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Loading issues…")
	st.Issues = []protocol.Issue{{ID: "i-7", Code: "CAP-7", Title: "Keep drafts"}}
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantTexts(t, tt, "Keep drafts")
	wantNoTexts(t, tt, "This issue is gone")
	back(tt)
	wantNoTexts(t, tt, "Keep drafts", "This issue is gone")
}

// What a link opens only reads from the hub.
func TestPhoneLinksOnlyRead(t *testing.T) {
	reads := []string{"automation.runs", "drive.read", "drive.tree", "drive.versions", "host.list", "issue.comments", "pool.status", "pr.checks", "pr.comments", "pr.get", "provider.rateLimits", "push.status", "sandbox.githubAccess", "sandbox.list", "sandbox.providers"}
	for _, link := range []string{"nova://issue/i-1", "nova://issues", "nova://pulls", "nova://pull/p-1", "nova://drive", "nova://drive/one/a.md", "nova://automations", "nova://automation/a-1", "nova://memory", "nova://skills", "nova://mcp", "nova://threads",
		"nova://settings/general", "nova://settings/appearance", "nova://settings/profile", "nova://settings/notifications", "nova://settings/models", "nova://settings/accounts", "nova://settings/devices", "nova://settings/instructions", "nova://settings/threads", "nova://settings/git", "nova://settings/issue-states", "nova://settings/usage", "nova://settings/projects"} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Issues = []protocol.Issue{{ID: "i-1", Code: "CAP-1", Title: "One"}}
		st.Pulls = []protocol.PullRequest{{ID: "p-1", Number: 1, Title: "One"}}
		st.Automations = []protocol.Automation{{ID: "a-1", Name: "One", Enabled: true}}
		sh := NewShell()
		tt := newPhoneTester(t, st, sh)
		hub := st.ActiveHub.ID
		be.mu.Lock()
		be.rpcCalls = nil
		be.mu.Unlock()
		if !sh.OpenLink(st, link) {
			t.Errorf("%s was not followed", link)
		}
		advanceFrames(tt, 300*time.Millisecond)
		be.mu.Lock()
		for _, c := range be.rpcCalls {
			if !slices.Contains(reads, c.Method) {
				t.Errorf("%s asked the hub for %s", link, c.Method)
			}
		}
		if len(be.sent)+len(be.created)+len(be.updated)+len(be.resolved)+len(be.archived)+len(be.stopped)+len(be.prefsUpdated)+len(be.createdProjects)+len(be.cliUpdateReq) != 0 || st.ActiveHub.ID != hub || st.Modal != nil {
			t.Errorf("%s did more than open a page", link)
		}
		be.mu.Unlock()
	}
}
