package hosts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// maxDirtyTransferBytes caps total dirty patch + untracked file transfer size (16 MiB).
	maxDirtyTransferBytes = 16 << 20
	// maxHandoffConversationBytes caps the conversation in the first message of
	// the new thread. One message gets at most half of it.
	maxHandoffConversationBytes = 32 * 1024
)

type dirtyUntrackedFile struct {
	RelPath string
	Content string
}

type dirtySnapshot struct {
	RepoIdentity string
	Branch       string
	HeadSHA      string
	RawPatch     string
	DiffFiles    []protocol.DiffFile
	AddedContent map[string]string
	Untracked    []dirtyUntrackedFile
	Warnings     []string
}

func (d *dirtySnapshot) hasChanges() bool {
	return d != nil && (strings.TrimSpace(d.RawPatch) != "" || len(d.DiffFiles) > 0 || len(d.Untracked) > 0)
}

// MoveThreadToHost transfers a thread (metadata, messages, todos, and optional
// dirty git patch) between any two connected hosts (local<->remote or remote<->remote).
//
// Atomicity guarantee: the source thread is NEVER deleted and (when params.ArchiveSource
// is true) is archived ONLY after the destination thread has been durably created.
// Dirty patch application failures are recorded in result.Warnings without failing
// the entire handoff.
func MoveThreadToHost(
	ctx context.Context,
	localStore *store.Store,
	localGit *git.Runner,
	mgr *Manager,
	runs LocalRuns,
	params protocol.ThreadMoveHostParams,
) (protocol.ThreadMoveHostResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if mgr == nil {
		return protocol.ThreadMoveHostResult{}, errors.New("handoff: hosts.Manager is required")
	}
	params.ThreadID = strings.TrimSpace(params.ThreadID)
	params.TargetHostID = strings.TrimSpace(params.TargetHostID)
	if params.ThreadID == "" {
		return protocol.ThreadMoveHostResult{}, errors.New("handoff: threadId is required")
	}
	if params.TargetHostID == "" {
		return protocol.ThreadMoveHostResult{}, errors.New("handoff: targetHostId is required")
	}

	// 1. Resolve source thread metadata, source host, messages, and todos.
	srcThread, srcHostID, srcClient, err := resolveSourceThread(ctx, localStore, mgr, params.ThreadID, params.SourceHostID)
	if err != nil {
		return protocol.ThreadMoveHostResult{}, err
	}

	if srcThread.Kind == protocol.ThreadKindCaptain && params.NoCaptain != nil {
		return protocol.ThreadMoveHostResult{}, params.NoCaptain
	}

	// Reject moving an actively running thread unless ForceStop is requested.
	busy := srcThread.AtWork() || srcThread.Status == protocol.ThreadStatusWaiting
	if busy {
		if !params.ForceStop {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: source thread %s is currently %s (set forceStop=true to stop before moving)", srcThread.ID, srcThread.Status)
		}
	}

	// 2. Resolve destination host client BEFORE mutating anything.
	targetIsLocal := mgr.IsLocalHost(params.TargetHostID)
	var targetClient *client.Client
	targetHostID := params.TargetHostID
	if targetIsLocal {
		targetHostID = LocalHostIDAlias
		if localStore == nil {
			return protocol.ThreadMoveHostResult{}, errors.New("handoff: localStore is required when moving to local host")
		}
	} else {
		var perr error
		targetClient, perr = mgr.PeerClient(ctx, params.TargetHostID)
		if perr != nil {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: connect target host %s: %w", params.TargetHostID, perr)
		}
		if targetClient == nil {
			targetIsLocal = true
			targetHostID = LocalHostIDAlias
		} else if perr = checkTakesMoves(ctx, mgr, params.TargetHostID, targetClient); perr != nil {
			return protocol.ThreadMoveHostResult{}, perr
		}
	}

	// 3. Read the project's repo identity.
	var repoIdentity string
	if srcThread.ProjectID != "" {
		if srcClient != nil {
			if proj, perr := srcClient.ProjectGet(ctx, srcThread.ProjectID); perr == nil && proj != nil {
				repoIdentity = strings.TrimSpace(proj.RepoIdentity)
			}
		} else if localStore != nil {
			if proj, perr := localStore.GetProject(ctx, srcThread.ProjectID); perr == nil {
				repoIdentity = strings.TrimSpace(proj.RepoIdentity)
			}
		}
	}

	// 4. Read where the source worktree is.
	var warnings []string
	source := readSourceCheckout(ctx, localGit, srcClient, srcThread)
	repoIdentity = firstNonEmpty(source.RepoIdentity, repoIdentity)
	sourceBranch := source.Branch

	// 5. Resolve destination project & worktree mode.
	targetProjectID := strings.TrimSpace(params.TargetProjectID)
	if targetProjectID == "" && repoIdentity != "" {
		targetProjectID = matchProjectByRepoIdentity(ctx, localStore, targetClient, repoIdentity)
	}
	worktreeMode := strings.TrimSpace(params.WorktreeMode)
	if worktreeMode == "" {
		switch {
		case strings.TrimSpace(params.TargetPath) != "":
			worktreeMode = "existing_worktree"
		case targetProjectID != "" && srcThread.WorktreeMode == "worktree":
			worktreeMode = "worktree" // Not in the project's own checkout.
		case targetProjectID != "":
			worktreeMode = "checkout"
		default:
			worktreeMode = "scratch"
			if repoIdentity != "" {
				warnings = append(warnings, fmt.Sprintf("no project matching repoIdentity %s on target host %s; created scratch workspace", repoIdentity, targetHostID))
			}
		}
	}
	// The new worktree's base. The other machine may not know the branch.
	baseBranch := sourceBranch
	if worktreeMode == "worktree" && strings.TrimSpace(params.TargetPath) == "" && targetProjectID != "" {
		base, warning, err := targetBase(ctx, localStore, localGit, targetClient, targetProjectID, source)
		if err != nil {
			return protocol.ThreadMoveHostResult{}, err
		}
		baseBranch = base
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	providerID := firstNonEmpty(strings.TrimSpace(params.ProviderID), srcThread.ProviderID)
	modelID := strings.TrimSpace(params.ModelID)
	if modelID == "" && providerID == srcThread.ProviderID {
		modelID = srcThread.ModelID
	}
	if targetIsLocal { // Another machine checks for itself.
		if err := runs.CheckThreadModel(ctx, providerID, modelID); err != nil {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: %w", err)
		}
	}

	// Now that the move can be done, end the turn and take what it leaves.
	if busy {
		if err := stopAndSettle(ctx, localStore, runs, srcClient, srcThread.ID); err != nil {
			return protocol.ThreadMoveHostResult{}, err
		}
	}
	srcMessages, more, err := loadSourceMessages(ctx, localStore, srcClient, srcThread.ID)
	if err != nil {
		return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: load source messages: %w", err)
	}
	var snap *dirtySnapshot
	if params.IncludeDirtyPatch && strings.TrimSpace(srcThread.WorktreePath) != "" {
		snap = captureDirtySnapshot(ctx, localGit, srcClient, srcThread.WorktreePath)
		if snap != nil {
			warnings = append(warnings, snap.Warnings...)
		}
	}

	// Its own, not one that an earlier thread of this title left there.
	worktreeName := uuid.NewString()[:8] + "-" + srcThread.Title

	// What a move that failed left on the other machine, for the apps' lists.
	failed := func(th protocol.Thread) protocol.ThreadMoveHostResult {
		return protocol.ThreadMoveHostResult{TargetThread: th, TargetHostID: targetHostID}
	}

	// 6. Create destination thread, transfer todos, apply dirty patch, and transfer messages/preamble.
	var (
		targetThread       protocol.Thread
		targetWorktreePath string
		patchApplied       bool
		left               string // What stays only in the old thread.
	)

	if targetIsLocal {
		createParams := protocol.ThreadCreateParams{
			HostID:       LocalHostIDAlias,
			Kind:         srcThread.Kind,
			ProjectID:    targetProjectID,
			Title:        srcThread.Title,
			ProviderID:   providerID,
			ModelID:      modelID,
			Effort:       srcThread.Effort,
			WorktreeMode: worktreeMode,
			WorktreePath: strings.TrimSpace(params.TargetPath),
			BaseBranch:   baseBranch,
		}
		if createParams.WorktreePath == "" {
			if targetProjectID != "" {
				if proj, perr := localStore.GetProject(ctx, targetProjectID); perr == nil {
					if worktreeMode == "worktree" && mgr.cfg.LocalWorktrees != nil {
						wt, werr := mgr.cfg.LocalWorktrees.Ensure(ctx, git.EnsureWorktreeParams{
							RepoPath:   proj.RootPath,
							ProjectID:  proj.ID,
							Name:       worktreeName,
							BaseBranch: firstNonEmpty(baseBranch, proj.DefaultBranch),
							NoRift:     true, // Rift starts from the project's checkout as it is.
						})
						if werr == nil {
							createParams.WorktreePath = wt.Path
							createParams.BaseBranch = wt.Branch
						} else {
							// Not in the project's own checkout: the changes
							// would be applied to the user's work there.
							return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: create local worktree: %w", werr)
						}
					} else {
						createParams.WorktreePath = proj.RootPath
					}
				}
			} else if mgr.cfg.LocalWorktrees != nil {
				if scratchDir, serr := mgr.cfg.LocalWorktrees.EnsureScratch(""); serr == nil {
					createParams.WorktreePath = scratchDir
				}
			}
		}

		// Only now: the user may have lowered it during the work above.
		if createParams.PermissionMode, err = accessThere(ctx, localStore, srcClient, params); err != nil {
			return protocol.ThreadMoveHostResult{}, err
		}
		created, cerr := localStore.CreateThread(ctx, createParams)
		if cerr != nil {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: create local target thread: %w", cerr)
		}
		targetThread = created
		targetWorktreePath = created.WorktreePath

		if len(srcThread.Todos) > 0 {
			if terr := localStore.UpdateThreadTodos(ctx, targetThread.ID, srcThread.Todos); terr != nil {
				warnings = append(warnings, fmt.Sprintf("failed to copy todos: %v", terr))
			} else {
				targetThread.Todos = append([]protocol.TodoItem(nil), srcThread.Todos...)
			}
		}

		if params.IncludeDirtyPatch && snap.hasChanges() && targetWorktreePath != "" {
			applied, pWarns := applyDirtySnapshotLocal(ctx, localGit, targetWorktreePath, snap)
			patchApplied = applied
			warnings = append(warnings, pWarns...)
		}

		conversation := ""
		left = leftBehind(srcMessages, more, false)
		if len(srcMessages) > 0 {
			conversation = "The messages follow below."
		}
		preamble := buildHandoffPreamble(srcHostID, srcThread, sourceBranch, conversation, left, params.IncludeDirtyPatch, patchApplied, warnings)
		if _, merr := localStore.CreateMessage(ctx, protocol.Message{
			ThreadID: targetThread.ID,
			Role:     protocol.RoleSystem,
			Status:   "complete",
			Text:     preamble,
		}); merr != nil {
			return failed(targetThread), notMoved(ctx, localStore, nil, targetThread, "Incomplete", merr)
		}
		for _, msg := range srcMessages {
			if _, merr := localStore.CreateMessage(ctx, protocol.Message{
				ThreadID:  targetThread.ID,
				Role:      msg.Role,
				Status:    firstNonEmpty(msg.Status, "complete"),
				Text:      movedText(msg),
				Reasoning: msg.Reasoning,
				Parts:     msg.Parts,
				ModelID:   msg.ModelID,
			}); merr != nil {
				return failed(targetThread), notMoved(ctx, localStore, nil, targetThread, "Incomplete", merr)
			}
		}
	} else {
		createParams := protocol.ThreadCreateParams{
			ID:           params.CaptainID,
			Kind:         srcThread.Kind,
			ProjectID:    targetProjectID,
			Title:        srcThread.Title,
			ProviderID:   providerID,
			ModelID:      modelID,
			Effort:       srcThread.Effort,
			WorktreeMode: worktreeMode,
			WorktreeName: worktreeName,
			WorktreePath: strings.TrimSpace(params.TargetPath),
			BaseBranch:   baseBranch,
		}
		// The user may lower it at any time during the move. What the hub has on
		// record for a Captain follows, before the other machine hears of it.
		access := func() (protocol.PermissionMode, error) {
			now, err := accessThere(ctx, localStore, srcClient, params)
			if err == nil && params.CaptainID != "" {
				err = localStore.LowerRemoteCaptainMode(ctx, params.CaptainID, now)
			}
			return now, err
		}
		if createParams.PermissionMode, err = access(); err != nil {
			return protocol.ThreadMoveHostResult{}, err
		}
		created, cerr := targetClient.ThreadCreate(ctx, createParams)
		if cerr != nil && !refused(cerr) {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("the old thread stays active. It isn't known whether the other machine made the new one, so there may be an empty one there: %w", cerr)
		}
		if cerr != nil {
			return protocol.ThreadMoveHostResult{}, fmt.Errorf("handoff: create remote target thread on %s: %w", targetHostID, cerr)
		}
		targetThread = *created
		targetWorktreePath = targetThread.WorktreePath

		if len(srcThread.Todos) > 0 {
			todosCopy := append([]protocol.TodoItem(nil), srcThread.Todos...)
			if updated, uerr := targetClient.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
				ID:    targetThread.ID,
				Todos: &todosCopy,
			}); uerr != nil {
				warnings = append(warnings, fmt.Sprintf("failed to transfer todos to %s: %v", targetHostID, uerr))
			} else if updated != nil {
				targetThread = *updated
			}
		}

		if params.IncludeDirtyPatch && snap.hasChanges() && targetWorktreePath != "" {
			applied, pWarns := applyDirtySnapshotRemote(ctx, targetClient, targetWorktreePath, snap)
			patchApplied = applied
			warnings = append(warnings, pWarns...)
		}

		conversation, earlier, shortened := conversationExcerpt(srcMessages)
		left = leftBehind(srcMessages, more || earlier, shortened)
		preamble := buildHandoffPreamble(srcHostID, srcThread, sourceBranch, conversation, left, params.IncludeDirtyPatch, patchApplied, warnings)
		if targetClient, err = sendConversation(ctx, mgr, params.TargetHostID, targetClient, &targetThread, access, protocol.MessageSendParams{
			CommandID:  uuid.NewString(),
			ThreadID:   targetThread.ID,
			Text:       preamble,
			ProviderID: providerID,
			ModelID:    modelID,
			Effort:     srcThread.Effort,
		}); err != nil {
			return failed(targetThread), err
		}

		if fresh, ferr := targetClient.ThreadGet(ctx, targetThread.ID); ferr == nil && fresh != nil {
			targetThread = *fresh
		}
	}

	targetThread.HostID = targetHostID
	targetThread.MovedFromHostID = srcHostID
	targetThread.MovedFromThreadID = srcThread.ID

	// 7. Archive source thread ONLY after destination thread has the conversation.
	if params.ArchiveSource {
		if aerr := archiveSource(ctx, localStore, runs, srcClient, srcThread.ID, lastMessageID(srcMessages)); isConflict(aerr) {
			warnings = append(warnings, "the old thread stays active, because it was used or has work left")
		} else if aerr != nil {
			warnings = append(warnings, fmt.Sprintf("failed to archive the old thread: %v", aerr))
		}
	}

	return protocol.ThreadMoveHostResult{
		SourceThreadID:     srcThread.ID,
		SourceHostID:       srcHostID,
		TargetThread:       targetThread,
		TargetHostID:       targetHostID,
		TargetWorktreePath: targetWorktreePath,
		PatchApplied:       patchApplied,
		OnlyInOldThread:    left,
		Warnings:           warnings,
	}, nil
}

// checkTakesMoves refuses a machine that would give a thread back an access that
// the user lowered there while it moves. It asks the machine itself, because
// what the hub noted can be from before an update.
func checkTakesMoves(ctx context.Context, mgr *Manager, hostID string, cli *client.Client) error {
	name := hostID
	if h, err := mgr.GetHost(ctx, protocol.HostGetParams{ID: hostID}); err == nil {
		name = firstNonEmpty(strings.TrimSpace(h.Name), strings.TrimSpace(h.Hostname), hostID)
	}
	health, err := cli.DaemonHealth(ctx)
	if err != nil {
		return fmt.Errorf("handoff: ask %s for its version: %w", name, err)
	}
	if !slices.Contains(health.Capabilities, protocol.CapabilityKeepLowerAccess) {
		return protocol.NewRPCError(protocol.ErrCodeUnsupported, name+" runs an older version of Nova that can't take threads from other machines safely. Update Nova there first. Nothing was moved.", false)
	}
	return nil
}

// How long a move waits for the answer to the message with the conversation, and
// before it asks again. Tests shorten them.
var (
	conversationAnswer = 20 * time.Second
	conversationPause  = time.Second
)

// sendConversation sends the first message of the new thread th, which carries
// the conversation. It returns an error unless the message is in the thread. If
// no clear answer comes, it sends the message again: a machine takes a command
// ID once. So before every try it lowers the access of th to what the old thread
// has now: an earlier try may be there, and the message then changes nothing.
// The other machine compares, as th may have changed there. If the user gave th
// more during the move, this takes it back.
func sendConversation(ctx context.Context, mgr *Manager, hostID string, cli *client.Client, th *protocol.Thread, access func() (protocol.PermissionMode, error), p protocol.MessageSendParams) (*client.Client, error) {
	unclear := func(why string) error {
		return protocol.NewRPCError(protocol.ErrCodeConflict, "the old thread stays active, but there is a new one on the other machine now too: "+why+". Look at the new one before you go on, and archive the one that you don't need", false)
	}
	for try := 1; ; try++ {
		var err error
		if p.PermissionMode, err = access(); err == nil {
			lowering, cancel := context.WithTimeout(ctx, conversationAnswer)
			var now *protocol.Thread
			now, err = cli.ThreadUpdate(lowering, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &p.PermissionMode, KeepLowerAccess: true})
			cancel()
			if err == nil {
				*th = *now
			}
		}
		if err != nil {
			if try == 1 {
				return cli, notMoved(ctx, nil, cli, *th, "Empty", err)
			}
			return cli, unclear(fmt.Sprintf("it isn't known whether the conversation arrived (%v)", err))
		}
		sending, cancel := context.WithTimeout(ctx, conversationAnswer)
		res, err := cli.MessageSend(sending, p)
		cancel()
		if err == nil && (res == nil || res.Message == nil && res.Queued == nil) {
			err = errors.New("the answer was empty")
		}
		switch {
		case err == nil && res.Message != nil:
			return cli, nil
		case err == nil:
			return cli, unclear("that machine took the conversation but hasn't put it in the new thread yet")
		case refused(err) && try == 1:
			return cli, notMoved(ctx, nil, cli, *th, "Empty", err)
		case refused(err) || ctx.Err() != nil || try == 3: // An earlier try may have arrived.
			return cli, unclear(fmt.Sprintf("it isn't known whether the conversation arrived (%v)", err))
		}
		select {
		case <-ctx.Done():
		case <-time.After(conversationPause):
		}
		if again, err := mgr.PeerClient(ctx, hostID); err == nil && again != nil {
			cli = again
		}
	}
}

// refused says that a machine turned a request down before it did anything. After
// any other error it may be done.
func refused(err error) bool {
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Retryable {
		return false
	}
	switch rpcErr.Code {
	case protocol.ErrCodeInvalidRequest, protocol.ErrCodeUnauthorized, protocol.ErrCodeForbidden,
		protocol.ErrCodeNotFound, protocol.ErrCodePrecondition, protocol.ErrCodeUnsupported:
		return true
	}
	return false
}

// notMoved marks the new thread, which the conversation didn't reach, in its
// title and returns the error of the move. It doesn't delete the thread: the
// user may have written in it already.
func notMoved(ctx context.Context, localStore *store.Store, cli *client.Client, th protocol.Thread, mark string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	get, update := localStore.GetThread, localStore.UpdateThread
	if cli != nil {
		get = func(ctx context.Context, id string) (protocol.Thread, error) {
			now, err := cli.ThreadGet(ctx, id)
			if err != nil {
				return protocol.Thread{}, err
			}
			return *now, nil
		}
		update = func(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
			_, err := cli.ThreadUpdate(ctx, p)
			return protocol.Thread{}, err
		}
	}
	named := fmt.Sprintf("(%s) may still have the same name", th.ID)
	if now, err := get(ctx, th.ID); err == nil { // The user may have renamed it.
		title := mark + ": " + now.Title
		if _, err := update(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: &title}); err == nil {
			named = fmt.Sprintf("is now called %q", title)
		}
	}
	// A conflict, because a Captain made this way is still there.
	return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("the conversation didn't arrive, so the old thread stays active. The new one %s, and you can archive it: %v", named, cause), false)
}

func lastMessageID(msgs []protocol.Message) string {
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1].ID
}

// LocalRuns stops threads of this machine and tells whether they run.
type LocalRuns interface {
	StopThread(ctx context.Context, commandID string, p protocol.ThreadStopParams) error
	HasActiveRun(threadID string) bool
	CheckThreadModel(ctx context.Context, providerID, modelID string) error
	LockThread(ctx context.Context, threadID string) (unlock func(), err error)
	ArchiveIfLast(ctx context.Context, threadID, lastMessageID string, subagents bool) error
}

// archiveSource archives the thread that was moved, or returns a conflict if
// last isn't its last message any more.
func archiveSource(ctx context.Context, localStore *store.Store, runs LocalRuns, srcClient *client.Client, threadID, last string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // The lock holds up messages.
	defer cancel()
	if srcClient == nil {
		return runs.ArchiveIfLast(ctx, threadID, last, true)
	}
	unlock, err := runs.LockThread(ctx, threadID) // The hub keeps no message for it meanwhile.
	if err != nil {
		return err
	}
	defer unlock()
	changed := protocol.NewRPCError(protocol.ErrCodeConflict, "something came after the last message that was copied", false)
	if localStore != nil { // The hub keeps messages that its machine didn't take yet.
		if waiting, err := localStore.WaitingMessages(ctx, threadID); err != nil {
			return err
		} else if len(waiting) > 0 {
			return changed
		}
	}
	// An older machine doesn't look for itself.
	if now, _, err := loadSourceMessages(ctx, nil, srcClient, threadID); err != nil {
		return err
	} else if lastMessageID(now) != last {
		return changed
	}
	now, err := srcClient.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: threadID, Value: true, IfLastMessage: &last})
	if err == nil && !now.Archived { // Somebody has brought it back already.
		return changed
	}
	return err
}

func isConflict(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeConflict
}

// How long a turn gets to end before a move: first by itself, then after its
// process was ended. Tests shorten them.
var (
	settleGrace    = 10 * time.Second
	settleTeardown = 5 * time.Second
)

// stopAndSettle stops the source thread's turn and waits until it has ended,
// so that what the agent said last goes along.
func stopAndSettle(ctx context.Context, localStore *store.Store, runs LocalRuns, srcClient *client.Client, threadID string) error {
	running := func() bool {
		if srcClient != nil {
			th, err := srcClient.ThreadGet(ctx, threadID)
			return err != nil || th.AtWork()
		}
		th, err := localStore.GetThread(ctx, threadID)
		return err != nil || th.ActiveRunID != "" || runs.HasActiveRun(threadID)
	}
	for _, step := range []struct {
		teardown bool
		wait     time.Duration
	}{{false, settleGrace}, {true, settleTeardown}} {
		p := protocol.ThreadStopParams{ThreadID: threadID, Teardown: step.teardown}
		var err error
		if srcClient != nil {
			_, err = srcClient.ThreadStop(ctx, p)
		} else if runs != nil {
			err = runs.StopThread(ctx, "", p)
		} else {
			err = errors.New("no way to stop it")
		}
		if err != nil {
			return fmt.Errorf("handoff: stop active source thread: %w", err)
		}
		for deadline := time.Now().Add(step.wait); time.Now().Before(deadline); {
			if !running() {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return protocol.NewRPCError(protocol.ErrCodeConflict, "the thread's turn doesn't end, so it wasn't moved", true)
}

type sourceCheckout struct {
	RepoIdentity, Branch, HeadSHA string
}

func readSourceCheckout(ctx context.Context, localGit *git.Runner, srcClient *client.Client, thread protocol.Thread) sourceCheckout {
	src := sourceCheckout{Branch: strings.TrimSpace(thread.Branch)}
	dir := strings.TrimSpace(thread.WorktreePath)
	if dir == "" {
		return src
	}
	if srcClient != nil {
		if st, err := srcClient.GitStatus(ctx, protocol.GitStatusParams{WorktreePath: dir}); err == nil && st != nil {
			src.Branch, src.HeadSHA = firstNonEmpty(st.Branch, src.Branch), st.HeadSHA
		}
	} else if localGit != nil {
		if ident, err := localGit.CheckoutIdentity(ctx, dir); err == nil {
			src.RepoIdentity, src.HeadSHA = ident.RepoIdentity, ident.HeadSHA
			src.Branch = firstNonEmpty(ident.Branch, src.Branch)
		}
	}
	return src
}

// targetBase says what a new worktree on the target starts from: the source's
// last commit if the target has it, or else the source's branch, which may be
// at another commit there. Without
// either the committed work would stay behind, so that is refused.
func targetBase(ctx context.Context, localStore *store.Store, localGit *git.Runner, targetClient *client.Client, projectID string, src sourceCheckout) (base, warning string, err error) {
	if src.Branch == "" && src.HeadSHA == "" {
		return "", "", nil
	}
	var branches protocol.GitBranchesResult
	var hasCommit func(sha string) bool
	if targetClient != nil {
		proj, err := targetClient.ProjectGet(ctx, projectID)
		if err != nil {
			return "", "", fmt.Errorf("handoff: read target project: %w", err)
		}
		res, err := targetClient.GitBranches(ctx, protocol.GitStatusParams{WorktreePath: proj.RootPath})
		if err != nil {
			return "", "", fmt.Errorf("handoff: read target branches: %w", err)
		}
		branches = *res
		hasCommit = func(sha string) bool {
			_, err := targetClient.GitDiff(ctx, protocol.GitDiffParams{WorktreePath: proj.RootPath, Scope: protocol.DiffScopeTurn, FromSHA: sha, ToSHA: sha})
			return err == nil
		}
	} else {
		proj, err := localStore.GetProject(ctx, projectID)
		if err != nil {
			return "", "", fmt.Errorf("handoff: read target project: %w", err)
		}
		if localGit == nil {
			return src.Branch, "", nil
		}
		if branches, err = localGit.Branches(ctx, proj.RootPath); err != nil {
			return "", "", fmt.Errorf("handoff: read target branches: %w", err)
		}
		hasCommit = func(sha string) bool {
			_, err := localGit.ResolveRev(ctx, proj.RootPath, sha+"^{commit}")
			return err == nil
		}
	}
	commitThere := src.HeadSHA != "" && hasCommit(src.HeadSHA)
	switch {
	case commitThere:
		return src.HeadSHA, "", nil
	case src.Branch != "" && slices.Contains(branches.Branches, src.Branch):
		if src.HeadSHA != "" {
			warning = fmt.Sprintf("branch %s on the target host lacks the source's last commit; push it there to continue from it", src.Branch)
		}
		return src.Branch, warning, nil
	}
	return "", "", protocol.NewRPCError(protocol.ErrCodeConflict,
		fmt.Sprintf("the target host has neither the branch %s nor its last commit; push the branch and fetch it there first", src.Branch), false)
}

func resolveSourceThread(ctx context.Context, localStore *store.Store, mgr *Manager, threadID, hostID string) (protocol.Thread, string, *client.Client, error) {
	if hostID != "" {
		cli, err := mgr.PeerClient(ctx, hostID)
		if err == nil && cli == nil {
			err = ErrLocalHost
		}
		if err != nil {
			return protocol.Thread{}, "", nil, fmt.Errorf("handoff: the machine that this Captain runs on can't be reached, so it can't be moved: %w", err)
		}
		thr, err := cli.ThreadGet(ctx, threadID)
		if err != nil {
			return protocol.Thread{}, "", nil, fmt.Errorf("handoff: read this Captain on its machine: %w", err)
		}
		if thr.ID != threadID {
			return protocol.Thread{}, "", nil, errors.New("handoff: the machine of this Captain answered with another thread")
		}
		thr.HostID = hostID
		return *thr, hostID, cli, nil
	}
	if localStore != nil {
		thr, err := localStore.GetThread(ctx, threadID)
		if err == nil {
			if mgr.IsLocalHost(thr.HostID) {
				return thr, LocalHostIDAlias, nil, nil
			}
			// Thread record mirrored locally with remote HostID; fetch fresh state from owning peer.
			cli, perr := mgr.PeerClient(ctx, thr.HostID)
			if perr != nil {
				return protocol.Thread{}, "", nil, fmt.Errorf("handoff: connect source host %s: %w", thr.HostID, perr)
			}
			if cli != nil {
				remoteThr, rerr := cli.ThreadGet(ctx, threadID)
				if rerr != nil {
					return protocol.Thread{}, "", nil, fmt.Errorf("handoff: fetch source thread from %s: %w", thr.HostID, rerr)
				}
				remoteThr.HostID = thr.HostID
				return *remoteThr, thr.HostID, cli, nil
			}
			return thr, LocalHostIDAlias, nil, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return protocol.Thread{}, "", nil, fmt.Errorf("handoff: read source thread: %w", err)
		}
	}

	// Fallback: search connected remote hosts if thread is not in localStore.
	hostsList, err := mgr.ListHosts(ctx, protocol.HostListParams{})
	if err == nil {
		for _, h := range hostsList {
			if h.IsLocal || h.Status != protocol.HostStatusOnline {
				continue
			}
			cli, perr := mgr.PeerClient(ctx, h.ID)
			if perr != nil || cli == nil {
				continue
			}
			if remoteThr, rerr := cli.ThreadGet(ctx, threadID); rerr == nil && remoteThr != nil {
				remoteThr.HostID = h.ID
				return *remoteThr, h.ID, cli, nil
			}
		}
	}

	return protocol.Thread{}, "", nil, fmt.Errorf("handoff: source thread %s not found", threadID)
}

// accessThere is what the thread that is moved runs with now, on its machine.
func accessThere(ctx context.Context, localStore *store.Store, srcClient *client.Client, p protocol.ThreadMoveHostParams) (mode protocol.PermissionMode, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("handoff: read the access that the thread has: %w", err)
		}
	}()
	if p.CaptainAccess != nil {
		return p.CaptainAccess(ctx)
	}
	if srcClient == nil {
		t, err := localStore.GetThread(ctx, p.ThreadID)
		if err != nil {
			return "", err
		}
		return AccessOf(ctx, t, localStore.GetPreferences)
	}
	t, err := srcClient.ThreadGet(ctx, p.ThreadID)
	if err != nil {
		return "", err
	}
	return AccessOf(ctx, *t, func(ctx context.Context) (protocol.AppPreferences, error) {
		prefs, err := srcClient.SettingsGet(ctx)
		if err != nil {
			return protocol.AppPreferences{}, err
		}
		return *prefs, nil
	})
}

// loadSourceMessages returns the newest messages, oldest first, and whether
// there are more before them.
func loadSourceMessages(ctx context.Context, localStore *store.Store, srcClient *client.Client, threadID string) ([]protocol.Message, bool, error) {
	p := protocol.MessageListParams{ThreadID: threadID, Limit: 500}
	if srcClient != nil {
		res, err := srcClient.MessageList(ctx, p)
		if err != nil {
			return nil, false, err
		}
		return res.Messages, res.HasMore, nil
	}
	if localStore == nil {
		return nil, false, nil
	}
	res, err := localStore.ListMessages(ctx, p)
	return res.Messages, res.HasMore, err
}

func matchProjectByRepoIdentity(ctx context.Context, localStore *store.Store, targetClient *client.Client, repoIdentity string) string {
	repoIdentity = strings.TrimSpace(repoIdentity)
	if repoIdentity == "" {
		return ""
	}
	if targetClient != nil {
		res, err := targetClient.ProjectList(ctx, protocol.ProjectListParams{})
		if err != nil || res == nil {
			return ""
		}
		for _, p := range res.Projects {
			if strings.TrimSpace(p.RepoIdentity) == repoIdentity {
				return p.ID
			}
		}
		return ""
	}
	if localStore == nil {
		return ""
	}
	projects, err := localStore.ListProjectsByHost(ctx, protocol.ProjectListParams{HostID: LocalHostIDAlias})
	if err != nil {
		return ""
	}
	for _, p := range projects {
		if strings.TrimSpace(p.RepoIdentity) == repoIdentity {
			return p.ID
		}
	}
	return ""
}

func captureDirtySnapshot(ctx context.Context, localGit *git.Runner, srcClient *client.Client, worktreePath string) *dirtySnapshot {
	snap := &dirtySnapshot{
		AddedContent: make(map[string]string),
	}

	if srcClient != nil {
		// Remote source: gather status + unified diff + untracked files via RPC.
		st, serr := srcClient.GitStatus(ctx, protocol.GitStatusParams{WorktreePath: worktreePath})
		if serr == nil && st != nil {
			snap.Branch = st.Branch
			snap.HeadSHA = st.HeadSHA
		}
		diffRes, derr := srcClient.GitDiff(ctx, protocol.GitDiffParams{
			WorktreePath: worktreePath,
			Scope:        protocol.DiffScopeUncommitted,
		})
		if derr == nil && diffRes != nil {
			snap.DiffFiles = diffRes.Files
			var raw strings.Builder
			for _, f := range diffRes.Files {
				if f.Patch != "" {
					raw.WriteString(f.Patch)
					if !strings.HasSuffix(f.Patch, "\n") {
						raw.WriteByte('\n')
					}
				}
				if f.Status == "added" && !f.Binary {
					if fc, rerr := srcClient.FSRead(ctx, protocol.FSReadParams{RootPath: worktreePath, RelPath: f.Path}); rerr == nil && fc != nil && fc.Kind == "text" {
						snap.AddedContent[f.Path] = fc.Content
					}
				}
			}
			snap.RawPatch = raw.String()
		}
		if st != nil {
			var totalBytes int
			for _, rel := range st.Untracked {
				fc, rerr := srcClient.FSRead(ctx, protocol.FSReadParams{RootPath: worktreePath, RelPath: rel})
				if rerr != nil || fc == nil {
					snap.Warnings = append(snap.Warnings, fmt.Sprintf("could not read untracked file %s: %v", rel, rerr))
					continue
				}
				if fc.Kind != "text" {
					snap.Warnings = append(snap.Warnings, fmt.Sprintf("skipped binary untracked file %s", rel))
					continue
				}
				if totalBytes+len(fc.Content) > maxDirtyTransferBytes {
					snap.Warnings = append(snap.Warnings, fmt.Sprintf("skipped untracked file %s: dirty transfer size cap (%d bytes) exceeded", rel, maxDirtyTransferBytes))
					continue
				}
				totalBytes += len(fc.Content)
				snap.Untracked = append(snap.Untracked, dirtyUntrackedFile{RelPath: rel, Content: fc.Content})
			}
		}
		return snap
	}

	if localGit == nil {
		return snap
	}

	if ident, err := localGit.CheckoutIdentity(ctx, worktreePath); err == nil {
		snap.RepoIdentity = ident.RepoIdentity
		snap.Branch = ident.Branch
		snap.HeadSHA = ident.HeadSHA
	} else {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("source worktree is not a git repo: %v", err))
		return snap
	}

	st, err := localGit.Status(ctx, worktreePath)
	if err != nil {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("git status failed on source worktree: %v", err))
		return snap
	}
	if snap.Branch == "" {
		snap.Branch = st.Branch
	}
	if snap.HeadSHA == "" {
		snap.HeadSHA = st.HeadSHA
	}

	if diffRes, derr := localGit.DiffUncommitted(ctx, worktreePath, ""); derr == nil {
		snap.DiffFiles = diffRes.Files
	}

	diffArgs := append(git.DeterministicDiffPrefix(), "--unified=3")
	if snap.HeadSHA != "" {
		diffArgs = append(diffArgs, snap.HeadSHA)
	} else {
		diffArgs = append(diffArgs, "--cached")
	}
	outside, err := localGit.WithoutDataDir(ctx, st.WorktreePath)
	if err != nil {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("could not read the source worktree: %v", err))
		return snap
	}
	diffArgs = append(diffArgs, outside...)
	files := workspace.NewFS(workspace.WithDataDir(localGit.DataDir()))
	if rawOut, _, rerr := localGit.Run(ctx, worktreePath, git.PriorityInteractive, nil, diffArgs...); rerr == nil {
		if len(rawOut) <= maxDirtyTransferBytes {
			snap.RawPatch = string(rawOut)
		} else {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("dirty patch (%d bytes) exceeds %d byte transfer cap; skipped raw patch", len(rawOut), maxDirtyTransferBytes))
		}
	}

	usedBytes := len(snap.RawPatch)
	for _, df := range snap.DiffFiles {
		if df.Status == "added" && !df.Binary {
			if data, tooLarge, rerr := readDirtyFile(files, st.WorktreePath, df.Path, maxDirtyTransferBytes); rerr == nil && !tooLarge && utf8.Valid(data) {
				if usedBytes+len(data) <= maxDirtyTransferBytes {
					snap.AddedContent[df.Path] = string(data)
					usedBytes += len(data)
				}
			}
		}
	}

	for _, rel := range st.Untracked {
		data, tooLarge, rerr := readDirtyFile(files, st.WorktreePath, rel, maxDirtyTransferBytes-usedBytes)
		if errors.Is(rerr, workspace.ErrNotRegularFile) || errors.Is(rerr, os.ErrNotExist) {
			continue // Such as a new folder, which git names as one.
		}
		if tooLarge {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("skipped untracked file %s: transfer size cap exceeded", rel))
			continue
		}
		if rerr != nil {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("failed reading untracked file %s: %v", rel, rerr))
			continue
		}
		if !utf8.Valid(data) {
			snap.Warnings = append(snap.Warnings, fmt.Sprintf("skipped binary untracked file %s", rel))
			continue
		}
		usedBytes += len(data)
		snap.Untracked = append(snap.Untracked, dirtyUntrackedFile{
			RelPath: filepath.ToSlash(rel),
			Content: string(data),
		})
	}

	return snap
}

// readDirtyFile reads a file of the checkout root as a client may read it.
func readDirtyFile(files *workspace.FS, root, rel string, limit int) (data []byte, tooLarge bool, err error) {
	if err := plainName(rel); err != nil {
		return nil, false, err
	}
	f, info, err := files.Open(root, rel)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if info.Size() > int64(limit) {
		return nil, true, nil
	}
	data, err = io.ReadAll(io.LimitReader(f, int64(limit)+1))
	return data, err == nil && len(data) > limit, err
}

// plainName refuses names that the workspace would take for another file's.
func plainName(rel string) error {
	if strings.TrimSpace(rel) != rel || strings.Contains(rel, `\`) {
		return errors.New("a file with such a name can't be moved")
	}
	return nil
}

func applyDirtySnapshotLocal(ctx context.Context, localGit *git.Runner, targetDir string, snap *dirtySnapshot) (bool, []string) {
	var warnings []string
	hadFailure := false
	appliedAny := false
	dataDir := ""
	if localGit != nil {
		dataDir = localGit.DataDir()
	}
	files := workspace.NewFS(workspace.WithDataDir(dataDir))
	if _, err := files.ResolvePath(targetDir, "", false); err != nil {
		return false, []string{fmt.Sprintf("the changes were not applied: %v", err)}
	}

	if strings.TrimSpace(snap.RawPatch) != "" {
		if localGit == nil {
			warnings = append(warnings, "local git runner unavailable; could not apply dirty patch")
			hadFailure = true
		} else {
			err := localGit.RefusePatch(ctx, targetDir, snap.RawPatch)
			if err != nil {
				return false, append(warnings, fmt.Sprintf("dirty patch was not applied, nor was any file copied: %v", err))
			}
			_, _, err = localGit.RunWithStdin(ctx, targetDir, git.PriorityInteractive, nil,
				strings.NewReader(snap.RawPatch), "apply", "--3way", "--whitespace=nowarn")
			if err != nil {
				_, _, err2 := localGit.RunWithStdin(ctx, targetDir, git.PriorityInteractive, nil,
					strings.NewReader(snap.RawPatch), "apply", "--whitespace=nowarn")
				if err2 != nil {
					warnings = append(warnings, fmt.Sprintf("dirty patch did not apply cleanly locally: %v", err2))
					hadFailure = true
				} else {
					appliedAny = true
				}
			} else {
				appliedAny = true
			}
		}
	}

	for _, uf := range snap.Untracked {
		cleanRel := filepath.Clean(filepath.FromSlash(uf.RelPath))
		if filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
			warnings = append(warnings, fmt.Sprintf("skipped unsafe untracked path %q", uf.RelPath))
			hadFailure = true
			continue
		}
		err := plainName(uf.RelPath)
		if err == nil {
			if _, err = files.CreateFile(ctx, targetDir, uf.RelPath, uf.Content); errors.Is(err, store.ErrAlreadyExists) {
				_, err = files.WriteFile(ctx, targetDir, uf.RelPath, uf.Content, "")
			}
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("write untracked file %s failed: %v", uf.RelPath, err))
			hadFailure = true
			continue
		}
		appliedAny = true
	}

	return appliedAny && !hadFailure, warnings
}

func applyDirtySnapshotRemote(ctx context.Context, targetClient *client.Client, targetDir string, snap *dirtySnapshot) (bool, []string) {
	var warnings []string
	hadFailure := false
	appliedAny := false

	for _, df := range snap.DiffFiles {
		if df.Binary {
			warnings = append(warnings, fmt.Sprintf("skipped binary diff for %s", df.Path))
			hadFailure = true
			continue
		}
		switch df.Status {
		case "deleted":
			if _, err := targetClient.FSDelete(ctx, protocol.FSPathParams{
				RootPath: targetDir,
				RelPath:  df.Path,
			}); err != nil {
				warnings = append(warnings, fmt.Sprintf("remote delete %s failed: %v", df.Path, err))
				hadFailure = true
			} else {
				appliedAny = true
			}

		case "added":
			content, ok := snap.AddedContent[df.Path]
			if !ok {
				content = extractAddedContentFromPatch(df.Patch)
			}
			if _, err := targetClient.FSWrite(ctx, protocol.FSWriteParams{
				RootPath: targetDir,
				RelPath:  df.Path,
				Content:  content,
			}); err != nil {
				warnings = append(warnings, fmt.Sprintf("remote write added file %s failed: %v", df.Path, err))
				hadFailure = true
			} else {
				appliedAny = true
			}

		case "renamed":
			readPath := firstNonEmpty(df.OldPath, df.Path)
			existing, err := targetClient.FSRead(ctx, protocol.FSReadParams{
				RootPath: targetDir,
				RelPath:  readPath,
			})
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("remote read renamed source %s failed: %v", readPath, err))
				hadFailure = true
				continue
			}
			nextContent := existing.Content
			if strings.Contains(df.Patch, "@@ ") {
				patched, perr := applyUnifiedHunks(existing.Content, df.Patch)
				if perr != nil {
					warnings = append(warnings, fmt.Sprintf("remote patch conflict on renamed file %s: %v", df.Path, perr))
					hadFailure = true
					continue
				}
				nextContent = patched
			}
			if _, err := targetClient.FSWrite(ctx, protocol.FSWriteParams{
				RootPath: targetDir,
				RelPath:  df.Path,
				Content:  nextContent,
			}); err != nil {
				warnings = append(warnings, fmt.Sprintf("remote write renamed target %s failed: %v", df.Path, err))
				hadFailure = true
				continue
			}
			if df.OldPath != "" && df.OldPath != df.Path {
				_, _ = targetClient.FSDelete(ctx, protocol.FSPathParams{
					RootPath: targetDir,
					RelPath:  df.OldPath,
				})
			}
			appliedAny = true

		default: // "modified" or "copied"
			existing, err := targetClient.FSRead(ctx, protocol.FSReadParams{
				RootPath: targetDir,
				RelPath:  df.Path,
			})
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("remote read %s for patch failed: %v", df.Path, err))
				hadFailure = true
				continue
			}
			patched, perr := applyUnifiedHunks(existing.Content, df.Patch)
			if perr != nil {
				warnings = append(warnings, fmt.Sprintf("remote patch conflict on %s: %v", df.Path, perr))
				hadFailure = true
				continue
			}
			if _, err := targetClient.FSWrite(ctx, protocol.FSWriteParams{
				RootPath:    targetDir,
				RelPath:     df.Path,
				Content:     patched,
				ExpectedSHA: existing.SHA256,
			}); err != nil {
				warnings = append(warnings, fmt.Sprintf("remote write patched %s failed: %v", df.Path, err))
				hadFailure = true
				continue
			}
			appliedAny = true
		}
	}

	for _, uf := range snap.Untracked {
		if _, err := targetClient.FSWrite(ctx, protocol.FSWriteParams{
			RootPath: targetDir,
			RelPath:  uf.RelPath,
			Content:  uf.Content,
		}); err != nil {
			warnings = append(warnings, fmt.Sprintf("remote write untracked file %s failed: %v", uf.RelPath, err))
			hadFailure = true
		} else {
			appliedAny = true
		}
	}

	return appliedAny && !hadFailure, warnings
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []string
}

func parseUnifiedHunks(patch string) ([]diffHunk, error) {
	rawLines := strings.Split(patch, "\n")
	var hunks []diffHunk
	var cur *diffHunk

	for _, line := range rawLines {
		if strings.HasPrefix(line, "@@ ") {
			h, err := parseHunkHeader(line)
			if err != nil {
				return nil, err
			}
			hunks = append(hunks, h)
			cur = &hunks[len(hunks)-1]
			continue
		}
		if cur == nil {
			continue
		}
		if line == `\ No newline at end of file` {
			continue
		}
		if len(line) == 0 {
			continue
		}
		switch line[0] {
		case ' ', '+', '-':
			cur.lines = append(cur.lines, line)
		}
	}
	return hunks, nil
}

func parseHunkHeader(header string) (diffHunk, error) {
	// Format: @@ -oldStart[,oldCount] +newStart[,newCount] @@ ...
	trimmed := strings.TrimPrefix(header, "@@ ")
	idx := strings.Index(trimmed, " @@")
	if idx < 0 {
		return diffHunk{}, fmt.Errorf("malformed hunk header: %q", header)
	}
	ranges := strings.Fields(trimmed[:idx])
	if len(ranges) < 2 {
		return diffHunk{}, fmt.Errorf("malformed hunk ranges: %q", header)
	}
	oldStart, oldCount, err := parseHunkRange(strings.TrimPrefix(ranges[0], "-"))
	if err != nil {
		return diffHunk{}, err
	}
	newStart, newCount, err := parseHunkRange(strings.TrimPrefix(ranges[1], "+"))
	if err != nil {
		return diffHunk{}, err
	}
	return diffHunk{
		oldStart: oldStart,
		oldCount: oldCount,
		newStart: newStart,
		newCount: newCount,
	}, nil
}

func parseHunkRange(spec string) (int, int, error) {
	if a, b, ok := strings.Cut(spec, ","); ok {
		start, err := strconv.Atoi(a)
		if err != nil {
			return 0, 0, err
		}
		count, err := strconv.Atoi(b)
		if err != nil {
			return 0, 0, err
		}
		return start, count, nil
	}
	start, err := strconv.Atoi(spec)
	if err != nil {
		return 0, 0, err
	}
	return start, 1, nil
}

// applyUnifiedHunks applies standard unified diff hunks to original text in memory,
// returning an error if any hunk's context/deleted lines do not match.
func applyUnifiedHunks(original, patch string) (string, error) {
	hunks, err := parseUnifiedHunks(patch)
	if err != nil {
		return "", err
	}
	if len(hunks) == 0 {
		return original, nil
	}

	trailingNewline := strings.HasSuffix(original, "\n")
	var lines []string
	if original != "" {
		trimmed := original
		if trailingNewline {
			trimmed = trimmed[:len(trimmed)-1]
		}
		lines = strings.Split(trimmed, "\n")
	}

	offset := 0
	for _, h := range hunks {
		var expectedOld []string
		var replacement []string
		for _, l := range h.lines {
			switch l[0] {
			case ' ':
				expectedOld = append(expectedOld, l[1:])
				replacement = append(replacement, l[1:])
			case '-':
				expectedOld = append(expectedOld, l[1:])
			case '+':
				replacement = append(replacement, l[1:])
			}
		}

		targetIdx := h.oldStart - 1 + offset
		if h.oldStart == 0 {
			targetIdx = 0
		}
		matchIdx := findHunkMatch(lines, expectedOld, targetIdx)
		if matchIdx < 0 {
			return "", fmt.Errorf("hunk at line %d does not match target file", h.oldStart)
		}

		next := make([]string, 0, len(lines)-len(expectedOld)+len(replacement))
		next = append(next, lines[:matchIdx]...)
		next = append(next, replacement...)
		next = append(next, lines[matchIdx+len(expectedOld):]...)
		lines = next
		offset += len(replacement) - len(expectedOld)
	}

	if len(lines) == 0 {
		return "", nil
	}
	out := strings.Join(lines, "\n")
	if trailingNewline || strings.Contains(patch, "\n+") {
		out += "\n"
	}
	return out, nil
}

func findHunkMatch(lines, expected []string, preferred int) int {
	if len(expected) == 0 {
		if preferred < 0 {
			return 0
		}
		if preferred > len(lines) {
			return len(lines)
		}
		return preferred
	}
	matchesAt := func(pos int) bool {
		if pos < 0 || pos+len(expected) > len(lines) {
			return false
		}
		for i := range expected {
			if lines[pos+i] != expected[i] {
				return false
			}
		}
		return true
	}
	if matchesAt(preferred) {
		return preferred
	}
	// Small bounded search around preferred offset for slightly shifted lines.
	for delta := 1; delta <= 50; delta++ {
		if matchesAt(preferred - delta) {
			return preferred - delta
		}
		if matchesAt(preferred + delta) {
			return preferred + delta
		}
	}
	return -1
}

func extractAddedContentFromPatch(patch string) string {
	hunks, err := parseUnifiedHunks(patch)
	if err != nil {
		return ""
	}
	var lines []string
	for _, h := range hunks {
		for _, l := range h.lines {
			if len(l) > 0 && l[0] == '+' {
				lines = append(lines, l[1:])
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func buildHandoffPreamble(
	sourceHostID string,
	srcThread protocol.Thread,
	branch string,
	conversation string,
	left string,
	requestedPatch bool,
	patchApplied bool,
	warnings []string,
) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## Thread Handoff Context\n")
	fmt.Fprintf(&sb, "- **Source Host:** `%s`\n", firstNonEmpty(sourceHostID, LocalHostIDAlias))
	fmt.Fprintf(&sb, "- **Source Thread:** `%s` (%s)\n", srcThread.ID, srcThread.Title)
	if branch != "" {
		fmt.Fprintf(&sb, "- **Branch:** `%s`\n", branch)
	}
	switch {
	case !requestedPatch:
		fmt.Fprintf(&sb, "- **Dirty Patch:** not requested\n")
	case patchApplied:
		fmt.Fprintf(&sb, "- **Dirty Patch:** applied cleanly\n")
	case len(warnings) > 0:
		fmt.Fprintf(&sb, "- **Dirty Patch:** partial or skipped with warnings (%s)\n", strings.Join(warnings, "; "))
	default:
		fmt.Fprintf(&sb, "- **Dirty Patch:** working tree was clean\n")
	}

	if len(srcThread.Todos) > 0 {
		sb.WriteString("\n### Transferred Todos\n")
		for _, todo := range srcThread.Todos {
			fmt.Fprintf(&sb, "- [%s] %s\n", todo.Status, todo.Title)
		}
	}

	if conversation != "" {
		sb.WriteString("\n### Prior Conversation\n_Only what was written comes along. The steps of the agent are only in the old thread._\n\n")
		if left != "" {
			fmt.Fprintf(&sb, "**Only in the old thread:** %s.\n\n", left)
		}
		sb.WriteString(conversation)
	}

	return strings.TrimSpace(sb.String())
}

// conversationExcerpt returns the newest messages that fit, oldest first, and
// whether it left out earlier ones or shortened one.
func conversationExcerpt(messages []protocol.Message) (excerpt string, earlier, shortened bool) {
	var entries []string
	room := maxHandoffConversationBytes
	for _, m := range slices.Backward(messages) {
		text := strings.TrimSpace(movedText(m))
		if text == "" {
			continue
		}
		who := fmt.Sprintf("**%s:**\n\n", m.Role)
		limit := min(maxHandoffConversationBytes/2, room-len(who)-2) - maxFence - 1
		if len(text) > limit {
			if limit < 1024 { // Too little to be of use.
				earlier = true
				break
			}
			text, shortened = shortenMiddle(text, limit), true
		}
		if fence := openFence(text); fence != "" && len(fence) <= maxFence { // The next message isn't part of it.
			text += "\n" + fence
		}
		entries = append(entries, who+text)
		room -= len(who) + len(text) + 2
	}
	slices.Reverse(entries)
	return strings.Join(entries, "\n\n"), earlier, shortened
}

// movedText is what a message says in the new thread. Attachments don't move.
func movedText(m protocol.Message) string {
	if len(m.Attachments) == 0 {
		return m.Text
	}
	names := make([]string, len(m.Attachments))
	for i, a := range m.Attachments {
		names[i] = a.Filename
	}
	note := "_(Attached, only in the old thread: " + strings.Join(names, ", ") + ")_"
	if m.Text == "" {
		return note
	}
	return m.Text + "\n\n" + note
}

// shortenMiddle keeps the start and the end of text. The note between them isn't
// part of a code block, though the cuts may be in one.
func shortenMiddle(text string, limit int) string {
	const cut = "\n\n_(The middle of this message is left out here. All of it is in the old thread.)_\n\n"
	half := (limit - len(cut) - 2*(maxFence+1)) / 2
	start, rest := text[:half], text[:len(text)-half]
	end := strings.ToValidUTF8(text[len(rest):], "")
	atStart, atEnd := openFence(start), openFence(rest)
	if max(len(atStart), len(atEnd)) > maxFence { // It can't be closed in the room there is.
		return "_(This message is left out here. All of it is in the old thread.)_"
	}
	if atStart != "" {
		start += "\n" + atStart
	}
	if atEnd != "" {
		end = atEnd + "\n" + end
	}
	return strings.ToValidUTF8(start, "") + cut + end
}

// maxFence is the longest fence that is closed, so that it takes little room.
const maxFence = 16

// openFence returns the fence of the Markdown code block that text ends in.
func openFence(text string) string {
	open := ""
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue // Code without a fence.
		}
		line = strings.TrimSpace(line)
		info := strings.TrimLeft(line, "`")
		if info == line {
			info = strings.TrimLeft(line, "~")
		}
		run := line[:len(line)-len(info)]
		switch {
		case len(run) < 3:
		case open == "" && !strings.Contains(info, "`"):
			open = run
		case open != "" && info == "" && strings.HasPrefix(run, open):
			open = ""
		}
	}
	return open
}

// leftBehind says what of the conversation is only in the old thread.
func leftBehind(messages []protocol.Message, earlier, shortened bool) string {
	var left []string
	if earlier {
		left = append(left, "earlier messages")
	}
	if shortened {
		left = append(left, "text of long messages")
	}
	if slices.ContainsFunc(messages, func(m protocol.Message) bool { return len(m.Attachments) > 0 }) {
		left = append(left, "attachments")
	}
	return strings.Join(left, ", ")
}
