//go:build android || ios

package main

import (
	"context"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// mobileKeepState holds only non-secret navigation and composer draft fields
// persisted across mobile OS background suspension via mygo.KeepState.
// Sensitive form fields (HubToken, HubPairingCode, EnvDrafts) and runtime UI
// handles/maps are intentionally excluded.
type mobileKeepState struct {
	ActiveTab       int
	ActiveThreadID  string
	ComposingNew    bool
	LastThreadID    string
	DraftText       string
	DraftProviderID string
	DraftModelID    string
	DraftEffort     protocol.ReasoningEffort
	DraftPermission protocol.PermissionMode
	DraftHostID     string
	DraftProjectID  string
}

func applyKeptMobileState(sh *mobile.Shell, saved *mobileKeepState) {
	if sh == nil || saved == nil {
		return
	}
	if saved.ActiveTab >= mobile.TabInbox && saved.ActiveTab <= mobile.TabMachines {
		sh.ActiveTab = saved.ActiveTab
	}
	sh.ActiveThreadID = saved.ActiveThreadID
	sh.ComposingNew = saved.ComposingNew
	sh.LastThreadID = saved.LastThreadID
	sh.DraftText = saved.DraftText
	sh.DraftProviderID = saved.DraftProviderID
	sh.DraftModelID = saved.DraftModelID
	sh.DraftEffort = saved.DraftEffort
	if saved.DraftPermission != "" {
		sh.DraftPermission = saved.DraftPermission
	}
	sh.DraftHostID = saved.DraftHostID
	sh.DraftProjectID = saved.DraftProjectID
}

func snapshotKeptMobileState(saved *mobileKeepState, sh *mobile.Shell) {
	if saved == nil || sh == nil {
		return
	}
	saved.ActiveTab = sh.ActiveTab
	saved.ActiveThreadID = sh.ActiveThreadID
	saved.ComposingNew = sh.ComposingNew
	saved.LastThreadID = sh.LastThreadID
	saved.DraftText = sh.DraftText
	saved.DraftProviderID = sh.DraftProviderID
	saved.DraftModelID = sh.DraftModelID
	saved.DraftEffort = sh.DraftEffort
	saved.DraftPermission = sh.DraftPermission
	saved.DraftHostID = sh.DraftHostID
	saved.DraftProjectID = sh.DraftProjectID
}

// applyMobileDeepLink handles nova:// and glitched-nova:// URLs on mobile.
func applyMobileDeepLink(rawURL string, st *state.AppState, sh *mobile.Shell) bool {
	if sh == nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (!strings.EqualFold(u.Scheme, "nova") && !strings.EqualFold(u.Scheme, "glitched-nova")) {
		return false
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	pathParts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(pathParts) == 1 && pathParts[0] == "" {
		pathParts = nil
	}
	id := ""
	if len(pathParts) > 0 {
		id = strings.TrimSpace(pathParts[0])
	}

	switch host {
	case "", "new", "home":
		sh.ActiveThreadID = ""
		sh.ComposingNew = true
		return true
	case "thread", "t":
		if id == "" {
			sh.ActiveThreadID = ""
			sh.ComposingNew = false
			sh.ActiveTab = mobile.TabInbox
			return true
		}
		sh.ActiveThreadID = id
		sh.LastThreadID = id
		sh.ComposingNew = false
		return true
	case "threads", "inbox":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabInbox
		return true
	case "chat":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabChat
		return true
	case "agents", "captains":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabAgents
		return true
	case "machines", "hosts", "hubs":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabMachines
		return true
	case "pair":
		q := u.Query()
		if hubURL := strings.TrimSpace(q.Get("url")); hubURL != "" {
			sh.HubURL = hubURL
		}
		if code := strings.TrimSpace(q.Get("code")); code != "" {
			sh.HubPairingCode = code
			sh.HubConnectMode = 0
		}
		if name := strings.TrimSpace(q.Get("name")); name != "" {
			sh.HubName = name
		}
		if st != nil && (st.IsRemoteHub() || st.Connection == state.ConnConnected) {
			sh.HubPairSheetOpen = true
		}
		return true
	default:
		return false
	}
}

func resolveMobileDataDir() string {
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil && strings.TrimSpace(dir) != "" {
		return dir
	}
	return filepath.Join(os.TempDir(), "glitched-nova")
}

func main() {
	mygo.App.SetName("Glitched Nova")
	mygo.App.SetVersion("0.1.0")

	// Register state preservation before WhenReady opens the window so
	// restored navigation and draft state is already populated in WhenReady.
	kept := &mobileKeepState{
		ActiveTab:       mobile.TabInbox,
		DraftPermission: protocol.PermissionSupervised,
	}
	mygo.KeepState(kept)

	var (
		appMu       sync.Mutex
		appState    *state.AppState
		appShell    *mobile.Shell
		pendingURLs []string
	)

	handleURL := func(rawURL string) {
		appMu.Lock()
		st := appState
		sh := appShell
		if st == nil || sh == nil {
			pendingURLs = append(pendingURLs, rawURL)
			appMu.Unlock()
			return
		}
		appMu.Unlock()

		st.Dispatch(func() {
			applyMobileDeepLink(rawURL, st, sh)
		})
	}

	mygo.App.OnOpenURL(func(rawURL string) {
		handleURL(rawURL)
	})

	mygo.App.WhenReady(func() {
		dataDir := resolveMobileDataDir()
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			log.Printf("nova mobile: data dir %s: %v", dataDir, err)
		}

		backend := newClientBackend(nil)
		st := state.NewAppState(backend)
		st.ActiveHub = state.HubProfileView{}
		st.Connection = state.ConnDisconnected

		sh := mobile.NewShell()
		applyKeptMobileState(sh, kept)

		hubMgr := NewMobileHubManager(MobileHubManagerOptions{
			DataDir:       dataDir,
			Backend:       backend,
			State:         st,
			AllowKeychain: true,
		})
		st.Hubs = hubMgr
		hubMgr.LoadInitialProfiles()

		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "Glitched Nova",
			Content: ui.View(func(c *ui.Context) {
				mobile.RootView(c, st, sh)
				snapshotKeptMobileState(kept, sh)
			}),
		})
		st.AttachWindow(win)

		bgCtx, bgCancel := context.WithCancel(context.Background())
		var closeOnce sync.Once
		cleanup := func() {
			closeOnce.Do(func() {
				bgCancel()
				hubMgr.Close()
			})
		}

		win.OnClosed(func() {
			st.AttachWindow(nil)
			cleanup()
		})
		mygo.App.OnQuit(cleanup)

		reconnect := func() {
			go func() {
				rCtx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
				defer cancel()
				_ = hubMgr.Reconnect(rCtx)
			}()
		}
		mygo.App.OnActivate(func(_ bool) {
			reconnect()
		})
		mygo.App.OnDidBecomeActive(func() {
			reconnect()
		})

		appMu.Lock()
		appState = st
		appShell = sh
		queued := pendingURLs
		pendingURLs = nil
		appMu.Unlock()

		for _, raw := range queued {
			handleURL(raw)
		}

		go func() {
			if err := hubMgr.Start(bgCtx); err != nil && bgCtx.Err() == nil {
				log.Printf("nova mobile: hub startup: %v", err)
			}
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Printf("nova mobile: %v", err)
		os.Exit(1)
	}
}
