package protocol

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

// RPC method constants organized by domain namespace.
const (
	// daemon.*
	MethodDaemonInfo     = "daemon.info"
	MethodDaemonHealth   = "daemon.health"
	MethodDaemonShutdown = "daemon.shutdown"

	// project.*
	MethodProjectList         = "project.list"
	MethodProjectGet          = "project.get"
	MethodProjectCreate       = "project.create"
	MethodProjectUpdate       = "project.update"
	MethodProjectSetFolder    = "project.setFolder"
	MethodProjectDelete       = "project.delete"
	MethodProjectRestore      = "project.restore"
	MethodProjectFindCheckout = "project.findCheckouts"
	MethodProjectClone        = "project.clone"
	MethodProjectSearchGitHub = "project.searchGitHub"
	MethodProjectBrowseDirs   = "project.browseDirs"
	MethodProjectInspectDir   = "project.inspectDir"
	MethodProjectSetupGet     = "project.setupGet"
	MethodProjectSetupUpdate  = "project.setupUpdate"
	MethodProjectSetupRun     = "project.setupRun"
	MethodProjectEnvList      = "project.envList"
	MethodProjectEnvSet       = "project.envSet"
	MethodProjectEnvDelete    = "project.envDelete"
	// Only the user turns the sync with GitHub on, so agents can't call these.
	MethodProjectGitHubSyncOffer = "project.gitHubSyncOffer"
	MethodProjectGitHubSyncStart = "project.gitHubSyncStart"
	MethodProjectGitHubSyncStop  = "project.gitHubSyncStop"

	// worktree.*
	MethodWorktreeList        = "worktree.list"
	MethodWorktreeEnsure      = "worktree.ensure"
	MethodWorktreeArchive     = "worktree.archive"
	MethodWorktreeRestore     = "worktree.restore"
	MethodWorktreeDelete      = "worktree.delete"
	MethodWorktreeDeletePreview = "worktree.deletePreview"
	MethodWorktreeInstallRift = "worktree.installRift"

	// thread.*
	MethodThreadList            = "thread.list"
	MethodThreadGet             = "thread.get"
	MethodThreadCreate          = "thread.create"
	MethodThreadUpdate          = "thread.update"
	MethodThreadDelete          = "thread.delete"
	MethodThreadDeletePreview    = "thread.deletePreview"
	MethodThreadArchive         = "thread.archive"
	MethodThreadPin             = "thread.pin"
	MethodThreadSettle          = "thread.settle"
	MethodThreadMarkRead        = "thread.markRead"
	MethodThreadFork            = "thread.fork"
	MethodThreadCreateSide      = "thread.createSide"
	MethodThreadChildren        = "thread.children"
	MethodThreadStop            = "thread.stop"
	MethodThreadStopBackground  = "thread.stopBackground"
	MethodThreadCompact         = "thread.compact"
	MethodThreadAtLimitReset    = "thread.atLimitReset"
	MethodThreadRegenerateTitle = "thread.regenerateTitle"
	// The rollback has a new name, so that an older Nova doesn't do it: it would
	// neither check nor keep a copy.
	MethodThreadRollback        = "thread.rollbackTo"
	MethodThreadRollbackUnasked = "thread.rollback" // from older apps, refused
	MethodThreadRollbackPreview = "thread.rollbackPreview"
	MethodThreadRollbackState   = "thread.rollbackState"
	MethodThreadRollbackUndo    = "thread.rollbackUndo"
	MethodThreadReadToolOutput  = "thread.readToolOutput"
	MethodThreadReadToolInput   = "thread.readToolInput"
	MethodThreadContextPreview   = "thread.contextPreview"
	MethodThreadMoveHost         = "thread.moveHost"
	MethodThreadNotify           = "thread.notify"
	MethodCrewNews               = "crew.news"
	MethodThreadPromptSuggestion = "thread.promptSuggestion"

	// subagent.*
	MethodSubagentDraft   = "subagent.draft"
	MethodSubagentStart   = "subagent.start"
	MethodSubagentMessage = "subagent.message"
	MethodSubagentRead    = "subagent.read"
	MethodSubagentList    = "subagent.list"
	MethodSubagentStop    = "subagent.stop"
	MethodSubagentDiff    = "subagent.diff"
	MethodSubagentOpenPR  = "subagent.openPR"

	// host.*
	MethodHostList              = "host.list"
	MethodHostGet               = "host.get"
	MethodHostAdd               = "host.add"
	MethodHostUpdate            = "host.update"
	MethodHostRemove            = "host.remove"
	MethodHostForgetDeleted     = "host.forgetDeleted"
	MethodHostTest              = "host.test"
	MethodHostConnect           = "host.connect"
	MethodHostDisconnect        = "host.disconnect"
	MethodHostPairCreate        = "host.pairCreate"
	MethodHostPairRedeem        = "host.pairRedeem"
	MethodHostPairRevoke        = "host.pairRevoke"
	MethodHostDiscoverTailscale = "host.discoverTailscale"

	// sandbox.*
	MethodSandboxProviders         = "sandbox.providers"
	MethodSandboxSetCredentials    = "sandbox.setCredentials"
	MethodSandboxDeleteCredentials = "sandbox.deleteCredentials"
	MethodSandboxTestCredentials   = "sandbox.testCredentials"
	MethodSandboxList              = "sandbox.list"
	MethodSandboxCreate            = "sandbox.create"
	MethodSandboxStart             = "sandbox.start"
	MethodSandboxStop              = "sandbox.stop"
	MethodSandboxDelete            = "sandbox.delete"
	MethodSandboxDeletePreview     = "sandbox.deletePreview"
	MethodSandboxFork              = "sandbox.fork"
	MethodSandboxSnapshotCreate    = "sandbox.snapshotCreate"
	MethodSandboxSnapshotList      = "sandbox.snapshotList"
	MethodSandboxSnapshotDelete    = "sandbox.snapshotDelete"
	MethodSandboxStreamURL         = "sandbox.streamUrl"
	MethodSandboxOAuthStart        = "sandbox.oauthStart"
	MethodSandboxOAuthComplete     = "sandbox.oauthComplete"
	MethodSandboxOAuthStatus       = "sandbox.oauthStatus"
	MethodSandboxOAuthDisconnect   = "sandbox.oauthDisconnect"
	MethodSandboxExec              = "sandbox.exec"
	MethodSandboxGitHubAccess      = "sandbox.githubAccess"
	MethodSandboxAccount           = "sandbox.account"

	// launch.*
	MethodLaunchStart   = "launch.start"
	MethodLaunchList    = "launch.list"
	MethodLaunchRetry   = "launch.retry"
	MethodLaunchDismiss = "launch.dismiss"

	// message.*
	MethodMessageList        = "message.list"
	MethodMessageSend        = "message.send"
	MethodMessageSteer       = "message.steer"
	MethodMessageEdit        = "message.edit"
	MethodMessageRetry       = "message.retry"
	MethodMessageSwitchVer   = "message.switchVersion"
	MethodMessageQueueList   = "message.queueList"
	MethodMessageQueueCancel = "message.queueCancel"
	MethodMessageQueueNow    = "message.queueSendNow"
	MethodMessageQueueEdit   = "message.queueEdit"

	// MethodMessageInterruptSteer interrupts the running turn to deliver a
	// steered message the provider has not taken yet (Message.SteerPending).
	MethodMessageInterruptSteer = "message.interruptSteer"

	// reply_action.* (clickable buttons an agent attaches to its reply).
	// Press is ScopeFull only: an agent may offer buttons, never press them.
	MethodReplyActionCreate = "reply_action.create"
	MethodReplyActionList   = "reply_action.list"
	MethodReplyActionPress  = "reply_action.press"

	// push.*: notifications that the hub sends to phones. Only for the user's
	// own apps.
	MethodPushStatus         = "push.status"
	MethodPushSetKeys        = "push.setKeys"
	MethodPushRemoveKeys     = "push.removeKeys"
	MethodPushSetAppleKey    = "push.setAppleKey"
	MethodPushRemoveAppleKey = "push.removeAppleKey"
	MethodPushRegister       = "push.register"
	MethodPushUnregister     = "push.unregister"
	MethodPushTest           = "push.test"
	MethodPushSignOut        = "push.signOut"

	// request.* (interactive takeovers: clarify, permission, env_request)
	MethodRequestList    = "request.list"
	MethodRequestGet     = "request.get"
	MethodRequestCreate  = "request.create"
	MethodRequestResolve = "request.resolve"
	MethodRequestDismiss = "request.dismiss"
	MethodRequestCollect = "request.collect"

	// folder.*
	MethodFolderList       = "folder.list"
	MethodFolderCreate     = "folder.create"
	MethodFolderUpdate     = "folder.update"
	MethodFolderDelete     = "folder.delete"
	MethodFolderReorder    = "folder.reorder"
	MethodFolderAssign     = "folder.assignThread"
	MethodFolderUnassign   = "folder.unassignThread"

	// tag.*
	MethodTagList     = "tag.list"
	MethodTagCreate   = "tag.create"
	MethodTagUpdate   = "tag.update"
	MethodTagDelete   = "tag.delete"
	MethodTagAssign   = "tag.assign"
	MethodTagUnassign = "tag.unassign"

	// captain.*
	MethodCaptainList          = "captain.list"
	MethodCaptainCreate        = "captain.create"
	MethodCaptainUpdate        = "captain.update"
	MethodCaptainPromoteThread = "captain.promoteThread"
	MethodCaptainDemote        = "captain.demote"
	MethodCaptainCrewList      = "captain.crewList"
	MethodCaptainCrewAdd       = "captain.crewAdd"
	MethodCaptainCrewRemove    = "captain.crewRemove"
	MethodCaptainCrewMove      = "captain.crewMove"

	// provider.*
	MethodProviderList          = "provider.list"
	MethodProviderProbe         = "provider.probe"
	MethodProviderModels        = "provider.models"
	MethodProviderCapabilities  = "provider.capabilities"
	MethodProviderSetModelFlags = "provider.setModelFlags"
	MethodProviderPrewarm       = "provider.prewarm"
	MethodProviderCheckUpdates  = "provider.checkUpdates"
	MethodProviderUpdateCLI     = "provider.updateCLI"
	MethodProviderRateLimits    = "provider.rateLimits"

	// import.*
	MethodImportScan = "import.scan"
	MethodImportRun  = "import.run"

	// terminal.*
	MethodTerminalList   = "terminal.list"
	MethodTerminalCreate = "terminal.create"
	MethodTerminalAttach = "terminal.attach" // streaming
	MethodTerminalWrite  = "terminal.write"
	MethodTerminalResize = "terminal.resize"
	MethodTerminalClose  = "terminal.close"

	// git.*
	MethodGitStatus      = "git.status"
	MethodGitBranches    = "git.branches"
	MethodGitCheckout    = "git.checkout"
	MethodGitDiff        = "git.diff"
	MethodGitTurns       = "git.turns"
	MethodGitCheckpoints = "git.checkpoints"
	MethodGitCommit      = "git.commit"
	// MethodGitCommitFiles commits exactly the Paths and the Deleted. An older Nova would
	// commit what is staged too, so this is a method of its own, which it refuses.
	MethodGitCommitFiles = "git.commitFiles"
	MethodGitPush        = "git.push"
	MethodGitLog         = "git.log"
	MethodGitRevert      = "git.revertChange"

	// fs.*
	MethodFSList   = "fs.list"
	MethodFSRead   = "fs.read"
	MethodFSWrite  = "fs.write"
	MethodFSDelete = "fs.delete"
	MethodFSMkdir  = "fs.mkdir"
	MethodFSRename = "fs.rename"
	MethodFSStat   = "fs.stat"

	// search.*
	MethodSearchFiles   = "search.files"
	MethodSearchContent = "search.content"
	MethodSearchGlobal  = "search.global" // Cmd+K unified search

	// ports.*
	MethodPortsList  = "ports.list"
	MethodPortsProbe = "ports.probe"

	// pr.*
	MethodPRAutopilotGet     = "pr.autopilot.get"
	MethodPRAutopilotSet     = "pr.autopilot.set"
	MethodPRAutopilotList    = "pr.autopilot.list"
	MethodPRAutopilotTrigger = "pr.autopilot.trigger"

	MethodPRList       = "pr.list"
	MethodPRGet        = "pr.get"
	MethodPRDiff       = "pr.diff"
	MethodPRChecks     = "pr.checks"
	MethodPRComments   = "pr.comments"
	MethodPRCreate     = "pr.create"
	// An older Nova takes pr.create and pr.merge too, but doesn't push first, or
	// check what is merged. An app that promises that calls these, which it refuses.
	MethodPRPushCreate = "pr.pushCreate"
	MethodPRMergeSeen  = "pr.mergeSeen"
	MethodPRDraft      = "pr.draft"
	MethodPRComment    = "pr.comment"
	MethodPRReview     = "pr.review"
	MethodPRMerge      = "pr.merge"
	MethodPRAction     = "pr.action" // close | reopen | ready | draft | refresh
	MethodPRMarkViewed = "pr.markViewed"

	// issue.*
	MethodIssueList           = "issue.list"
	MethodIssueGet            = "issue.get"
	MethodIssueCreate         = "issue.create"
	MethodIssueUpdate         = "issue.update"
	MethodIssueDelete         = "issue.delete"
	MethodIssueMove           = "issue.move"
	MethodIssueComments       = "issue.comments"
	MethodIssueAddComment     = "issue.addComment"
	MethodIssueRelationAdd    = "issue.relationAdd"
	MethodIssueRelationDelete = "issue.relationDelete"
	MethodIssueStateList      = "issue.stateList"
	MethodIssueStateUpsert    = "issue.stateUpsert"
	MethodIssueStateDelete    = "issue.stateDelete"
	MethodIssueStateReorder   = "issue.stateReorder"
	MethodIssueLabelList      = "issue.labelList"
	MethodIssueLabelUpsert    = "issue.labelUpsert"
	MethodIssueLabelDelete    = "issue.labelDelete"

	// automation.*
	MethodAutomationList      = "automation.list"
	MethodAutomationGet       = "automation.get"
	MethodAutomationCreate    = "automation.create"
	MethodAutomationUpdate    = "automation.update"
	MethodAutomationDelete    = "automation.delete"
	MethodAutomationToggle    = "automation.toggle"
	MethodAutomationTrigger   = "automation.trigger"
	MethodAutomationRuns      = "automation.runs"
	MethodAutomationCancelRun = "automation.cancelRun"

	// drive.*
	MethodDriveSyncMount     = "drive.syncMount"
	MethodDriveVolumeList    = "drive.volumeList"
	MethodDriveVolumeCreate  = "drive.volumeCreate"
	MethodDriveTree          = "drive.tree"
	MethodDriveRead          = "drive.read"
	MethodDriveWrite         = "drive.write"
	MethodDriveDelete        = "drive.delete"
	MethodDriveVersions      = "drive.versions"
	MethodDriveRestore       = "drive.restore"

	// memory.*
	MethodMemoryList    = "memory.list"
	MethodMemoryGet     = "memory.get"
	MethodMemorySave    = "memory.save"
	MethodMemoryForget  = "memory.forget"
	MethodMemoryRestore = "memory.restore"

	// skill.*
	MethodSkillList         = "skill.list"
	MethodSkillGet          = "skill.get"
	MethodSkillSave         = "skill.save"
	MethodSkillDelete       = "skill.delete"
	MethodSkillToggle       = "skill.toggle"
	MethodSkillSearch       = "skill.search"
	MethodSkillInstall      = "skill.install"
	MethodSkillCheckUpdates = "skill.checkUpdates"
	MethodSkillUpdate       = "skill.update"

	// mcp.*
	MethodMCPList    = "mcp.list"
	MethodMCPGet     = "mcp.get"
	MethodMCPUpsert  = "mcp.upsert"
	MethodMCPDelete  = "mcp.delete"
	MethodMCPToggle  = "mcp.toggle"
	MethodMCPProbe   = "mcp.probe"
	MethodMCPTools   = "mcp.tools"
	MethodMCPCall    = "mcp.call"

	// settings.*
	MethodSettingsGet           = "settings.get"
	MethodSettingsUpdate        = "settings.update"
	MethodSettingsThemeList     = "settings.themeList"
	MethodSettingsThemeUpsert   = "settings.themeUpsert"
	MethodSettingsThemeDelete   = "settings.themeDelete"
	MethodSettingsNotifList     = "settings.notificationList"
	MethodSettingsNotifMarkRead = "settings.notificationMarkRead"

	MethodPoolStatus              = "pool.status"
	MethodPoolConfigGet           = "pool.config.get"
	MethodPoolConfigSet           = "pool.config.set"
	MethodPoolAccountList         = "pool.account.list"
	MethodPoolAccountAdd          = "pool.account.add"
	MethodPoolAccountRemove       = "pool.account.remove"
	MethodPoolAccountEnable       = "pool.account.enable"
	MethodPoolAccountDisable      = "pool.account.disable"
	MethodPoolAccountSetPriority  = "pool.account.setPriority"
	MethodPoolAccountReorder      = "pool.account.reorder"
	MethodPoolAccountRefreshUsage = "pool.account.refreshUsage"
	MethodPoolLoginClaudeStart    = "pool.login.claudeStart"
	MethodPoolLoginClaudeComplete = "pool.login.claudeComplete"
	MethodPoolLoginCodexStart     = "pool.login.codexStart"
	MethodPoolLoginCodexPoll      = "pool.login.codexPoll"
	MethodPoolLoginCodexCancel    = "pool.login.codexCancel"
	MethodPoolRoutingSet          = "pool.routing.set"
	MethodPoolBypassSet           = "pool.bypass.set"
	MethodPoolBypassGet           = "pool.bypass.get"
	MethodPoolTokenRotate         = "pool.token.rotate"

	// usage.*
	MethodUsageSummary = "usage.summary"
	MethodUsageThread  = "usage.thread"

	// subscribe.* (streaming endpoints)
	MethodSubscribeEvents        = "subscribe.events"
	MethodSubscribeThread        = "subscribe.thread"
	MethodSubscribeCommandOutput = "subscribe.commandOutput"
	MethodSubscribeGit           = "subscribe.git"
	MethodSubscribeFS            = "subscribe.fs"
)

// agentAllowedMethods defines the strict RPC allowlist callable with ipc-token-agent
// (injected MCP servers). All other methods require ScopeFull.
var agentAllowedMethods = map[string]bool{
	MethodDaemonHealth:      true,
	MethodProjectGet:        true,
	MethodThreadList:        true,
	MethodThreadGet:         true,
	MethodSubagentDraft:     true,
	MethodSubagentStart:     true,
	MethodSubagentMessage:   true,
	MethodSubagentRead:      true,
	MethodSubagentList:      true,
	MethodSubagentStop:      true,
	MethodSubagentDiff:      true,
	MethodThreadCreate:      true,
	MethodThreadUpdate:      true,
	MethodThreadArchive:     true,
	MethodThreadChildren:    true,
	MethodThreadStop:        true,
	MethodThreadNotify:      true,
	MethodCrewNews:          true,
	MethodMessageList:       true,
	MethodMessageSend:       true,
	MethodReplyActionCreate: true,
	MethodReplyActionList:   true,
	MethodRequestList:       true,
	MethodRequestGet:        true,
	MethodRequestCreate:     true,
	MethodRequestCollect:    true,
	MethodCaptainList:       true,
	MethodCaptainCreate:     true,
	MethodCaptainCrewList:   true,
	MethodCaptainCrewAdd:    true,
	MethodCaptainCrewStart:  true,
	MethodCaptainCrewRemove: true,
	MethodMemoryList:        true,
	MethodMemoryGet:         true,
	MethodMemorySave:        true,
	MethodMemoryForget:      true,
	MethodDriveSyncMount:    true,
	MethodDriveVolumeList:   true,
	MethodDriveVolumeCreate: true,
	MethodDriveTree:         true,
	MethodDriveRead:         true,
	MethodDriveWrite:        true,
	MethodIssueList:         true,
	MethodIssueGet:          true,
	MethodIssueCreate:       true,
	MethodIssueUpdate:       true,
	MethodIssueAddComment:   true,
	MethodPRAutopilotGet:     true,
	MethodPRAutopilotTrigger: true,

	MethodPRList:            true,
	MethodPRGet:             true,
	MethodPRChecks:          true,
	MethodPRComments:        true,
	MethodPRComment:         true,
	MethodAutomationList:    true,
	MethodAutomationCreate:  true,
	MethodAutomationUpdate:  true,
	MethodAutomationTrigger: true,
	MethodSearchFiles:       true,
	MethodSearchContent:     true,
	MethodGitStatus:         true,
	MethodGitDiff:           true,
	MethodPortsList:            true,
	MethodSkillList:            true,
	MethodProviderCapabilities: true,
	MethodUsageThread:          true,
	MethodHostList:          true,
	MethodHostGet:           true,
	MethodSandboxProviders:  true,
	MethodSandboxList:       true,
	MethodSandboxCreate:     true,
	MethodSandboxStart:      true,
	MethodSandboxStop:       true,
	MethodPoolStatus:        true,
	MethodVisualPublish:     true,
	MethodArtifactList:      true,
	MethodArtifactSave:      true,
	MethodArtifactAttachPR:  true,
}

// AgentMethods returns the methods that agents may call, in no order.
func AgentMethods() []string { return slices.Collect(maps.Keys(agentAllowedMethods)) }

// RequiredScope returns the minimum Scope required to invoke method.
func RequiredScope(method string) Scope {
	if agentAllowedMethods[method] {
		return ScopeAgent
	}
	return ScopeFull
}

// --- Common helper structs ---

// OKResult is returned by mutation methods that have no richer payload.
type OKResult struct {
	OK bool `json:"ok"`
}

// ThreadDeleteParams deletes a thread. When that would also destroy the
// sandbox it ran on, the call is refused with SandboxDeleteNeedsConfirm until
// Agreed covers it. The older DeleteSandbox flag can only confirm stopping no
// chats. RemoveSandboxes has the IDs of those that Nova may only
// remove from its own list (SandboxDeletePreview.OnlyRemove). DeleteSandbox
// doesn't count for them.
type ThreadDeleteParams struct {
	ID              string   `json:"id"`
	DeleteSandbox   bool     `json:"deleteSandbox,omitempty"`
	RemoveSandboxes []string `json:"removeSandboxes,omitempty"`
	// AllowHistoryLoss goes with DeleteSandbox; see SandboxDeleteParams.
	AllowHistoryLoss bool `json:"allowHistoryLoss,omitempty"`
	// Agreed has the ID of each thing that the user agreed to lose: WorkLoss.ID and
	// SandboxDeletePreview.AgreeID. With one for a sandbox, the fields above, which
	// don't say for which sandbox they are, count for nothing.
	Agreed []string `json:"agreed,omitempty"`
}

// ThreadDeletePreviewParams asks what would go with threads if all of them were
// deleted. ThreadDeleteParams says how to agree to it.
type ThreadDeletePreviewParams struct {
	IDs []string `json:"ids"`
}

type ThreadDeletePreviewResult struct {
	Losses    []WorkLoss             `json:"losses,omitempty"`
	Sandboxes []SandboxDeletePreview `json:"sandboxes,omitempty"`
}

// IDParams addresses a single resource by ID.
type IDParams struct {
	ID string `json:"id"`
}

// --- daemon.* ---

type DaemonShutdownParams struct {
	Force bool `json:"force,omitempty"`
}

// --- project.* ---

type ProjectListParams struct {
	HostID          string `json:"hostId,omitempty"`
	IncludeArchived bool   `json:"includeArchived,omitempty"`
}

type ProjectListResult struct {
	Projects []Project `json:"projects"`
	// Answered has the IDs of the other machines whose projects are among these.
	// Those of any other machine are missing. It is nil if nobody asked them, and
	// from an older hub, which doesn't say.
	Answered []string `json:"answered"`
}

type ProjectCreateParams struct {
	HostID        string `json:"hostId,omitempty"`
	Name          string `json:"name"`
	Code          string `json:"code,omitempty"`
	Description   string `json:"description,omitempty"`
	RootPath      string `json:"rootPath,omitempty"`
	RepoURL       string `json:"repoUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Icon          string `json:"icon,omitempty"`
	Color         string `json:"color,omitempty"`
	InitGit       bool   `json:"initGit,omitempty"`
}

type ProjectUpdateParams struct {
	ID            string  `json:"id"`
	Name          *string `json:"name,omitempty"`
	Code          *string `json:"code,omitempty"`
	Description   *string `json:"description,omitempty"`
	DefaultBranch *string `json:"defaultBranch,omitempty"`
	Icon          *string `json:"icon,omitempty"`
	Color         *string `json:"color,omitempty"`
	LogoPath      *string `json:"logoPath,omitempty"`
}

// ProjectSetFolderParams names the folder that a project's own was moved to, on
// the machine that has the project.
type ProjectSetFolderParams struct {
	ID       string `json:"id"`
	RootPath string `json:"rootPath"`
}

type ProjectFindCheckoutsParams struct {
	HostID      string   `json:"hostId,omitempty"`
	SearchRoots []string `json:"searchRoots,omitempty"`
	RepoFilter  string   `json:"repoFilter,omitempty"`
	MaxDepth    int      `json:"maxDepth,omitempty"`
}

type ProjectFindCheckoutsResult struct {
	Checkouts []CheckoutInfo `json:"checkouts"`
}

type ProjectCloneParams struct {
	HostID    string `json:"hostId,omitempty"`
	RemoteURL string `json:"remoteUrl"`
	TargetDir string `json:"targetDir,omitempty"`
	BaseDir   string `json:"baseDir,omitempty"`
	Branch    string `json:"branch,omitempty"`
	// NoTag makes the clone fail if Branch is a tag, as if it weren't there.
	NoTag    bool   `json:"noTag,omitempty"`
	LaunchID string `json:"launchId,omitempty"`
	// CreateProject also registers the clone as a project, so a client that
	// goes away meanwhile does not leave a clone without one. The hub fills in
	// the host and path, and the name, URL and branch when they are empty.
	CreateProject *ProjectCreateParams `json:"createProject,omitempty"`
	// SetUp also gives that project the setup scripts that project.inspectDir
	// suggests for the clone. Its Setup in the result says that it has them.
	SetUp bool `json:"setUp,omitempty"`
}

type ProjectCloneResult struct {
	Path     string       `json:"path"`
	Checkout CheckoutInfo `json:"checkout"`
	Project  *Project     `json:"project,omitempty"` // with CreateProject
}

type ProjectSearchGitHubParams struct {
	HostID string `json:"hostId,omitempty"`
	Query  string `json:"query,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type ProjectSearchGitHubResult struct {
	Repos           []GitHubRepo `json:"repos"`
	GHAvailable     bool         `json:"ghAvailable"`
	GHAuthenticated bool         `json:"ghAuthenticated"`
	Account         string       `json:"account,omitempty"`
	Error           string       `json:"error,omitempty"`
}

type ProjectBrowseDirsParams struct {
	HostID     string `json:"hostId,omitempty"`
	Path       string `json:"path,omitempty"`
	ShowHidden bool   `json:"showHidden,omitempty"`
}

type ProjectBrowseDirsResult struct {
	Path       string            `json:"path"`
	ParentPath string            `json:"parentPath,omitempty"`
	HomePath   string            `json:"homePath,omitempty"`
	QuickRoots []string          `json:"quickRoots,omitempty"`
	Entries    []ProjectDirEntry `json:"entries"`
}

type ProjectInspectDirParams struct {
	HostID string `json:"hostId,omitempty"`
	Path   string `json:"path"`
}

type ProjectInspectDirResult struct {
	Path                   string   `json:"path"`
	Exists                 bool     `json:"exists"`
	IsDir                  bool     `json:"isDir"`
	IsGitRepo              bool     `json:"isGitRepo"`
	SuggestedName          string   `json:"suggestedName,omitempty"`
	RepoFullName           string   `json:"repoFullName,omitempty"`
	RemoteURL              string   `json:"remoteUrl,omitempty"`
	Branch                 string   `json:"branch,omitempty"`
	DefaultBranch          string   `json:"defaultBranch,omitempty"`
	CutOffWorktrees        int      `json:"cutOffWorktrees,omitempty"` // The user's own that lost the repository when it moved here.
	DetectedStack          []string `json:"detectedStack,omitempty"`
	SuggestedInstallScript string   `json:"suggestedInstallScript,omitempty"`
	SuggestedRunScript     string   `json:"suggestedRunScript,omitempty"`
	SuggestedSetupNote     string   `json:"suggestedSetupNote,omitempty"`
}

type ProjectSetupUpdateParams struct {
	ProjectID     string             `json:"projectId"`
	Hooks         []ProjectSetupHook `json:"hooks,omitempty"`
	InstallScript string             `json:"installScript,omitempty"`
	RunScript     string             `json:"runScript,omitempty"`
}

type ProjectSetupRunParams struct {
	ProjectID    string `json:"projectId"`
	WorktreePath string `json:"worktreePath,omitempty"`
}

type ProjectEnvListParams struct {
	Scope   EnvVarScope `json:"scope"`
	ScopeID string      `json:"scopeId,omitempty"`
	Reveal  bool        `json:"reveal,omitempty"`
}

type ProjectEnvListResult struct {
	Vars []EnvVar `json:"vars"`
}

type ProjectEnvSetParams struct {
	Scope   EnvVarScope `json:"scope"`
	ScopeID string      `json:"scopeId,omitempty"`
	Key     string      `json:"key"`
	Value   string      `json:"value"`
	Secret  bool        `json:"secret,omitempty"`
}

type ProjectEnvDeleteParams struct {
	Scope   EnvVarScope `json:"scope"`
	ScopeID string      `json:"scopeId,omitempty"`
	Key     string      `json:"key"`
}

// --- worktree.* ---

type WorktreeListParams struct {
	HostID          string `json:"hostId,omitempty"`
	ProjectID       string `json:"projectId,omitempty"`
	IncludeArchived bool   `json:"includeArchived,omitempty"`
}

type WorktreeListResult struct {
	Worktrees []Worktree `json:"worktrees"`
}

type WorktreeEnsureParams struct {
	HostID     string `json:"hostId,omitempty"`
	ProjectID  string `json:"projectId"`
	ThreadID   string `json:"threadId,omitempty"`
	Name       string `json:"name,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Branch     string `json:"branch,omitempty"`
}

// WorktreeDeleteParams deletes a worktree. If work would go with it, the call is
// refused with WorkLossNeedsConfirm, unless Agreed has the ID of the loss or
// Force is set, which deletes whatever is there.
type WorktreeDeleteParams struct {
	ID           string `json:"id"`
	Force        bool   `json:"force,omitempty"`
	DeleteBranch bool   `json:"deleteBranch,omitempty"`
	Agreed     []string `json:"agreed,omitempty"`
}

type WorktreeInstallRiftParams struct {
	HostID string `json:"hostId,omitempty"`
}

type WorktreeInstallRiftResult struct {
	Installed     bool   `json:"installed"`
	AlreadyExists bool   `json:"alreadyExists,omitempty"`
	Version       string `json:"version,omitempty"`
	BinaryPath    string `json:"binaryPath,omitempty"`
	Method        string `json:"method,omitempty"` // "github-release" | "existing"
	ManualCommand string `json:"manualCommand,omitempty"`
}

// --- thread.* ---

type ThreadListParams struct {
	HostID          string       `json:"hostId,omitempty"`
	ProjectID       string       `json:"projectId,omitempty"`
	FolderID        string       `json:"folderId,omitempty"`
	TagID           string       `json:"tagId,omitempty"`
	CaptainID       string       `json:"captainId,omitempty"`
	Kind            ThreadKind   `json:"kind,omitempty"`
	Status          ThreadStatus `json:"status,omitempty"`
	Query           string       `json:"query,omitempty"`
	IncludeArchived bool         `json:"includeArchived,omitempty"`
	IncludeSubagent bool         `json:"includeSubagents,omitempty"`
	Limit           int          `json:"limit,omitempty"`
	Offset          int          `json:"offset,omitempty"`
}

type ThreadListResult struct {
	Threads []Thread `json:"threads"`
	Total   int      `json:"total"`
}

type ThreadCreateParams struct {
	// ID is chosen by the hub for a Captain on another machine. Agents can't.
	ID             string          `json:"id,omitempty"`
	HostID         string          `json:"hostId,omitempty"`
	Kind           ThreadKind      `json:"kind,omitempty"`
	ProjectID      string          `json:"projectId,omitempty"`
	ParentThreadID string          `json:"parentThreadId,omitempty"`
	CaptainID      string          `json:"captainId,omitempty"`
	FolderID       string          `json:"folderId,omitempty"`
	Tags           []string        `json:"tags,omitempty"`
	Title          string          `json:"title,omitempty"`
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	Speed          ModelSpeed      `json:"speed,omitempty"`
	PermissionMode PermissionMode  `json:"permissionMode,omitempty"`
	WorktreeMode   string          `json:"worktreeMode,omitempty"` // "worktree" | "checkout" | "existing_worktree" | "scratch"
	WorktreeName   string          `json:"worktreeName,omitempty"` // Of a new one. Empty means the title.
	WorktreePath   string          `json:"worktreePath,omitempty"`
	BaseBranch     string          `json:"baseBranch,omitempty"`
	InitialPrompt  string          `json:"initialPrompt,omitempty"`
	// StartedBy tells another machine whose the first message is.
	StartedBy      RunStarter      `json:"startedBy,omitempty"`
	AttachmentIDs  []string        `json:"attachmentIds,omitempty"`
	CaptainMeta    *CaptainMeta    `json:"captainMeta,omitempty"`
	LaunchID       string          `json:"launchId,omitempty"`
	// Pull is the pull request that a new worktree is for. The hub fetches it.
	Pull *PullHead `json:"pull,omitempty"`

	// AccessBeforePlan is what a thread that begins in plan mode has after it.
	// Agents can't choose it. Empty means Supervised.
	AccessBeforePlan PermissionMode `json:"accessBeforePlan,omitempty"`
}

// PullHead names a pull request of Repo and the branch it comes from.
type PullHead struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Branch string `json:"branch"`
	Fork   bool   `json:"fork,omitempty"` // Branch is in another repository.
}

type ThreadUpdateParams struct {
	ID             string           `json:"id"`
	Title          *string          `json:"title,omitempty"`
	TitleCustom    *bool            `json:"titleCustom,omitempty"`
	FolderID       *string          `json:"folderId,omitempty"`
	ProjectID      *string          `json:"projectId,omitempty"`
	WorktreePath   *string          `json:"worktreePath,omitempty"`
	WorktreeMode   *string          `json:"worktreeMode,omitempty"`
	Branch         *string          `json:"branch,omitempty"`
	BaseBranch     *string          `json:"baseBranch,omitempty"`
	ProviderID     *string            `json:"providerId,omitempty"`
	ModelID        *string            `json:"modelId,omitempty"`
	Effort         *ReasoningEffort   `json:"effort,omitempty"`
	Speed          *ModelSpeed        `json:"speed,omitempty"`
	PermissionMode *PermissionMode    `json:"permissionMode,omitempty"`
	Disposition    *ThreadDisposition `json:"disposition,omitempty"`
	SnoozedUntil   *time.Time         `json:"snoozedUntil,omitempty"`
	ClearSnooze    bool               `json:"clearSnooze,omitempty"`
	CompactAt      *int64             `json:"compactAt,omitempty"`
	Todos          *[]TodoItem      `json:"todos,omitempty"`
	TodoChange     json.RawMessage  `json:"todoChange,omitempty"` // What older apps send to change an agent's list. It is refused.
	PaneLayoutJSON json.RawMessage  `json:"paneLayoutJson,omitempty"`

	// KeepLowerAccess has PermissionMode not replace one that allows less. A
	// machine without CapabilityKeepLowerAccess ignores it.
	KeepLowerAccess bool `json:"keepLowerAccess,omitempty"`
	// LeavePlan ends the time in plan mode with this PlanEntry, and nothing else:
	// the thread's machine gives it back what it had before, or Supervised if it
	// doesn't know. PermissionMode goes along as Supervised for an older machine,
	// which ignores LeavePlan.
	LeavePlan *string `json:"leavePlan,omitempty"`
	// PlanEntry is the new ID that the thread gets as its PlanEntry if this
	// change is what begins plan mode.
	PlanEntry *string `json:"planEntry,omitempty"`
}

type ThreadToggleParams struct {
	ID    string `json:"id"`
	Value bool   `json:"value"`
	// IfLastMessage has thread.archive refuse with a conflict if the thread has
	// a newer message than this one, or work to do. Older daemons ignore it.
	IfLastMessage *string `json:"ifLastMessage,omitempty"`
}

type ThreadMarkReadParams struct {
	ID     string `json:"id"`
	Unread bool   `json:"unread,omitempty"`
	// AnsweredAt is that of the thread that the user saw: a later answer stays
	// unread. Without it, all there is counts as read.
	AnsweredAt *time.Time `json:"answeredAt,omitempty"`
}

type ThreadForkParams struct {
	ThreadID      string `json:"threadId"`
	FromMessageID string `json:"fromMessageId,omitempty"`
	Title         string `json:"title,omitempty"`
	NewWorktree   bool   `json:"newWorktree,omitempty"`
}

type ThreadCreateSideParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Title          string `json:"title,omitempty"`
	InitialPrompt  string `json:"initialPrompt,omitempty"`
}

type ThreadChildrenResult struct {
	Children []Thread `json:"children"`
}

type ThreadStopParams struct {
	ThreadID string `json:"threadId"`
	Teardown bool   `json:"teardown,omitempty"` // false = TurnControl.StopTurn, true = full runtime kill
}

// ThreadStopBackgroundParams never go to thread.stop: an old daemon
// would ignore the task and interrupt the entire thread.
type ThreadStopBackgroundParams struct {
	ThreadID string `json:"threadId"`
	StopID   string `json:"stopId"`
}

// ThreadAtLimitResetParams choose whether a run that ended at a usage limit goes on
// by itself when that resets. See Thread.LastRunLimit.
type ThreadAtLimitResetParams struct {
	ThreadID string `json:"threadId"`
	RunID    string `json:"runId"`
	Continue bool   `json:"continue"`
}

type ThreadCompactParams struct {
	ThreadID     string `json:"threadId"`
	Instructions string `json:"instructions,omitempty"`
}

type ThreadRollbackParams struct {
	ThreadID     string `json:"threadId"`
	CheckpointID string `json:"checkpointId"` // A preview without it is of the latest.
	// BeforeMessageID has a preview choose the last checkpoint from before the turn
	// of that message.
	BeforeMessageID string `json:"beforeMessageId,omitempty"`
	// State is that of the ThreadRollbackPreview that the user agreed to. The
	// machine refuses with ErrCodeConflict if the files have changed since.
	State string `json:"state,omitempty"`
	// WithoutUndo says that the user knows that no copy can be kept.
	WithoutUndo bool `json:"withoutUndo,omitempty"`
}

// ThreadRollbackPreview is what a rollback would do.
type ThreadRollbackPreview struct {
	CheckpointID string         `json:"checkpointId"` // "" if there is none to go back to
	CheckpointAt *time.Time     `json:"checkpointAt,omitempty"` // only of the one before BeforeMessageID, which an older Nova doesn't know
	Files        []RollbackFile `json:"files,omitempty"`
	Commits      int            `json:"commits,omitempty"` // made since the checkpoint; they stay in Git
	Running      bool           `json:"running,omitempty"` // a run would be stopped
	State        string         `json:"state"`
	// CopyBytes is the size of the copy that undoes it. Above CopyLimit none is
	// kept.
	CopyBytes int64 `json:"copyBytes,omitempty"`
	CopyLimit int64 `json:"copyLimit,omitempty"`
}

// Agreed is the rollback that p shows, for a user who agrees to it.
func (p ThreadRollbackPreview) Agreed(threadID string) ThreadRollbackParams {
	return ThreadRollbackParams{ThreadID: threadID, CheckpointID: p.CheckpointID, State: p.State, WithoutUndo: p.CopyBytes > p.CopyLimit}
}

// RollbackAction is what a rollback does to a file.
type RollbackAction string

const (
	RollbackChanges  RollbackAction = "changes"
	RollbackDeletes  RollbackAction = "deletes"
	RollbackRestores RollbackAction = "restores" // It isn't there now.
	RollbackUnstages RollbackAction = "unstages" // The file stays, and what is staged of it changes.
)

type RollbackFile struct {
	Path   string         `json:"path"`
	Action RollbackAction `json:"action"`
	// Uncommitted says that the file has edits that no commit has.
	Uncommitted bool `json:"uncommitted,omitempty"`
}

// RollbackUndo is a rollback that can be undone.
type RollbackUndo struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Files int       `json:"files"`
}

type ThreadRollbackResult struct {
	OK   bool          `json:"ok"`
	Undo *RollbackUndo `json:"undo,omitempty"` // An older Nova keeps none.
}

// ThreadRollbackStateResult has the last rollback of a thread, unless its undo
// would lose what was done since.
type ThreadRollbackStateResult struct {
	Undo *RollbackUndo `json:"undo,omitempty"`
}

type ThreadRollbackUndoParams struct {
	ThreadID string `json:"threadId"`
	UndoID   string `json:"undoId"`
}

type ThreadReadToolOutputParams struct {
	ThreadID string `json:"threadId"`
	ItemID   string `json:"itemId"`
	Offset   int64  `json:"offset,omitempty"`
	Limit    int64  `json:"limit,omitempty"`
}

type ThreadReadToolOutputResult struct {
	Content    string `json:"content"`
	NextOffset int64  `json:"nextOffset"`
	EOF        bool   `json:"eof"`
}

type ThreadReadToolInputParams struct {
	ThreadID string `json:"threadId"`
	ItemID   string `json:"itemId"`
}

// ThreadReadToolInputResult has the arguments of a tool call as a JSON object,
// with long texts in it cut, or "" if none are kept.
type ThreadReadToolInputResult struct {
	Input string `json:"input"`
}

type ThreadContextPreviewResult struct {
	SystemPrompt string   `json:"systemPrompt"`
	Files        []string `json:"files,omitempty"`
	Skills       []string `json:"skills,omitempty"`
	MemoryCount  int      `json:"memoryCount"`
}

type ThreadMoveHostParams struct {
	ThreadID          string `json:"threadId"`
	TargetHostID      string `json:"targetHostId"`
	TargetProjectID   string `json:"targetProjectId,omitempty"`
	TargetPath        string `json:"targetPath,omitempty"`
	WorktreeMode      string `json:"worktreeMode,omitempty"` // "worktree" | "checkout" | "scratch"
	IncludeDirtyPatch bool   `json:"includeDirtyPatch,omitempty"`
	IncludeUnpushed   bool   `json:"includeUnpushed,omitempty"`
	ArchiveSource     bool   `json:"archiveSource,omitempty"`
	ForceStop         bool   `json:"forceStop,omitempty"`
	ProviderID        string `json:"providerId,omitempty"`
	ModelID           string `json:"modelId,omitempty"`

	// What the hub has on record for a Captain, never the caller's to say: the ID
	// for it on the other machine, how to read its access, and the only machine to
	// read it from. Other machines may say that they have it too.
	CaptainID     string                                        `json:"-"`
	CaptainAccess func(context.Context) (PermissionMode, error) `json:"-"`
	SourceHostID  string                                        `json:"-"`
	SourceRunsIt  bool                                          `json:"-"` // or it only knows the way to the thread
	// NoCaptain refuses the move if the thread turns out to be a Captain.
	NoCaptain error `json:"-"`
}

type ThreadMoveHostResult struct {
	SourceThreadID     string   `json:"sourceThreadId"`
	SourceHostID       string   `json:"sourceHostId,omitempty"`
	TargetThread       Thread   `json:"targetThread"`
	TargetHostID       string   `json:"targetHostId"`
	TargetWorktreePath string   `json:"targetWorktreePath,omitempty"`
	CommitsTransferred int      `json:"commitsTransferred,omitempty"`
	PatchApplied       bool     `json:"patchApplied"`
	AttachmentsCopied  int      `json:"attachmentsCopied,omitempty"`
	OnlyInOldThread    string   `json:"onlyInOldThread,omitempty"` // What of the conversation didn't go along.
	Warnings           []string `json:"warnings,omitempty"`
}

type ThreadNotifyParams struct {
	ThreadID     string `json:"threadId"`
	FromThreadID string `json:"fromThreadId,omitempty"`
	FromTitle    string `json:"fromTitle,omitempty"`
	State        string `json:"state,omitempty"`
	Status       string `json:"status,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Delivery     string `json:"delivery,omitempty"`
	// NoWake leaves a sandbox that sleeps asleep. The message goes with the next one
	// that wakes it, or once it is up. What crew tells its
	// Captain, or the thread that started it, wakes that all the same.
	NoWake bool `json:"noWake,omitempty"`
}

type ThreadNotifyResult struct {
	Item   TurnItem          `json:"item"`
	Result MessageSendResult `json:"result"`
}

// CrewNews is something that the calling thread hasn't read yet from its crew.
type CrewNews struct {
	ThreadID string `json:"threadId"`
	State    string `json:"state,omitempty"`
	Text     string `json:"text"`
	ID       string `json:"id,omitempty"` // Last, so that output with it has the whole text.
}

type CrewNewsParams struct {
	ThreadIDs []string `json:"threadIds,omitempty"` // whose news to return
	Read      []string `json:"read,omitempty"`      // IDs of news that the thread has read

	Until time.Time `json:"until,omitzero"` // When the crew_wait that asks ends at the latest. A call without it ends it.
}

type CrewNewsResult struct {
	News []CrewNews `json:"news,omitempty"`
}

type ThreadPromptSuggestionResult struct {
	Suggestion *PromptSuggestionDelta `json:"suggestion,omitempty"`
}

// --- message.* ---

type MessageListParams struct {
	ThreadID  string `json:"threadId"`
	BeforeID  string `json:"beforeId,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	CacheOnly bool   `json:"cacheOnly,omitempty"`
	SinceSeq  int64  `json:"sinceSeq,omitempty"`
	// Opened is set for a chat that the user looks at. If novad on its machine has
	// ended, the hub starts it, also with CacheOnly. What an app reads to keep up doesn't do that.
	Opened bool `json:"opened,omitempty"`
	// ItemsByPage has each page bring only its own turn items. A client that
	// doesn't ask for it expects those of the whole thread with every page.
	ItemsByPage bool `json:"itemsByPage,omitempty"`
	// PageTurnItems opts into summaries of older calls within a message page.
	// BeforeItems asks for the preceding steps of a single run on that page.
	PageTurnItems bool            `json:"pageTurnItems,omitempty"`
	BeforeItems   *TurnItemCursor `json:"beforeItems,omitempty"`
	// A hub paging an older machine's reply may not have the message
	// named by BeforeID in its replica yet.
	BeforeRunID string `json:"beforeRunId,omitempty"`
	// When scrolling across a run with a prefix still unopened, extend
	// that prefix instead of leaving a second hole between loaded calls.
	ExtendSteps *EarlierItems `json:"extendSteps,omitempty"`
	// AllTurnItems is for the store: the client didn't ask for ItemsByPage.
	AllTurnItems bool `json:"-"`
}

type MessageListResult struct {
	Messages  []Message        `json:"messages"`
	TurnItems []TurnItem       `json:"turnItems,omitempty"`
	Earlier   []EarlierItems   `json:"earlier,omitempty"`
	Requests  []RuntimeRequest `json:"requests,omitempty"`
	Queue     []QueuedMessage  `json:"queue,omitempty"`
	// ReplyActions holds every reply action of the thread, including ones
	// whose reply is outside this page or not yet flushed.
	ReplyActions []ReplyAction `json:"replyActions,omitempty"`
	ActiveRunID  string        `json:"activeRunId,omitempty"`
	HasMore      bool          `json:"hasMore"`
	HighSeq      int64         `json:"highSeq"`
	Cached       bool          `json:"cached,omitempty"`
	Unchanged    bool          `json:"unchanged,omitempty"`
	OwnCopy      bool          `json:"-"` // The app read it from its own copy.
	// LastRun is the last one that has ended.
	LastRun *Run `json:"lastRun,omitempty"`
}

// MayHaveArrived ends the error of a send that got no answer.
const MayHaveArrived = "It may have arrived all the same, so look before you send it again."

type MessageSendParams struct {
	// CommandID goes with the request, not in its params. A message sent
	// again under the same ID is stored once.
	CommandID string `json:"-"`
	// FromQueue is the ID that the message has in the thread's queue, which it
	// leaves as it is sent. Its settings are for its own turn and don't become
	// the thread's.
	FromQueue string `json:"-"`
	// Continues is for a run that goes on by itself with one that was cut off.
	Continues string `json:"-"`
	// AfterRun has the message refused if another run than this one is the thread's last.
	AfterRun string `json:"afterRun,omitempty"`

	ThreadID       string          `json:"threadId"`
	Text           string          `json:"text"`
	AttachmentIDs  []string        `json:"attachmentIds,omitempty"`
	Delivery       string          `json:"delivery,omitempty"` // "auto" | "queue" | "steer" | "interrupt"
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	Speed          ModelSpeed      `json:"speed,omitempty"`
	// PermissionMode can lower the thread's access, but not raise it: older apps
	// send what they show, which may be old. thread.update raises it.
	PermissionMode PermissionMode `json:"permissionMode,omitempty"`
	// MayAskUser says that the agent will wait for the user's answer on a card
	// if it may not send this by itself. The refusal's details are a
	// SendNeedsUser then.
	MayAskUser bool `json:"mayAskUser,omitempty"`
	// StartedBy is for the run that the message starts. The hub sets it for an
	// agent's message. Without it, a message from an app is the user's.
	StartedBy RunStarter `json:"startedBy,omitempty"`
}

// SendNeedsUser is in the details of a refused message.send for which the user
// is asked now.
type SendNeedsUser struct {
	RequestID string `json:"requestId"`
	NeedsUser bool   `json:"needsUser"`
}

type MessageSendResult struct {
	Message *Message       `json:"message,omitempty"`
	Queued  *QueuedMessage `json:"queued,omitempty"`
	Run     *Run           `json:"run,omitempty"`
}

type MessageEditParams struct {
	CommandID string `json:"commandId,omitempty"` // The same edit with it counts once.
	ThreadID  string `json:"threadId"`
	MessageID string `json:"messageId"`
	Text      string `json:"text"`
	// Rollback takes the files back before the agent gets the text, as MethodThreadRollback.
	Rollback *ThreadRollbackParams `json:"rollback,omitempty"`
}

type MessageRetryParams struct {
	ThreadID  string `json:"threadId"`
	MessageID string `json:"messageId"`
	ModelID   string `json:"modelId,omitempty"`
}

type MessageSwitchVersionParams struct {
	ThreadID  string `json:"threadId"`
	MessageID string `json:"messageId"`
	Version   int    `json:"version"`
}

type MessageQueueListResult struct {
	Items []QueuedMessage `json:"items"`
}

type MessageQueueItemParams struct {
	ThreadID string `json:"threadId"`
	ItemID   string `json:"itemId"`
}

// What MessageQueueEditParams do.
const (
	QueueEditBegin  = "begin"  // keeps the message from being sent, also if another edit had it
	QueueEditSave   = "save"   // gives it Text
	QueueEditCancel = "cancel" // leaves it as it was
)

// MessageQueueEditParams edit the text of a queued message. It isn't sent from
// QueueEditBegin until the edit is saved or cancelled, and keeps its place, its
// attachments and the settings it was queued with.
type MessageQueueEditParams struct {
	// CommandID is for QueueEditSave, which then counts once.
	CommandID string `json:"commandId,omitempty"`
	ThreadID  string `json:"threadId"`
	ItemID    string `json:"itemId"`
	EditID    string `json:"editId"` // which the app makes up for each edit
	Action    string `json:"action"`
	Text      string `json:"text,omitempty"`
}

// MessageQueueEditResult has the message as it is now, unless it is gone: the agent
// has it, or it was cancelled, or its thread was deleted (ThreadGone). Taken says that
// another edit has it, or that this one is over.
type MessageQueueEditResult struct {
	Item       *QueuedMessage `json:"item,omitempty"`
	Taken      bool           `json:"taken,omitempty"`
	ThreadGone bool           `json:"threadGone,omitempty"`
}

// MessageInterruptSteerParams names the pending steered user message to
// deliver now.
type MessageInterruptSteerParams struct {
	ThreadID  string `json:"threadId"`
	MessageID string `json:"messageId"`
}

// MessageInterruptSteerResult reports how message.interruptSteer went. With
// StillPending the turn was not interrupted and the steer still waits for the
// agent (e.g. the hub had not handed it to the provider yet).
type MessageInterruptSteerResult struct {
	MessageSendResult
	StillPending bool `json:"stillPending,omitempty"`
}

// --- request.* ---

type RequestListParams struct {
	ThreadID string               `json:"threadId,omitempty"`
	Status   RuntimeRequestStatus `json:"status,omitempty"`
}

type RequestListResult struct {
	Requests []RuntimeRequest `json:"requests"`
	// FailedHostIDs lists remote hosts a hub-wide list could not ask
	// (offline or erroring); Requests holds nothing for their threads.
	FailedHostIDs []string `json:"failedHostIds,omitempty"`
}

type RequestCreateParams struct {
	ThreadID    string             `json:"threadId"`
	RunID       string             `json:"runId,omitempty"`
	ToolCallID  string             `json:"toolCallId,omitempty"`
	Kind        RuntimeRequestKind `json:"kind"`
	Title       string             `json:"title"`
	Description string             `json:"description,omitempty"`
	ToolName    string             `json:"toolName,omitempty"`
	EnvFile     string             `json:"envFile,omitempty"`
	Questions   []ClarifyQuestion  `json:"questions,omitempty"`
	EnvFields   []EnvRequestField  `json:"envFields,omitempty"`
	Payload     json.RawMessage    `json:"payload,omitempty"`
	// Awaited says that a tool call waits and takes the answer with
	// request.collect. Otherwise the answer comes as a message.
	Awaited bool `json:"awaited,omitempty"`
}

// RequestCollectParams takes the answer to an awaited card. With Release the
// tool call stops waiting instead, and an answer comes as a message.
type RequestCollectParams struct {
	ID      string `json:"id"`
	Release bool   `json:"release,omitempty"`
}

// RequestCollectResult has the card. Collected is false if it isn't answered
// yet, or if the answer reaches the agent as a message.
type RequestCollectResult struct {
	Request   RuntimeRequest `json:"request"`
	Collected bool           `json:"collected"`
}

type RequestResolveParams struct {
	ID string `json:"id"`
	// ThreadID is the thread that asks and HostID its machine, as the app knows
	// them. Machines may use the same ID, so the answer is refused if they don't
	// fit it. Older apps send neither.
	ThreadID   string                   `json:"threadId,omitempty"`
	HostID     string                   `json:"hostId,omitempty"`
	Resolution RuntimeRequestResolution `json:"resolution"`
}

// RequestResolveResult is the request as it is now.
type RequestResolveResult struct {
	RuntimeRequest
	// AlreadyAnswered is set when the request was closed before this answer came,
	// which then does nothing.
	AlreadyAnswered bool `json:"alreadyAnswered,omitempty"`
	// Answered is set when this answer counts. An older novad sets neither.
	Answered bool `json:"answered,omitempty"`
}

// --- folder.* ---

type FolderListResult struct {
	Folders []Folder `json:"folders"`
}

type FolderCreateParams struct {
	Name  string `json:"name"`
	Icon  string `json:"icon,omitempty"`
	Color string `json:"color,omitempty"`
}

type FolderUpdateParams struct {
	ID        string  `json:"id"`
	Name      *string `json:"name,omitempty"`
	Icon      *string `json:"icon,omitempty"`
	Color     *string `json:"color,omitempty"`
	Collapsed *bool   `json:"collapsed,omitempty"`
}

type FolderReorderParams struct {
	FolderIDs []string `json:"folderIds"`
}

type FolderThreadParams struct {
	FolderID string `json:"folderId"`
	ThreadID string `json:"threadId"`
	Position int    `json:"position,omitempty"`
}

// --- tag.* ---

type TagListResult struct {
	Tags []Tag `json:"tags"`
}

type TagCreateParams struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

type TagUpdateParams struct {
	ID    string  `json:"id"`
	Name  *string `json:"name,omitempty"`
	Color *string `json:"color,omitempty"`
}

type TagThreadParams struct {
	TagID    string `json:"tagId"`
	ThreadID string `json:"threadId"`
}

// --- captain.* ---

type CaptainListResult struct {
	Captains []Thread `json:"captains"`
	// Unrecorded are the IDs of those on the hub's sandboxes that it has no record
	// of. They can't have crew on other machines until the user makes them Captains.
	// It is nil from a hub that is too old to put threads on record.
	Unrecorded []string `json:"unrecorded"`
}

type CaptainCreateParams struct {
	// ID is chosen by the hub for a Captain on another machine. Agents can't.
	ID             string          `json:"id,omitempty"`
	Title          string          `json:"title,omitempty"`
	HostID         string          `json:"hostId,omitempty"`
	ProjectID      string          `json:"projectId,omitempty"`
	WorktreeMode   string          `json:"worktreeMode,omitempty"`
	WorktreePath   string          `json:"worktreePath,omitempty"`
	Branch         string          `json:"branch,omitempty"`
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	Speed          ModelSpeed      `json:"speed,omitempty"`
	PermissionMode PermissionMode  `json:"permissionMode,omitempty"`
	AutoStart      bool            `json:"autoStart,omitempty"`
	Meta           CaptainMeta     `json:"meta"`
	LaunchID       string          `json:"launchId,omitempty"`
}

type CaptainUpdateParams struct {
	ID    string      `json:"id"`
	Title *string     `json:"title,omitempty"`
	Meta  CaptainMeta `json:"meta"`
}

type CaptainPromoteThreadParams struct {
	ThreadID string `json:"threadId"`
	// HostID is the machine that the user saw the thread on. The hub refuses if
	// it is on another one.
	HostID string      `json:"hostId,omitempty"`
	Meta     CaptainMeta `json:"meta"`
}

type CaptainCrewParams struct {
	CaptainID string `json:"captainId"`
	ThreadID  string `json:"threadId"`
}

type CaptainCrewMoveParams struct {
	FromCaptainID string `json:"fromCaptainId"`
	ToCaptainID   string `json:"toCaptainId"`
	ThreadID      string `json:"threadId"`
}

// --- provider.* ---

type ProviderListParams struct {
	HostID string `json:"hostId,omitempty"`
}

type ProviderListResult struct {
	Providers []ProviderInfo `json:"providers"`
}

type ProviderProbeParams struct {
	HostID     string `json:"hostId,omitempty"`
	ProviderID string `json:"providerId,omitempty"` // empty probes all registered providers
}

type ProviderModelsParams struct {
	HostID     string `json:"hostId,omitempty"`
	ProviderID string `json:"providerId,omitempty"`
}

type ProviderModelsResult struct {
	Models []ModelInfo `json:"models"`
}

type ProviderCapabilitiesParams struct {
	HostID  string `json:"hostId,omitempty"`
	Refresh bool   `json:"refresh,omitempty"`
}

type ProviderCapabilitiesResult struct {
	Providers []ProviderCapabilitySummary `json:"providers"`
}

type ProviderSetModelFlagsParams struct {
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId"`
	Enabled    *bool  `json:"enabled,omitempty"`
	Favorite   *bool  `json:"favorite,omitempty"`
}

type ProviderPrewarmParams struct {
	HostID     string `json:"hostId,omitempty"`
	ProviderID string `json:"providerId"`
	Cwd        string `json:"cwd,omitempty"`
}

// CLIUpdateStatus reports detected installation and version-update state for
// one provider CLI on a local or remote host.
type CLIUpdateStatus struct {
	HostID    string    `json:"hostId,omitempty"`
	HostName  string    `json:"hostName,omitempty"`
	Provider  string    `json:"provider"`
	Installed string    `json:"installed,omitempty"`
	Latest    string    `json:"latest,omitempty"`
	Checked   time.Time `json:"checked,omitzero"`
	Available bool      `json:"available,omitempty"`
	Command   []string  `json:"command,omitempty"`
	Manual    string    `json:"manual,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type ProviderCheckUpdatesParams struct {
	HostID string `json:"hostId,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

type ProviderCheckUpdatesResult struct {
	Updates []CLIUpdateStatus `json:"updates"`
}

type ProviderUpdateCLIParams struct {
	HostID   string `json:"hostId,omitempty"`
	Provider string `json:"provider"`
	WhenIdle bool   `json:"whenIdle,omitempty"`
}

type ProviderUpdateCLIResult struct {
	Status CLIUpdateStatus `json:"status"`
	Output string          `json:"output,omitempty"`
	Busy   bool            `json:"busy,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// --- import.* ---

type ImportScanParams struct {
	HostID  string   `json:"hostId,omitempty"`
	Sources []string `json:"sources,omitempty"` // ["claude", "codex"]; empty scans all
}

type ImportScanResult struct {
	Candidates []ImportCandidate `json:"candidates"`
}

type ImportRunParams struct {
	HostID       string   `json:"hostId,omitempty"`
	CandidateIDs []string `json:"candidateIds"`
	ProjectID    string   `json:"projectId,omitempty"`
}

// --- terminal.* ---

type TerminalListParams struct {
	HostID   string `json:"hostId,omitempty"`
	ThreadID string `json:"threadId,omitempty"`
}

type TerminalListResult struct {
	Sessions []TerminalSession `json:"sessions"`
}

type TerminalCreateParams struct {
	HostID   string            `json:"hostId,omitempty"`
	ThreadID string            `json:"threadId,omitempty"`
	Cwd      string            `json:"cwd,omitempty"`
	Title    string            `json:"title,omitempty"`
	Shell    string            `json:"shell,omitempty"`
	Cols     int               `json:"cols,omitempty"`
	Rows     int               `json:"rows,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

type TerminalAttachParams struct {
	TerminalID string `json:"terminalId"`
	AfterSeq   int64  `json:"afterSeq,omitempty"`
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
	// ClientID names the viewer, whose later terminal.resize has the same.
	ClientID string `json:"clientId,omitempty"`
}

type TerminalWriteParams struct {
	TerminalID string `json:"terminalId"`
	DataBase64 string `json:"dataBase64"`
	ClientID   string `json:"clientId,omitempty"`
	InputSeq   uint64 `json:"inputSeq,omitempty"`
}

type TerminalResizeParams struct {
	TerminalID string `json:"terminalId"`
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
	ClientID   string `json:"clientId,omitempty"`
}

// --- git.* ---

type GitStatusParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
}

type GitBranchesResult struct {
	Current  string   `json:"current"`
	Branches []string `json:"branches"`
}

type GitCheckoutParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	Branch       string `json:"branch"`
	Create       bool   `json:"create,omitempty"`
}

type GitDiffParams struct {
	HostID       string    `json:"hostId,omitempty"`
	WorktreePath string    `json:"worktreePath,omitempty"`
	ThreadID     string    `json:"threadId,omitempty"`
	Scope        DiffScope `json:"scope,omitempty"`
	FromSHA      string    `json:"fromSha,omitempty"`
	ToSHA        string    `json:"toSha,omitempty"`
	Path         string    `json:"path,omitempty"`
	// Recount only has the hub count the uncommitted changes again, soon and never
	// twice at once. A git_change event tells the number if it is another one.
	Recount bool `json:"recount,omitempty"`
}

type GitDiffResult struct {
	Scope DiffScope `json:"scope"`
	// Top is the physical path of the repository, from which Files are named, and
	// Folder is where the folder asked for is in it. Older hubs send neither.
	Top      string     `json:"top,omitempty"`
	Folder   string     `json:"folder,omitempty"`
	FromSHA  string     `json:"fromSha,omitempty"`
	ToSHA    string     `json:"toSha,omitempty"`
	Files    []DiffFile `json:"files"`
	DiffStat DiffStat   `json:"diffStat"`
}

type GitTurnsResult struct {
	Turns []TurnDiff `json:"turns"`
}

type GitCheckpointsResult struct {
	Checkpoints []Checkpoint `json:"checkpoints"`
}

// GitRevertParams takes one change of the uncommitted diff back in its file, or
// undoes that.
type GitRevertParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	Path         string `json:"path,omitempty"`
	// PatchSHA is the SHA-256 of the file's patch as git.diff gave it. The hub
	// refuses if the diff has another one by now.
	PatchSHA string `json:"patchSha,omitempty"`
	Change   int    `json:"change"` // The number of its run of - and + lines, from 0.
	// Undo is that of a GitRevertResult, and all but the place is left out then.
	Undo string `json:"undo,omitempty"`
}

type GitRevertResult struct {
	Undo string `json:"undo,omitempty"`
	// StillStaged says that git has the change staged still, as only a part of
	// the file's changes was.
	StillStaged bool `json:"stillStaged,omitempty"`
}

type GitCommitParams struct {
	HostID       string   `json:"hostId,omitempty"`
	WorktreePath string   `json:"worktreePath,omitempty"`
	ThreadID     string   `json:"threadId,omitempty"`
	Message      string   `json:"message"`
	Paths        []string `json:"paths,omitempty"` // empty stages all changes, but for git.commitFiles
	// Deleted are the files whose deletion git.commitFiles commits, also where a file was
	// renamed from. It takes them and Paths as DiffFile names them, from the top.
	Deleted []string `json:"deleted,omitempty"`

	// How the user's hub makes commits, for the machine that makes this one.
	// The hub fills them in from the preferences.
	Sign        bool   `json:"sign,omitempty"`
	AuthorName  string `json:"authorName,omitempty"`
	AuthorEmail string `json:"authorEmail,omitempty"`
}

type GitCommitResult struct {
	SHA string `json:"sha"`
	// Signed answers GitCommitParams.Sign. A machine with an older version
	// leaves it out.
	Signed bool `json:"signed,omitempty"`
	// Unsigned says that the user wants commits signed and this one isn't.
	Unsigned bool `json:"unsigned,omitempty"`
}

type GitPushParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	Remote       string `json:"remote,omitempty"`
	Branch       string `json:"branch,omitempty"`
	SetUpstream  bool   `json:"setUpstream,omitempty"`
}

type GitLogParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

type GitCommitSummary struct {
	SHA     string    `json:"sha"`
	Author  string    `json:"author"`
	Subject string    `json:"subject"`
	Date    time.Time `json:"date"`
}

type GitLogResult struct {
	Commits []GitCommitSummary `json:"commits"`
}

// --- fs.* ---

type FSListParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
	RelPath  string `json:"relPath,omitempty"`
	Depth    int    `json:"depth,omitempty"`
}

type FSListResult struct {
	Entries []FileEntry `json:"entries"`
}

type FSReadParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
	RelPath  string `json:"relPath"`
	MaxBytes int64  `json:"maxBytes,omitempty"`
}

type FSWriteParams struct {
	HostID      string `json:"hostId,omitempty"`
	RootPath    string `json:"rootPath"`
	RelPath     string `json:"relPath"`
	Content     string `json:"content"`
	ExpectedSHA string `json:"expectedSha,omitempty"`
	// CreateOnly refuses to write over a file that is there already.
	CreateOnly bool `json:"createOnly,omitempty"`
}

type FSWriteResult struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type FSPathParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
	RelPath  string `json:"relPath"`
}

type FSRenameParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
	FromPath string `json:"fromPath"`
	ToPath   string `json:"toPath"`
}

// --- search.* ---

type SearchFilesParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
	Query    string `json:"query"`
	Limit    int    `json:"limit,omitempty"`
}

type SearchContentParams struct {
	HostID        string   `json:"hostId,omitempty"`
	RootPath      string   `json:"rootPath"`
	Query         string   `json:"query"`
	Globs         []string `json:"globs,omitempty"`
	CaseSensitive bool     `json:"caseSensitive,omitempty"`
	Regex         bool     `json:"regex,omitempty"`
	Limit         int      `json:"limit,omitempty"`
}

type SearchGlobalParams struct {
	HostID string `json:"hostId,omitempty"`
	Query  string `json:"query"`
	Limit  int    `json:"limit,omitempty"`
}

type SearchGlobalResult struct {
	Threads     []Thread      `json:"threads,omitempty"`
	Captains    []Thread      `json:"captains,omitempty"`
	Issues      []Issue       `json:"issues,omitempty"`
	Pulls       []PullRequest `json:"pulls,omitempty"`
	Automations []Automation  `json:"automations,omitempty"`
	Projects    []Project     `json:"projects,omitempty"`
}

// --- ports.* ---

type PortsListParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath,omitempty"`
	ThreadID     string `json:"threadId,omitempty"`
}

type PortsListResult struct {
	Ports []ListeningPort `json:"ports"`
}

type PortsProbeParams struct {
	HostID string `json:"hostId,omitempty"`
	Port   int    `json:"port"`
}

type PortsProbeResult struct {
	Reachable bool   `json:"reachable"`
	URL       string `json:"url"`
}

// --- pr.* ---

// CapabilityThreadPulls means pr.list follows PRListParams.ThreadID to
// the machine that owns the worktree.
const CapabilityThreadPulls = "thread-pulls"

type PRListParams struct {
	ThreadID  string    `json:"threadId,omitempty"` // same machine and worktree as pr.pushCreate
	ProjectID string    `json:"projectId,omitempty"`
	RepoPath  string    `json:"repoPath,omitempty"`
	State     PullState `json:"state,omitempty"`
	Author    string    `json:"author,omitempty"`
	Refresh   bool      `json:"refresh,omitempty"`
}

// RepoFolderMissing is in the error of a pr.* call for a repository whose
// folder is no longer on the machine.
const RepoFolderMissing = "the repository's folder is missing"

type PRListResult struct {
	Pulls []PullRequest `json:"pulls"`
}

type PRGetParams struct {
	RepoPath string `json:"repoPath,omitempty"`
	RepoFull string `json:"repoFullName,omitempty"`
	Number   int    `json:"number"`
	Refresh  bool   `json:"refresh,omitempty"`
}

type PRDiffResult struct {
	Files []PullDiffFile `json:"files"`
}

type PRChecksResult struct {
	Checks []PullCheck `json:"checks"`
}

type PRCommentsResult struct {
	Comments []PullComment `json:"comments"`
}

// PRCreateParams opens a pull request. The hub first pushes HeadBranch, or the
// branch that is checked out, if it is one of the repository at RepoPath.
type PRCreateParams struct {
	// Set only by the daemon after checking the worktree's origin.
	VerifiedRepo string `json:"-"`

	RepoPath   string `json:"repoPath"`
	Title      string `json:"title"`
	Body       string `json:"body,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	HeadBranch string `json:"headBranch,omitempty"`
	Draft      bool   `json:"draft,omitempty"`
	ThreadID   string `json:"threadId,omitempty"`
}

type PRCommentParams struct {
	RepoPath string `json:"repoPath"`
	Number   int    `json:"number"`
	Body     string `json:"body"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Side     string `json:"side,omitempty"`
}

type PRReviewParams struct {
	RepoPath string `json:"repoPath"`
	Number   int    `json:"number"`
	Event    string `json:"event"` // "APPROVE" | "REQUEST_CHANGES" | "COMMENT"
	Body     string `json:"body,omitempty"`
}

type PRMergeParams struct {
	RepoPath     string `json:"repoPath"`
	Number       int    `json:"number"`
	HeadSHA      string `json:"headSha"`          // the commit that the user saw: no other is merged
	URL          string `json:"url,omitempty"`    // of the pull request that they saw
	BaseBranch   string `json:"baseBranch,omitempty"` // that they saw it go into
	Method       string `json:"method,omitempty"` // "merge" | "squash" | "rebase"
	DeleteBranch bool   `json:"deleteBranch,omitempty"`
	Auto         bool   `json:"auto,omitempty"`
}

type PRActionParams struct {
	RepoPath string `json:"repoPath"`
	Number   int    `json:"number"`
	Action   string `json:"action"` // "close" | "reopen" | "ready" | "draft" | "refresh"
}

type PRMarkViewedParams struct {
	PullID string `json:"pullId"`
	Path   string `json:"path"`
	Viewed bool   `json:"viewed"`
}

// --- issue.* ---

type IssueListParams struct {
	ProjectID       string        `json:"projectId,omitempty"`
	CaptainID       string        `json:"captainId,omitempty"`
	StateID         string        `json:"stateId,omitempty"`
	LabelID         string        `json:"labelId,omitempty"`
	Priority        *IssuePriority `json:"priority,omitempty"`
	Query           string        `json:"query,omitempty"`
	IncludeArchived bool          `json:"includeArchived,omitempty"`
}

type IssueListResult struct {
	Issues []Issue      `json:"issues"`
	States []IssueState `json:"states"`
	Labels []IssueLabel `json:"labels"`
}

type IssueCreateParams struct {
	// Set by the hub for an issue made on a sandbox.
	ID         string `json:"-"`
	FromHostID string `json:"-"`

	ProjectID   string        `json:"projectId,omitempty"`
	CaptainID   string        `json:"captainId,omitempty"`
	Title       string        `json:"title"`
	Description string        `json:"description,omitempty"`
	StateID     string        `json:"stateId,omitempty"`
	Priority    IssuePriority `json:"priority,omitempty"`
	Assignee    string        `json:"assignee,omitempty"`
	LabelIDs    []string      `json:"labelIds,omitempty"`
	DueDate     *time.Time    `json:"dueDate,omitempty"`
}

type IssueUpdateParams struct {
	ID              string         `json:"id"`
	Title           *string        `json:"title,omitempty"`
	Description     *string        `json:"description,omitempty"`
	StateID         *string        `json:"stateId,omitempty"`
	Priority        *IssuePriority `json:"priority,omitempty"`
	Assignee        *string        `json:"assignee,omitempty"`
	// Nil leaves these three as they are, an empty list clears them.
	LabelIDs        []string   `json:"labelIds,omitzero"`
	LinkedThreadIDs []string   `json:"linkedThreadIds,omitzero"`
	LinkedPRURLs    []string   `json:"linkedPrUrls,omitzero"`
	DueDate         *time.Time `json:"dueDate,omitempty"`
	Unread          *bool          `json:"unread,omitempty"`
}

type IssueMoveParams struct {
	ID       string `json:"id"`
	StateID  string `json:"stateId"`
	Position int    `json:"position"`
}

type IssueCommentsResult struct {
	Comments []IssueComment `json:"comments"`
	Notice   string         `json:"notice,omitempty"` // see Issue
}

type IssueAddCommentParams struct {
	IssueID string `json:"issueId"`
	Author  string `json:"author,omitempty"`
	Body    string `json:"body"`
}

type IssueRelationAddParams struct {
	IssueID       string            `json:"issueId"`
	TargetIssueID string            `json:"targetIssueId"`
	Kind          IssueRelationKind `json:"kind"`
}

type IssueStateListResult struct {
	States []IssueState `json:"states"`
}

type IssueStateReorderParams struct {
	StateIDs []string `json:"stateIds"`
}

type IssueLabelListResult struct {
	Labels []IssueLabel `json:"labels"`
}

// --- automation.* ---

type AutomationListParams struct {
	ProjectID string `json:"projectId,omitempty"`
}

type AutomationListResult struct {
	Automations []Automation `json:"automations"`
}

type AutomationCreateParams struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	ProjectID   string          `json:"projectId,omitempty"`
	Prompt      string          `json:"prompt"`
	CronExpr    string          `json:"cronExpr,omitempty"`
	Timezone    string          `json:"timezone,omitempty"`
	Enabled     bool            `json:"enabled"`
	ProviderID  string          `json:"providerId,omitempty"`
	ModelID     string          `json:"modelId,omitempty"`
	Effort      ReasoningEffort `json:"effort,omitempty"`
	// PermissionMode for each run's thread; empty inherits the global default.
	PermissionMode PermissionMode `json:"permissionMode,omitempty"`
}

type AutomationUpdateParams struct {
	ID          string           `json:"id"`
	Name        *string          `json:"name,omitempty"`
	Description *string          `json:"description,omitempty"`
	ProjectID   *string          `json:"projectId,omitempty"`
	Prompt      *string          `json:"prompt,omitempty"`
	CronExpr    *string          `json:"cronExpr,omitempty"`
	Timezone    *string          `json:"timezone,omitempty"`
	Enabled     *bool            `json:"enabled,omitempty"`
	ProviderID  *string          `json:"providerId,omitempty"`
	ModelID     *string          `json:"modelId,omitempty"`
	Effort      *ReasoningEffort `json:"effort,omitempty"`
	// PermissionMode sets each run's permission mode; "" inherits the default.
	PermissionMode *PermissionMode `json:"permissionMode,omitempty"`
}

type AutomationToggleParams struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type AutomationRunsParams struct {
	AutomationID string `json:"automationId"`
	Limit        int    `json:"limit,omitempty"`
}

type AutomationRunsResult struct {
	Runs []AutomationRun `json:"runs"`
}

// --- drive.* ---

type DriveSyncMountParams struct {
	ThreadID string `json:"threadId"`
	// inspect (default), mount (pull), flush (push), or sync (push then pull).
	Action string `json:"action,omitempty"`
}

type DriveSyncMountResult struct {
	Path     string             `json:"path,omitempty"`
	Mounted  bool               `json:"mounted"`
	Scopes   []DriveVolumeScope `json:"scopes,omitempty"`
	Warnings []string           `json:"warnings,omitempty"`
}

type DriveVolumeListParams struct {
	Scope   DriveVolumeScope `json:"scope,omitempty"`
	ScopeID string           `json:"scopeId,omitempty"`
}

type DriveVolumeListResult struct {
	Volumes []DriveVolume `json:"volumes"`
}

type DriveVolumeCreateParams struct {
	Scope   DriveVolumeScope `json:"scope"`
	ScopeID string           `json:"scopeId,omitempty"`
	Name    string           `json:"name"`
}

type DriveTreeParams struct {
	VolumeID string `json:"volumeId"`
	Prefix   string `json:"prefix,omitempty"`
}

type DriveTreeResult struct {
	Entries []DriveEntry `json:"entries"`
}

type DriveReadParams struct {
	VolumeID string `json:"volumeId"`
	Path     string `json:"path"`
	Version  int    `json:"version,omitempty"` // 0 = latest
}

type DriveWriteParams struct {
	VolumeID string `json:"volumeId"`
	Path     string `json:"path"`
	Content  string `json:"content"`
	Message  string `json:"message,omitempty"`
	// BaseSHA256 is the digest of the file that Content was made from, or ""
	// for one that must not be there yet. A write that isn't made from the
	// version it replaces is refused as a conflict. nil replaces whatever is
	// there.
	BaseSHA256 *string `json:"baseSha256,omitempty"`
}

type DriveDeleteParams struct {
	VolumeID string `json:"volumeId"`
	Path     string `json:"path"`
	Message  string `json:"message,omitempty"`
}

type DriveVersionsResult struct {
	Versions []DriveVersion `json:"versions"`
}

type DriveRestoreParams struct {
	VolumeID string `json:"volumeId"`
	Version  int    `json:"version"`
}

// --- memory.* ---

type MemoryListParams struct {
	Scope            MemoryScope `json:"scope,omitempty"`
	ProjectID        string      `json:"projectId,omitempty"`
	Query            string      `json:"query,omitempty"`
	IncludeForgotten bool        `json:"includeForgotten,omitempty"`
}

type MemoryListResult struct {
	Topics []MemoryTopic `json:"topics"`
}

type MemorySaveParams struct {
	ID             string      `json:"id,omitempty"`
	Scope          MemoryScope `json:"scope"`
	ProjectID      string      `json:"projectId,omitempty"`
	File           string      `json:"file"`
	Title          string      `json:"title"`
	Description    string      `json:"description,omitempty"`
	Body           string      `json:"body"`
	SourceThreadID string      `json:"sourceThreadId,omitempty"`
	// BaseUpdatedAt is the UpdatedAt of the topic that this edit was made
	// from. A save that isn't made from the topic it replaces is refused as a
	// conflict. nil replaces whatever is there.
	BaseUpdatedAt *time.Time `json:"baseUpdatedAt,omitempty"`
}

// --- skill.* ---

type SkillListParams struct {
	ProjectID string `json:"projectId,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

type SkillListResult struct {
	Skills []Skill `json:"skills"`
}

type SkillSaveParams struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Scope       string   `json:"scope"`
	ProjectID   string   `json:"projectId,omitempty"`
	Globs       []string `json:"globs,omitempty"`
	AlwaysApply bool     `json:"alwaysApply,omitempty"`
	Content     string   `json:"content"`
}

// SkillDeleteResult says where on the hub's machine the skill's folder went. It
// is empty if the skill had none.
type SkillDeleteResult struct {
	OK      bool   `json:"ok"`
	MovedTo string `json:"movedTo,omitempty"`
}

type SkillToggleParams struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type SkillSearchParams struct {
	Query string `json:"query,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

type SkillSearchResult struct {
	Query  string              `json:"query,omitempty"`
	Skills []SkillRegistryItem `json:"skills"`
}

type SkillInstallParams struct {
	Source    string `json:"source,omitempty"`
	SkillID   string `json:"skillId,omitempty"`
	SourceURL string `json:"sourceUrl,omitempty"`
	Scope     string `json:"scope,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

type SkillInstallResult struct {
	Skill     Skill          `json:"skill"`
	LockEntry SkillLockEntry `json:"lockEntry"`
	Path      string         `json:"path"`
}

type SkillCheckUpdatesParams struct {
	Scope     string `json:"scope,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

type SkillCheckUpdatesResult struct {
	Updates   []SkillUpdateInfo `json:"updates"`
	CheckedAt time.Time         `json:"checkedAt"`
}

type SkillUpdateParams struct {
	Names     []string `json:"names,omitempty"`
	Scope     string   `json:"scope,omitempty"`
	ProjectID string   `json:"projectId,omitempty"`
}

type SkillUpdateResult struct {
	Updated  []string `json:"updated,omitempty"`
	UpToDate []string `json:"upToDate,omitempty"`
	Errors   []string `json:"errors,omitempty"`
}

// --- mcp.* ---

type MCPListParams struct {
	ProjectID string `json:"projectId,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

type MCPListResult struct {
	Servers []MCPServer `json:"servers"`
}

type MCPToggleParams struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

type MCPToolsResult struct {
	Tools []MCPTool `json:"tools"`
}

type MCPCallParams struct {
	ServerID string          `json:"serverId"`
	ToolName string          `json:"toolName"`
	Args     json.RawMessage `json:"args,omitempty"`
}

type MCPCallResult struct {
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"isError,omitempty"`
}

// --- settings.* ---

type SettingsUpdateParams struct {
	Patch json.RawMessage `json:"patch"` // Partial AppPreferences JSON merge
}

type SettingsThemeListResult struct {
	Themes []CustomTheme `json:"themes"`
}

type SettingsNotifListParams struct {
	UnreadOnly bool `json:"unreadOnly,omitempty"`
	Limit      int  `json:"limit,omitempty"`
}

type SettingsNotifListResult struct {
	Notifications []NotificationItem `json:"notifications"`
	UnreadCount   int                `json:"unreadCount"`
}

type SettingsNotifMarkReadParams struct {
	ID  string `json:"id,omitempty"` // empty marks all as read
	All bool   `json:"all,omitempty"`
}

// --- usage.* ---

type UsageSummaryParams struct {
	From      *time.Time `json:"from,omitempty"`
	To        *time.Time `json:"to,omitempty"`
	ProjectID string     `json:"projectId,omitempty"`
}

type UsageThreadResult struct {
	ThreadID string      `json:"threadId"`
	Usage    TokenUsage  `json:"usage"`
	Runs     []Run       `json:"runs,omitempty"`
}

// --- subscribe.* ---

type SubscribeEventsParams struct {
	HostID    string   `json:"hostId,omitempty"`
	Tables    []string `json:"tables,omitempty"`
	ProjectID string   `json:"projectId,omitempty"`
	AfterSeq  int64    `json:"afterSeq,omitempty"`
	// ForHub says that the subscriber is another hub.
	ForHub bool `json:"forHub,omitempty"`
}

type SubscribeThreadParams struct {
	ThreadID string `json:"threadId"`
	AfterSeq int64  `json:"afterSeq,omitempty"`
}

type SubscribeCommandOutputParams struct {
	ThreadID string `json:"threadId"`
	ItemID   string `json:"itemId"`
}

type SubscribeGitParams struct {
	HostID       string `json:"hostId,omitempty"`
	WorktreePath string `json:"worktreePath"`
}

type SubscribeFSParams struct {
	HostID   string `json:"hostId,omitempty"`
	RootPath string `json:"rootPath"`
}

// --- host.* ---

type HostListParams struct {
	Kind            HostKind `json:"kind,omitempty"`
	IncludeDisabled bool     `json:"includeDisabled,omitempty"`
	// ForCrew asks an agent's hub for the machines that its Captain can start crew
	// on. The list is empty for an agent without a Captain.
	ForCrew bool `json:"forCrew,omitempty"`
}

type HostListResult struct {
	Hosts []Host `json:"hosts"`
	// Deleted lists sandboxes that no longer exist, but whose chats the hub keeps.
	Deleted []DeletedMachine `json:"deleted,omitempty"`
}

type HostGetParams struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

type HostAddParams struct {
	ID           string            `json:"id,omitempty"`
	Name         string            `json:"name"`
	Kind         HostKind          `json:"kind,omitempty"`
	Transport    HostTransport     `json:"transport"`
	Address      string            `json:"address,omitempty"`
	HTTPURL      string            `json:"httpUrl,omitempty"`
	WSURL        string            `json:"wsUrl,omitempty"`
	TLSRequired  bool              `json:"tlsRequired,omitempty"`
	Token        string            `json:"token,omitempty"`
	TokenHeader  string            `json:"tokenHeader,omitempty"`
	ExtraHeaders map[string]string `json:"extraHeaders,omitempty"`
	PairCode     string            `json:"pairCode,omitempty"`
	SSH          *HostSSHConfig    `json:"ssh,omitempty"`
	Sandbox      *HostSandboxMeta  `json:"sandbox,omitempty"`
	Enabled      *bool             `json:"enabled,omitempty"`
}

type HostUpdateParams struct {
	ID           string            `json:"id"`
	Name         *string           `json:"name,omitempty"`
	Address      *string           `json:"address,omitempty"`
	HTTPURL      *string           `json:"httpUrl,omitempty"`
	WSURL        *string           `json:"wsUrl,omitempty"`
	TLSRequired  *bool             `json:"tlsRequired,omitempty"`
	Token        *string           `json:"token,omitempty"`
	TokenHeader  *string           `json:"tokenHeader,omitempty"`
	ExtraHeaders map[string]string `json:"extraHeaders,omitempty"`
	SSH          *HostSSHConfig    `json:"ssh,omitempty"`
	Enabled      *bool             `json:"enabled,omitempty"`
}

type HostRemoveParams struct {
	ID            string `json:"id"`
	DeleteSandbox bool   `json:"deleteSandbox,omitempty"`
	// Agreed and Confirm go with DeleteSandbox; see SandboxDeleteParams. So does
	// AllowHistoryLoss, which is also needed to remove a sandbox without deleting
	// it while the hub has copies of its chats.
	Agreed           string `json:"agreed,omitempty"`
	Confirm          bool   `json:"confirm,omitempty"`
	AllowHistoryLoss bool   `json:"allowHistoryLoss,omitempty"`
	// KeepChats removes a sandbox that its provider only shows to another login
	// from Nova alone. Nothing is deleted at the provider.
	KeepChats bool `json:"keepChats,omitempty"`
}

type HostTestParams struct {
	ID           string            `json:"id,omitempty"`
	Transport    HostTransport     `json:"transport,omitempty"`
	Address      string            `json:"address,omitempty"`
	HTTPURL      string            `json:"httpUrl,omitempty"`
	WSURL        string            `json:"wsUrl,omitempty"`
	TLSRequired  bool              `json:"tlsRequired,omitempty"`
	Token        string            `json:"token,omitempty"`
	TokenHeader  string            `json:"tokenHeader,omitempty"`
	ExtraHeaders map[string]string `json:"extraHeaders,omitempty"`
	SSH          *HostSSHConfig    `json:"ssh,omitempty"`
}

type HostTestResult struct {
	OK              bool           `json:"ok"`
	HostID          string         `json:"hostId,omitempty"`
	Name            string         `json:"name,omitempty"`
	Platform        string         `json:"platform,omitempty"`
	Arch            string         `json:"arch,omitempty"`
	Version         string         `json:"version,omitempty"`
	ProtocolVersion int            `json:"protocolVersion,omitempty"`
	Capabilities    []string       `json:"capabilities,omitempty"`
	LatencyMs       int64          `json:"latencyMs,omitempty"`
	Providers       []ProviderInfo `json:"providers,omitempty"`
	Error           string         `json:"error,omitempty"`
}

type HostPairCreateParams struct {
	Label      string `json:"label,omitempty"`
	TTLSeconds int    `json:"ttlSeconds,omitempty"`
}

type HostPairRedeemParams struct {
	Code  string `json:"code"`
	Label string `json:"label,omitempty"`
}

type HostPairRedeemResult struct {
	HostID          string   `json:"hostId"`
	Name            string   `json:"name"`
	HTTPURL         string   `json:"httpUrl,omitempty"`
	WSURL           string   `json:"wsUrl,omitempty"`
	Token           string   `json:"token"`
	Platform        string   `json:"platform,omitempty"`
	Arch            string   `json:"arch,omitempty"`
	Version         string   `json:"version,omitempty"`
	ProtocolVersion int      `json:"protocolVersion,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

type HostPairRevokeResult struct {
	OK      bool  `json:"ok"`
	Revoked int64 `json:"revoked,omitempty"`
}

type HostDiscoverTailscaleParams struct {
	ProbeNova   bool `json:"probeNova,omitempty"`
	PairingOnly bool `json:"pairingOnly,omitempty"`
	NovaOnly    bool `json:"novaOnly,omitempty"`
	Port        int  `json:"port,omitempty"`
}

type HostDiscoverTailscaleResult struct {
	Peers             []TailscalePeer `json:"peers"`
	SelfDNSName       string          `json:"selfDnsName,omitempty"`
	SelfIPs           []string        `json:"selfIps,omitempty"`
	Warning           string          `json:"warning,omitempty"`
	TotalOnlinePeers  int             `json:"totalOnlinePeers,omitempty"`
	NovaPeersCount    int             `json:"novaPeersCount,omitempty"`
	PairingPeersCount int             `json:"pairingPeersCount,omitempty"`
}

// --- sandbox.* ---

type SandboxProvidersResult struct {
	Providers []SandboxProviderInfo `json:"providers"`
}

type SandboxSetCredentialsParams struct {
	ProviderID SandboxProviderID `json:"providerId"`
	APIKey     string            `json:"apiKey,omitempty"`
	BaseURL    string            `json:"baseUrl,omitempty"`
	Extra      map[string]string `json:"extra,omitempty"`
}

type SandboxDeleteCredentialsParams struct {
	ProviderID SandboxProviderID `json:"providerId"`
}

// SandboxAccountParams asks for the SandboxAccount at a provider, which is empty if
// that tells nothing. The hub asks the provider each time.
type SandboxAccountParams struct {
	ProviderID SandboxProviderID `json:"providerId"`
}

type SandboxTestCredentialsParams struct {
	ProviderID SandboxProviderID `json:"providerId"`
	APIKey     string            `json:"apiKey,omitempty"`
	BaseURL    string            `json:"baseUrl,omitempty"`
	Extra      map[string]string `json:"extra,omitempty"`
}

type SandboxListParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	Refresh    bool              `json:"refresh,omitempty"`
}

type SandboxListResult struct {
	Sandboxes []SandboxInstance `json:"sandboxes"`
}

type SandboxCreateParams struct {
	ProviderID     SandboxProviderID `json:"providerId"`
	Name           string            `json:"name,omitempty"`
	Size           string            `json:"size,omitempty"`
	Image          string            `json:"image,omitempty"`
	SnapshotID     string            `json:"snapshotId,omitempty"`
	TTLSeconds     int               `json:"ttlSeconds,omitempty"`
	AutoStopIdleMs int64             `json:"autoStopIdleMs,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	RepoURL        string            `json:"repoUrl,omitempty"`
	Ephemeral      bool              `json:"ephemeral,omitempty"`
	SkipBootstrap  bool              `json:"skipBootstrap,omitempty"`
	LaunchID       string            `json:"launchId,omitempty"`
}

type SandboxCreateResult struct {
	Sandbox SandboxInstance `json:"sandbox"`
	Host    *Host           `json:"host,omitempty"`
}

// DockerSandboxStopTimeout allows separate waits for novad and Docker, plus
// time to snapshot threads, inspect the container and save its new state.
const DockerSandboxStopTimeout = time.Minute

type SandboxActionParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	HostID     string            `json:"hostId,omitempty"`
}

// SandboxDeleteParams deletes a sandbox. The hub first copies the newest
// messages from it. It refuses with SandboxDeleteNeedsConfirm, which names what
// is lost, unless Agreed is the preview's AgreeID. The older Confirm and
// AllowHistoryLoss can only confirm a deletion that stops no chats.
type SandboxDeleteParams struct {
	ProviderID       SandboxProviderID `json:"providerId,omitempty"`
	SandboxID        string            `json:"sandboxId,omitempty"`
	HostID           string            `json:"hostId,omitempty"`
	Agreed           string            `json:"agreed,omitempty"`
	Confirm          bool              `json:"confirm,omitempty"`
	AllowHistoryLoss bool              `json:"allowHistoryLoss,omitempty"`
}

type SandboxForkParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	HostID     string            `json:"hostId,omitempty"`
	Name       string            `json:"name,omitempty"`
}

type SandboxSnapshotCreateParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	HostID     string            `json:"hostId,omitempty"`
	Name       string            `json:"name"`
}

type SandboxSnapshotListParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
}

type SandboxSnapshotListResult struct {
	Snapshots []SandboxSnapshot `json:"snapshots"`
}

type SandboxSnapshotDeleteParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	Name       string            `json:"name"`
}

type SandboxStreamURLParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	HostID     string            `json:"hostId,omitempty"`
	Surface    string            `json:"surface,omitempty"` // "desktop" | "browser"
}

type SandboxStreamURLResult struct {
	URL       string `json:"url"`
	Surface   string `json:"surface"`
	SandboxID string `json:"sandboxId"`
}

type SandboxOAuthStartParams struct {
	ProviderID   SandboxProviderID `json:"providerId,omitempty"`
	Mode         string            `json:"mode,omitempty"` // "" (auto) | "claim" | "pkce"
	Email        string            `json:"email,omitempty"`
	ClientID     string            `json:"clientId,omitempty"`
	ClientSecret string            `json:"clientSecret,omitempty"`
	BaseURL      string            `json:"baseUrl,omitempty"`
	Org          string            `json:"org,omitempty"`
	RedirectURI  string            `json:"redirectUri,omitempty"`
}

type SandboxOAuthCompleteParams struct {
	ProviderID       SandboxProviderID `json:"providerId,omitempty"`
	State            string            `json:"state"`
	Code             string            `json:"code,omitempty"`
	Error            string            `json:"error,omitempty"`
	ErrorDescription string            `json:"errorDescription,omitempty"`
}

type SandboxOAuthStatusParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
}

type SandboxOAuthDisconnectParams struct {
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
}

type SandboxOAuthStatusResult struct {
	ProviderID       SandboxProviderID `json:"providerId"`
	ClientConfigured bool              `json:"clientConfigured"`
	Connected        bool              `json:"connected"`
	Revoked          bool              `json:"revoked,omitempty"`
	Pending          bool              `json:"pending,omitempty"`
	FlowID           uint64            `json:"flowId,omitempty"`
	Mode             string            `json:"mode,omitempty"` // "claim" | "pkce"
	AuthURL          string            `json:"authUrl,omitempty"`
	VerificationURI  string            `json:"verificationUri,omitempty"`
	UserCode         string            `json:"userCode,omitempty"`
	CodeExpiresAt    *time.Time        `json:"codeExpiresAt,omitempty"`
	IntervalSeconds  int               `json:"intervalSeconds,omitempty"`
	RedirectURI      string            `json:"redirectUri,omitempty"`
	Login            string            `json:"login,omitempty"`
	Email            string            `json:"email,omitempty"`
	ExpiresAt        *time.Time        `json:"expiresAt,omitempty"`
	LastError        string            `json:"lastError,omitempty"`
}

type SandboxExecParams struct {
	ProviderID     SandboxProviderID `json:"providerId,omitempty"`
	SandboxID      string            `json:"sandboxId,omitempty"`
	HostID         string            `json:"hostId,omitempty"`
	Command        string            `json:"command,omitempty"`
	Argv           []string          `json:"argv,omitempty"`
	Cwd            string            `json:"cwd,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	Detached       bool              `json:"detached,omitempty"`
}
