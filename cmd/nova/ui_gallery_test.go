//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// galleryEnv names the output directory. The gallery test skips without it.
const galleryEnv = "NOVA_UI_GALLERY"

// gallery is one mounted window: the real RouteRenderer and RootView over a
// fixture AppState, inside a headless tester.
type gallery struct {
	t     *testing.T
	st    *state.AppState
	pg    *pages.Pages
	panes *panes.Manager
	tt    *ui.Tester
}

type galleryScene struct {
	name  string
	empty bool             // start from an empty AppState instead of the fixture
	view  func()           // renders in place of the app shell
	setup func(g *gallery) // runs after the first frame
	still bool             // setup leaves a frame mid-animation; skip the final settle
	// start is the page the app opens on instead of the home page, whose wave
	// is slow to draw on the CPU.
	start state.Route
}

func nav(r state.Route) func(*gallery) {
	return func(g *gallery) { g.st.Navigate(r) }
}

func openThread(id string) func(*gallery) {
	return func(g *gallery) { g.st.OpenOrFocusThread(id) }
}

func openThreadWithPane(id string, kind state.PaneKind, title string) func(*gallery) {
	return func(g *gallery) {
		g.st.OpenOrFocusThread(id)
		g.settle()
		g.st.OpenPaneTab(id, "", state.PaneTab{Kind: kind, Title: title, Closable: true})
	}
}

// chatScrolledUp opens the long chat and wheels up `steps` times by 300pt
// from the bottom. A downward wheel snaps the chat back to the latest
// message, so scenes only ever scroll up.
func chatScrolledUp(steps int) func(*gallery) {
	return func(g *gallery) {
		g.st.OpenOrFocusThread(galleryChatThread)
		g.settle()
		for range steps {
			g.tt.Wheel(ui.Point{X: 550, Y: 400}, 0, -300, true, 0)
			g.tt.Frame()
		}
	}
}

// galleryDeleteMachine makes two threads ones of a sandbox that is gone.
func galleryDeleteMachine(g *gallery) {
	g.st.DeletedMachines = []protocol.DeletedMachine{{
		HostID: "sbx_boat_atlas", Name: "atlas-box", ProviderID: protocol.SandboxProviderBoat, Threads: 2,
		DeletedAt: time.Date(2026, 1, 9, 12, 0, 0, 0, time.UTC),
	}}
	n := 0
	for i := range g.st.Threads {
		th := &g.st.Threads[i]
		if th.ID == galleryChatThread || (n == 0 && th.Status == protocol.ThreadStatusIdle && th.Kind != protocol.ThreadKindSubagent) {
			if th.ID != galleryChatThread {
				n++
			}
			th.HostID, th.Status, th.ActiveRunID, th.NeedsAttention = "sbx_boat_atlas", protocol.ThreadStatusIdle, "", false
		}
	}
	delete(g.st.ActiveRequests, galleryChatThread) // The hub drops them.
	g.st.Touch(state.DomainData, state.DomainThreads)
}

// galleryNewCaptain opens New Captain, with sandboxes set up or not.
func galleryNewCaptain(ready bool) func(*gallery) {
	return func(g *gallery) {
		st := g.st
		st.SandboxProviders = nil
		for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderDocker} {
			st.SandboxProviders = append(st.SandboxProviders, protocol.SandboxProviderInfo{ID: id, Credentials: protocol.SandboxCredentialStatus{Configured: ready}})
		}
		if ready {
			st.Hosts = append(st.Hosts,
				protocol.Host{ID: "vps", Name: "build-server", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true},
				protocol.Host{ID: "sbx_boat_atlas", Name: "atlas-box", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Enabled: true, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "atlas"}})
			st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{ID: "atlas", ProviderID: protocol.SandboxProviderBoat, HostID: "sbx_boat_atlas", State: "running"})
			st.Projects = append(st.Projects, protocol.Project{ID: "atlas-app", HostID: "sbx_boat_atlas", Name: "atlas-app", RootPath: "/workspace/atlas-app", DefaultBranch: "main"})
		}
		st.Navigate(state.Route{Kind: state.RouteNew})
		st.OpenNewCaptainModal()
	}
}

// gallerySync shows a project's settings with the state of its sync with GitHub,
// or with what one sees before turning it on.
func gallerySync(id string, now *protocol.GitHubIssueSync) func(*gallery) {
	return func(g *gallery) {
		g.st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
		i := slices.IndexFunc(g.st.Projects, func(p protocol.Project) bool { return p.ID == id })
		g.st.Projects[i].GitHubIssues = now
		g.pg.Settings.SelectedProjectID.Set(id)
		if now == nil {
			g.settle()
			g.clickAccessPrefix("Sync issues with GitHub: ")
			g.settle()
			g.clickPrefix("Existing ones too")
		}
	}
}

func galleryScenes() []galleryScene {
	return []galleryScene{
		{name: "home-empty", empty: true, setup: nav(state.Route{Kind: state.RouteNew})},
		{name: "home", setup: nav(state.Route{Kind: state.RouteNew})},
		{name: "chat", setup: openThread(galleryChatThread)},
		{name: "chat-archived", setup: func(g *gallery) {
			g.st.UpdateThreadCopies(galleryChatThread, func(th *protocol.Thread) { th.Archived = true })
			openThread(galleryChatThread)(g)
		}},
		{name: "home-plan-mode", setup: func(g *gallery) {
			nav(state.Route{Kind: state.RouteNew})(g)
			g.settle()
			g.clickAccessPrefix("Access: ")
			g.clickAccessPrefix("Plan mode")
		}},
		{name: "chat-plan", setup: planScene("", "")},
		{name: "chat-plan-access", setup: func(g *gallery) {
			planScene("", "")(g)
			g.st.ActiveRequests[galleryChatThread][0].FullAccessProblem = "Claude Code was started without it. It can have it from your next message on."
			g.settle()
			g.clickAccessPrefix("Access for this plan")
		}},
		{name: "chat-plan-approved", setup: planScene("allow", "")},
		{name: "chat-plan-changes", setup: planScene("deny", "Leave the line numbers out, and scroll beyond 120 columns.")},
		{name: "chat-answers", setup: answersScene(false)},
		{name: "chat-answers-dismissed", setup: answersScene(true)},
		{name: "chat-top", setup: chatScrolledUp(80)},
		{name: "chat-code", setup: chatScrolledUp(3)},
		{name: "chat-table", setup: chatScrolledUp(4)},
		{name: "chat-tools-expanded", setup: func(g *gallery) {
			chatScrolledUp(80)(g)
			g.clickPrefix("Searched once, read a file, edited a file, ran a command")
			g.settle()
			g.tt.Wheel(ui.Point{X: 550, Y: 400}, 0, 130, true, 0) // out from behind the request
			g.clickPrefix("Thinking")
		}},
		{name: "chat-streaming", setup: openThread(galleryStreamThread)},
		{name: "chat-background", setup: backgroundScene(openThread(galleryStreamThread))},
		{name: "threads-background", setup: backgroundScene(nav(state.Route{Kind: state.RouteThreads}))},
		{name: "crew-background", setup: func(g *gallery) {
			crewList(1440)(g)
			for i := range g.st.Threads {
				if strings.HasPrefix(g.st.Threads[i].ID, "crew-more-1") {
					g.st.Threads[i].Status = protocol.ThreadStatusBackground
				}
			}
			g.st.Notify()
		}},
		{name: "threads", setup: nav(state.Route{Kind: state.RouteThreads})},
		{name: "issues-list", setup: nav(state.Route{Kind: state.RouteIssues})},
		{name: "issues-board", setup: func(g *gallery) {
			g.pg.Issues.SetViewMode(1)
			g.st.Navigate(state.Route{Kind: state.RouteIssues})
		}},
		{name: "issue-detail", setup: nav(state.Route{Kind: state.RouteIssueDetail, ID: galleryIssueID})},
		{name: "pulls", setup: nav(state.Route{Kind: state.RoutePulls})},
		{name: "pull-conflicts", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "glitched/hub-relay#58"})
			g.settle()
			g.tt.Wheel(ui.Point{X: 700, Y: 600}, 0, 2000, true, 0)
		}},
		{name: "pull-merge", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: galleryPullID})
			g.settle()
			g.tt.Wheel(ui.Point{X: 700, Y: 600}, 0, 900, true, 0)
			g.settle()
			g.clickPrefix("Squash & Merge")
		}},
		{name: "pull-new", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RoutePulls})
			g.settle()
			g.clickPrefix("New PR")
		}},
		{name: "chat-diffs-pr", setup: func(g *gallery) {
			openThreadWithPane(galleryChatThread, state.PaneDiffs, "Diffs")(g)
			g.settle()
			g.clickAccessPrefix("Open PR")
		}},
		{name: "pull-detail", setup: nav(state.Route{Kind: state.RoutePullDetail, ID: galleryPullID})},
		{name: "automations", setup: nav(state.Route{Kind: state.RouteAutomations})},
		{name: "automation-detail", setup: nav(state.Route{Kind: state.RouteAutomationDetail, ID: galleryAutomationID})},
		{name: "drive-files", setup: nav(state.Route{Kind: state.RouteDrive, ID: galleryVolumeID, SubPath: "notes/roadmap.md"})},
		{name: "drive-memory", setup: nav(state.Route{Kind: state.RouteDrive, Section: "memory"})},
		{name: "drive-skills", setup: nav(state.Route{Kind: state.RouteDrive, Section: "skills"})},
		{name: "drive-mcp", setup: nav(state.Route{Kind: state.RouteDrive, Section: "mcp"})},
		{name: "memory", setup: nav(state.Route{Kind: state.RouteMemory})},
		{name: "explore", setup: nav(state.Route{Kind: state.RouteExplore})},
		{name: "explore-skill-narrow", setup: func(g *gallery) {
			g.st.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "go-testing", Scope: "global", UpdateAvailable: true}}
			g.st.Navigate(state.Route{Kind: state.RouteExplore})
			g.pg.Explore.SelectedSkillID.Set("sk-1")
			g.tt.Resize(1024, 700)
		}},
		{name: "explore-remove-skill", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RouteExplore})
			g.pg.Explore.SelectedSkillID.Set("sk-1")
			g.settle()
			g.st.ConfirmRemoveSkill("sk-1", nil)
		}},
		{name: "settings-general", setup: nav(state.Route{Kind: state.RouteSettings, Section: "general"})},
		{name: "settings-appearance", setup: nav(state.Route{Kind: state.RouteSettings, Section: "appearance"})},
		{name: "settings-models", setup: nav(state.Route{Kind: state.RouteSettings, Section: "models"})},
		{name: "settings-project-github", setup: gallerySync("proj-hub", nil)},
		{name: "settings-project-github-on", setup: gallerySync("proj-nova", &protocol.GitHubIssueSync{Enabled: true, Repo: "acme/glitched-nova", Account: "maya"})},
		{name: "settings-project-github-problem", setup: gallerySync("proj-nova", &protocol.GitHubIssueSync{Repo: "acme/glitched-nova", Account: "maya", Problem: "The repository became public, so the sync stopped. Turn it on again if its issues may be public too."})},
		{name: "settings-instructions", setup: func(g *gallery) {
			g.st.Preferences.HeldFromSandboxes = []protocol.HeldText{{Name: "Crew prompt", Why: "Line 3 has something that looks like a password or a key."}}
			g.st.Navigate(state.Route{Kind: state.RouteSettings, Section: "instructions"})
		}},
		{name: "settings-usage", setup: nav(state.Route{Kind: state.RouteSettings, Section: "usage"})},
		{name: "command-palette", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RouteNew})
			g.st.ToggleCommandPalette(state.CmdModeSearch)
		}},
		{name: "command-palette-subagent", setup: func(g *gallery) {
			g.st.UpsertThread(protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: galleryChatThread, Title: "Compare how other apps wrap tables", Status: protocol.ThreadStatusWorking})
			g.st.Navigate(state.Route{Kind: state.RouteNew})
			g.st.ToggleCommandPalette(state.CmdModeSearch)
			g.settle()
			g.tt.Type("wrap apps")
		}},
		{name: "model-picker", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RouteNew})
			g.settle()
			g.clickAccessPrefix("Model: ")
		}},
		{name: "add-project", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RouteNew})
			g.st.OpenAddProjectModal("", "", nil)
		}},
		{name: "new-captain", setup: galleryNewCaptain(true)},
		{name: "new-captain-hosts", setup: func(g *gallery) {
			galleryNewCaptain(true)(g)
			g.settle()
			g.clickAccessPrefix("Host: ")
		}},
		{name: "new-captain-no-sandbox", setup: galleryNewCaptain(false)},
		{name: "captain-access", setup: func(g *gallery) {
			g.st.OpenOrFocusThread("cap-release")
			g.settle()
			g.settle()
			if err := g.tt.RightClick("@release"); err != nil {
				g.t.Fatal(err)
			}
			if err := g.tt.Hover("Access: Full access"); err != nil {
				g.t.Fatal(err)
			}
		}},
		{name: "chat-diffs-pane", setup: openThreadWithPane(galleryChatThread, state.PaneDiffs, "Diffs")},
		{name: "chat-files-pane", setup: openThreadWithPane(galleryChatThread, state.PaneFiles, "Files")},
		{name: "chat-overview-pane", setup: openThreadWithPane(galleryStreamThread, state.PaneOverview, "Overview")},
		{name: "threads-empty", empty: true, setup: nav(state.Route{Kind: state.RouteThreads})},
		{name: "issues-empty", empty: true, setup: nav(state.Route{Kind: state.RouteIssues})},
		{name: "pulls-empty", empty: true, setup: nav(state.Route{Kind: state.RoutePulls})},
		{name: "automations-empty", empty: true, setup: nav(state.Route{Kind: state.RouteAutomations})},
		{name: "drive-empty", empty: true, setup: nav(state.Route{Kind: state.RouteDrive})},
		kitchenSinkScene(),
		dangerChargedScene("danger-charged-hover", false),
		dangerChargedScene("danger-charged-press", true),
		{name: "chat-deleted-machine", setup: func(g *gallery) {
			galleryDeleteMachine(g)
			g.st.OpenOrFocusThread(galleryChatThread)
		}},
		{name: "threads-deleted-machine", setup: func(g *gallery) {
			galleryDeleteMachine(g)
			g.st.Navigate(state.Route{Kind: state.RouteThreads})
		}},
		{name: "settings-deleted-machine", setup: func(g *gallery) {
			galleryDeleteMachine(g)
			g.st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
			g.settle()
			for range 20 {
				g.tt.Wheel(ui.Point{X: 800, Y: 500}, 0, 300, true, 0)
				g.tt.Frame()
			}
		}},
		{name: "delete-work-confirm", setup: func(g *gallery) {
			g.st.ConfirmWorkLoss("this thread", []protocol.WorkLoss{
				{ID: "a", Path: "/home/user/.glitched-nova/worktrees/atlas/subagent-7f21", Branch: "nova/subagent-7f21", Changed: []string{"internal/store/copy.go", "internal/store/copy_test.go"}, ChangedCount: 2,
					Ignored: []string{".env", "node_modules/"}, IgnoredCount: 2, Commits: []string{"“Copy the store in one go”"}, CommitCount: 1, CommitsKept: true},
				{ID: "b", Path: "/home/user/.glitched-nova/worktrees/atlas/subagent-90cc", Changed: []string{"a.go", "b.go", "c.go", "d.go", "e.go"}, ChangedCount: 23},
			}, protocol.ThreadDeleteParams{}, func(protocol.ThreadDeleteParams) {})
		}},
		{name: "delete-work-confirm-many", setup: func(g *gallery) {
			var losses []protocol.WorkLoss
			for i := range 9 {
				losses = append(losses, protocol.WorkLoss{ID: fmt.Sprint(i), Path: fmt.Sprintf("/home/user/.glitched-nova/worktrees/atlas/subagent-%d", i), Changed: []string{"main.go"}, ChangedCount: 1})
			}
			g.st.ConfirmWorkLoss("this thread", losses, protocol.ThreadDeleteParams{}, func(protocol.ThreadDeleteParams) {})
		}},
		{name: "delete-sandbox-confirm", setup: func(g *gallery) {
			g.st.Navigate(state.Route{Kind: state.RouteThreads})
			g.st.ConfirmSandboxDeletes("this thread", []protocol.SandboxDeletePreview{{
				Name: "atlas-box", Copy: protocol.SandboxCopyFailed, CopyError: "connection refused",
				KeptThreads: 3, UncopiedThreads: 1, WorkingThreads: 1,
			}}, func(protocol.ThreadDeleteParams) {})
		}},
		{name: "remove-sandbox-confirm", setup: galleryRemoveSandbox("")},
		{name: "remove-sandbox-confirm-login", setup: galleryRemoveSandbox("ann")},
		{name: "chat-context-popover", setup: func(g *gallery) {
			g.st.OpenOrFocusThread(galleryChatThread)
			g.settle()
			g.clickAccessPrefix("Context ")
		}},
		{name: "crew-places", setup: crewPlaces(1440)},
		{name: "crew-places-narrow", setup: crewPlaces(860)},
		{name: "crew-list", setup: crewList(1440)},
		{name: "crew-list-narrow", setup: crewList(860)},
		{name: "crew-list-nobody-works", setup: func(g *gallery) {
			crewList(1440)(g)
			g.st.CaptainRosters, g.st.Subagents = nil, nil
			for i := range g.st.Threads {
				if th := &g.st.Threads[i]; th.CaptainID == placesCaptain {
					th.Status, th.ActiveRunID, th.NeedsAttention = protocol.ThreadStatusIdle, "", false
				}
			}
			g.st.Touch(state.DomainThreads)
		}},
	}
}

// backgroundScene has the streaming thread wait for its own background work.
func backgroundScene(open func(*gallery)) func(*gallery) {
	return func(g *gallery) {
		th, _ := g.st.FindThread(galleryStreamThread)
		th.Status, th.ActiveRunID = protocol.ThreadStatusBackground, ""
		msgs := g.st.ActiveMessages[galleryStreamThread]
		last := &msgs[len(msgs)-1]
		last.Status, last.Text = "complete", "The review queue is in place. The full test suite runs in the background; I'll go on when it's done."
		for i := range g.st.ActiveTurnItems[galleryStreamThread] {
			g.st.ActiveTurnItems[galleryStreamThread][i].Phase = protocol.TurnPhaseDone
		}
		g.st.Notify()
		open(g)
	}
}

// crewPlaces opens a Captain whose crew run on every kind of host, next to its
// Overview, in a window of the given width.
func crewPlaces(width float32) func(*gallery) {
	return func(g *gallery) {
		seedCrewPlaces(g.st)
		g.st.Sidebar.ThreadGrouping = state.GroupFlat
		if width < 1000 {
			g.st.Sidebar.Width = theme.SidebarMinWidth
		}
		g.st.Notify()
		g.tt.Resize(width, 900)
		openThreadWithPane(placesCaptain, state.PaneOverview, "Overview")(g)
	}
}

// dangerChargedScene rests the pointer on the kitchen sink's charged danger
// button, settled. With press it holds the button down and captures the
// strike 40ms in.
func dangerChargedScene(name string, press bool) galleryScene {
	sink := theme.NewKitchenSinkState()
	return galleryScene{
		name:  name,
		view:  func() { theme.KitchenSink(sink) },
		still: press,
		setup: func(g *gallery) {
			r, ok := g.tt.Find("Interrupt now")
			if !ok {
				g.t.Fatal("kitchen sink has no Interrupt now button")
			}
			x, y := r.X+r.W/2, r.Y+r.H/2
			pt := ui.Point{X: x, Y: y}
			g.tt.MoveTo(pt)
			g.settle()
			if press {
				g.tt.Press(pt, 0)
				g.tt.Advance(40 * time.Millisecond)
				g.tt.Frame()
			}
		},
	}
}

// kitchenSinkScene shows every theme primitive in its states. It focuses a
// field and rests the pointer on the primary button, so the focus and hover
// looks are in the picture too.
func kitchenSinkScene() galleryScene {
	sink := theme.NewKitchenSinkState()
	return galleryScene{
		name: "kitchen-sink",
		view: func() { theme.KitchenSink(sink) },
		setup: func(g *gallery) {
			if err := g.tt.Click("Search issues"); err != nil {
				g.t.Fatalf("focus field: %v", err)
			}
			r, ok := g.tt.Find("New thread")
			if !ok {
				g.t.Fatal("kitchen sink has no primary button")
			}
			g.tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
		},
	}
}

// TestUIGallery renders every scene in dark and light to
// $NOVA_UI_GALLERY/<nn>-<scene>-<dark|light>.png. Run it through
// scripts/ui-gallery.sh, which renders in several processes:
// NOVA_UI_GALLERY_SHARD=<i>/<n> renders every nth image, starting at the ith.
// otherLoginBackend has a sandbox of another login.
type otherLoginBackend struct {
	galleryBackend
	madeWith string
}

func (b otherLoginBackend) Call(ctx context.Context, method string, params, result any) error {
	if p, ok := result.(*protocol.SandboxDeletePreview); ok {
		*p = protocol.SandboxDeletePreview{Copy: protocol.SandboxCopyFailed, KeptThreads: 3, ShortenedThreads: 1, OnlyRemove: true, MadeWith: b.madeWith}
		return nil
	}
	return b.galleryBackend.Call(ctx, method, params, result)
}

func galleryRemoveSandbox(madeWith string) func(*gallery) {
	return func(g *gallery) {
		g.st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
		g.st.Backend = otherLoginBackend{madeWith: madeWith}
		g.st.DeleteSandbox(func(_ time.Duration, work func(context.Context) error, done func(error)) {
			done(work(context.Background()))
		}, protocol.SandboxInstance{ID: "sb", HostID: "h"}, "atlas-box", func(error) {})
	}
}

func TestUIGallery(t *testing.T) {
	outDir := os.Getenv(galleryEnv)
	if outDir == "" {
		t.Skip("set " + galleryEnv + "=<dir> to render the UI gallery")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Absolute timestamps print in local time. Pin it so output does not
	// depend on the machine's zone.
	time.Local = time.UTC

	shard, shards := 0, 1
	if v := os.Getenv(galleryEnv + "_SHARD"); v != "" {
		if _, err := fmt.Sscanf(v, "%d/%d", &shard, &shards); err != nil || shards < 1 || shard < 0 || shard >= shards {
			t.Fatalf("%s_SHARD=%q, want <i>/<n> with 0 <= i < n", galleryEnv, v)
		}
	}

	only := os.Getenv(galleryEnv + "_ONLY")
	image := 0
	for i, sc := range galleryScenes() {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		for _, mode := range []string{"dark", "light"} {
			image++
			if (image-1)%shards != shard {
				continue
			}
			name := fmt.Sprintf("%02d-%s-%s.png", i+1, sc.name, mode)
			t.Run(strings.TrimSuffix(name, ".png"), func(t *testing.T) {
				g := newGallery(t, sc, mode == "dark")
				defer g.panes.Close()
				if sc.setup != nil {
					sc.setup(g)
				}
				if !sc.still {
					g.settle()
				}
				g.write(filepath.Join(outDir, name))
			})
		}
	}
}

func newGallery(t *testing.T, sc galleryScene, dark bool) *gallery {
	st := state.NewAppState(galleryBackend{})
	st.Sound.SetMuted(true)
	st.DarkMode = dark
	st.ThemeMode = map[bool]string{true: "dark", false: "light"}[dark]
	if !sc.empty {
		seedGalleryState(st)
	} else {
		st.SetProviders(galleryProviders())
	}

	pg := pages.NewPages()
	pg.EditorEnv = galleryEditorEnv
	pg.CheckPermission = func(permissionflow.Permission) (permissionflow.Status, error) {
		return permissionflow.Granted, nil
	}
	paneMgr := panes.NewManager()
	routes := buildRouteRenderer(paneMgr, pg)

	if sc.start.Kind != "" {
		st.Navigate(sc.start)
	}
	view := func() {
		c := ui.Current()
		c.SetMenuPresentation(ui.PopoverMenus)
		shell.RootView(st, routes)
	}
	if sc.view != nil {
		view = sc.view
	}
	tt := ui.NewTester(view, 1440, 900)
	tt.SetScale(2)
	tt.SetDark(dark)
	g := &gallery{t: t, st: st, pg: pg, panes: paneMgr, tt: tt}
	// One frame mounts the app for the scene's setup. Settling here would
	// animate the home page's wave on the CPU for every scene, only to
	// navigate away from it.
	g.tt.Frame()
	return g
}

// settle runs frames until async pane loads land and animations finish.
// Pane loaders post results from goroutines, so give them real time too.
func (g *gallery) settle() {
	for range 6 {
		g.tt.Frame()
		time.Sleep(5 * time.Millisecond)
		g.tt.Advance(250 * time.Millisecond)
	}
	g.tt.Frame()
}

func (g *gallery) clickPrefix(prefix string) {
	g.t.Helper()
	g.settle()
	for _, s := range g.tt.Texts() {
		if strings.HasPrefix(s, prefix) {
			if err := g.tt.Click(s); err != nil {
				g.t.Fatalf("click %q: %v", s, err)
			}
			return
		}
	}
	g.t.Fatalf("no text with prefix %q; texts=%q", prefix, g.tt.Texts())
}

func (g *gallery) clickAccessPrefix(prefix string) {
	g.t.Helper()
	for _, a := range g.tt.AccessAll() {
		if strings.HasPrefix(a.Name, prefix) {
			if err := g.tt.Click(a.Name); err != nil {
				g.t.Fatalf("click %q: %v", a.Name, err)
			}
			return
		}
	}
	g.t.Fatalf("no accessible element named %q*", prefix)
}

func (g *gallery) write(path string) {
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

// crewList opens a Captain with some twenty crew next to its Overview, in a
// window of the given width.
func crewList(width float32) func(*gallery) {
	return func(g *gallery) {
		crewPlaces(width)(g)
		g.st.ActiveTurnItems[placesCaptain] = nil
		for i, title := range []string{
			"Cache the provider model list", "Trim the release notes", "Speed up the diff viewer", "Fix the tab order in settings",
			"Retry dropped relay streams", "Document the hub protocol", "Shrink the installer", "Check colors in light mode",
			"Import threads from a backup", "Group notifications by thread", "Remove the old sync code", "Add a keyboard cheat sheet",
			"Test sleeping sandboxes", "Tidy the automations page",
		} {
			th := protocol.Thread{
				ID: fmt.Sprintf("crew-more-%d", i), Title: title, CaptainID: placesCaptain, ParentThreadID: placesCaptain, Kind: protocol.ThreadKindThread,
				ProjectID: "proj-nova", ProviderID: "claude", ModelID: "claude-opus-4-6", Status: protocol.ThreadStatusIdle, UpdatedAt: ago(time.Duration(i+1) * time.Hour),
			}
			switch {
			case i < 2:
				th.Status = protocol.ThreadStatusWorking
			case i > 9:
				th.Disposition, th.Settled = protocol.DispositionSettled, true
			}
			g.st.Threads = append(g.st.Threads, th)
		}
		g.st.Touch(state.DomainThreads, state.DomainMessages)
		g.settle()
	}
}

const galleryPlan = "## Wrap long code lines\n\nThe chat cuts off code that is wider than the column. Lines should wrap up to 200 columns and scroll beyond that.\n\n### Steps\n\n1. Add `WrapCode` to `markdown.Options`, on by default.\n2. In `code.go`, measure the longest line first: Wrap up to 200 columns, scroll beyond.\n3. Keep the line numbers beside the first row of a wrapped line.\n\n### Checks\n\n- `go test ./internal/ui/markdown`\n- Pictures of a wide block, light and dark"

// planScene has the agent of a thread hand in a plan, answered with decision
// and note.
func planScene(decision, note string) func(*gallery) {
	return func(g *gallery) {
		tid := galleryChatThread
		meta, _ := json.Marshal(protocol.PlanCall{Plan: galleryPlan, Decision: decision, Note: note})
		phase := protocol.TurnPhaseRunning
		g.st.Hosts = []protocol.Host{{ID: "local", IsLocal: true, Kind: protocol.HostKindLocal, Status: protocol.HostStatusOnline, Capabilities: []string{protocol.CapabilityPlanAccess}}}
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
		openThread(tid)(g)
	}
}

// answersScene has the user answer or dismiss questions of the agent.
func answersScene(dismissed bool) func(*gallery) {
	return func(g *gallery) {
		tid := galleryChatThread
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
		openThread(tid)(g)
	}
}
