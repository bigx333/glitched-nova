//go:build android || ios

package main

import (
	"context"
	"log"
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
	sh.Sync()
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
		appCtx      context.Context
		pendingURLs []string
	)

	handleURL := func(rawURL string) {
		appMu.Lock()
		st := appState
		sh := appShell
		ctx := appCtx
		if st == nil || sh == nil {
			pendingURLs = append(pendingURLs, rawURL)
			appMu.Unlock()
			return
		}
		appMu.Unlock()

		st.Dispatch(func() {
			applyMobileDeepLinkWithContext(ctx, rawURL, st, sh)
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
		sh.DataDir = dataDir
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
			Content: ui.View(func() {
				mobile.RootView(st, sh)
				snapshotKeptMobileState(kept, sh)
			}),
		})
		st.AttachWindow(win)

		bgCtx, bgCancel := context.WithCancel(context.Background())
		var closeOnce sync.Once
		cleanup := func() {
			closeOnce.Do(func() {
				snapshotKeptMobileState(kept, sh)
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
		mygo.App.OnActivate(func(active bool) {
			if !active {
				st.Dispatch(func() {
					snapshotKeptMobileState(kept, sh)
				})
				return
			}
			reconnect()
		})
		mygo.App.OnDidBecomeActive(func() {
			reconnect()
		})

		appMu.Lock()
		appState = st
		appShell = sh
		appCtx = bgCtx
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
			if bgCtx.Err() != nil {
				return
			}
			envHubURL := strings.TrimSpace(os.Getenv("NOVA_HUB_URL"))
			envPairCode := strings.TrimSpace(os.Getenv("NOVA_HUB_PAIR"))
			envHubName := strings.TrimSpace(os.Getenv("NOVA_HUB_NAME"))
			if envHubURL == "" || envPairCode == "" {
				return
			}
			st.Dispatch(func() {
				if (st.IsRemoteHub() && st.Connection == state.ConnConnected) || sh.HubConnectBusy {
					return
				}
				triggerMobileAutoPair(bgCtx, st, sh, state.HubConnectParams{
					Name:        envHubName,
					Address:     envHubURL,
					PairingCode: envPairCode,
					Activate:    true,
				})
			})
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Printf("nova mobile: %v", err)
		os.Exit(1)
	}
}
