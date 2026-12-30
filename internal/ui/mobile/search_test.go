package mobile

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

func searchPhone(t *testing.T) (*state.AppState, *Shell, *ui.Tester) {
	st, sh, tt := navPhone(t)
	st.IssueStates = phoneIssueStates()
	st.Issues = []protocol.Issue{{ID: "i1", Code: "ENG-7", Title: "Quokka leaks", StateID: st.IssueStates[0].ID}}
	st.Pulls = []protocol.PullRequest{{ID: "p1", Number: 12, Title: "Feed the wombat", RepoFullName: "o/r"}}
	st.Touch(state.DomainData)
	return st, sh, tt
}

func search(t *testing.T, tt *ui.Tester, query string) {
	t.Helper()
	tapByLabel(t, tt, "Search")
	advanceFrames(tt, 300*time.Millisecond)
	tt.Type(query) // the field has the keyboard
	advanceFrames(tt, 300*time.Millisecond)
}

func query(sh *Shell) string { return perHub(sh, newSearchUI).query.Peek() }

// everyResult is all that the desktop's palette can show, also in a thread and
// beyond the number of results that it lists.
func everyResult(st *state.AppState) []shell.PaletteItem {
	var all []shell.PaletteItem
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "n1"})
	for _, q := range []string{"", "a"} {
		shell.PaletteItems(st, q, func(it shell.PaletteItem) bool {
			if !slices.ContainsFunc(all, func(o shell.PaletteItem) bool { return o.ID == it.ID }) {
				all = append(all, it)
			}
			return false
		})
	}
	return all
}

// A new action, page or setting of the desktop's palette fails this until the
// phone opens it or says why not.
func TestSearchOpensWhatTheDesktopFindsOrExplains(t *testing.T) {
	st, sh, _ := searchPhone(t)
	all := everyResult(st)
	if len(all) < 60 {
		t.Fatalf("only %d results", len(all))
	}
	for _, it := range all {
		page := string(it.Route.Kind)
		if it.Route.Kind == state.RouteSettings {
			page = settingsPage(it.Route.Section)
		}
		opens, why := sh.resultOpener(st, it) != nil, searchOmits[it.ID]+notOnPhone[page]
		if it.Route.Kind == state.RouteDrive && it.Route.Section != "" {
			why = "" // these are pages of their own here
		}
		if opens == (why != "") {
			t.Errorf("%s (%s): opens %v, but the reason it is missing is %q", it.ID, it.Title, opens, why)
		}
	}
	for id := range searchOmits {
		if !slices.ContainsFunc(all, func(it shell.PaletteItem) bool { return it.ID == id }) {
			t.Errorf("%s is no result of the desktop", id)
		}
	}
}

func TestSearchFromEveryTabAndBack(t *testing.T) {
	st, sh, tt := searchPhone(t)
	sh.LastThreadID = "n3"
	for _, tab := range []int{TabInbox, TabChat, TabAgents, TabIssues, TabMore} {
		for _, c := range []struct {
			query, result string
			there         func() bool
		}{
			{"Chat 17", "thr-n17", func() bool { return sh.ActiveThreadID == "n17" }},
			{"quokka", "iss-i1", func() bool { return sh.ActiveTab == TabIssues && sh.issues.open.Peek() == "i1" }},
			{"wombat", "pr-p1", func() bool { return sh.Page == PageRef{pullsPage, "p1"} }},
			{"automations", "nav-automations", func() bool { return sh.Page == PageRef{Key: automationsPage} }},
			{"drive mcp", "nav-drive-mcp", func() bool {
				return sh.Page == PageRef{Key: explorePage} && perHub(sh, newExploreUI).tab.Peek() == exploreServers
			}},
			{"completion chime", "set-notifications-completion-sound", func() bool { return sh.Page == PageRef{Key: settingsPage("notifications")} }},
			{"Fix README.md", "quick-new-thread", func() bool { return sh.ComposingNew && strings.HasPrefix(sh.DraftText, "Fix README.md") }},
			{"> add project", "act-add-project", func() bool { return sh.ComposingNew && sh.ProjectSheetOpen }},
		} {
			sh.openTab(tab)
			advanceFrames(tt, 300*time.Millisecond)
			search(t, tt, c.query)
			if query(sh) != c.query {
				t.Fatalf("tab %d: typed %q, the search has %q", tab, c.query, query(sh))
			}
			items := shell.PaletteItems(st, c.query, func(it shell.PaletteItem) bool { return sh.resultOpener(st, it) != nil })
			i := slices.IndexFunc(items, func(it shell.PaletteItem) bool { return it.ID == c.result })
			if i < 0 {
				t.Fatalf("%q doesn't find %s", c.query, c.result)
			}
			label := items[i].Title
			if items[i].Subtitle != "" {
				label += ", " + items[i].Subtitle
			}
			tt.Resize(390, 4000)
			tt.Frame()
			tapByLabel(t, tt, label)
			tt.Resize(390, 844)
			advanceFrames(tt, 300*time.Millisecond)
			if !c.there() {
				t.Fatalf("tab %d: %s led to tab %d, page %+v, chat %q", tab, c.result, sh.ActiveTab, sh.Page, sh.ActiveThreadID)
			}
			sh.ProjectSheetOpen = false
			sh.projectSheetSig.Set(false)
			advanceFrames(tt, 600*time.Millisecond)
			back(tt)
			if sh.Page.Key != searchPage || query(sh) != c.query || sh.ActiveThreadID != "" || sh.ComposingNew {
				t.Fatalf("tab %d: back from %s led to %+v with %q", tab, c.result, sh.Page, query(sh))
			}
			back(tt)
			if sh.ActiveTab != tab || sh.Page != (PageRef{}) || len(sh.trail) != 0 {
				t.Fatalf("back from the search led to tab %d, %+v", sh.ActiveTab, sh.Page)
			}
		}
	}
}

// The results come back at the place where they were left.
func TestSearchKeepsItsPlace(t *testing.T) {
	st, sh, tt := searchPhone(t)
	tt.Frame()
	search(t, tt, "Chat")
	sh.scroll.ScrollTo(0, 400)
	advanceFrames(tt, 300*time.Millisecond)
	y := sh.scroll.Y()
	sh.openThread(st, "n9")
	advanceFrames(tt, 300*time.Millisecond)
	back(tt)
	if y < 300 || sh.scroll.Y() != y {
		t.Fatalf("left at %v, back at %v", y, sh.scroll.Y())
	}
	perHub(sh, newSearchUI).query.Set("Chat 1")
	advanceFrames(tt, 300*time.Millisecond)
	if sh.scroll.Y() != 0 {
		t.Fatalf("other results start at %v", sh.scroll.Y())
	}
}

// The results have the desktop's order, without what the phone can't open.
func TestSearchHasTheDesktopsOrder(t *testing.T) {
	st, sh, tt := searchPhone(t)
	search(t, tt, "th")
	tt.Resize(390, 6000)
	advanceFrames(tt, 300*time.Millisecond)
	var want, got []string
	for _, it := range shell.PaletteItems(st, "th", func(it shell.PaletteItem) bool { return sh.resultOpener(st, it) != nil }) {
		want = append(want, it.Title)
	}
	for _, text := range tt.Texts() {
		if len(got) < len(want) && text == want[len(got)] {
			got = append(got, text)
		}
	}
	if len(want) < 10 || !slices.Equal(got, want) {
		t.Fatalf("shows %q, want %q", got, want)
	}
}

func TestSearchFilters(t *testing.T) {
	_, sh, tt := searchPhone(t)
	search(t, tt, "quokka")
	tapByLabel(t, tt, "Filter by kind")
	tt.Type("issue")
	advanceFrames(tt, 300*time.Millisecond)
	if query(sh) != "quokka kind:issue" || !tt.HasText("ENG-7 Quokka leaks") || tt.HasText("Quick start") {
		t.Fatalf("%q shows %q", query(sh), tt.Texts())
	}
	tapByLabel(t, tt, "Clear search")
	tapByLabel(t, tt, "Toggle actions")
	advanceFrames(tt, 300*time.Millisecond)
	if !tt.HasText("New Captain") || tt.HasText("Navigation") {
		t.Fatalf("%q shows %q", query(sh), tt.Texts())
	}
}

// Every button in the bar of a tab is on the screen of a narrow phone.
func TestSearchButtonFitsEveryTab(t *testing.T) {
	st, sh, tt := searchPhone(t)
	th, _ := chatThread(st, "n3")
	th.Kind = protocol.ThreadKindCaptain
	sh.LastThreadID = "n3"
	st.ActiveHub.Name = "a-hub-with-a-rather-long-name"
	st.CLIUpdates = []protocol.CLIUpdateStatus{{Provider: "claude", Installed: "2.1.0", Latest: "2.2.0", Available: true, Checked: time.Now()}}
	st.Touch(state.DomainData, state.DomainThreads)
	tt.Resize(320, 844)
	for _, tab := range []int{TabInbox, TabChat, TabAgents, TabIssues, TabMore} {
		sh.openTab(tab)
		advanceFrames(tt, 300*time.Millisecond)
		title, least := []string{"Inbox", "Chat 3", "Agents", "Issues", "More"}[tab], float32(40)
		if tab == TabChat {
			least = 24 // between six buttons
		}
		if r := findRect(t, tt, title); r.W < least {
			t.Errorf("tab %d: the title is at %+v", tab, r)
		}
		labels := []string{"Search", "CLI updates icon"}
		if tab == TabChat {
			labels = append(labels, "Thread menu", "New thread")
		}
		for _, label := range labels {
			if r := findRect(t, tt, label); r.X < 0 || r.X+r.W > 320 || r.W < HitMin || r.H < HitMin {
				t.Errorf("tab %d: %q is at %+v", tab, label, r)
			}
		}
	}
}

// Next goes on from the chat that the search was opened over.
func TestSearchJumpsToTheNextWaitingThread(t *testing.T) {
	st, sh, tt := searchPhone(t)
	for _, id := range []string{"n3", "n5"} {
		th, _ := chatThread(st, id)
		th.Status = protocol.ThreadStatusWaiting
	}
	st.Touch(state.DomainThreads)
	first := st.NextAttentionThreadID("")
	sh.LastThreadID = first
	sh.openTab(TabChat)
	advanceFrames(tt, 300*time.Millisecond)
	search(t, tt, "> jump")
	want := st.NextAttentionThreadID(first)
	items := shell.PaletteItems(st, "> jump", func(shell.PaletteItem) bool { return true })
	tapByLabel(t, tt, items[0].Title+", "+items[0].Subtitle)
	advanceFrames(tt, 300*time.Millisecond)
	if want == first || sh.ActiveThreadID != want {
		t.Fatalf("from %q to %q, want %q", first, sh.ActiveThreadID, want)
	}
}

// The mode is saved without the desktop's sidebar, which the phone doesn't know.
func TestSearchTogglesTheModeAlone(t *testing.T) {
	st, _, tt := searchPhone(t)
	st.SetThemeMode("dark")
	st.Preferences.SidebarOpen, st.Sidebar.Open = false, true
	search(t, tt, "> toggle light")
	tapByLabel(t, tt, "Toggle Light / Dark Mode")
	tt.Frame()
	if st.Preferences.ThemeMode != "light" || st.DarkMode || st.Preferences.SidebarOpen {
		t.Fatalf("saved %+v", st.Preferences)
	}
}

// Back to a search of the last hub starts anew, at the top.
func TestSearchStartsAnewOnAnotherHub(t *testing.T) {
	st, sh, tt := searchPhone(t)
	search(t, tt, "Chat")
	sh.scroll.ScrollTo(0, 400)
	advanceFrames(tt, 300*time.Millisecond)
	sh.OpenMachines()
	advanceFrames(tt, 300*time.Millisecond)
	threads := slices.Clone(st.Threads)
	st.ResetForHubSwitch()
	st.Threads = threads
	st.Touch(state.DomainConnection, state.DomainData, state.DomainThreads)
	advanceFrames(tt, 300*time.Millisecond)
	back(tt)
	if sh.Page.Key == searchPage && (query(sh) != "" || sh.scroll.Y() != 0) || len(sh.trail) > 1 {
		t.Fatalf("back on %+v with %q at %v", sh.Page, query(sh), sh.scroll.Y())
	}
	if sh.Page.Key != searchPage {
		t.Fatalf("back led to %+v", sh.Page)
	}
}

type searchPullsHub struct {
	*mockMobileBackend
	asked atomic.Int32
}

func (h *searchPullsHub) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	h.asked.Add(1)
	return protocol.PRListResult{Pulls: []protocol.PullRequest{{ID: "p1", ProjectID: "proj-1", Number: 12, Title: "Feed the wombat"}}}, nil
}

// Pull requests are found without a visit to their page first, once there is a
// connection.
func TestSearchListsThePullRequests(t *testing.T) {
	st, _, tt := navPhone(t)
	hub := &searchPullsHub{mockMobileBackend: &mockMobileBackend{}}
	st.Backend = hub
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	search(t, tt, "wombat")
	if hub.asked.Load() != 0 || tt.HasText("#12 Feed the wombat") {
		t.Fatalf("asked %d times without a connection", hub.asked.Load())
	}
	st.Connection, st.HubSwitching = state.ConnConnected, true
	st.Touch(state.DomainConnection)
	tt.Frame()
	if hub.asked.Load() != 0 {
		t.Fatalf("asked %d times while the hub is switched", hub.asked.Load())
	}
	st.HubSwitching = false
	st.Touch(state.DomainConnection)
	for i := 0; i < 200 && !tt.HasText("#12 Feed the wombat"); i++ {
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
	if !tt.HasText("#12 Feed the wombat") {
		t.Fatalf("asked %d times, shows %q", hub.asked.Load(), tt.Texts())
	}
}
