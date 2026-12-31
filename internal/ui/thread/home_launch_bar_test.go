package thread_test

import (
	"slices"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const longWorktreeBranch = "glitched-nova/Fix--11--timeline-collapsibles-flash-expanded"

func newLaunchBarState(t *testing.T, mb *mockBackend) *state.AppState {
	t.Helper()
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "host-linux-1", Name: "linux-box", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH, Status: protocol.HostStatusOnline, Enabled: true},
	}
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/tmp/glitched-nova", DefaultBranch: "main"},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true}}},
	})
	return st
}

func newHomeTester(t *testing.T, st *state.AppState) *ui.Tester {
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(tt.Close)
	return tt
}

func mustAccess(t *testing.T, tt *ui.Tester, name string) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessNamed(name)
	if !ok {
		t.Fatalf("expected element %q; texts=%q", name, tt.Texts())
	}
	return info
}

func drawnMenuLabels(tt *ui.Tester) []string {
	var out []string
	for _, a := range tt.AccessAll() {
		switch a.Role {
		case ui.RoleMenuItem, ui.RoleMenuItemCheckBox, ui.RoleMenuItemRadio:
			out = append(out, a.Name)
		}
	}
	return out
}

func chooseRunOn(t *testing.T, tt *ui.Tester, current, item string) {
	t.Helper()
	if err := tt.Click("Run on: " + current); err != nil {
		t.Fatalf("open Worktree menu: %v", err)
	}
	if err := chooseMenuItem(tt, item); err != nil {
		t.Fatalf("choose %q: %v; menu=%q texts=%q", item, err, drawnMenuLabels(tt), tt.Texts())
	}
	tt.Frame()
}

func startHomeThread(t *testing.T, tt *ui.Tester, prompt string) {
	t.Helper()
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type(prompt)
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start: %v", err)
	}
}

func TestHomeLaunchBarLongBranchStaysOnOneRow(t *testing.T) {
	mb := &mockBackend{branchesRes: protocol.GitBranchesResult{
		Current:  longWorktreeBranch,
		Branches: []string{"main", longWorktreeBranch},
	}}
	st := newLaunchBarState(t, mb)
	tt := newHomeTester(t, st)

	// assertChipsFit checks the launch bar chips stay inside the window and
	// none covers another. The bar may wrap or tier.
	assertChipsFit := func(runOn, branchName string) {
		t.Helper()
		names := []string{"Host: Local Mac", "Project: glitched-nova", "Run on: " + runOn, branchName}
		boxes := make([]ui.Rect, len(names))
		for i, name := range names {
			boxes[i] = mustAccess(t, tt, name).Bounds
		}
		for i, a := range boxes {
			if a.W <= 0 || a.X < 0 || a.X+a.W > 1280 {
				t.Fatalf("%q at %+v leaves the 1280pt window", names[i], a)
			}
			for j := i + 1; j < len(boxes); j++ {
				if b := boxes[j]; a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
					t.Fatalf("%q at %+v covers %q at %+v", names[i], a, names[j], b)
				}
			}
		}
	}

	chooseRunOn(t, tt, "New Worktree", "Current Checkout")
	branch := mustAccess(t, tt, "Branch: "+longWorktreeBranch)
	if branch.Description != "Current checkout branch: "+longWorktreeBranch {
		t.Fatalf("branch tooltip = %q", branch.Description)
	}
	if texts := tt.Texts(); !slices.Contains(texts, "glitched-nova/Fix--11…") || slices.Contains(texts, longWorktreeBranch) {
		t.Fatalf("expected the branch truncated to 22 runes; texts=%q", tt.Texts())
	}
	assertChipsFit("Current Checkout", "Branch: "+longWorktreeBranch)

	chooseRunOn(t, tt, "Current Checkout", "New Worktree")
	if err := tt.Click("Base branch: main"); err != nil {
		t.Fatalf("open base branch menu: %v", err)
	}
	if err := chooseMenuItem(tt, longWorktreeBranch); err != nil {
		t.Fatalf("choose long base branch: %v", err)
	}
	tt.Frame()
	if !slices.Contains(tt.Texts(), "from glitched-nova/Fix--…") {
		t.Fatalf("expected the base branch truncated to 20 runes; texts=%q", tt.Texts())
	}
	assertChipsFit("New Worktree", "Base branch: "+longWorktreeBranch)
}

func TestHomeNewWorktreeBaseBranchIgnoresCheckedOutWorktreeBranch(t *testing.T) {
	mb := &mockBackend{branchesRes: protocol.GitBranchesResult{
		Current:  longWorktreeBranch,
		Branches: []string{"glitched-nova/older-task", "develop", "main", longWorktreeBranch},
	}}
	st := newLaunchBarState(t, mb)
	tt := newHomeTester(t, st)

	mustAccess(t, tt, "Run on: New Worktree")
	base := mustAccess(t, tt, "Base branch: main")
	if base.Description != "Base branch: main (new worktree branches from this ref)" {
		t.Fatalf("base branch tooltip = %q", base.Description)
	}
	if !tt.HasText("from main") {
		t.Fatalf("expected 'from main'; texts=%q", tt.Texts())
	}

	if err := tt.Click("Base branch: main"); err != nil {
		t.Fatalf("open base branch menu: %v", err)
	}
	for _, want := range []string{"main", "develop", longWorktreeBranch, "glitched-nova/older-task"} {
		if !tt.HasText(want) {
			t.Fatalf("base branch menu missing %q; menu=%q texts=%q", want, drawnMenuLabels(tt), tt.Texts())
		}
	}
	if err := chooseMenuItem(tt, "develop"); err != nil {
		t.Fatalf("choose develop: %v", err)
	}
	tt.Frame()
	mustAccess(t, tt, "Base branch: develop")

	startHomeThread(t, tt, "Ship it")
	if len(mb.createdThreads) != 1 {
		t.Fatalf("expected one thread.create, got %+v", mb.createdThreads)
	}
	if got := mb.createdThreads[0]; got.WorktreeMode != "worktree" || got.BaseBranch != "develop" {
		t.Fatalf("thread.create mode=%q base=%q, want worktree/develop", got.WorktreeMode, got.BaseBranch)
	}
}

func TestHomeExistingWorktreeOneClickKeepsBaseBranch(t *testing.T) {
	wtPath := "/tmp/nova/worktrees/payments-wt"
	mb := &mockBackend{
		branchesRes: protocol.GitBranchesResult{Current: "main", Branches: []string{"main", "feat/payments"}},
		branchesFor: map[string]protocol.GitBranchesResult{
			"|" + wtPath: {Current: "feat/payments", Branches: []string{"main", "feat/payments"}},
		},
	}
	st := newLaunchBarState(t, mb)
	st.Worktrees = []protocol.Worktree{
		{ID: "wt-1", ProjectID: "proj-1", Name: "payments-wt", Path: wtPath, Branch: "feat/payments", Dirty: true},
	}
	tt := newHomeTester(t, st)

	if err := tt.Click("Run on: New Worktree"); err != nil {
		t.Fatalf("open Worktree menu: %v", err)
	}
	want := []string{"New Worktree", "Current Checkout", "Existing worktrees", "payments-wt (feat/payments) · dirty", "Enter custom path…"}
	if got := drawnMenuLabels(tt); !slices.Equal(got, want) {
		t.Fatalf("Worktree menu = %q, want %q", got, want)
	}
	if err := chooseMenuItem(tt, "payments-wt (feat/payments) · dirty"); err != nil {
		t.Fatalf("choose worktree: %v", err)
	}
	tt.Frame()

	chip := mustAccess(t, tt, "Run on: payments-wt")
	if chip.Description != "Worktree: payments-wt — "+wtPath {
		t.Fatalf("worktree tooltip = %q", chip.Description)
	}
	if !tt.HasText("dirty") {
		t.Fatalf("expected dirty badge; texts=%q", tt.Texts())
	}
	if b := mustAccess(t, tt, "Branch: feat/payments"); b.Description != "Worktree branch: feat/payments" {
		t.Fatalf("worktree branch tooltip = %q", b.Description)
	}
	if _, ok := tt.AccessNamed("Base branch: feat/payments"); ok {
		t.Fatal("existing worktree must not offer a base-branch picker")
	}
	if !slices.ContainsFunc(mb.branchCalls, func(p protocol.GitStatusParams) bool { return p.WorktreePath == wtPath }) {
		t.Fatalf("expected git.branches for the selected worktree, got %+v", mb.branchCalls)
	}

	startHomeThread(t, tt, "Continue payments")
	if len(mb.createdThreads) != 1 {
		t.Fatalf("expected one thread.create, got %+v", mb.createdThreads)
	}
	if got := mb.createdThreads[0]; got.WorktreeMode != "existing_worktree" || got.WorktreePath != wtPath || got.BaseBranch != "feat/payments" {
		t.Fatalf("thread.create = mode %q path %q base %q", got.WorktreeMode, got.WorktreePath, got.BaseBranch)
	}

	chooseRunOn(t, tt, "payments-wt", "New Worktree")
	mustAccess(t, tt, "Base branch: main")
	if tt.HasText("dirty") {
		t.Fatalf("dirty badge must leave with the existing worktree; texts=%q", tt.Texts())
	}
}

func TestHomeCurrentCheckoutShowsLiveBranchReadOnly(t *testing.T) {
	mb := &mockBackend{branchesRes: protocol.GitBranchesResult{Current: "feat/live", Branches: []string{"main", "feat/live"}}}
	st := newLaunchBarState(t, mb)
	tt := newHomeTester(t, st)

	chooseRunOn(t, tt, "New Worktree", "Current Checkout")
	if c := mustAccess(t, tt, "Run on: Current Checkout"); c.Description != "Current Checkout: /tmp/glitched-nova" {
		t.Fatalf("checkout tooltip = %q", c.Description)
	}
	mustAccess(t, tt, "Branch: feat/live")
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && len(a.Name) > len("Base branch:") && a.Name[:len("Base branch:")] == "Base branch:" {
			t.Fatalf("Current Checkout must not show a base-branch button, found %q", a.Name)
		}
	}
	if err := tt.Click("Branch: feat/live"); err != nil {
		t.Fatalf("click read-only chip: %v", err)
	}
	if m := drawnMenuLabels(tt); len(m) > 0 {
		t.Fatalf("read-only branch chip opened a menu: %q", m)
	}

	startHomeThread(t, tt, "Fix it here")
	if len(mb.createdThreads) != 1 {
		t.Fatalf("expected one thread.create, got %+v", mb.createdThreads)
	}
	if got := mb.createdThreads[0]; got.WorktreeMode != "checkout" || got.BaseBranch != "feat/live" {
		t.Fatalf("thread.create mode=%q base=%q, want checkout/feat/live", got.WorktreeMode, got.BaseBranch)
	}
}

func TestHomeBranchesLoadPerHost(t *testing.T) {
	const root = "/srv/repo"
	mb := &mockBackend{branchesFor: map[string]protocol.GitBranchesResult{
		"|" + root:             {Current: "local-branch", Branches: []string{"main", "local-branch"}},
		"host-linux-1|" + root: {Current: "remote-branch", Branches: []string{"main", "remote-branch"}},
	}}
	st := newLaunchBarState(t, mb)
	st.Projects = []protocol.Project{
		{ID: "proj-local", Name: "local-repo", RootPath: root, DefaultBranch: "main"},
		{ID: "proj-linux", HostID: "host-linux-1", Name: "linux-repo", RootPath: root, DefaultBranch: "main"},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	tt := newHomeTester(t, st)

	chooseRunOn(t, tt, "New Worktree", "Current Checkout")
	mustAccess(t, tt, "Branch: local-branch")

	if err := tt.Click("Host: Local Mac"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if err := chooseMenuItem(tt, "linux-box"); err != nil {
		t.Fatalf("choose linux-box: %v", err)
	}
	tt.Frame()
	// NEW-03. All three parts of the destination show before sending.
	mustAccess(t, tt, "Host: linux-box")
	mustAccess(t, tt, "Project: linux-repo")
	mustAccess(t, tt, "Branch: remote-branch")
	if !slices.ContainsFunc(mb.branchCalls, func(p protocol.GitStatusParams) bool {
		return p.HostID == "host-linux-1" && p.WorktreePath == root
	}) {
		t.Fatalf("expected git.branches with HostID host-linux-1, got %+v", mb.branchCalls)
	}

	if err := tt.Click("Host: linux-box"); err != nil {
		t.Fatalf("reopen Host menu: %v", err)
	}
	if err := chooseMenuItem(tt, "Cloud"); err != nil {
		t.Fatalf("choose Cloud: %v; menu=%q", err, drawnMenuLabels(tt))
	}
	tt.Frame()
	cloudID := state.CloudProviderHostID(protocol.SandboxProviderBoat)
	for _, p := range mb.branchCalls {
		if p.HostID == cloudID {
			t.Fatalf("cloud sandbox host must not call git.branches, got %+v", p)
		}
	}
	mustAccess(t, tt, "Base branch: main")
	if err := tt.Click("Base branch: main"); err != nil {
		t.Fatalf("open cloud base branch menu: %v", err)
	}
	if !slices.Contains(drawnMenuLabels(tt), "local-branch") {
		t.Fatalf("cloud launch for local project should still list source branches; menu=%q", drawnMenuLabels(tt))
	}
}

func TestHomeExistingWorktreePrefersLiveBranchOverStaleCache(t *testing.T) {
	wtPath := "/tmp/nova/worktrees/payments-wt"
	mb := &mockBackend{
		branchesRes: protocol.GitBranchesResult{Current: "main", Branches: []string{"main"}},
		branchesFor: map[string]protocol.GitBranchesResult{
			"|" + wtPath: {Current: "release", Branches: []string{"main", "release"}},
		},
	}
	st := newLaunchBarState(t, mb)
	st.Worktrees = []protocol.Worktree{
		{ID: "wt-1", ProjectID: "proj-1", Name: "payments-wt", Path: wtPath, Branch: "feat/stale"},
	}
	tt := newHomeTester(t, st)

	chooseRunOn(t, tt, "New Worktree", "payments-wt (feat/stale)")
	mustAccess(t, tt, "Branch: release")
}

func TestHomeNewWorktreeAvoidsWorktreeBranchFallbackWithoutMainOrMaster(t *testing.T) {
	mb := &mockBackend{branchesRes: protocol.GitBranchesResult{
		Current:  longWorktreeBranch,
		Branches: []string{longWorktreeBranch, "develop"},
	}}
	st := newLaunchBarState(t, mb)
	st.Projects[0].DefaultBranch = "removed-default"
	tt := newHomeTester(t, st)

	mustAccess(t, tt, "Base branch: develop")
}

// Home fits its place exactly, so it has nothing to scroll and no bar (322).
func TestHomeHasNothingToScroll(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p", Name: "One", RootPath: "/one"}}
	for _, h := range []float32{760, 901, 1100} {
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			// What is around Home takes more of the window than it knows.
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Style(s.Height(90), s.NoShrink(true))
				thread.HomeView(st)
			})
		}, 1200, h)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.Frame()
		if p := (ui.Point{X: 40, Y: 400}); tt.SurfaceScrollsAt(p, -10) || tt.SurfaceScrollsAt(p, 10) {
			t.Errorf("Home scrolls in a window %v high", h)
		}
	}
}

// The hub has to know whether a sandbox's branch was picked: one that was must
// be on the Git remote.
func TestSandboxGetsOnlyAPickedBranch(t *testing.T) {
	for _, tc := range []struct{ projectDefault, pick string }{
		{"main", ""}, {"main", "main"}, {"main", "develop"}, {"not-listed", ""}, {"not-listed", "not-listed"}, {"not-listed", "main"},
	} {
		pick := tc.pick
		t.Run(tc.projectDefault+", picked "+pick, func(t *testing.T) {
			mb := &mockBackend{branchesRes: protocol.GitBranchesResult{Current: "develop", Branches: []string{"develop", "main"}}}
			st := newLaunchBarState(t, mb)
			st.Projects[0].RepoIdentity = "https://github.com/org/repo.git"
			st.Projects[0].DefaultBranch = tc.projectDefault
			st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
			choose := func(tt *ui.Tester) {
				t.Helper()
				mustAccess(t, tt, "Base branch: "+tc.projectDefault)
				if pick == "" {
					return
				}
				if err := tt.Click("Base branch: " + tc.projectDefault); err != nil {
					t.Fatal(err)
				}
				if err := chooseMenuItem(tt, pick); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				mustAccess(t, tt, "Base branch: "+pick)
			}

			cfg := &thread.LaunchConfig{HostID: "cloud:boat", ProjectID: "proj-1", Captain: true}
			captain := ui.NewTester(func() {
				theme.ApplyTheme(true, s.Color{})
				thread.RenderLaunchPickers(st, "captain-new", cfg, protocol.PermissionFullAccess)
			}, 900, 300)
			t.Cleanup(captain.Close)
			choose(captain)
			if cfg.HostID != "cloud:boat" || cfg.Branch != pick {
				t.Errorf("a Captain on %q gets %q", cfg.HostID, cfg.Branch)
			}

			home := newHomeTester(t, st)
			if err := home.Click("Host: Local Mac"); err != nil {
				t.Fatal(err)
			}
			if err := chooseMenuItem(home, "Cloud"); err != nil {
				t.Fatal(err)
			}
			home.Frame()
			choose(home)
			startHomeThread(t, home, "Ship it")
			if len(mb.createdThreads) != 1 || mb.createdThreads[0].HostID != "cloud:boat" || mb.createdThreads[0].BaseBranch != pick {
				t.Errorf("a thread gets %+v", mb.createdThreads)
			}
		})
	}
}
