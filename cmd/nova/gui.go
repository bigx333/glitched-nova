//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
	mygoprotocol "github.com/egoist/mygo/protocol"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse/sysweb"
	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/client"
	"glitched-nova/internal/cliflags"
	"glitched-nova/internal/exteditor"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/tile"
	"glitched-nova/internal/ui/visuals"
)

type guiLaunchConfig struct {
	dataDir        string
	port           int
	dev            bool
	hubURL         string
	hubPair        string
	hubTokenEnv    string
	hubTokenFile   string
	hubTokenHeader string
}

func (c guiLaunchConfig) hubOverride() *hubLaunchOverride {
	if strings.TrimSpace(c.hubURL) == "" {
		return nil
	}
	return &hubLaunchOverride{
		HubURL:      strings.TrimSpace(c.hubURL),
		PairCode:    strings.TrimSpace(c.hubPair),
		TokenEnv:    strings.TrimSpace(c.hubTokenEnv),
		TokenFile:   strings.TrimSpace(c.hubTokenFile),
		TokenHeader: strings.TrimSpace(c.hubTokenHeader),
	}
}

// parseGUILaunchArgs reads the app's flags. What it doesn't understand is an
// error: a mistyped --data-dir must not open the user's own data. Links and
// the arguments that macOS itself passes to an app are left alone.
func parseGUILaunchArgs(args []string) (guiLaunchConfig, error) {
	cfg := guiLaunchConfig{
		port:   -1,
		dev:    strings.EqualFold(strings.TrimSpace(os.Getenv("NOVA_DEV")), "1") || strings.EqualFold(strings.TrimSpace(os.Getenv("NOVA_DEV")), "true"),
		hubURL: strings.TrimSpace(os.Getenv(envHubURL)),
	}
	port := ""
	values := map[string]*string{
		"--data-dir":         &cfg.dataDir,
		"--port":             &port,
		"--hub":              &cfg.hubURL,
		"--hub-pair":         &cfg.hubPair,
		"--hub-token-env":    &cfg.hubTokenEnv,
		"--hub-token-file":   &cfg.hubTokenFile,
		"--hub-token-header": &cfg.hubTokenHeader,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--dev" {
			cfg.dev = true
			continue
		}
		name, val, hasVal := strings.Cut(arg, "=")
		if dst, ok := values[name]; ok {
			if !hasVal {
				if i+1 >= len(args) {
					return cfg, fmt.Errorf("%s needs a value", name)
				}
				i++
				val = args[i]
			}
			*dst = val
			switch name {
			case "--data-dir":
				if err := cliflags.CheckDataDir(val); err != nil {
					return cfg, err
				}
			case "--port":
				p, err := strconv.Atoi(val)
				if err != nil || p < 0 || p > 65535 {
					return cfg, fmt.Errorf("--port: %q is no port", val)
				}
				cfg.port = p
			}
			continue
		}
		if isMacOSLaunchArg(arg) {
			// Such as -AppleLanguages (en): its value isn't ours either.
			if !hasVal && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
			continue
		}
		if strings.Contains(arg, "://") {
			continue
		}
		return cfg, fmt.Errorf("unknown argument %q (run `nova help` for usage)", arg)
	}
	return cfg, nil
}

// isMacOSLaunchArg tells the user defaults that macOS and Xcode pass to an app
// on its command line from flags of Nova.
func isMacOSLaunchArg(arg string) bool {
	for _, prefix := range []string{"-psn_", "-NS", "-Apple", "-com.apple."} {
		if strings.HasPrefix(arg, prefix) {
			return true
		}
	}
	return false
}

// activeThreadHostID resolves the target HostID for the currently active thread tab.
func activeThreadHostID(st *state.AppState) string {
	if st == nil {
		return "local"
	}
	if tab := st.ActiveTab(); tab != nil && tab.Route.Kind == state.RouteThread && tab.Route.ID != "" {
		if th, ok := st.FindThread(tab.Route.ID); ok && th != nil {
			if hid := strings.TrimSpace(th.HostID); hid != "" {
				return hid
			}
			if th.ProjectID != "" {
				for _, pr := range st.Projects {
					if pr.ID == th.ProjectID && strings.TrimSpace(pr.HostID) != "" {
						return strings.TrimSpace(pr.HostID)
					}
				}
			}
		}
	}
	return "local"
}

// buildRouteRenderer wires all Nova UI screens (Home, ThreadWorkspace + panes,
// and all Full-Nova-Parity pages) into shell.RouteRenderer.
func buildRouteRenderer(paneMgr *panes.Manager, pg *pages.Pages) shell.RouteRenderer {
	var routes shell.RouteRenderer
	if pg != nil {
		pg.BindRoutes(&routes)
	}
	routes.RenderHome = thread.HomeView
	renderThread := func(st *state.AppState, threadID string) ui.Element {
		var paneRenderer tile.PaneRenderer
		if paneMgr != nil {
			// The route mounts once per thread; prune as tabs and leaves close.
			ui.Watch(func() uint64 { return st.Track(state.DomainTiles) }, func(_, _ uint64) {
				paneMgr.PruneThread(threadID, st.LayoutForThread(threadID))
			})
			paneRenderer = paneMgr.RendererForThread(st, threadID, nil)
		}
		return thread.ThreadWorkspaceView(st, threadID, paneRenderer)
	}
	routes.RenderThread = func(st *state.AppState, threadID string) ui.Element {
		return whenKnown(st, threadID, func() ui.Element { return renderThread(st, threadID) })
	}
	if paneMgr != nil {
		routes.RenderFloating = paneMgr.RenderFloatingBrowser
	}
	return routes
}

// whenKnown builds the page of a thread, which goes by its record. For a tab of the
// last start, that comes with the hub's first answer.
func whenKnown(st *state.AppState, threadID string, page func() ui.Element) ui.Element {
	if !st.AwaitsReopened(threadID) {
		return page()
	}
	waits := func() bool {
		st.Track(state.DomainThreads, state.DomainData, state.DomainNav)
		return st.AwaitsReopened(threadID)
	}
	title := ""
	if tab := st.ActiveTab(); tab != nil {
		title = tab.Title
	}
	return ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Show(waits, func() {
			theme.EmptyState("bubble.left.and.bubble.right", title, "Loading messages…", nil)
		})
		ui.Show(func() bool { return !waits() }, func() { page() })
	})
}

// renderGUIRoot renders the window's content: the shell, what browser pages
// need at the window's root (panes.Manager.RenderBrowserHost), and the
// offscreen visual preview host + fullscreen visual lightbox.
func renderGUIRoot(st *state.AppState, routes shell.RouteRenderer, paneMgr *panes.Manager) {
	ui.Current().SetMenuPresentation(ui.PopoverMenus)
	shell.RootView(st, routes)
	paneMgr.RenderBrowserHost(st)
	if st != nil && st.VisualRuntime != nil {
		st.VisualRuntime.PreviewHost.RenderHost()
		st.VisualRuntime.RenderLightbox()
	}
}

// bindBrowserLifetimes destroys a thread's browser pages as the thread goes,
// or every thread's on a hub switch.
func bindBrowserLifetimes(st *state.AppState, paneMgr *panes.Manager) {
	st.OnThreadGone = func(threadID string) {
		paneMgr.ForgetBrowserThread(threadID)
		paneMgr.EndThreadShells(st, threadID)
	}
	st.BeforeCloseShell = func(threadID, tabID string, closeTab func()) {
		paneMgr.EndShell(st, threadID, tabID, closeTab)
	}
	st.ChatOverlay = func(threadID string, timeline, chat ui.Element) {
		paneMgr.FloatingBrowserInChat(st, threadID, timeline, chat)
	}
	st.BrowserToggle = func(threadID string) (state.BrowserToggleMode, func()) {
		return paneMgr.BrowserToggle(st, threadID)
	}
}

// newTerminalOpener returns a panes.TerminalOpener that makes a new shell in
// place of one that the hub doesn't know any more.
func newTerminalOpener(backend *clientBackend) panes.TerminalOpener {
	return func(ctx context.Context, id string, p terminals.Place) (io.ReadWriteCloser, string, error) {
		if id != "" {
			conn, got, err := backend.OpenShell(ctx, id, p)
			var gone *protocol.RPCError
			if !errors.As(err, &gone) || gone.Code != protocol.ErrCodeNotFound {
				// If it failed, the shell may well run on: a new one in its
				// place would leave it out of reach.
				return conn, got, err
			}
		}
		return backend.OpenShell(ctx, "", p)
	}
}

// onOtherHub reports whether a notification's link is of a hub that isn't in
// use now.
func onOtherHub(link string, st *state.AppState) bool {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return false
	}
	hub := u.Query().Get("hub")
	return hub != "" && st.ActiveHub.ID != "" && hub != st.ActiveHub.ID
}

// parseNovaURL parses nova:// and glitched-nova:// deep-link URLs into a navigation Route.
func parseNovaURL(rawURL string) (state.Route, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (!strings.EqualFold(u.Scheme, "nova") && !strings.EqualFold(u.Scheme, "glitched-nova")) {
		return state.Route{}, false
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	pathParts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(pathParts) == 1 && pathParts[0] == "" {
		pathParts = nil
	}

	id := ""
	if len(pathParts) > 0 {
		id = pathParts[0]
	}
	subPath := ""
	if len(pathParts) > 1 {
		subPath = strings.Join(pathParts[1:], "/")
	}

	switch host {
	case "", "new", "home":
		return state.Route{Kind: state.RouteNew}, true
	case "thread", "t":
		if id == "" {
			return state.Route{Kind: state.RouteThreads}, true
		}
		return state.Route{Kind: state.RouteThread, ID: id}, true
	case "threads":
		return state.Route{Kind: state.RouteThreads}, true
	case "issue", "issues":
		if id != "" {
			return state.Route{Kind: state.RouteIssueDetail, ID: id}, true
		}
		return state.Route{Kind: state.RouteIssues}, true
	case "pr", "pull", "pulls":
		if id != "" {
			return state.Route{Kind: state.RoutePullDetail, ID: id}, true
		}
		return state.Route{Kind: state.RoutePulls}, true
	case "automation", "automations":
		if id != "" {
			return state.Route{Kind: state.RouteAutomationDetail, ID: id}, true
		}
		return state.Route{Kind: state.RouteAutomations}, true
	case "drive":
		return state.Route{Kind: state.RouteDrive, ID: id, SubPath: subPath}, true
	case "memory":
		return state.Route{Kind: state.RouteMemory}, true
	case "captain", "captains":
		if id != "" && !strings.EqualFold(id, "new") {
			return state.Route{Kind: state.RouteThread, ID: id}, true
		}
		return state.Route{}, false
	case "explore":
		return state.Route{Kind: state.RouteExplore}, true
	case "skills":
		return state.Route{Kind: state.RouteDrive, Section: "skills"}, true
	case "mcp":
		return state.Route{Kind: state.RouteDrive, Section: "mcp"}, true
	case "themes":
		return state.Route{Kind: state.RouteSettings, Section: "appearance"}, true
	case "settings":
		section := id
		if section == "" {
			section = "general"
		}
		return state.Route{Kind: state.RouteSettings, Section: section, SubPath: subPath}, true
	default:
		return state.Route{}, false
	}
}

// isNewCaptainURL reports whether rawURL is a nova://captains or nova://captains/new
// deep link that should open the global New Captain popup directly.
func isNewCaptainURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (!strings.EqualFold(u.Scheme, "nova") && !strings.EqualFold(u.Scheme, "glitched-nova")) {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	if host != "captain" && host != "captains" {
		return false
	}
	trimmed := strings.Trim(u.Path, "/")
	return trimmed == "" || strings.EqualFold(trimmed, "new")
}

// editorEnv detects installed editors; tests replace it.
var editorEnv = exteditor.SystemEnv

// runEditorCommand runs an editor launch command to completion; tests replace it.
var runEditorCommand = func(prog string, args []string) error {
	out, err := exec.Command(prog, args...).CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

// openInExternalEditor opens targetPath in the resolved external editor and
// reports a missing editor or a failed launch with a toast. It never falls
// back to a plain "open", which would show folders in Finder.
func openInExternalEditor(st *state.AppState, editorPref, targetPath string) {
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return
	}
	r, err := editorEnv().Resolve(editorPref)
	if err != nil {
		st.PushToast(state.ToastError, "No external editor found.", "Choose one in Settings > General")
		return
	}
	prog, args := r.Command(targetPath)
	go launchEditor(st, r.Editor.Name, prog, args)
}

// launchEditor waits for the launch command's exit status, so a failed
// "open -a" is reported on the UI thread instead of being dropped.
func launchEditor(st *state.AppState, name, prog string, args []string) {
	if err := runEditorCommand(prog, args); err != nil {
		st.Dispatch(func() {
			st.PushToast(state.ToastError, "Couldn't open "+name, err.Error())
		})
	}
}

// runGUI boots the native macOS MyGo v0.10.0 desktop application.
func runGUI(args []string) error {
	launchCfg, err := parseGUILaunchArgs(args)
	if err != nil {
		return err
	}

	mygo.App.SetName("Glitched Nova")
	mygo.App.SetVersion(appVersion)

	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}

	var (
		appMu       sync.Mutex
		appState    *state.AppState
		mainWin     *mygo.Window
		pendingURLs []string
	)

	openURL := func(raw string, notified bool) {
		openNewCaptain := isNewCaptainURL(raw)
		route, ok := parseNovaURL(raw)
		if !ok && !openNewCaptain {
			return
		}
		appMu.Lock()
		st := appState
		win := mainWin
		if st == nil {
			pendingURLs = append(pendingURLs, raw)
			appMu.Unlock()
			return
		}
		appMu.Unlock()

		st.Dispatch(func() {
			if openNewCaptain {
				st.OpenNewCaptainModal()
				return
			}
			if route.Kind == state.RouteThread && route.ID != "" {
				if onOtherHub(raw, st) {
					st.PushToast(state.ToastInfo, "This thread is on another hub", "Switch to that hub to open it.")
					return
				}
				if notified {
					st.ShowNewest(route.ID) // It is about what is new.
				}
				st.OpenOrFocusThread(route.ID)
			} else {
				st.Navigate(route)
			}
		})
		if win != nil && !win.IsDestroyed() {
			win.Show()
			win.Focus()
			mygo.App.Focus()
		}
	}

	routeURL := func(raw string) { openURL(raw, false) }

	// Register deep-link and second-instance handlers before App.Run() so launch
	// arguments and nova:// / glitched-nova:// URLs are never missed.
	mygo.App.OnOpenURL(func(rawURL string) {
		routeURL(rawURL)
	})

	mygo.App.OnNotificationClick(func(id string) { openURL(id, true) }) // Its ID is the link to its thread.

	mygo.App.OnSecondInstance(func(secondArgs []string, _ string) {
		for _, a := range secondArgs {
			lower := strings.ToLower(a)
			if strings.HasPrefix(lower, "nova://") || strings.HasPrefix(lower, "glitched-nova://") {
				routeURL(a)
			}
		}
		appMu.Lock()
		win := mainWin
		appMu.Unlock()
		if win != nil && !win.IsDestroyed() {
			win.Show()
			win.Focus()
			mygo.App.Focus()
		}
	})

	var (
		cleanupOnce sync.Once
		cleanupFn   func()
	)
	runCleanup := func() {
		cleanupOnce.Do(func() {
			appMu.Lock()
			fn := cleanupFn
			appMu.Unlock()
			if fn != nil {
				fn()
			}
		})
	}

	guard := &quitGuard{
		state: func() *state.AppState {
			appMu.Lock()
			defer appMu.Unlock()
			return appState
		},
		quit:    func() { mygo.App.Quit() },
		confirm: askBeforeQuit,
	}
	mygo.App.OnBeforeQuit(guard.beforeQuit)

	mygo.App.OnQuit(func() {
		runCleanup()
	})

	mygo.App.WhenReady(func() {
		backend := newClientBackend(nil)
		st := state.NewAppState(backend)
		st.AwaitHubPreferences()
		st.SetConnection(state.ConnReconnecting)
		shell.LoadShellPrefs(st)

		paths, pathsErr := resolveCLIPaths(launchCfg.dataDir, launchCfg.port, launchCfg.dev)
		var hubMgr *HubManager
		keepTabs := !launchCfg.hubOverride().active() // A start with --hub is for once.
		var drafts *draftSaver
		if pathsErr == nil {
			if strings.TrimSpace(paths.DataDir) != "" {
				drafts = keepDrafts(st, paths.DataDir)
				keepUnsent(st, paths.DataDir)
				backend.SetProviderCachePath(filepath.Join(paths.DataDir, client.ClientModelsCacheFileName))
				backend.SetClientCachePath(filepath.Join(paths.DataDir, client.ClientCacheFileName))
			}
			hubMgr = newHubManager(hubManagerOptions{
				Backend:       backend,
				State:         st,
				Paths:         paths,
				BuildID:       buildID,
				AllowKeychain: true,
			})
			st.Hubs = hubMgr
			hubMgr.LoadInitialProfiles()
			if keepTabs {
				shell.ReopenTabs(st)
				time.AfterFunc(5*time.Second, func() { st.Dispatch(st.StopAwaitingReopened) })
			}
		}

		paneMgr := panes.NewManager()
		paneMgr.TerminalOpener = newTerminalOpener(backend)
		paneMgr.OnOpenExternalEditor = func(path string) {
			targetHostID := activeThreadHostID(st)
			if !st.IsLocalMacHost(targetHostID) {
				hostLabel := st.HostDisplayName(targetHostID)
				if hostLabel == "" {
					hostLabel = st.ActiveHubLabel()
				}
				if st.Window() != nil {
					mygo.Clipboard.WriteText(path)
				}
				st.PushToast(state.ToastInfo, "Remote path copied", fmt.Sprintf("Remote path on %s: %s", hostLabel, path))
				return
			}
			openInExternalEditor(st, st.Preferences.ExternalEditor, path)
		}

		pg := pages.NewPages()
		pg.CheckPermission = permissionflow.Check

		routes := buildRouteRenderer(paneMgr, pg)

		visualDataDir := ""
		if pathsErr == nil {
			visualDataDir = strings.TrimSpace(paths.DataDir)
			st.LocalDataDir = visualDataDir
		}
		visualRT := newVisualRuntime(st, backend, visualDataDir != "", visualDataDir, func(threadID, visualID, title, rawURL string) {
			st.OpenVisualSidePane(threadID, visualID, rawURL, title)
		})
		if err := mygoprotocol.Handle(visuals.Scheme, visualRT.Protocol); err != nil {
			log.Printf("nova: register %s protocol: %v", visuals.Scheme, err)
		}
		st.VisualRuntime = visualRT
		st.OnOpenWorkspaceFile = func(threadID, path string, line int) string {
			return paneMgr.OpenFileTab(st, threadID, "", path, line)
		}
		paneMgr.SetVisualPreviewHandler(func(ctx context.Context, req browsermcp.VisualPreviewRequest) (*browsermcp.VisualPreviewResult, error) {
			out, err := visualRT.PreviewHost.RenderPreview(ctx, req.HTML, req.Width, req.Appearance, visualRT.CurrentPalette())
			if err != nil {
				return nil, err
			}
			return &browsermcp.VisualPreviewResult{
				PNG:             out.PNG,
				Width:           out.Width,
				ContentHeight:   out.ContentHeight,
				CapturedHeight:  out.CapturedHeight,
				ConsoleMessages: out.ConsoleMessages,
			}, nil
		})

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                "Glitched Nova",
			Width:                1440,
			Height:               900,
			MinWidth:             900,
			MinHeight:            600,
			StateKey:             "main",
			Hidden:               true,
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TrafficLightPosition: &mygo.Point{X: 14, Y: 13},
			TitleBarHeight:       40,
			Content: ui.View(func() {
				if keepTabs {
					shell.KeepTabs(st)
				}
				renderGUIRoot(st, routes, paneMgr)
			}),
		})

		st.AttachWindow(win)
		visualRT.AttachWindow(win)
		paneMgr.SetBrowserOpener(sysweb.Opener(win))
		bindBrowserLifetimes(st, paneMgr)
		win.OnReadyToShow(win.Show)

		// Start the local browsermcp Unix socket bridge so live agent runs can
		// drive Nova's embedded browser pane tabs via `nova browser-mcp`.
		var browserLn net.Listener
		if pathsErr == nil && strings.TrimSpace(paths.DataDir) != "" {
			if mkErr := os.MkdirAll(paths.DataDir, 0o700); mkErr != nil {
				log.Printf("nova: browser socket dir: %v", mkErr)
			} else if chErr := os.Chmod(paths.DataDir, 0o700); chErr != nil {
				log.Printf("nova: browser socket dir chmod: %v", chErr)
			} else if ln, lerr := browsermcp.Listen(paths.DataDir); lerr != nil {
				log.Printf("nova: browser socket unavailable: %v", lerr)
			} else {
				browserLn = ln
				ab := paneMgr.AgentBrowser(st)
				go func() {
					if aerr := browsermcp.Accept(ln, ab.Call); aerr != nil {
						log.Printf("nova: browser socket: %v", aerr)
					}
				}()
			}
		}

		// Wire native folder & file pickers on a background goroutine so the UI thread never blocks.
		pickProjectFolder := func(onPick func(path string)) {
			if onPick == nil {
				return
			}
			go func() {
				chosen, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:            win,
					Title:             "Choose Project Folder",
					ButtonLabel:       "Select",
					Directory:         true,
					CreateDirectories: true,
				})
				if err != nil || len(chosen) == 0 || strings.TrimSpace(chosen[0]) == "" {
					return
				}
				picked := chosen[0]
				st.Dispatch(func() {
					onPick(picked)
				})
			}()
		}
		pg.OnBrowseFolder = pickProjectFolder
		thread.OnAddProjectFolder = pickProjectFolder
		st.OnBrowseFolder = pickProjectFolder

		pickFile := func(title, buttonLabel string, onPick func(path string)) {
			if onPick == nil {
				return
			}
			go func() {
				chosen, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:      win,
					Title:       title,
					ButtonLabel: buttonLabel,
				})
				if err != nil || len(chosen) == 0 || strings.TrimSpace(chosen[0]) == "" {
					return
				}
				picked := chosen[0]
				st.Dispatch(func() {
					onPick(picked)
				})
			}()
		}
		pg.OnBrowseFile = func(cb func(path string)) {
			pickFile("Choose File to Upload", "Upload", cb)
		}
		pages.OnPickBackgroundImage = func(cb func(path string)) {
			if cb == nil {
				return
			}
			go func() {
				chosen, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:      win,
					Title:       "Choose Background Image",
					ButtonLabel: "Choose",
					Filters: []mygo.FileFilter{
						{
							Name:       "Images",
							Extensions: []string{"png", "jpg", "jpeg", "webp", "gif", "bmp"},
							MIMETypes:  []string{"image/*"},
						},
					},
				})
				if err != nil || len(chosen) == 0 || strings.TrimSpace(chosen[0]) == "" {
					return
				}
				picked := chosen[0]
				st.Dispatch(func() {
					cb(picked)
				})
			}()
		}
		thread.OnPickAttachmentFiles = func(cb func(paths []string)) {
			if cb == nil {
				return
			}
			go func() {
				chosen, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
					Parent:      win,
					Title:       "Attach Files",
					ButtonLabel: "Attach",
					Multiple:    true,
				})
				if err != nil {
					chosen = nil
				}
				st.Dispatch(func() {
					cb(chosen)
				})
			}()
		}

		// Native macOS desktop notifications for run completion & attention requests.
		backend.SetNotifyFunc(func(id, title, body, group string) {
			shell.SendNotification(id, title, body, group)
		})

		showMainWindow := func() {
			if !win.IsDestroyed() {
				win.Show()
				win.Focus()
			}
			mygo.App.Focus()
		}
		requestQuit := guard.request

		// Native macOS App Menu (includes RoleAppMenu + RoleEditMenu) and Menu Bar Tray.
		shell.InstallAppMenu(st, requestQuit)
		tray, err := shell.SetupTray(st, nil, showMainWindow)
		if err != nil {
			log.Printf("nova: menu bar tray unavailable: %v", err)
		}
		hooks := &shell.DesktopHooks{
			State:  st,
			Tray:   tray,
			OnShow: showMainWindow,
			OnNewThread: func() {
				st.Dispatch(func() { st.Navigate(state.Route{Kind: state.RouteNew}) })
			},
			OnSelectThread: func(threadID string) {
				st.Dispatch(func() { st.OpenOrFocusThread(threadID) })
			},
			OnQuit: requestQuit,
		}
		if tray != nil {
			_ = hooks.RefreshTray()
		}
		backend.SetTraySyncFunc(func() {
			if hooks != nil && hooks.Tray != nil {
				_ = hooks.RefreshTray()
			}
		})

		bgCtx, bgCancel := context.WithCancel(context.Background())

		cleanup := func() {
			bgCancel()
			if browserLn != nil {
				_ = browserLn.Close()
			}
			backend.SetTraySyncFunc(nil)
			pages.OnPickBackgroundImage = nil
			thread.OnPickAttachmentFiles = nil
			thread.OnAddProjectFolder = nil
			st.OnBrowseFolder = nil
			_ = shell.SaveShellPrefs(st)
			if drafts != nil {
				drafts.save()
			}
			paneMgr.Close()
			visualRT.Close()
			mygoprotocol.Unhandle(visuals.Scheme)
			if hubMgr != nil {
				stopLocal := strings.EqualFold(strings.TrimSpace(os.Getenv("NOVA_STOP_DAEMON_ON_QUIT")), "1")
				hubMgr.Close(stopLocal)
			} else if cli := backend.Client(); cli != nil {
				_ = cli.Close()
			}
			if tray != nil {
				tray.Destroy()
			}
		}

		appMu.Lock()
		appState = st
		mainWin = win
		cleanupFn = cleanup
		queued := pendingURLs
		pendingURLs = nil
		appMu.Unlock()

		win.OnClose(guard.windowClose)
		win.OnClosed(func() {
			visualRT.AttachWindow(nil)
			st.AttachWindow(nil)
		})
		win.OnFocus(func() { st.DispatchQuiet(st.WindowFocused) })

		mygo.App.OnActivate(func(_ bool) {
			if !win.IsDestroyed() {
				win.Show()
				win.Focus()
			}
		})

		mygo.App.OnDidBecomeActive(func() {
			st.Dispatch(func() { st.ReadRollbackUndos("") }) // The user may come from an editor.
			if cli := backend.Client(); cli != nil {
				go func() {
					pCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
					defer cancel()
					_ = cli.ProbeOrReconnect(pCtx)
				}()
			} else if hubMgr != nil {
				go func() {
					rCtx, cancel := context.WithTimeout(bgCtx, time.Minute)
					defer cancel()
					_ = hubMgr.RetryConnection(rCtx) // shown in the window
				}()
			}
		})

		// Replay any nova:// URLs that arrived before WhenReady completed.
		for _, raw := range queued {
			routeURL(raw)
		}

		if hubMgr != nil {
			retryForUnsent(bgCtx, st, hubMgr.RetryConnection, firstHubRetry)
		}

		// Background hub connection (remote VPS hub directly, or local daemon discovery/autostart),
		// hydration, and realtime event stream. Runs strictly off the UI thread so the native
		// window opens immediately with zero freeze.
		go func() {
			if pathsErr != nil || hubMgr == nil {
				st.Dispatch(func() {
					st.SetConnection(state.ConnDisconnected)
					if pathsErr != nil {
						st.ConnectionError = pathsErr.Error()
					} else {
						st.ConnectionError = "hub manager unavailable"
					}
				})
				return
			}
			if err := hubMgr.Start(bgCtx, launchCfg.hubOverride()); err != nil && bgCtx.Err() == nil {
				log.Printf("nova: hub startup error: %v", err)
			}
		}()
	})

	return mygo.App.Run()
}
