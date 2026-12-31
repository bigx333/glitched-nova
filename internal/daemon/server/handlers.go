package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/pty"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// mapRPCError translates internal store/git/fs/provider errors into structured
// protocol.RPCError responses.
func mapRPCError(err error) *protocol.RPCError {
	if err == nil {
		return nil
	}
	if silent, ok := errors.AsType[*notAnsweringError](err); ok { // It may wrap an RPCError.
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, silent.Error(), true)
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	// The hub can still answer the app after losing a machine's reply.
	// Never suggest retrying a request that could already have taken effect.
	if client.ConnectionLost(err) && !errors.Is(err, client.ErrNotSent) {
		return protocol.NewRPCError(protocol.ErrCodeOutcomeUnknown, err.Error(), false)
	}
	if errors.Is(err, context.Canceled) {
		return protocol.NewRPCError(protocol.ErrCodeCanceled, err.Error(), false)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return protocol.NewRPCError(protocol.ErrCodeTimeout, err.Error(), true)
	}
	if errors.Is(err, store.ErrNotFound) ||
		errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, git.ErrRepoFolderMissing) ||
		errors.Is(err, pty.ErrSessionNotFound) ||
		errors.Is(err, workspace.ErrVolumeNotFound) ||
		errors.Is(err, workspace.ErrMemoryNotFound) ||
		errors.Is(err, hosts.ErrHostNotFound) ||
		errors.Is(err, sandbox.ErrProviderNotFound) ||
		errors.Is(err, sandbox.ErrSandboxNotFound) ||
		errors.Is(err, skills.ErrSkillNotFound) {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, err.Error(), false)
	}
	if errors.Is(err, store.ErrAlreadyExists) {
		return protocol.NewRPCError(protocol.ErrCodeAlreadyExists, err.Error(), false)
	}
	if errors.Is(err, errMachineAsleep) { // It ran when the request came, or else that would have woken it.
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine stopped before this could be sent. Try again.", true)
	}
	if _, taken := errors.AsType[*portTakenError](err); taken {
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, whyHostFailed(err), true)
	}
	if errors.Is(err, sandbox.ErrOtherLogin) {
		return protocol.NewRPCError(protocol.ErrCodePrecondition, err.Error(), false)
	}
	var conflictErr *workspace.ConflictError
	if errors.Is(err, store.ErrConflict) ||
		errors.Is(err, git.ErrFileMoved) ||
		errors.Is(err, git.ErrRollbackChanged) ||
		errors.Is(err, git.ErrUndoChanged) ||
		errors.Is(err, store.ErrPairingCodeExpired) ||
		errors.Is(err, store.ErrPairingCodeRedeemed) ||
		errors.As(err, &conflictErr) {
		return protocol.NewRPCError(protocol.ErrCodeConflict, err.Error(), false)
	}
	if errors.Is(err, store.ErrInvalidInput) ||
		errors.Is(err, hosts.ErrLocalHost) ||
		errors.Is(err, sandbox.ErrBoatOAuthNotConfigured) ||
		errors.Is(err, skills.ErrInvalidSource) ||
		errors.Is(err, skills.ErrNotInstalled) ||
		errors.Is(err, skills.ErrPathTraversal) ||
		errors.Is(err, skills.ErrAmbiguous) {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
	}
	if errors.Is(err, sandbox.ErrUnauthorized) ||
		errors.Is(err, sandbox.ErrMissingCredentials) ||
		errors.Is(err, sandbox.ErrBoatOAuthRevoked) {
		return protocol.NewRPCError(protocol.ErrCodeUnauthorized, err.Error(), false)
	}
	if errors.Is(err, hosts.ErrHostIdentityMismatch) ||
		errors.Is(err, hosts.ErrTLSDowngrade) ||
		errors.Is(err, workspace.ErrForbiddenPath) ||
		errors.Is(err, git.ErrDataDir) {
		return protocol.NewRPCError(protocol.ErrCodeForbidden, err.Error(), false)
	}
	if errors.Is(err, provider.ErrUnsupported) ||
		errors.Is(err, sandbox.ErrNotSupported) ||
		errors.Is(err, git.ErrRiftUnsupportedPlatform) {
		return protocol.NewRPCError(protocol.ErrCodeUnsupported, err.Error(), false)
	}
	if errors.Is(err, provider.ErrNotAvailable) ||
		errors.Is(err, git.ErrGHNotFound) ||
		errors.Is(err, git.ErrGHNotAuthenticated) ||
		errors.Is(err, git.ErrGHNoGitHubRepo) ||
		errors.Is(err, git.ErrRiftNotFound) ||
		errors.Is(err, hosts.ErrHostDisabled) ||
		errors.Is(err, hosts.ErrManagerClosed) {
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, err.Error(), false)
	}
	var apiErr *sandbox.APIError
	if errors.As(err, &apiErr) {
		if text, retry := apiErr.Explain(); text != "" {
			return protocol.NewRPCError(protocol.ErrCodeUnavailable, text, retry)
		}
	}
	var gitErr *git.GitError
	if errors.As(err, &gitErr) {
		return protocol.NewRPCError(protocol.ErrCodeGitError, err.Error(), false)
	}
	var ghErr *git.GHError
	if errors.As(err, &ghErr) {
		return protocol.NewRPCError(protocol.ErrCodeGitError, err.Error(), false)
	}
	if errors.Is(err, workspace.ErrPathEscape) {
		return protocol.NewRPCError(protocol.ErrCodeFSError, err.Error(), false)
	}
	return protocol.NewRPCError(protocol.ErrCodeInternal, err.Error(), false)
}

// scrubbedRPCError maps err like mapRPCError and redacts secrets from its
// message. Any other address in it, such as of a redirect, loses its login and
// query too.
func scrubbedRPCError(err error, secrets ...string) *protocol.RPCError {
	out := *mapRPCError(err)
	out.Message = client.WithoutURLSecrets(git.ScrubSecrets(out.Message, secrets...))
	return &out
}

func decodeParams[T any](raw json.RawMessage) (T, error) {
	var out T
	if err := protocol.UnmarshalParams(raw, &out); err != nil {
		return out, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, fmt.Sprintf("invalid params: %v", err), false)
	}
	return out, nil
}

// maxNotifyBytes is the most text that thread.notify takes. The hub collects it
// from other machines in answers that have room for much more.
const maxNotifyBytes = 1 << 20

func decodeNotify(raw json.RawMessage) (protocol.ThreadNotifyParams, error) {
	p, err := decodeParams[protocol.ThreadNotifyParams](raw)
	if n := len(p.FromTitle) + len(p.State) + len(p.Status) + len(p.Summary) + len(p.Delivery); err == nil && n > maxNotifyBytes {
		err = refuse(protocol.ErrCodeInvalidRequest, "The message is too long: it has %d bytes, and the limit is %d (1 MiB). Shorten it, or put the text in a file and say where that is.", n, maxNotifyBytes)
	}
	return p, err
}

// dispatchRPC routes every unary RPC method across all 26 namespaces.
func (s *Server) dispatchRPC(ctx context.Context, req protocol.Request) (any, error) {
	if err := s.refuseDisputed(ctx, req, true); err != nil {
		return nil, err
	}
	res, err := s.routeRPC(ctx, req)
	if refused := s.refuseDisputed(ctx, req, false); refused != nil {
		return nil, refused
	}
	if err != nil {
		return res, err
	}
	return s.withThreadFacts(ctx, res), nil
}

func (s *Server) routeRPC(ctx context.Context, req protocol.Request) (any, error) {
	if res, ok, err := s.viaHub(ctx, req); ok {
		return res, err
	}
	if req.Method == protocol.MethodMessageSend {
		var p protocol.MessageSendParams
		_ = protocol.UnmarshalParams(req.Params, &p)
		if t, ok := targetIn(ctx, p.ThreadID); ok && !t.Found { // Only the hub may know it.
			return nil, fmt.Errorf("%w: thread %s", store.ErrNotFound, t.ID)
		}
	}
	switch req.Method {
	// --- 1. daemon.* ---
	case protocol.MethodDaemonInfo:
		s.mu.RLock()
		info := s.daemonInfoLocked()
		s.mu.RUnlock()
		return info, nil
	case protocol.MethodDaemonHealth:
		return s.healthStatus(), nil
	case protocol.MethodDaemonShutdown:
		var p protocol.DaemonShutdownParams
		_ = protocol.UnmarshalParams(req.Params, &p)
		s.triggerAsyncShutdown()
		return protocol.OKResult{OK: true}, nil

	// --- 2. project.* ---
	case protocol.MethodProjectList,
		protocol.MethodProjectGet,
		protocol.MethodProjectCreate,
		protocol.MethodProjectUpdate,
		protocol.MethodProjectSetFolder,
		protocol.MethodProjectDelete,
		protocol.MethodProjectRestore,
		protocol.MethodProjectFindCheckout,
		protocol.MethodProjectClone,
		protocol.MethodProjectSearchGitHub,
		protocol.MethodProjectBrowseDirs,
		protocol.MethodProjectInspectDir,
		protocol.MethodProjectSetupGet,
		protocol.MethodProjectSetupUpdate,
		protocol.MethodProjectSetupRun,
		protocol.MethodProjectEnvList,
		protocol.MethodProjectEnvSet,
		protocol.MethodProjectEnvDelete:
		return s.handleProjectRPC(ctx, req)

	case protocol.MethodProjectGitHubSyncOffer, protocol.MethodProjectGitHubSyncStart, protocol.MethodProjectGitHubSyncStop:
		return s.handleGitHubSyncRPC(ctx, req)

	// --- 3. worktree.* ---
	case protocol.MethodWorktreeList,
		protocol.MethodWorktreeEnsure,
		protocol.MethodWorktreeArchive,
		protocol.MethodWorktreeRestore,
		protocol.MethodWorktreeDelete,
		protocol.MethodWorktreeDeletePreview,
		protocol.MethodWorktreeInstallRift:
		return s.handleWorktreeRPC(ctx, req)

	case methodProjectCloneAddress:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		proj, err := s.store.GetProject(ctx, p.ID)
		return s.cloneAddress(ctx, proj), err
	case methodIssueExport:
		p, err := decodeParams[issueExportParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.exportIssues(ctx, p.Skip)
	case methodCrewPeer, methodCrewCollect:
		return s.handleCrewPeer(ctx, req)
	case methodSubagentPeer:
		return s.handleSubagentPeer(ctx, req)
	case protocol.MethodSubagentDraft, protocol.MethodSubagentStart, protocol.MethodSubagentMessage,
		protocol.MethodSubagentRead, protocol.MethodSubagentList, protocol.MethodSubagentStop,
		protocol.MethodSubagentDiff, protocol.MethodSubagentOpenPR:
		return s.handleSubagentRPC(ctx, req)

	// --- 4. thread.* ---
	case protocol.MethodThreadList,
		protocol.MethodThreadGet,
		protocol.MethodThreadCreate,
		protocol.MethodThreadUpdate,
		protocol.MethodThreadDelete,
		protocol.MethodThreadDeletePreview,
		protocol.MethodThreadArchive,
		protocol.MethodThreadPin,
		protocol.MethodThreadSettle,
		protocol.MethodThreadMarkRead,
		protocol.MethodThreadFork,
		protocol.MethodThreadCreateSide,
		protocol.MethodThreadChildren,
		protocol.MethodThreadStop,
		protocol.MethodThreadStopBackground,
		protocol.MethodThreadCompact,
		protocol.MethodThreadAtLimitReset,
		protocol.MethodThreadRegenerateTitle,
		protocol.MethodThreadRollback,
		protocol.MethodThreadRollbackUnasked,
		protocol.MethodThreadRollbackPreview,
		protocol.MethodThreadRollbackState,
		protocol.MethodThreadRollbackUndo,
		protocol.MethodThreadReadToolOutput,
		protocol.MethodThreadReadToolInput,
		protocol.MethodThreadContextPreview,
		protocol.MethodThreadMoveHost,
		protocol.MethodThreadNotify,
		protocol.MethodCrewNews,
		protocol.MethodThreadPromptSuggestion:
		return s.handleThreadRPC(ctx, req)

	// --- 5. message.* ---
	case protocol.MethodMessageList,
		protocol.MethodMessageSend,
		protocol.MethodMessageSteer,
		protocol.MethodMessageEdit,
		protocol.MethodMessageRetry,
		protocol.MethodMessageSwitchVer,
		protocol.MethodMessageQueueList,
		protocol.MethodMessageQueueCancel,
		protocol.MethodMessageQueueNow,
		protocol.MethodMessageQueueEdit,
		protocol.MethodMessageInterruptSteer:
		return s.handleMessageRPC(ctx, req)

	case protocol.MethodReplyActionCreate:
		return s.handleReplyActionCreate(ctx, req)
	case protocol.MethodReplyActionList:
		return s.handleReplyActionList(ctx, req)
	case protocol.MethodReplyActionPress:
		return s.handleReplyActionPress(ctx, req)

	case protocol.MethodPushStatus, protocol.MethodPushSetKeys, protocol.MethodPushRemoveKeys, protocol.MethodPushSetAppleKey, protocol.MethodPushRemoveAppleKey, protocol.MethodPushRegister,
		protocol.MethodPushUnregister, protocol.MethodPushTest, protocol.MethodPushSignOut:
		return s.handlePushRPC(ctx, req)

	// --- 6. request.* ---
	case protocol.MethodRequestList,
		protocol.MethodRequestGet,
		protocol.MethodRequestCreate,
		protocol.MethodRequestResolve,
		protocol.MethodRequestDismiss,
		protocol.MethodRequestCollect:
		return s.handleRequestRPC(ctx, req)

	// --- 7. folder.* ---
	case protocol.MethodFolderList,
		protocol.MethodFolderCreate,
		protocol.MethodFolderUpdate,
		protocol.MethodFolderDelete,
		protocol.MethodFolderReorder,
		protocol.MethodFolderAssign,
		protocol.MethodFolderUnassign:
		return s.handleFolderRPC(ctx, req)

	// --- 8. tag.* ---
	case protocol.MethodTagList,
		protocol.MethodTagCreate,
		protocol.MethodTagUpdate,
		protocol.MethodTagDelete,
		protocol.MethodTagAssign,
		protocol.MethodTagUnassign:
		return s.handleTagRPC(ctx, req)

	// --- 9. captain.* ---
	case protocol.MethodCaptainList,
		protocol.MethodCaptainCreate,
		protocol.MethodCaptainUpdate,
		protocol.MethodCaptainPromoteThread,
		protocol.MethodCaptainDemote,
		protocol.MethodCaptainCrewList,
		protocol.MethodCaptainCrewStart,
		protocol.MethodCaptainCrewAdd,
		protocol.MethodCaptainCrewRemove,
		protocol.MethodCaptainCrewMove:
		return s.handleCaptainRPC(ctx, req)

	// --- 10. provider.* ---
	case protocol.MethodProviderList,
		protocol.MethodProviderProbe,
		protocol.MethodProviderModels,
		protocol.MethodProviderCapabilities,
		protocol.MethodProviderSetModelFlags,
		protocol.MethodProviderPrewarm,
		protocol.MethodProviderCheckUpdates,
		protocol.MethodProviderUpdateCLI,
		protocol.MethodProviderRateLimits:
		return s.handleProviderRPC(ctx, req)

	// --- 11. import.* ---
	case protocol.MethodImportScan,
		protocol.MethodImportRun:
		return s.handleImportRPC(ctx, req)

	// --- 12. terminal.* ---
	case protocol.MethodTerminalList,
		protocol.MethodTerminalCreate,
		protocol.MethodTerminalWrite,
		protocol.MethodTerminalResize,
		protocol.MethodTerminalClose:
		return s.handleTerminalRPC(ctx, req)

	// --- 13. git.* ---
	case protocol.MethodGitStatus,
		protocol.MethodGitBranches,
		protocol.MethodGitCheckout,
		protocol.MethodGitDiff,
		protocol.MethodGitTurns,
		protocol.MethodGitCheckpoints,
		protocol.MethodGitCommit,
		protocol.MethodGitCommitFiles,
		protocol.MethodGitPush,
		protocol.MethodGitLog,
		protocol.MethodGitRevert:
		return s.handleGitRPC(ctx, req)

	// --- 14. fs.* ---
	case protocol.MethodFSList,
		protocol.MethodFSRead,
		protocol.MethodFSWrite,
		protocol.MethodFSDelete,
		protocol.MethodFSMkdir,
		protocol.MethodFSRename,
		protocol.MethodFSStat:
		return s.handleFSRPC(ctx, req)

	// --- 15. search.* ---
	case protocol.MethodSearchFiles,
		protocol.MethodSearchContent,
		protocol.MethodSearchGlobal:
		return s.handleSearchRPC(ctx, req)

	// --- 16. ports.* ---
	case protocol.MethodPortsList,
		protocol.MethodPortsProbe:
		return s.handlePortsRPC(ctx, req)

	// --- 17. pr.* ---
	case protocol.MethodPRAutopilotGet, protocol.MethodPRAutopilotList,
		protocol.MethodPRAutopilotSet, protocol.MethodPRAutopilotTrigger:
		return s.handlePRAutopilotRPC(ctx, req)

	case protocol.MethodPRList,
		protocol.MethodPRGet,
		protocol.MethodPRDiff,
		protocol.MethodPRChecks,
		protocol.MethodPRComments,
		protocol.MethodPRCreate,
		protocol.MethodPRPushCreate,
		protocol.MethodPRDraft,
		protocol.MethodPRComment,
		protocol.MethodPRReview,
		protocol.MethodPRMerge,
		protocol.MethodPRMergeSeen,
		protocol.MethodPRAction,
		protocol.MethodPRMarkViewed:
		return s.handlePRRPC(ctx, req)

	// --- 18. issue.* ---
	case protocol.MethodIssueList,
		protocol.MethodIssueGet,
		protocol.MethodIssueCreate,
		protocol.MethodIssueUpdate,
		protocol.MethodIssueDelete,
		protocol.MethodIssueMove,
		protocol.MethodIssueComments,
		protocol.MethodIssueAddComment,
		protocol.MethodIssueRelationAdd,
		protocol.MethodIssueRelationDelete,
		protocol.MethodIssueStateList,
		protocol.MethodIssueStateUpsert,
		protocol.MethodIssueStateDelete,
		protocol.MethodIssueStateReorder,
		protocol.MethodIssueLabelList,
		protocol.MethodIssueLabelUpsert,
		protocol.MethodIssueLabelDelete:
		return s.handleIssueRPC(ctx, req)

	// --- 19. automation.* ---
	case protocol.MethodAutomationList,
		protocol.MethodAutomationGet,
		protocol.MethodAutomationCreate,
		protocol.MethodAutomationUpdate,
		protocol.MethodAutomationDelete,
		protocol.MethodAutomationToggle,
		protocol.MethodAutomationTrigger,
		protocol.MethodAutomationRuns,
		protocol.MethodAutomationCancelRun:
		return s.handleAutomationRPC(ctx, req)

	// --- 20. drive.* ---
	case protocol.MethodDriveSyncMount:
		return s.handleDriveSyncMount(ctx, req)

	case protocol.MethodDriveVolumeList,
		protocol.MethodDriveVolumeCreate,
		protocol.MethodDriveTree,
		protocol.MethodDriveRead,
		protocol.MethodDriveWrite,
		protocol.MethodDriveDelete,
		protocol.MethodDriveVersions,
		protocol.MethodDriveRestore:
		return s.handleDriveRPC(ctx, req)

	// --- 21. memory.* ---
	case protocol.MethodMemoryList,
		protocol.MethodMemoryGet,
		protocol.MethodMemorySave,
		protocol.MethodMemoryForget,
		protocol.MethodMemoryRestore:
		return s.handleMemoryRPC(ctx, req)

	// --- 22. skill.* ---
	case protocol.MethodSkillList,
		protocol.MethodSkillGet,
		protocol.MethodSkillSave,
		protocol.MethodSkillDelete,
		protocol.MethodSkillToggle,
		protocol.MethodSkillSearch,
		protocol.MethodSkillInstall,
		protocol.MethodSkillCheckUpdates,
		protocol.MethodSkillUpdate:
		return s.handleSkillRPC(ctx, req)

	// --- 23. mcp.* ---
	case protocol.MethodMCPList,
		protocol.MethodMCPGet,
		protocol.MethodMCPUpsert,
		protocol.MethodMCPDelete,
		protocol.MethodMCPToggle,
		protocol.MethodMCPProbe,
		protocol.MethodMCPTools,
		protocol.MethodMCPCall:
		return s.handleMCPRPC(ctx, req)

	// --- 24. settings.* ---
	case protocol.MethodSettingsGet,
		protocol.MethodSettingsUpdate,
		protocol.MethodSettingsThemeList,
		protocol.MethodSettingsThemeUpsert,
		protocol.MethodSettingsThemeDelete,
		protocol.MethodSettingsNotifList,
		protocol.MethodSettingsNotifMarkRead:
		return s.handleSettingsRPC(ctx, req)

	case protocol.MethodPoolStatus,
		protocol.MethodPoolConfigGet,
		protocol.MethodPoolConfigSet,
		protocol.MethodPoolAccountList,
		protocol.MethodPoolAccountAdd,
		protocol.MethodPoolAccountRemove,
		protocol.MethodPoolAccountEnable,
		protocol.MethodPoolAccountDisable,
		protocol.MethodPoolAccountSetPriority,
		protocol.MethodPoolAccountReorder,
		protocol.MethodPoolAccountRefreshUsage,
		protocol.MethodPoolLoginClaudeStart,
		protocol.MethodPoolLoginClaudeComplete,
		protocol.MethodPoolLoginCodexStart,
		protocol.MethodPoolLoginCodexPoll,
		protocol.MethodPoolLoginCodexCancel,
		protocol.MethodPoolRoutingSet,
		protocol.MethodPoolBypassSet,
		protocol.MethodPoolBypassGet,
		protocol.MethodPoolTokenRotate:
		return s.handlePoolRPC(ctx, req)

	// --- 25. usage.* ---
	case protocol.MethodUsageSummary,
		protocol.MethodUsageThread:
		return s.handleUsageRPC(ctx, req)

	// --- 27. host.* ---
	case protocol.MethodHostList,
		protocol.MethodHostGet,
		protocol.MethodHostAdd,
		protocol.MethodHostUpdate,
		protocol.MethodHostRemove,
		protocol.MethodHostForgetDeleted,
		protocol.MethodHostTest,
		protocol.MethodHostConnect,
		protocol.MethodHostDisconnect,
		protocol.MethodHostPairCreate,
		protocol.MethodHostPairRedeem,
		protocol.MethodHostPairRevoke,
		protocol.MethodHostDiscoverTailscale:
		return s.handleHostRPC(ctx, req)

	// --- 28. sandbox.* ---
	case protocol.MethodSandboxProviders,
		protocol.MethodSandboxSetCredentials,
		protocol.MethodSandboxDeleteCredentials,
		protocol.MethodSandboxTestCredentials,
		protocol.MethodSandboxList,
		protocol.MethodSandboxCreate,
		protocol.MethodSandboxStart,
		protocol.MethodSandboxStop,
		protocol.MethodSandboxDelete,
		protocol.MethodSandboxDeletePreview,
		protocol.MethodSandboxFork,
		protocol.MethodSandboxSnapshotCreate,
		protocol.MethodSandboxSnapshotList,
		protocol.MethodSandboxSnapshotDelete,
		protocol.MethodSandboxStreamURL,
		protocol.MethodSandboxOAuthStart,
		protocol.MethodSandboxOAuthComplete,
		protocol.MethodSandboxOAuthStatus,
		protocol.MethodSandboxOAuthDisconnect,
		protocol.MethodSandboxExec,
		protocol.MethodSandboxGitHubAccess:
		return s.handleSandboxRPC(ctx, req)

	// --- launch.* ---
	case protocol.MethodLaunchStart,
		protocol.MethodLaunchList,
		protocol.MethodLaunchRetry,
		protocol.MethodLaunchDismiss:
		return s.handleLaunchRPC(ctx, req)

	// --- 29. visual.* ---
	case protocol.MethodArtifactList, protocol.MethodArtifactGet, protocol.MethodArtifactScan,
		protocol.MethodArtifactSave, protocol.MethodArtifactDelete, protocol.MethodArtifactAttachPR:
		return s.handleArtifactRPC(ctx, req)

	case protocol.MethodVisualPublish,
		protocol.MethodVisualGet,
		protocol.MethodVisualList,
		protocol.MethodVisualUpdateState:
		return s.handleVisualRPC(ctx, req)

	default:
		return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, fmt.Sprintf("unknown RPC method %q", req.Method), false)
	}
}

// --- 10. provider.* ---

func stampProviderHostID(providers []protocol.ProviderInfo, hostID string) []protocol.ProviderInfo {
	out := make([]protocol.ProviderInfo, len(providers))
	for i, pr := range providers {
		pr.HostID = hostID
		if len(pr.Models) > 0 {
			models := make([]protocol.ModelInfo, len(pr.Models))
			for j, m := range pr.Models {
				m.HostID = hostID
				models[j] = m
			}
			pr.Models = models
		}
		out[i] = pr
	}
	return out
}

func stampModelHostID(models []protocol.ModelInfo, hostID string) []protocol.ModelInfo {
	out := make([]protocol.ModelInfo, len(models))
	for i, m := range models {
		m.HostID = hostID
		out[i] = m
	}
	return out
}

func (s *Server) handleProviderRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodProviderRateLimits:
		return s.handleProviderRateLimits(ctx, req)

	case protocol.MethodProviderList:
		var p protocol.ProviderListParams
		if len(req.Params) > 0 {
			var err error
			p, err = decodeParams[protocol.ProviderListParams](req.Params)
			if err != nil {
				return nil, err
			}
		}
		if s.isRemoteHost(p.HostID) {
			var remote protocol.ProviderListResult
			if err := s.proxyTypedRPC(ctx, p.HostID, protocol.MethodProviderList, protocol.ProviderListParams{}, &remote); err != nil {
				return nil, err
			}
			remote.Providers = stampProviderHostID(remote.Providers, p.HostID)
			return remote, nil
		}
		providers, err := s.registry.Providers(ctx)
		if err != nil {
			return nil, err
		}
		all := stampProviderHostID(providers, hosts.LocalHostIDAlias)
		s.markPoolAuthenticated(ctx, all)
		if strings.TrimSpace(p.HostID) == "" {
			for _, h := range s.onlineRemoteHosts(ctx) {
				var remote protocol.ProviderListResult
				if perr := s.proxyTypedRPC(ctx, h.ID, protocol.MethodProviderList, protocol.ProviderListParams{HostID: hosts.LocalHostIDAlias}, &remote); perr == nil {
					all = append(all, stampProviderHostID(remote.Providers, h.ID)...)
				}
			}
		}
		return protocol.ProviderListResult{Providers: all}, nil

	case protocol.MethodProviderProbe:
		p, err := decodeParams[protocol.ProviderProbeParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			var remote protocol.ProviderListResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProviderProbe, p, &remote); err != nil {
				return nil, err
			}
			remote.Providers = stampProviderHostID(remote.Providers, hostID)
			return remote, nil
		}
		if strings.TrimSpace(p.ProviderID) != "" {
			info, err := s.registry.ProbeOne(ctx, p.ProviderID)
			if err != nil {
				return nil, err
			}
			probed := stampProviderHostID([]protocol.ProviderInfo{info}, hosts.LocalHostIDAlias)
			s.markPoolAuthenticated(ctx, probed)
			s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, info.ID, protocol.HintScopes{})
			return protocol.ProviderListResult{Providers: probed}, nil
		}
		providers, err := s.registry.Refresh(ctx)
		if err != nil {
			return nil, err
		}
		refreshed := stampProviderHostID(providers, hosts.LocalHostIDAlias)
		s.markPoolAuthenticated(ctx, refreshed)
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, "providers", protocol.HintScopes{})
		return protocol.ProviderListResult{Providers: refreshed}, nil

	case protocol.MethodProviderModels:
		p, err := decodeParams[protocol.ProviderModelsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			var remote protocol.ProviderModelsResult
			if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProviderModels, p, &remote); err != nil {
				return nil, err
			}
			remote.Models = stampModelHostID(remote.Models, hostID)
			return remote, nil
		}
		models, err := s.registry.Models(ctx, p.ProviderID)
		if err != nil {
			return nil, err
		}
		return protocol.ProviderModelsResult{Models: stampModelHostID(models, hosts.LocalHostIDAlias)}, nil

	case protocol.MethodProviderCapabilities:
		return s.handleProviderCapabilities(ctx, req)

	case protocol.MethodProviderSetModelFlags:
		p, err := decodeParams[protocol.ProviderSetModelFlagsParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.registry.SetModelFlags(p.ProviderID, p.ModelID, p.Enabled, p.Favorite); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, p.ProviderID, protocol.HintScopes{})
		models, err := s.registry.Models(ctx, p.ProviderID)
		if err != nil {
			return nil, err
		}
		for _, m := range models {
			if m.ID == p.ModelID {
				return m, nil
			}
		}
		return protocol.ModelInfo{ID: p.ModelID, ProviderID: p.ProviderID}, nil

	case protocol.MethodProviderPrewarm:
		p, err := decodeParams[protocol.ProviderPrewarmParams](req.Params)
		if err != nil {
			return nil, err
		}
		if s.isRemoteHost(p.HostID) {
			hostID := p.HostID
			p.HostID = ""
			return s.hosts.ProxyRPC(ctx, hostID, protocol.MethodProviderPrewarm, p)
		}
		if _, err := s.registry.Get(p.ProviderID); err != nil {
			return nil, err
		}
		// Trigger a lightweight passive probe to ensure provider metadata is warm.
		_, _ = s.registry.ProbeOne(ctx, p.ProviderID)
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodProviderCheckUpdates:
		return s.handleProviderCheckUpdates(ctx, req)

	case protocol.MethodProviderUpdateCLI:
		return s.handleProviderUpdateCLI(ctx, req)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 11. import.* ---

func (s *Server) handleImportRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodImportScan:
		p, err := decodeParams[protocol.ImportScanParams](req.Params)
		if err != nil {
			return nil, err
		}
		importedIDs := s.loadImportedSet(ctx)
		cands, err := s.importer.Discover(ctx, provider.ImporterOptions{
			Sources:     p.Sources,
			ImportedIDs: importedIDs,
		})
		if err != nil {
			return nil, errors.New(s.engine.RedactImportError(err.Error()))
		}
		s.importMu.Lock()
		for _, c := range cands {
			s.importCandidates[c.ID] = c
		}
		s.importMu.Unlock()
		s.engine.RedactImportCandidates(cands)
		return protocol.ImportScanResult{Candidates: cands}, nil

	case protocol.MethodImportRun:
		p, err := decodeParams[protocol.ImportRunParams](req.Params)
		if err != nil {
			return nil, err
		}
		// It goes on when whoever asked has gone, and a second import waits for
		// the first: what that one has brought in isn't brought in twice.
		ctx = context.WithoutCancel(ctx)
		s.importRunMu.Lock()
		defer s.importRunMu.Unlock()
		importedIDs := s.loadImportedSet(ctx)
		res := protocol.ImportResult{}
		for _, cid := range p.CandidateIDs {
			s.importMu.Lock()
			cand, ok := s.importCandidates[cid]
			s.importMu.Unlock()
			if !ok {
				res.Errors = append(res.Errors, fmt.Sprintf("candidate %q not found (run import.scan first)", cid))
				continue
			}
			pathKey := provider.ImportKey(cand.SourcePath)
			if importedIDs[cand.ID] || importedIDs[pathKey] {
				res.SkippedCount++
				continue
			}
			parsed, perr := s.importer.ParseSession(ctx, cand)
			if perr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("parse %s: %v", cid, perr))
				continue
			}

			projectID := p.ProjectID
			if projectID == "" && cand.ProjectPath != "" {
				if proj, err := s.store.GetProjectByRootPath(ctx, cand.ProjectPath); err == nil {
					projectID = proj.ID
				}
			}

			s.engine.RedactImport(parsed)
			th, terr := s.store.CreateThread(ctx, protocol.ThreadCreateParams{
				Kind:         protocol.ThreadKindThread,
				ProjectID:    projectID,
				Title:        parsed.Thread.Title,
				ProviderID:   parsed.Thread.ProviderID,
				ModelID:      parsed.Thread.ModelID,
				WorktreePath: parsed.Thread.WorktreePath,
				WorktreeMode: "checkout",
			})
			if terr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("create thread %s: %v", cid, terr))
				continue
			}
			// Under IDs of their own: a session that goes on from another one
			// has that one's messages under the same IDs.
			newIDs := make(map[string]string, len(parsed.Messages))
			var failed error
			for _, m := range parsed.Messages {
				newIDs[m.ID] = "msg_" + uuid.NewString()
				m.ID, m.ThreadID = newIDs[m.ID], th.ID
				if _, err := s.store.CreateMessage(ctx, m); err != nil {
					failed = err
				}
			}
			for i, call := range parsed.TurnItems {
				// The provider's call ID was only needed to match the result.
				id := "item_" + uuid.NewString()
				it := protocol.TurnItem{
					ID: id, ThreadID: th.ID, MessageID: newIDs[call.MessageID],
					RunID: call.RunID, Ordinal: i, Kind: call.Kind, Phase: call.Phase,
					ToolCallID: id, ToolName: call.ToolName, Title: call.Title,
					InputSummary: call.InputSummary, TouchedPaths: call.TouchedPaths,
					OutputPreview: call.OutputPreview, Error: call.Error,
					CreatedAt: call.CreatedAt, UpdatedAt: call.UpdatedAt,
				}
				if _, err := s.store.UpsertToolCall(ctx, it, call.InputJSON); err != nil {
					failed = err
				}
			}
			if failed != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s is missing some of its messages: %v", cid, failed))
			}
			importedIDs[cand.ID] = true
			importedIDs[pathKey] = true
			s.saveImportedSet(ctx, importedIDs) // one by one, in case Nova ends
			res.ImportedCount++
			res.ThreadIDs = append(res.ThreadIDs, th.ID)
			s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintInsert, th.ID, protocol.HintScopes{
				ProjectID: th.ProjectID,
				ThreadID:  th.ID,
			})
		}
		for i, msg := range res.Errors {
			res.Errors[i] = s.engine.RedactImportError(msg)
		}
		return res, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

func (s *Server) loadImportedSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	raw, err := s.store.GetSettingRaw(ctx, "imported_sessions")
	if err != nil || len(raw) == 0 {
		return out
	}
	var ids []string
	if json.Unmarshal(raw, &ids) == nil {
		for _, id := range ids {
			out[provider.ImportKey(id)] = true
		}
	}
	return out
}

func (s *Server) saveImportedSet(ctx context.Context, set map[string]bool) {
	ids := make([]string, 0, len(set))
	for k := range set {
		ids = append(ids, k)
	}
	if raw, err := json.Marshal(ids); err == nil {
		_ = s.store.SetSettingRaw(ctx, "imported_sessions", raw)
	}
}

// --- 24. settings.* ---

func (s *Server) handleSettingsRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodSettingsGet:
		prefs, err := s.store.GetPreferences(ctx)
		if err != nil {
			return nil, err
		}
		return s.shownPreferences(prefs), nil

	case protocol.MethodSettingsUpdate:
		p, err := decodeParams[protocol.SettingsUpdateParams](req.Params)
		if err != nil {
			return nil, err
		}
		patch := p.Patch
		if len(patch) == 0 {
			patch = req.Params
		}
		var named struct {
			BranchPrefix   string  `json:"branchPrefix"`
			WorktreeFolder *string `json:"worktreeFolder"`
		}
		if json.Unmarshal(patch, &named) == nil {
			if err := protocol.CheckBranchPrefix(named.BranchPrefix); err != nil {
				return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
			}
			// One that is stored already is no reason to refuse the others.
			if now, err := s.store.GetPreferences(ctx); err == nil && s.worktrees != nil && named.WorktreeFolder != nil && *named.WorktreeFolder != now.WorktreeFolder {
				if err := s.worktrees.SetUpFolder(*named.WorktreeFolder); err != nil {
					return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, err.Error(), false)
				}
			}
		}
		s.sandboxPrefMu.Lock()
		prevPrefs, prevPrefsErr := s.store.GetPreferences(ctx)
		if patchTouchesSandboxAutoSleep(patch) {
			s.bumpSandboxPrefRaisedVersion()
		}
		prefs, err := s.store.UpdatePreferences(ctx, patch)
		if err == nil && prevPrefsErr == nil {
			s.onSandboxAutoSleepChanged(ctx, prevPrefs, prefs)
			if prevPrefs.SandboxGitCredentialsEnabled() != prefs.SandboxGitCredentialsEnabled() {
				s.github.preferenceChanged(prefs.SandboxGitCredentialsEnabled())
			}
			if prevPrefs.DefaultPermissions != prefs.DefaultPermissions { // It is in every thread.
				s.engine.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, "", protocol.HintScopes{})
			}
		}
		s.sandboxPrefMu.Unlock()
		if err != nil {
			return nil, err
		}
		s.engine.SetKeepAwakeEnabled(prefs.KeepAwake)
		s.setSwitches(prefs)
		if s.worktrees != nil {
			s.worktrees.SetUseRift(prefs.UseRiftWorktrees)
			s.worktrees.SetBranchPrefix(prefs.BranchPref)
			s.worktrees.SetFolder(prefs.WorktreeFolder)
		}
		s.engine.EmitHint(ctx, protocol.TablePreferences, protocol.HintUpdate, "preferences", protocol.HintScopes{})
		return s.shownPreferences(prefs), nil

	case protocol.MethodSettingsThemeList:
		themes, err := s.store.ListCustomThemes(ctx)
		if err != nil {
			return nil, err
		}
		return protocol.SettingsThemeListResult{Themes: themes}, nil

	case protocol.MethodSettingsThemeUpsert:
		theme, err := decodeParams[protocol.CustomTheme](req.Params)
		if err != nil {
			return nil, err
		}
		saved, err := s.store.UpsertCustomTheme(ctx, theme)
		if err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableCustomThemes, protocol.HintUpdate, saved.ID, protocol.HintScopes{})
		return saved, nil

	case protocol.MethodSettingsThemeDelete:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.DeleteCustomTheme(ctx, p.ID); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableCustomThemes, protocol.HintDelete, p.ID, protocol.HintScopes{})
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodSettingsNotifList:
		p, err := decodeParams[protocol.SettingsNotifListParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.store.ListNotifications(ctx, p)

	case protocol.MethodSettingsNotifMarkRead:
		p, err := decodeParams[protocol.SettingsNotifMarkReadParams](req.Params)
		if err != nil {
			return nil, err
		}
		if err := s.store.MarkNotificationsRead(ctx, p); err != nil {
			return nil, err
		}
		s.engine.EmitHint(ctx, protocol.TableNotifications, protocol.HintUpdate, p.ID, protocol.HintScopes{})
		return protocol.OKResult{OK: true}, nil
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}

// --- 25. usage.* ---

func (s *Server) handleUsageRPC(ctx context.Context, req protocol.Request) (any, error) {
	switch req.Method {
	case protocol.MethodUsageSummary:
		p, err := decodeParams[protocol.UsageSummaryParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.store.GetUsageSummary(ctx, p)

	case protocol.MethodUsageThread:
		p, err := decodeParams[protocol.IDParams](req.Params)
		if err != nil {
			return nil, err
		}
		return s.store.GetThreadUsage(ctx, p.ID)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}
