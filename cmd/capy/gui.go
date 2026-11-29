package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"

	"capy/internal/client"
	"capy/internal/daemon/lifecycle"
	"capy/internal/protocol"
	"capy/internal/ui/pages"
	"capy/internal/ui/panes"
	"capy/internal/ui/shell"
	"capy/internal/ui/state"
	"capy/internal/ui/tile"
	"capy/internal/ui/thread"
)

type guiLaunchConfig struct {
	dataDir string
	port    int
	dev     bool
}

func parseGUILaunchArgs(args []string) guiLaunchConfig {
	cfg := guiLaunchConfig{
		port: -1,
		dev:  strings.EqualFold(strings.TrimSpace(os.Getenv("CAPY_DEV")), "1") || strings.EqualFold(strings.TrimSpace(os.Getenv("CAPY_DEV")), "true"),
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--dev":
			cfg.dev = true
		case arg == "--data-dir" && i+1 < len(args):
			i++
			cfg.dataDir = args[i]
		case strings.HasPrefix(arg, "--data-dir="):
			cfg.dataDir = strings.TrimPrefix(arg, "--data-dir=")
		case arg == "--port" && i+1 < len(args):
			i++
			if p, err := strconv.Atoi(args[i]); err == nil {
				cfg.port = p
			}
		case strings.HasPrefix(arg, "--port="):
			if p, err := strconv.Atoi(strings.TrimPrefix(arg, "--port=")); err == nil {
				cfg.port = p
			}
		}
	}
	return cfg
}

// buildRouteRenderer wires all Capy UI screens (Home, ThreadWorkspace + panes,
// and all Full-Capy-Parity pages) into shell.RouteRenderer.
func buildRouteRenderer(paneMgr *panes.Manager, pg *pages.Pages) shell.RouteRenderer {
	var routes shell.RouteRenderer
	if pg != nil {
		pg.BindRoutes(&routes)
	}
	routes.RenderHome = thread.HomeView
	routes.RenderThread = func(c *ui.Context, st *state.AppState, threadID string) ui.Element {
		var paneRenderer tile.PaneRenderer
		if paneMgr != nil {
			paneMgr.PruneThread(threadID, st.LayoutForThread(threadID))
			paneRenderer = paneMgr.RendererForThread(st, threadID, nil)
		}
		return thread.ThreadWorkspaceView(c, st, threadID, paneRenderer)
	}
	return routes
}

// newTerminalOpener returns a panes.TerminalOpener backed by client.OpenTerminalConn
// with automatic session creation and stale-session recovery.
func newTerminalOpener(backend *clientBackend) panes.TerminalOpener {
	return func(ctx context.Context, workspaceRoot, existingSessionID string) (io.ReadWriteCloser, string, error) {
		cli, err := backend.ready()
		if err != nil {
			return nil, "", err
		}
		if existingSessionID != "" {
			conn, err := cli.OpenTerminalConn(ctx, client.TerminalConnOptions{
				TerminalID: existingSessionID,
				Cols:       120,
				Rows:       32,
			})
			if err == nil {
				return conn, existingSessionID, nil
			}
		}
		sess, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
			Cwd:  workspaceRoot,
			Cols: 120,
			Rows: 32,
		})
		if err != nil {
			return nil, "", fmt.Errorf("create terminal session: %w", err)
		}
		conn, err := cli.OpenTerminalConn(ctx, client.TerminalConnOptions{
			TerminalID: sess.ID,
			Cols:       120,
			Rows:       32,
		})
		if err != nil {
			return nil, "", err
		}
		return conn, sess.ID, nil
	}
}

// parseCapyURL parses capy:// deep-link URLs into a Capy navigation Route.
func parseCapyURL(rawURL string) (state.Route, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "capy") {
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
		return state.Route{Kind: state.RouteCaptains}, true
	case "explore", "skills", "mcp", "themes":
		return state.Route{Kind: state.RouteExplore}, true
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

func openInExternalEditor(editorPref, targetPath string) {
	targetPath = strings.TrimSpace(targetPath)
	if targetPath == "" {
		return
	}
	editorPref = strings.TrimSpace(editorPref)
	go func() {
		var cmd *exec.Cmd
		switch strings.ToLower(editorPref) {
		case "":
			if runtime.GOOS == "darwin" {
				cmd = exec.Command("open", targetPath)
			} else {
				cmd = exec.Command("xdg-open", targetPath)
			}
		case "vscode", "code", "visual studio code":
			if _, err := exec.LookPath("code"); err == nil {
				cmd = exec.Command("code", targetPath)
			} else if runtime.GOOS == "darwin" {
				cmd = exec.Command("open", "-a", "Visual Studio Code", targetPath)
			}
		case "cursor":
			if _, err := exec.LookPath("cursor"); err == nil {
				cmd = exec.Command("cursor", targetPath)
			} else if runtime.GOOS == "darwin" {
				cmd = exec.Command("open", "-a", "Cursor", targetPath)
			}
		case "zed":
			if _, err := exec.LookPath("zed"); err == nil {
				cmd = exec.Command("zed", targetPath)
			} else if runtime.GOOS == "darwin" {
				cmd = exec.Command("open", "-a", "Zed", targetPath)
			}
		default:
			if _, err := exec.LookPath(editorPref); err == nil {
				cmd = exec.Command(editorPref, targetPath)
			} else if runtime.GOOS == "darwin" {
				cmd = exec.Command("open", "-a", editorPref, targetPath)
			}
		}
		if cmd != nil {
			_ = cmd.Start()
		}
	}()
}

// runGUI boots the native macOS MyGo v0.10.0 desktop application.
func runGUI(args []string) error {
	launchCfg := parseGUILaunchArgs(args)

	mygo.App.SetName("Capy")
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

	routeURL := func(raw string) {
		route, ok := parseCapyURL(raw)
		if !ok {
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
			if route.Kind == state.RouteThread && route.ID != "" {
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

	// Register deep-link and second-instance handlers before App.Run() so launch
	// arguments and capy:// URLs are never missed.
	mygo.App.OnOpenURL(func(rawURL string) {
		routeURL(rawURL)
	})

	mygo.App.OnSecondInstance(func(secondArgs []string, _ string) {
		for _, a := range secondArgs {
			if strings.HasPrefix(strings.ToLower(a), "capy://") {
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
		cleanupOnce   sync.Once
		cleanupFn     func()
		quitConfirmed atomic.Bool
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

	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if e.SessionEnding || quitConfirmed.Load() {
			return
		}
		appMu.Lock()
		st := appState
		appMu.Unlock()
		if st == nil || shell.ActiveRunCount(st) == 0 || shell.KeepRunningAfterQuit() {
			return
		}
		e.PreventDefault()
		shell.ConfirmQuitIfActiveRuns(mygo.App, st, func() {
			quitConfirmed.Store(true)
			mygo.App.Quit()
		})
	})

	mygo.App.OnQuit(func() {
		runCleanup()
	})

	mygo.App.WhenReady(func() {
		backend := newClientBackend(nil)
		st := state.NewAppState(backend)
		st.Connection = state.ConnReconnecting
		shell.LoadShellPrefs(st)

		paneMgr := panes.NewManager()
		paneMgr.TerminalOpener = newTerminalOpener(backend)
		paneMgr.OnSendReviewComment = func(threadID, comment string) {
			comment = strings.TrimSpace(comment)
			if comment == "" {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_, err := backend.SendMessage(ctx, protocol.MessageSendParams{
					ThreadID: threadID,
					Text:     comment,
					Delivery: "auto",
				})
				st.Dispatch(func() {
					if err != nil {
						st.PushToast(state.ToastError, "Comment failed", err.Error())
					} else {
						st.PushToast(state.ToastSuccess, "Review comment sent", "Posted to thread.")
					}
				})
			}()
		}
		paneMgr.OnOpenExternalEditor = func(path string) {
			openInExternalEditor(st.Preferences.ExternalEditor, path)
		}

		pg := pages.NewPages()
		pg.CheckPermission = permissionflow.Check
		pg.OpenPermSetting = permissionflow.OpenSettings

		routes := buildRouteRenderer(paneMgr, pg)

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                "Capy",
			Width:                1440,
			Height:               900,
			MinWidth:             900,
			MinHeight:            600,
			StateKey:             "main",
			Hidden:               true,
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TrafficLightPosition: &mygo.Point{X: 14, Y: 13},
			TitleBarHeight:       40,
			Content: ui.View(func(c *ui.Context) {
				c.SetMenuPresentation(ui.PopoverMenus)
				shell.RootView(c, st, routes)
			}),
		})

		st.AttachWindow(win)
		win.OnReadyToShow(win.Show)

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
		thread.OnPickAttachmentFile = func(cb func(path string)) {
			pickFile("Attach File", "Attach", cb)
		}

		// Native macOS desktop notifications for run completion & attention requests.
		backend.SetNotifyFunc(func(title, subtitle, body, group string) {
			shell.SendNotification(title, subtitle, body, group)
		})

		showMainWindow := func() {
			if !win.IsDestroyed() {
				win.Show()
				win.Focus()
			}
			mygo.App.Focus()
		}
		requestQuit := func() {
			shell.ConfirmQuitIfActiveRuns(mygo.App, st, func() {
				quitConfirmed.Store(true)
				mygo.App.Quit()
			})
		}

		// Native macOS App Menu (includes RoleAppMenu + RoleEditMenu) and Menu Bar Tray.
		shell.InstallAppMenu(st, requestQuit)
		tray, err := shell.SetupTray(st, nil, showMainWindow)
		if err != nil {
			log.Printf("capy: menu bar tray unavailable: %v", err)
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

		var (
			daemonMu  sync.Mutex
			daemonMgr *lifecycle.DaemonManager
		)

		cleanup := func() {
			bgCancel()
			backend.SetTraySyncFunc(nil)
			thread.OnPickAttachmentFile = nil
			thread.OnAddProjectFolder = nil
			_ = shell.SaveShellPrefs(st)
			paneMgr.Close()
			if cli := backend.Client(); cli != nil {
				_ = cli.Close()
			}
			if tray != nil {
				tray.Destroy()
			}
			// Keep detached capyd running in background by default (Zeron pattern).
			if strings.EqualFold(strings.TrimSpace(os.Getenv("CAPY_STOP_DAEMON_ON_QUIT")), "1") {
				daemonMu.Lock()
				mgr := daemonMgr
				daemonMu.Unlock()
				if mgr != nil {
					stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = mgr.Stop(stopCtx)
					cancel()
				}
			}
		}

		appMu.Lock()
		appState = st
		mainWin = win
		cleanupFn = cleanup
		queued := pendingURLs
		pendingURLs = nil
		appMu.Unlock()

		win.OnClosed(func() {
			st.AttachWindow(nil)
			runCleanup()
		})

		mygo.App.OnActivate(func(_ bool) {
			if !win.IsDestroyed() {
				win.Show()
				win.Focus()
			}
		})

		mygo.App.OnDidBecomeActive(func() {
			if cli := backend.Client(); cli != nil {
				go func() {
					pCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
					defer cancel()
					_ = cli.ProbeOrReconnect(pCtx)
				}()
			}
		})

		// Replay any capy:// URLs that arrived before WhenReady completed.
		for _, raw := range queued {
			routeURL(raw)
		}

		// Background daemon discovery/autostart, WS connection, hydration, and realtime stream.
		// Runs strictly off the UI thread so the native window opens immediately with zero freeze.
		go func() {
			paths, err := resolveCLIPaths(launchCfg.dataDir, launchCfg.port, launchCfg.dev)
			if err != nil {
				st.Dispatch(func() {
					st.Connection = state.ConnDisconnected
					st.ConnectionError = err.Error()
				})
				return
			}

			mgr, err := lifecycle.NewDaemonManager(lifecycle.ManagerOptions{
				Paths:           paths,
				ExpectedBuildID: lifecycle.ExecutableBuildID(buildID),
				// Strip MYGO_AUTOMATION so detached capyd never collides with the GUI's E2E socket.
				Env: []string{"MYGO_AUTOMATION="},
			})
			if err != nil {
				st.Dispatch(func() {
					st.Connection = state.ConnDisconnected
					st.ConnectionError = err.Error()
				})
				return
			}
			daemonMu.Lock()
			daemonMgr = mgr
			daemonMu.Unlock()

			if _, err := mgr.EnsureRunning(bgCtx); err != nil {
				if bgCtx.Err() != nil {
					return
				}
				st.Dispatch(func() {
					st.Connection = state.ConnDisconnected
					st.ConnectionError = err.Error()
				})
				return
			}

			cli, err := client.New(client.Options{
				Bootstrap: mgr.Bootstrap,
				OnStateChange: func(cs client.State) {
					st.Dispatch(func() {
						switch cs {
						case client.StateConnected:
							st.Connection = state.ConnConnected
							st.ConnectionError = ""
						case client.StateConnecting, client.StateReconnecting:
							st.Connection = state.ConnReconnecting
						default:
							st.Connection = state.ConnDisconnected
						}
					})
				},
				OnReconnect: func() {
					go func() {
						_ = backend.Hydrate(bgCtx, st)
					}()
				},
			})
			if err != nil {
				st.Dispatch(func() {
					st.Connection = state.ConnDisconnected
					st.ConnectionError = err.Error()
				})
				return
			}

			if err := cli.Connect(bgCtx); err != nil {
				if bgCtx.Err() != nil {
					return
				}
				st.Dispatch(func() {
					st.Connection = state.ConnDisconnected
					st.ConnectionError = err.Error()
				})
				return
			}

			backend.SetClient(cli)

			if err := backend.Hydrate(bgCtx, st); err != nil && bgCtx.Err() == nil {
				log.Printf("capy: initial hydrate warning: %v", err)
			}

			if err := backend.RunEventStream(bgCtx, st, st.Sound); err != nil && bgCtx.Err() == nil {
				log.Printf("capy: event stream stopped: %v", err)
			}
		}()
	})

	return mygo.App.Run()
}
