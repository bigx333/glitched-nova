package main

import (
	"encoding/json"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
)

// mobileKeepState holds only non-secret navigation and composer draft fields
// persisted across mobile OS background suspension via mygo.App.OnSaveState.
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

// encodeKeptMobileState returns what sh holds now, for OnSaveState, which
// calls it on the main thread as the app goes to the background.
func encodeKeptMobileState(sh *mobile.Shell) []byte {
	if sh == nil {
		return nil
	}
	data, err := json.Marshal(mobileKeepState{
		ActiveTab:       sh.ActiveTab,
		ActiveThreadID:  sh.ActiveThreadID,
		ComposingNew:    sh.ComposingNew,
		LastThreadID:    sh.LastThreadID,
		DraftText:       sh.DraftText,
		DraftProviderID: sh.DraftProviderID,
		DraftModelID:    sh.DraftModelID,
		DraftEffort:     sh.DraftEffort,
		DraftPermission: sh.DraftPermission,
		DraftHostID:     sh.DraftHostID,
		DraftProjectID:  sh.DraftProjectID,
	})
	if err != nil {
		return nil
	}
	return data
}

// decodeKeptMobileState reads what encodeKeptMobileState gave, or nil.
func decodeKeptMobileState(data []byte) *mobileKeepState {
	if len(data) == 0 {
		return nil
	}
	var saved mobileKeepState
	if json.Unmarshal(data, &saved) != nil {
		return nil
	}
	return &saved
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
