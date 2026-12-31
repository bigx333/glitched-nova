package main

import (
	"cmp"
	"encoding/json"
	"slices"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// mobileKeepState holds only non-secret navigation and composer draft fields
// persisted across mobile OS background suspension via mygo.App.OnSaveState.
// Sensitive form fields (HubToken, HubPairingCode, EnvDrafts) and runtime UI
// handles/maps are intentionally excluded.
type mobileKeepState struct {
	ActiveTab       int
	ActivePage      mobile.PageRef
	ActiveThreadID  string
	ComposingNew    bool
	LastThreadID    string
	IssuesBoard     bool
	DraftText       string
	DraftChat       string
	Drafts          map[string]string
	DraftFiles      []mobile.DraftFile
	DraftSettingsOf *string // nil when an older app saved it
	DraftProviderID string
	DraftModelID    string
	DraftEffort     protocol.ReasoningEffort
	DraftPermission protocol.PermissionMode
	DraftHostID     string
	DraftProjectID  string
	DraftWork       mobile.WorkPick
	LeftIn          *mobile.ChatPlace
	// Unsent has the messages, by thread, that an older app saved here; see keepUnsent.
	Unsent map[string][]state.UnsentMessage `json:",omitempty"`
}

// encodeKeptMobileState returns what sh holds now, for OnSaveState, which
// calls it on the main thread as the app goes to the background.
func encodeKeptMobileState(sh *mobile.Shell, st *state.AppState) []byte {
	if sh == nil || st == nil {
		return nil
	}
	data, err := json.Marshal(mobileKeepState{
		ActiveTab:       sh.ActiveTab,
		ActivePage:      sh.Page,
		ActiveThreadID:  sh.ActiveThreadID,
		ComposingNew:    sh.ComposingNew,
		LastThreadID:    sh.LastThreadID,
		IssuesBoard:     sh.IssuesBoard(),
		DraftText:       sh.DraftText,
		DraftChat:       sh.DraftChat,
		Drafts:          sh.Drafts,
		DraftFiles:      sh.DraftFiles(),
		DraftSettingsOf: &sh.DraftSettingsOf,
		DraftProviderID: sh.DraftProviderID,
		DraftModelID:    sh.DraftModelID,
		DraftEffort:     sh.DraftEffort,
		DraftPermission: sh.DraftPermission,
		DraftHostID:     sh.DraftHostID,
		DraftProjectID:  sh.DraftProjectID,
		DraftWork:       sh.DraftWork,
		LeftIn:          sh.LeftIn,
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

func applyKeptMobileState(sh *mobile.Shell, st *state.AppState, saved *mobileKeepState) {
	if sh == nil || saved == nil {
		return
	}
	if saved.ActiveTab >= mobile.TabInbox && saved.ActiveTab <= mobile.TabMore {
		sh.ActiveTab = saved.ActiveTab
	}
	sh.Page = saved.ActivePage
	sh.ActiveThreadID = saved.ActiveThreadID
	sh.ComposingNew = saved.ComposingNew
	sh.LastThreadID = saved.LastThreadID
	sh.DraftText, sh.DraftChat, sh.Drafts = saved.DraftText, saved.DraftChat, saved.Drafts
	sh.RestoreDraftFiles(saved.DraftFiles)
	if saved.DraftSettingsOf != nil {
		sh.DraftSettingsOf = *saved.DraftSettingsOf
	} else if !saved.ComposingNew {
		sh.DraftSettingsOf = cmp.Or(saved.ActiveThreadID, saved.LastThreadID)
	}
	sh.DraftProviderID = saved.DraftProviderID
	sh.DraftModelID = saved.DraftModelID
	sh.DraftEffort = saved.DraftEffort
	sh.DraftPermission = saved.DraftPermission
	sh.DraftHostID = saved.DraftHostID
	sh.DraftProjectID = saved.DraftProjectID
	sh.DraftWork = saved.DraftWork
	sh.LeftIn = saved.LeftIn
	for threadID, msgs := range saved.Unsent {
		for _, m := range msgs {
			if !slices.ContainsFunc(st.UnsentMessages[threadID], func(kept state.UnsentMessage) bool { return kept.CommandID == m.CommandID }) {
				st.SaveUnsentMessage(threadID, m)
			}
		}
	}
	sh.ShowIssuesBoard(saved.IssuesBoard)
	sh.Sync()
}
