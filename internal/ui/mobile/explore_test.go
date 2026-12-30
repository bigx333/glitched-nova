package mobile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// exploreHub keeps skills and MCP servers, as the hub does.
type exploreHub struct {
	*mockMobileBackend
	fail     error
	calls    []string
	servers  []protocol.MCPServer
	installs []protocol.SkillInstallParams
	updates  []protocol.SkillUpdateParams
}

func (h *exploreHub) Call(ctx context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodSkillToggle, protocol.MethodSkillSave, protocol.MethodSkillDelete, protocol.MethodMCPUpsert, protocol.MethodMCPToggle, protocol.MethodMCPProbe, protocol.MethodMCPDelete:
	default:
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	h.calls = append(h.calls, method)
	if h.fail != nil {
		return h.fail
	}
	switch p := params.(type) {
	case protocol.MCPServer:
		h.servers = append(h.servers, p)
		p.ID = "made"
		return copyJSON(p, result)
	case protocol.IDParams:
		if method == protocol.MethodSkillDelete {
			return copyJSON(protocol.SkillDeleteResult{OK: true, MovedTo: "/home/user/.glitched-nova/removed-skills/20261230-110405.000000001/sol-loop"}, result)
		}
		if method == protocol.MethodMCPProbe {
			return copyJSON(protocol.MCPServer{ID: p.ID, Name: "Playwright", Status: "ready", Tools: []protocol.MCPTool{{Name: "browser_click", Description: "Clicks an element."}}}, result)
		}
	}
	return nil
}

func (h *exploreHub) SkillSearch(context.Context, protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	return &protocol.SkillSearchResult{Skills: phoneRegistry()}, h.fail
}

func (h *exploreHub) SkillInstall(_ context.Context, p protocol.SkillInstallParams) (*protocol.SkillInstallResult, error) {
	h.installs = append(h.installs, p)
	return &protocol.SkillInstallResult{Skill: protocol.Skill{ID: "new", Name: "pdf", Scope: p.Scope, Enabled: true}}, h.fail
}

func (h *exploreHub) SkillUpdate(_ context.Context, p protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	h.updates = append(h.updates, p)
	return &protocol.SkillUpdateResult{Updated: p.Names}, h.fail
}

func (h *exploreHub) ListSkills(context.Context, protocol.SkillListParams) (protocol.SkillListResult, error) {
	return protocol.SkillListResult{}, errors.New("not now")
}

func phoneSkills() []protocol.Skill {
	return []protocol.Skill{
		{ID: "s1", Name: "sol-loop", Description: "Have a second model review the code in a loop before opening a pull request.", Scope: "global", Enabled: true, SourcePath: "/home/user/.agents/skills/sol-loop/SKILL.md", Removable: true, Folder: "/home/user/.agents/skills/sol-loop", Globs: []string{"**/*.go", "internal/ui/**"}, Content: "# sol-loop\n\nMake the **smallest** change that satisfies the reviewer."},
		{ID: "s2", Name: "frontend-design", Description: "Build interfaces with a clear point of view.", Scope: "project", AlwaysApply: true},
	}
}

func phoneRegistry() []protocol.SkillRegistryItem {
	return []protocol.SkillRegistryItem{
		{ID: "r1", Source: "anthropics/skills", SkillID: "pdf", Name: "pdf", Description: "Read, fill and make PDF files.", Installs: 48200},
		{ID: "r2", Source: "t3dotgg/tstack", SkillID: "sol-loop", Name: "sol-loop", Installs: 910},
	}
}

func phoneServers() []protocol.MCPServer {
	return []protocol.MCPServer{
		{ID: "m1", Name: "Playwright", Transport: protocol.MCPTransportStdio, Command: "npx", Args: []string{"-y", "@playwright/mcp@latest"}, Status: "ready", Enabled: true,
			Env:   map[string]string{"API_KEY": "sk-very-secret"},
			Tools: []protocol.MCPTool{{Name: "browser_navigate", Description: "Opens an address."}, {Name: "browser_snapshot"}}},
		{ID: "m2", Name: "Linear", Transport: protocol.MCPTransportHTTP, URL: "https://mcp.linear.app/mcp", Status: "error", LastError: "401 Unauthorized: sign in again.", Headers: map[string]string{"Authorization": "Bearer very-secret"}, Enabled: true},
	}
}

// explorePhone is a narrow phone on the Explore page.
func explorePhone(t *testing.T) (*exploreHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub := &exploreHub{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	st.Projects = []protocol.Project{{ID: "p1", Name: "Nova"}}
	st.Skills, st.MCPServers = phoneSkills(), phoneServers()
	sh := NewShell()
	sh.openPage(explorePage, "")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 1700)
	advanceFrames(tt, 100*time.Millisecond)
	return hub, st, sh, tt
}

func openExplore(tt *ui.Tester, sh *Shell, tab int, id string) {
	perHub(sh, newExploreUI).tab.Set(tab)
	sh.openPage(explorePage, id)
	advanceFrames(tt, 200*time.Millisecond)
}

func TestPhoneSkills(t *testing.T) {
	hub, st, sh, tt := explorePhone(t)
	st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "sol-loop", Scope: "global", UpdateAvailable: true}}
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "sol-loop", "frontend-design", "1 to update")
	press(t, tt, "Auto-update skills")
	if !st.Preferences.AutoUpdateSkills {
		t.Fatal("the switch changes nothing")
	}

	openExplore(tt, sh, exploreInstalled, exploreSkill+"s1")
	wantTexts(t, tt, "/home/user/.agents/skills/sol-loop/SKILL.md")
	press(t, tt, "Update")
	if len(hub.updates) != 1 || hub.updates[0].Scope != "global" || !slices.Equal(hub.updates[0].Names, []string{"sol-loop"}) {
		t.Fatalf("updates %+v", hub.updates)
	}
	press(t, tt, "Skill enabled")
	press(t, tt, "Drive")
	if st.Skills[0].Enabled || st.Skills[0].Scope != "drive" {
		t.Fatalf("the skill is %+v", st.Skills[0])
	}
	// What the hub refuses goes back.
	hub.fail = errors.New("no")
	press(t, tt, "Skill enabled")
	press(t, tt, "Global")
	if st.Skills[0].Enabled || st.Skills[0].Scope != "drive" {
		t.Fatalf("after a refusal the skill is %+v", st.Skills[0])
	}

	st.Skills = nil
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "Loading skills…")
	st.Skills = []protocol.Skill{}
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "This skill is gone")
	openExplore(tt, sh, exploreInstalled, "")
	wantTexts(t, tt, "No local skills discovered")
}

// A skill that the hub calls removable can be removed, after a question that
// names its folder. The page closes once it is gone (CAP-186).
func TestPhoneRemovesASkill(t *testing.T) {
	hub, st, sh, tt := explorePhone(t)
	openExplore(tt, sh, exploreInstalled, exploreSkill+"s2")
	if err := tt.Click("Remove skill"); err == nil {
		t.Fatal("a skill that isn't Nova's has the button")
	}
	page := PageRef{explorePage, exploreSkill + "s1"}
	openExplore(tt, sh, exploreInstalled, exploreSkill+"s1")
	press(t, tt, "Remove skill")
	if st.Modal == nil || !strings.Contains(st.Modal.Body, "/home/user/.agents/skills/sol-loop") {
		t.Fatalf("the question is %+v", st.Modal)
	}
	press(t, tt, "Cancel")
	if len(hub.calls) != 0 {
		t.Fatalf("asked for %v", hub.calls)
	}
	hub.fail = errors.New("no")
	press(t, tt, "Remove skill")
	press(t, tt, "Remove")
	if len(hub.calls) != 1 || sh.Page != page {
		t.Fatalf("after a refusal: %v on %+v", hub.calls, sh.Page)
	}
	hub.fail = nil
	press(t, tt, "Remove skill")
	press(t, tt, "Remove")
	if sh.Page == page || !slices.Equal(hub.calls, []string{protocol.MethodSkillDelete, protocol.MethodSkillDelete}) {
		t.Fatalf("on %+v after %v", sh.Page, hub.calls)
	}
}

// A skill without a project can't be a project's, so that isn't offered: the hub
// refuses it (CAP-224).
func TestPhoneOffersOnlyScopesThatWork(t *testing.T) {
	_, st, sh, tt := explorePhone(t)
	st.Skills[1].ProjectID = "p1"
	openExplore(tt, sh, exploreInstalled, exploreSkill+"s1")
	wantTexts(t, tt, "Global", "Drive")
	wantNoTexts(t, tt, "Project")
	openExplore(tt, sh, exploreInstalled, exploreSkill+"s2")
	wantTexts(t, tt, "Global", "Project", "Drive")
}

func TestPhoneSkillDirectory(t *testing.T) {
	hub, st, sh, tt := explorePhone(t)
	es := perHub(sh, newExploreUI)
	press(t, tt, "skills.sh")
	wantTexts(t, tt, "pdf", "Installed") // the second is there already
	press(t, tt, "Project")
	press(t, tt, "Install pdf")
	if len(hub.installs) != 1 || hub.installs[0].SkillID != "pdf" || hub.installs[0].Scope != "project" || hub.installs[0].ProjectID != "p1" {
		t.Fatalf("installs %+v", hub.installs)
	}
	if len(st.Skills) != 3 {
		t.Fatalf("%d skills", len(st.Skills))
	}
	wantTexts(t, tt, "In Project")
	es.query.Set("owner/repo")
	tt.Frame()
	press(t, tt, "Install from there")
	if len(hub.installs) != 2 || hub.installs[1].Source != "owner/repo" {
		t.Fatalf("installs %+v", hub.installs)
	}
}

func TestPhoneMCPServers(t *testing.T) {
	hub, st, sh, tt := explorePhone(t)
	es := perHub(sh, newExploreUI)
	openExplore(tt, sh, exploreServers, exploreServer+"m2")
	wantTexts(t, tt, "https://mcp.linear.app/mcp", "401 Unauthorized: sign in again.")
	openExplore(tt, sh, exploreServers, "")
	st.MCPServers[0].Args = append(st.MCPServers[0].Args, "--token", "sk-very-secret-token")
	openExplore(tt, sh, exploreServers, exploreServer+"m1")
	wantTexts(t, tt, "npx -y @playwright/mcp@latest --token [token]", "browser_navigate", "Opens an address.")
	wantNoTexts(t, tt, "sk-very-secret", "API_KEY")
	press(t, tt, "Probe")
	wantTexts(t, tt, "browser_click")
	press(t, tt, "MCP server enabled")
	if st.MCPServers[0].Enabled || hub.calls[len(hub.calls)-1] != protocol.MethodMCPToggle {
		t.Fatalf("still on after %v", hub.calls)
	}
	wantTexts(t, tt, "off")
	hub.fail = errors.New("no")
	press(t, tt, "MCP server enabled")
	if hub.fail = nil; st.MCPServers[0].Enabled || tt.Checked("MCP server enabled") {
		t.Fatal("on, though the hub refused")
	}
	wantTexts(t, tt, "off")
	press(t, tt, "Delete MCP server")
	if len(st.MCPServers) != 2 {
		t.Fatal("deleted without a question")
	}
	press(t, tt, "Delete")
	if len(st.MCPServers) != 1 || sh.Page != (PageRef{Key: explorePage}) {
		t.Fatalf("%d left, on %+v", len(st.MCPServers), sh.Page)
	}

	openExplore(tt, sh, exploreServers, "")
	press(t, tt, "Add MCP server")
	es.name.Set("Files")
	es.command.Set("npx")
	es.args.Set(`-y server "my folder"`)
	tt.Frame()
	hub.fail = errors.New("the hub says no")
	press(t, tt, "Save MCP server")
	wantTexts(t, tt, "Not saved. the hub says no")
	if !es.form.Peek() || es.name.Peek() != "Files" {
		t.Fatal("the form lost what was written")
	}
	hub.fail = nil
	press(t, tt, "Save MCP server")
	if es.form.Peek() || len(hub.servers) != 1 || !slices.Equal(hub.servers[0].Args, []string{"-y", "server", "my folder"}) {
		t.Fatalf("the form is open: %v, saved %+v", es.form.Peek(), hub.servers)
	}
	press(t, tt, "Add GitHub")
	if len(hub.servers) != 2 || hub.servers[1].Name != "GitHub" || hub.calls[len(hub.calls)-1] != protocol.MethodMCPProbe {
		t.Fatalf("servers %+v, calls %q", hub.servers, hub.calls)
	}
}
