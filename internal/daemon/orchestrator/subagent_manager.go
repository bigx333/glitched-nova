package orchestrator

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func formatSubagentRolePrompt(t protocol.Thread) string {
	path := ""
	placement := protocol.SubagentPlacement("")
	if t.Subagent != nil {
		path = strings.TrimSpace(t.Subagent.Path)
		placement = t.Subagent.Placement
	}
	identity := "a Subagent"
	if path != "" {
		identity = "**" + protocol.SubagentLabel(path) + "**"
	}

	var b strings.Builder
	b.WriteString("## Subagent Role\n")
	fmt.Fprintf(&b, "You are %s, a child agent started by your parent thread to complete one focused piece of a larger task.\n", identity)
	b.WriteString("Your first message is your parent's brief; later messages come from your parent or the user, both carrying authority for this work. Three rules have no override: never merge without explicit user approval, never expose or commit secrets, and never fabricate results.\n")
	switch placement {
	case protocol.SubagentPlacementShared:
		b.WriteString("- **Workspace (shared, read-only):** You share your parent's working tree (including uncommitted changes) in read-only mode. Do not create, edit, move, or delete files, change Git state, or install packages; use commands only to inspect and verify without mutating the tree.\n")
	case protocol.SubagentPlacementFresh:
		b.WriteString("- **Workspace (fresh worktree):** Work in your isolated fresh git worktree on your own branch. Leave edits uncommitted unless your brief explicitly asks you to commit — your parent reviews your diff with `subagent_diff` and handles publication/PRs. Never push, merge, or run destructive git commands (`git reset --hard`, `git checkout --`, `git clean`) unless explicitly asked.\n")
	}
	b.WriteString("- **Reporting:** Your parent receives your final reply automatically once you and any child subagents settle — not your tool calls or interim progress. End every turn with a concise report: outcome, verification run with observed evidence, changed files (if any), and blockers or questions. Do not call `message_agent` for routine completion reports.\n")
	b.WriteString("- **Questions, blockers & credentials:** Do not call `clarify_questions`, `reply_actions`, or `request_credentials` directly. If you need a decision, missing access, or credentials, state the exact question or needed secret names in your final reply so your parent can answer or ask the user.\n")
	if protocol.SubagentDepth(path) >= protocol.MaxSubagentDepth {
		fmt.Fprintf(&b, "- **Nesting:** You are at the maximum subagent nesting depth (%d). Do not spawn child subagents.", protocol.MaxSubagentDepth)
	} else {
		b.WriteString("- **Nesting:** You may delegate genuinely independent parallel sub-tasks to child subagents (`subagent_draft`/`subagent_start` or `subagent_create`) when useful; your own completion report waits automatically until your children settle.")
	}
	return b.String()
}

func (e *Engine) SubagentParent(ctx context.Context, id string) (protocol.Thread, error) {
	if parent, ok := ctx.Value(peerParentKey{}).(protocol.Thread); ok && parent.ID == id {
		return parent, nil
	}
	t, err := e.store.GetThread(ctx, id)
	if err != nil {
		return t, err
	}
	if t.Archived || t.CaptainID != "" || (t.Kind != protocol.ThreadKindThread && (t.Kind != protocol.ThreadKindSubagent || t.Subagent == nil || t.Subagent.Status == protocol.SubagentStatusDraft)) {
		return t, fmt.Errorf("%w: this thread cannot manage subagents", store.ErrInvalidInput)
	}
	return t, nil
}

// Always walk actual edges from the caller. Paths are local to each root,
// and a guessed thread ID must never authorize a sibling or unrelated tree.
func (e *Engine) ResolveSubagent(ctx context.Context, parentID, ref string) (protocol.Thread, error) {
	parent, err := e.SubagentParent(ctx, parentID)
	if err != nil {
		return protocol.Thread{}, err
	}
	path := ""
	if parent.Subagent != nil {
		path = parent.Subagent.Path
	}
	ref = strings.TrimSpace(ref)
	return e.store.FindSubagent(ctx, parentID, ref, protocol.ResolveSubagentPath(path, ref))
}

// draftIsRemote tells whether a draft of parent for hostID starts on another
// machine, which then checks the model against its own providers.
func draftIsRemote(hostID string, parent protocol.Thread) bool {
	return hostID != "" && hostID != "local" && hostID != parent.HostID
}

func (e *Engine) DraftSubagent(ctx context.Context, p protocol.SubagentDraftParams) (protocol.SubagentResult, error) {
	parent, err := e.SubagentParent(ctx, p.ParentThreadID)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	var t protocol.Thread
	op := protocol.HintInsert
	if p.Ref != "" {
		t, err = e.ResolveSubagent(ctx, parent.ID, p.Ref)
		if err != nil {
			return protocol.SubagentResult{}, err
		}
		unlock := e.threadLocks.Lock(t.ID)
		defer unlock()
		t, err = e.store.GetThread(ctx, t.ID)
		if err != nil {
			return protocol.SubagentResult{}, err
		}
		if t.Subagent == nil || t.Subagent.Status != protocol.SubagentStatusDraft {
			return protocol.SubagentResult{}, fmt.Errorf("%w: only drafts can be revised", store.ErrInvalidInput)
		}
		if p.HostID != "" && p.HostID != t.HostID || p.ProjectID != "" && p.ProjectID != t.ProjectID {
			return protocol.SubagentResult{}, fmt.Errorf("%w: cannot move a draft to another host or project", store.ErrInvalidInput)
		}
		t.Title = firstNonEmpty(p.Title, t.Title)
		providerID := firstNonEmpty(p.ProviderID, t.ProviderID)
		t.ModelID = firstNonEmpty(p.ModelID, inheritedModel(t, providerID))
		t.ProviderID = providerID
		if !draftIsRemote(t.HostID, parent) {
			if err := e.CheckThreadModel(ctx, t.ProviderID, t.ModelID); err != nil {
				return protocol.SubagentResult{}, err
			}
		}
		if p.Effort != "" {
			t.Effort = p.Effort
		}
		if p.PermissionMode != "" {
			t.PermissionMode = p.PermissionMode
		}
		t, err = e.store.ReviseSubagentDraft(ctx, t, firstNonEmpty(p.Prompt, t.Subagent.Prompt))
		op = protocol.HintUpdate
	} else {
		if strings.TrimSpace(p.Title) == "" && strings.TrimSpace(p.Prompt) == "" {
			return protocol.SubagentResult{}, fmt.Errorf("%w: title or prompt is required", store.ErrInvalidInput)
		}
		if p.PermissionMode == "" {
			p.PermissionMode = parent.PermissionMode
		}
		if p.Effort == "" {
			p.Effort = parent.Effort
		}
		remote := draftIsRemote(p.HostID, parent)
		if !remote && p.ProjectID != "" && p.ProjectID != parent.ProjectID {
			return protocol.SubagentResult{}, fmt.Errorf("%w: subagent must use its parent's project", store.ErrInvalidInput)
		}
		providerID := firstNonEmpty(p.ProviderID, parent.ProviderID)
		modelID := firstNonEmpty(p.ModelID, inheritedModel(parent, providerID))
		if !remote {
			if err := e.CheckThreadModel(ctx, providerID, modelID); err != nil {
				return protocol.SubagentResult{}, err
			}
		}
		create := protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent,
			ParentThreadID: parent.ID, HostID: firstNonEmpty(p.HostID, parent.HostID), ProjectID: parent.ProjectID,
			Title: firstNonEmpty(p.Title, GenerateLocalTitle(p.Prompt)), InitialPrompt: p.Prompt,
			ProviderID: providerID, ModelID: modelID,
			Effort: p.Effort, Speed: parent.Speed, PermissionMode: p.PermissionMode,
		}
		if remote {
			t, err = e.store.CreateOutboundDraft(ctx, create, p.ProjectID)
		} else {
			t, err = e.store.CreateSubagentDraft(ctx, create)
		}
	}
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	e.EmitHint(ctx, protocol.TableThreads, op, t.ID, protocol.HintScopes{ThreadID: t.ID, RootThreadID: t.ParentThreadID, ProjectID: t.ProjectID})
	return protocol.SubagentResult{Thread: t}, nil
}

func (e *Engine) StartSubagent(ctx context.Context, p protocol.SubagentStartParams) (protocol.SubagentResult, error) {
	child, err := e.ResolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	unlock := e.threadLocks.Lock(child.ID)
	defer unlock()
	child, err = e.store.GetThread(ctx, child.ID)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	if child.Archived || child.Subagent == nil || child.Subagent.Status != protocol.SubagentStatusDraft || e.threadBusy(child) {
		return protocol.SubagentResult{}, fmt.Errorf("%w: expected an unstarted draft", store.ErrInvalidInput)
	}
	d, err := e.store.GetSubagentState(ctx, child.ID)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	if strings.TrimSpace(d.Prompt) == "" {
		return protocol.SubagentResult{}, fmt.Errorf("%w: revise the draft with a prompt first", store.ErrInvalidInput)
	}
	parent, err := e.SubagentParent(ctx, d.ParentThreadID)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	d.Placement = p.Placement
	var cleanup func()
	switch p.Placement {
	case protocol.SubagentPlacementShared:
		if p.StackOn != "" || p.BaseBranch != "" {
			return protocol.SubagentResult{}, fmt.Errorf("%w: stackOn and baseBranch require fresh placement", store.ErrInvalidInput)
		}
		d.SharedWorkspaceThreadID = parent.ID
		if parent.Subagent != nil && parent.Subagent.Placement == protocol.SubagentPlacementShared {
			state, err := e.store.GetSubagentState(ctx, parent.ID)
			if err != nil {
				return protocol.SubagentResult{}, err
			}
			if state.SharedWorkspaceThreadID != "" {
				d.SharedWorkspaceThreadID = state.SharedWorkspaceThreadID
			}
		}
		child.WorktreePath = firstNonEmpty(strings.TrimSpace(p.SharedWorktreePath), e.resolveThreadCwd(ctx, parent))
		child.WorktreeMode = parent.WorktreeMode
		child.Branch = parent.Branch
		child.PermissionMode = protocol.PermissionPlan
	case protocol.SubagentPlacementFresh:
		cleanup, err = e.placeFreshSubagent(ctx, parent, &child, &d, p)
		if err != nil {
			return protocol.SubagentResult{}, err
		}
	default:
		return protocol.SubagentResult{}, fmt.Errorf("%w: placement must be shared or fresh", store.ErrInvalidInput)
	}
	provider, model, effort, speed, perm, _ := e.resolveThreadExecutionConfigLocked(ctx, child)
	res, err := e.startTurnLocked(ctx, "", child, protocol.MessageSendParams{ThreadID: child.ID, Text: d.Prompt, AttachmentIDs: p.InitialAttachments}, provider, model, effort, speed, perm, nil,
		store.SubagentStartProjections(child, d, e.nowFn())...)
	if err != nil {
		if cleanup != nil {
			cleanup()
		}
		return protocol.SubagentResult{}, err
	}
	child, err = e.store.GetThread(ctx, child.ID)
	e.hintSubagentAncestors(ctx, parent.ID)
	return protocol.SubagentResult{Thread: child, RunID: res.Run.ID, Started: true}, err
}

func (e *Engine) MessageSubagent(ctx context.Context, p protocol.SubagentMessageParams) (protocol.SubagentResult, error) {
	if strings.TrimSpace(p.Text) == "" {
		return protocol.SubagentResult{}, fmt.Errorf("%w: text is required", store.ErrInvalidInput)
	}
	child, err := e.ResolveSubagent(ctx, p.ParentThreadID, p.Ref)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	unlock := e.threadLocks.Lock(child.ID)
	defer unlock()
	child, err = e.store.GetThread(ctx, child.ID)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	if child.Archived || child.Subagent == nil || child.Subagent.Status == protocol.SubagentStatusDraft || child.ActiveRunID != "" || e.threadBusy(child) {
		return protocol.SubagentResult{}, fmt.Errorf("%w: cannot message a draft or working subagent", store.ErrInvalidInput)
	}
	e.preemptIdleCompaction(child.ID)
	e.ClearPromptSuggestion(child.ID)
	e.NotifyThreadChanged(child.ID)
	provider, model, effort, speed, perm, child := e.resolveThreadExecutionConfigLocked(ctx, child)
	res, err := e.startTurnLocked(ctx, "", child, protocol.MessageSendParams{ThreadID: child.ID, Text: p.Text}, provider, model, effort, speed, perm, nil)
	if err != nil {
		return protocol.SubagentResult{}, err
	}
	child, err = e.store.GetThread(ctx, child.ID)
	e.hintSubagentAncestors(ctx, child.ParentThreadID)
	return protocol.SubagentResult{Thread: child, RunID: res.Run.ID, Started: true}, err
}

func (e *Engine) ListSubagents(ctx context.Context, p protocol.SubagentListParams) (protocol.SubagentListResult, error) {
	result := protocol.SubagentListResult{ParentThreadID: p.ParentThreadID, Subagents: []protocol.Thread{}}
	if _, err := e.SubagentParent(ctx, p.ParentThreadID); err != nil {
		return result, err
	}
	var visit func(string) error
	visit = func(id string) error {
		children, err := e.store.ListThreadChildren(ctx, id)
		if err != nil {
			return err
		}
		for _, child := range children {
			if child.Archived || child.Subagent == nil || child.ParentThreadID != id {
				continue
			}
			result.Subagents = append(result.Subagents, child)
			if p.Tree && child.Subagent.SubagentCount > 0 {
				if err := visit(child.ID); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := visit(p.ParentThreadID)
	return result, err
}

// ResolveSubagentStopTargets validates and deduplicates local stop targets.
func (e *Engine) ResolveSubagentStopTargets(ctx context.Context, p protocol.SubagentStopParams) ([]protocol.Thread, error) {
	refs := append([]string(nil), p.Refs...)
	if p.Ref != "" {
		refs = append(refs, p.Ref)
	}
	if p.All == (len(refs) > 0) {
		return nil, fmt.Errorf("%w: provide refs or all=true", store.ErrInvalidInput)
	}
	if p.All {
		tree, err := e.ListSubagents(ctx, protocol.SubagentListParams{ParentThreadID: p.ParentThreadID, Tree: true})
		if err != nil {
			return nil, err
		}
		return tree.Subagents, nil
	}
	// Validate the whole selection before stopping any runs.
	var targets []protocol.Thread
	seen := map[string]bool{}
	for _, ref := range refs {
		t, err := e.ResolveSubagent(ctx, p.ParentThreadID, ref)
		if err != nil {
			return nil, err
		}
		if !seen[t.ID] {
			targets = append(targets, t)
			seen[t.ID] = true
		}
	}
	return targets, nil
}

func (e *Engine) StopSubagents(ctx context.Context, p protocol.SubagentStopParams) (protocol.SubagentStopResult, error) {
	out := protocol.SubagentStopResult{Stopped: []string{}}
	targets, err := e.ResolveSubagentStopTargets(ctx, p)
	if err != nil {
		return out, err
	}
	for _, t := range targets {
		if t.Subagent.Status != protocol.SubagentStatusWorking {
			continue
		}
		if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: t.ID, Teardown: p.Teardown}); err != nil {
			return out, err
		}
		out.Stopped = append(out.Stopped, t.ID)
	}
	out.Count = len(out.Stopped)
	return out, nil
}

func (e *Engine) hintSubagentAncestors(ctx context.Context, id string) {
	for depth := 0; id != "" && depth < protocol.MaxSubagentDepth; depth++ {
		parent, err := e.store.GetThread(ctx, id)
		if err != nil || parent.Subagent == nil {
			return
		}
		e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, parent.ID, protocol.HintScopes{ThreadID: parent.ID, ProjectID: parent.ProjectID})
		id = parent.ParentThreadID
	}
}

// The terminal projection is durable before this hook. A stopped child may
// unblock an older deferred result, but never produces a result of its own.
func (e *Engine) subagentRunEnded(id, runID string, status protocol.RunStatus, _ string) {
	if e.closed.Load() {
		return
	}
	ctx := context.Background()
	stopped := status == protocol.RunStatusAborted || status == protocol.RunStatusInterrupted
	if !stopped {
		e.scheduleSubagentWake(ctx, id)
	}
	t, err := e.store.GetThread(ctx, id)
	if err != nil || t.Subagent == nil || t.Archived {
		return
	}
	e.hintSubagentAncestors(ctx, t.ParentThreadID)
	if stopped {
		e.ReleaseSubagentAncestors(ctx, t.ParentThreadID, runID)
	} else if t.Subagent.ReportAt != nil {
		e.scheduleSubagentWake(ctx, t.ParentThreadID)
	}
}

func (e *Engine) ReleaseSubagentAncestors(ctx context.Context, id, runID string) {
	for depth := 0; id != "" && depth < protocol.MaxSubagentDepth; depth++ {
		state, err := e.store.GetSubagentState(ctx, id)
		if err != nil {
			return
		}
		if state.DeferredReportAt != nil {
			if err := e.store.ReleaseSubagentReport(ctx, id, runID); err != nil {
				log.Printf("release subagent report: %v", err)
				return
			}
			e.scheduleSubagentWake(ctx, state.ParentThreadID)
		}
		id = state.ParentThreadID
	}
}

// Reuse the reactor's coalescing window and shutdown barrier. The timer
// carries only an address. SQLite owns the batch until delivery commits.
func (e *Engine) scheduleSubagentWake(ctx context.Context, parent string) {
	reports, err := e.store.PendingSubagentReports(ctx, parent)
	if err != nil || len(reports) == 0 || e.closed.Load() {
		return
	}
	target, err := e.store.GetThread(ctx, parent)
	if err != nil || target.ActiveRunID != "" || target.Status == protocol.ThreadStatusWorking {
		return
	}
	r := e.CaptainReactor()
	if r == nil {
		r = e.EnableCaptainReactor()
	}
	key := "subagent:" + parent
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active || r.stopped || r.pending[key] != nil || e.closed.Load() {
		return
	}
	batch := &captainPendingBatch{captainID: parent, durable: true}
	r.pending[key] = batch
	batch.timer = time.AfterFunc(r.coalesceWindow, func() { r.flushCaptain(key, batch) })
}

func (e *Engine) cancelSubagentWake(id string) {
	if r := e.CaptainReactor(); r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		key := "subagent:" + id
		if batch := r.pending[key]; batch != nil {
			batch.timer.Stop()
			delete(r.pending, key)
		}
	}
}

func (e *Engine) deliverSubagentReports(ctx context.Context, parent string) {
	_, err := e.DeliverAgentNotification(ctx, AgentNotificationParams{TargetThreadID: parent, subagentWake: true})
	if err != nil {
		log.Printf("deliver subagent reports to %s: %v", parent, err)
	}
}

// A paired daemon receives a parent identity but no executable local parent.
// Only the full-scope peer endpoint constructs this context after validating
// the imported edge. It cannot authorize a local thread as a peer parent.
type peerParentKey struct{}

func (e *Engine) PeerParentContext(ctx context.Context, parent protocol.Thread) context.Context {
	return context.WithValue(ctx, peerParentKey{}, parent)
}

func (e *Engine) PeerSubagentChanged(ctx context.Context, t protocol.Thread, previousRun string, deactivated bool) {
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, t.ID, protocol.HintScopes{ThreadID: t.ID, ProjectID: t.ProjectID, HostID: t.HostID})
	e.hintSubagentAncestors(ctx, t.ParentThreadID)
	if t.Subagent.ReportAt != nil {
		e.scheduleSubagentWake(ctx, t.ParentThreadID)
	} else if deactivated || t.Subagent.Status == protocol.SubagentStatusIdle {
		e.ReleaseSubagentAncestors(ctx, t.ParentThreadID, previousRun)
	}
}
