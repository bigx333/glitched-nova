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
	mygoprotocol "github.com/egoist/mygo/protocol"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

func resolveMobileDataDir() string {
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil && strings.TrimSpace(dir) != "" {
		return dir
	}
	return filepath.Join(os.TempDir(), "glitched-nova")
}

func main() {
	mygo.App.SetName("Glitched Nova")
	mygo.App.SetVersion("0.1.0")

	// The shell is read as the OS suspends the app (on the main thread), so
	// what is saved is what the shell holds then.
	var keptShell *mobile.Shell
	var keptState *state.AppState
	mygo.App.OnSaveState(func() []byte { return encodeKeptMobileState(keptShell, keptState) })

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
		applyKeptMobileState(sh, st, decodeKeptMobileState(mygo.App.RestoredState()))
		keptShell, keptState = sh, st

		hubMgr := NewMobileHubManager(MobileHubManagerOptions{
			DataDir:       dataDir,
			Backend:       backend,
			State:         st,
			AllowKeychain: true,
		})
		st.Hubs = hubMgr
		hubMgr.LoadInitialProfiles()

		visualRT := newVisualRuntime(st, backend, false, "", nil)
		if err := mygoprotocol.Handle(visuals.Scheme, visualRT.Protocol); err != nil {
			log.Printf("nova mobile: register %s protocol: %v", visuals.Scheme, err)
		}
		st.VisualRuntime = visualRT

		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "Glitched Nova",
			Content: ui.View(func() {
				mobile.RootView(st, sh)
			}),
		})
		st.AttachWindow(win)
		visualRT.AttachWindow(win)

		bgCtx, bgCancel := context.WithCancel(context.Background())
		var closeOnce sync.Once
		cleanup := func() {
			closeOnce.Do(func() {
				bgCancel()
				visualRT.Close()
				mygoprotocol.Unhandle(visuals.Scheme)
				hubMgr.Close()
			})
		}

		win.OnClosed(func() {
			visualRT.AttachWindow(nil)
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
			if active {
				reconnect()
			}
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
