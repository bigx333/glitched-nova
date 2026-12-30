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
		{link: "nova://issues", tab: TabIssues, stays: true},
		{link: "nova://automations", tab: TabMore, page: PageRef{Key: automationsPage}},
		{link: "nova://automation/a-1", tab: TabMore, page: PageRef{automationsPage, "a-1"}},
		{link: "nova://skills", tab: TabMore, page: PageRef{Key: explorePage}},
		{link: "nova://mcp", tab: TabMore, page: PageRef{Key: explorePage}},
		{link: "nova://settings/git", tab: TabMore, page: PageRef{Key: settingsPage("git")}},
		{link: "nova://settings", tab: TabMore, page: PageRef{Key: settingsPage("general")}},
		{link: "nova://settings/no-such-section", tab: TabMore, stays: true},
		{link: "nova://memory", tab: TabMore, page: PageRef{Key: memoryPage}},
		{link: "nova://drive/one/notes/a.md", tab: TabMore, page: PageRef{drivePage, "one/notes"}},
		{link: "nova://pull/unknown", tab: TabMore, page: PageRef{Key: pullsPage}},
	} {
		t.Run(tc.link, func(t *testing.T) {
			st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
			st.Issues = []protocol.Issue{{ID: "i-1", Title: "One issue"}}
			st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "See [the target](" + tc.link + ").", CreatedAt: time.Unix(1, 0)}}
			sh := NewShell()
			messagesLoaded(st, sh, "th-1")
			sh.openThread(st, "th-1")
			tt := newPhoneTester(st, sh)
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
	tt := newPhoneTester(st, sh)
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
	tt := newPhoneTester(st, sh)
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
	pr.URL = ""
	st.Touch(state.DomainData)
	advanceFrames(tt, 300*time.Millisecond)
	wantNoTexts(t, tt, "Open on GitHub")
}
