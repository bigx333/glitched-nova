package pages

import (
	"context"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// skillsBackend answers about skills with functions.
type skillsBackend struct {
	hookBackend
	update func(protocol.SkillUpdateParams) *protocol.SkillUpdateResult
	search func(query string) *protocol.SkillSearchResult
}

func (b *skillsBackend) SkillUpdate(_ context.Context, p protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	return b.update(p), nil
}

func (b *skillsBackend) SkillSearch(_ context.Context, p protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	return b.search(p.Query), nil
}

// A link followed again leads to its place again, and Back doesn't (235).
func TestDriveLinkLeadsThereAgain(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	link := state.Route{Kind: state.RouteDrive, ID: "vol", SubPath: "a.md"}
	elsewhere := state.Route{Kind: state.RouteThreads}
	st.Navigate(link)
	frames(tt)
	pg.Drive.SelectedPath.Set("b.md")
	st.Navigate(elsewhere)
	frames(tt)
	st.Back()
	frames(tt)
	if got := pg.Drive.SelectedPath.Peek(); got != "b.md" {
		t.Fatalf("Back shows %q", got)
	}
	st.Navigate(elsewhere)
	frames(tt)
	st.Navigate(link)
	frames(tt)
	if got := pg.Drive.SelectedPath.Peek(); got != "a.md" {
		t.Fatalf("the link shows %q", got)
	}
}

// A topic made for a project belongs to one, and can go to another until it
// is saved (237).
func TestProjectTopicHasAProject(t *testing.T) {
	var saved protocol.MemorySaveParams
	bk := &hookBackend{call: func(method string, params, _ any) error {
		if method == protocol.MethodMemorySave {
			saved = params.(protocol.MemorySaveParams)
		}
		return nil
	}}
	st, pg, tt := newHookEnv(t, bk)
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "memory"})
	pg.Memory.ScopeFilter.Set(string(protocol.MemoryScopeProject))
	frames(tt)
	if err := tt.Click("New Topic"); err != nil {
		t.Fatal(err)
	}
	if len(st.MemoryTopics) != 0 {
		t.Fatal("a topic for a project was made without any")
	}
	st.Projects = []protocol.Project{{ID: "one", Name: "One"}, {ID: "two", Name: "Two"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "two"}}
	st.LastThreadID = "t"
	if err := tt.Click("New Topic"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	topic := st.MemoryTopics[0]
	if topic.ProjectID != "two" || !tt.HasText("Project: Two") {
		t.Fatalf("the topic is for %q; %q", topic.ProjectID, tt.Texts())
	}
	draft := pg.Memory.Draft(st, topic)
	draft.SetProject(st, "one")
	pg.Memory.Save(st, topic.ID, draft, false)
	if saved.ProjectID != "one" {
		t.Fatalf("saved for %q", saved.ProjectID)
	}
}

// Words searched for while the directory still looks for others are looked
// for too (238).
func TestSkillSearchFindsTheLastWords(t *testing.T) {
	bk := &skillsBackend{}
	st := state.NewAppState(bk)
	bk.search = func(q string) *protocol.SkillSearchResult {
		if q == "" {
			st.SearchSkills("charts") // typed meanwhile
		}
		return &protocol.SkillSearchResult{Skills: []protocol.SkillRegistryItem{{Name: "for " + q}}}
	}
	st.SearchSkills("")
	if len(st.SkillRegistryResults) != 1 || st.SkillRegistryResults[0].Name != "for charts" || st.SkillSearchLoading {
		t.Fatalf("results %+v, loading %v", st.SkillRegistryResults, st.SkillSearchLoading)
	}
}

// An update that failed is still there to try again (77), and one is for the
// skill of its scope (239).
func TestSkillUpdatesAreToldApart(t *testing.T) {
	bk := &skillsBackend{update: func(protocol.SkillUpdateParams) *protocol.SkillUpdateResult {
		return &protocol.SkillUpdateResult{Errors: []string{"tidy: no network"}}
	}}
	st := state.NewAppState(bk)
	st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "tidy", Scope: "global", UpdateAvailable: true}, {Name: "tidy", Scope: "project", UpdateAvailable: true}}
	st.UpdateSkill(protocol.Skill{ID: "t", Name: "tidy", Scope: "global"})
	if !st.SkillUpdates[0].UpdateAvailable {
		t.Fatal("a failed update counts as done")
	}
	bk.update = func(protocol.SkillUpdateParams) *protocol.SkillUpdateResult {
		return &protocol.SkillUpdateResult{Updated: []string{"tidy"}}
	}
	st.UpdateSkill(protocol.Skill{ID: "t", Name: "tidy", Scope: "global"})
	if st.SkillUpdates[0].UpdateAvailable || !st.SkillUpdates[1].UpdateAvailable {
		t.Fatalf("updates %+v", st.SkillUpdates)
	}
	if _, ok := state.FindSkillUpdate(st.SkillUpdates, protocol.Skill{Name: "tidy", Scope: "global"}); ok {
		t.Fatal("the global skill shows the project's update")
	}
}

// An argument in quotes may have spaces, and a server has only what its
// transport needs (240).
func TestMCPServerArguments(t *testing.T) {
	for line, want := range map[string][]string{
		`-y "/Users/ada/My Files" 'a "b"' c\ d ""`: {"-y", "/Users/ada/My Files", `a "b"`, "c d", ""},
		`"C:\dir" plain`: {`C:\dir`, "plain"},
		``:               nil,
	} {
		if got, err := state.SplitArguments(line); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v", line, got, err)
		}
	}
	if _, err := state.SplitArguments(`"open`); err == nil {
		t.Error("a quote that isn't closed is taken")
	}

	var req protocol.MCPServer
	st, pg, tt := newHookEnv(t, &hookBackend{call: func(method string, params, _ any) error {
		if method == protocol.MethodMCPUpsert {
			req = params.(protocol.MCPServer)
		}
		return errNo
	}})
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "mcp"})
	pg.Explore.MCPDraftName.Set("files")
	pg.Explore.MCPDraftCommand.Set("npx")
	pg.Explore.MCPDraftURL.Set("http://127.0.0.1:1/mcp")
	pg.Explore.MCPDraftTransport.Set(1)
	frames(tt)
	if err := tt.Click("Add MCP Server"); err != nil {
		t.Fatal(err)
	}
	if req.Command != "" || req.URL == "" {
		t.Fatalf("saved %+v", req)
	}
}

// A template pressed twice is added once (241).
func TestMCPTemplateIsAddedOnce(t *testing.T) {
	var tt *ui.Tester
	added := 0
	busy := false
	st, pg, tester := newHookEnv(t, &hookBackend{call: func(method string, _, result any) error {
		if method == protocol.MethodMCPUpsert {
			added++
			result.(*protocol.MCPServer).ID = "s"
		}
		return nil
	}})
	tt = tester
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "mcp"})
	frames(tt)
	pg.Explore.sending.Run(st, state.MCPAdding(state.MCPTemplates[0].Name), func(context.Context) error {
		frames(tt)
		for _, a := range tt.AccessAll() {
			if a.Name == "Add & Probe" {
				busy = a.Disabled
				break
			}
		}
		return nil
	}, nil)
	if !busy {
		t.Fatal("a template on its way can be pressed again")
	}
	if added != 0 {
		t.Fatalf("added %d", added)
	}
}

// A saved server clears the form, but not the next one typed meanwhile, and a
// draft doesn't go along to another hub.
func TestMCPDraftIsKeptWhileItIsTyped(t *testing.T) {
	var pg *Pages
	next := ""
	st, pages, tt := newHookEnv(t, &hookBackend{call: func(method string, _, result any) error {
		if method == protocol.MethodMCPUpsert {
			result.(*protocol.MCPServer).ID = "s"
			if next != "" {
				pg.Explore.MCPDraftName.Set(next)
			}
		}
		return nil
	}})
	pg = pages
	drive := state.Route{Kind: state.RouteDrive, Section: "mcp"}
	st.Navigate(drive)
	frames(tt)
	for _, next = range []string{"", "second"} {
		pg.Explore.MCPDraftName.Set("first")
		pg.Explore.MCPDraftCommand.Set("npx")
		frames(tt)
		if err := tt.Click("Add MCP Server"); err != nil {
			t.Fatal(err)
		}
		if got := pg.Explore.MCPDraftName.Peek(); got != next {
			t.Fatalf("the form has %q, want %q", got, next)
		}
	}
	st.ResetForHubSwitch()
	st.Navigate(drive)
	frames(tt)
	if got := pg.Explore.MCPDraftName.Peek(); got != "" {
		t.Fatalf("another hub's form has %q", got)
	}
}

// A server's command is shown without its keys, and keeps them.
func TestMCPServerIsShownWithoutKeys(t *testing.T) {
	st, _, tt := newHookEnv(t, &hookBackend{})
	st.MCPServers = []protocol.MCPServer{{ID: "s", Name: "Docs", Command: "npx", Args: []string{"docs-mcp", "--api-key", "fake-secret-key"}}}
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "mcp"})
	frames(tt)
	if !tt.HasText("npx docs-mcp --api-key [api-key]") || st.MCPServers[0].Args[2] != "fake-secret-key" {
		t.Fatalf("%q; the server has %q", tt.Texts(), st.MCPServers[0].Args)
	}
}

// An MCP server is switched off and on from its row, and stays as it was if
// the hub refuses.
func TestMCPServerIsSwitched(t *testing.T) {
	var refuse error
	st, _, tt := newHookEnv(t, &hookBackend{call: func(method string, params, _ any) error {
		if method != protocol.MethodMCPToggle || params.(protocol.MCPToggleParams).ID != "s" {
			return errNo
		}
		return refuse
	}})
	st.MCPServers = []protocol.MCPServer{{ID: "s", Name: "Docs", Command: "npx", Status: "ready", Enabled: true}}
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "mcp"})
	frames(tt)
	if err := tt.Click("Disable"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if st.MCPServers[0].Enabled || !tt.HasText("off") {
		t.Fatalf("still on: %q", tt.Texts())
	}
	refuse = errNo
	if err := tt.Click("Enable"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if st.MCPServers[0].Enabled || !tt.HasText("Enable") {
		t.Fatalf("on, though the hub refused: %q", tt.Texts())
	}
}

// Only a skill that the hub calls removable has a Remove button, which fits
// beside the others in a narrow window (CAP-186).
func TestRemovableSkillHasAButton(t *testing.T) {
	var removed []string
	bk := &hookBackend{call: func(method string, params, _ any) error {
		if method == protocol.MethodSkillDelete {
			removed = append(removed, params.(protocol.IDParams).ID)
		}
		return nil
	}}
	st, pg, tt := newHookEnv(t, bk)
	st.Skills = []protocol.Skill{
		{ID: "ours", Name: "tidy", Scope: "global", Enabled: true, Removable: true, Folder: "/home/me/.agents/skills/tidy"},
		{ID: "mine", Name: "mine", Scope: "global", Enabled: true},
	}
	st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "tidy", Scope: "global", UpdateAvailable: true}}
	st.Navigate(state.Route{Kind: state.RouteExplore})
	tt.Resize(1024, 900)
	pg.Explore.SelectedSkillID.Set("mine")
	frames(tt)
	if _, ok := tt.AccessNamed("Remove skill"); ok {
		t.Fatal("a skill that isn't Nova's has the button")
	}
	pg.Explore.SelectedSkillID.Set("ours")
	frames(tt)
	a, ok := tt.AccessNamed("Remove skill")
	r := a.Bounds
	if !ok || r.W <= 0 || r.X+r.W > 1024-12 {
		t.Fatalf("the button is at %+v, shown %v; texts=%q", r, ok, tt.Texts())
	}
	if err := tt.Click("Remove skill"); err != nil {
		t.Fatal(err)
	}
	frames(tt)
	if st.Modal == nil || len(removed) != 0 {
		t.Fatalf("no question; removed %v", removed)
	}
	st.Modal.OnConfirm()
	st.Modal = nil
	frames(tt)
	if len(removed) != 1 || removed[0] != "ours" {
		t.Fatalf("removed %v", removed)
	}
}

// The scope menu offers Project only to a skill that has a project: the hub
// refuses it otherwise (CAP-224).
func TestScopeMenuOffersOnlyWhatWorks(t *testing.T) {
	st, pg, tt := newHookEnv(t, &hookBackend{})
	st.Skills = []protocol.Skill{
		{ID: "global", Name: "tidy", Scope: "global", Enabled: true},
		{ID: "project", Name: "ship", Scope: "project", ProjectID: "p", Enabled: true},
	}
	st.Navigate(state.Route{Kind: state.RouteExplore})
	for id, label := range map[string]string{"global": "Scope: Global", "project": "Scope: Project"} {
		pg.Explore.SelectedSkillID.Set(id)
		frames(tt)
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		frames(tt)
		var offered []string
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleMenuItemRadio {
				offered = append(offered, a.Name)
			}
		}
		if want := id == "project"; slices.Contains(offered, "Project") != want || !slices.Contains(offered, "Drive") {
			t.Errorf("%s: offers %q", id, offered)
		}
		tt.Key(0, ui.KeyEscape)
		frames(tt)
	}
}
