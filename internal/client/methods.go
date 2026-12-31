package client

import (
	"context"

	"glitched-nova/internal/protocol"
)

// --- 1. daemon.* ---

func (c *Client) DaemonInfo(ctx context.Context) (*protocol.DaemonInfo, error) {
	var out protocol.DaemonInfo
	if err := c.Call(ctx, protocol.MethodDaemonInfo, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DaemonHealth(ctx context.Context) (*protocol.HealthStatus, error) {
	var out protocol.HealthStatus
	if err := c.Call(ctx, protocol.MethodDaemonHealth, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DaemonShutdown(ctx context.Context, p protocol.DaemonShutdownParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodDaemonShutdown, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 2. project.* ---

func (c *Client) ProjectList(ctx context.Context, p protocol.ProjectListParams) (*protocol.ProjectListResult, error) {
	var out protocol.ProjectListResult
	if err := c.Call(ctx, protocol.MethodProjectList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectGet(ctx context.Context, id string) (*protocol.Project, error) {
	var out protocol.Project
	if err := c.Call(ctx, protocol.MethodProjectGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectCreate(ctx context.Context, p protocol.ProjectCreateParams) (*protocol.Project, error) {
	var out protocol.Project
	if err := c.Call(ctx, protocol.MethodProjectCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectUpdate(ctx context.Context, p protocol.ProjectUpdateParams) (*protocol.Project, error) {
	var out protocol.Project
	if err := c.Call(ctx, protocol.MethodProjectUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectSetFolder has a project use the folder that its own was moved to.
func (c *Client) ProjectSetFolder(ctx context.Context, p protocol.ProjectSetFolderParams) (*protocol.Project, error) {
	var out protocol.Project
	if err := c.Call(ctx, protocol.MethodProjectSetFolder, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodProjectDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectRestore(ctx context.Context, id string) (*protocol.Project, error) {
	var out protocol.Project
	if err := c.Call(ctx, protocol.MethodProjectRestore, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectFindCheckouts(ctx context.Context, p protocol.ProjectFindCheckoutsParams) (*protocol.ProjectFindCheckoutsResult, error) {
	var out protocol.ProjectFindCheckoutsResult
	if err := c.Call(ctx, protocol.MethodProjectFindCheckout, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectClone(ctx context.Context, p protocol.ProjectCloneParams) (*protocol.ProjectCloneResult, error) {
	var out protocol.ProjectCloneResult
	if err := c.Call(ctx, protocol.MethodProjectClone, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectSearchGitHub(ctx context.Context, p protocol.ProjectSearchGitHubParams) (*protocol.ProjectSearchGitHubResult, error) {
	var out protocol.ProjectSearchGitHubResult
	if err := c.Call(ctx, protocol.MethodProjectSearchGitHub, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectBrowseDirs(ctx context.Context, p protocol.ProjectBrowseDirsParams) (*protocol.ProjectBrowseDirsResult, error) {
	var out protocol.ProjectBrowseDirsResult
	if err := c.Call(ctx, protocol.MethodProjectBrowseDirs, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectInspectDir(ctx context.Context, p protocol.ProjectInspectDirParams) (*protocol.ProjectInspectDirResult, error) {
	var out protocol.ProjectInspectDirResult
	if err := c.Call(ctx, protocol.MethodProjectInspectDir, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectSetupGet(ctx context.Context, projectID string) (*protocol.ProjectSetup, error) {
	var out protocol.ProjectSetup
	if err := c.Call(ctx, protocol.MethodProjectSetupGet, protocol.IDParams{ID: projectID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectSetupUpdate(ctx context.Context, p protocol.ProjectSetupUpdateParams) (*protocol.ProjectSetup, error) {
	var out protocol.ProjectSetup
	if err := c.Call(ctx, protocol.MethodProjectSetupUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectSetupRun(ctx context.Context, p protocol.ProjectSetupRunParams) (*protocol.ProjectSetup, error) {
	var out protocol.ProjectSetup
	if err := c.Call(ctx, protocol.MethodProjectSetupRun, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectEnvList(ctx context.Context, p protocol.ProjectEnvListParams) (*protocol.ProjectEnvListResult, error) {
	var out protocol.ProjectEnvListResult
	if err := c.Call(ctx, protocol.MethodProjectEnvList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectEnvSet(ctx context.Context, p protocol.ProjectEnvSetParams) (*protocol.EnvVar, error) {
	var out protocol.EnvVar
	if err := c.Call(ctx, protocol.MethodProjectEnvSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProjectEnvDelete(ctx context.Context, p protocol.ProjectEnvDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodProjectEnvDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 3. worktree.* ---

func (c *Client) WorktreeList(ctx context.Context, p protocol.WorktreeListParams) (*protocol.WorktreeListResult, error) {
	var out protocol.WorktreeListResult
	if err := c.Call(ctx, protocol.MethodWorktreeList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) WorktreeEnsure(ctx context.Context, p protocol.WorktreeEnsureParams) (*protocol.Worktree, error) {
	var out protocol.Worktree
	if err := c.Call(ctx, protocol.MethodWorktreeEnsure, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) WorktreeArchive(ctx context.Context, id string) (*protocol.Worktree, error) {
	var out protocol.Worktree
	if err := c.Call(ctx, protocol.MethodWorktreeArchive, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) WorktreeRestore(ctx context.Context, id string) (*protocol.Worktree, error) {
	var out protocol.Worktree
	if err := c.Call(ctx, protocol.MethodWorktreeRestore, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) WorktreeDelete(ctx context.Context, p protocol.WorktreeDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodWorktreeDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) WorktreeInstallRift(ctx context.Context, p protocol.WorktreeInstallRiftParams) (*protocol.WorktreeInstallRiftResult, error) {
	var out protocol.WorktreeInstallRiftResult
	if err := c.Call(ctx, protocol.MethodWorktreeInstallRift, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 4. thread.* ---

func (c *Client) ThreadList(ctx context.Context, p protocol.ThreadListParams) (*protocol.ThreadListResult, error) {
	var out protocol.ThreadListResult
	if err := c.Call(ctx, protocol.MethodThreadList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadGet(ctx context.Context, id string) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadCreate(ctx context.Context, p protocol.ThreadCreateParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadUpdate(ctx context.Context, p protocol.ThreadUpdateParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ThreadDelete deletes a thread. It is refused when the thread's sandbox would
// go with it; ThreadDeleteWith can confirm that.
func (c *Client) ThreadDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	return c.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: id})
}

func (c *Client) ThreadDeleteWith(ctx context.Context, p protocol.ThreadDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodThreadDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadArchive(ctx context.Context, p protocol.ThreadToggleParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadArchive, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadPin(ctx context.Context, p protocol.ThreadToggleParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadPin, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadSettle(ctx context.Context, p protocol.ThreadToggleParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadSettle, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadMarkRead(ctx context.Context, p protocol.ThreadMarkReadParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadMarkRead, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadFork(ctx context.Context, p protocol.ThreadForkParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadFork, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadCreateSide(ctx context.Context, p protocol.ThreadCreateSideParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadCreateSide, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadChildren(ctx context.Context, threadID string) (*protocol.ThreadChildrenResult, error) {
	var out protocol.ThreadChildrenResult
	if err := c.Call(ctx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadStop(ctx context.Context, p protocol.ThreadStopParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodThreadStop, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadCompact(ctx context.Context, p protocol.ThreadCompactParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodThreadCompact, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadRegenerateTitle(ctx context.Context, threadID string) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodThreadRegenerateTitle, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadRollback(ctx context.Context, p protocol.ThreadRollbackParams) (*protocol.ThreadRollbackResult, error) {
	var out protocol.ThreadRollbackResult
	if err := c.Call(ctx, protocol.MethodThreadRollback, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadReadToolOutput(ctx context.Context, p protocol.ThreadReadToolOutputParams) (*protocol.ThreadReadToolOutputResult, error) {
	var out protocol.ThreadReadToolOutputResult
	if err := c.Call(ctx, protocol.MethodThreadReadToolOutput, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadContextPreview(ctx context.Context, threadID string) (*protocol.ThreadContextPreviewResult, error) {
	var out protocol.ThreadContextPreviewResult
	if err := c.Call(ctx, protocol.MethodThreadContextPreview, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadMoveHost(ctx context.Context, p protocol.ThreadMoveHostParams) (*protocol.ThreadMoveHostResult, error) {
	var out protocol.ThreadMoveHostResult
	if err := c.Call(ctx, protocol.MethodThreadMoveHost, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ThreadNotify(ctx context.Context, p protocol.ThreadNotifyParams) (*protocol.ThreadNotifyResult, error) {
	var out protocol.ThreadNotifyResult
	if err := c.Call(ctx, protocol.MethodThreadNotify, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CrewNews(ctx context.Context, p protocol.CrewNewsParams) (protocol.CrewNewsResult, error) {
	var out protocol.CrewNewsResult
	err := c.Call(ctx, protocol.MethodCrewNews, p, &out)
	return out, err
}

func (c *Client) ThreadPromptSuggestion(ctx context.Context, threadID string) (*protocol.ThreadPromptSuggestionResult, error) {
	var out protocol.ThreadPromptSuggestionResult
	if err := c.Call(ctx, protocol.MethodThreadPromptSuggestion, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 5. message.* ---

func (c *Client) MessageList(ctx context.Context, p protocol.MessageListParams) (*protocol.MessageListResult, error) {
	var out protocol.MessageListResult
	p.ItemsByPage = true
	if err := c.Call(ctx, protocol.MethodMessageList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ReplyActionCreate(ctx context.Context, p protocol.ReplyActionCreateParams) (*protocol.ReplyActionCreateResult, error) {
	var out protocol.ReplyActionCreateResult
	if err := c.Call(ctx, protocol.MethodReplyActionCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ReplyActionList(ctx context.Context, p protocol.ReplyActionListParams) (*protocol.ReplyActionListResult, error) {
	var out protocol.ReplyActionListResult
	if err := c.Call(ctx, protocol.MethodReplyActionList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ReplyActionPress(ctx context.Context, p protocol.ReplyActionPressParams) (*protocol.ReplyActionPressResult, error) {
	var out protocol.ReplyActionPressResult
	if err := c.Call(ctx, protocol.MethodReplyActionPress, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageSend(ctx context.Context, p protocol.MessageSendParams) (*protocol.MessageSendResult, error) {
	var out protocol.MessageSendResult
	if err := c.CallWithCommandID(ctx, protocol.MethodMessageSend, p.CommandID, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageSteer(ctx context.Context, p protocol.MessageSendParams) (*protocol.MessageSendResult, error) {
	var out protocol.MessageSendResult
	if err := c.CallWithCommandID(ctx, protocol.MethodMessageSteer, p.CommandID, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageEdit(ctx context.Context, p protocol.MessageEditParams) (*protocol.MessageSendResult, error) {
	var out protocol.MessageSendResult
	if err := c.Call(ctx, protocol.MethodMessageEdit, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageRetry(ctx context.Context, p protocol.MessageRetryParams) (*protocol.MessageSendResult, error) {
	var out protocol.MessageSendResult
	if err := c.Call(ctx, protocol.MethodMessageRetry, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageSwitchVersion(ctx context.Context, p protocol.MessageSwitchVersionParams) (*protocol.Message, error) {
	var out protocol.Message
	if err := c.Call(ctx, protocol.MethodMessageSwitchVer, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageQueueList(ctx context.Context, threadID string) (*protocol.MessageQueueListResult, error) {
	var out protocol.MessageQueueListResult
	if err := c.Call(ctx, protocol.MethodMessageQueueList, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageQueueCancel(ctx context.Context, p protocol.MessageQueueItemParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodMessageQueueCancel, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MessageQueueSendNow(ctx context.Context, p protocol.MessageQueueItemParams) (*protocol.MessageSendResult, error) {
	var out protocol.MessageSendResult
	if err := c.Call(ctx, protocol.MethodMessageQueueNow, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MessageInterruptSteer interrupts the running turn to deliver a steered
// message the provider has not taken yet.
func (c *Client) MessageInterruptSteer(ctx context.Context, p protocol.MessageInterruptSteerParams) (*protocol.MessageInterruptSteerResult, error) {
	var out protocol.MessageInterruptSteerResult
	if err := c.Call(ctx, protocol.MethodMessageInterruptSteer, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 6. request.* ---

func (c *Client) RequestList(ctx context.Context, p protocol.RequestListParams) (*protocol.RequestListResult, error) {
	var out protocol.RequestListResult
	if err := c.Call(ctx, protocol.MethodRequestList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RequestGet(ctx context.Context, id string) (*protocol.RuntimeRequest, error) {
	var out protocol.RuntimeRequest
	if err := c.Call(ctx, protocol.MethodRequestGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RequestCreate(ctx context.Context, p protocol.RequestCreateParams) (*protocol.RuntimeRequest, error) {
	var out protocol.RuntimeRequest
	if err := c.Call(ctx, protocol.MethodRequestCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RequestResolve(ctx context.Context, p protocol.RequestResolveParams) (*protocol.RequestResolveResult, error) {
	var out protocol.RequestResolveResult
	if err := c.Call(ctx, protocol.MethodRequestResolve, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) RequestDismiss(ctx context.Context, id string) (*protocol.RuntimeRequest, error) {
	var out protocol.RuntimeRequest
	if err := c.Call(ctx, protocol.MethodRequestDismiss, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RequestCollect takes the answer to a card that a tool call waits for.
func (c *Client) RequestCollect(ctx context.Context, p protocol.RequestCollectParams) (*protocol.RequestCollectResult, error) {
	var out protocol.RequestCollectResult
	if err := c.Call(ctx, protocol.MethodRequestCollect, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 7. folder.* ---

func (c *Client) FolderList(ctx context.Context) (*protocol.FolderListResult, error) {
	var out protocol.FolderListResult
	if err := c.Call(ctx, protocol.MethodFolderList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderCreate(ctx context.Context, p protocol.FolderCreateParams) (*protocol.Folder, error) {
	var out protocol.Folder
	if err := c.Call(ctx, protocol.MethodFolderCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderUpdate(ctx context.Context, p protocol.FolderUpdateParams) (*protocol.Folder, error) {
	var out protocol.Folder
	if err := c.Call(ctx, protocol.MethodFolderUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFolderDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderReorder(ctx context.Context, p protocol.FolderReorderParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFolderReorder, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderAssignThread(ctx context.Context, p protocol.FolderThreadParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFolderAssign, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FolderUnassignThread(ctx context.Context, p protocol.FolderThreadParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFolderUnassign, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 8. tag.* ---

func (c *Client) TagList(ctx context.Context) (*protocol.TagListResult, error) {
	var out protocol.TagListResult
	if err := c.Call(ctx, protocol.MethodTagList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TagCreate(ctx context.Context, p protocol.TagCreateParams) (*protocol.Tag, error) {
	var out protocol.Tag
	if err := c.Call(ctx, protocol.MethodTagCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TagUpdate(ctx context.Context, p protocol.TagUpdateParams) (*protocol.Tag, error) {
	var out protocol.Tag
	if err := c.Call(ctx, protocol.MethodTagUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TagDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTagDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TagAssign(ctx context.Context, p protocol.TagThreadParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTagAssign, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TagUnassign(ctx context.Context, p protocol.TagThreadParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTagUnassign, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 9. captain.* ---

func (c *Client) CaptainList(ctx context.Context) (*protocol.CaptainListResult, error) {
	var out protocol.CaptainListResult
	if err := c.Call(ctx, protocol.MethodCaptainList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCreate(ctx context.Context, p protocol.CaptainCreateParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodCaptainCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainUpdate(ctx context.Context, p protocol.CaptainUpdateParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodCaptainUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainPromoteThread(ctx context.Context, p protocol.CaptainPromoteThreadParams) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodCaptainPromoteThread, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainDemote(ctx context.Context, captainID string) (*protocol.Thread, error) {
	var out protocol.Thread
	if err := c.Call(ctx, protocol.MethodCaptainDemote, protocol.IDParams{ID: captainID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCrewList(ctx context.Context, captainID string) (*protocol.ThreadListResult, error) {
	var out protocol.ThreadListResult
	if err := c.Call(ctx, protocol.MethodCaptainCrewList, protocol.IDParams{ID: captainID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCrewStart(ctx context.Context, p protocol.CrewStartParams) (*protocol.CrewStartResult, error) {
	var out protocol.CrewStartResult
	if err := c.Call(ctx, protocol.MethodCaptainCrewStart, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCrewAdd(ctx context.Context, p protocol.CaptainCrewParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodCaptainCrewAdd, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCrewRemove(ctx context.Context, p protocol.CaptainCrewParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodCaptainCrewRemove, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CaptainCrewMove(ctx context.Context, p protocol.CaptainCrewMoveParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodCaptainCrewMove, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 10. provider.* ---

func (c *Client) ProviderList(ctx context.Context) (*protocol.ProviderListResult, error) {
	var out protocol.ProviderListResult
	if err := c.Call(ctx, protocol.MethodProviderList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProviderRateLimits returns the latest subscription usage per provider;
// p.Refresh asks the hub to probe first (best-effort, throttled).
func (c *Client) ProviderRateLimits(ctx context.Context, p protocol.ProviderRateLimitsParams) (*protocol.ProviderRateLimitsResult, error) {
	var out protocol.ProviderRateLimitsResult
	if err := c.Call(ctx, protocol.MethodProviderRateLimits, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProviderProbe(ctx context.Context, p protocol.ProviderProbeParams) (*protocol.ProviderListResult, error) {
	var out protocol.ProviderListResult
	if err := c.Call(ctx, protocol.MethodProviderProbe, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProviderModels(ctx context.Context, p protocol.ProviderModelsParams) (*protocol.ProviderModelsResult, error) {
	var out protocol.ProviderModelsResult
	if err := c.Call(ctx, protocol.MethodProviderModels, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProviderSetModelFlags(ctx context.Context, p protocol.ProviderSetModelFlagsParams) (*protocol.ModelInfo, error) {
	var out protocol.ModelInfo
	if err := c.Call(ctx, protocol.MethodProviderSetModelFlags, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ProviderPrewarm(ctx context.Context, p protocol.ProviderPrewarmParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodProviderPrewarm, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CheckCLIUpdates(ctx context.Context, params protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error) {
	var out protocol.ProviderCheckUpdatesResult
	if err := c.Call(ctx, protocol.MethodProviderCheckUpdates, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateProviderCLI(ctx context.Context, params protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
	var out protocol.ProviderUpdateCLIResult
	if err := c.Call(ctx, protocol.MethodProviderUpdateCLI, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 11. import.* ---

func (c *Client) ImportScan(ctx context.Context, p protocol.ImportScanParams) (*protocol.ImportScanResult, error) {
	var out protocol.ImportScanResult
	if err := c.Call(ctx, protocol.MethodImportScan, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ImportRun(ctx context.Context, p protocol.ImportRunParams) (*protocol.ImportResult, error) {
	var out protocol.ImportResult
	if err := c.Call(ctx, protocol.MethodImportRun, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 12. terminal.* ---

func (c *Client) TerminalList(ctx context.Context, p protocol.TerminalListParams) (*protocol.TerminalListResult, error) {
	var out protocol.TerminalListResult
	if err := c.Call(ctx, protocol.MethodTerminalList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TerminalCreate(ctx context.Context, p protocol.TerminalCreateParams) (*protocol.TerminalSession, error) {
	var out protocol.TerminalSession
	if err := c.Call(ctx, protocol.MethodTerminalCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TerminalAttach(ctx context.Context, p protocol.TerminalAttachParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodTerminalAttach, p)
}

func (c *Client) TerminalWrite(ctx context.Context, p protocol.TerminalWriteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTerminalWrite, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TerminalResize(ctx context.Context, p protocol.TerminalResizeParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTerminalResize, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) TerminalClose(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodTerminalClose, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 13. git.* ---

func (c *Client) GitStatus(ctx context.Context, p protocol.GitStatusParams) (*protocol.GitStatus, error) {
	var out protocol.GitStatus
	if err := c.Call(ctx, protocol.MethodGitStatus, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitBranches(ctx context.Context, p protocol.GitStatusParams) (*protocol.GitBranchesResult, error) {
	var out protocol.GitBranchesResult
	if err := c.Call(ctx, protocol.MethodGitBranches, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitCheckout(ctx context.Context, p protocol.GitCheckoutParams) (*protocol.GitStatus, error) {
	var out protocol.GitStatus
	if err := c.Call(ctx, protocol.MethodGitCheckout, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitDiff(ctx context.Context, p protocol.GitDiffParams) (*protocol.GitDiffResult, error) {
	var out protocol.GitDiffResult
	if err := c.Call(ctx, protocol.MethodGitDiff, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitTurns(ctx context.Context, threadID string) (*protocol.GitTurnsResult, error) {
	var out protocol.GitTurnsResult
	if err := c.Call(ctx, protocol.MethodGitTurns, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitCheckpoints(ctx context.Context, threadID string) (*protocol.GitCheckpointsResult, error) {
	var out protocol.GitCheckpointsResult
	if err := c.Call(ctx, protocol.MethodGitCheckpoints, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitCommit(ctx context.Context, p protocol.GitCommitParams) (*protocol.GitCommitResult, error) {
	var out protocol.GitCommitResult
	if err := c.Call(ctx, protocol.MethodGitCommit, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitPush(ctx context.Context, p protocol.GitPushParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodGitPush, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GitLog(ctx context.Context, p protocol.GitLogParams) (*protocol.GitLogResult, error) {
	var out protocol.GitLogResult
	if err := c.Call(ctx, protocol.MethodGitLog, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 14. fs.* ---

func (c *Client) FSList(ctx context.Context, p protocol.FSListParams) (*protocol.FSListResult, error) {
	var out protocol.FSListResult
	if err := c.Call(ctx, protocol.MethodFSList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSRead(ctx context.Context, p protocol.FSReadParams) (*protocol.FileContent, error) {
	var out protocol.FileContent
	if err := c.Call(ctx, protocol.MethodFSRead, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSWrite(ctx context.Context, p protocol.FSWriteParams) (*protocol.FSWriteResult, error) {
	var out protocol.FSWriteResult
	if err := c.Call(ctx, protocol.MethodFSWrite, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSDelete(ctx context.Context, p protocol.FSPathParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFSDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSMkdir(ctx context.Context, p protocol.FSPathParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFSMkdir, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSRename(ctx context.Context, p protocol.FSRenameParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodFSRename, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FSStat(ctx context.Context, p protocol.FSPathParams) (*protocol.FileEntry, error) {
	var out protocol.FileEntry
	if err := c.Call(ctx, protocol.MethodFSStat, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 15. search.* ---

func (c *Client) SearchFiles(ctx context.Context, p protocol.SearchFilesParams) (*protocol.SearchResult, error) {
	var out protocol.SearchResult
	if err := c.Call(ctx, protocol.MethodSearchFiles, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SearchContent(ctx context.Context, p protocol.SearchContentParams) (*protocol.SearchResult, error) {
	var out protocol.SearchResult
	if err := c.Call(ctx, protocol.MethodSearchContent, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SearchGlobal(ctx context.Context, p protocol.SearchGlobalParams) (*protocol.SearchGlobalResult, error) {
	var out protocol.SearchGlobalResult
	if err := c.Call(ctx, protocol.MethodSearchGlobal, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 16. ports.* ---

func (c *Client) PortsList(ctx context.Context, p protocol.PortsListParams) (*protocol.PortsListResult, error) {
	var out protocol.PortsListResult
	if err := c.Call(ctx, protocol.MethodPortsList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PortsProbe(ctx context.Context, p protocol.PortsProbeParams) (*protocol.PortsProbeResult, error) {
	var out protocol.PortsProbeResult
	if err := c.Call(ctx, protocol.MethodPortsProbe, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 17. pr.* ---

func (c *Client) PRAutopilotGet(ctx context.Context, p protocol.PRAutopilotParams) (*protocol.PRAutopilot, error) {
	var out protocol.PRAutopilot
	if err := c.Call(ctx, protocol.MethodPRAutopilotGet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRAutopilotSet(ctx context.Context, p protocol.PRAutopilotSetParams) (*protocol.PRAutopilot, error) {
	var out protocol.PRAutopilot
	if err := c.Call(ctx, protocol.MethodPRAutopilotSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRAutopilotList(ctx context.Context, p protocol.PRAutopilotListParams) (*protocol.PRAutopilotListResult, error) {
	var out protocol.PRAutopilotListResult
	if err := c.Call(ctx, protocol.MethodPRAutopilotList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRAutopilotTrigger(ctx context.Context, p protocol.PRAutopilotParams) (*protocol.PRAutopilot, error) {
	var out protocol.PRAutopilot
	if err := c.Call(ctx, protocol.MethodPRAutopilotTrigger, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRList(ctx context.Context, p protocol.PRListParams) (*protocol.PRListResult, error) {
	var out protocol.PRListResult
	if err := c.Call(ctx, protocol.MethodPRList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRGet(ctx context.Context, p protocol.PRGetParams) (*protocol.PullRequest, error) {
	var out protocol.PullRequest
	if err := c.Call(ctx, protocol.MethodPRGet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRDiff(ctx context.Context, p protocol.PRGetParams) (*protocol.PRDiffResult, error) {
	var out protocol.PRDiffResult
	if err := c.Call(ctx, protocol.MethodPRDiff, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRChecks(ctx context.Context, p protocol.PRGetParams) (*protocol.PRChecksResult, error) {
	var out protocol.PRChecksResult
	if err := c.Call(ctx, protocol.MethodPRChecks, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRComments(ctx context.Context, p protocol.PRGetParams) (*protocol.PRCommentsResult, error) {
	var out protocol.PRCommentsResult
	if err := c.Call(ctx, protocol.MethodPRComments, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRCreate(ctx context.Context, p protocol.PRCreateParams) (*protocol.PullRequest, error) {
	var out protocol.PullRequest
	if err := c.Call(ctx, protocol.MethodPRCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRComment(ctx context.Context, p protocol.PRCommentParams) (*protocol.PullComment, error) {
	var out protocol.PullComment
	if err := c.Call(ctx, protocol.MethodPRComment, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRReview(ctx context.Context, p protocol.PRReviewParams) (*protocol.PullReview, error) {
	var out protocol.PullReview
	if err := c.Call(ctx, protocol.MethodPRReview, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRMerge(ctx context.Context, p protocol.PRMergeParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodPRMerge, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRAction(ctx context.Context, p protocol.PRActionParams) (*protocol.PullRequest, error) {
	var out protocol.PullRequest
	if err := c.Call(ctx, protocol.MethodPRAction, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PRMarkViewed(ctx context.Context, p protocol.PRMarkViewedParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodPRMarkViewed, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 18. issue.* ---

func (c *Client) IssueList(ctx context.Context, p protocol.IssueListParams) (*protocol.IssueListResult, error) {
	var out protocol.IssueListResult
	if err := c.Call(ctx, protocol.MethodIssueList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueGet(ctx context.Context, id string) (*protocol.Issue, error) {
	var out protocol.Issue
	if err := c.Call(ctx, protocol.MethodIssueGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueCreate(ctx context.Context, p protocol.IssueCreateParams) (*protocol.Issue, error) {
	var out protocol.Issue
	if err := c.Call(ctx, protocol.MethodIssueCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueUpdate(ctx context.Context, p protocol.IssueUpdateParams) (*protocol.Issue, error) {
	var out protocol.Issue
	if err := c.Call(ctx, protocol.MethodIssueUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodIssueDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueMove(ctx context.Context, p protocol.IssueMoveParams) (*protocol.Issue, error) {
	var out protocol.Issue
	if err := c.Call(ctx, protocol.MethodIssueMove, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueComments(ctx context.Context, issueID string) (*protocol.IssueCommentsResult, error) {
	var out protocol.IssueCommentsResult
	if err := c.Call(ctx, protocol.MethodIssueComments, protocol.IDParams{ID: issueID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueAddComment(ctx context.Context, p protocol.IssueAddCommentParams) (*protocol.IssueComment, error) {
	var out protocol.IssueComment
	if err := c.Call(ctx, protocol.MethodIssueAddComment, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueRelationAdd(ctx context.Context, p protocol.IssueRelationAddParams) (*protocol.IssueRelation, error) {
	var out protocol.IssueRelation
	if err := c.Call(ctx, protocol.MethodIssueRelationAdd, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueRelationDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodIssueRelationDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueStateList(ctx context.Context) (*protocol.IssueStateListResult, error) {
	var out protocol.IssueStateListResult
	if err := c.Call(ctx, protocol.MethodIssueStateList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueStateUpsert(ctx context.Context, state protocol.IssueState) (*protocol.IssueState, error) {
	var out protocol.IssueState
	if err := c.Call(ctx, protocol.MethodIssueStateUpsert, state, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueStateDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodIssueStateDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueStateReorder(ctx context.Context, p protocol.IssueStateReorderParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodIssueStateReorder, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueLabelList(ctx context.Context) (*protocol.IssueLabelListResult, error) {
	var out protocol.IssueLabelListResult
	if err := c.Call(ctx, protocol.MethodIssueLabelList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueLabelUpsert(ctx context.Context, label protocol.IssueLabel) (*protocol.IssueLabel, error) {
	var out protocol.IssueLabel
	if err := c.Call(ctx, protocol.MethodIssueLabelUpsert, label, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) IssueLabelDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodIssueLabelDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 19. automation.* ---

func (c *Client) AutomationList(ctx context.Context, p protocol.AutomationListParams) (*protocol.AutomationListResult, error) {
	var out protocol.AutomationListResult
	if err := c.Call(ctx, protocol.MethodAutomationList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationGet(ctx context.Context, id string) (*protocol.Automation, error) {
	var out protocol.Automation
	if err := c.Call(ctx, protocol.MethodAutomationGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationCreate(ctx context.Context, p protocol.AutomationCreateParams) (*protocol.Automation, error) {
	var out protocol.Automation
	if err := c.Call(ctx, protocol.MethodAutomationCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationUpdate(ctx context.Context, p protocol.AutomationUpdateParams) (*protocol.Automation, error) {
	var out protocol.Automation
	if err := c.Call(ctx, protocol.MethodAutomationUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodAutomationDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationToggle(ctx context.Context, p protocol.AutomationToggleParams) (*protocol.Automation, error) {
	var out protocol.Automation
	if err := c.Call(ctx, protocol.MethodAutomationToggle, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationTrigger(ctx context.Context, id string) (*protocol.AutomationRun, error) {
	var out protocol.AutomationRun
	if err := c.Call(ctx, protocol.MethodAutomationTrigger, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationRuns(ctx context.Context, p protocol.AutomationRunsParams) (*protocol.AutomationRunsResult, error) {
	var out protocol.AutomationRunsResult
	if err := c.Call(ctx, protocol.MethodAutomationRuns, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) AutomationCancelRun(ctx context.Context, runID string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodAutomationCancelRun, protocol.IDParams{ID: runID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 20. drive.* ---

func (c *Client) DriveSyncMount(ctx context.Context, p protocol.DriveSyncMountParams) (*protocol.DriveSyncMountResult, error) {
	var out protocol.DriveSyncMountResult
	if err := c.Call(ctx, protocol.MethodDriveSyncMount, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveVolumeList(ctx context.Context, p protocol.DriveVolumeListParams) (*protocol.DriveVolumeListResult, error) {
	var out protocol.DriveVolumeListResult
	if err := c.Call(ctx, protocol.MethodDriveVolumeList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveVolumeCreate(ctx context.Context, p protocol.DriveVolumeCreateParams) (*protocol.DriveVolume, error) {
	var out protocol.DriveVolume
	if err := c.Call(ctx, protocol.MethodDriveVolumeCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveTree(ctx context.Context, p protocol.DriveTreeParams) (*protocol.DriveTreeResult, error) {
	var out protocol.DriveTreeResult
	if err := c.Call(ctx, protocol.MethodDriveTree, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveRead(ctx context.Context, p protocol.DriveReadParams) (*protocol.FileContent, error) {
	var out protocol.FileContent
	if err := c.Call(ctx, protocol.MethodDriveRead, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveWrite(ctx context.Context, p protocol.DriveWriteParams) (*protocol.DriveEntry, error) {
	var out protocol.DriveEntry
	if err := c.Call(ctx, protocol.MethodDriveWrite, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveDelete(ctx context.Context, p protocol.DriveDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodDriveDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveVersions(ctx context.Context, volumeID string) (*protocol.DriveVersionsResult, error) {
	var out protocol.DriveVersionsResult
	if err := c.Call(ctx, protocol.MethodDriveVersions, protocol.IDParams{ID: volumeID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DriveRestore(ctx context.Context, p protocol.DriveRestoreParams) (*protocol.DriveVolume, error) {
	var out protocol.DriveVolume
	if err := c.Call(ctx, protocol.MethodDriveRestore, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 21. memory.* ---

func (c *Client) MemoryList(ctx context.Context, p protocol.MemoryListParams) (*protocol.MemoryListResult, error) {
	var out protocol.MemoryListResult
	if err := c.Call(ctx, protocol.MethodMemoryList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MemoryGet(ctx context.Context, id string) (*protocol.MemoryTopic, error) {
	var out protocol.MemoryTopic
	if err := c.Call(ctx, protocol.MethodMemoryGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MemorySave(ctx context.Context, p protocol.MemorySaveParams) (*protocol.MemoryTopic, error) {
	var out protocol.MemoryTopic
	if err := c.Call(ctx, protocol.MethodMemorySave, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MemoryForget(ctx context.Context, id string) (*protocol.MemoryTopic, error) {
	var out protocol.MemoryTopic
	if err := c.Call(ctx, protocol.MethodMemoryForget, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MemoryRestore(ctx context.Context, id string) (*protocol.MemoryTopic, error) {
	var out protocol.MemoryTopic
	if err := c.Call(ctx, protocol.MethodMemoryRestore, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 22. skill.* ---

func (c *Client) SkillList(ctx context.Context, p protocol.SkillListParams) (*protocol.SkillListResult, error) {
	var out protocol.SkillListResult
	if err := c.Call(ctx, protocol.MethodSkillList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillGet(ctx context.Context, id string) (*protocol.Skill, error) {
	var out protocol.Skill
	if err := c.Call(ctx, protocol.MethodSkillGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillSave(ctx context.Context, p protocol.SkillSaveParams) (*protocol.Skill, error) {
	var out protocol.Skill
	if err := c.Call(ctx, protocol.MethodSkillSave, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillDelete(ctx context.Context, id string) (*protocol.SkillDeleteResult, error) {
	var out protocol.SkillDeleteResult
	if err := c.Call(ctx, protocol.MethodSkillDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillToggle(ctx context.Context, p protocol.SkillToggleParams) (*protocol.Skill, error) {
	var out protocol.Skill
	if err := c.Call(ctx, protocol.MethodSkillToggle, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillSearch(ctx context.Context, p protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	var out protocol.SkillSearchResult
	if err := c.Call(ctx, protocol.MethodSkillSearch, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillInstall(ctx context.Context, p protocol.SkillInstallParams) (*protocol.SkillInstallResult, error) {
	var out protocol.SkillInstallResult
	if err := c.Call(ctx, protocol.MethodSkillInstall, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillCheckUpdates(ctx context.Context, p protocol.SkillCheckUpdatesParams) (*protocol.SkillCheckUpdatesResult, error) {
	var out protocol.SkillCheckUpdatesResult
	if err := c.Call(ctx, protocol.MethodSkillCheckUpdates, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SkillUpdate(ctx context.Context, p protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	var out protocol.SkillUpdateResult
	if err := c.Call(ctx, protocol.MethodSkillUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 23. mcp.* ---

func (c *Client) MCPList(ctx context.Context, p protocol.MCPListParams) (*protocol.MCPListResult, error) {
	var out protocol.MCPListResult
	if err := c.Call(ctx, protocol.MethodMCPList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPGet(ctx context.Context, id string) (*protocol.MCPServer, error) {
	var out protocol.MCPServer
	if err := c.Call(ctx, protocol.MethodMCPGet, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPUpsert(ctx context.Context, srv protocol.MCPServer) (*protocol.MCPServer, error) {
	var out protocol.MCPServer
	if err := c.Call(ctx, protocol.MethodMCPUpsert, srv, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodMCPDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPToggle(ctx context.Context, p protocol.MCPToggleParams) (*protocol.MCPServer, error) {
	var out protocol.MCPServer
	if err := c.Call(ctx, protocol.MethodMCPToggle, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPProbe(ctx context.Context, id string) (*protocol.MCPServer, error) {
	var out protocol.MCPServer
	if err := c.Call(ctx, protocol.MethodMCPProbe, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPTools(ctx context.Context, id string) (*protocol.MCPToolsResult, error) {
	var out protocol.MCPToolsResult
	if err := c.Call(ctx, protocol.MethodMCPTools, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) MCPCall(ctx context.Context, p protocol.MCPCallParams) (*protocol.MCPCallResult, error) {
	var out protocol.MCPCallResult
	if err := c.Call(ctx, protocol.MethodMCPCall, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 24. settings.* ---

func (c *Client) SettingsGet(ctx context.Context) (*protocol.AppPreferences, error) {
	var out protocol.AppPreferences
	if err := c.Call(ctx, protocol.MethodSettingsGet, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsUpdate(ctx context.Context, p protocol.SettingsUpdateParams) (*protocol.AppPreferences, error) {
	var out protocol.AppPreferences
	if err := c.Call(ctx, protocol.MethodSettingsUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsThemeList(ctx context.Context) (*protocol.SettingsThemeListResult, error) {
	var out protocol.SettingsThemeListResult
	if err := c.Call(ctx, protocol.MethodSettingsThemeList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsThemeUpsert(ctx context.Context, theme protocol.CustomTheme) (*protocol.CustomTheme, error) {
	var out protocol.CustomTheme
	if err := c.Call(ctx, protocol.MethodSettingsThemeUpsert, theme, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsThemeDelete(ctx context.Context, id string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodSettingsThemeDelete, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsNotificationList(ctx context.Context, p protocol.SettingsNotifListParams) (*protocol.SettingsNotifListResult, error) {
	var out protocol.SettingsNotifListResult
	if err := c.Call(ctx, protocol.MethodSettingsNotifList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SettingsNotificationMarkRead(ctx context.Context, p protocol.SettingsNotifMarkReadParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodSettingsNotifMarkRead, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 25. usage.* ---

func (c *Client) UsageSummary(ctx context.Context, p protocol.UsageSummaryParams) (*protocol.UsageSummary, error) {
	var out protocol.UsageSummary
	if err := c.Call(ctx, protocol.MethodUsageSummary, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UsageThread(ctx context.Context, threadID string) (*protocol.UsageThreadResult, error) {
	var out protocol.UsageThreadResult
	if err := c.Call(ctx, protocol.MethodUsageThread, protocol.IDParams{ID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 26. subscribe.* ---

func (c *Client) SubscribeEvents(ctx context.Context, p protocol.SubscribeEventsParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodSubscribeEvents, p)
}

func (c *Client) SubscribeThread(ctx context.Context, p protocol.SubscribeThreadParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodSubscribeThread, p)
}

func (c *Client) SubscribeCommandOutput(ctx context.Context, p protocol.SubscribeCommandOutputParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodSubscribeCommandOutput, p)
}

func (c *Client) SubscribeGit(ctx context.Context, p protocol.SubscribeGitParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodSubscribeGit, p)
}

func (c *Client) SubscribeFS(ctx context.Context, p protocol.SubscribeFSParams) (*Stream, error) {
	return c.Subscribe(ctx, protocol.MethodSubscribeFS, p)
}

// --- 27. host.* ---

func (c *Client) HostList(ctx context.Context, p protocol.HostListParams) (*protocol.HostListResult, error) {
	var out protocol.HostListResult
	if err := c.Call(ctx, protocol.MethodHostList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostGet(ctx context.Context, p protocol.HostGetParams) (*protocol.Host, error) {
	var out protocol.Host
	if err := c.Call(ctx, protocol.MethodHostGet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostAdd(ctx context.Context, p protocol.HostAddParams) (*protocol.Host, error) {
	var out protocol.Host
	if err := c.Call(ctx, protocol.MethodHostAdd, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostUpdate(ctx context.Context, p protocol.HostUpdateParams) (*protocol.Host, error) {
	var out protocol.Host
	if err := c.Call(ctx, protocol.MethodHostUpdate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostRemove(ctx context.Context, p protocol.HostRemoveParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodHostRemove, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostTest(ctx context.Context, p protocol.HostTestParams) (*protocol.HostTestResult, error) {
	var out protocol.HostTestResult
	if err := c.Call(ctx, protocol.MethodHostTest, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostConnect(ctx context.Context, id string) (*protocol.Host, error) {
	var out protocol.Host
	if err := c.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostDisconnect(ctx context.Context, id string) (*protocol.Host, error) {
	var out protocol.Host
	if err := c.Call(ctx, protocol.MethodHostDisconnect, protocol.IDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostPairCreate(ctx context.Context, p protocol.HostPairCreateParams) (*protocol.HostPairCode, error) {
	var out protocol.HostPairCode
	if err := c.Call(ctx, protocol.MethodHostPairCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostPairRedeem(ctx context.Context, p protocol.HostPairRedeemParams) (*protocol.HostPairRedeemResult, error) {
	var out protocol.HostPairRedeemResult
	if err := c.Call(ctx, protocol.MethodHostPairRedeem, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostPairRevoke(ctx context.Context) (*protocol.HostPairRevokeResult, error) {
	var out protocol.HostPairRevokeResult
	if err := c.Call(ctx, protocol.MethodHostPairRevoke, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) HostDiscoverTailscale(ctx context.Context, p protocol.HostDiscoverTailscaleParams) (*protocol.HostDiscoverTailscaleResult, error) {
	var out protocol.HostDiscoverTailscaleResult
	if err := c.Call(ctx, protocol.MethodHostDiscoverTailscale, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- 28. sandbox.* ---

func (c *Client) SandboxProviders(ctx context.Context) (*protocol.SandboxProvidersResult, error) {
	var out protocol.SandboxProvidersResult
	if err := c.Call(ctx, protocol.MethodSandboxProviders, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxSetCredentials(ctx context.Context, p protocol.SandboxSetCredentialsParams) (*protocol.SandboxCredentialStatus, error) {
	var out protocol.SandboxCredentialStatus
	if err := c.Call(ctx, protocol.MethodSandboxSetCredentials, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxDeleteCredentials(ctx context.Context, p protocol.SandboxDeleteCredentialsParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodSandboxDeleteCredentials, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxTestCredentials(ctx context.Context, p protocol.SandboxTestCredentialsParams) (*protocol.SandboxCredentialStatus, error) {
	var out protocol.SandboxCredentialStatus
	if err := c.Call(ctx, protocol.MethodSandboxTestCredentials, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxList(ctx context.Context, p protocol.SandboxListParams) (*protocol.SandboxListResult, error) {
	var out protocol.SandboxListResult
	if err := c.Call(ctx, protocol.MethodSandboxList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SandboxGitHubAccess reports whether managed sandboxes can use the hub's
// GitHub login. It never returns the token.
func (c *Client) SandboxGitHubAccess(ctx context.Context, p protocol.SandboxGitHubAccessParams) (*protocol.SandboxGitHubAccess, error) {
	var out protocol.SandboxGitHubAccess
	if err := c.Call(ctx, protocol.MethodSandboxGitHubAccess, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxCreate(ctx context.Context, p protocol.SandboxCreateParams) (*protocol.SandboxCreateResult, error) {
	var out protocol.SandboxCreateResult
	if err := c.Call(ctx, protocol.MethodSandboxCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxStart(ctx context.Context, p protocol.SandboxActionParams) (*protocol.SandboxInstance, error) {
	var out protocol.SandboxInstance
	if err := c.Call(ctx, protocol.MethodSandboxStart, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxStop(ctx context.Context, p protocol.SandboxActionParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodSandboxStop, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxDeletePreview(ctx context.Context, p protocol.SandboxActionParams) (*protocol.SandboxDeletePreview, error) {
	var out protocol.SandboxDeletePreview
	if err := c.Call(ctx, protocol.MethodSandboxDeletePreview, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HostForgetDeleted removes the chats kept from a deleted machine.
func (c *Client) HostForgetDeleted(ctx context.Context, hostID string) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodHostForgetDeleted, protocol.IDParams{ID: hostID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxDelete(ctx context.Context, p protocol.SandboxDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodSandboxDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxFork(ctx context.Context, p protocol.SandboxForkParams) (*protocol.SandboxCreateResult, error) {
	var out protocol.SandboxCreateResult
	if err := c.Call(ctx, protocol.MethodSandboxFork, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxSnapshotCreate(ctx context.Context, p protocol.SandboxSnapshotCreateParams) (*protocol.SandboxSnapshot, error) {
	var out protocol.SandboxSnapshot
	if err := c.Call(ctx, protocol.MethodSandboxSnapshotCreate, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxSnapshotList(ctx context.Context, p protocol.SandboxSnapshotListParams) (*protocol.SandboxSnapshotListResult, error) {
	var out protocol.SandboxSnapshotListResult
	if err := c.Call(ctx, protocol.MethodSandboxSnapshotList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxSnapshotDelete(ctx context.Context, p protocol.SandboxSnapshotDeleteParams) error {
	return c.Call(ctx, protocol.MethodSandboxSnapshotDelete, p, nil)
}

func (c *Client) SandboxStreamURL(ctx context.Context, p protocol.SandboxStreamURLParams) (*protocol.SandboxStreamURLResult, error) {
	var out protocol.SandboxStreamURLResult
	if err := c.Call(ctx, protocol.MethodSandboxStreamURL, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxOAuthStart(ctx context.Context, p protocol.SandboxOAuthStartParams) (*protocol.SandboxOAuthStatusResult, error) {
	var out protocol.SandboxOAuthStatusResult
	if err := c.Call(ctx, protocol.MethodSandboxOAuthStart, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxOAuthComplete(ctx context.Context, p protocol.SandboxOAuthCompleteParams) (*protocol.SandboxOAuthStatusResult, error) {
	var out protocol.SandboxOAuthStatusResult
	if err := c.Call(ctx, protocol.MethodSandboxOAuthComplete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxOAuthStatus(ctx context.Context, p protocol.SandboxOAuthStatusParams) (*protocol.SandboxOAuthStatusResult, error) {
	var out protocol.SandboxOAuthStatusResult
	if err := c.Call(ctx, protocol.MethodSandboxOAuthStatus, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SandboxOAuthDisconnect(ctx context.Context, p protocol.SandboxOAuthDisconnectParams) error {
	return c.Call(ctx, protocol.MethodSandboxOAuthDisconnect, p, nil)
}

func (c *Client) SandboxExec(ctx context.Context, p protocol.SandboxExecParams) (*protocol.SandboxExecResult, error) {
	var out protocol.SandboxExecResult
	if err := c.Call(ctx, protocol.MethodSandboxExec, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- Thread verification artifacts ---

func (c *Client) ArtifactList(ctx context.Context, p protocol.ArtifactListParams) (*protocol.ArtifactListResult, error) {
	var out protocol.ArtifactListResult
	if err := c.Call(ctx, protocol.MethodArtifactList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArtifactGet(ctx context.Context, p protocol.ArtifactGetParams) (*protocol.ArtifactGetResult, error) {
	var out protocol.ArtifactGetResult
	if err := c.Call(ctx, protocol.MethodArtifactGet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArtifactScan(ctx context.Context, p protocol.ArtifactScanParams) (*protocol.ArtifactListResult, error) {
	var out protocol.ArtifactListResult
	if err := c.Call(ctx, protocol.MethodArtifactScan, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArtifactSave(ctx context.Context, p protocol.ArtifactSaveParams) (*protocol.ArtifactGetResult, error) {
	var out protocol.ArtifactGetResult
	if err := c.Call(ctx, protocol.MethodArtifactSave, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArtifactDelete(ctx context.Context, p protocol.ArtifactDeleteParams) (*protocol.OKResult, error) {
	var out protocol.OKResult
	if err := c.Call(ctx, protocol.MethodArtifactDelete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArtifactAttachPR(ctx context.Context, p protocol.ArtifactAttachPRParams) (*protocol.ArtifactListResult, error) {
	var out protocol.ArtifactListResult
	if err := c.Call(ctx, protocol.MethodArtifactAttachPR, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
