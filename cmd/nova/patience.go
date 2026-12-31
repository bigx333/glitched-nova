package main

import (
	"time"

	"glitched-nova/internal/protocol"
)

// callPatience is how long the app waits for a call that can take minutes,
// whatever the place that makes it would wait. Giving up earlier has the hub
// break the work off where it is: an installer, a clone, a checkout.
func callPatience(method string, params any) time.Duration {
	const (
		work   = 10 * time.Minute // the most the hub gives an update
		github = 2 * time.Minute
	)
	switch method {
	case protocol.MethodProviderUpdateCLI:
		if p, ok := params.(protocol.ProviderUpdateCLIParams); ok && p.WhenIdle {
			return 24 * time.Hour // It waits for a turn to end first.
		}
		return work
	case protocol.MethodThreadUpdate:
		// Another project or work tree means a checkout.
		if p, ok := params.(protocol.ThreadUpdateParams); ok && (p.ProjectID != nil || p.WorktreeMode != nil) {
			return work
		}
	case protocol.MethodMessageEdit:
		if p, ok := params.(protocol.MessageEditParams); ok && p.Rollback != nil {
			return work
		}
	case protocol.MethodProjectClone, protocol.MethodProjectCreate, protocol.MethodProjectSetFolder, protocol.MethodProjectSetupRun,
		protocol.MethodProjectFindCheckout, protocol.MethodProjectBrowseDirs,
		protocol.MethodGitCheckout, protocol.MethodGitCommit, protocol.MethodGitCommitFiles, protocol.MethodGitPush, protocol.MethodGitDiff,
		protocol.MethodThreadFork, protocol.MethodThreadRollback, protocol.MethodThreadRollbackPreview, protocol.MethodThreadRollbackUndo, protocol.MethodThreadMoveHost, protocol.MethodThreadCompact,
		protocol.MethodThreadArchive, protocol.MethodThreadDelete, protocol.MethodThreadDeletePreview,
		protocol.MethodWorktreeArchive, protocol.MethodWorktreeRestore, protocol.MethodWorktreeDelete, protocol.MethodWorktreeDeletePreview, protocol.MethodWorktreeInstallRift,
		protocol.MethodHostAdd, protocol.MethodHostConnect, protocol.MethodHostTest,
		protocol.MethodSandboxCreate, protocol.MethodSandboxStart, protocol.MethodSandboxStop, protocol.MethodSandboxDelete, protocol.MethodSandboxDeletePreview,
		protocol.MethodSandboxFork, protocol.MethodSandboxSnapshotCreate, protocol.MethodSandboxStreamURL,
		protocol.MethodSandboxSetCredentials, protocol.MethodSandboxTestCredentials,
		protocol.MethodSandboxOAuthStart, protocol.MethodSandboxOAuthComplete, protocol.MethodSandboxOAuthDisconnect,
		protocol.MethodPoolLoginClaudeStart, protocol.MethodPoolLoginClaudeComplete,
		protocol.MethodPoolLoginCodexStart, protocol.MethodPoolLoginCodexPoll, protocol.MethodPoolAccountRefreshUsage,
		protocol.MethodProviderProbe, protocol.MethodProviderCheckUpdates,
		protocol.MethodSkillInstall, protocol.MethodSkillUpdate, protocol.MethodSkillCheckUpdates, protocol.MethodSkillSearch,
		protocol.MethodMCPProbe, protocol.MethodReplyActionPress, protocol.MethodDriveSyncMount:
		return work
	case protocol.MethodProjectSearchGitHub, protocol.MethodPRList, protocol.MethodPRGet, protocol.MethodPRDiff,
		protocol.MethodPRChecks, protocol.MethodPRComments, protocol.MethodPRComment, protocol.MethodPRReview,
		protocol.MethodPRAction, protocol.MethodPRMerge, protocol.MethodPRMergeSeen, protocol.MethodPRCreate, protocol.MethodPRPushCreate, protocol.MethodPRDraft:
		return github
	}
	return 0
}
