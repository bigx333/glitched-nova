//go:build android || ios

package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/plugins/preferences"
	mygoprotocol "github.com/egoist/mygo/protocol"
	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"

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
	var drafts *draftSaver
	mygo.App.OnSaveState(func() []byte {
		if drafts != nil { // What was typed in the last second.
			keptShell.NoteDrafts(keptState)
			drafts.save()
		}
		return encodeKeptMobileState(keptShell, keptState)
	})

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

	mygo.App.OnNotificationClick(func(id string) { handleURL(phoneNotificationLink(id)) })
	onPushOpened(handleURL)

	mygo.App.WhenReady(func() {
		dataDir := resolveMobileDataDir()
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			log.Printf("nova mobile: data dir %s: %v", dataDir, err)
		}

		backend := newClientBackend(nil)
		st := state.NewAppState(backend)
		st.AwaitHubPreferences()
		st.ActiveHub = state.HubProfileView{}
		st.SetConnection(state.ConnDisconnected)

		sh := mobile.NewShell()
		sh.DataDir = dataDir
		keepUnsent(st, dataDir)
		keptDrafts := keepPhoneDrafts(st, sh, dataDir)
		applyKeptMobileState(sh, st, decodeKeptMobileState(mygo.App.RestoredState()))
		keptShell, keptState, drafts = sh, st, keptDrafts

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

		bgCtx, bgCancel := context.WithCancel(context.Background())
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "Glitched Nova",
			Content: ui.View(func() {
				mobile.RootView(st, sh)
			}),
		})
		st.AttachWindow(win)

		shown := make(map[string]*mygo.Notification) // The notifier shows and removes one at a time.
		notifier := &phoneNotifier{
			st: st,
			sh: sh,
			allowed: func() bool {
				status, err := permissionflow.Check(permissionflow.Notifications)
				return err == nil && status == permissionflow.Granted
			},
			ask: func() bool {
				status, err := permissionflow.Request(bgCtx, permissionflow.Notifications)
				return err == nil && status == permissionflow.Granted
			},
			show: func(id, title, body string) error {
				if runtime.GOOS == "android" && strings.HasPrefix(id, "nova://thread/") {
					return mygo.Native("threadNotifications").Call(bgCtx, "show", map[string]string{"link": id, "title": title, "body": body}, nil)
				}
				shown[id] = mygo.NewNotification(mygo.NotificationOptions{ID: id, Title: title, Body: body})
				return shown[id].Show()
			},
			remove: func(id string) {
				note := shown[id]
				if note == nil { // An earlier run showed it.
					note = mygo.NewNotification(mygo.NotificationOptions{ID: id})
				}
				note.Close()
				delete(shown, id)
			},
			saveOpen: func(open map[string]string) {
				if err := preferences.Set(phoneOpenPrefKey, open); err != nil {
					log.Printf("nova mobile: save the open notifications: %v", err)
				}
			},
			save: func(on bool) {
				if err := preferences.Set(phoneNotifyPrefKey, on); err != nil {
					log.Printf("nova mobile: save the notification switch: %v", err)
				}
			},
			keepRunning: mygo.Power.KeepRunning,
			dispatch:    st.Dispatch,
		}
		phoneID, pushHubs := "", map[string]pushHub(nil)
		if preferences.Get(phonePushIDKey, &phoneID); phoneID == "" {
			phoneID = uuid.NewString()
			if err := preferences.Set(phonePushIDKey, phoneID); err != nil {
				log.Printf("nova mobile: save the phone's ID: %v", err)
			}
		}
		preferences.Get(phonePushHubsKey, &pushHubs)
		if pusher := newPhonePush(phoneID, pushHubs); connectPhonePush(pusher) {
			pusher.saveHubs = func(hubs map[string]pushHub) {
				if err := preferences.Set(phonePushHubsKey, hubs); err != nil {
					log.Printf("nova mobile: save the hubs that send notifications: %v", err)
				}
			}
			notifier.savePushed = func(pushed map[string]pushedQuestion) {
				if err := preferences.Set(phonePushedKey, pushed); err != nil {
					log.Printf("nova mobile: save the questions of hubs: %v", err)
				}
			}
			preferences.Get(phonePushedKey, &notifier.pushed)
			pusher.serve(notifier, hubMgr, backend)
			onPushArrived(notifier.arrived)
			go pusher.run(bgCtx)
		}
		preferences.Get(phoneOpenPrefKey, &notifier.open)
		wantNotifications := false
		chosen := preferences.Get(phoneNotifyPrefKey, &wantNotifications)
		notifier.start(wantNotifications, chosen)
		backend.setPhoneNotifier(notifier)
		backend.SetTraySyncFunc(notifier.workChanged)
		mygo.Power.OnSuspend(notifier.suspend)
		mygo.Power.OnResume(notifier.resume)
		visualRT.AttachWindow(win)

		var closeOnce sync.Once
		cleanup := func() {
			closeOnce.Do(func() {
				bgCancel()
				keptDrafts.save()
				notifier.letGo()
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

		retryForUnsent(bgCtx, st, hubMgr.Reconnect, firstHubRetry)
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
			st.Dispatch(func() { st.ReadRollbackUndos("") })
			st.DispatchQuiet(st.WindowFocused)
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
			if bgCtx.Err() != nil {
				return
			}
			envHubURL := strings.TrimSpace(os.Getenv("NOVA_HUB_URL"))
			envPairCode := strings.TrimSpace(os.Getenv("NOVA_HUB_PAIR"))
			envHubName := strings.TrimSpace(os.Getenv("NOVA_HUB_NAME"))
			if envHubURL == "" || envPairCode == "" {
				return
			}
			// Another app can set this too in a debug build, so it is no more than
			// a link.
			st.Dispatch(func() {
				if !st.IsRemoteHub() || st.Connection != state.ConnConnected {
					sh.OfferHub(st, envHubName, envHubURL, envPairCode)
				}
			})
		}()
	})

	if err := mygo.App.Run(); err != nil {
		log.Printf("nova mobile: %v", err)
		os.Exit(1)
	}
}
