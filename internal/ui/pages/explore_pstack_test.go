package pages_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

type pstackTestBackend struct {
	state.BaseBackend

	mu               sync.Mutex
	status           protocol.PstackStatus
	personalSkills   []protocol.Skill
	pstackSkills     []protocol.Skill
	statusCalls      int
	listSkillsCalls  int
	setConfigCalls   []protocol.PstackSetConfigParams
	checkUpdateCalls []protocol.PstackCheckUpdateParams
	installCalls     []protocol.PstackInstallParams
	uninstallCalls   []protocol.PstackUninstallParams
	saveModelsCalls  []protocol.PstackSaveModelsParams
	createdThreads   []protocol.ThreadCreateParams
	nextCheckUpdate  *protocol.PstackStatus
	failMethod       string
	failErr          error
}

func (b *pstackTestBackend) Call(_ context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.failMethod == method && b.failErr != nil {
		return b.failErr
	}

	writeStatus := func() error {
		if result == nil {
			return nil
		}
		raw, err := json.Marshal(b.status)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, result)
	}

	switch method {
	case protocol.MethodPstackStatus:
		b.statusCalls++
		return writeStatus()

	case protocol.MethodPstackSetConfig:
		p, _ := params.(protocol.PstackSetConfigParams)
		b.setConfigCalls = append(b.setConfigCalls, p)
		if p.Enabled != nil {
			b.status.Enabled = *p.Enabled
		}
		if p.AutoUpdate != nil {
			b.status.AutoUpdate = *p.AutoUpdate
		}
		if p.Repo != nil {
			b.status.Repo = *p.Repo
		}
		b.status.LastError = ""
		return writeStatus()

	case protocol.MethodPstackCheckUpdate:
		p, _ := params.(protocol.PstackCheckUpdateParams)
		b.checkUpdateCalls = append(b.checkUpdateCalls, p)
		if b.nextCheckUpdate != nil {
			b.status = *b.nextCheckUpdate
		} else {
			now := time.Now()
			b.status.LastCheckedAt = &now
		}
		return writeStatus()

	case protocol.MethodPstackInstall:
		p, _ := params.(protocol.PstackInstallParams)
		b.installCalls = append(b.installCalls, p)
		b.status.Installed = true
		b.status.InstalledVersion = "1.0.0"
		b.status.UpstreamSHA = "abcdef1234567"
		b.status.SkillCount = 62
		b.status.Compatible = true
		b.status.UpdateAvailable = false
		b.status.PackDir = "/tmp/nova/pstack/pack"
		b.status.ModelsPath = "/tmp/nova/pstack/models.md"
		b.status.LastError = ""
		if p.Repo != "" {
			b.status.Repo = p.Repo
		}
		if b.status.ModelsSheet == "" {
			b.status.ModelsSheet = "# defaults: 3\n# budget: medium\n"
		}
		return writeStatus()

	case protocol.MethodPstackUninstall:
		p, _ := params.(protocol.PstackUninstallParams)
		b.uninstallCalls = append(b.uninstallCalls, p)
		b.status.Installed = false
		b.status.InstalledVersion = ""
		b.status.UpstreamSHA = ""
		b.status.SkillCount = 0
		b.status.UpdateAvailable = false
		b.status.LastError = ""
		if p.RemoveModels {
			b.status.ModelsSheet = ""
		}
		return writeStatus()

	case protocol.MethodPstackSaveModels:
		p, _ := params.(protocol.PstackSaveModelsParams)
		b.saveModelsCalls = append(b.saveModelsCalls, p)
		b.status.ModelsSheet = p.Content
		b.status.LastError = ""
		return writeStatus()
	}

	return nil
}

func (b *pstackTestBackend) CreateThread(_ context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.createdThreads = append(b.createdThreads, p)
	return protocol.Thread{ID: fmt.Sprintf("th-setup-%d", len(b.createdThreads)), Title: p.Title}, nil
}

func (b *pstackTestBackend) ListSkills(_ context.Context, _ protocol.SkillListParams) (protocol.SkillListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listSkillsCalls++
	out := make([]protocol.Skill, 0, len(b.personalSkills)+len(b.pstackSkills))
	out = append(out, b.personalSkills...)
	if b.status.Installed && b.status.Enabled {
		out = append(out, b.pstackSkills...)
	}
	return protocol.SkillListResult{Skills: out}, nil
}

func TestExploreSkillsInstalledTabExcludesPstackScope(t *testing.T) {
	bk := &pstackTestBackend{
		status: protocol.PstackStatus{
			Installed:        true,
			Enabled:          true,
			InstalledVersion: "1.0.0",
			SkillCount:       62,
			Compatible:       true,
			PackDir:          "/tmp/nova/pstack",
		},
	}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Skills = []protocol.Skill{
		{
			ID:          "sk-personal-1",
			Name:        "local-linter",
			Description: "Run repository lint checks",
			Scope:       "project",
			Enabled:     true,
			Content:     "# Local Linter",
		},
		{
			ID:          "sk-personal-2",
			Name:        "release-notes",
			Description: "Draft release notes",
			Scope:       "global",
			Enabled:     true,
			Content:     "# Release Notes",
		},
		{
			ID:          "sk-pstack-1",
			Name:        "poteto-mode",
			Description: "Managed pstack workflow",
			Scope:       "pstack",
			Enabled:     true,
			Content:     "# Poteto Mode",
		},
		{
			ID:                     "sk-pstack-2",
			Name:                   "principle-laziness-protocol",
			Description:            "Internal pstack principle",
			Scope:                  "pstack",
			Enabled:                true,
			DisableModelInvocation: true,
			Content:                "# Laziness",
		},
	}

	pg := pages.NewPages()
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})

	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1200, 900)
	tt.Frame()

	// Installed tab shows personal skills only, count badge excludes pstack (2, not 4).
	if !tt.HasText("local-linter") || !tt.HasText("release-notes") {
		t.Fatalf("expected personal skills in Installed tab; texts=%q", tt.Texts())
	}
	if tt.HasText("poteto-mode") || tt.HasText("principle-laziness-protocol") {
		t.Fatalf("expected Scope: pstack skills excluded from Installed tab; texts=%q", tt.Texts())
	}
	if !tt.HasText("2") {
		t.Fatalf("expected Installed count badge to show 2 personal skills; texts=%q", tt.Texts())
	}

	// Switch to pstack tab and back to Installed across frames.
	if err := tt.Click("pstack"); err != nil {
		t.Fatalf("click pstack sub-tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("pstack Managed Bundle") {
		t.Fatalf("expected pstack sub-tab content; texts=%q", tt.Texts())
	}

	if err := tt.Click("Installed"); err != nil {
		t.Fatalf("click Installed sub-tab: %v", err)
	}
	tt.Frame()
	if tt.HasText("poteto-mode") || !tt.HasText("local-linter") {
		t.Fatalf("expected pstack skills still excluded after returning to Installed; texts=%q", tt.Texts())
	}
}

func TestExplorePstackTabLifecycleAndRPCWiring(t *testing.T) {
	bk := &pstackTestBackend{
		status: protocol.PstackStatus{
			Enabled:     false,
			AutoUpdate:  false,
			Installed:   false,
			PackDir:     "/tmp/nova/pstack/pack",
			ModelsPath:  "/tmp/nova/pstack/models.md",
			ModelsSheet: "# defaults: 3\n",
		},
		personalSkills: []protocol.Skill{
			{ID: "sk-personal", Name: "my-local-skill", Scope: "project", Enabled: true, Content: "# Local"},
		},
		pstackSkills: []protocol.Skill{
			{ID: "sk-pstack-poteto", Name: "poteto-mode", Scope: "pstack", Enabled: true, Content: "# Poteto"},
			{ID: "sk-pstack-leaf", Name: "principle-foundational-thinking", Scope: "pstack", Enabled: true, DisableModelInvocation: true, Content: "# Leaf"},
		},
	}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Skills = append([]protocol.Skill(nil), bk.personalSkills...)

	pg := pages.NewPages()
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})

	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1200, 900)
	tt.Frame()

	// 1. Initial hydration fetches pstack.status cleanly once.
	if bk.statusCalls != 1 {
		t.Fatalf("expected 1 initial pstack.status fetch, got %d", bk.statusCalls)
	}
	if err := tt.Click("pstack"); err != nil {
		t.Fatalf("click pstack tab: %v", err)
	}
	tt.Frame()
	if bk.statusCalls != 1 {
		t.Fatalf("expected no duplicate pstack.status fetch after already loaded, got %d", bk.statusCalls)
	}
	if !tt.HasText("Not installed") || !tt.HasText("Install pstack") {
		t.Fatalf("expected uninstalled pstack status card and Install button; texts=%q", tt.Texts())
	}
	if tt.HasText("Uninstall") {
		t.Fatalf("expected Uninstall button hidden when not installed; texts=%q", tt.Texts())
	}

	// 2. Save repository URL via pstack.setConfig.
	pg.Explore.PstackRepo.Set("acme/pstack-releases")
	tt.Frame()
	if err := tt.Click("Save repository"); err != nil {
		t.Fatalf("click Save repository: %v", err)
	}
	tt.Frame()
	if len(bk.setConfigCalls) != 1 || bk.setConfigCalls[0].Repo == nil || *bk.setConfigCalls[0].Repo != "acme/pstack-releases" {
		t.Fatalf("unexpected setConfig repo calls: %+v", bk.setConfigCalls)
	}
	if bk.listSkillsCalls != 1 {
		t.Fatalf("expected skill.list refresh after pstack.setConfig, got %d", bk.listSkillsCalls)
	}

	// 3. Install with custom source override -> transitions to installed and refreshes skills.
	pg.Explore.PstackSource.Set("/tmp/local-pstack.tar.gz")
	tt.Frame()
	if err := tt.Click("Install pstack"); err != nil {
		t.Fatalf("click Install pstack: %v", err)
	}
	tt.Frame()
	if len(bk.installCalls) != 1 || bk.installCalls[0].Source != "/tmp/local-pstack.tar.gz" || bk.installCalls[0].Repo != "acme/pstack-releases" {
		t.Fatalf("unexpected pstack.install calls: %+v", bk.installCalls)
	}
	if len(bk.setConfigCalls) != 2 || bk.setConfigCalls[1].Enabled == nil || !*bk.setConfigCalls[1].Enabled {
		t.Fatalf("expected fresh install to enable pstack via setConfig, got %+v", bk.setConfigCalls)
	}
	if len(st.Skills) != 3 {
		t.Fatalf("expected st.Skills refreshed with pstack skills after install, got %d", len(st.Skills))
	}
	if len(bk.createdThreads) != 1 || st.ActiveRoute().Kind != state.RouteThread {
		t.Fatalf("expected fresh install to open a setup thread, created=%+v route=%+v", bk.createdThreads, st.ActiveRoute())
	}
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})
	tt.Frame()
	if !tt.HasText("1.0.0 (abcdef1)") || !tt.HasText("Enabled") || !tt.HasText("Compatible") || !tt.HasText("Reinstall") || !tt.HasText("Uninstall") {
		t.Fatalf("expected installed status details, Reinstall, and Uninstall; texts=%q", tt.Texts())
	}

	// 4. Disable loading toggle -> pauses pstack skills without uninstalling.
	if err := tt.Click("Toggle Enable pstack loading"); err != nil {
		t.Fatalf("click Toggle Enable pstack loading switch: %v", err)
	}
	tt.Frame()
	if len(bk.setConfigCalls) != 3 || bk.setConfigCalls[2].Enabled == nil || *bk.setConfigCalls[2].Enabled {
		t.Fatalf("expected setConfig Enabled=false, got %+v", bk.setConfigCalls)
	}
	if len(st.Skills) != 1 {
		t.Fatalf("expected pstack skills hidden from st.Skills when disabled, got %+v", st.Skills)
	}
	if !tt.HasText("Disabled") || !tt.HasText("Uninstall") {
		t.Fatalf("expected Disabled chip and Uninstall still visible while paused; texts=%q", tt.Texts())
	}

	// 5. Auto-update toggle persists via pstack.setConfig.
	if err := tt.Click("Toggle Auto-update pstack"); err != nil {
		t.Fatalf("click Toggle Auto-update pstack switch: %v", err)
	}
	tt.Frame()
	if len(bk.setConfigCalls) != 4 || bk.setConfigCalls[3].AutoUpdate == nil || !*bk.setConfigCalls[3].AutoUpdate {
		t.Fatalf("expected setConfig AutoUpdate=true, got %+v", bk.setConfigCalls)
	}

	// 6. Check updates -> surfaces Update available and "Update to <ver>".
	now := time.Now()
	bk.nextCheckUpdate = &protocol.PstackStatus{
		Enabled:          false,
		AutoUpdate:       true,
		Repo:             "acme/pstack-releases",
		Installed:        true,
		InstalledVersion: "1.0.0",
		UpstreamSHA:      "abcdef1234567",
		SkillCount:       62,
		PackDir:          "/tmp/nova/pstack/pack",
		ModelsPath:       "/tmp/nova/pstack/models.md",
		ModelsSheet:      "# defaults: 3\n# budget: medium\n",
		LatestVersion:    "1.1.0",
		MinNovaVersion:   "0.4.0",
		UpdateAvailable:  true,
		Compatible:       true,
		LastCheckedAt:    &now,
	}
	if err := tt.Click("Check updates"); err != nil {
		t.Fatalf("click Check updates: %v", err)
	}
	tt.Frame()
	if len(bk.checkUpdateCalls) != 1 || !bk.checkUpdateCalls[0].Force {
		t.Fatalf("unexpected checkUpdate calls: %+v", bk.checkUpdateCalls)
	}
	if !tt.HasText("Update available") || !tt.HasText("Update to 1.1.0") {
		t.Fatalf("expected Update available chip and Update to 1.1.0 button; texts=%q", tt.Texts())
	}

	// 7. Unsaved models.md edits survive external status updates and save via pstack.saveModels.
	// Raw edits happen in Raw mode; the test writes the bound signal directly.
	if err := tt.Click("Raw"); err != nil {
		t.Fatalf("click Raw editor mode: %v", err)
	}
	tt.Frame()
	const editedModels = "# defaults: 3\nfeature, refactoring: claude/claude-opus-4-6 effort=high\n"
	pg.Explore.PstackModels.Set(editedModels)
	tt.Frame()
	st.Pstack.Status.ModelsSheet = "# external refresh should not clobber\n"
	st.Touch(state.DomainData)
	tt.Frame()
	if got := pg.Explore.PstackModels.Peek(); got != editedModels {
		t.Fatalf("external status refresh clobbered user's unsaved models.md edit: got %q, want %q", got, editedModels)
	}
	if err := tt.Click("Save models.md"); err != nil {
		t.Fatalf("click Save models.md: %v", err)
	}
	tt.Frame()
	if len(bk.saveModelsCalls) != 1 || bk.saveModelsCalls[0].Content != editedModels {
		t.Fatalf("unexpected saveModels calls: %+v", bk.saveModelsCalls)
	}

	// 8. Error state and incompatible badge render cleanly across frames.
	bk.failMethod = protocol.MethodPstackCheckUpdate
	bk.failErr = errors.New("manifest checksum mismatch")
	if err := tt.Click("Check updates"); err != nil {
		t.Fatalf("click Check updates for error path: %v", err)
	}
	tt.Frame()
	if !tt.HasText("manifest checksum mismatch") {
		t.Fatalf("expected error banner displaying failure message; texts=%q", tt.Texts())
	}
	bk.failMethod = ""
	bk.failErr = nil

	st.Pstack.Status.Compatible = false
	st.Pstack.Status.MinNovaVersion = "9.9.0"
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("Requires Nova 9.9.0") {
		t.Fatalf("expected incompatible min Nova version badge; texts=%q", tt.Texts())
	}

	// CDC skills hint triggers a pstack.status refresh cleanly.
	beforeHintCalls := bk.statusCalls
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableSkills, Seq: 42})
	tt.Frame()
	if bk.statusCalls != beforeHintCalls+1 {
		t.Fatalf("expected pstack.status refresh on TableSkills hint, calls before=%d after=%d", beforeHintCalls, bk.statusCalls)
	}

	// 9. Uninstall removes bundle, refreshes skills, and hides Uninstall button.
	if err := tt.Click("Uninstall"); err != nil {
		t.Fatalf("click Uninstall: %v", err)
	}
	tt.Frame()
	if len(bk.uninstallCalls) != 1 || bk.uninstallCalls[0].RemoveModels {
		t.Fatalf("expected uninstall with RemoveModels=false, got %+v", bk.uninstallCalls)
	}
	if !tt.HasText("Not installed") || !tt.HasText("Install pstack") {
		t.Fatalf("expected Not installed state after uninstall; texts=%q", tt.Texts())
	}
	if tt.HasText("Uninstall") {
		t.Fatalf("expected Uninstall button hidden after uninstall; texts=%q", tt.Texts())
	}

	// 10. ResetForHubSwitch clears PstackState cleanly.
	st.Pstack.Loaded = true
	st.Pstack.Error = "stale error"
	st.ResetForHubSwitch()
	if st.Pstack.Loaded || st.Pstack.Error != "" || st.Pstack.Status.Installed {
		t.Fatalf("expected ResetForHubSwitch to clear PstackState, got %+v", st.Pstack)
	}
}

func pstackTestProviders() []protocol.ProviderInfo {
	return []protocol.ProviderInfo{
		{
			ID: "claudeAgent", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "claude-opus-5-5",
			Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high", "xhigh", "max"}},
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-5-5", ProviderID: "claudeAgent", Name: "Opus 5.5", Enabled: true},
				{ID: "claude-sonnet-5-5", ProviderID: "claudeAgent", Name: "Sonnet 5.5", Enabled: true},
			},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, DefaultModel: "gpt-6.2-sol",
			Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high"}},
			Models: []protocol.ModelInfo{
				{ID: "gpt-6.2-sol", ProviderID: "codex", Name: "GPT-6.2 Sol", Enabled: true},
			},
		},
	}
}

func openPstackTab(t *testing.T, st *state.AppState) (*pages.Pages, *ui.Tester) {
	t.Helper()
	pg := pages.NewPages()
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1400, 2600)
	tt.Frame()
	if err := tt.Click("pstack"); err != nil {
		t.Fatalf("click pstack tab: %v", err)
	}
	tt.Frame()
	return pg, tt
}

func clickPath(t *testing.T, tt *ui.Tester, labels ...string) {
	t.Helper()
	for _, l := range labels {
		if err := tt.Click(l); err != nil {
			t.Fatalf("click %q: %v", l, err)
		}
		tt.Frame()
	}
}

func TestExplorePstackModelSheetVisualEditor(t *testing.T) {
	const original = "# defaults: 3\n" +
		"# budget: medium (high)\n" +
		"feature, refactoring: claudeAgent/claude-opus-5-5 effort=high\n" +
		"interrogate reviewers: codex/gpt-6.2-sol reasoningEffort=medium\n" +
		"my custom role: claudeAgent/claude-haiku-5-5 effort=low\n"
	bk := &pstackTestBackend{status: protocol.PstackStatus{
		Installed: true, Enabled: true, Compatible: true, SkillCount: 3,
		ModelsPath: "/tmp/nova/pstack/models.md", ModelsSheet: original,
	}}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.SetProviders(pstackTestProviders())
	pg, tt := openPstackTab(t, st)

	if got := pg.Explore.PstackModels.Peek(); got != original {
		t.Fatalf("rendering the visual editor rewrote models.md: got %q", got)
	}
	for _, want := range []string{"Model Sheet", "Reasoning budget", "Session preamble hook", "Feature & refactoring", "Opus 5.5", "High", "GPT-6.2 Sol", "Custom roles", "my custom role", "claudeAgent/claude-haiku-5-5 effort=low", "Using skill defaults. Add models to customize this panel."} {
		if !tt.HasText(want) {
			t.Fatalf("expected visual editor to show %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Unsaved changes") {
		t.Fatalf("expected a clean sheet on load; texts=%q", tt.Texts())
	}
	if !tt.Checked("Medium") || !tt.Checked("Toggle Session preamble hook") {
		t.Fatalf("expected Medium budget and hook on from the parsed sheet")
	}
	if !tt.HasText("Needs 2+ families") {
		t.Fatalf("expected single-family panel warning on load; texts=%q", tt.Texts())
	}

	clickPath(t, tt, "Feature & refactoring model", "Sonnet 5.5")
	clickPath(t, tt, "Feature & refactoring effort", "XHigh")
	// Switching to a provider without xhigh clamps effort to high and writes effort=.
	clickPath(t, tt, "Feature & refactoring model", "GPT-6.2 Sol")
	if !strings.Contains(pg.Explore.PstackModels.Peek(), "feature, refactoring: codex/gpt-6.2-sol effort=high\n") {
		t.Fatalf("expected codex pick to clamp xhigh->high and write effort=, got %q", pg.Explore.PstackModels.Peek())
	}
	clickPath(t, tt, "Large")
	if !strings.Contains(pg.Explore.PstackModels.Peek(), "feature, refactoring: codex/gpt-6.2-sol effort=high\n") {
		t.Fatalf("expected Large budget to clamp codex effort to high, got %q", pg.Explore.PstackModels.Peek())
	}
	clickPath(t, tt, "Medium")
	clickPath(t, tt, "Feature & refactoring model", "Sonnet 5.5")
	clickPath(t, tt, "Feature & refactoring effort", "XHigh")
	clickPath(t, tt, "Add model to Interrogate reviewers", "Opus 5.5")
	if tt.HasText("Needs 2+ families") {
		t.Fatalf("expected warning to clear once panel spans 2 families; texts=%q", tt.Texts())
	}
	clickPath(t, tt, "Remove Interrogate reviewers slot 1")
	if !tt.HasText("Needs 2+ families") {
		t.Fatalf("expected warning to return with 1 family; texts=%q", tt.Texts())
	}
	clickPath(t, tt, "Toggle Session preamble hook")
	clickPath(t, tt, "Large")

	const want = "# defaults: 3\n" +
		"# budget: large (xhigh)\n" +
		"feature, refactoring: claudeAgent/claude-sonnet-5-5 effort=xhigh\n" +
		"interrogate reviewers: claudeAgent/claude-opus-5-5 effort=high\n" +
		"my custom role: claudeAgent/claude-haiku-5-5 effort=xhigh\n" +
		"session hook: off\n"
	if got := pg.Explore.PstackModels.Peek(); got != want {
		t.Fatalf("visual edits produced %q, want %q", got, want)
	}
	if !tt.HasText("Unsaved changes") || !tt.HasText("my custom role") {
		t.Fatalf("expected Unsaved changes chip and preserved custom role; texts=%q", tt.Texts())
	}

	clickPath(t, tt, "Raw")
	if _, ok := tt.Find("pstack models.md"); !ok {
		t.Fatalf("expected Raw mode to show the models.md text area; texts=%q", tt.Texts())
	}
	clickPath(t, tt, "Save models.md")
	if len(bk.saveModelsCalls) != 1 || bk.saveModelsCalls[0].Content != want {
		t.Fatalf("unexpected saveModels calls: %+v", bk.saveModelsCalls)
	}
	if tt.HasText("Unsaved changes") {
		t.Fatalf("expected clean state after save; texts=%q", tt.Texts())
	}
}

func TestExplorePstackSetupThreadOnFreshInstallAndRunSetup(t *testing.T) {
	const setupSkill = "# Setup pstack\n\nDetect providers and write models.md."
	bk := &pstackTestBackend{
		status: protocol.PstackStatus{ModelsPath: "/tmp/nova/pstack/models.md"},
		pstackSkills: []protocol.Skill{
			{ID: "sk-setup", Name: "setup-pstack", Scope: "pstack", Enabled: true, Content: "\n" + setupSkill + "\n"},
		},
	}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.SetProviders(pstackTestProviders())
	st.Preferences.DefaultProviderID = "codex"
	st.Preferences.DefaultModelID = "gpt-6.2-sol"
	st.Preferences.DefaultEffort = protocol.ReasoningEffort("high")
	_, tt := openPstackTab(t, st)

	clickPath(t, tt, "Install pstack")
	if len(bk.installCalls) != 1 {
		t.Fatalf("expected one pstack.install, got %+v", bk.installCalls)
	}
	if len(bk.setConfigCalls) != 1 || bk.setConfigCalls[0].Enabled == nil || !*bk.setConfigCalls[0].Enabled {
		t.Fatalf("expected fresh install to enable pstack, got %+v", bk.setConfigCalls)
	}
	if bk.listSkillsCalls == 0 {
		t.Fatalf("expected skill list refresh after install")
	}
	wantParams := protocol.ThreadCreateParams{
		Title: "Setup pstack", WorktreeMode: "scratch",
		ProviderID: "codex", ModelID: "gpt-6.2-sol", Effort: "high",
		InitialPrompt: setupSkill,
	}
	if len(bk.createdThreads) != 1 || !reflect.DeepEqual(bk.createdThreads[0], wantParams) {
		t.Fatalf("unexpected setup thread params: %+v", bk.createdThreads)
	}
	assertOpenedThread(t, st, "th-setup-1")

	// Reinstall never starts another setup thread on its own.
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "skills"})
	tt.Frame()
	clickPath(t, tt, "Reinstall")
	if len(bk.installCalls) != 2 || len(bk.createdThreads) != 1 || len(bk.setConfigCalls) != 1 {
		t.Fatalf("reinstall should not enable or create threads: installs=%d threads=%d setConfig=%d", len(bk.installCalls), len(bk.createdThreads), len(bk.setConfigCalls))
	}

	// Pause pstack, then click Run setup: it re-enables pstack, refreshes skills,
	// and launches the installed setup-pstack prompt.
	clickPath(t, tt, "Toggle Enable pstack loading")
	if len(st.Skills) != 0 {
		t.Fatalf("expected skills paused while disabled, got %+v", st.Skills)
	}
	clickPath(t, tt, "Run setup")
	if len(bk.createdThreads) != 2 || bk.createdThreads[1].Title != "Setup pstack" || bk.createdThreads[1].InitialPrompt != setupSkill {
		t.Fatalf("unexpected Run setup thread params: %+v", bk.createdThreads)
	}
	if !st.Pstack.Status.Enabled {
		t.Fatalf("expected Run setup to re-enable pstack loading")
	}
	assertOpenedThread(t, st, "th-setup-2")
}

func assertOpenedThread(t *testing.T, st *state.AppState, id string) {
	t.Helper()
	if r := st.ActiveRoute(); r.Kind != state.RouteThread || r.ID != id {
		t.Fatalf("expected active route on thread %s, got %+v", id, r)
	}
	found := false
	for _, th := range st.Threads {
		found = found || th.ID == id
	}
	if !found {
		t.Fatalf("expected thread %s upserted into st.Threads", id)
	}
}
