package pages_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type recordedCall struct {
	Method           string
	Params           any
	TimeoutRemaining time.Duration
}

type recordingBackend struct {
	sandboxAccount protocol.SandboxAccount
	state.BaseBackend
	mu             sync.Mutex
	calls          []recordedCall
	createThreads  []protocol.ThreadCreateParams
	updateThreads  []protocol.ThreadUpdateParams
	updateSettings []protocol.AppPreferences

	worktreeFolders   []string
	worktreeFolderErr error

	listPulls      []protocol.PRListParams
	pullsResult    []protocol.PullRequest
	pullsOf        map[string][]protocol.PullRequest // by project, before pullsResult
	pullsErrOf     map[string]error
	failing        map[string]error // by method
	createProjects []protocol.ProjectCreateParams
	skillSearches  []protocol.SkillSearchParams
	skillInstalls  []protocol.SkillInstallParams
	skillChecks    []protocol.SkillCheckUpdatesParams
	skillUpdates   []protocol.SkillUpdateParams
	cliChecks      []protocol.ProviderCheckUpdatesParams

	// Customizable responses
	prDiffFiles       []protocol.PullDiffFile
	prChecks          []protocol.PullCheck
	prComments        []protocol.PullComment
	driveEntries      map[string][]protocol.DriveEntry
	driveContents     map[string]map[string]string
	driveVersions     map[string][]protocol.DriveVersion
	automationRuns    map[string][]protocol.AutomationRun
	issueComments     map[string][]protocol.IssueComment
	worktrees         []protocol.Worktree
	envVars           map[string][]protocol.EnvVar
	importCandidates  []protocol.ImportCandidate
	listThreads       []protocol.Thread
	usageSummary      *protocol.UsageSummary
	mcpProbeResponses map[string]protocol.MCPServer
	skills            []protocol.Skill
	skillRegistry     []protocol.SkillRegistryItem
	skillUpdateInfos  []protocol.SkillUpdateInfo
	cliUpdates        []protocol.CLIUpdateStatus
	tailscaleNoPair   bool
	boatOAuthStartRes *protocol.SandboxOAuthStatusResult
	daemonInfo        protocol.DaemonInfo
	riftInstall       protocol.WorktreeInstallRiftResult
	riftInstallErr    error
	onRiftCall        func(method string)
	updateSettingsErr error
	nextSeq           int
}

func newRecordingBackend() *recordingBackend {
	return &recordingBackend{
		driveEntries:      make(map[string][]protocol.DriveEntry),
		driveContents:     make(map[string]map[string]string),
		driveVersions:     make(map[string][]protocol.DriveVersion),
		automationRuns:    make(map[string][]protocol.AutomationRun),
		issueComments:     make(map[string][]protocol.IssueComment),
		envVars:           make(map[string][]protocol.EnvVar),
		mcpProbeResponses: make(map[string]protocol.MCPServer),
	}
}

func (b *recordingBackend) nextID(prefix string) string {
	b.nextSeq++
	return fmt.Sprintf("%s-daemon-%d", prefix, b.nextSeq)
}

func (b *recordingBackend) hasCall(method string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		if c.Method == method {
			return true
		}
	}
	return false
}

func (b *recordingBackend) callsFor(method string) []recordedCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []recordedCall
	for _, c := range b.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func decodeInto(src any, dst any) error {
	if dst == nil || src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func (b *recordingBackend) Call(ctx context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var remaining time.Duration
	if dl, ok := ctx.Deadline(); ok {
		remaining = time.Until(dl)
	}
	b.calls = append(b.calls, recordedCall{Method: method, Params: params, TimeoutRemaining: remaining})
	now := time.Now()

	switch method {
	case protocol.MethodSandboxAccount:
		return decodeInto(b.sandboxAccount, result)
	case protocol.MethodPRGet:
		p, _ := params.(protocol.PRGetParams)
		return decodeInto(protocol.PullRequest{
			ID:           fmt.Sprintf("%s#%d", p.RepoFull, p.Number),
			RepoFullName: p.RepoFull,
			Number:       p.Number,
			Title:        "feat: native full-parity pages",
			State:        protocol.PullStateOpen,
			HeadBranch:   "feat/pages",
			BaseBranch:   "main",
			HeadSHA:      "abc",
			URL:          fmt.Sprintf("https://github.com/org/nova/pull/%d", p.Number),
			UpdatedAt:    now,
		}, result)
	case protocol.MethodPRChecks:
		return decodeInto(protocol.PRChecksResult{Checks: b.prChecks}, result)
	case protocol.MethodPRComments:
		return decodeInto(protocol.PRCommentsResult{Comments: b.prComments}, result)
	case protocol.MethodPRDiff:
		return decodeInto(protocol.PRDiffResult{Files: b.prDiffFiles}, result)
	case protocol.MethodPRPushCreate:
		p, _ := params.(protocol.PRCreateParams)
		return decodeInto(protocol.PullRequest{
			ID:           "org/nova#99",
			RepoFullName: "org/nova",
			Number:       99,
			Title:        p.Title,
			Body:         p.Body,
			HeadBranch:   p.HeadBranch,
			BaseBranch:   p.BaseBranch,
			Draft:        p.Draft,
			State:        protocol.PullStateOpen,
			CreatedAt:    now,
			UpdatedAt:    now,
		}, result)
	case protocol.MethodPRComment:
		p, _ := params.(protocol.PRCommentParams)
		return decodeInto(protocol.PullComment{
			ID:        b.nextID("prc"),
			Author:    "nelson",
			Body:      p.Body,
			Path:      p.Path,
			CreatedAt: now,
			UpdatedAt: now,
		}, result)
	case protocol.MethodPRReview:
		p, _ := params.(protocol.PRReviewParams)
		return decodeInto(protocol.PullReview{
			ID:          b.nextID("prrev"),
			State:       p.Event,
			Body:        p.Body,
			SubmittedAt: now,
		}, result)
	case protocol.MethodPRMergeSeen, protocol.MethodPRMarkViewed:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodPRAction:
		p, _ := params.(protocol.PRActionParams)
		stVal := protocol.PullStateOpen
		draft := false
		switch p.Action {
		case "close":
			stVal = protocol.PullStateClosed
		case "draft":
			stVal = protocol.PullStateDraft
			draft = true
		case "ready", "reopen":
			stVal = protocol.PullStateOpen
		}
		return decodeInto(protocol.PullRequest{
			ID:           fmt.Sprintf("org/nova#%d", p.Number),
			RepoFullName: "org/nova",
			Number:       p.Number,
			Title:        "feat: native full-parity pages",
			State:        stVal,
			Draft:        draft,
			HeadBranch:   "feat/pages",
			BaseBranch:   "main",
			HeadSHA:      "abc",
			URL:          fmt.Sprintf("https://github.com/org/nova/pull/%d", p.Number),
			UpdatedAt:    now,
		}, result)

	case protocol.MethodDriveVolumeCreate:
		p, _ := params.(protocol.DriveVolumeCreateParams)
		vol := protocol.DriveVolume{
			ID:             b.nextID("vol"),
			Scope:          p.Scope,
			Name:           p.Name,
			CurrentVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		return decodeInto(vol, result)
	case protocol.MethodDriveTree:
		p, _ := params.(protocol.DriveTreeParams)
		return decodeInto(protocol.DriveTreeResult{Entries: b.driveEntries[p.VolumeID]}, result)
	case protocol.MethodDriveVersions:
		p, _ := params.(protocol.IDParams)
		return decodeInto(protocol.DriveVersionsResult{Versions: b.driveVersions[p.ID]}, result)
	case protocol.MethodDriveRead:
		p, _ := params.(protocol.DriveReadParams)
		body := ""
		if b.driveContents[p.VolumeID] != nil {
			body = b.driveContents[p.VolumeID][p.Path]
		}
		return decodeInto(protocol.FileContent{
			Path:    p.Path,
			Kind:    "text",
			Content: body,
			Size:    int64(len(body)),
		}, result)
	case protocol.MethodDriveWrite:
		p, _ := params.(protocol.DriveWriteParams)
		if b.driveContents[p.VolumeID] == nil {
			b.driveContents[p.VolumeID] = make(map[string]string)
		}
		b.driveContents[p.VolumeID][p.Path] = p.Content
		entry := protocol.DriveEntry{
			VolumeID:  p.VolumeID,
			Path:      p.Path,
			Size:      int64(len(p.Content)),
			UpdatedAt: now,
		}
		entries := b.driveEntries[p.VolumeID]
		if idx := slices.IndexFunc(entries, func(e protocol.DriveEntry) bool { return e.Path == p.Path }); idx >= 0 {
			entries[idx] = entry
		} else {
			entries = append(entries, entry)
		}
		b.driveEntries[p.VolumeID] = entries
		nextV := len(b.driveVersions[p.VolumeID]) + 1
		b.driveVersions[p.VolumeID] = append([]protocol.DriveVersion{{
			ID:        b.nextID("dv"),
			VolumeID:  p.VolumeID,
			Version:   nextV,
			Message:   p.Message,
			FileCount: len(entries),
			CreatedAt: now,
		}}, b.driveVersions[p.VolumeID]...)
		return decodeInto(entry, result)
	case protocol.MethodDriveDelete:
		p, _ := params.(protocol.DriveDeleteParams)
		if b.driveContents[p.VolumeID] != nil {
			delete(b.driveContents[p.VolumeID], p.Path)
		}
		b.driveEntries[p.VolumeID] = slices.DeleteFunc(b.driveEntries[p.VolumeID], func(e protocol.DriveEntry) bool { return e.Path == p.Path })
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodDriveRestore:
		p, _ := params.(protocol.DriveRestoreParams)
		return decodeInto(protocol.DriveVolume{
			ID:             p.VolumeID,
			Scope:          protocol.DriveScopeUser,
			Name:           "Personal Drive",
			CurrentVersion: p.Version + 1,
			UpdatedAt:      now,
		}, result)

	case protocol.MethodAutomationRuns:
		p, _ := params.(protocol.AutomationRunsParams)
		return decodeInto(protocol.AutomationRunsResult{Runs: b.automationRuns[p.AutomationID]}, result)
	case protocol.MethodAutomationTrigger:
		p, _ := params.(protocol.IDParams)
		run := protocol.AutomationRun{
			ID:           b.nextID("arun"),
			AutomationID: p.ID,
			ThreadID:     b.nextID("th-auto"),
			Trigger:      "manual",
			Status:       protocol.AutomationRunRunning,
			StartedAt:    now,
		}
		b.automationRuns[p.ID] = append([]protocol.AutomationRun{run}, b.automationRuns[p.ID]...)
		return decodeInto(run, result)
	case protocol.MethodAutomationCancelRun:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodAutomationCreate:
		p, _ := params.(protocol.AutomationCreateParams)
		return decodeInto(protocol.Automation{
			ID:             b.nextID("auto"),
			Name:           p.Name,
			Description:    p.Description,
			ProjectID:      p.ProjectID,
			Prompt:         p.Prompt,
			CronExpr:       p.CronExpr,
			Enabled:        p.Enabled,
			ProviderID:     p.ProviderID,
			ModelID:        p.ModelID,
			PermissionMode: p.PermissionMode,
			CreatedAt:      now,
			UpdatedAt:      now,
		}, result)

	case protocol.MethodIssueComments:
		p, _ := params.(protocol.IDParams)
		return decodeInto(protocol.IssueCommentsResult{Comments: b.issueComments[p.ID]}, result)
	case protocol.MethodIssueAddComment:
		p, _ := params.(protocol.IssueAddCommentParams)
		cm := protocol.IssueComment{
			ID:        b.nextID("icm"),
			IssueID:   p.IssueID,
			Author:    p.Author,
			Body:      p.Body,
			CreatedAt: now,
			UpdatedAt: now,
		}
		b.issueComments[p.IssueID] = append(b.issueComments[p.IssueID], cm)
		return decodeInto(cm, result)
	case protocol.MethodIssueCreate:
		p, _ := params.(protocol.IssueCreateParams)
		return decodeInto(protocol.Issue{
			ID:          b.nextID("iss"),
			Code:        "CAP-42",
			Number:      42,
			ProjectID:   p.ProjectID,
			Title:       p.Title,
			Description: p.Description,
			StateID:     p.StateID,
			Priority:    p.Priority,
			Assignee:    p.Assignee,
			CreatedAt:   now,
			UpdatedAt:   now,
		}, result)
	case protocol.MethodIssueRelationAdd:
		p, _ := params.(protocol.IssueRelationAddParams)
		return decodeInto(protocol.IssueRelation{
			ID:            b.nextID("rel"),
			IssueID:       p.IssueID,
			TargetIssueID: p.TargetIssueID,
			Kind:          p.Kind,
			CreatedAt:     now,
		}, result)
	case protocol.MethodIssueRelationDelete, protocol.MethodIssueMove, protocol.MethodIssueUpdate, protocol.MethodIssueDelete:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodIssueStateUpsert:
		p, _ := params.(protocol.IssueState)
		if p.ID == "" {
			p.ID = b.nextID("ist")
		}
		return decodeInto(p, result)
	case protocol.MethodIssueStateDelete, protocol.MethodIssueStateReorder:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodCaptainCreate:
		p, _ := params.(protocol.CaptainCreateParams)
		m := p.Meta
		title := p.Title
		if title == "" {
			if p.ProjectID != "" {
				title = "glitched-nova Captain"
			} else {
				title = "Captain"
			}
		}
		return decodeInto(protocol.Thread{
			ID:             b.nextID("cap"),
			Kind:           protocol.ThreadKindCaptain,
			HostID:         p.HostID,
			ProjectID:      p.ProjectID,
			WorktreeMode:   p.WorktreeMode,
			Branch:         p.Branch,
			ProviderID:     p.ProviderID,
			ModelID:        p.ModelID,
			Effort:         p.Effort,
			Speed:          p.Speed,
			PermissionMode: p.PermissionMode,
			Title:          title,
			Status:         protocol.ThreadStatusIdle,
			CaptainMeta:    &m,
			CreatedAt:      now,
			UpdatedAt:      now,
		}, result)
	case protocol.MethodCaptainCrewAdd, protocol.MethodCaptainCrewRemove, protocol.MethodCaptainCrewMove:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodMCPUpsert:
		p, _ := params.(protocol.MCPServer)
		if p.ID == "" {
			p.ID = b.nextID("mcp")
		}
		return decodeInto(p, result)
	case protocol.MethodMCPProbe:
		p, _ := params.(protocol.IDParams)
		if resp, ok := b.mcpProbeResponses[p.ID]; ok {
			return decodeInto(resp, result)
		}
		return decodeInto(protocol.MCPServer{
			ID:     p.ID,
			Status: "ready",
			Tools:  []protocol.MCPTool{{Name: "ping", Enabled: true}},
		}, result)
	case protocol.MethodMCPDelete:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodProjectEnvList:
		p, _ := params.(protocol.ProjectEnvListParams)
		return decodeInto(protocol.ProjectEnvListResult{Vars: b.envVars[p.ScopeID]}, result)
	case protocol.MethodProjectEnvSet:
		p, _ := params.(protocol.ProjectEnvSetParams)
		ev := protocol.EnvVar{ID: b.nextID("env"), Scope: p.Scope, ScopeID: p.ScopeID, Key: p.Key, Value: p.Value, Secret: p.Secret}
		b.envVars[p.ScopeID] = append(b.envVars[p.ScopeID], ev)
		return decodeInto(ev, result)
	case protocol.MethodProjectEnvDelete:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodWorktreeList:
		return decodeInto(protocol.WorktreeListResult{Worktrees: b.worktrees}, result)
	case protocol.MethodWorktreeArchive:
		p, _ := params.(protocol.IDParams)
		for i := range b.worktrees {
			if b.worktrees[i].ID == p.ID {
				b.worktrees[i].ArchivedAt = &now
				return decodeInto(b.worktrees[i], result)
			}
		}
		return decodeInto(protocol.Worktree{ID: p.ID, ArchivedAt: &now}, result)
	case protocol.MethodWorktreeRestore:
		p, _ := params.(protocol.IDParams)
		for i := range b.worktrees {
			if b.worktrees[i].ID == p.ID {
				b.worktrees[i].ArchivedAt = nil
				return decodeInto(b.worktrees[i], result)
			}
		}
		return decodeInto(protocol.Worktree{ID: p.ID}, result)
	case protocol.MethodWorktreeDelete:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodWorktreeInstallRift:
		if b.onRiftCall != nil {
			b.onRiftCall(method)
		}
		if b.riftInstallErr != nil {
			return b.riftInstallErr
		}
		return decodeInto(b.riftInstall, result)
	case protocol.MethodDaemonInfo:
		if b.onRiftCall != nil {
			b.onRiftCall(method)
		}
		return decodeInto(b.daemonInfo, result)
	case protocol.MethodSettingsUpdate:
		if b.updateSettingsErr != nil {
			return b.updateSettingsErr
		}
		p, _ := params.(protocol.SettingsUpdateParams)
		var patched protocol.AppPreferences
		if len(p.Patch) > 0 {
			_ = json.Unmarshal(p.Patch, &patched)
		}
		return decodeInto(patched, result)

	case protocol.MethodSkillToggle:
		p, _ := params.(protocol.SkillToggleParams)
		return decodeInto(protocol.Skill{ID: p.ID, Enabled: p.Enabled}, result)
	case protocol.MethodSkillSave:
		p, _ := params.(protocol.SkillSaveParams)
		return decodeInto(protocol.Skill{
			ID:          p.ID,
			Name:        p.Name,
			Description: p.Description,
			Scope:       p.Scope,
			ProjectID:   p.ProjectID,
			Globs:       p.Globs,
			AlwaysApply: p.AlwaysApply,
			Content:     p.Content,
			Enabled:     true,
		}, result)

	case protocol.MethodImportScan:
		return decodeInto(protocol.ImportScanResult{Candidates: b.importCandidates}, result)
	case protocol.MethodImportRun:
		p, _ := params.(protocol.ImportRunParams)
		return decodeInto(protocol.ImportResult{
			ImportedCount: len(p.CandidateIDs),
			SkippedCount:  0,
			ThreadIDs:     []string{b.nextID("th-imp")},
		}, result)

	case protocol.MethodFolderUnassign, protocol.MethodFolderAssign:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodHostDiscoverTailscale:
		p, _ := params.(protocol.HostDiscoverTailscaleParams)
		if b.tailscaleNoPair {
			return decodeInto(protocol.HostDiscoverTailscaleResult{
				SelfDNSName:       "macbook.tailnet.ts.net",
				Peers:             []protocol.TailscalePeer{},
				TotalOnlinePeers:  3,
				NovaPeersCount:    1,
				PairingPeersCount: 0,
			}, result)
		}
		exp := now.Add(8 * time.Minute)
		pairingPeer := protocol.TailscalePeer{
			ID:               "ts-peer-1",
			HostName:         "linux-box",
			DNSName:          "linux-box.tailnet.ts.net",
			TailscaleIPs:     []string{"100.64.0.12"},
			OS:               "linux",
			Online:           true,
			NovaDetected:     true,
			NovaHostID:       "host-linux-box",
			HTTPURL:          "http://linux-box.tailnet.ts.net:28480",
			WSURL:            "ws://linux-box.tailnet.ts.net:28480/ws",
			Version:          "0.3.0",
			PairingMode:      true,
			PairingExpiresAt: &exp,
		}
		plainPeer := protocol.TailscalePeer{
			ID:           "ts-peer-2",
			HostName:     "media-nas",
			DNSName:      "media-nas.tailnet.ts.net",
			TailscaleIPs: []string{"100.64.0.20"},
			OS:           "linux",
			Online:       true,
			NovaDetected: false,
			PairingMode:  false,
		}
		peers := []protocol.TailscalePeer{pairingPeer}
		if !p.PairingOnly {
			peers = append(peers, plainPeer)
		}
		return decodeInto(protocol.HostDiscoverTailscaleResult{
			SelfDNSName:       "macbook.tailnet.ts.net",
			Peers:             peers,
			TotalOnlinePeers:  2,
			NovaPeersCount:    1,
			PairingPeersCount: 1,
		}, result)
	case protocol.MethodHostAdd:
		p, _ := params.(protocol.HostAddParams)
		return decodeInto(protocol.Host{
			ID:        b.nextID("host"),
			Name:      p.Name,
			Kind:      protocol.HostKindMachine,
			Transport: p.Transport,
			Address:   p.Address,
			SSH:       p.SSH,
			Platform:  "linux",
			Arch:      "amd64",
			Status:    protocol.HostStatusOnline,
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		}, result)
	case protocol.MethodHostTest:
		p, _ := params.(protocol.HostTestParams)
		return decodeInto(protocol.HostTestResult{
			OK:        true,
			HostID:    p.ID,
			Platform:  "linux",
			Arch:      "amd64",
			LatencyMs: 14,
		}, result)
	case protocol.MethodHostConnect:
		p, _ := params.(protocol.IDParams)
		return decodeInto(protocol.Host{ID: p.ID, Name: "linux-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true}, result)
	case protocol.MethodHostDisconnect:
		p, _ := params.(protocol.IDParams)
		return decodeInto(protocol.Host{ID: p.ID, Name: "linux-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOffline, Enabled: true}, result)
	case protocol.MethodHostRemove:
		return decodeInto(protocol.OKResult{OK: true}, result)

	case protocol.MethodSandboxSetCredentials:
		p, _ := params.(protocol.SandboxSetCredentialsParams)
		if p.ProviderID == protocol.SandboxProviderBoat {
			return decodeInto(protocol.SandboxCredentialStatus{
				Configured: false,
				Source:     "none",
				BaseURL:    p.BaseURL,
			}, result)
		}
		valid := true
		return decodeInto(protocol.SandboxCredentialStatus{
			Configured: true,
			Source:     "keychain",
			MaskedHint: string(p.ProviderID) + "_••••9999",
			BaseURL:    p.BaseURL,
			Valid:      &valid,
		}, result)
	case protocol.MethodSandboxTestCredentials:
		p, _ := params.(protocol.SandboxTestCredentialsParams)
		valid := true
		if p.ProviderID == protocol.SandboxProviderBoat {
			return decodeInto(protocol.SandboxCredentialStatus{
				Configured:   true,
				Source:       "oauth",
				AuthMethod:   "oauth",
				AccountLogin: "boat-user",
				AccountEmail: "user@boat.dev",
				MaskedHint:   "boat-user (user@boat.dev)",
				Valid:        &valid,
			}, result)
		}
		return decodeInto(protocol.SandboxCredentialStatus{
			Configured: true,
			Source:     "keychain",
			MaskedHint: string(p.ProviderID) + "_••••9999",
			Valid:      &valid,
		}, result)
	case protocol.MethodSandboxDeleteCredentials:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodSandboxCreate:
		p, _ := params.(protocol.SandboxCreateParams)
		id := b.nextID("sb")
		hid := "host-" + id
		name := p.Name
		if name == "" {
			name = "boat-dev"
		}
		return decodeInto(protocol.SandboxCreateResult{
			Sandbox: protocol.SandboxInstance{
				ID:         id,
				ProviderID: p.ProviderID,
				HostID:     hid,
				Name:       name,
				State:      "running",
				Size:       p.Size,
				Platform:   "linux",
				Arch:       "amd64",
				CreatedAt:  now,
				UpdatedAt:  now,
			},
			Host: &protocol.Host{
				ID:        hid,
				Name:      name,
				Kind:      protocol.HostKindSandbox,
				Transport: protocol.HostTransportSandbox,
				Status:    protocol.HostStatusOnline,
				Sandbox:   &protocol.HostSandboxMeta{ProviderID: p.ProviderID, SandboxID: id, Size: p.Size},
				Enabled:   true,
			},
		}, result)
	case protocol.MethodSandboxStart:
		p, _ := params.(protocol.SandboxActionParams)
		return decodeInto(protocol.SandboxInstance{
			ID:         p.SandboxID,
			ProviderID: p.ProviderID,
			HostID:     p.HostID,
			Name:       "boat-api",
			State:      "running",
			Size:       "default",
		}, result)
	case protocol.MethodSandboxStop, protocol.MethodSandboxDelete:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodSandboxDeletePreview:
		p := params.(protocol.SandboxActionParams)
		return decodeInto(protocol.SandboxDeletePreview{SandboxID: p.SandboxID, Name: "boat-api", Copy: protocol.SandboxCopyAsleep, KeptThreads: 2}, result)
	case protocol.MethodHostForgetDeleted:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodSandboxFork:
		p, _ := params.(protocol.SandboxForkParams)
		fid := b.nextID("sb-fork")
		return decodeInto(protocol.SandboxCreateResult{
			Sandbox: protocol.SandboxInstance{
				ID:         fid,
				ProviderID: p.ProviderID,
				HostID:     "host-" + fid,
				Name:       p.Name,
				State:      "running",
				Size:       "default",
			},
		}, result)
	case protocol.MethodProjectClone:
		p, _ := params.(protocol.ProjectCloneParams)
		target := p.TargetDir
		if target == "" {
			target = "/srv/repos/cloned-app"
		}
		return decodeInto(protocol.ProjectCloneResult{
			Path: target,
			Checkout: protocol.CheckoutInfo{
				Path:   target,
				Branch: "main",
			},
		}, result)
	case protocol.MethodSandboxOAuthStatus: // a hub that was given a client has one
		configured := slices.ContainsFunc(b.calls, func(c recordedCall) bool {
			p, _ := c.Params.(protocol.SandboxSetCredentialsParams)
			return p.Extra["oauth_client_id"] != ""
		})
		return decodeInto(protocol.SandboxOAuthStatusResult{ProviderID: protocol.SandboxProviderBoat, ClientConfigured: configured}, result)
	case protocol.MethodSandboxOAuthStart:
		if b.boatOAuthStartRes != nil {
			return decodeInto(b.boatOAuthStartRes, result)
		}
		return decodeInto(protocol.SandboxOAuthStatusResult{
			ProviderID: protocol.SandboxProviderBoat,
			Pending:    true,
		}, result)
	case protocol.MethodSandboxOAuthDisconnect:
		return decodeInto(protocol.OKResult{OK: true}, result)
	case protocol.MethodSandboxSnapshotCreate:
		p, _ := params.(protocol.SandboxSnapshotCreateParams)
		return decodeInto(protocol.SandboxSnapshot{
			ID:         b.nextID("snap"),
			ProviderID: p.ProviderID,
			SandboxID:  p.SandboxID,
			Name:       p.Name,
			Status:     "ready",
			CreatedAt:  now,
		}, result)
	}
	return nil
}

func (b *recordingBackend) CreateThread(_ context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.createThreads = append(b.createThreads, p)
	now := time.Now()
	return protocol.Thread{
		ID:        b.nextID("th"),
		Kind:      p.Kind,
		ProjectID: p.ProjectID,
		CaptainID: p.CaptainID,
		Title:     p.Title,
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

func (b *recordingBackend) GetThread(_ context.Context, id string) (protocol.Thread, error) {
	now := time.Now()
	return protocol.Thread{
		ID:        id,
		Kind:      protocol.ThreadKindAutomation,
		Title:     "Daemon automation thread " + id,
		Status:    protocol.ThreadStatusWorking,
		CreatedAt: now,
		UpdatedAt: now,
	}, nil
}

func (b *recordingBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updateThreads = append(b.updateThreads, p)
	return protocol.Thread{ID: p.ID}, nil
}

func (b *recordingBackend) ListPulls(_ context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listPulls = append(b.listPulls, p)
	if err := b.pullsErrOf[p.ProjectID]; err != nil {
		return protocol.PRListResult{}, err
	}
	if pulls, ok := b.pullsOf[p.ProjectID]; ok {
		return protocol.PRListResult{Pulls: slices.Clone(pulls)}, nil
	}
	return protocol.PRListResult{Pulls: append([]protocol.PullRequest(nil), b.pullsResult...)}, nil
}

func (b *recordingBackend) ListSkills(_ context.Context, _ protocol.SkillListParams) (protocol.SkillListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]protocol.Skill, len(b.skills))
	copy(out, b.skills)
	return protocol.SkillListResult{Skills: out}, nil
}

func (b *recordingBackend) SkillSearch(_ context.Context, p protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.skillSearches = append(b.skillSearches, p)
	out := make([]protocol.SkillRegistryItem, len(b.skillRegistry))
	copy(out, b.skillRegistry)
	return &protocol.SkillSearchResult{Query: p.Query, Skills: out}, nil
}

func (b *recordingBackend) SkillInstall(_ context.Context, p protocol.SkillInstallParams) (*protocol.SkillInstallResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.skillInstalls = append(b.skillInstalls, p)
	name := p.SkillID
	if name == "" {
		name = p.Source
	}
	if name == "" {
		name = "direct-skill"
	}
	sk := protocol.Skill{
		ID:          b.nextID("sk"),
		Name:        name,
		Description: "Installed from skills.sh",
		Scope:       p.Scope,
		ProjectID:   p.ProjectID,
		Enabled:     true,
		Content:     "# " + name,
	}
	b.skills = append(b.skills, sk)
	return &protocol.SkillInstallResult{Skill: sk, Path: "/tmp/skills/" + name}, nil
}

func (b *recordingBackend) SkillCheckUpdates(_ context.Context, p protocol.SkillCheckUpdatesParams) (*protocol.SkillCheckUpdatesResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.skillChecks = append(b.skillChecks, p)
	out := make([]protocol.SkillUpdateInfo, len(b.skillUpdateInfos))
	copy(out, b.skillUpdateInfos)
	return &protocol.SkillCheckUpdatesResult{Updates: out, CheckedAt: time.Now()}, nil
}

func (b *recordingBackend) SkillUpdate(_ context.Context, p protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.skillUpdates = append(b.skillUpdates, p)
	return &protocol.SkillUpdateResult{Updated: slices.Clone(p.Names)}, nil
}

func (b *recordingBackend) CheckCLIUpdates(_ context.Context, p protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cliChecks = append(b.cliChecks, p)
	out := make([]protocol.CLIUpdateStatus, len(b.cliUpdates))
	copy(out, b.cliUpdates)
	return &protocol.ProviderCheckUpdatesResult{Updates: out}, nil
}

func (b *recordingBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.createProjects = append(b.createProjects, p)
	now := time.Now()
	return protocol.Project{
		ID:            b.nextID("proj"),
		Name:          p.Name,
		RootPath:      p.RootPath,
		DefaultBranch: "main",
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}

func (b *recordingBackend) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updateSettings = append(b.updateSettings, prefs)
	if b.updateSettingsErr != nil {
		return protocol.AppPreferences{}, b.updateSettingsErr
	}
	return prefs, nil
}

func (b *recordingBackend) SetWorktreeFolder(_ context.Context, folder string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.worktreeFolders = append(b.worktreeFolders, folder)
	return b.worktreeFolderErr
}

func (b *recordingBackend) GetUsageSummary(_ context.Context, _ protocol.UsageSummaryParams) (protocol.UsageSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.usageSummary != nil {
		return *b.usageSummary, nil
	}
	return protocol.UsageSummary{}, nil
}

func (b *recordingBackend) ListThreads(_ context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return protocol.ThreadListResult{Threads: slices.DeleteFunc(slices.Clone(b.listThreads), func(t protocol.Thread) bool {
		return t.Archived && !p.IncludeArchived
	})}, nil
}

func seedPagesTestStateWithBackend(bk *recordingBackend) *state.AppState {
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	now := time.Now()

	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova", DefaultBranch: "main"},
		{ID: "proj-2", Name: "docs-site", RootPath: "/Users/dev/docs-site", DefaultBranch: "main"},
	}
	st.Folders = []protocol.Folder{
		{ID: "fld-1", Name: "Core UI"},
		{ID: "fld-2", Name: "Daemon"},
	}
	st.Tags = []protocol.Tag{
		{ID: "tag-1", Name: "ui"},
		{ID: "tag-2", Name: "bug"},
	}
	st.Providers = []protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code CLI", BinaryPath: "/usr/local/bin/claude", Version: "1.4.0", Available: true, Authenticated: true, AccountLabel: "local@dev", DefaultModel: "claude-sonnet-4-5"},
		{ID: "codex", Name: "Codex CLI", BinaryPath: "/usr/local/bin/codex", Version: "0.42.0", Available: true, Authenticated: true, DefaultModel: "gpt-5-codex"},
	}
	st.Models = []protocol.ModelInfo{
		{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true, Favorite: true},
		{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
	}
	st.Threads = []protocol.Thread{
		{ID: "th-1", Code: "CAP-1", ProjectID: "proj-1", FolderID: "fld-1", Title: "Native shell foundation", Status: protocol.ThreadStatusWorking, ProviderID: "claude", ModelID: "claude-sonnet-4-5", Pinned: true, Tags: []string{"tag-1"}, Branch: "feat/shell", DiffStat: &protocol.DiffStat{Additions: 42, Deletions: 5}, UpdatedAt: now},
		{ID: "th-2", Code: "CAP-2", ProjectID: "proj-1", CaptainID: "cap-1", Title: "Approve database migration", Status: protocol.ThreadStatusWaiting, ProviderID: "codex", ModelID: "gpt-5-codex", NeedsAttention: true, UnreadCount: 2, UpdatedAt: now},
		{ID: "th-3", Code: "CAP-3", ProjectID: "proj-2", FolderID: "fld-2", Title: "Refactor diff parser", Status: protocol.ThreadStatusIdle, Settled: true, UpdatedAt: now},
		{ID: "th-4", Code: "CAP-4", ProjectID: "proj-1", Title: "Archived cleanup", Status: protocol.ThreadStatusIdle, Archived: true, UpdatedAt: now},
	}
	st.Captains = []protocol.Thread{
		{
			ID:        "cap-1",
			Kind:      protocol.ThreadKindCaptain,
			ProjectID: "proj-1",
			Title:     "Release Captain",
			Status:    protocol.ThreadStatusIdle,
			CaptainMeta: &protocol.CaptainMeta{
				Alias:       "release",
				Description: "Coordinates release QA and changelog sweeps",
				AvatarEmoji: "🧭",
				VolumeID:    "vol-cap-1",
			},
			UpdatedAt: now,
		},
	}
	st.IssueStates = []protocol.IssueState{
		{ID: "todo", Name: "Todo", Category: protocol.IssueCategoryUnstarted, Color: "#3B82F6", Position: 0, IsDefault: true},
		{ID: "in_progress", Name: "In Progress", Category: protocol.IssueCategoryStarted, Color: "#F59E0B", Position: 1},
		{ID: "done", Name: "Done", Category: protocol.IssueCategoryCompleted, Color: "#10B981", Position: 2},
	}
	st.IssueLabels = []protocol.IssueLabel{
		{ID: "lbl-1", Name: "frontend", Color: "#6366F1"},
	}
	st.Issues = []protocol.Issue{
		{
			ID:              "iss-1",
			Code:            "CAP-10",
			Number:          10,
			ProjectID:       "proj-1",
			CaptainID:       "cap-1",
			Title:           "Build Kanban drag and drop",
			Description:     "Support dragging issue cards across columns.\n\n- [x] List view\n- [x] Kanban board",
			StateID:         "in_progress",
			Priority:        protocol.IssuePriorityHigh,
			Assignee:        "nelson",
			LabelIDs:        []string{"lbl-1"},
			LinkedThreadIDs: []string{"th-1"},
			LinkedPRURLs:    []string{"https://github.com/org/nova/pull/7"},
			Relations: []protocol.IssueRelation{
				{ID: "rel-1", IssueID: "iss-1", TargetIssueID: "iss-2", TargetCode: "CAP-11", TargetTitle: "Ship native settings", Kind: protocol.IssueRelationBlocks},
			},
			UpdatedAt: now,
		},
		{
			ID:        "iss-2",
			Code:      "CAP-11",
			Number:    11,
			ProjectID: "proj-1",
			Title:     "Ship native settings",
			StateID:   "todo",
			Priority:  protocol.IssuePriorityMedium,
			UpdatedAt: now,
		},
	}
	st.Pulls = []protocol.PullRequest{
		{
			ID:           "org/nova#7",
			ProjectID:    "proj-1",
			RepoFullName: "org/nova",
			Number:       7,
			Title:        "feat: native full-parity pages",
			Body:         "## Summary\n\nAdds Threads, Issues, Pulls, Automations, Drive, Memory, Captains, Explore, and Settings.",
			State:        protocol.PullStateOpen,
			Author:       "nelson",
			HeadBranch:   "feat/pages",
			BaseBranch:   "main",
			Mergeable:    "MERGEABLE",
			HeadSHA:      "abc",
			URL:          "https://github.com/org/nova/pull/7",
			Labels:       []string{"ui"},
			Reviewers:    []string{"reviewer"},
			Additions:    320,
			Deletions:    18,
			ChangedFiles: 2,
			Checks: []protocol.PullCheck{
				{Name: "go test -race", Status: "completed", Conclusion: "success"},
				{Name: "mygo vet", Status: "completed", Conclusion: "success"},
			},
			UpdatedAt: now,
		},
	}
	st.Automations = []protocol.Automation{
		{
			ID:            "auto-1",
			Name:          "Daily PR Digest",
			Description:   "Morning pull request summary",
			ProjectID:     "proj-1",
			Prompt:        "Summarize open pull requests",
			CronExpr:      "0 9 * * 1-5",
			Enabled:       true,
			ProviderID:    "claude",
			ModelID:       "claude-sonnet-4-5",
			LastRunStatus: string(protocol.AutomationRunSucceeded),
			UpdatedAt:     now,
		},
	}
	st.DriveVolumes = []protocol.DriveVolume{
		{ID: "vol-user-1", Scope: protocol.DriveScopeUser, Name: "Personal Drive", CurrentVersion: 2, FileCount: 1, TotalBytes: 256, CreatedAt: now, UpdatedAt: now},
		{ID: "vol-cap-1", Scope: protocol.DriveScopeCaptain, Name: "Release Captain Drive", CurrentVersion: 1, FileCount: 1, TotalBytes: 128, CreatedAt: now, UpdatedAt: now},
	}
	st.MemoryTopics = []protocol.MemoryTopic{
		{
			ID:             "mem-1",
			Scope:          protocol.MemoryScopeUser,
			File:           "coding-style.md",
			Title:          "Go & MyGo Coding Style",
			Description:    "Never store transient ui.* values in structs",
			Body:           "## Rules\n\n- Always run `go tool mygo vet`.\n- Keep UI updates on main thread.",
			SourceThreadID: "th-1",
			CreatedAt:      now,
			UpdatedAt:      now,
		},
	}
	st.Skills = []protocol.Skill{
		{
			ID:          "sk-1",
			Name:        "mygo-maintenance",
			Description: "Maintain Go applications using github.com/egoist/mygo",
			Scope:       "project",
			SourcePath:  ".agents/skills/mygo-maintenance/SKILL.md",
			Globs:       []string{"**/*.go"},
			AlwaysApply: true,
			Enabled:     true,
			Content:     "# MyGo Maintenance\n\nKeep transient build values out of structs.",
		},
	}
	st.MCPServers = []protocol.MCPServer{
		{
			ID:        "mcp-1",
			Name:      "Filesystem",
			Scope:     "global",
			Transport: protocol.MCPTransportStdio,
			Command:   "npx",
			Args:      []string{"-y", "@modelcontextprotocol/server-filesystem", "."},
			Enabled:   true,
			Status:    "ready",
			Tools: []protocol.MCPTool{
				{Name: "read_file", Enabled: true, ReadOnly: true},
				{Name: "list_directory", Enabled: true, ReadOnly: true},
			},
		},
	}

	if bk != nil {
		bk.prDiffFiles = []protocol.PullDiffFile{
			{
				DiffFile: protocol.DiffFile{
					Path:      "internal/ui/pages/pulls.go",
					Status:    "modified",
					Additions: 12,
					Deletions: 3,
					Patch:     "--- a/internal/ui/pages/pulls.go\n+++ b/internal/ui/pages/pulls.go\n@@ -1,2 +1,3 @@\n package pages\n+// real diff patch\n",
				},
			},
		}
		bk.driveEntries["vol-user-1"] = []protocol.DriveEntry{
			{VolumeID: "vol-user-1", Path: "notes/guide.md", Size: 42, UpdatedAt: now},
		}
		bk.driveContents["vol-user-1"] = map[string]string{
			"notes/guide.md": "# Daemon Guide\n\nLoaded via drive.read.",
		}
		bk.driveVersions["vol-user-1"] = []protocol.DriveVersion{
			{ID: "dv-2", VolumeID: "vol-user-1", Version: 2, Message: "Added guide", FileCount: 1, CreatedAt: now},
			{ID: "dv-1", VolumeID: "vol-user-1", Version: 1, Message: "Initial", FileCount: 0, CreatedAt: now.Add(-time.Hour)},
		}
		bk.automationRuns["auto-1"] = []protocol.AutomationRun{
			{ID: "arun-1", AutomationID: "auto-1", ThreadID: "th-1", Trigger: "schedule", Status: protocol.AutomationRunSucceeded, StartedAt: now.Add(-2 * time.Hour)},
		}
		bk.usageSummary = &protocol.UsageSummary{
			From:             now.AddDate(0, 0, -6),
			To:               now,
			TotalRuns:        42,
			TotalTokens:      1_840_000,
			InputTokens:      1_420_000,
			OutputTokens:     420_000,
			EstimatedCostUSD: 6.48,
			ByDay: []protocol.UsageBucket{
				{Key: "Mon", Label: "Mon", Runs: 4, TotalTokens: 185_000, EstimatedCostUSD: 0.65},
				{Key: "Tue", Label: "Tue", Runs: 7, TotalTokens: 310_000, EstimatedCostUSD: 1.08},
				{Key: "Wed", Label: "Wed", Runs: 5, TotalTokens: 240_000, EstimatedCostUSD: 0.84},
				{Key: "Thu", Label: "Thu", Runs: 9, TotalTokens: 410_000, EstimatedCostUSD: 1.44},
			},
			ByModel: []protocol.UsageBucket{
				{Key: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Runs: 26, TotalTokens: 1_180_000, EstimatedCostUSD: 4.12},
			},
		}
	}

	for _, pr := range st.Projects {
		st.ProjectPullsSync(pr.ID).FetchedAt = now // The pulls above are its list.
	}
	return st
}

func newTestPages() *pages.Pages {
	pg := pages.NewPages()
	pg.CheckPermission = func(p permissionflow.Permission) (permissionflow.Status, error) {
		return permissionflow.Granted, nil
	}
	pg.OpenPermSetting = func(p permissionflow.Permission) error { return nil }
	return pg
}

func assertNonBlankFrame(t *testing.T, label string, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("%s: expected non-empty RGBA image, got %v", label, img)
	}
	b := img.Bounds()
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	diff := 0
	for y := b.Min.Y; y < b.Max.Y; y += 8 {
		for x := b.Min.X; x < b.Max.X; x += 8 {
			if img.RGBAAt(x, y) != first {
				diff++
			}
		}
	}
	if diff < 12 {
		t.Fatalf("%s: rendered image looks blank/uniform (diff=%d)", label, diff)
	}
}

func renderBothModes(t *testing.T, tt *ui.Tester, st *state.AppState, label string, wantText string) {
	t.Helper()
	// Light mode
	st.ThemeMode = "light"
	st.DarkMode = false
	tt.SetDark(false)
	tt.Frame()
	if wantText != "" && !tt.HasText(wantText) {
		t.Fatalf("%s (light): missing expected text %q; got %q", label, wantText, tt.Texts())
	}
	lightImg := tt.Image()
	assertNonBlankFrame(t, label+" (light)", lightImg)

	// Dark mode
	st.ThemeMode = "dark"
	st.DarkMode = true
	tt.SetDark(true)
	tt.Frame()
	if wantText != "" && !tt.HasText(wantText) {
		t.Fatalf("%s (dark): missing expected text %q; got %q", label, wantText, tt.Texts())
	}
	darkImg := tt.Image()
	assertNonBlankFrame(t, label+" (dark)", darkImg)
}

func TestAllPagesLightAndDark(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()

	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// 1. Threads Directory + Multi-select BulkBar + Grouping
	st.Navigate(state.Route{Kind: state.RouteThreads})
	renderBothModes(t, tt, st, "Threads Directory", "Native shell foundation")
	pg.Threads.Selected.Add("th-1")
	if err := tt.Click("Projects"); err != nil {
		t.Fatalf("click Projects grouping: %v", err)
	}
	renderBothModes(t, tt, st, "Threads BulkBar+Projects", "1 selected")
	if err := tt.Click("Folders"); err != nil {
		t.Fatalf("click Folders grouping: %v", err)
	}
	tt.Frame()

	// 2. Issues: List View + BulkBar + Slide-in Detail Panel + Kanban Board View
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.SetViewMode(0)
	renderBothModes(t, tt, st, "Issues List", "Build Kanban drag and drop")

	pg.Issues.Selected.Add("iss-1")
	renderBothModes(t, tt, st, "Issues BulkBar", "Set Status")
	pg.Issues.Selected.Clear()

	pg.Issues.SelectedIssueID.Set("iss-1")
	renderBothModes(t, tt, st, "Issues Detail Panel", "Issue Detail")

	if err := tt.Click("Board"); err != nil {
		t.Fatalf("click Board view mode: %v", err)
	}
	renderBothModes(t, tt, st, "Issues Kanban Board", "In Progress")

	// 3. Pull Requests: List View + Detail (Overview, Guide, Diff + ChatWithNova)
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID.Set("")
	renderBothModes(t, tt, st, "Pulls List", "feat: native full-parity pages")

	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	renderBothModes(t, tt, st, "Pull Detail Overview", "Squash & Merge")

	pg.Pulls.DetailTab.Set("guide")
	renderBothModes(t, tt, st, "Pull Detail Guide", "Structured PR Walkthrough")

	pg.Pulls.DetailTab.Set("diff")
	pg.Pulls.ChatPanelOpen.Set(true)
	renderBothModes(t, tt, st, "Pull Detail Diff+Chat", "internal/ui/pages/pulls.go")

	// 4. Automations: List + Templates + AutomationEditor + Run History
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	renderBothModes(t, tt, st, "Automations List", "Dependency Audit")

	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "auto-1"})
	renderBothModes(t, tt, st, "Automation Editor+Runs", "Run History")

	// 5. Unified Drive: Files, Memory, Skills, MCP Servers + legacy RouteMemory & RouteExplore delegation
	st.Navigate(state.Route{Kind: state.RouteDrive})
	renderBothModes(t, tt, st, "Drive Editor+History", "Volume History")
	pg.Drive.PreviewMode.Set(true)
	tt.Frame()

	st.Navigate(state.Route{Kind: state.RouteMemory})
	renderBothModes(t, tt, st, "Legacy RouteMemory -> Drive Memory", "Go & MyGo Coding Style")

	pg.Explore.ActiveTab = 0
	st.Navigate(state.Route{Kind: state.RouteExplore})
	renderBothModes(t, tt, st, "Legacy RouteExplore -> Drive Skills", "mygo-maintenance")
	if err := tt.Click("MCP Servers (1)"); err != nil {
		t.Fatalf("click Drive MCP Servers: %v", err)
	}
	renderBothModes(t, tt, st, "Legacy RouteExplore -> Drive MCP", "Starter local MCP templates")

	// 9. Settings sections (mcp & skills redirect cleanly to Drive; Themes live in Appearance)
	settingsCases := []struct {
		section string
		want    string
	}{
		{"general", "External editor"},
		{"appearance", "Glitched Dark"},
		{"profile", "Display / Git Name"},
		{"notifications", "macOS System Permissions"},
		{"shortcuts", "Toggle Command Palette"},
		{"models", "Anthropic"},
		{"projects", "Linked Local Repositories"},
		{"mcp", "Skills & MCP Servers moved to Drive"},
		{"devices", "Keep awake while running"},
		{"import", "Import Local CLI Sessions"},
		{"instructions", "Global Instructions"},
		{"skills", "Skills & MCP Servers moved to Drive"},
		{"threads", "Switch to existing thread tab"},
		{"git", "Branch prefix"},
		{"issue-states", "Kanban Workflow States"},
		{"usage", "Daily Token Consumption"},
	}

	for _, sc := range settingsCases {
		st.Navigate(state.Route{Kind: state.RouteSettings, Section: sc.section})
		renderBothModes(t, tt, st, "Settings/"+sc.section, sc.want)
	}

	// Verify SettingsSearch highlighting works cleanly without panics
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	st.Sidebar.SettingsSearch = "editor"
	st.Touch(state.DomainSidebar)
	renderBothModes(t, tt, st, "Settings/search-highlight", "Filtering: editor")
	assertReactiveHygiene(t, tt)
}

func TestSettingsKeepAwakeHasSingleToggle(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	const label = "Keep awake while running"

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if tt.HasText(label) {
		t.Fatalf("Settings/general renders %q; it belongs only under Machines & sandboxes", label)
	}

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt.Frame()
	var switches []ui.AccessInfo
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleSwitch && a.Name == label {
			switches = append(switches, a)
		}
	}
	if len(switches) != 1 {
		t.Fatalf("Settings/devices: want 1 %q switch, got %d", label, len(switches))
	}

	before := st.Preferences.KeepAwake
	tt.ClickAt(switches[0].Bounds.Center())
	tt.Frame()
	if st.Preferences.KeepAwake == before {
		t.Fatalf("toggling %q left Preferences.KeepAwake at %v", label, before)
	}
	assertReactiveHygiene(t, tt)
}

func TestSettingsWorktreeFolderHasSingleField(t *testing.T) {
	hub := newRecordingBackend()
	st := seedPagesTestStateWithBackend(hub)
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	const label = "Worktree folder"
	const placeholder = "~/.glitched-nova/worktrees"

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if tt.HasText(label) {
		t.Fatalf("Settings/general renders %q; it belongs only under Machines & sandboxes", label)
	}

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt.Frame()
	if !tt.HasText(label) {
		t.Fatalf("Settings/devices does not render %q", label)
	}
	var fields []ui.AccessInfo
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleTextField && a.Name == placeholder {
			fields = append(fields, a)
		}
	}
	if len(fields) != 1 {
		t.Fatalf("Settings/devices: want 1 %q field, got %d", label, len(fields))
	}

	// What is typed is nobody's setting until Save.
	was := st.Preferences.CloneFolder
	all := tt.AccessAll()
	i := slices.IndexFunc(all, func(a ui.AccessInfo) bool { return a.Role == ui.RoleTextField && a.Name == "~/Projects" })
	if i < 0 {
		t.Fatal("Settings/devices has no clone folder field")
	}
	tt.ClickAt(all[i].Bounds.Center())
	tt.Type("/tmp/src")
	tt.Frame()
	if got := st.Preferences.CloneFolder; got != was {
		t.Fatalf("Preferences.CloneFolder = %q while typing, want %q", got, was)
	}
	tt.ClickAt(fields[0].Bounds.Center())
	tt.Type("/tmp/nova-wt")
	tt.Frame()
	var save *ui.AccessInfo
	for _, a := range tt.AccessAll() {
		dy := a.Bounds.Center().Y - fields[0].Bounds.Center().Y
		if a.Role == ui.RoleButton && a.Name == "Save" && dy > -20 && dy < 20 {
			save = &a
			break
		}
	}
	if save == nil {
		t.Fatalf("Settings/devices: no Save button beside the %q field", label)
	}
	tt.ClickAt(save.Bounds.Center())
	tt.Frame()
	if got := st.Preferences.WorktreeFolder; got != "/tmp/nova-wt" {
		t.Fatalf("Preferences.WorktreeFolder = %q, want %q", got, "/tmp/nova-wt")
	}
	if got := st.Preferences.CloneFolder; !strings.Contains(got, "/tmp/src") {
		t.Fatalf("Preferences.CloneFolder = %q after Save", got)
	}

	// A folder that the hub refuses is not called saved.
	saved := func() (n int) {
		for _, toast := range st.Toasts {
			if toast.Title == "Saved" {
				n++
			}
		}
		return n
	}
	if n := saved(); n != 1 {
		t.Fatalf("said %d times that it is saved, want once", n)
	}
	hub.worktreeFolderErr = errors.New("not a folder")
	tt.ClickAt(fields[0].Bounds.Center())
	tt.Type("/bad")
	tt.Frame()
	tt.ClickAt(save.Bounds.Center())
	tt.Frame()
	if n := len(hub.worktreeFolders); n != 2 || saved() != 1 || st.Preferences.WorktreeFolder != "/tmp/nova-wt" {
		t.Fatalf("after a refusal: sent %q, saved said %d times, folder %q", hub.worktreeFolders, saved(), st.Preferences.WorktreeFolder)
	}

	// What is typed stays when the hub's folder changes, and is sent as typed.
	hub.worktreeFolderErr = nil
	st.Preferences.WorktreeFolder = "/from-the-phone"
	st.Touch(state.DomainData)
	tt.Frame()
	tt.ClickAt(save.Bounds.Center())
	tt.Frame()
	if n := len(hub.worktreeFolders); n != 3 || !strings.Contains(hub.worktreeFolders[2], "/bad") {
		t.Fatalf("sent %q, want what was typed last", hub.worktreeFolders)
	}

	// A folder that wasn't edited isn't sent, and the field follows the hub's.
	st.Preferences.WorktreeFolder = "/from-the-phone"
	st.Touch(state.DomainData)
	tt.Frame()
	tt.ClickAt(save.Bounds.Center())
	tt.Frame()
	if len(hub.worktreeFolders) != 3 || saved() != 3 {
		t.Fatalf("sent %q, saved said %d times", hub.worktreeFolders, saved())
	}
	assertReactiveHygiene(t, tt)
}

func TestSettingsCommitIdentityLivesOnlyInProfile(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "git"})
	tt.Frame()
	for _, dup := range []string{"Commit author name", "Commit author email"} {
		if tt.HasText(dup) {
			t.Fatalf("Settings/git renders %q; commit identity belongs only under Profile", dup)
		}
	}
	for _, want := range []string{"Branch prefix", "Sign commits (GPG / SSH)"} {
		if !tt.HasText(want) {
			t.Fatalf("Settings/git does not render %q", want)
		}
	}

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "profile"})
	tt.Frame()
	for _, want := range []string{"Display / Git Name", "Git Email"} {
		if !tt.HasText(want) {
			t.Fatalf("Settings/profile does not render %q", want)
		}
	}
	assertReactiveHygiene(t, tt)
}

func assertReactiveHygiene(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %v", u)
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Errorf("owned signal writes: %v", ow)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestPagesInteractiveModalsAndFlows(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()

	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// New Issue modal renders cleanly
	st.Navigate(state.Route{Kind: state.RouteIssues})
	pg.Issues.NewModalOpen.Set(true)
	tt.Frame()
	if !tt.HasText("Create Issue") {
		t.Fatalf("expected New Issue modal to render; texts=%q", tt.Texts())
	}
	pg.Issues.NewModalOpen.Set(false)

	// New PR modal renders cleanly
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.NewModalOpen.Set(true)
	tt.Frame()
	if !tt.HasText("Open as Draft PR") {
		t.Fatalf("expected New PR modal to render; texts=%q", tt.Texts())
	}
	pg.Pulls.NewModalOpen.Set(false)

	// Drive New File modal renders cleanly
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	pg.Drive.NewFileModal.Set(true)
	tt.Frame()
	if !tt.HasText("Create File") {
		t.Fatalf("expected New Drive File modal to render; texts=%q", tt.Texts())
	}
	pg.Drive.NewFileModal.Set(false)

	// Clicking Check Permissions in Notifications exercises permissionflow hook
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "notifications"})
	tt.Frame()
	if err := tt.Click("Check Permissions"); err != nil {
		t.Fatalf("click Check Permissions: %v", err)
	}
	if !tt.HasText("granted") {
		t.Fatalf("expected granted status after Check Permissions click; texts=%q", tt.Texts())
	}

	// Clicking Test Sound works cleanly (sound is muted in test state)
	if err := tt.Click("Test Sound"); err != nil {
		t.Fatalf("click Test Sound: %v", err)
	}

	// Usage chart selection renders real data when populated
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
	pg.Settings.SelectedDayIdx.Set(3)
	tt.Frame()
	if !tt.HasText("Thu: 410.0K tokens ($1.44)") {
		t.Fatalf("expected selected day summary badge in Usage chart; texts=%q", tt.Texts())
	}
}

func TestPullsRealRPCWiring(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()

	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// Open PR detail -> fetches pr.get, pr.checks, pr.comments with real RepoPath
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	for _, m := range []string{protocol.MethodPRGet, protocol.MethodPRChecks, protocol.MethodPRComments} {
		calls := bk.callsFor(m)
		if len(calls) == 0 {
			t.Fatalf("expected %s call on PR detail open", m)
		}
		p := calls[0].Params.(protocol.PRGetParams)
		if p.RepoPath != "/Users/dev/glitched-nova" {
			t.Fatalf("%s RepoPath = %q, want /Users/dev/glitched-nova", m, p.RepoPath)
		}
	}

	// Convert to Draft -> pr.action with RepoPath
	if err := tt.Click("Convert to Draft"); err != nil {
		t.Fatalf("click Convert to Draft: %v", err)
	}
	actCalls := bk.callsFor(protocol.MethodPRAction)
	if len(actCalls) == 0 || actCalls[0].Params.(protocol.PRActionParams).RepoPath != "/Users/dev/glitched-nova" || actCalls[0].Params.(protocol.PRActionParams).Action != "draft" {
		t.Fatalf("expected pr.action(draft) with RepoPath, got %+v", actCalls)
	}

	// Squash & Merge -> pr.merge with RepoPath
	if err := tt.Click("Squash & Merge"); err != nil {
		t.Fatalf("click Squash & Merge: %v", err)
	}
	if len(bk.callsFor(protocol.MethodPRMergeSeen)) != 0 || st.Modal == nil || st.Modal.Title != "Squash and merge?" {
		t.Fatalf("it doesn't ask first: %+v", st.Modal)
	}
	tt.Frame()
	if err := tt.Click("Merge"); err != nil {
		t.Fatalf("click Merge: %v", err)
	}
	tt.Advance(time.Second)
	mergeCalls := bk.callsFor(protocol.MethodPRMergeSeen)
	if len(mergeCalls) == 0 || mergeCalls[0].Params.(protocol.PRMergeParams).RepoPath != "/Users/dev/glitched-nova" {
		t.Fatalf("expected pr.merge with RepoPath, got %+v", mergeCalls)
	}

	// Switch to Diff tab -> calls pr.diff with real RepoPath and shows real file (not fabricated README.md)
	if err := tt.Click("Diff (2)"); err != nil {
		t.Fatalf("click Diff tab: %v", err)
	}
	tt.Frame()
	diffCalls := bk.callsFor(protocol.MethodPRDiff)
	if len(diffCalls) == 0 || diffCalls[0].Params.(protocol.PRGetParams).RepoPath != "/Users/dev/glitched-nova" {
		t.Fatalf("expected pr.diff with RepoPath, got %+v", diffCalls)
	}
	if !tt.HasText("internal/ui/pages/pulls.go") || tt.HasText("README.md") {
		t.Fatalf("expected real diff file without fabricated README.md; texts=%q", tt.Texts())
	}

	// Submit Approve review -> pr.review with RepoPath
	st.Toasts = nil
	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click Approve review event: %v", err)
	}
	pg.Pulls.Drafts("org/nova#7").Review.Set("LGTM")
	tt.Frame()
	if err := tt.Click("Submit Review"); err != nil {
		t.Fatalf("click Submit Review: %v", err)
	}
	revCalls := bk.callsFor(protocol.MethodPRReview)
	if len(revCalls) == 0 || revCalls[0].Params.(protocol.PRReviewParams).RepoPath != "/Users/dev/glitched-nova" {
		t.Fatalf("expected pr.review with RepoPath, got %+v", revCalls)
	}

	// ChatWithNova -> real CreateThread using daemon-returned Thread.ID
	pg.Pulls.ChatPanelOpen.Set(true)
	pg.Pulls.Drafts("org/nova#7").Chat.Set("Check edge cases")
	tt.Frame()
	if err := tt.Click("Open in Thread"); err != nil {
		t.Fatalf("click Open in Thread: %v", err)
	}
	if len(bk.createThreads) == 0 {
		t.Fatalf("expected CreateThread RPC call from ChatWithNova")
	}
	if p := bk.createThreads[0]; p.WorktreeMode != "worktree" || p.Pull == nil || p.Pull.Repo != "org/nova" || p.Pull.Number != 7 || p.Pull.Branch != st.Pulls[0].HeadBranch || p.PermissionMode == "" {
		t.Errorf("the thread doesn't start on the pull request with the usual settings: %+v", p)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID == "" || st.ActiveRoute().ID[:10] != "th-daemon-" {
		t.Fatalf("expected navigation to daemon-returned thread ID, got route=%+v", st.ActiveRoute())
	}

	// New PR -> pr.create with RepoPath + ListPulls refresh + daemon PR ID
	st.Navigate(state.Route{Kind: state.RoutePulls})
	pg.Pulls.SelectedPullID.Set("")
	pg.Pulls.NewModalOpen.Set(true)
	pg.Pulls.NewTitle.Set("fix: real PR creation")
	pg.Pulls.NewHead.Set("fix/pr")
	tt.Frame()
	if err := tt.Click("Create PR"); err != nil {
		t.Fatalf("click Create PR: %v", err)
	}
	createCalls := bk.callsFor(protocol.MethodPRPushCreate)
	if len(createCalls) == 0 || createCalls[0].Params.(protocol.PRCreateParams).RepoPath != "/Users/dev/glitched-nova" {
		t.Fatalf("expected pr.create with RepoPath, got %+v", createCalls)
	}
	if len(bk.listPulls) == 0 {
		t.Fatalf("expected ListPulls refresh after pr.create")
	}
	if pg.Pulls.SelectedPullID.Peek() != "org/nova#99" {
		t.Fatalf("expected daemon-returned PR ID org/nova#99, got %q", pg.Pulls.SelectedPullID.Peek())
	}
}

func TestDriveRealRPCWiring(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	// Start with an empty volume to confirm NO fake README.md is ever seeded!
	bk.driveEntries["vol-user-1"] = nil
	bk.driveContents["vol-user-1"] = nil
	bk.driveVersions["vol-user-1"] = nil

	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	if !bk.hasCall(protocol.MethodDriveTree) || !bk.hasCall(protocol.MethodDriveVersions) {
		t.Fatalf("expected drive.tree and drive.versions calls on open")
	}
	if tt.HasText("README.md") || tt.HasText("prompts/review.md") {
		t.Fatalf("fabricated README.md or prompts/review.md must not appear; texts=%q", tt.Texts())
	}

	// Upload with OnBrowseFile hook reads real local file and writes via drive.write
	tmpFile := filepath.Join(t.TempDir(), "spec.txt")
	if err := os.WriteFile(tmpFile, []byte("real uploaded bytes"), 0o600); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	pg.OnBrowseFile = func(cb func(path string)) {
		cb(tmpFile)
	}
	if err := tt.Click("Upload"); err != nil {
		t.Fatalf("click Upload: %v", err)
	}
	tt.Frame()
	writeCalls := bk.callsFor(protocol.MethodDriveWrite)
	if len(writeCalls) == 0 {
		t.Fatalf("expected drive.write call on Upload")
	}
	wp := writeCalls[0].Params.(protocol.DriveWriteParams)
	if wp.Path != "uploads/spec.txt" || wp.Content != "real uploaded bytes" {
		t.Fatalf("unexpected drive.write params: %+v", wp)
	}

	// Opening a second version & clicking Restore exercises drive.read and drive.restore
	bk.driveVersions["vol-user-1"] = []protocol.DriveVersion{
		{ID: "dv-2", VolumeID: "vol-user-1", Version: 2, Message: "Uploaded spec.txt", FileCount: 1, CreatedAt: time.Now()},
		{ID: "dv-1", VolumeID: "vol-user-1", Version: 1, Message: "Old snapshot", FileCount: 1, CreatedAt: time.Now().Add(-time.Hour)},
	}
	st.DriveVolumes[0].CurrentVersion = 2
	pg.Drive.Versions["vol-user-1"] = bk.driveVersions["vol-user-1"]
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Restore"); err != nil {
		t.Fatalf("click Restore: %v", err)
	}
	if !bk.hasCall(protocol.MethodDriveRestore) {
		t.Fatalf("expected drive.restore RPC call")
	}
	if !bk.hasCall(protocol.MethodDriveRead) {
		t.Fatalf("expected drive.read RPC call after restore")
	}

	// Opening the written file triggers Delete via daemon RPC
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Delete: %v", err)
	}
	if !bk.hasCall(protocol.MethodDriveDelete) {
		t.Fatalf("expected drive.delete RPC call")
	}

	// New Volume uses daemon-returned volume ID
	pg.Drive.NewVolModal.Set(true)
	pg.Drive.NewVolName.Set("Specs Drive")
	tt.Frame()
	if err := tt.Click("Create"); err != nil {
		t.Fatalf("click Create volume: %v", err)
	}
	if !bk.hasCall(protocol.MethodDriveVolumeCreate) {
		t.Fatalf("expected drive.volumeCreate RPC call")
	}
	if selVol := pg.Drive.SelectedVolID.Peek(); len(selVol) < 11 || selVol[:11] != "vol-daemon-" {
		t.Fatalf("expected daemon-returned volume ID, got %q", selVol)
	}
}

func TestAutomationsRealRPCWiring(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteAutomationDetail, ID: "auto-1"})
	tt.Frame()
	if !bk.hasCall(protocol.MethodAutomationRuns) {
		t.Fatalf("expected automation.runs call when opening automation")
	}

	// Click Run Now -> calls automation.trigger and uses real daemon run + thread ID
	if err := tt.Click("Run Now"); err != nil {
		t.Fatalf("click Run Now: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodAutomationTrigger) {
		t.Fatalf("expected automation.trigger RPC call")
	}
	runs := st.AutomationRuns["auto-1"]
	if len(runs) == 0 || runs[0].ID[:12] != "arun-daemon-" || runs[0].ThreadID[:15] != "th-auto-daemon-" {
		t.Fatalf("expected daemon-returned AutomationRun and ThreadID, got %+v", runs)
	}

	// Running run must show Cancel Run button calling automation.cancelRun
	if !tt.HasText("Cancel Run") {
		t.Fatalf("expected Cancel Run button on running automation run; texts=%q", tt.Texts())
	}
	if err := tt.Click("Cancel Run"); err != nil {
		t.Fatalf("click Cancel Run: %v", err)
	}
	if !bk.hasCall(protocol.MethodAutomationCancelRun) {
		t.Fatalf("expected automation.cancelRun RPC call")
	}
	assertReactiveHygiene(t, tt)
}

func TestAutomationsAccessPicker(t *testing.T) {
	t.Run("existing_automation_update_and_reset_to_default", func(t *testing.T) {
		bk := newRecordingBackend()
		st := seedPagesTestStateWithBackend(bk)
		st.Automations[0].PermissionMode = protocol.PermissionFullAccess

		pg := newTestPages()
		routes := pg.RouteRenderer()
		tt := ui.NewTester(func() {
			shell.RootView(st, routes)
		}, 1440, 1280)
		t.Cleanup(tt.Close)

		st.Navigate(state.Route{Kind: state.RouteAutomations})
		tt.Frame()
		if err := tt.Click("Daily PR Digest"); err != nil {
			t.Fatalf("click Daily PR Digest: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Access: Full access") {
			t.Fatalf("expected Access: Full access in editor; texts=%q", tt.Texts())
		}

		// Open Access menu, verify all options, choose "Auto-accept edits", and save.
		if err := tt.Click("Access: Full access"); err != nil {
			t.Fatalf("open Access menu: %v", err)
		}
		tt.Frame()
		for _, wantOpt := range []string{"Default (inherit)", "Supervised", "Auto-accept edits", "Full access", "Plan"} {
			if !tt.HasText(wantOpt) {
				t.Fatalf("expected Access menu option %q; menu=%v texts=%q", wantOpt, tt.Menu(), tt.Texts())
			}
		}
		if err := tt.Click("Auto-accept edits"); err != nil {
			t.Fatalf("choose Auto-accept edits: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Access: Auto-accept edits") {
			t.Fatalf("expected trigger updated to Access: Auto-accept edits; texts=%q", tt.Texts())
		}
		if err := tt.Click("Save Automation"); err != nil {
			t.Fatalf("click Save Automation: %v", err)
		}
		tt.Frame()

		updateCalls := bk.callsFor(protocol.MethodAutomationUpdate)
		if len(updateCalls) != 1 {
			t.Fatalf("expected 1 automation.update call, got %d", len(updateCalls))
		}
		upd, ok := updateCalls[0].Params.(protocol.AutomationUpdateParams)
		if !ok {
			t.Fatalf("expected AutomationUpdateParams, got %T", updateCalls[0].Params)
		}
		if upd.ID != "auto-1" || upd.PermissionMode == nil || *upd.PermissionMode != protocol.PermissionAutoEdit {
			t.Fatalf("expected update PermissionMode=%q for auto-1, got id=%q ptr=%v", protocol.PermissionAutoEdit, upd.ID, upd.PermissionMode)
		}
		if st.Automations[0].PermissionMode != protocol.PermissionAutoEdit {
			t.Fatalf("expected local st.Automations[0].PermissionMode=%q, got %q", protocol.PermissionAutoEdit, st.Automations[0].PermissionMode)
		}

		// Switch back to "Default (inherit)" and save -> sends non-nil pointer to "".
		if err := tt.Click("Access: Auto-accept edits"); err != nil {
			t.Fatalf("reopen Access menu: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Default (inherit)"); err != nil {
			t.Fatalf("choose Default (inherit): %v", err)
		}
		tt.Frame()
		if !tt.HasText("Access: Default (inherit)") {
			t.Fatalf("expected trigger updated to Access: Default (inherit); texts=%q", tt.Texts())
		}
		if err := tt.Click("Save Automation"); err != nil {
			t.Fatalf("click Save Automation for default mode: %v", err)
		}
		tt.Frame()

		updateCalls = bk.callsFor(protocol.MethodAutomationUpdate)
		if len(updateCalls) != 2 {
			t.Fatalf("expected 2 automation.update calls, got %d", len(updateCalls))
		}
		upd2, ok := updateCalls[1].Params.(protocol.AutomationUpdateParams)
		if !ok {
			t.Fatalf("expected AutomationUpdateParams, got %T", updateCalls[1].Params)
		}
		if upd2.ID != "auto-1" || upd2.PermissionMode == nil || *upd2.PermissionMode != "" {
			var gotVal protocol.PermissionMode
			if upd2.PermissionMode != nil {
				gotVal = *upd2.PermissionMode
			}
			t.Fatalf("expected non-nil empty PermissionMode pointer for auto-1, got id=%q ptr=%v val=%q", upd2.ID, upd2.PermissionMode, gotVal)
		}
		if st.Automations[0].PermissionMode != "" {
			t.Fatalf("expected local st.Automations[0].PermissionMode=\"\", got %q", st.Automations[0].PermissionMode)
		}
	})

	t.Run("new_automation_defaults_and_create", func(t *testing.T) {
		bk := newRecordingBackend()
		st := seedPagesTestStateWithBackend(bk)

		pg := newTestPages()
		routes := pg.RouteRenderer()
		tt := ui.NewTester(func() {
			shell.RootView(st, routes)
		}, 1440, 1280)
		t.Cleanup(tt.Close)

		st.Navigate(state.Route{Kind: state.RouteAutomations})
		tt.Frame()
		if err := tt.Click("New Automation"); err != nil {
			t.Fatalf("click New Automation: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Access: Default (inherit)") {
			t.Fatalf("expected new automation to default to Access: Default (inherit); texts=%q", tt.Texts())
		}

		nameRect, ok := tt.Find("Name")
		if !ok {
			t.Fatalf("expected Name label in new automation editor; texts=%q", tt.Texts())
		}
		tt.ClickAt(ui.Point{X: nameRect.X + 40, Y: nameRect.Y + nameRect.H + 16})
		tt.Type("Nightly Security Audit")
		tt.Frame()

		if err := tt.Click("Access: Default (inherit)"); err != nil {
			t.Fatalf("open Access menu on new automation: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Supervised"); err != nil {
			t.Fatalf("choose Supervised: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Access: Supervised") {
			t.Fatalf("expected trigger updated to Access: Supervised; texts=%q", tt.Texts())
		}
		if err := tt.Click("Save Automation"); err != nil {
			t.Fatalf("click Save Automation on new automation: %v", err)
		}
		tt.Frame()

		createCalls := bk.callsFor(protocol.MethodAutomationCreate)
		if len(createCalls) != 1 {
			t.Fatalf("expected 1 automation.create call, got %d", len(createCalls))
		}
		cp, ok := createCalls[0].Params.(protocol.AutomationCreateParams)
		if !ok {
			t.Fatalf("expected AutomationCreateParams, got %T", createCalls[0].Params)
		}
		if cp.Name != "Nightly Security Audit" || cp.PermissionMode != protocol.PermissionSupervised {
			t.Fatalf("expected create Name=%q PermissionMode=%q, got Name=%q PermissionMode=%q",
				"Nightly Security Audit", protocol.PermissionSupervised, cp.Name, cp.PermissionMode)
		}
		if len(st.Automations) != 2 || st.Automations[0].Name != "Nightly Security Audit" || st.Automations[0].PermissionMode != protocol.PermissionSupervised {
			t.Fatalf("expected created local automation with PermissionMode=%q, got %+v", protocol.PermissionSupervised, st.Automations)
		}
	})
}

func TestIssuesRealRPCWiring(t *testing.T) {
	bk := newRecordingBackend()
	bk.issueComments["iss-1"] = []protocol.IssueComment{
		{ID: "icm-existing", IssueID: "iss-1", Author: "nelson", Body: "Persisted comment from daemon", CreatedAt: time.Now()},
	}
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// Select issue -> fetches issue.comments
	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "iss-1"})
	tt.Frame()
	if !bk.hasCall(protocol.MethodIssueComments) {
		t.Fatalf("expected issue.comments call on select")
	}
	if !tt.HasText("Persisted comment from daemon") {
		t.Fatalf("expected daemon comment rendered; texts=%q", tt.Texts())
	}

	// Add comment -> calls issue.addComment and appends daemon ID
	pg.Issues.Drafts(st, "iss-1").Comment.Set("New daemon comment")
	tt.Frame()
	if err := tt.Click("Comment"); err != nil {
		t.Fatalf("click Comment: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueAddComment) {
		t.Fatalf("expected issue.addComment RPC call")
	}

	// Add relation -> calls issue.relationAdd
	pg.Issues.Drafts(st, "iss-1").Target.Set("iss-2")
	pg.Issues.Drafts(st, "iss-1").Kind.Set(protocol.IssueRelationRelated)
	tt.Frame()
	if err := tt.Click("Add Relation"); err != nil {
		t.Fatalf("click Add Relation: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueRelationAdd) {
		t.Fatalf("expected issue.relationAdd RPC call")
	}

	// Remove relation -> calls issue.relationDelete
	if err := tt.Click("Remove relation"); err != nil {
		t.Fatalf("click Remove relation: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueRelationDelete) {
		t.Fatalf("expected issue.relationDelete RPC call")
	}

	// New Issue -> uses daemon-returned Issue ID & Code
	pg.Issues.SelectedIssueID.Set("")
	pg.Issues.NewModalOpen.Set(true)
	pg.Issues.NewTitle.Set("Daemon backed issue")
	tt.Frame()
	if err := tt.Click("Create Issue"); err != nil {
		t.Fatalf("click Create Issue: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueCreate) {
		t.Fatalf("expected issue.create RPC call")
	}
	if selIss := pg.Issues.SelectedIssueID.Peek(); len(selIss) < 11 || selIss[:11] != "iss-daemon-" {
		t.Fatalf("expected daemon-returned issue ID, got %q", selIss)
	}

	// BulkBar in List view -> Archive moves to the Canceled state. Without one
	// it must not delete the issues instead.
	pg.Issues.SelectedIssueID.Set("")
	pg.Issues.SetViewMode(0)
	archive := func() {
		t.Helper()
		pg.Issues.Selected.Add("iss-1")
		tt.Frame()
		if err := tt.Click("Archive"); err != nil {
			t.Fatalf("click IssuesBulkBar Archive: %v", err)
		}
	}
	archive()
	if bk.hasCall(protocol.MethodIssueDelete) || bk.hasCall(protocol.MethodIssueMove) || st.Toasts[len(st.Toasts)-1].Title != "Nothing to archive to" {
		t.Fatalf("Archive without a Canceled state: %+v", st.Toasts)
	}
	st.IssueStates = append(st.IssueStates, protocol.IssueState{ID: "st-canceled", Name: "Canceled", Category: protocol.IssueCategoryCanceled})
	st.Touch(state.DomainData)
	tt.Frame()
	archive()
	if bk.hasCall(protocol.MethodIssueDelete) || !bk.hasCall(protocol.MethodIssueMove) {
		t.Fatalf("expected issue.move on IssuesBulkBar Archive")
	}
}

func TestExploreSettingsAndThreadsRealRPCWiring(t *testing.T) {
	bk := newRecordingBackend()
	bk.mcpProbeResponses["mcp-1"] = protocol.MCPServer{
		ID:        "mcp-1",
		Status:    "error",
		LastError: "connection refused on stdio",
	}
	bk.worktrees = []protocol.Worktree{
		{ID: "wt-1", ProjectID: "proj-1", Branch: "feat/hardening", Path: "/tmp/wt-1"},
	}
	bk.envVars["proj-1"] = []protocol.EnvVar{
		{ID: "env-1", Scope: protocol.EnvScopeProject, ScopeID: "proj-1", Key: "API_MODE", Value: "local"},
	}
	bk.importCandidates = []protocol.ImportCandidate{
		{ID: "cand-real-1", Source: "claude", SourcePath: "/tmp/s1.jsonl", Title: "Real scanned session", MessageCount: 7, UpdatedAt: time.Now()},
	}
	st := seedPagesTestStateWithBackend(bk)
	bk.usageSummary = &protocol.UsageSummary{} // Zero runs/tokens -> empty state!
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// 1. Explore MCP Probe inspects actual error response (does NOT force "ready")
	pg.Explore.ActiveTab = 1
	st.Navigate(state.Route{Kind: state.RouteExplore})
	tt.Frame()
	if err := tt.Click("Probe"); err != nil {
		t.Fatalf("click Explore Probe: %v", err)
	}
	tt.Frame()
	if st.MCPServers[0].Status != "error" || st.MCPServers[0].LastError != "connection refused on stdio" {
		t.Fatalf("expected real probe error status, got status=%q err=%q", st.MCPServers[0].Status, st.MCPServers[0].LastError)
	}

	// "Add & Probe" runs mcp.upsert AND mcp.probe on returned ID
	if err := tt.Click("Add & Probe"); err != nil {
		t.Fatalf("click Add & Probe: %v", err)
	}
	if !bk.hasCall(protocol.MethodMCPUpsert) {
		t.Fatalf("expected mcp.upsert call on Add & Probe")
	}
	probeCalls := bk.callsFor(protocol.MethodMCPProbe)
	if len(probeCalls) < 2 {
		t.Fatalf("expected mcp.probe call after mcp.upsert on Add & Probe; got %d probes", len(probeCalls))
	}

	// 2. Settings Appearance replaces standalone Accent color with coordinated Theme presets
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	tt.Frame()
	if tt.HasText("Accent color") {
		t.Fatalf("expected standalone 'Accent color' row removed from Settings -> Appearance; texts=%q", tt.Texts())
	}
	if tt.HasText("Default (Glitched)") {
		t.Fatalf("expected implicit Glitched card without 'Default (Glitched)' label; texts=%q", tt.Texts())
	}
	if !tt.HasText("Themes") || !tt.HasText("Glitched Dark") || !tt.HasText("Glitched Light") || !tt.HasText("Forest Pine") || !tt.HasText("Custom") {
		t.Fatalf("expected Themes preset cards in Settings -> Appearance; texts=%q", tt.Texts())
	}
	beforeSettings := len(bk.updateSettings)
	if err := tt.Click("Forest Pine"); err != nil {
		t.Fatalf("click Forest Pine theme card: %v", err)
	}
	if len(bk.updateSettings) <= beforeSettings {
		t.Fatalf("expected UpdateSettings call on Theme preset click")
	}
	forest, ok := theme.FindBuiltInPreset("emerald-pine")
	if !ok {
		t.Fatal("missing emerald-pine preset")
	}
	if st.Preferences.ActiveThemeID != forest.ID || st.BackgroundColor != s.Hex(forest.BgHex) || st.AccentColor != s.Hex(forest.AccentHex) {
		t.Fatalf("expected Forest Pine theme applied, got id=%q bg=%v accent=%v", st.Preferences.ActiveThemeID, st.BackgroundColor, st.AccentColor)
	}

	// 3. Settings Projects opens on the projects list; drilling into a project
	// fetches worktree.list + project.envList and persists mutations.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()
	if tt.HasText("API_MODE") || tt.HasText("Managed git worktrees") {
		t.Fatalf("expected the projects list without project detail cards; texts=%q", tt.Texts())
	}
	if err := tt.Click("/Users/dev/glitched-nova"); err != nil {
		t.Fatalf("click glitched-nova project row: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodWorktreeList) || !bk.hasCall(protocol.MethodProjectEnvList) {
		t.Fatalf("expected worktree.list and project.envList on opening a project")
	}
	if !tt.HasText("API_MODE") || !tt.HasText("feat/hardening") {
		t.Fatalf("expected daemon env var and worktree rendered; texts=%q", tt.Texts())
	}
	tt.Resize(1440, 1400) // the worktrees are far down the page
	tt.Frame()
	if err := tt.Click("Archive"); err != nil {
		t.Fatalf("click Worktree Archive: %v", err)
	}
	st.Toasts = nil
	tt.Frame()
	if !bk.hasCall(protocol.MethodWorktreeArchive) {
		t.Fatalf("expected worktree.archive RPC call")
	}
	if err := tt.Click("Restore"); err != nil {
		t.Fatalf("click Worktree Restore: %v", err)
	}
	st.Toasts = nil
	tt.Frame()
	if !bk.hasCall(protocol.MethodWorktreeRestore) {
		t.Fatalf("expected worktree.restore RPC call")
	}
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Worktree Delete: %v", err)
	}
	if bk.hasCall(protocol.MethodWorktreeDelete) || st.Modal == nil || st.Modal.Kind != "confirm" || !st.Modal.Danger {
		t.Fatalf("expected Delete to ask for confirmation before worktree.delete, modal=%+v", st.Modal)
	}
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Touch(state.DomainModal)
	st.Toasts = nil
	st.Touch(state.DomainModal, state.DomainToasts)
	tt.Frame()
	if !bk.hasCall(protocol.MethodWorktreeDelete) {
		t.Fatalf("expected worktree.delete RPC call after confirm")
	}
	if err := tt.Click("Delete env var"); err != nil {
		t.Fatalf("click Delete env var: %v", err)
	}
	if !bk.hasCall(protocol.MethodProjectEnvDelete) {
		t.Fatalf("expected project.envDelete RPC call")
	}

	// 4. Settings Import calls import.scan (no hardcoded demo rows) and import.run
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "import"})
	tt.Frame()
	if !bk.hasCall(protocol.MethodImportScan) {
		t.Fatalf("expected import.scan call on Import settings open")
	}
	if tt.HasText("Refactor local daemon IPC") || !tt.HasText("Real scanned session") {
		t.Fatalf("expected only scanned sessions, no hardcoded demo rows; texts=%q", tt.Texts())
	}
	pg.Settings.ImportSelected.Add("cand-real-1")
	tt.Frame()
	bk.mu.Lock()
	bk.listThreads = append(slices.Clone(st.Threads), protocol.Thread{ID: "th-imp"}, protocol.Thread{ID: "th-archived", Archived: true})
	bk.mu.Unlock()
	if err := tt.Click("Import Selected (1)"); err != nil {
		t.Fatalf("click Import Selected: %v", err)
	}
	if !bk.hasCall(protocol.MethodImportRun) {
		t.Fatalf("expected import.run RPC call")
	}
	for i := 0; i < 100 && !st.ThreadListed("th-imp"); i++ {
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
	if !st.ThreadListed("th-imp") || st.ThreadListed("th-archived") {
		t.Errorf("the list after an import: imported %v, archived %v", st.ThreadListed("th-imp"), st.ThreadListed("th-archived"))
	}

	// 5. Stale Settings Skills route redirects to Drive -> Skills, where Disable persists via skill.toggle
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "skills"})
	tt.Frame()
	if !tt.HasText("Skills & MCP Servers moved to Drive") {
		t.Fatalf("expected moved-to-Drive redirect card on Settings/skills; texts=%q", tt.Texts())
	}
	if err := tt.Click("Open Skills in Drive"); err != nil {
		t.Fatalf("click Open Skills in Drive: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteDrive || got.Section != "skills" {
		t.Fatalf("expected navigation to Drive/skills, got %+v", got)
	}
	if err := tt.Click("Disable"); err != nil {
		t.Fatalf("click skill Disable in Drive: %v", err)
	}
	if !bk.hasCall(protocol.MethodSkillToggle) {
		t.Fatalf("expected skill.toggle RPC call")
	}

	// 6. The branch prefix is saved with its button, and only one git can use.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "git"})
	tt.Frame()
	for _, gone := range []string{"Switch to existing thread tab"} {
		if tt.HasText(gone) {
			t.Errorf("Settings still offers %q, which does nothing", gone)
		}
	}

	// 7. Settings Issue States create/delete persists via daemon RPCs
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "issue-states"})
	pg.Settings.NewStateName.Set("In Review")
	tt.Frame()
	if err := tt.Click("Add State"); err != nil {
		t.Fatalf("click Add State: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueStateUpsert) {
		t.Fatalf("expected issue.stateUpsert RPC call")
	}
	if err := tt.Click("Delete state"); err != nil {
		t.Fatalf("click Delete state: %v", err)
	}
	if !bk.hasCall(protocol.MethodIssueStateDelete) {
		t.Fatalf("expected issue.stateDelete RPC call")
	}

	// 8. Settings Usage empty state when zero runs/tokens (no fake demo numbers!)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "usage"})
	tt.Frame()
	if !tt.HasText("No usage recorded yet") {
		t.Fatalf("expected clean empty state for zero usage; texts=%q", tt.Texts())
	}
	if tt.HasText("1.84M") || tt.HasText("$6.48") {
		t.Fatalf("fabricated demo usage numbers must not appear; texts=%q", tt.Texts())
	}

	// 9. Threads BulkBar "Unfiled" persists via folder.unassignThread
	st.Navigate(state.Route{Kind: state.RouteThreads})
	pg.Threads.Selected.Add("th-1")
	tt.Frame()
	if err := tt.Click("Move to Folder"); err != nil {
		t.Fatalf("click Move to Folder: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Unfiled"); err != nil {
		t.Fatalf("click Unfiled: %v", err)
	}
	unassignCalls := bk.callsFor(protocol.MethodFolderUnassign)
	if len(unassignCalls) == 0 {
		t.Fatalf("expected folder.unassignThread RPC call when moving thread to Unfiled")
	}
	fp := unassignCalls[0].Params.(protocol.FolderThreadParams)
	if fp.FolderID != "fld-1" || fp.ThreadID != "th-1" {
		t.Fatalf("unexpected folder.unassignThread params: %+v", fp)
	}
}

func TestSettingsMachinesAndSandboxesLightAndDark(t *testing.T) {
	bk := newRecordingBackend()
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
	}

	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() {
		shell.RootView(st, pg.RouteRenderer())
	}, 1360, 2200)
	t.Cleanup(tt.Close)

	// 1. Verify Light & Dark rendering and sandbox providers (boat.dev first).
	for _, dark := range []bool{false, true} {
		st.DarkMode = dark
		tt.Frame()
		for _, want := range []string{"Machines & sandboxes", "Machines", "Local machine", "Hub", "Active hub settings", "Sandbox providers", "Managed sandboxes", "boat.dev", "Docker / OrbStack"} {
			if !tt.HasText(want) {
				t.Fatalf("dark=%v: expected %q in Machines & Sandboxes page; texts=%q", dark, want, tt.Texts())
			}
		}
		for _, absent := range []string{"Active Hub (Control Server)", "Remote computers"} {
			if tt.HasText(absent) {
				t.Fatalf("dark=%v: expected legacy %q card to be gone; texts=%q", dark, absent, tt.Texts())
			}
		}
	}
	if !tt.HasText("No remote machines yet. Add a computer running novad over Tailscale or direct URL — any machine can serve as your Hub.") {
		t.Fatalf("expected empty remote machines hint; texts=%q", tt.Texts())
	}
	st.DarkMode = false
	tt.Frame()

	for _, absent := range []string{"Enable pairing mode", "Pairing mode"} {
		if tt.HasText(absent) {
			t.Fatalf("expected %q to be absent from Local machine card; texts=%q", absent, tt.Texts())
		}
	}
	if bk.hasCall(protocol.MethodHostPairCreate) || bk.hasCall(protocol.MethodHostPairRevoke) {
		t.Fatalf("unexpected pairing RPC call on Machines & sandboxes page")
	}

	// 3. Tailscale discovery defaults to PairingOnly=true, inline Pair flow, and Show all peers toggle.
	if err := tt.Click("Discover Tailscale"); err != nil {
		t.Fatalf("click Discover Tailscale: %v", err)
	}
	tt.Frame()
	tsCalls := bk.callsFor(protocol.MethodHostDiscoverTailscale)
	if len(tsCalls) != 1 {
		t.Fatalf("expected 1 host.discoverTailscale RPC call, got %d", len(tsCalls))
	}
	firstTSParams := tsCalls[0].Params.(protocol.HostDiscoverTailscaleParams)
	if !firstTSParams.ProbeNova || !firstTSParams.PairingOnly {
		t.Fatalf("expected default Discover Tailscale to send ProbeNova=true, PairingOnly=true; got %+v", firstTSParams)
	}
	for _, want := range []string{"linux-box", "Pairing mode", "novad", "0.3.0", "Show all peers"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in pairing-mode Tailscale discovery; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("media-nas") {
		t.Fatalf("non-pairing peer media-nas must be hidden in default PairingOnly view")
	}

	// Pair linux-box via inline pairing code input.
	if err := tt.Click("Pair linux-box"); err != nil {
		t.Fatalf("click Pair linux-box: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Pairing code for linux-box"); err != nil {
		t.Fatalf("focus Pairing code for linux-box: %v", err)
	}
	tt.Type("NOVA-PAIR-4242")
	tt.Frame()
	if err := tt.Click("Connect linux-box"); err != nil {
		t.Fatalf("click Connect linux-box: %v", err)
	}
	tt.Frame()
	addCalls := bk.callsFor(protocol.MethodHostAdd)
	if len(addCalls) == 0 {
		t.Fatalf("expected host.add RPC call from Tailscale inline Pair")
	}
	addParams := addCalls[0].Params.(protocol.HostAddParams)
	if addParams.Transport != protocol.HostTransportTailscale ||
		addParams.Address != "http://linux-box.tailnet.ts.net:28480" ||
		addParams.HTTPURL != "http://linux-box.tailnet.ts.net:28480" ||
		addParams.WSURL != "ws://linux-box.tailnet.ts.net:28480/ws" ||
		addParams.PairCode != "NOVA-PAIR-4242" {
		t.Fatalf("unexpected Tailscale inline Pair host.add params: %+v", addParams)
	}

	// Toggle "Show all peers" to reveal non-pairing Tailscale peers with Add action.
	if err := tt.Click("Show all peers"); err != nil {
		t.Fatalf("click Show all peers: %v", err)
	}
	tt.Frame()
	tsCalls = bk.callsFor(protocol.MethodHostDiscoverTailscale)
	if len(tsCalls) != 2 {
		t.Fatalf("expected second host.discoverTailscale call on toggle, got %d", len(tsCalls))
	}
	secondTSParams := tsCalls[1].Params.(protocol.HostDiscoverTailscaleParams)
	if !secondTSParams.ProbeNova || secondTSParams.PairingOnly {
		t.Fatalf("expected Show all peers to send ProbeNova=true, PairingOnly=false; got %+v", secondTSParams)
	}
	if !tt.HasText("media-nas") || !tt.HasText("Pairing mode only") {
		t.Fatalf("expected media-nas and Pairing mode only toggle; texts=%q", tt.Texts())
	}

	if err := tt.Click("Test linux-box"); err != nil {
		t.Fatalf("click Test linux-box: %v", err)
	}
	if !bk.hasCall(protocol.MethodHostTest) {
		t.Fatalf("expected host.test RPC call")
	}
	tt.Frame()
	if err := tt.Click("Disconnect linux-box"); err != nil {
		t.Fatalf("click Disconnect linux-box: %v", err)
	}
	if !bk.hasCall(protocol.MethodHostDisconnect) {
		t.Fatalf("expected host.disconnect RPC call")
	}

	// 4. boat.dev OAuth2 + PKCE sign-in, optional settings save, and session test.
	if err := tt.Click("Sign in to boat.dev"); err != nil {
		t.Fatalf("click Sign in to boat.dev: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Advanced"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Boat OAuth Client ID"); err != nil {
		t.Fatalf("focus Boat OAuth Client ID: %v", err)
	}
	tt.Type("boatapp_test_client")
	tt.Frame()
	if err := tt.Click("Save boat.dev settings"); err != nil {
		t.Fatalf("click Save boat.dev settings: %v", err)
	}
	tt.Frame()
	setCreds := bk.callsFor(protocol.MethodSandboxSetCredentials)
	if len(setCreds) == 0 {
		t.Fatalf("expected sandbox.setCredentials RPC call")
	}
	scParams := setCreds[0].Params.(protocol.SandboxSetCredentialsParams)
	if scParams.ProviderID != protocol.SandboxProviderBoat || scParams.APIKey != "" || scParams.Extra["oauth_client_id"] != "boatapp_test_client" {
		t.Fatalf("unexpected sandbox.setCredentials params: %+v", scParams)
	}
	bk.boatOAuthStartRes = &protocol.SandboxOAuthStatusResult{Pending: true, Mode: "pkce", AuthURL: "https://boat.dev/authorize"}
	if err := tt.Click("Continue in browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !slices.Equal(tt.OpenedURLs(), []string{bk.boatOAuthStartRes.AuthURL}) || tt.HasText("Get code") {
		t.Fatalf("expected direct browser sign-in, got %v %v", tt.OpenedURLs(), tt.Texts())
	}
	if !bk.hasCall(protocol.MethodSandboxOAuthStart) {
		t.Fatalf("expected sandbox.oauthStart RPC call")
	}
	// Simulate completed OAuth sign-in saved on the active hub.
	st.SandboxProviders[0].Capabilities.Sizes = []protocol.SandboxSizeSpec{{ID: "default", Default: true}}
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   true,
		Source:       "oauth",
		AuthMethod:   "oauth",
		AccountLogin: "boat-user",
		AccountEmail: "user@boat.dev",
		MaskedHint:   "boat-user (user@boat.dev)",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Manage boat.dev"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Test boat.dev"); err != nil {
		t.Fatalf("click Test boat.dev: %v", err)
	}
	if !bk.hasCall(protocol.MethodSandboxTestCredentials) {
		t.Fatalf("expected sandbox.testCredentials RPC call")
	}
	tt.Frame()
	if !tt.HasText("user@boat.dev") || !tt.HasText("Disconnect") {
		t.Fatalf("expected connected account after boat.dev OAuth; texts=%q", tt.Texts())
	}
	if err := tt.Click("Done"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// 5. Managed Sandbox create -> stop -> show sleeping Boat machine -> wake -> snapshot -> delete.
	// Also verify Create new sandbox only lists configured providers (boat.dev only).
	if err := tt.Click("New sandbox"); err != nil {
		t.Fatalf("click New sandbox: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Create new sandbox") {
		t.Fatalf("expected Create new sandbox form; texts=%q", tt.Texts())
	}
	// Only boat.dev is configured right now, so segmented options must not include unconfigured providers.
	if _, ok := tt.Find("Sandbox provider"); !ok {
		t.Fatalf("expected Sandbox provider selector in Create new sandbox; texts=%q", tt.Texts())
	}
	pg.Settings.NewSandboxName.Set("boat-api")
	tt.Frame()
	if err := tt.Click("Create sandbox"); err != nil {
		t.Fatalf("click Create sandbox: %v", err)
	}
	tt.Frame()
	createCalls := bk.callsFor(protocol.MethodSandboxCreate)
	if len(createCalls) == 0 {
		t.Fatalf("expected sandbox.create RPC call")
	}
	if createCalls[0].TimeoutRemaining < 3*time.Minute || createCalls[0].TimeoutRemaining > 4*time.Minute+5*time.Second {
		t.Fatalf("expected ~4m timeout for sandbox.create, got %v", createCalls[0].TimeoutRemaining)
	}
	crParams := createCalls[0].Params.(protocol.SandboxCreateParams)
	if crParams.ProviderID != protocol.SandboxProviderBoat || crParams.Name != "boat-api" || crParams.Size != "" {
		t.Fatalf("unexpected sandbox.create params: %+v", crParams)
	}
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].Name != "boat-api" {
		t.Fatalf("expected boat-api in st.Sandboxes, got %+v", st.Sandboxes)
	}
	if err := tt.Click("Stop boat-api"); err != nil {
		t.Fatalf("click Stop boat-api: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodSandboxStop) || st.Sandboxes[0].State != "stopped" {
		t.Fatalf("expected sandbox.stop call and state=stopped, got %+v", st.Sandboxes[0])
	}
	if stopCalls := bk.callsFor(protocol.MethodSandboxStop); len(stopCalls) == 0 || stopCalls[0].TimeoutRemaining > 20*time.Second {
		t.Fatalf("expected standard 15s timeout for sandbox.stop, got %+v", stopCalls)
	}
	if !tt.HasText("Sleeping") || !tt.HasText("Wake") {
		t.Fatalf("sleeping Boat machine should stay visible with a wake action: %q", tt.Texts())
	}
	if err := tt.Click("Wake boat-api"); err != nil {
		t.Fatalf("click Wake boat-api: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodSandboxStart) || st.Sandboxes[0].State != "running" {
		t.Fatalf("expected sandbox.start call and state=running, got %+v", st.Sandboxes[0])
	}
	if startCalls := bk.callsFor(protocol.MethodSandboxStart); len(startCalls) == 0 || startCalls[0].TimeoutRemaining < state.BoatWakeTimeout-time.Second {
		t.Fatalf("expected Boat wake timeout for sandbox.start, got %+v", startCalls)
	}
	if err := tt.Click("Fork boat-api"); err != nil {
		t.Fatalf("click Fork boat-api: %v", err)
	}
	tt.Frame()
	if forkCalls := bk.callsFor(protocol.MethodSandboxFork); len(forkCalls) == 0 || forkCalls[0].TimeoutRemaining < 3*time.Minute {
		t.Fatalf("expected ~4m timeout for sandbox.fork, got %+v", forkCalls)
	}
	if err := tt.Click("Snapshot boat-api"); err != nil {
		t.Fatalf("click Snapshot boat-api: %v", err)
	}
	if snapCalls := bk.callsFor(protocol.MethodSandboxSnapshotCreate); len(snapCalls) == 0 || snapCalls[0].TimeoutRemaining < 3*time.Minute {
		t.Fatalf("expected ~4m timeout for sandbox.snapshotCreate, got %+v", snapCalls)
	}
	tt.Frame()
	if err := tt.Click("Delete boat-api"); err != nil {
		t.Fatalf("click Delete boat-api: %v", err)
	}
	if st.Modal == nil || bk.hasCall(protocol.MethodSandboxDelete) {
		t.Fatal("the sandbox was deleted without asking")
	}
	for _, want := range []string{"uncommitted and unpushed work", "2 chats stay in Nova", "asleep"} {
		if !strings.Contains(st.Modal.Body, want) {
			t.Errorf("%q does not mention %q", st.Modal.Body, want)
		}
	}
	st.Modal.OnConfirm() // It asks first.
	st.Modal = nil
	st.Touch(state.DomainModal)
	deletes := bk.callsFor(protocol.MethodSandboxDelete)
	if len(deletes) != 1 || len(st.Sandboxes) != 1 {
		t.Fatalf("expected sandbox.delete call and only forked sandbox remaining, got %+v", st.Sandboxes)
	}
	p, ok := deletes[0].Params.(protocol.SandboxDeleteParams)
	loss := protocol.SandboxDeletePreview{SandboxID: p.SandboxID, Copy: protocol.SandboxCopyAsleep, KeptThreads: 2}
	if !ok || p.Confirm || p.Agreed != loss.AgreeID() {
		t.Fatalf("sandbox.delete params = %+v, want the loss the user accepted", deletes[0].Params)
	}

	// 6. What is kept from it can be removed.
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "gone", Name: "old-box", Threads: 2, DeletedAt: time.Now()}}
	st.Threads = append(st.Threads, protocol.Thread{ID: "kept", HostID: "gone"})
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("old-box") {
		t.Fatalf("deleted machine not listed: %q", tt.Texts())
	}
	if err := tt.Click("Remove history of old-box"); err != nil {
		t.Fatal(err)
	}
	if st.Modal == nil || bk.hasCall(protocol.MethodHostForgetDeleted) {
		t.Fatal("the history was removed without asking")
	}
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	if !bk.hasCall(protocol.MethodHostForgetDeleted) || len(st.DeletedMachines) != 0 || tt.HasText("Deleted machines") ||
		slices.ContainsFunc(st.Threads, func(th protocol.Thread) bool { return th.ID == "kept" }) {
		t.Fatalf("history not removed: %+v", st.DeletedMachines)
	}
}

type mockPageHubController struct {
	mu           sync.Mutex
	hubs         []state.HubProfileView
	activeID     string
	tested       []state.HubConnectParams
	added        []state.HubConnectParams
	switched     []string
	removed      []string
	peerJoinCall int
	st           *state.AppState // the app that it switches, as the real one does
}

func (m *mockPageHubController) ListHubs(context.Context) ([]state.HubProfileView, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]state.HubProfileView, len(m.hubs))
	copy(out, m.hubs)
	return out, m.activeID, nil
}

func (m *mockPageHubController) SwitchHub(_ context.Context, hubID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.switched = append(m.switched, hubID)
	m.activeID = hubID
	for i := range m.hubs {
		if m.hubs[i].Active = m.hubs[i].ID == hubID; m.hubs[i].Active {
			m.st.SetActiveHub(m.hubs[i])
			m.st.HubSwitching = false
		}
	}
	return nil
}

func (m *mockPageHubController) AddAndConnectHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.added = append(m.added, params)
	name := params.Name
	if name == "" {
		name = "prod-vps"
	}
	prof := state.HubProfileView{
		ID:       fmt.Sprintf("hub-vps-%d", len(m.added)),
		Name:     name,
		Kind:     "remote",
		Address:  params.Address,
		Hostname: "vps-01",
		Platform: "linux",
		Arch:     "amd64",
		Version:  "v0.9.0",
		Active:   params.Activate,
	}
	m.hubs = append(m.hubs, prof)
	if params.Activate {
		m.activeID = prof.ID
		for i := range m.hubs {
			m.hubs[i].Active = m.hubs[i].ID == prof.ID
		}
		m.st.SetActiveHub(prof)
		m.st.HubSwitching = false
	}
	return prof, nil
}

func (m *mockPageHubController) TestHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tested = append(m.tested, params)
	return state.HubProfileView{
		Name:     params.Name,
		Address:  params.Address,
		Hostname: "vps-01",
		Platform: "linux",
		Arch:     "amd64",
		Version:  "v0.9.0",
	}, nil
}

func (m *mockPageHubController) RemoveHub(_ context.Context, hubID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removed = append(m.removed, hubID)
	m.hubs = slices.DeleteFunc(m.hubs, func(h state.HubProfileView) bool { return h.ID == hubID })
	return nil
}

func (m *mockPageHubController) JoinCurrentHubAsPeer(_ context.Context, _ string) (protocol.Host, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peerJoinCall++
	return protocol.Host{
		ID:        "host-macbook-peer",
		Name:      "My MacBook",
		Kind:      protocol.HostKindMachine,
		Transport: protocol.HostTransportDirect,
		Status:    protocol.HostStatusOnline,
		Platform:  "darwin",
		Arch:      "arm64",
		Enabled:   true,
	}, nil
}

func newHubSettingsTester(t *testing.T) (*recordingBackend, *state.AppState, *mockPageHubController, *pages.Pages, *ui.Tester) {
	t.Helper()
	bk := newRecordingBackend()
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
	}
	localHub := state.DefaultLocalHubProfile()
	localHub.HostID = "host-macbook-peer"
	hubCtrl := &mockPageHubController{activeID: "local", hubs: []state.HubProfileView{localHub}}
	st.Hubs, hubCtrl.st = hubCtrl, st

	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() {
		shell.RootView(st, pg.RouteRenderer())
	}, 1360, 2200)
	t.Cleanup(tt.Close)
	return bk, st, hubCtrl, pg, tt
}

func TestSettingsActiveHubVPSPairingSwitchingAndRemoteProjects(t *testing.T) {
	bk, st, hubCtrl, pg, tt := newHubSettingsTester(t)
	browseCalled := false
	pg.OnBrowseFolder = func(onPick func(string)) {
		browseCalled = true
		onPick("/Users/mac/should-not-happen")
	}

	// 1. One unified Machines card lists the local machine as the active Hub.
	for _, want := range []string{"Machines", "Local machine", "Hub", "Connected", "Active hub settings"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in unified Machines card; texts=%q", want, tt.Texts())
		}
	}
	for _, absent := range []string{"Active Hub (Control Server)", "Remote computers", "Use Local machine as Hub", "Pair this MacBook as a peer", "Remove Local machine"} {
		if _, ok := tt.Find(absent); ok || tt.HasText(absent) {
			t.Fatalf("expected %q absent while local is the active Hub; texts=%q", absent, tt.Texts())
		}
	}

	// 2. Add machine (Direct / Tailscale, Pair with code): Test never redeems, Add redeems once and registers a peer.
	if err := tt.Click("Add machine"); err != nil {
		t.Fatalf("open Add machine form: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Close form") || !tt.HasText("Pair with code") {
		t.Fatalf("expected open unified Add machine form; texts=%q", tt.Texts())
	}
	if tt.HasText("SSH") {
		t.Error("the form offers SSH, which gives Nova no login")
	}
	pg.Settings.MachineDraftAddress.Set("https://vps.tailnet:28480")
	pg.Settings.MachineDraftName.Set("prod-vps")
	pg.Settings.MachineDraftPairCode.Set("NOVA-1234-5678")
	tt.Frame()

	if err := tt.Click("Test machine"); err != nil {
		t.Fatalf("click Test machine: %v", err)
	}
	tt.Frame()
	if len(hubCtrl.tested) != 1 || hubCtrl.tested[0].Address != "https://vps.tailnet:28480" || hubCtrl.tested[0].PairingCode != "NOVA-1234-5678" {
		t.Fatalf("unexpected TestHub calls: %+v", hubCtrl.tested)
	}
	if !tt.HasText("Reachable: vps-01") || len(hubCtrl.added) != 0 {
		t.Fatalf("expected inline reachable message without redeeming; added=%+v texts=%q", hubCtrl.added, tt.Texts())
	}

	// The form heading also reads "Add machine", so click the button's own text.
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add: %v", err)
	}
	tt.Frame()
	if len(hubCtrl.added) != 1 {
		t.Fatalf("expected one AddAndConnectHub call, got %+v", hubCtrl.added)
	}
	if got := hubCtrl.added[0]; got.Activate || !got.RegisterPeer || got.PairingCode != "NOVA-1234-5678" || got.Address != "https://vps.tailnet:28480" {
		t.Fatalf("expected Add to save hub + register peer without activating, got %+v", got)
	}
	if st.IsRemoteHub() || bk.hasCall(protocol.MethodHostAdd) {
		t.Fatalf("Add must not switch hubs or call host.add directly; active=%+v", st.ActiveHub)
	}
	if !tt.HasText("prod-vps") || !tt.HasText("Saved") || tt.HasText("Close form") {
		t.Fatalf("expected saved prod-vps machine row and closed form; texts=%q", tt.Texts())
	}

	// 3. Use prod-vps as Hub switches to the saved hub.
	if err := tt.Click("Use prod-vps as Hub"); err != nil {
		t.Fatalf("click Use prod-vps as Hub: %v", err)
	}
	pg.Settings.DevicesFetched = true
	tt.Frame()
	if len(hubCtrl.switched) != 1 || hubCtrl.switched[0] != "hub-vps-1" {
		t.Fatalf("expected SwitchHub(hub-vps-1), got %+v", hubCtrl.switched)
	}
	if !st.IsRemoteHub() || st.ActiveHubLabel() != "prod-vps" {
		t.Fatalf("expected active remote hub prod-vps, got %+v", st.ActiveHub)
	}
	if !tt.HasText("Hub server (vps-01)") || !tt.HasText("The machine that the hub runs on.") {
		t.Fatalf("expected Hub server heading & subtitle on remote hub; texts=%q", tt.Texts())
	}
	if tt.HasText("Enable pairing mode") || tt.HasText("Pairing mode") {
		t.Fatalf("expected pairing mode option absent when connected to remote hub; texts=%q", tt.Texts())
	}

	// 4. Pair this MacBook as a peer from the Local machine row; the peer merges onto that row.
	if err := tt.Click("Pair this MacBook as a peer"); err != nil {
		t.Fatalf("click Pair this MacBook as a peer: %v", err)
	}
	tt.Frame()
	if hubCtrl.peerJoinCall != 1 {
		t.Fatalf("expected JoinCurrentHubAsPeer called once, got %d", hubCtrl.peerJoinCall)
	}
	if _, ok := st.HostByID("host-macbook-peer"); !ok {
		t.Fatalf("expected MacBook peer host upserted into st.Hosts, got %+v", st.Hosts)
	}
	if _, separate := tt.Find("Remove My MacBook"); separate || !tt.HasText("Use Local machine as Hub") || !tt.HasText("darwin/arm64") {
		t.Fatalf("expected paired MacBook merged onto Local machine row; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Pair this MacBook as a peer"); ok {
		t.Fatalf("expected Pair as peer hidden once the MacBook is paired")
	}
	if err := tt.Click("Unpair Local machine"); err != nil {
		t.Fatalf("click Unpair Local machine: %v", err)
	}
	st.Modal.OnConfirm() // It asks first.
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	if !bk.hasCall(protocol.MethodHostRemove) {
		t.Fatalf("expected host.remove RPC call when unpairing Local machine peer")
	}
	if len(hubCtrl.removed) != 0 {
		t.Fatalf("Unpair Local machine must never call RemoveHub, got %+v", hubCtrl.removed)
	}
	if _, ok := st.HostByID("host-macbook-peer"); ok {
		t.Fatalf("expected MacBook peer removed from st.Hosts after Unpair")
	}
	if _, ok := tt.Find("Pair this MacBook as a peer"); !ok {
		t.Fatalf("expected Pair as peer restored after unpairing Local machine")
	}

	// 5. Settings -> Projects on a remote VPS hub hides Finder browse; Add
	// Project opens the unified modal, where cloning on the hub happens.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()
	if !tt.HasText("Linked Hub Repositories") {
		t.Fatalf("expected hub repositories heading on a remote VPS hub; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add Project"); err != nil {
		t.Fatalf("click Add Project: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open {
		t.Fatalf("expected AddProjectModal opened from Settings -> Projects on VPS hub")
	}
	if tt.HasText("Browse Folder...") {
		t.Fatalf("Browse Folder... must be hidden when connected to a remote VPS hub")
	}
	if browseCalled {
		t.Fatalf("OnBrowseFolder must never be invoked on remote VPS hub")
	}
	st.CloseAddProjectModal()
	tt.Frame()

	// 6. Use the Local machine as Hub again, then remove the saved VPS machine.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	pg.Settings.DevicesFetched = true
	tt.Frame()
	if err := tt.Click("Use Local machine as Hub"); err != nil {
		t.Fatalf("click Use Local machine as Hub: %v", err)
	}
	pg.Settings.DevicesFetched = true
	tt.Frame()
	if len(hubCtrl.switched) != 2 || hubCtrl.switched[1] != "local" || st.IsRemoteHub() {
		t.Fatalf("expected switch back to local hub, switched=%+v active=%+v", hubCtrl.switched, st.ActiveHub)
	}
	if err := tt.Click("Remove prod-vps"); err != nil {
		t.Fatalf("click Remove prod-vps: %v", err)
	}
	st.Modal.OnConfirm() // It asks first.
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	if len(hubCtrl.removed) != 1 || hubCtrl.removed[0] != "hub-vps-1" {
		t.Fatalf("expected RemoveHub(hub-vps-1), got %+v", hubCtrl.removed)
	}
	if _, ok := tt.Find("Remove prod-vps"); ok {
		t.Fatalf("expected prod-vps row gone after removal; texts=%q", tt.Texts())
	}
}

func TestSettingsAddMachineAndUseAsHubAndTailscalePairing(t *testing.T) {
	bk, st, hubCtrl, pg, tt := newHubSettingsTester(t)

	// Tailscale pairing with a hub controller saves the peer as a switchable hub.
	if err := tt.Click("Discover Tailscale"); err != nil {
		t.Fatalf("click Discover Tailscale: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Pair linux-box"); err != nil {
		t.Fatalf("click Pair linux-box: %v", err)
	}
	tt.Frame()
	pg.Settings.TailscalePairCodeDraft.Set("NOVA-PAIR-4242")
	tt.Frame()
	if err := tt.Click("Connect linux-box"); err != nil {
		t.Fatalf("click Connect linux-box: %v", err)
	}
	tt.Frame()
	if len(hubCtrl.added) != 1 {
		t.Fatalf("expected Tailscale pairing through AddAndConnectHub, got %+v", hubCtrl.added)
	}
	if got := hubCtrl.added[0]; got.Name != "linux-box" || got.Address != "http://linux-box.tailnet.ts.net:28480" || got.PairingCode != "NOVA-PAIR-4242" ||
		got.Transport != protocol.HostTransportTailscale || !got.RegisterPeer || got.Activate {
		t.Fatalf("unexpected Tailscale AddAndConnectHub params: %+v", got)
	}
	if bk.hasCall(protocol.MethodHostAdd) {
		t.Fatalf("expected no direct host.add when a hub controller is available")
	}
	if _, ok := tt.Find("Use linux-box as Hub"); !ok {
		t.Fatalf("expected paired Tailscale machine to be switchable; texts=%q", tt.Texts())
	}

	// Bearer-token auth with Add & use as Hub activates the new machine immediately.
	if err := tt.Click("Add machine"); err != nil {
		t.Fatalf("open Add machine form: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Bearer token"); err != nil {
		t.Fatalf("click Bearer token: %v", err)
	}
	tt.Frame()
	pg.Settings.MachineDraftAddress.Set("https://vps2.example:28480")
	pg.Settings.MachineDraftToken.Set("tok-123")
	pg.Settings.MachineDraftTokenHeader.Set("X-Nova-Token")
	tt.Frame()
	if _, ok := tt.Find("Pairing code"); ok {
		t.Fatalf("expected pairing code field hidden in Bearer token mode")
	}
	if err := tt.Click("Add & use as Hub"); err != nil {
		t.Fatalf("click Add & use as Hub: %v", err)
	}
	tt.Frame()
	if len(hubCtrl.added) != 2 {
		t.Fatalf("expected second AddAndConnectHub call, got %+v", hubCtrl.added)
	}
	if got := hubCtrl.added[1]; !got.Activate || got.RegisterPeer || got.Token != "tok-123" || got.TokenHeader != "X-Nova-Token" || got.PairingCode != "" {
		t.Fatalf("unexpected Add & use as Hub params: %+v", got)
	}
	if !st.IsRemoteHub() {
		t.Fatalf("expected remote hub active after Add & use as Hub, got %+v", st.ActiveHub)
	}

	// An unsaved peer-only machine opens the Add form prefilled instead of switching.
	st.UpsertHost(protocol.Host{ID: "peer-only", Name: "studio", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportDirect, HTTPURL: "http://studio:28480"})
	tt.Frame()
	if err := tt.Click("Use studio as Hub"); err != nil {
		t.Fatalf("click Use studio as Hub: %v", err)
	}
	tt.Frame()
	if pg.Settings.MachineDraftAddress.Peek() != "http://studio:28480" || pg.Settings.MachineDraftName.Peek() != "studio" ||
		!tt.HasText("Enter a pairing code or token to use this machine as your Hub.") {
		t.Fatalf("expected prefilled Add machine form for peer-only machine; texts=%q", tt.Texts())
	}
	if len(hubCtrl.switched) != 0 {
		t.Fatalf("peer-only machine must not call SwitchHub, got %+v", hubCtrl.switched)
	}
}

func TestThemePresetAndCustomThemeBackgroundPropagation(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()

	var (
		capturedThemeBg   s.Color
		capturedThemeSurf s.Color
		capturedPal       theme.Palette
	)
	tt := ui.NewTester(func() {
		c := ui.Current()
		shell.RootView(st, routes)
		ui.Effect(func() {
			_ = st.Track(state.DomainTheme)
			t := c.Theme()
			capturedThemeBg = t.Background
			capturedThemeSurf = t.Surface
			capturedPal = theme.Current()
		})
	}, 1440, 1000)
	t.Cleanup(tt.Close)

	// 1. Navigate to Settings -> Appearance and apply Forest Pine (emerald-pine).
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	tt.Frame()

	forest, ok := theme.FindBuiltInPreset("emerald-pine")
	if !ok {
		t.Fatal("missing emerald-pine preset")
	}
	if !tt.HasText(forest.Name) || !tt.HasText(forest.Tagline) || !tt.HasText(forest.BgHex+" · "+forest.AccentHex) {
		t.Fatalf("expected %q with tagline & hex preview in Settings -> Appearance; texts=%q", forest.Name, tt.Texts())
	}
	if tt.HasText("Explore → Themes") {
		t.Fatalf("expected no stale 'Explore → Themes' reference in Settings -> Appearance; texts=%q", tt.Texts())
	}
	if err := tt.Click("Forest Pine"); err != nil {
		t.Fatalf("click Forest Pine theme card: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Active") {
		t.Fatalf("expected Active badge on selected Forest Pine theme card; texts=%q", tt.Texts())
	}

	wantBg := s.Hex(forest.BgHex)
	wantSurf := s.Hex(forest.SurfaceHex)
	wantAcc := s.Hex(forest.AccentHex)
	lightCanvas := theme.LightPalette(s.Color{}).Canvas
	darkCanvas := theme.DarkPalette(s.Color{}).Canvas
	defaultAccent := theme.AccentByName(theme.DefaultAccentName)

	if st.BackgroundColor != wantBg || st.SurfaceColor != wantSurf || st.AccentColor != wantAcc {
		t.Fatalf("AppState theme colors = (bg=%v, surf=%v, acc=%v), want (%v, %v, %v)",
			st.BackgroundColor, st.SurfaceColor, st.AccentColor, wantBg, wantSurf, wantAcc)
	}
	if capturedThemeBg != wantBg || capturedThemeSurf != wantSurf {
		t.Fatalf("c.Theme() = (bg=%v, surf=%v), want (%v, %v)", capturedThemeBg, capturedThemeSurf, wantBg, wantSurf)
	}
	if capturedPal.Canvas != wantBg || capturedPal.Panel != wantBg || capturedPal.Surface != wantSurf || capturedPal.Card != wantSurf {
		t.Fatalf("theme.Current(c) = (canvas=%v, panel=%v, surf=%v, card=%v), want bg=%v surf=%v",
			capturedPal.Canvas, capturedPal.Panel, capturedPal.Surface, capturedPal.Card, wantBg, wantSurf)
	}

	// Verify actual rendered MainPanel pixels reflect Forest Pine's background.
	img := tt.Image()
	bgPixelHits := 0
	for y := 120; y < 900; y += 8 {
		for x := 300; x < 1400; x += 8 {
			px := img.RGBAAt(x, y)
			if px.R == wantBg.R && px.G == wantBg.G && px.B == wantBg.B {
				bgPixelHits++
			}
		}
	}
	if bgPixelHits < 20 {
		t.Fatalf("expected Forest Pine background (%v) pixels painted in MainPanel, found only %d", wantBg, bgPixelHits)
	}

	// 2. Switching from dark Forest Pine to Light mode via Settings -> Appearance clears dark background.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	tt.Frame()
	if err := tt.Click("Light"); err != nil {
		t.Fatalf("click Light appearance mode: %v", err)
	}
	tt.Frame()
	if st.DarkMode || st.ThemeMode != "light" {
		t.Fatalf("expected light mode after Settings Appearance toggle, got mode=%q dark=%v", st.ThemeMode, st.DarkMode)
	}
	if st.HasCustomThemeColors() {
		t.Fatalf("expected dark preset background/surface cleared on Light switch, got bg=%v surf=%v", st.BackgroundColor, st.SurfaceColor)
	}
	if capturedThemeBg != lightCanvas || capturedPal.Canvas != lightCanvas {
		t.Fatalf("expected clean Light canvas (%v) after switching from dark preset, got themeBg=%v canvas=%v", lightCanvas, capturedThemeBg, capturedPal.Canvas)
	}

	// 3. Settings -> Appearance -> folded Custom theme card expands inline with native ColorWell pickers.
	if tt.HasText("Custom Theme Editor") {
		t.Fatalf("expected standalone Custom Theme Editor card removed; texts=%q", tt.Texts())
	}
	if tt.HasText("Apply & Save") {
		t.Fatalf("expected Custom theme controls folded until Custom card is clicked; texts=%q", tt.Texts())
	}
	active := strings.Count(strings.Join(tt.Texts(), "\n"), "Active")
	if err := tt.Click("Custom"); err != nil {
		t.Fatalf("click Custom theme card: %v", err)
	}
	tt.Frame()
	if got := strings.Count(strings.Join(tt.Texts(), "\n"), "Active"); got != active {
		t.Fatalf("opening the editor changes the themes marked Active from %d to %d", active, got)
	}
	for _, wellLabel := range []string{"Accent color", "Background color", "Surface color"} {
		if _, ok := tt.Find(wellLabel); !ok {
			t.Fatalf("expected native ColorWell %q inside folded Custom theme panel; texts=%q", wellLabel, tt.Texts())
		}
	}
	pg.Settings.CustomThemeName.Set("Deep Ocean")
	pg.Settings.CustomThemeAccent.Set("#38bdf8")
	pg.Settings.CustomThemeBackground.Set("#0b192c")
	pg.Settings.CustomThemeSurface.Set("#12263f")
	pg.Settings.CustomThemeMode.Set(1)
	tt.Frame()

	if err := tt.Click("Apply & Save"); err != nil {
		t.Fatalf("click Custom Theme Apply & Save: %v", err)
	}
	tt.Frame()

	oceanBg := s.Hex("#0b192c")
	oceanSurf := s.Hex("#12263f")
	if st.BackgroundColor != oceanBg || st.SurfaceColor != oceanSurf {
		t.Fatalf("custom theme AppState = (bg=%v, surf=%v), want (%v, %v)", st.BackgroundColor, st.SurfaceColor, oceanBg, oceanSurf)
	}
	if capturedThemeBg != oceanBg || capturedPal.Canvas != oceanBg || capturedPal.Surface != oceanSurf || capturedPal.Card != oceanSurf {
		t.Fatalf("custom theme propagated = (themeBg=%v, canvas=%v, surf=%v, card=%v), want bg=%v surf=%v",
			capturedThemeBg, capturedPal.Canvas, capturedPal.Surface, capturedPal.Card, oceanBg, oceanSurf)
	}
	if !bk.hasCall(protocol.MethodSettingsThemeUpsert) {
		t.Fatal("expected settings.theme.upsert RPC call for custom theme")
	}

	// Clicking Glitched Dark default theme card restores the default dark canvas and accent and collapses Custom panel.
	if err := tt.Click("Glitched Dark"); err != nil {
		t.Fatalf("click Glitched Dark theme card: %v", err)
	}
	tt.Frame()
	if st.Preferences.ActiveThemeID != theme.DefaultThemePresetID || st.HasCustomThemeColors() {
		t.Fatalf("expected Glitched default restored without custom overrides, got id=%q bg=%v surf=%v", st.Preferences.ActiveThemeID, st.BackgroundColor, st.SurfaceColor)
	}
	if capturedThemeBg != darkCanvas || capturedPal.Canvas != darkCanvas || capturedPal.Accent != defaultAccent {
		t.Fatalf("expected default panel %v + %v after clicking Glitched Dark, got themeBg=%v canvas=%v accent=%v", darkCanvas, defaultAccent, capturedThemeBg, capturedPal.Canvas, capturedPal.Accent)
	}
	if pg.Settings.CustomThemeOpen.Peek() {
		t.Fatal("expected CustomThemeOpen collapsed after selecting Glitched Dark preset")
	}

	// Re-apply Forest Pine, then verify Reset to default button appears and clears custom theme overrides.
	if err := tt.Click("Forest Pine"); err != nil {
		t.Fatalf("click Forest Pine: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Reset to default") {
		t.Fatalf("expected Reset to default button while custom background is active; texts=%q", tt.Texts())
	}
	if err := tt.Click("Reset to default"); err != nil {
		t.Fatalf("click Reset to default: %v", err)
	}
	tt.Frame()
	if st.HasCustomThemeColors() {
		t.Fatalf("expected custom colors cleared after Reset to default, got bg=%v surf=%v", st.BackgroundColor, st.SurfaceColor)
	}
	if capturedThemeBg != darkCanvas || capturedPal.Canvas != darkCanvas {
		t.Fatalf("expected default dark canvas (%v) after Reset to default, got themeBg=%v canvas=%v", darkCanvas, capturedThemeBg, capturedPal.Canvas)
	}

	// 4. Restoring saved custom theme via ApplyPreferences on a fresh AppState restores bg & surface.
	restored := state.NewAppState(nil)
	restored.CustomThemes = st.CustomThemes
	restored.ApplyPreferences(protocol.AppPreferences{
		ThemeMode:     "dark",
		ActiveThemeID: "custom-deep-ocean",
	})
	if restored.BackgroundColor != oceanBg || restored.SurfaceColor != oceanSurf {
		t.Fatalf("restored custom theme via ApplyPreferences = (bg=%v, surf=%v), want (%v, %v)",
			restored.BackgroundColor, restored.SurfaceColor, oceanBg, oceanSurf)
	}
}

func TestExploreSkillsCapitalizedScopeNoClipAndSkillsShIntegration(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Skills = []protocol.Skill{
		{
			ID:          "sk-1",
			Name:        "mygo-maintenance",
			Description: "Maintain Go MyGo v0.10.0 apps cleanly",
			Scope:       "project",
			ProjectID:   "proj-1",
			SourcePath:  "/Users/developer/very/deeply/nested/workspace/repository/path/.agents/skills/mygo-maintenance/SKILL.md",
			Enabled:     true,
			Content:     "# MyGo Maintenance\n\nKeep transient UI values out of state.",
		},
	}
	bk.skills = append([]protocol.Skill(nil), st.Skills...)
	bk.skillRegistry = []protocol.SkillRegistryItem{
		{
			ID:          "reg-1",
			Source:      "vercel-labs/agent-skills",
			SkillID:     "react-best-practices",
			Name:        "React Best Practices",
			Description: "Modern React patterns and performance checklist.",
			Installs:    4200,
			URL:         "https://skills.sh/vercel-labs/agent-skills/react-best-practices",
		},
	}
	bk.skillUpdateInfos = []protocol.SkillUpdateInfo{
		{
			Name:            "mygo-maintenance",
			Source:          "egoist/mygo-skills",
			SkillID:         "sk-1",
			Scope:           "global", // where the test has moved it
			InstalledCommit: "abc1234",
			LatestCommit:    "def5678",
			UpdateAvailable: true,
		},
	}

	pg := newTestPages()
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteExplore})
	pg.Explore.ActiveTab = 0

	// Use a tighter 1024px window width to verify Disable button is NEVER clipped.
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1024, 900)
	t.Cleanup(tt.Close)
	tt.Frame()

	// 1. Capitalized scope label and badge; no lowercase "Scope: project".
	if !tt.HasText("Scope: Project") {
		t.Fatalf("expected capitalized trigger 'Scope: Project'; texts=%q", tt.Texts())
	}
	if tt.HasText("Scope: project") {
		t.Fatalf("expected no lowercase 'Scope: project'; texts=%q", tt.Texts())
	}

	// 2. Disable button must remain completely inside the 1024px viewport with margin.
	disableRect, ok := tt.Find("Disable")
	if !ok {
		t.Fatalf("expected Disable button visible; texts=%q", tt.Texts())
	}
	if disableRect.W <= 0 || disableRect.X+disableRect.W > 1024-12 {
		t.Fatalf("expected Disable button unclipped inside viewport (<=1012), got rect=%+v", disableRect)
	}

	// 3. Open Scope dropdown -> verify capitalized options Project / Global / Drive and pick Global.
	if err := tt.Click("Scope: Project"); err != nil {
		t.Fatalf("click Scope: Project: %v", err)
	}
	tt.Frame()
	for _, wantOpt := range []string{"Project", "Global", "Drive"} {
		if !tt.HasText(wantOpt) {
			t.Fatalf("expected capitalized scope option %q in dropdown; texts=%q", wantOpt, tt.Texts())
		}
	}
	if err := tt.Click("Global"); err != nil {
		t.Fatalf("click Global scope option: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Scope: Global") {
		t.Fatalf("expected trigger updated to 'Scope: Global'; texts=%q", tt.Texts())
	}
	if !bk.hasCall(protocol.MethodSkillSave) {
		t.Fatalf("expected skill.save RPC call after changing scope")
	}

	// 4. Toggle Auto-update skills switch -> persists via UpdateSettings.
	beforePrefs := len(bk.updateSettings)
	if err := tt.Click("Toggle Auto-update skills"); err != nil {
		t.Fatalf("click Toggle Auto-update skills switch: %v", err)
	}
	tt.Frame()
	if !st.Preferences.AutoUpdateSkills || len(bk.updateSettings) <= beforePrefs {
		t.Fatalf("expected AutoUpdateSkills=true persisted, pref=%v calls=%d", st.Preferences.AutoUpdateSkills, len(bk.updateSettings))
	}

	// 5. Click Check updates -> shows Update available badge & Update all button -> Update calls SkillUpdate.
	if err := tt.Click("Check updates"); err != nil {
		t.Fatalf("click Check updates: %v", err)
	}
	tt.Frame()
	if len(bk.skillChecks) != 1 {
		t.Fatalf("expected 1 SkillCheckUpdates call, got %d", len(bk.skillChecks))
	}
	if !tt.HasText("Update available") || !tt.HasText("Update all (1)") {
		t.Fatalf("expected 'Update available' and 'Update all (1)' after check; texts=%q", tt.Texts())
	}
	if err := tt.Click("Update all"); err != nil {
		t.Fatalf("click Update all: %v", err)
	}
	tt.Frame()
	if len(bk.skillUpdates) != 1 || len(bk.skillUpdates[0].Names) != 1 || bk.skillUpdates[0].Names[0] != "mygo-maintenance" {
		t.Fatalf("unexpected SkillUpdate calls: %+v", bk.skillUpdates)
	}
	if tt.HasText("Update available") {
		t.Fatalf("expected Update available badge cleared after update; texts=%q", tt.Texts())
	}

	// 6. Switch to skills.sh Directory -> auto-loads popular skills -> search -> install -> direct URL install.
	if err := tt.Click("skills.sh Directory"); err != nil {
		t.Fatalf("click skills.sh Directory: %v", err)
	}
	tt.Frame()
	if len(bk.skillSearches) != 1 || bk.skillSearches[0].Query != "" || bk.skillSearches[0].Limit != 24 {
		t.Fatalf("expected auto-load SkillSearch with empty query, got %+v", bk.skillSearches)
	}
	if !tt.HasText("React Best Practices") || !tt.HasText("vercel-labs/agent-skills") || !tt.HasText("4.2K installs") {
		t.Fatalf("expected skills.sh result card details; texts=%q", tt.Texts())
	}

	pg.Explore.RegistryQuery.Set("react")
	tt.Frame()
	if err := tt.Click("Search"); err != nil {
		t.Fatalf("click Search: %v", err)
	}
	tt.Frame()
	if len(bk.skillSearches) != 2 || bk.skillSearches[1].Query != "react" {
		t.Fatalf("expected SkillSearch(react), got %+v", bk.skillSearches)
	}

	if err := tt.Click("Install React Best Practices"); err != nil {
		t.Fatalf("click Install React Best Practices: %v", err)
	}
	tt.Frame()
	if len(bk.skillInstalls) != 1 || bk.skillInstalls[0].Source != "vercel-labs/agent-skills" || bk.skillInstalls[0].Scope != "global" {
		t.Fatalf("unexpected SkillInstall params: %+v", bk.skillInstalls)
	}
	if !tt.HasText("Installed") {
		t.Fatalf("expected Installed badge after install; texts=%q", tt.Texts())
	}

	// 7. Direct install via skills.sh URL.
	pg.Explore.RegistryQuery.Set("https://skills.sh/acme/tools/lint-guard")
	tt.Frame()
	if err := tt.Click("Direct install"); err != nil {
		t.Fatalf("click Direct install: %v", err)
	}
	tt.Frame()
	if len(bk.skillInstalls) != 2 || bk.skillInstalls[1].SourceURL != "https://skills.sh/acme/tools/lint-guard" {
		t.Fatalf("expected direct URL SkillInstall, got %+v", bk.skillInstalls)
	}
}

func TestSettingsWindCompactBeforeExpireCLIUpdatesAndLabProviders(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Providers = append(st.Providers, protocol.ProviderInfo{
		ID:            "antigravity",
		Name:          "Antigravity",
		BinaryPath:    "/usr/local/bin/agy",
		Version:       "0.8.0",
		Available:     true,
		Authenticated: true,
		DefaultModel:  "gemini-2.5-pro",
	})
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)

	// 1. Appearance: Unified Background mode (Wind default, Color, Aurora, Dot Grid, Starfield, Image + browse/opacity; no "New wind" reseed button).
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	tt.Frame()
	for _, want := range []string{"Background", "Wind", "Color", "Aurora", "Dot Grid", "Starfield", "Image"} {
		if !tt.HasText(want) {
			t.Fatalf("expected unified Background mode option %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("New wind") {
		t.Fatalf("expected no New wind reseed button in Appearance; texts=%q", tt.Texts())
	}
	if got := st.ActiveBackgroundMode(); got != theme.BgEffectWind {
		t.Fatalf("expected default background mode %q, got %q", theme.BgEffectWind, got)
	}
	beforeSettings := len(bk.updateSettings)
	if err := tt.Click("Aurora"); err != nil {
		t.Fatalf("click Aurora background mode: %v", err)
	}
	tt.Frame()
	if st.Preferences.BackgroundMode != theme.BgEffectAurora || st.Preferences.WindBackground || len(bk.updateSettings) <= beforeSettings {
		t.Fatalf("expected Aurora background persisted, mode=%q wind=%v calls=%d", st.Preferences.BackgroundMode, st.Preferences.WindBackground, len(bk.updateSettings))
	}

	origPick := pages.OnPickBackgroundImage
	t.Cleanup(func() { pages.OnPickBackgroundImage = origPick })
	pages.OnPickBackgroundImage = func(cb func(path string)) {
		cb("/tmp/custom-wallpaper.png")
	}
	if err := tt.Click("Image"); err != nil {
		t.Fatalf("click Image background mode: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Browse…") || !tt.HasText("Opacity") {
		t.Fatalf("expected Image background browse + opacity controls; texts=%q", tt.Texts())
	}
	if err := tt.Click("Browse…"); err != nil {
		t.Fatalf("click Browse…: %v", err)
	}
	tt.Frame()
	if st.Preferences.BackgroundImage != "/tmp/custom-wallpaper.png" {
		t.Fatalf("expected BackgroundImage set via browse callback, got %q", st.Preferences.BackgroundImage)
	}

	if err := tt.Click("Wind"); err != nil {
		t.Fatalf("click Wind background mode: %v", err)
	}
	tt.Frame()
	if st.Preferences.BackgroundMode != theme.BgEffectWind || !st.Preferences.WindBackground {
		t.Fatalf("expected Wind background restored, mode=%q wind=%v", st.Preferences.BackgroundMode, st.Preferences.WindBackground)
	}

	// 2. General: Compact before cache expires + Check for CLI updates + Check now.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if !tt.HasText("Compact before cache expires") || !tt.HasText("Check for CLI updates") || !tt.HasText("Check now") {
		t.Fatalf("expected Compact before cache expires & CLI update settings; texts=%q", tt.Texts())
	}
	if !st.Preferences.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpireEnabled default true")
	}
	if err := tt.Click("Toggle Compact before cache expires"); err != nil {
		t.Fatalf("click Toggle Compact before cache expires: %v", err)
	}
	tt.Frame()
	if st.Preferences.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpire toggled to false")
	}

	// Check now when all up to date -> toast "All CLIs up to date", popup remains closed.
	bk.cliUpdates = []protocol.CLIUpdateStatus{
		{HostID: "local", HostName: "Local Mac", Provider: "claude", Installed: "1.4.0", Latest: "1.4.0", Available: false, Checked: time.Now()},
	}
	if err := tt.Click("Check now"); err != nil {
		t.Fatalf("click Check now (up to date): %v", err)
	}
	tt.Frame()
	if len(bk.cliChecks) != 1 || !bk.cliChecks[0].Force {
		t.Fatalf("expected CheckCLIUpdates(Force: true), got %+v", bk.cliChecks)
	}
	if st.ShowCLIUpdatePopup {
		t.Fatalf("expected ShowCLIUpdatePopup=false when all CLIs up to date")
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "All CLIs up to date" {
		t.Fatalf("expected 'All CLIs up to date' toast, got %+v", st.Toasts)
	}

	// Check now when outdated -> updates st.CLIUpdates and pushes a quiet toast without flashing a blocking modal!
	bk.cliUpdates = []protocol.CLIUpdateStatus{
		{HostID: "local", HostName: "Local Mac", Provider: "claude", Installed: "1.4.0", Latest: "1.5.0", Available: true, Checked: time.Now()},
		{HostID: "local", HostName: "Local Mac", Provider: "codex", Installed: "0.42.0", Latest: "0.42.0", Available: false, Checked: time.Now()},
	}
	if err := tt.Click("Check now"); err != nil {
		t.Fatalf("click Check now (outdated): %v", err)
	}
	tt.Frame()
	if st.ShowCLIUpdatePopup {
		t.Fatalf("expected ShowCLIUpdatePopup=false (quiet top-bar icon instead of blocking modal)")
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatalf("expected HasUndismissedCLIUpdates()=true when outdated CLI found")
	}
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "CLI updates available" {
		t.Fatalf("expected quiet 'CLI updates available' toast, got %+v", st.Toasts)
	}

	// 3. Providers section: Anthropic / OpenAI / Antigravity headings + inline version & update badges.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	for _, want := range []string{"Anthropic", "OpenAI", "Antigravity", "v1.4.0", "Update v1.5.0", "Up to date"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Providers settings; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Claude Code") {
		t.Fatalf("expected 'Claude Code' heading replaced by LabName; texts=%q", tt.Texts())
	}
}

func TestSettingsInstructionsCaptainAndCrewPromptEditing(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 3200) // Tall enough for both cards in Edit mode with any font.
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "instructions"})
	tt.Frame()

	for _, want := range []string{"Captain & Crew prompts", "Captain prompt", "Crew prompt", "Default"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Settings -> Instructions; texts=%q", want, tt.Texts())
		}
	}
	if pg.Settings.CaptainPromptDraft.Peek() != protocol.DefaultCaptainRolePrompt {
		t.Fatalf("expected default CaptainPromptDraft loaded, got %q", pg.Settings.CaptainPromptDraft.Peek())
	}
	if pg.Settings.CrewPromptDraft.Peek() != protocol.DefaultCrewRolePrompt {
		t.Fatalf("expected default CrewPromptDraft loaded, got %q", pg.Settings.CrewPromptDraft.Peek())
	}

	// Default mode is rendered Markdown Preview (no raw "## " heading syntax, no TextArea yet).
	if pg.Settings.CaptainPromptMode.Peek() != 0 || pg.Settings.CrewPromptMode.Peek() != 0 {
		t.Fatalf("expected Preview mode (0) by default, got cap=%d crew=%d", pg.Settings.CaptainPromptMode.Peek(), pg.Settings.CrewPromptMode.Peek())
	}
	capToggle, ok := tt.AccessNamed("Captain prompt view mode")
	if !ok {
		t.Fatalf("expected Captain prompt view mode segmented control")
	}
	crewToggle, ok := tt.AccessNamed("Crew prompt view mode")
	if !ok {
		t.Fatalf("expected Crew prompt view mode segmented control")
	}
	for _, want := range []string{"Captain Orchestration Role", "Crew Worker Role"} {
		if !tt.HasText(want) {
			t.Fatalf("expected rendered Markdown heading %q in default Preview mode; texts=%q", want, tt.Texts())
		}
	}
	for _, raw := range []string{"## Captain Orchestration Role", "## Crew Worker Role"} {
		if tt.HasText(raw) {
			t.Fatalf("expected raw Markdown syntax %q not rendered in default Preview mode; texts=%q", raw, tt.Texts())
		}
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Captain prompt"); ok {
		t.Fatalf("expected Captain prompt TextArea hidden in Preview mode")
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Crew prompt"); ok {
		t.Fatalf("expected Crew prompt TextArea hidden in Preview mode")
	}

	// Switch both Captain and Crew cards to Edit mode via their segmented toggles.
	tt.ClickAt(ui.Point{X: capToggle.Bounds.X + capToggle.Bounds.W*0.75, Y: capToggle.Bounds.Y + capToggle.Bounds.H*0.5})
	tt.Frame()
	if pg.Settings.CaptainPromptMode.Peek() != 1 {
		t.Fatalf("expected CaptainPromptMode=1 (Edit) after clicking Edit segment, got %d", pg.Settings.CaptainPromptMode.Peek())
	}
	crewToggle, ok = tt.AccessNamed("Crew prompt view mode")
	if !ok {
		t.Fatalf("expected Crew prompt view mode segmented control after Captain switch")
	}
	tt.ClickAt(ui.Point{X: crewToggle.Bounds.X + crewToggle.Bounds.W*0.75, Y: crewToggle.Bounds.Y + crewToggle.Bounds.H*0.5})
	tt.Frame()
	if pg.Settings.CrewPromptMode.Peek() != 1 {
		t.Fatalf("expected CrewPromptMode=1 (Edit) after clicking Edit segment, got %d", pg.Settings.CrewPromptMode.Peek())
	}

	// Edit mode exposes both TextAreas AND live Markdown previews below them.
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Captain prompt"); !ok {
		t.Fatalf("expected Captain prompt TextArea exposed in Edit mode")
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Crew prompt"); !ok {
		t.Fatalf("expected Crew prompt TextArea exposed in Edit mode")
	}
	if !tt.HasText("Live Preview") {
		t.Fatalf("expected Live Preview heading in Edit mode; texts=%q", tt.Texts())
	}

	// Save custom Markdown Captain & Crew prompts and verify live preview + UpdateSettings persistence.
	pg.Settings.CaptainPromptDraft.Set("## Custom Captain Policy\nDelegate **aggressively**.")
	pg.Settings.CrewPromptDraft.Set("## Custom Crew Policy\nVerify **every build**.")
	tt.Frame()
	for _, want := range []string{"Custom Captain Policy", "Custom Crew Policy"} {
		if !tt.HasText(want) {
			t.Fatalf("expected live Markdown preview heading %q in Edit mode; texts=%q", want, tt.Texts())
		}
	}
	if err := tt.Click("Save Captain prompt"); err != nil {
		t.Fatalf("click Save Captain prompt: %v", err)
	}
	if err := tt.Click("Save Crew prompt"); err != nil {
		t.Fatalf("click Save Crew prompt: %v", err)
	}
	tt.Frame()
	if st.Preferences.CaptainPrompt != "## Custom Captain Policy\nDelegate **aggressively**." {
		t.Fatalf("expected CaptainPrompt saved, got %q", st.Preferences.CaptainPrompt)
	}
	if st.Preferences.CrewPrompt != "## Custom Crew Policy\nVerify **every build**." {
		t.Fatalf("expected CrewPrompt saved, got %q", st.Preferences.CrewPrompt)
	}
	if !tt.HasText("Custom") {
		t.Fatalf("expected Custom badge after saving prompt overrides; texts=%q", tt.Texts())
	}
	bk.mu.Lock()
	savedCount := len(bk.updateSettings)
	var lastSaved protocol.AppPreferences
	if savedCount > 0 {
		lastSaved = bk.updateSettings[savedCount-1]
	}
	bk.mu.Unlock()
	if savedCount < 2 || lastSaved.CaptainPrompt != st.Preferences.CaptainPrompt || lastSaved.CrewPrompt != st.Preferences.CrewPrompt {
		t.Fatalf("expected UpdateSettings called with saved prompts, count=%d last=%+v", savedCount, lastSaved)
	}

	// Switch back to Preview mode and verify rendered Markdown without TextArea.
	capToggle, _ = tt.AccessNamed("Captain prompt view mode")
	tt.ClickAt(ui.Point{X: capToggle.Bounds.X + capToggle.Bounds.W*0.25, Y: capToggle.Bounds.Y + capToggle.Bounds.H*0.5})
	tt.Frame()
	if pg.Settings.CaptainPromptMode.Peek() != 0 {
		t.Fatalf("expected CaptainPromptMode=0 (Preview) after clicking Preview segment, got %d", pg.Settings.CaptainPromptMode.Peek())
	}
	if _, ok := tt.AccessByRole(ui.RoleTextField, "Captain prompt"); ok {
		t.Fatalf("expected Captain prompt TextArea hidden after switching back to Preview")
	}
	if !tt.HasText("Custom Captain Policy") {
		t.Fatalf("expected rendered custom Captain Markdown in Preview mode; texts=%q", tt.Texts())
	}

	// Reset both back to defaults (works in both Preview and Edit modes).
	if err := tt.Click("Reset Captain prompt to default"); err != nil {
		t.Fatalf("click Reset Captain prompt to default: %v", err)
	}
	if err := tt.Click("Reset Crew prompt to default"); err != nil {
		t.Fatalf("click Reset Crew prompt to default: %v", err)
	}
	tt.Frame()
	if st.Preferences.CaptainPrompt != "" || st.Preferences.CrewPrompt != "" {
		t.Fatalf("expected prompt overrides cleared on reset, got cap=%q crew=%q", st.Preferences.CaptainPrompt, st.Preferences.CrewPrompt)
	}
	if pg.Settings.CaptainPromptDraft.Peek() != protocol.DefaultCaptainRolePrompt || pg.Settings.CrewPromptDraft.Peek() != protocol.DefaultCrewRolePrompt {
		t.Fatalf("expected drafts restored to defaults after reset")
	}
	bk.mu.Lock()
	resetCount := len(bk.updateSettings)
	var lastReset protocol.AppPreferences
	if resetCount > 0 {
		lastReset = bk.updateSettings[resetCount-1]
	}
	bk.mu.Unlock()
	if resetCount <= savedCount || lastReset.CaptainPrompt != "" || lastReset.CrewPrompt != "" {
		t.Fatalf("expected UpdateSettings called with cleared prompts on reset, count=%d last=%+v", resetCount, lastReset)
	}
}

func TestNewSandboxUsesProviderSizes(t *testing.T) {
	bk := newRecordingBackend()
	st := state.NewAppState(bk)
	st.DaemonInfo = &protocol.DaemonInfo{Capabilities: []string{"sandbox"}}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Credentials: protocol.SandboxCredentialStatus{Configured: true},
			Capabilities: protocol.SandboxCapabilities{Sizes: []protocol.SandboxSizeSpec{{ID: "regular", Default: true}, {ID: "fast"}}}},
		{ID: protocol.SandboxProviderDocker, Credentials: protocol.SandboxCredentialStatus{Configured: true},
			Capabilities: protocol.SandboxCapabilities{Sizes: []protocol.SandboxSizeSpec{{ID: "tiny"}, {ID: "normal", Default: true}}}},
	}
	st.Preferences.SandboxDefaultSizes = map[protocol.SandboxProviderID]string{protocol.SandboxProviderBoat: "retired"}
	pg := pages.NewPages()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1440, 2200)
	t.Cleanup(tt.Close)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if tt.HasText("Default size") {
		t.Error("old hub offers sizes but cannot save a default")
	}
	st.DaemonInfo.Capabilities = append(st.DaemonInfo.Capabilities, protocol.CapabilitySandboxDefaultSizes)
	st.Touch(state.DomainData)
	tt.Frame()
	click("tiny")
	patches := bk.callsFor(protocol.MethodSettingsUpdate)
	if len(patches) != 1 || string(patches[0].Params.(protocol.SettingsUpdateParams).Patch) != `{"sandboxDefaultSizes":{"docker":"tiny"}}` {
		t.Errorf("expected just the Docker size, got %+v", patches)
	}
	click("New sandbox")
	checkForm := func(want string, choices ...string) {
		t.Helper()
		group, ok := tt.AccessNamed("Sandbox size")
		if !ok {
			t.Fatal("missing sandbox size picker")
		}
		var got []string
		var selected string
		for _, a := range tt.AccessAll() {
			if a.ParentID == group.ID && a.Role == ui.RoleRadio {
				got = append(got, a.Name)
				if a.Checked {
					selected = a.Name
				}
			}
		}
		if selected != want || !slices.Equal(got, choices) {
			t.Fatalf("selected %q of %v, want %q of %v", selected, got, want, choices)
		}
	}
	checkForm("regular", "regular", "fast")
	click("Docker")
	checkForm("tiny", "tiny", "normal")
	// Choose a size just for this sandbox. A preferences refresh must keep it.
	size, _ := tt.Find("Sandbox size")
	tt.ClickAt(ui.Point{X: size.X + size.W*0.75, Y: size.Center().Y})
	tt.Frame()
	st.Touch(state.DomainData)
	tt.Frame()
	checkForm("normal", "tiny", "normal")
	click("Create sandbox")
	calls := bk.callsFor(protocol.MethodSandboxCreate)
	if len(calls) != 1 || calls[0].Params.(protocol.SandboxCreateParams).Size != "normal" {
		t.Fatalf("sandbox.create calls = %+v", calls)
	}
	click("New sandbox")
	checkForm("tiny", "tiny", "normal")
	// The shown size is a suggestion. The hub may have a newer preference.
	click("Create sandbox")
	calls = bk.callsFor(protocol.MethodSandboxCreate)
	if len(calls) != 2 || calls[1].Params.(protocol.SandboxCreateParams).Size != "" {
		t.Fatalf("untouched form sent a size: %+v", calls)
	}
	click("normal")
	patches = bk.callsFor(protocol.MethodSettingsUpdate)
	if len(patches) != 2 || string(patches[1].Params.(protocol.SettingsUpdateParams).Patch) != `{"sandboxDefaultSizes":{"docker":""}}` {
		t.Errorf("expected only the Docker default to be cleared, got %+v", patches)
	}
}

func TestManagedSandboxesOnlyConfiguredProvidersInNewForm(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	pg.Settings.DevicesFetched = true
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 2200)
	t.Cleanup(tt.Close)

	// No providers configured yet -> Create new sandbox prompts user to configure one first.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	pg.Settings.ShowNewSandbox.Set(true)
	tt.Frame()
	if !tt.HasText("Configure a sandbox provider above first.") {
		t.Fatalf("expected empty configured-provider guidance; texts=%q", tt.Texts())
	}

	// Configure only Docker -> form only exposes Docker.
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker / OrbStack", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("Configure a sandbox provider above first.") {
		t.Fatalf("expected Create new sandbox form once providers are configured; texts=%q", tt.Texts())
	}
	if err := tt.Click("Create sandbox"); err != nil {
		t.Fatalf("click Create sandbox: %v", err)
	}
	tt.Frame()
	createCalls := bk.callsFor(protocol.MethodSandboxCreate)
	if len(createCalls) == 0 {
		t.Fatalf("expected sandbox.create RPC call")
	}
	gotProv := createCalls[0].Params.(protocol.SandboxCreateParams).ProviderID
	if gotProv != protocol.SandboxProviderDocker {
		t.Fatalf("expected first configured provider Docker, got %q", gotProv)
	}
}

func TestSettingsProjectsAddProjectOpensModal(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1200)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()

	if tt.HasText("+ Add Project") || tt.HasText("Clone Git URL") {
		t.Fatalf("expected one Add Project button and no inline add form; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add Project"); err != nil {
		t.Fatalf("click Add Project in Settings -> Projects: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal opened from Settings -> Projects, got %+v", st.AddProjectModal)
	}

	// The modal reports the new project (already upserted by the modal):
	// Settings keeps one copy and opens its detail view.
	created := protocol.Project{ID: "proj-new", Name: "fresh-app", RootPath: "/Users/dev/fresh-app"}
	st.UpsertProject(created)
	cb := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	cb(created)
	tt.Frame()
	n := 0
	for _, pr := range st.Projects {
		if pr.ID == "proj-new" {
			n++
		}
	}
	if n != 1 || pg.Settings.SelectedProjectID.Peek() != "proj-new" || !tt.HasText("Setup scripts") {
		t.Fatalf("expected new project once and opened, got count=%d selected=%q", n, pg.Settings.SelectedProjectID.Peek())
	}
}

func TestSettingsPromptSuggestionsToggleAndSearch(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)

	// 1. General section shows "Suggest next prompt" row, defaults to enabled (true),
	//    and toggling persists PromptSuggestions via UpdateSettings.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()

	if !tt.HasText("Suggest next prompt") {
		t.Fatalf("expected 'Suggest next prompt' setting row in General; texts=%q", tt.Texts())
	}
	if !strings.Contains(strings.Join(tt.Texts(), " "), "Press Tab to fill, Esc to dismiss.") {
		t.Error("the desktop's setting doesn't name the keys")
	}
	if !st.Preferences.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestionsEnabled default true")
	}

	beforeCalls := len(bk.updateSettings)
	if err := tt.Click("Toggle Suggest next prompt"); err != nil {
		t.Fatalf("click Toggle Suggest next prompt (disable): %v", err)
	}
	tt.Frame()

	if st.Preferences.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestions toggled to false")
	}
	if len(bk.updateSettings) <= beforeCalls {
		t.Fatalf("expected UpdateSettings called on toggle, before=%d after=%d", beforeCalls, len(bk.updateSettings))
	}
	last := bk.updateSettings[len(bk.updateSettings)-1]
	if last.PromptSuggestions == nil || *last.PromptSuggestions {
		t.Fatalf("expected persisted PromptSuggestions=false, got %+v", last.PromptSuggestions)
	}

	// Toggle back on.
	if err := tt.Click("Toggle Suggest next prompt"); err != nil {
		t.Fatalf("click Toggle Suggest next prompt (re-enable): %v", err)
	}
	tt.Frame()
	if !st.Preferences.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestions toggled back to true")
	}
	last = bk.updateSettings[len(bk.updateSettings)-1]
	if last.PromptSuggestions == nil || !*last.PromptSuggestions {
		t.Fatalf("expected persisted PromptSuggestions=true, got %+v", last.PromptSuggestions)
	}

	// 2. Settings sidebar search for "predict" surfaces "Suggest next prompt" and jumps to gen-prompt-suggestions.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	st.Sidebar.SettingsSearch = "predict"
	st.Touch(state.DomainSidebar)
	tt.Frame()

	if !tt.HasText("Suggest next prompt") {
		t.Fatalf("expected 'Suggest next prompt' in Settings search results for 'predict'; texts=%q", tt.Texts())
	}
	if err := tt.Click("Suggest next prompt"); err != nil {
		t.Fatalf("click 'Suggest next prompt' search result: %v", err)
	}
	tt.Frame()

	route := st.ActiveRoute()
	if route.Kind != state.RouteSettings || route.Section != "general" || route.SubPath != "gen-prompt-suggestions" {
		t.Fatalf("expected navigation to general/gen-prompt-suggestions, got %+v", route)
	}
}

func TestManagedSandboxesLinkedCaptainLifecycleUI(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	pg.Settings.DevicesFetched = true

	const linkedHostID = "sbx_docker_linked-1"
	const freeHostID = "sbx_docker_free-2"
	const capID = "cap-linked-ui-1"

	st.Hosts = append(st.Hosts,
		protocol.Host{
			ID:     linkedHostID,
			Name:   "captain-box",
			Kind:   protocol.HostKindSandbox,
			Status: protocol.HostStatusOnline,
			Sandbox: &protocol.HostSandboxMeta{
				ProviderID:   protocol.SandboxProviderDocker,
				SandboxID:    "sb-linked-1",
				SandboxState: "running",
			},
		},
		protocol.Host{
			ID:     freeHostID,
			Name:   "standalone-box",
			Kind:   protocol.HostKindSandbox,
			Status: protocol.HostStatusOnline,
			Sandbox: &protocol.HostSandboxMeta{
				ProviderID:   protocol.SandboxProviderDocker,
				SandboxID:    "sb-free-2",
				SandboxState: "running",
			},
		},
	)
	st.Sandboxes = []protocol.SandboxInstance{
		{
			ID:         "sb-linked-1",
			ProviderID: protocol.SandboxProviderDocker,
			HostID:     linkedHostID,
			Name:       "captain-box",
			State:      "running",
		},
		{
			ID:         "sb-free-2",
			ProviderID: protocol.SandboxProviderDocker,
			HostID:     freeHostID,
			Name:       "standalone-box",
			State:      "running",
		},
	}
	st.UpsertThread(protocol.Thread{
		ID:     capID,
		Kind:   protocol.ThreadKindCaptain,
		HostID: linkedHostID,
		Title:  "Atlas Captain",
		Status: protocol.ThreadStatusIdle,
	})

	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 2200)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt.Frame()

	// Linked sandbox shows the clickable Captain badge and Open Captain button.
	if !tt.HasText("✦ Captain: Atlas Captain") {
		t.Fatalf("expected linked Captain badge on sandbox card; texts=%q", tt.Texts())
	}
	if !tt.HasText("Open Captain") {
		t.Fatalf("expected Open Captain button on linked sandbox card; texts=%q", tt.Texts())
	}

	// Clicking disabled Delete on linked sandbox MUST NOT invoke sandbox.delete or remove it.
	_ = tt.Click("Delete captain-box")
	tt.Frame()
	if len(bk.callsFor(protocol.MethodSandboxDelete)) != 0 {
		t.Fatalf("expected disabled Delete button on linked sandbox not to call sandbox.delete, got %+v", bk.callsFor(protocol.MethodSandboxDelete))
	}
	if len(st.Sandboxes) != 2 {
		t.Fatalf("expected linked sandbox to remain in state, got %+v", st.Sandboxes)
	}

	// Clicking Open Captain opens the Captain thread.
	if err := tt.Click("Open Captain Atlas Captain"); err != nil {
		t.Fatalf("click Open Captain Atlas Captain: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != capID {
		t.Fatalf("expected Open Captain to navigate to thread %s, got %+v", capID, got)
	}

	// Unlinked sandbox still allows Delete.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt.Frame()
	if err := tt.Click("Delete standalone-box"); err != nil {
		t.Fatalf("click Delete standalone-box: %v", err)
	}
	st.Modal.OnConfirm() // It asks first.
	st.Modal = nil
	st.Touch(state.DomainModal)
	tt.Frame()
	delCalls := bk.callsFor(protocol.MethodSandboxDelete)
	if len(delCalls) != 1 {
		t.Fatalf("expected 1 sandbox.delete call for unlinked sandbox, got %d", len(delCalls))
	}
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].ID != "sb-linked-1" {
		t.Fatalf("expected only linked sandbox to remain after deleting standalone-box, got %+v", st.Sandboxes)
	}
}

func TestUnifiedDriveTabsLegacyRoutesAndSettingsThemes(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.MCPServers[0].Tools = []protocol.MCPTool{
		{Name: "read_file", Description: "Read a file from disk"},
	}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)

	// 1. Drive opens on Files tab and switches cleanly via tab clicks without being overwritten on subsequent frames.
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()
	if !tt.HasText("Files") || !tt.HasText("Memory (1)") || !tt.HasText("Skills (1)") || !tt.HasText("MCP Servers (1)") {
		t.Fatalf("expected 4 Drive top-level tabs; texts=%q", tt.Texts())
	}
	if !tt.HasText("Volume History") {
		t.Fatalf("expected Drive Files UI on initial Files tab; texts=%q", tt.Texts())
	}

	// Switch to Memory tab via manual click -> stays on Memory across extra frames.
	if err := tt.Click("Memory (1)"); err != nil {
		t.Fatalf("click Drive Memory tab: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Go & MyGo Coding Style") || !tt.HasText("New Topic") {
		t.Fatalf("expected Memory UI inside Drive Memory tab; texts=%q", tt.Texts())
	}

	// Memory create, edit, save, forget, show forgotten, restore inside Drive.
	if err := tt.Click("New Topic"); err != nil {
		t.Fatalf("click Memory New Topic: %v", err)
	}
	tt.Frame()
	draft := pg.Memory.Draft(st, st.MemoryTopics[0])
	draft.Title.Set("Drive Memory Topic")
	draft.Body.Set("## Synced Notes\n\n- Stored in Drive")
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Memory Save: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodMemorySave) {
		t.Fatalf("expected memory.save RPC from Drive -> Memory")
	}
	if err := tt.Click("Forget"); err != nil {
		t.Fatalf("click Memory Forget: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodMemoryForget) {
		t.Fatalf("expected memory.forget RPC from Drive -> Memory")
	}
	if err := tt.Click("Undo / Restore"); err != nil {
		t.Fatalf("click Memory Undo / Restore: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodMemoryRestore) {
		t.Fatalf("expected memory.restore RPC from Drive -> Memory")
	}

	// Switch to Skills tab via manual click -> shows Skills features.
	if err := tt.Click("Skills (1)"); err != nil {
		t.Fatalf("click Drive Skills tab: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText("mygo-maintenance") || !tt.HasText("skills.sh Directory") || !tt.HasText("Auto-update skills") {
		t.Fatalf("expected full Skills UI inside Drive Skills tab; texts=%q", tt.Texts())
	}

	// Switch to MCP Servers tab via manual click -> unified Add Local MCP Server + configured servers + starter templates, no Manage in Settings.
	if err := tt.Click("MCP Servers (1)"); err != nil {
		t.Fatalf("click Drive MCP Servers tab: %v", err)
	}
	tt.Frame()
	tt.Frame()
	for _, want := range []string{"Add Local MCP Server", "Configured local MCP servers", "read_file", "Probe", "Delete", "Starter local MCP templates", "Filesystem", "GitHub", "Playwright", "PostgreSQL", "Add & Probe"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in unified Drive -> MCP Servers tab; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Manage in Settings") {
		t.Fatalf("expected 'Manage in Settings' button removed from Drive -> MCP Servers; texts=%q", tt.Texts())
	}

	// Custom Add Local MCP Server calls mcp.upsert and updates server list.
	pg.Explore.MCPDraftName.Set("local-docs")
	pg.Explore.MCPDraftTransport.Set(0)
	pg.Explore.MCPDraftCommand.Set("npx")
	pg.Explore.MCPDraftArgs.Set("-y @example/docs-mcp")
	tt.Frame()
	if err := tt.Click("Add MCP Server"); err != nil {
		t.Fatalf("click Add MCP Server: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodMCPUpsert) {
		t.Fatalf("expected mcp.upsert call from Drive -> MCP Servers custom card")
	}
	if !tt.HasText("local-docs") {
		t.Fatalf("expected newly added MCP server 'local-docs' listed; texts=%q", tt.Texts())
	}

	// Delete button removes server and calls mcp.delete.
	if err := tt.Click("Delete"); err != nil {
		t.Fatalf("click Delete on MCP server: %v", err)
	}
	tt.Frame()
	if bk.hasCall(protocol.MethodMCPDelete) || st.Modal == nil {
		t.Fatal("deleting an MCP server must ask first")
	}
	st.Modal.OnConfirm()
	st.Modal = nil
	st.Touch(state.DomainModal)
	st.Touch(state.DomainModal)
	tt.Frame()
	if !bk.hasCall(protocol.MethodMCPDelete) {
		t.Fatalf("expected mcp.delete call from Drive -> MCP Servers")
	}

	// Deep link with RouteDrive ID/SubPath switches back to Files tab.
	st.Navigate(state.Route{Kind: state.RouteDrive, ID: "vol-1", SubPath: "README.md"})
	tt.Frame()
	if pg.Drive.ActiveTab.Peek() != "files" || !tt.HasText("Volume History") {
		t.Fatalf("expected RouteDrive with ID/SubPath to open Files tab, got tab=%q", pg.Drive.ActiveTab.Peek())
	}

	// 2. Legacy routes: RouteMemory -> Drive Memory, RouteExplore -> Drive Skills (never Themes).
	st.Navigate(state.Route{Kind: state.RouteMemory})
	tt.Frame()
	if pg.Drive.ActiveTab.Peek() != "memory" || !tt.HasText("New Topic") {
		t.Fatalf("expected legacy RouteMemory to delegate to Drive -> Memory, got tab=%q", pg.Drive.ActiveTab.Peek())
	}

	pg.Explore.ActiveTab = 2 // Old Themes index must NOT render a Themes tab.
	st.Navigate(state.Route{Kind: state.RouteExplore})
	tt.Frame()
	if pg.Drive.ActiveTab.Peek() != "skills" || !tt.HasText("mygo-maintenance") {
		t.Fatalf("expected legacy RouteExplore (even ActiveTab=2) to delegate to Drive -> Skills, got tab=%q", pg.Drive.ActiveTab.Peek())
	}
	if tt.HasText("Color theme gallery") {
		t.Fatalf("expected Explore Themes gallery completely removed; texts=%q", tt.Texts())
	}

	// 3. Stale Settings -> mcp redirects cleanly to Drive -> MCP Servers.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "mcp"})
	tt.Frame()
	if !tt.HasText("Skills & MCP Servers moved to Drive") {
		t.Fatalf("expected redirect card for stale Settings/mcp; texts=%q", tt.Texts())
	}
	if err := tt.Click("Open MCP Servers in Drive"); err != nil {
		t.Fatalf("click Open MCP Servers in Drive: %v", err)
	}
	tt.Frame()
	if got := st.ActiveRoute(); got.Kind != state.RouteDrive || got.Section != "mcp" {
		t.Fatalf("expected redirect to Drive/mcp, got %+v", got)
	}
	if pg.Drive.ActiveTab.Peek() != "mcp" || !tt.HasText("Add Local MCP Server") {
		t.Fatalf("expected Drive MCP Servers tab active after redirect, got tab=%q", pg.Drive.ActiveTab.Peek())
	}
}

func TestSettingsTailscalePairingModeEmptyState(t *testing.T) {
	bk := newRecordingBackend()
	bk.tailscaleNoPair = true
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
	}

	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() {
		shell.RootView(st, pg.RouteRenderer())
	}, 1360, 1600)
	t.Cleanup(tt.Close)
	tt.Frame()

	if err := tt.Click("Discover Tailscale"); err != nil {
		t.Fatalf("click Discover Tailscale: %v", err)
	}
	tt.Frame()
	wantMsg := "No Tailscale machines in pairing mode (checked 3 online peer(s), 1 running novad). Run novad pair on the remote machine to enable pairing mode."
	if !tt.HasText(wantMsg) {
		t.Fatalf("expected helpful pairing empty state %q; texts=%q", wantMsg, tt.Texts())
	}
}

func lastToastTitle(st *state.AppState) string {
	if len(st.Toasts) == 0 {
		return ""
	}
	return st.Toasts[len(st.Toasts)-1].Title
}

func TestSettingsRiftInstallWorkflow(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.DaemonInfo = &protocol.DaemonInfo{Version: "1.2.3", RiftAvailable: false}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()

	for _, want := range []string{"rift not found", "Install Rift CLI", "Install Rift", "Copy command", "Check again", "npm install -g rift-snapshot"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in install well; texts=%q", want, tt.Texts())
		}
	}

	// Copy command writes the manual install command to the clipboard.
	if err := tt.Click("Copy command"); err != nil {
		t.Fatalf("click Copy command: %v", err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != "npm install -g rift-snapshot" {
		t.Fatalf("clipboard = %q", got)
	}
	if got := lastToastTitle(st); got != "Command copied" {
		t.Fatalf("last toast = %q, want Command copied", got)
	}

	// A failed install shows the error and a retry label.
	bk.riftInstallErr = errors.New("unsupported: no prebuilt rift binary for this platform")
	if err := tt.Click("Install Rift"); err != nil {
		t.Fatalf("click Install Rift: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodWorktreeInstallRift) {
		t.Fatal("expected worktree.installRift call")
	}
	if !tt.HasText("Retry install") || !tt.HasText("unsupported: no prebuilt rift binary for this platform") {
		t.Fatalf("expected error text and Retry install; texts=%q", tt.Texts())
	}
	if got := lastToastTitle(st); got != "Rift install failed" {
		t.Fatalf("last toast = %q, want Rift install failed", got)
	}

	// Check again while rift is still missing keeps the well and the error.
	bk.daemonInfo = protocol.DaemonInfo{Version: "1.2.3", RiftAvailable: false}
	if err := tt.Click("Check again"); err != nil {
		t.Fatalf("click Check again: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodDaemonInfo) || !tt.HasText("Retry install") || !tt.HasText("rift not found") {
		t.Fatalf("expected well kept after failed recheck; texts=%q", tt.Texts())
	}
	if got := lastToastTitle(st); got != "Rift not found" {
		t.Fatalf("last toast = %q, want Rift not found", got)
	}

	// A successful retry flips availability, patches only useRiftWorktrees, and hides the well.
	bk.riftInstallErr = nil
	bk.riftInstall = protocol.WorktreeInstallRiftResult{Installed: true, Version: "v0.4.2", BinaryPath: "/data/bin/rift", Method: "github-release", ManualCommand: "npm install -g rift-snapshot"}
	bk.onRiftCall = func(method string) {
		if method == protocol.MethodWorktreeInstallRift {
			st.Preferences.WorktreeFolder = "/custom/worktrees"
		}
	}
	beforeCalls := len(bk.callsFor(protocol.MethodSettingsUpdate))
	if err := tt.Click("Retry install"); err != nil {
		t.Fatalf("click Retry install: %v", err)
	}
	tt.Frame()
	if !st.DaemonInfo.RiftAvailable || st.DaemonInfo.Version != "1.2.3" {
		t.Fatalf("DaemonInfo = %+v, want RiftAvailable with version kept", st.DaemonInfo)
	}
	if !st.Preferences.UseRiftWorktrees || st.Preferences.WorktreeFolder != "/custom/worktrees" {
		t.Fatalf("prefs = %+v, want UseRiftWorktrees=true and preserved WorktreeFolder", st.Preferences)
	}
	patchCalls := bk.callsFor(protocol.MethodSettingsUpdate)
	if len(patchCalls) != beforeCalls+1 {
		t.Fatalf("expected 1 settings.update patch call, got %d", len(patchCalls)-beforeCalls)
	}
	patchParams, ok := patchCalls[len(patchCalls)-1].Params.(protocol.SettingsUpdateParams)
	if !ok || string(patchParams.Patch) != `{"useRiftWorktrees":true}` {
		t.Fatalf("settings.update params = %#v, want single-field useRiftWorktrees patch", patchCalls[len(patchCalls)-1].Params)
	}
	if got := lastToastTitle(st); got != "Rift installed" {
		t.Fatalf("last toast = %q, want Rift installed", got)
	}
	if !tt.HasText("rift installed") || tt.HasText("Install Rift CLI") || tt.HasText("Retry install") {
		t.Fatalf("expected well hidden and rift installed badge; texts=%q", tt.Texts())
	}
}

func TestSettingsRiftRecheckDetectsInstall(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.DaemonInfo = &protocol.DaemonInfo{RiftAvailable: false}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()

	bk.daemonInfo = protocol.DaemonInfo{RiftAvailable: true}
	if err := tt.Click("Check again"); err != nil {
		t.Fatalf("click Check again: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodDaemonInfo) {
		t.Fatal("expected daemon.info call")
	}
	if !tt.HasText("rift installed") || tt.HasText("Install Rift CLI") {
		t.Fatalf("expected rift installed badge and hidden well; texts=%q", tt.Texts())
	}
	if got := lastToastTitle(st); got != "Rift detected" {
		t.Fatalf("last toast = %q, want Rift detected", got)
	}
}

func TestSettingsRiftInstallRespectsHubSwitchAndPrefsWriteError(t *testing.T) {
	// 1. If UpdateSettings fails after install, RiftAvailable updates but UseRiftWorktrees stays false.
	bk := newRecordingBackend()
	bk.riftInstall = protocol.WorktreeInstallRiftResult{Installed: true, Version: "v0.4.2", BinaryPath: "/data/bin/rift", Method: "github-release"}
	bk.updateSettingsErr = errors.New("daemon disconnected")
	st := seedPagesTestStateWithBackend(bk)
	st.DaemonInfo = &protocol.DaemonInfo{RiftAvailable: false}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1400)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()

	if err := tt.Click("Install Rift"); err != nil {
		t.Fatalf("click Install Rift: %v", err)
	}
	tt.Frame()
	if !st.DaemonInfo.RiftAvailable {
		t.Fatal("expected RiftAvailable=true when binary installed")
	}
	if st.Preferences.UseRiftWorktrees {
		t.Fatal("expected UseRiftWorktrees=false when UpdateSettings failed")
	}
	lastBody := st.Toasts[len(st.Toasts)-1].Body
	if !strings.Contains(lastBody, "could not enable Rift worktrees") {
		t.Fatalf("toast message = %q, want enable-failure detail", lastBody)
	}

	// 2. Switching hubs mid-flight discards stale install and recheck replies.
	bk2 := newRecordingBackend()
	bk2.riftInstall = protocol.WorktreeInstallRiftResult{Installed: true, Version: "v0.4.2"}
	bk2.daemonInfo = protocol.DaemonInfo{Version: "old-hub", RiftAvailable: true}
	st2 := seedPagesTestStateWithBackend(bk2)
	st2.ActiveHub.ID = "hub-a"
	st2.DaemonInfo = &protocol.DaemonInfo{Version: "hub-a", RiftAvailable: false}
	bk2.onRiftCall = func(string) {
		st2.ActiveHub.ID = "hub-b"
		st2.DaemonInfo = &protocol.DaemonInfo{Version: "hub-b", RiftAvailable: false}
	}
	pg2 := newTestPages()
	routes2 := pg2.RouteRenderer()
	tt2 := ui.NewTester(func() { shell.RootView(st2, routes2) }, 1440, 1400)
	t.Cleanup(tt2.Close)
	st2.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt2.Frame()

	if err := tt2.Click("Install Rift"); err != nil {
		t.Fatalf("click Install Rift (hub switch): %v", err)
	}
	tt2.Frame()
	if st2.DaemonInfo.Version != "hub-b" || st2.DaemonInfo.RiftAvailable || st2.Preferences.UseRiftWorktrees {
		t.Fatalf("stale install mutated new hub: daemon=%+v useRift=%v", st2.DaemonInfo, st2.Preferences.UseRiftWorktrees)
	}
	if len(bk2.callsFor(protocol.MethodSettingsUpdate)) != 0 {
		t.Fatalf("expected no settings.update after hub switch, got %d", len(bk2.callsFor(protocol.MethodSettingsUpdate)))
	}
	// Returning to hub-a must not leave it stuck in busy state.
	st2.ActiveHub.ID = "hub-a"
	st2.DaemonInfo = &protocol.DaemonInfo{Version: "hub-a", RiftAvailable: false}
	bk2.onRiftCall = nil
	st2.Touch(state.DomainData)
	tt2.Frame()
	if !tt2.HasText("Install Rift") || tt2.HasText("Installing…") {
		t.Fatalf("hub-a stuck busy after discarded reply; texts=%q", tt2.Texts())
	}

	st2.ActiveHub.ID = "hub-c"
	st2.DaemonInfo = &protocol.DaemonInfo{Version: "hub-c", RiftAvailable: false}
	bk2.onRiftCall = func(string) {
		st2.ActiveHub.ID = "hub-d"
		st2.DaemonInfo = &protocol.DaemonInfo{Version: "hub-d", RiftAvailable: false}
	}
	st2.Touch(state.DomainData)
	tt2.Frame()
	if err := tt2.Click("Check again"); err != nil {
		t.Fatalf("click Check again (hub switch): %v", err)
	}
	tt2.Frame()
	if st2.DaemonInfo.Version != "hub-d" || st2.DaemonInfo.RiftAvailable {
		t.Fatalf("stale recheck mutated new hub: daemon=%+v", st2.DaemonInfo)
	}
}

func TestSettingsUseRiftWorktreesToggleAndSearch(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.DaemonInfo = &protocol.DaemonInfo{RiftAvailable: true}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)

	// 1. General section shows "Use Rift for worktrees" row with "rift installed" badge,
	//    defaults to false, and toggling persists UseRiftWorktrees: true via UpdateSettings.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()

	if !tt.HasText("Use Rift for worktrees") {
		t.Fatalf("expected 'Use Rift for worktrees' setting row in General; texts=%q", tt.Texts())
	}
	if !tt.HasText("rift installed") {
		t.Fatalf("expected 'rift installed' status badge when DaemonInfo.RiftAvailable=true; texts=%q", tt.Texts())
	}
	if st.Preferences.UseRiftWorktrees {
		t.Fatalf("expected UseRiftWorktrees default false")
	}

	beforeCalls := len(bk.updateSettings)
	if err := tt.Click("Toggle Use Rift for worktrees"); err != nil {
		t.Fatalf("click Toggle Use Rift for worktrees (enable): %v", err)
	}
	tt.Frame()

	if !st.Preferences.UseRiftWorktrees {
		t.Fatalf("expected UseRiftWorktrees toggled to true")
	}
	if len(bk.updateSettings) <= beforeCalls {
		t.Fatalf("expected UpdateSettings called on toggle, before=%d after=%d", beforeCalls, len(bk.updateSettings))
	}
	last := bk.updateSettings[len(bk.updateSettings)-1]
	if !last.UseRiftWorktrees {
		t.Fatalf("expected persisted UseRiftWorktrees=true, got %+v", last.UseRiftWorktrees)
	}

	// Verify badge updates to "rift not found" when DaemonInfo.RiftAvailable is false.
	st.DaemonInfo = &protocol.DaemonInfo{RiftAvailable: false}
	st.Touch(state.DomainData)
	tt.Frame()
	if !tt.HasText("rift not found") {
		t.Fatalf("expected 'rift not found' status badge when DaemonInfo.RiftAvailable=false; texts=%q", tt.Texts())
	}

	// Toggle back off.
	if err := tt.Click("Toggle Use Rift for worktrees"); err != nil {
		t.Fatalf("click Toggle Use Rift for worktrees (disable): %v", err)
	}
	tt.Frame()
	if st.Preferences.UseRiftWorktrees {
		t.Fatalf("expected UseRiftWorktrees toggled back to false")
	}
	last = bk.updateSettings[len(bk.updateSettings)-1]
	if last.UseRiftWorktrees {
		t.Fatalf("expected persisted UseRiftWorktrees=false, got %+v", last.UseRiftWorktrees)
	}

	// 2. Settings sidebar search for "rift" surfaces "Use Rift for worktrees" and jumps to gen-use-rift-worktrees.
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	st.Sidebar.SettingsSearch = "rift"
	st.Touch(state.DomainSidebar)
	tt.Frame()

	if !tt.HasText("Use Rift for worktrees") {
		t.Fatalf("expected 'Use Rift for worktrees' in Settings search results for 'rift'; texts=%q", tt.Texts())
	}
	if err := tt.Click("Use Rift for worktrees"); err != nil {
		t.Fatalf("click 'Use Rift for worktrees' search result: %v", err)
	}
	tt.Frame()

	route := st.ActiveRoute()
	if route.Kind != state.RouteSettings || route.Section != "general" || route.SubPath != "gen-use-rift-worktrees" {
		t.Fatalf("expected navigation to general/gen-use-rift-worktrees, got %+v", route)
	}
}

func TestPagesMarkdownThreadLinksInDriveAndMemory(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	now := time.Now()

	const targetID = "th-crew-9"
	st.UpsertThread(protocol.Thread{
		ID:        targetID,
		Code:      "THR-9",
		Title:     "Crew Worker Nine",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})

	pg := newTestPages()
	pg.Drive.SelectedVolID.Set("vol-user-1")
	pg.Drive.SelectedPath.Set("NOTES.md")
	pg.Drive.PreviewMode.Set(true)
	pg.Drive.Entries["vol-user-1"] = []protocol.DriveEntry{
		{VolumeID: "vol-user-1", Path: "NOTES.md", IsDir: false},
	}
	pg.Drive.Contents["vol-user-1"] = map[string]string{
		"NOTES.md": "# Captain Notes\n\nTrack [Crew Worker](nova://thread/th-crew-9) or inline `THR-9`.",
	}
	pg.Drive.TreeFetched["vol-user-1"] = true
	pg.Drive.ReadFetched["vol-user-1\x00NOTES.md"] = true

	st.MemoryTopics = []protocol.MemoryTopic{
		{
			ID:        "mem-link-1",
			Title:     "Crew Handoff",
			Scope:     protocol.MemoryScopeProject,
			Body:      "Inspect [Handoff Worker](glitched-nova://thread/th-crew-9) for details.",
			UpdatedAt: now,
		},
	}

	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1000)
	t.Cleanup(tt.Close)

	clickMDLink := func(name string) {
		t.Helper()
		a, ok := tt.AccessByRole(ui.RoleLink, name)
		if !ok {
			t.Fatalf("no link %q in %q", name, tt.Texts())
		}
		tt.ClickAt(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
	}

	// 1. Clicking [Crew Worker](nova://thread/th-crew-9) in Drive Markdown preview opens target thread.
	st.Navigate(state.Route{Kind: state.RouteDrive, ID: "vol-user-1", SubPath: "NOTES.md"})
	tt.Frame()
	clickMDLink("Crew Worker")
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != targetID {
		t.Fatalf("expected RouteThread %q after clicking Drive thread link, got %+v", targetID, got)
	}

	// 2. Clicking inline code `THR-9` in Drive Markdown preview resolves Code -> canonical thread ID.
	st.Navigate(state.Route{Kind: state.RouteDrive, ID: "vol-user-1", SubPath: "NOTES.md"})
	tt.Frame()
	clickMDLink("THR-9")
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != targetID {
		t.Fatalf("expected RouteThread %q after clicking inline THR-9, got %+v", targetID, got)
	}

	// 3. Clicking a thread link inside Memory Live Preview opens target thread.
	pg.Memory.SelectedID.Set("mem-link-1")
	st.Navigate(state.Route{Kind: state.RouteDrive, Section: "memory"})
	tt.Frame()
	clickMDLink("Handoff Worker")
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != targetID {
		t.Fatalf("expected RouteThread %q after clicking Memory thread link, got %+v", targetID, got)
	}
}

func TestAutomationsClearsFilterForRemovedProject(t *testing.T) {
	st := state.NewAppState(newRecordingBackend())
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha"}}
	st.Automations = []protocol.Automation{{ID: "a1", Name: "Nightly sweep", ProjectID: "p2"}}
	pg := newTestPages()
	pg.Automations.ProjectFilter.Set("p2") // filter left on a project that has since been removed
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteAutomations})
	tt.Frame()
	if pg.Automations.ProjectFilter.Peek() != "" {
		t.Fatalf("expected stale project filter cleared, got %q", pg.Automations.ProjectFilter.Peek())
	}
	if !tt.HasText("Nightly sweep") {
		t.Fatalf("expected automation listed after clearing the filter; texts=%q", tt.Texts())
	}
}

func TestSidebarProjectSettingsSelectsThatProject(t *testing.T) {
	st := state.NewAppState(newRecordingBackend())
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha"}, {ID: "p2", Name: "Beta"}}
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "" {
		t.Fatalf("expected the projects list by default, got %q", pg.Settings.SelectedProjectID.Peek())
	}

	// The sidebar's "Project settings…" on Beta opens its detail view.
	st.Sidebar.SettingsProjectID = "p2"
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "p2" || st.Sidebar.SettingsProjectID != "" {
		t.Fatalf("expected Beta selected and request cleared, got selected=%q pending=%q", pg.Settings.SelectedProjectID.Peek(), st.Sidebar.SettingsProjectID)
	}
	if !tt.HasText("All projects") || !tt.HasText("Setup scripts") {
		t.Fatalf("expected Beta's detail view; texts=%q", tt.Texts())
	}
}

func TestSettingsReselectsProjectWhenRemovalIsRolledBack(t *testing.T) {
	st := state.NewAppState(newRecordingBackend())
	st.Projects = []protocol.Project{{ID: "p1", Name: "Alpha"}, {ID: "p2", Name: "Beta"}, {ID: "p3", Name: "Gamma"}}
	pg := newTestPages()
	pg.Settings.SelectedProjectID.Set("p2")
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()

	// Removed from anywhere (e.g. the sidebar): Settings returns to the list.
	removed, idx, _ := st.RemoveProject("p2")
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "" {
		t.Fatalf("expected the projects list after removal, got %q", pg.Settings.SelectedProjectID.Peek())
	}
	// The hub rejects the removal (or the user hits Undo): Beta comes back selected.
	st.RestoreProjectAt(removed, idx)
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "p2" {
		t.Fatalf("expected Beta re-opened when it comes back, got %q", pg.Settings.SelectedProjectID.Peek())
	}

	// If the user picked another project meanwhile, keep their choice.
	removed, idx, _ = st.RemoveProject("p2")
	tt.Frame()
	pg.Settings.SelectedProjectID.Set("p3")
	st.RestoreProjectAt(removed, idx)
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "p3" {
		t.Fatalf("expected the user's pick Gamma kept, got %q", pg.Settings.SelectedProjectID.Peek())
	}
}

func TestSettingsBusyDeliverySetting(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1600)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	if !tt.HasText("Messages sent while the agent is working") {
		t.Fatalf("expected busy-delivery setting on the Models page; texts=%q", tt.Texts())
	}
	if !tt.HasText("Steer") || !tt.HasText("Queue") {
		t.Fatalf("expected Steer and Queue segments; texts=%q", tt.Texts())
	}

	if err := tt.Click("Queue"); err != nil {
		t.Fatalf("click Queue: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if st.Preferences.BusyDelivery != "queue" {
		t.Fatalf("expected BusyDelivery=queue, got %q", st.Preferences.BusyDelivery)
	}
	bk.mu.Lock()
	n := len(bk.updateSettings)
	last := protocol.AppPreferences{}
	if n > 0 {
		last = bk.updateSettings[n-1]
	}
	bk.mu.Unlock()
	if n == 0 || last.BusyDelivery != "queue" {
		t.Fatalf("expected UpdateSettings with BusyDelivery=queue, got %d calls, last=%q", n, last.BusyDelivery)
	}

	if err := tt.Click("Steer"); err != nil {
		t.Fatalf("click Steer: %v; texts=%q", err, tt.Texts())
	}
	tt.Frame()
	if st.Preferences.BusyDelivery != "" {
		t.Fatalf("expected BusyDelivery reset to steer (\"\"), got %q", st.Preferences.BusyDelivery)
	}
	bk.mu.Lock()
	calls := append([]protocol.AppPreferences(nil), bk.updateSettings...)
	bk.mu.Unlock()
	if len(calls) != n+1 || calls[n].BusyDelivery != "" {
		t.Fatalf("expected a second UpdateSettings with BusyDelivery=\"\", got %d calls (was %d), last=%+v", len(calls), n, calls[len(calls)-1].BusyDelivery)
	}
}

func TestSettingsModelsOmitsAutoCompactionThreshold(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1600)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
	tt.Frame()
	for _, want := range []string{
		"Default model",
		"Default reasoning effort",
		"Messages sent while the agent is working",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected Models default %q; texts=%q", want, tt.Texts())
		}
	}
	for _, forbidden := range []string{
		"Auto-compaction threshold (tokens)",
		"auto-compaction",
	} {
		if tt.HasText(forbidden) {
			t.Fatalf("expected %q to be absent from Models settings; texts=%q", forbidden, tt.Texts())
		}
	}
}

// projectSettingsBackend scopes worktree.list to the asked project and can
// fail project.setupUpdate.
type projectSettingsBackend struct {
	*recordingBackend
	worktreesByProject map[string][]protocol.Worktree
	setupErr           error
}

func (b *projectSettingsBackend) Call(ctx context.Context, method string, params any, result any) error {
	switch method {
	case protocol.MethodWorktreeList:
		_ = b.recordingBackend.Call(ctx, method, params, nil)
		p, _ := params.(protocol.WorktreeListParams)
		return decodeInto(protocol.WorktreeListResult{Worktrees: b.worktreesByProject[p.ProjectID]}, result)
	case protocol.MethodProjectSetupUpdate:
		_ = b.recordingBackend.Call(ctx, method, params, nil)
		return b.setupErr
	}
	return b.recordingBackend.Call(ctx, method, params, result)
}

func newProjectSettingsTest(t *testing.T, projects []protocol.Project) (*projectSettingsBackend, *state.AppState, *pages.Pages, *ui.Tester) {
	t.Helper()
	bk := &projectSettingsBackend{recordingBackend: newRecordingBackend(), worktreesByProject: map[string][]protocol.Worktree{}}
	st := state.NewAppState(bk)
	st.Sound.SetMuted(true)
	st.Projects = projects
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1600)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "projects"})
	tt.Frame()
	return bk, st, pg, tt
}

func hasToast(st *state.AppState, kind state.ToastKind, title string) bool {
	return slices.ContainsFunc(st.Toasts, func(ts state.Toast) bool { return ts.Kind == kind && ts.Title == title })
}

func TestSettingsProjectsListDrillsIntoDetailAndBack(t *testing.T) {
	_, _, pg, tt := newProjectSettingsTest(t, []protocol.Project{
		{ID: "p1", Name: "Alpha", RootPath: "/Users/dev/alpha", DefaultBranch: "develop"},
		{ID: "p2", Name: "Beta", RootPath: "/Users/dev/beta"},
	})
	if !tt.HasText("Linked Local Repositories") || !tt.HasText("develop") || tt.HasText("Setup scripts") {
		t.Fatalf("expected the projects list; texts=%q", tt.Texts())
	}
	if err := tt.Click("/Users/dev/alpha"); err != nil {
		t.Fatalf("click Alpha row: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"All projects", "Setup scripts", "Environment variables", "Managed git worktrees", "Danger zone", "Remove project"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Alpha's detail view; texts=%q", want, tt.Texts())
		}
	}
	if pg.Settings.SelectedProjectID.Peek() != "p1" {
		t.Fatalf("expected Alpha open, got %q", pg.Settings.SelectedProjectID.Peek())
	}
	if err := tt.Click("All projects"); err != nil {
		t.Fatalf("click All projects: %v", err)
	}
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "" || tt.HasText("Setup scripts") || !tt.HasText("/Users/dev/beta") {
		t.Fatalf("expected the projects list after All projects; texts=%q", tt.Texts())
	}
}

func TestSettingsProjectsSwitchingDoesNotLeakWorktreesOrDrafts(t *testing.T) {
	bk, _, pg, tt := newProjectSettingsTest(t, []protocol.Project{
		{ID: "p1", Name: "Alpha", RootPath: "/Users/dev/alpha"},
		{ID: "p2", Name: "Beta", RootPath: "/Users/dev/beta"},
	})
	bk.worktreesByProject["p1"] = []protocol.Worktree{{ID: "wt-a", ProjectID: "p1", Branch: "feat/alpha-only", Path: "/tmp/wt-a"}}

	if err := tt.Click("/Users/dev/alpha"); err != nil {
		t.Fatalf("click Alpha row: %v", err)
	}
	tt.Frame()
	if !tt.HasText("feat/alpha-only") {
		t.Fatalf("expected Alpha's worktree; texts=%q", tt.Texts())
	}
	if err := tt.Focus("Environment variable key"); err != nil {
		t.Fatalf("focus env key: %v", err)
	}
	tt.Type("ALPHA_DRAFT")
	tt.Frame()
	if pg.Settings.NewEnvKey.Peek() != "ALPHA_DRAFT" {
		t.Fatalf("expected typed env key draft, got %q", pg.Settings.NewEnvKey.Peek())
	}

	// Jump to Beta with the switcher.
	if err := tt.Click("Switch project"); err != nil {
		t.Fatalf("open project switcher: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Beta"); err != nil {
		t.Fatalf("choose Beta in switcher: %v", err)
	}
	tt.Frame()
	if pg.Settings.SelectedProjectID.Peek() != "p2" {
		t.Fatalf("expected Beta open, got %q", pg.Settings.SelectedProjectID.Peek())
	}
	if tt.HasText("feat/alpha-only") || !tt.HasText("No active Nova worktrees for this project yet.") {
		t.Fatalf("expected Beta without Alpha's worktree; texts=%q", tt.Texts())
	}
	if pg.Settings.NewEnvKey.Peek() != "" {
		t.Fatalf("expected env key draft cleared on switch, got %q", pg.Settings.NewEnvKey.Peek())
	}

	// Back to Alpha through the list: its cached worktree shows again.
	if err := tt.Click("All projects"); err != nil {
		t.Fatalf("click All projects: %v", err)
	}
	tt.Frame()
	if err := tt.Click("/Users/dev/alpha"); err != nil {
		t.Fatalf("click Alpha row: %v", err)
	}
	tt.Frame()
	if !tt.HasText("feat/alpha-only") {
		t.Fatalf("expected Alpha's worktree after switching back; texts=%q", tt.Texts())
	}
}

func TestSettingsProjectsSaveSetupScripts(t *testing.T) {
	bk, st, pg, tt := newProjectSettingsTest(t, []protocol.Project{
		{ID: "p1", Name: "Alpha", RootPath: "/Users/dev/alpha"},
	})
	if err := tt.Click("/Users/dev/alpha"); err != nil {
		t.Fatalf("click Alpha row: %v", err)
	}
	tt.Frame()
	if tt.HasText("Unsaved changes") {
		t.Fatalf("expected clean setup scripts on open")
	}
	pg.Settings.SetupDraft(st, "p1").Install.Set("npm ci")
	tt.Frame()
	if !tt.HasText("Unsaved changes") {
		t.Fatalf("expected dirty setup scripts after editing; texts=%q", tt.Texts())
	}

	// A failed save reports the error and keeps the draft dirty.
	bk.setupErr = fmt.Errorf("hub offline")
	if err := tt.Click("Save scripts"); err != nil {
		t.Fatalf("click Save scripts: %v", err)
	}
	tt.Frame()
	if !hasToast(st, state.ToastError, "Save setup scripts failed") || hasToast(st, state.ToastSuccess, "Setup scripts saved") {
		t.Fatalf("expected only an error toast, got %+v", st.Toasts)
	}
	if st.Projects[0].Setup != nil || !tt.HasText("Unsaved changes") {
		t.Fatalf("expected setup unchanged and still dirty after failure, setup=%+v", st.Projects[0].Setup)
	}

	// A successful save updates the project and clears the dirty state.
	bk.setupErr = nil
	st.Toasts = nil
	if err := tt.Click("Save scripts"); err != nil {
		t.Fatalf("click Save scripts: %v", err)
	}
	tt.Frame()
	if len(bk.callsFor(protocol.MethodProjectSetupUpdate)) != 2 {
		t.Fatalf("expected two project.setupUpdate calls")
	}
	if s := st.Projects[0].Setup; s == nil || s.InstallScript != "npm ci" || s.ProjectID != "p1" {
		t.Fatalf("expected saved install script on project, got %+v", s)
	}
	if !hasToast(st, state.ToastSuccess, "Setup scripts saved") || tt.HasText("Unsaved changes") {
		t.Fatalf("expected success toast and clean state, toasts=%+v", st.Toasts)
	}
}

func TestSettingsProjectsEmptyState(t *testing.T) {
	_, st, _, tt := newProjectSettingsTest(t, nil)
	if !tt.HasText("No projects linked") {
		t.Fatalf("expected empty state; texts=%q", tt.Texts())
	}
	if err := tt.Click("Add Project"); err != nil {
		t.Fatalf("click Add Project in empty state: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open {
		t.Fatalf("expected AddProjectModal opened from empty state")
	}
}

// Without the projects of a machine that is away, nobody knows that there are none.
func TestSettingsProjectsOfAMachineThatIsAway(t *testing.T) {
	_, st, _, tt := newProjectSettingsTest(t, nil)
	st.Hosts = append(st.Hosts, protocol.Host{ID: "attic", Name: "Attic", Enabled: true})
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Answered: []string{}})
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("No projects linked") || !tt.HasText("Attic didn't answer") || !tt.HasText("Add Project") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsAutoShowFloatingBrowserToggle(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() {
		shell.RootView(st, routes)
	}, 1440, 1400)
	t.Cleanup(tt.Close)

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "general"})
	tt.Frame()
	if !tt.HasText("Auto-show floating browser") {
		t.Fatalf("expected 'Auto-show floating browser' row in General; texts=%q", tt.Texts())
	}
	if !st.Preferences.AutoShowFloatingBrowserEnabled() {
		t.Fatal("Auto-show floating browser must default on")
	}
	if err := tt.Click("Toggle Auto-show floating browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if st.Preferences.AutoShowFloatingBrowserEnabled() {
		t.Fatal("toggle didn't turn Auto-show floating browser off")
	}
	last := bk.updateSettings[len(bk.updateSettings)-1]
	if last.AutoShowFloatingBrowser == nil || *last.AutoShowFloatingBrowser {
		t.Fatalf("expected persisted AutoShowFloatingBrowser=false, got %+v", last.AutoShowFloatingBrowser)
	}

	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	st.Sidebar.SettingsSearch = "popover"
	st.Touch(state.DomainSidebar)
	tt.Frame()
	if err := tt.Click("Auto-show floating browser"); err != nil {
		t.Fatalf("settings search for 'popover': %v", err)
	}
	tt.Frame()
	if route := st.ActiveRoute(); route.SubPath != "gen-floating-browser" {
		t.Fatalf("search result went to %+v, want gen-floating-browser", route)
	}
}

func TestSettingsBoatOAuthAndStreamButtons(t *testing.T) {
	bk := newRecordingBackend()
	bk.boatOAuthStartRes = &protocol.SandboxOAuthStatusResult{
		ProviderID:      protocol.SandboxProviderBoat,
		Pending:         true,
		FlowID:          2,
		Mode:            "claim",
		VerificationURI: "https://boat.dev/api/boat/agent/identity/claim?claim_attempt_token=tok-desktop",
		UserCode:        "123456",
		IntervalSeconds: 2,
	}
	st := seedPagesTestStateWithBackend(bk)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{
			ID:        protocol.SandboxProviderBoat,
			Name:      "boat.dev",
			Available: true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     false,
				SupportsBaseURL:    true,
				SupportsStopResume: true,
				SupportsSnapshots:  true,
				SupportsFork:       true,
				SupportsDesktopURL: true,
				SupportsBrowserURL: true,
				SupportsOAuth:      true,
			},
		},
	}
	st.Sandboxes = []protocol.SandboxInstance{
		{
			ID:         "sb-boat-ui-1",
			ProviderID: protocol.SandboxProviderBoat,
			HostID:     "sbx_boat_sb-boat-ui-1",
			Name:       "boat-dev",
			State:      "running",
			Size:       "default",
		},
	}

	pg := pages.NewPages()
	pg.Settings.DevicesFetched = true
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() {
		shell.RootView(st, pg.RouteRenderer())
	}, 1400, 2200)
	t.Cleanup(tt.Close)
	tt.Frame()

	// Start with one focused field. No configurations or codes compete with it.
	if err := tt.Click("Sign in to boat.dev"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Step 1 of 2") || !tt.HasText("Get code") || tt.HasText("OAuth client ID") || tt.HasText("Save settings") {
		t.Fatalf("expected just the email step; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !tt.HasText("Enter a valid boat.dev email address.") || bk.hasCall(protocol.MethodSandboxOAuthStart) {
		t.Fatal("empty email should be rejected before a sign-in attempt")
	}
	tt.Type("nova@")
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("Enter a valid boat.dev email address.") {
		t.Fatal("editing the address should clear the error")
	}
	tt.Type("boat.test")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	startCalls := bk.callsFor(protocol.MethodSandboxOAuthStart)
	if len(startCalls) != 1 {
		t.Fatalf("expected 1 %s RPC call, got %d", protocol.MethodSandboxOAuthStart, len(startCalls))
	}
	startParams := startCalls[0].Params.(protocol.SandboxOAuthStartParams)
	if startParams.Email != "nova@boat.test" || startParams.ClientID != "" {
		t.Fatalf("unexpected clientless start params: %+v", startParams)
	}
	if len(tt.OpenedURLs()) != 0 || tt.Clipboard() != "" || tt.HasText("Get code") || tt.HasText("Account email") {
		t.Fatalf("code should be shown before leaving Nova; texts=%q", tt.Texts())
	}
	for _, want := range []string{"123 456", "Step 2 of 2", "Copy code & open browser"} {
		if !tt.HasText(want) {
			t.Fatalf("expected pending claim text %q; texts=%q", want, tt.Texts())
		}
	}
	if err := tt.Click("Copy Boat code"); err != nil {
		t.Fatalf("click Copy Boat code: %v", err)
	}
	tt.Frame()

	if tt.Clipboard() != "123456" || !tt.HasText("Copied") || len(tt.OpenedURLs()) != 0 {
		t.Fatal("copy alone should give feedback and put only digits on the clipboard")
	}
	tt.SetClipboard("original")
	if err := tt.Click("Copy code & open browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if tt.Clipboard() != "123456" || !slices.Equal(tt.OpenedURLs(), []string{bk.boatOAuthStartRes.VerificationURI}) {
		t.Fatalf("clipboard=%q URLs=%q", tt.Clipboard(), tt.OpenedURLs())
	}
	tt.SetClipboard("leave this alone")
	if err := tt.Click("Reopen sign-in page"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.Clipboard() != "leave this alone" || len(tt.OpenedURLs()) != 2 {
		t.Fatal("reopening the browser should preserve the clipboard")
	}

	// S8: A stale OAuthError from an earlier attempt (OAuthFlowID=1 != FlowID=2)
	// or a stored revoked error during OAuthPending=true must NOT wipe the active code.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   false,
		Revoked:      true,
		OAuthPending: false,
		OAuthFlowID:  1,
		OAuthError:   "previous attempt expired",
		Error:        "Boat OAuth connection was revoked. Sign in again in Settings.",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if pg.Settings.BoatChallenge.Peek() == nil || pg.Settings.BoatChallenge.Peek().Code != "123456" || !tt.HasText("Waiting for approval on boat.dev…") {
		t.Fatal("stale OAuthError from earlier flow must not discard code")
	}

	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.Click("Resume boat.dev sign-in"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("123 456") || len(bk.callsFor(protocol.MethodSandboxOAuthStart)) != 1 {
		t.Fatal("resuming should keep the original code")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Desktop & Browser preview buttons on Boat sandbox rows invoke sandbox.streamUrl.
	if err := tt.Click("Desktop boat-dev"); err != nil {
		t.Fatalf("click Desktop boat-dev: %v", err)
	}
	if err := tt.Click("Browser boat-dev"); err != nil {
		t.Fatalf("click Browser boat-dev: %v", err)
	}
	tt.Frame()
	streamCalls := bk.callsFor(protocol.MethodSandboxStreamURL)
	if len(streamCalls) != 2 {
		t.Fatalf("expected 2 sandbox.streamUrl calls, got %d", len(streamCalls))
	}
	if streamCalls[0].Params.(protocol.SandboxStreamURLParams).Surface != "desktop" {
		t.Fatalf("first stream call = %+v, want desktop", streamCalls[0].Params)
	}
	if streamCalls[1].Params.(protocol.SandboxStreamURLParams).Surface != "browser" {
		t.Fatalf("second stream call = %+v, want browser", streamCalls[1].Params)
	}

	// When connected via Boat, pending claim card clears and shows Disconnect Boat button.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   true,
		Source:       "oauth",
		AuthMethod:   "oauth",
		AccountLogin: "capt-nova",
		AccountEmail: "nova@boat.test",
		MaskedHint:   "nova@boat.test",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if tt.HasText("Waiting for approval on boat.dev…") || pg.Settings.BoatChallenge.Peek() != nil {
		t.Fatalf("expected pending sign-in to clear once connected; texts=%q", tt.Texts())
	}
	if !tt.HasText("nova@boat.test") {
		t.Fatal("expected connected identity in provider row")
	}
	if err := tt.Click("Manage boat.dev"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Disconnect Boat"); err != nil {
		t.Fatalf("click Disconnect Boat: %v", err)
	}
	tt.Frame()
	if !bk.hasCall(protocol.MethodSandboxOAuthDisconnect) {
		t.Fatalf("expected %s RPC call", protocol.MethodSandboxOAuthDisconnect)
	}

	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		tt.Frame()
	}
}

func TestPullWithoutItsRepositoryIsLeftAlone(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	// Its project was removed; the first project has a number 7 of its own.
	st.Pulls = append(st.Pulls, protocol.PullRequest{ID: "other/shop#7", Number: 7, Title: "Gone", RepoFullName: "other/shop", ProjectID: "removed", State: protocol.PullStateOpen, LinkedThreadID: "th-made-it"})
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "other/shop#7"})
	tt.Frame()
	for _, m := range []string{protocol.MethodPRGet, protocol.MethodPRChecks, protocol.MethodPRComments} {
		if calls := bk.callsFor(m); len(calls) > 0 {
			t.Errorf("%s went to another repository: %+v", m, calls)
		}
	}
	if err := tt.Click("Squash & Merge"); err == nil {
		t.Error("merging is offered without the repository")
	}
	pg.Pulls.Drafts("other/shop#7").Comment.Set("hello")
	tt.Frame()
	if err := tt.Click("Comment"); err != nil {
		t.Fatal(err)
	}
	if calls := bk.callsFor(protocol.MethodPRComment); len(calls) > 0 {
		t.Errorf("the comment went to another repository: %+v", calls)
	}
	if got := pg.Pulls.Drafts("other/shop#7").Comment.Peek(); got != "hello" {
		t.Errorf("the comment is gone: %q", got)
	}

	// A chat about it leaves it with the thread that made it.
	pg.Pulls.ChatPanelOpen.Set(true)
	tt.Frame()
	if err := tt.Click("Open in Thread"); err != nil {
		t.Fatal(err)
	}
	for _, pr := range st.Pulls {
		if pr.ID == "other/shop#7" && pr.LinkedThreadID != "th-made-it" {
			t.Errorf("the pull request went to thread %q", pr.LinkedThreadID)
		}
	}
}

func TestDraftsStayWithTheirPullAndIssue(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	pg := newTestPages()
	st.Pulls = append(st.Pulls, protocol.PullRequest{ID: "org/nova#8", Number: 8, Title: "Next", RepoFullName: st.Pulls[0].RepoFullName, ProjectID: st.Pulls[0].ProjectID, State: protocol.PullStateOpen})
	routes := pg.RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 1280)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#7"})
	tt.Frame()
	d := pg.Pulls.Drafts("org/nova#7")
	d.Comment.Set("for seven")
	d.Review.Set("fine")
	d.Event.Set(1)
	st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: "org/nova#8"})
	tt.Frame()
	if err := tt.Click("Comment"); err != nil {
		t.Fatal(err)
	}
	if calls := bk.callsFor(protocol.MethodPRComment); len(calls) > 0 {
		t.Errorf("words for #7 were sent to #8: %+v", calls)
	}
	if e := pg.Pulls.Drafts("org/nova#8").Event.Peek(); e != 0 {
		t.Errorf("the verdict for #7 stands at #8: %d", e)
	}
	if d.Comment.Peek() != "for seven" || d.Event.Peek() != 1 {
		t.Error("the drafts of #7 are gone")
	}

	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "iss-1"})
	tt.Frame()
	pg.Issues.Drafts(st, "iss-1").Comment.Set("for one")
	pg.Issues.Drafts(st, "iss-1").Desc.Set("half written")
	pg.Issues.Drafts(st, "iss-1").Editing.Set(true)
	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "iss-2"})
	tt.Frame()
	if err := tt.Click("Comment"); err != nil {
		t.Fatal(err)
	}
	if bk.hasCall(protocol.MethodIssueAddComment) {
		t.Error("words for iss-1 were sent to iss-2")
	}
	st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: "iss-1"})
	tt.Frame()
	if d := pg.Issues.Drafts(st, "iss-1"); d.Comment.Peek() != "for one" || d.Desc.Peek() != "half written" || !d.Editing.Peek() {
		t.Error("the drafts of iss-1 are gone")
	}
}

func TestSandboxOffersOnlyWhatItsProviderCanDo(t *testing.T) {
	st := seedPagesTestStateWithBackend(newRecordingBackend())
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}, Capabilities: protocol.SandboxCapabilities{SupportsStopResume: true}},
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}, Capabilities: protocol.SandboxCapabilities{SupportsFork: true, SupportsSnapshots: true}},
	}
	st.Sandboxes = []protocol.SandboxInstance{
		{ID: "c1", ProviderID: protocol.SandboxProviderDocker, Name: "dock", State: "running", HostID: "h1"},
		{ID: "b1", ProviderID: protocol.SandboxProviderBoat, Name: "boat", State: "running", HostID: "h2"},
	}
	pg := newTestPages()
	pg.Settings.DevicesFetched = true
	routes := pg.RouteRenderer()
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "devices"})
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 2400)
	t.Cleanup(tt.Close)
	for label, want := range map[string]bool{"Fork dock": false, "Snapshot dock": false, "Fork boat": true, "Snapshot boat": true} {
		if _, ok := tt.AccessNamed(label); ok != want {
			t.Errorf("%q shows: %v, want %v", label, ok, want)
		}
	}
}

func TestInstructionsOnSandboxesSayWhatIsHeldBack(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	st.Preferences.HeldFromSandboxes = []protocol.HeldText{{Name: "Crew prompt", Why: "Line 3 has something that looks like a password or a key."}}
	routes := newTestPages().RouteRenderer()
	tt := ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 3200)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteSettings, Section: "instructions"})
	tt.Frame()
	const held = "Crew prompt not sent to sandboxes. Line 3 has something that looks like a password or a key."
	if !tt.HasText("Also use on sandboxes") || !tt.HasText(held) {
		t.Fatalf("texts=%q", tt.Texts())
	}
	if err := tt.Click("Also use instructions and prompts on sandboxes"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if st.Preferences.InstructionsOnSandboxesEnabled() || tt.HasText(held) {
		t.Fatalf("turned off: on=%t texts=%q", st.Preferences.InstructionsOnSandboxesEnabled(), tt.Texts())
	}
}
