package mobile

import (
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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
	view    func(c *ui.Context)    // replaces RootView, for a scene that is not a screen
}

func openTab(tab int) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.ActiveTab = tab }
}

func inboxBucket(bucket string) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.ActivityBucket = bucket }
}

func inboxSearch(q string) func(*mobileGallery) {
	return func(g *mobileGallery) { g.sh.SearchQuery = q }
}

// openChat pushes a thread's chat screen and scrolls it to the latest message.
func openChat(id string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.openThread(g.st, id)
		g.settle()
		g.sh.ChatScroll.Y = math.MaxFloat32
	}
}

// chatAt opens the long markdown chat and scrolls the first text that starts
// with prefix to just under the header.
func chatAt(prefix string) func(*mobileGallery) {
	return func(g *mobileGallery) {
		g.sh.openThread(g.st, galChat)
		g.scrollTo(&g.sh.ChatScroll, prefix)
	}
}

// withSheet opens a thread chat, then raises a sheet over it.
func withSheet(id string, open func(*Shell)) func(*mobileGallery) {
	return func(g *mobileGallery) {
		openChat(id)(g)
		g.settle()
		open(g.sh)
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
		g.tt.FingerDown(x, y)
		g.tt.Frame()
		for i := 1; i <= 10; i++ {
			g.tt.FingerMove(x+dx*float32(i)/10, y)
			g.tt.Advance(16 * time.Millisecond)
		}
		g.tt.FingerUp(x+dx, y)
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

func mobileGalleryScenes() []mobileScene {
	return []mobileScene{
		// Onboarding (no hub).
		{name: "onboarding", fixture: galOnboarding},
		{name: "onboarding-pair-error", fixture: galOnboarding, setup: func(g *mobileGallery) {
			g.sh.HubURL = galHubAddr
			g.sh.HubName = "Nova VPS"
			g.settle()
			g.tap("Connect")
		}},
		{name: "onboarding-token", fixture: galOnboarding, setup: func(g *mobileGallery) {
			g.sh.HubConnectMode = 1
			g.sh.HubURL = galHubAddr
			g.sh.HubToken = "nova_tok_3f9a7c21"
			g.sh.HubName = "Nova VPS"
		}},

		// Inbox.
		{name: "inbox"},
		{name: "inbox-working", setup: inboxBucket(bucketWorking)},
		{name: "inbox-snoozed", setup: inboxBucket(bucketSnoozed)},
		{name: "inbox-settled", setup: inboxBucket(bucketSettled)},
		{name: "inbox-search", setup: inboxSearch("relay")},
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
		{name: "toast", setup: func(g *mobileGallery) {
			g.st.PushToast(state.ToastSuccess, "Settled. Phew.", "Per-token rate limiting moved to Settled.")
		}},

		// Chat.
		{name: "chat-new", setup: func(g *mobileGallery) { g.sh.startNewThread(g.st) }},
		{name: "chat-tab-new", setup: openTab(TabChat)},
		{name: "chat-tab-thread", setup: func(g *mobileGallery) {
			g.sh.LastThreadID = galChat
			g.sh.ActiveTab = TabChat
			g.settle()
			g.sh.ChatScroll.Y = math.MaxFloat32
		}},
		{name: "chat", setup: openChat(galChat)},
		{name: "chat-top", setup: chatAt("Tables in long chats")},
		{name: "chat-code", setup: chatAt("Code")},
		{name: "chat-table", setup: chatAt("Results")},
		{name: "chat-working", setup: openChat(galWorking)},
		{name: "chat-error", setup: openChat(galFailed)},
		{name: "chat-setup-progress", setup: pendingLaunch(false)},
		{name: "chat-setup-failed", setup: pendingLaunch(true)},
		{name: "chat-captain-notifications", setup: func(g *mobileGallery) {
			openChat(galCaptain)(g)
			g.settle()
			g.tap("Crew completed: Smoke-test iOS build")
			g.settle()
			g.sh.ChatScroll.Y = math.MaxFloat32
		}},
		{name: "chat-captain-error", setup: openChat(galCapError)},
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
		{name: "takeover-minimized", setup: func(g *mobileGallery) {
			g.sh.TakeoverMinimized[galPerm] = true
			openChat(galPerm)(g)
		}},

		// Composer sheets.
		{name: "model-sheet", setup: withSheet(galChat, func(s *Shell) { s.ModelSheetOpen = true })},
		{name: "access-sheet", setup: withSheet(galChat, func(s *Shell) { s.AccessSheetOpen = true })},
		{name: "project-sheet-projects", setup: projectSheet(0)},
		{name: "project-sheet-github", setup: projectSheet(1)},
		{name: "project-sheet-browse", setup: projectSheet(2)},
		{name: "project-sheet-clone", setup: projectSheet(3)},

		// Agents.
		{name: "agents", setup: openTab(TabAgents)},
		{name: "agents-empty", fixture: galEmpty, setup: openTab(TabAgents)},
		{name: "agents-setup-progress", setup: func(g *mobileGallery) {
			pendingLaunch(false)(g)
			g.sh.ActiveThreadID = ""
			g.sh.ActiveTab = TabAgents
		}},
		{name: "new-captain-sheet", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabAgents
			g.settle()
			openMobileNewCaptainSheet(g.st, g.sh)
		}},

		// Machines.
		{name: "machines", setup: openTab(TabMachines)},
		{name: "machines-appearance", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabMachines
			g.scrollTo(&g.sh.MachinesScroll, "Appearance")
		}},
		{name: "machines-preferences", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabMachines
			g.scrollTo(&g.sh.MachinesScroll, "Preferences")
		}},
		{name: "machines-empty", fixture: galEmpty, setup: openTab(TabMachines)},
		{name: "hub-pair-sheet", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabMachines
			g.settle()
			g.sh.HubPairSheetOpen = true
		}},
		{name: "new-sandbox-sheet", setup: func(g *mobileGallery) {
			g.sh.ActiveTab = TabMachines
			g.settle()
			g.sh.NewSandboxName = "review-runner"
			g.sh.NewSandboxRepoURL = "https://github.com/acme/glitched-nova"
			g.sh.NewSandboxSheetOpen = true
		}},
		{name: "cli-update-sheet", setup: func(g *mobileGallery) {
			g.st.ApplyCLIUpdates(galCLIUpdates(), false)
			g.settle()
			g.st.ShowCLIUpdatePopup = true
			g.sh.CLIUpdateSheetOpen = true
		}},

		// The phone primitives of style.go in their states.
		{name: "kitchen-sink-controls", view: kitchenSink(sinkControls), setup: func(g *mobileGallery) {
			r, _ := g.tt.Find("Pressed")
			g.tt.FingerDown(r.X+r.W/2, r.Y+r.H/2)
		}},
		{name: "kitchen-sink-rows", view: kitchenSink(sinkRows)},
		{name: "kitchen-sink-fields", view: kitchenSink(sinkFields), setup: func(g *mobileGallery) {
			r, _ := g.tt.Find("Focused")
			tapRect(g.tt, ui.Rect{X: r.X, Y: r.Y + r.H + LabelGap, W: 200, H: FieldHeight})
		}},
		{name: "kitchen-sink-sheet", view: kitchenSink(sinkSheet)},
	}
}

const (
	sinkControls = iota
	sinkRows
	sinkFields
	sinkSheet
)

// kitchenSink returns a view of one page of the phone kitchen sink: every
// primitive of style.go in its states.
func kitchenSink(page int) func(c *ui.Context) {
	mode, bucket := 0, 1
	empty, url, token, focused, query := "", "https://nova-vps.tailnet:3773", "nova_tok_3f9a7c21", "NOVA-8421", "relay"
	on, sheet := true, true
	plus := strokeIcon(func(path *ui.Path, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
		path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
	})
	section := func(c *ui.Context, title string, body func()) {
		ui.Column(c).FillWidth().Children(func() {
			SectionLabel(c, theme.SectionLabelSpec{Title: title})
			body()
		})
	}
	row := func(c *ui.Context, body func()) {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Wrap().Children(body)
	}
	return func(c *ui.Context) {
		p := theme.Current(c)
		ui.Scroll(c).Fill().Children(func() {
			ui.Column(c).FillWidth().Padding(12, ScreenMargin, 24, ScreenMargin).Gap(GroupGap).Children(func() {
				switch page {
				case sinkControls:
					section(c, "Buttons", func() {
						ui.Column(c).FillWidth().Gap(8).Children(func() {
							Button(c, nil, ButtonSpec{Variant: ButtonPrimary, Label: "Primary"}).FillWidth()
							ui.Row(c).FillWidth().Gap(8).Children(func() {
								Button(c, nil, ButtonSpec{Variant: ButtonPrimary, Label: "Pressed"}).Grow(1).Basis(0)
								Button(c, nil, ButtonSpec{Variant: ButtonPrimary, Label: "Connecting…", Loading: true, Disabled: true}).Grow(1).Basis(0)
							})
							ui.Row(c).FillWidth().Gap(8).Children(func() {
								Button(c, nil, ButtonSpec{Label: "Secondary"}).Grow(1).Basis(0)
								Button(c, nil, ButtonSpec{Variant: ButtonTonal, Icon: "sparkles", Label: "Tonal"}).Grow(1).Basis(0)
							})
							ui.Row(c).FillWidth().Gap(8).Children(func() {
								Button(c, nil, ButtonSpec{Variant: ButtonGhost, Label: "Ghost"}).Grow(1).Basis(0)
								Button(c, nil, ButtonSpec{Variant: ButtonDanger, Label: "Danger"}).Grow(1).Basis(0)
								Button(c, nil, ButtonSpec{Variant: ButtonDangerFilled, Label: "Delete"}).Grow(1).Basis(0)
							})
						})
					})
					section(c, "Compact buttons", func() {
						row(c, func() {
							Button(c, nil, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: "Update"})
							Button(c, nil, ButtonSpec{Variant: ButtonTonal, Tone: theme.ToneWarning, Compact: true, Label: "When idle"})
							Button(c, nil, ButtonSpec{Compact: true, Label: "Copy"})
							Button(c, nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Show"})
							Button(c, nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: "Close"})
							Button(c, nil, ButtonSpec{Compact: true, Icon: "plus", AccessLabel: "Add"})
						})
					})
					section(c, "Segmented", func() {
						ui.Column(c).FillWidth().Gap(4).Children(func() {
							Segmented(c, "sink-mode", mode, []Segment{{Label: "Pair with code"}, {Label: "URL + Token"}}, func(i int) { mode = i })
							Segmented(c, "sink-bucket", bucket, []Segment{
								{Label: "Inbox", Count: "7"}, {Label: "Working", Count: "6"}, {Label: "Snoozed", Count: "2"}, {Label: "Settled", Count: "14"},
							}, func(i int) { bucket = i })
						})
					})
					section(c, "Choice chips", func() {
						row(c, func() {
							ChoiceChip(c, nil, ChoiceChipSpec{Label: "Nova VPS", Selected: true})
							ChoiceChip(c, nil, ChoiceChipSpec{Label: "gpu-node"})
							ChoiceChip(c, nil, ChoiceChipSpec{Label: "Anthropic", Leading: func() { theme.ProviderTile(c, "claude", 18) }})
							ChoiceChip(c, nil, ChoiceChipSpec{Label: "Cloud"})
						})
					})
					section(c, "Chips", func() {
						row(c, func() {
							Chip(c, theme.ChipSpec{Tone: theme.ToneAccent, Label: "High"})
							Chip(c, theme.ChipSpec{Tone: theme.ToneSuccess, Label: "Added"})
							Chip(c, theme.ChipSpec{Tone: theme.ToneWarning, Label: "Needs you"})
							Chip(c, theme.ChipSpec{Tone: theme.ToneDanger, Label: "Failed"})
							Chip(c, theme.ChipSpec{Hue: theme.BoltGlow, Icon: "bolt", Label: "Fast"})
							Chip(c, theme.ChipSpec{Kind: theme.ChipNeutral, Label: "12"})
							Chip(c, theme.ChipSpec{Kind: theme.ChipDot, Tone: theme.ToneInfo, Label: "backend"})
						})
					})
				case sinkRows:
					section(c, "Group", func() {
						Group(c, func() {
							GroupRow(c, nil, GroupRowSpec{Leading: func() { IconTile(c, "folder", nil) }, Title: "glitched-nova", Subtitle: "~/code/glitched-nova · main", Chevron: true})
							GroupRow(c, nil, GroupRowSpec{Leading: func() { theme.ProviderTile(c, "claude", 28) }, Title: "Claude Opus 4.6", Subtitle: "Anthropic", Checked: true})
							GroupRow(c, nil, GroupRowSpec{Leading: func() { StatusGlyph(c, StatusNeedsYou) }, Title: "Deploy Captain", Value: "Waiting"})
							GroupRow(c, nil, GroupRowSpec{Title: "Check for CLI updates", Subtitle: "Check connected machines for provider CLI updates once a day.", Static: true, Trailing: func() { umobile.Switch(c, &on) }})
							GroupRow(c, nil, GroupRowSpec{Title: "acme/widget", Subtitle: "Updated 2h ago", Static: true, Trailing: func() {
								Button(c, nil, ButtonSpec{Variant: ButtonTonal, Compact: true, Label: "Clone"})
							}})
						})
					})
					section(c, "Status glyphs and floating button", func() {
						ui.Row(c).FillWidth().Gap(16).AlignItems(ui.Center).Children(func() {
							for s := StatusIdle; s <= StatusFailed; s++ {
								StatusGlyph(c, s)
							}
							ui.Box(c).Grow(1)
							FloatingButton(c, "New thread", plus)
						})
					})
					section(c, "Type", func() {
						ui.Column(c).FillWidth().Gap(6).Children(func() {
							Label(c, LargeTitle, "LargeTitle 28", ui.Color{})
							Label(c, SheetTitle, "SheetTitle 20", ui.Color{})
							Label(c, NavTitle, "NavTitle 17", ui.Color{})
							Label(c, RowTitle, "RowTitle 16", ui.Color{})
							Label(c, Body, "Body 15: descriptions and running text", ui.Color{})
							Label(c, Meta, "Meta 13: meta lines", ui.Color{})
							Label(c, MetaStrong, "MetaStrong 13: chips and compact buttons", ui.Color{})
							Label(c, Caption, "Caption 12: section labels", ui.Color{})
							Label(c, Mono, "Mono 13.5: brew upgrade nova", ui.Color{})
						})
					})
				case sinkFields:
					section(c, "Fields", func() {
						ui.Column(c).FillWidth().Gap(16).Children(func() {
							Field(c, "sink-empty", &empty, FieldSpec{Label: "Hub name (optional)"}).Placeholder("Production VPS")
							Field(c, "sink-url", &url, FieldSpec{Label: "Hub URL"})
							Field(c, "sink-focused", &focused, FieldSpec{Label: "Focused"})
							Field(c, "sink-token", &token, FieldSpec{Label: "Access token", Trailing: func() {
								Button(c, nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Show"})
							}}).Password()
							Field(c, "sink-search", &query, FieldSpec{
								Leading: func() { theme.Icon(c, "magnifyingglass", 18, p.TextMuted) },
								Trailing: func() {
									Button(c, nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear"})
								},
							}).Placeholder("Search threads")
						})
					})
					section(c, "Notices", func() {
						ui.Column(c).FillWidth().Gap(8).Children(func() {
							Notice(c, theme.ToneDanger, "Enter your NOVA-XXXX-XXXX pairing code.")
							Notice(c, theme.ToneWarning, "Runs are active on this server. Schedule the update for when it is idle.")
							Notice(c, theme.ToneSuccess, "Connected to Nova VPS.")
						})
					})
				case sinkSheet:
					EmptyState(c, theme.EmptyStateSpec{
						Icon:  "bubble.left.and.bubble.right",
						Title: "Inbox zero",
						Body:  "Nothing needs you. Start a thread and it shows up here.",
						Action: func() {
							Button(c, nil, ButtonSpec{Variant: ButtonPrimary, Icon: "plus", Label: "Start a thread"})
						},
					})
				}
			})
		})
		if page == sinkSheet {
			Sheet(c, &sheet, SheetSpec{Detents: []float32{0.46}, Title: "Snooze thread", Subtitle: "It comes back to your inbox at the time you pick."}, func() {
				ui.Column(c).Fill().Padding(0, ScreenMargin, 16, ScreenMargin).Gap(16).Children(func() {
					Group(c, func() {
						GroupRow(c, nil, GroupRowSpec{Title: "Later today", Value: "6:00 PM"})
						GroupRow(c, nil, GroupRowSpec{Title: "Tomorrow", Value: "9:00 AM", Checked: true})
					})
					ui.Row(c).FillWidth().Gap(8).Children(func() {
						Button(c, nil, ButtonSpec{Variant: ButtonGhost, Label: "Cancel"}).Grow(1).Basis(0)
						Button(c, nil, ButtonSpec{Variant: ButtonPrimary, Label: "Snooze"}).Grow(1).Basis(0)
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

func newMobileGallery(t *testing.T, fx galFixture, dark bool, view func(c *ui.Context)) *mobileGallery {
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

	root := func(c *ui.Context) { RootView(c, st, sh) }
	if view != nil {
		root = func(c *ui.Context) {
			p := theme.ApplyThemeWithOverrides(c, dark, theme.Overrides{})
			c.Root().Background(p.Canvas)
			ui.Column(c).Fill().Background(p.Canvas).Children(func() { view(c) })
		}
	}
	tt := ui.NewTester(root, galWidth, galHeight)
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
// bar. It works for any scroll view tracked by sc.
func (g *mobileGallery) scrollTo(sc *ui.ScrollState, prefix string) {
	g.t.Helper()
	g.settle()
	for _, s := range g.tt.Texts() {
		if !strings.HasPrefix(s, prefix) {
			continue
		}
		r, ok := g.tt.Find(s)
		if !ok {
			continue
		}
		const top = 47 + 56 // status bar inset + top bar
		sc.Y = max(sc.Y+r.Y-top-8, 0)
		return
	}
	g.t.Fatalf("no text with prefix %q; texts=%q", prefix, g.tt.Texts())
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
