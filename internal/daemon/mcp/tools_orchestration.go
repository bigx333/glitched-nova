package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	defaultClarifyTimeout = 300
	maxClarifyTimeout     = 600
	clarifyPollInterval   = 100 * time.Millisecond
)

// registerOrchestrationTools registers the extended Nova orchestration,
// clarify-takeover, captain/subagent, thread, PR, automation, wait, and
// memory-supersede MCP tools.
func (s *Server) registerOrchestrationTools() {
	// --- Interactive Clarification & Agent Messaging ---
	clarifyOptionSchema := objSchema(map[string]any{
		"id":          strSchema("Optional stable option ID."),
		"label":       strSchema("Display label for the option."),
		"description": strSchema("Optional one-line explanation of this option."),
		"recommended": boolSchema("Mark true for the recommended option."),
	}, "label")

	s.registerTool(
		"clarify_questions",
		"Post a persistent Devin-style 'Needs you' decision card for the user. Defaults to non-blocking (blocking: false): returns immediately so you can end your turn and auto-wake when the user confirms. Set blocking: true only to poll synchronously mid-turn.",
		objSchema(map[string]any{
			"title":       strSchema("Short card title stating what you need from the user (e.g. 'Approve migration plan'). Defaults to 'Clarification needed'."),
			"description": strSchema("Optional brief context and your recommendation explaining why clarification is needed."),
			"options": map[string]any{
				"type":        "array",
				"description": "Single-ask shorthand: selectable answer options for a single decision card (alternative to 'questions').",
				"items":       clarifyOptionSchema,
			},
			"allow_other":  boolSchema("Single-ask shorthand: allow custom free-text 'Other' answer (defaults to true)."),
			"allowOther":   boolSchema("Alias for allow_other."),
			"multi_select": boolSchema("Single-ask shorthand: allow selecting multiple options when true."),
			"multiSelect":  boolSchema("Alias for multi_select."),
			"blocking":     boolSchema("When false (default), posts a persistent Needs you card and returns immediately so you can end your turn; user confirmation auto-wakes this thread. Set true to block and poll synchronously mid-turn."),
			"wait":         boolSchema("Alias for blocking."),
			"questions": map[string]any{
				"type":        "array",
				"description": "Ordered list of clarification questions to present to the user (optional when top-level 'options' is provided).",
				"items": objSchema(map[string]any{
					"id":           strSchema("Optional stable question ID. Auto-generated if omitted."),
					"question":     strSchema("The question prompt shown to the user."),
					"prompt":       strSchema("Alias for question."),
					"multi_select": boolSchema("Allow selecting multiple options when true."),
					"multiSelect":  boolSchema("Alias for multi_select."),
					"allow_other":  boolSchema("Allow custom free-text answer (defaults to true)."),
					"allowOther":   boolSchema("Alias for allow_other."),
					"options": map[string]any{
						"type":        "array",
						"description": "Selectable answer options.",
						"items":       clarifyOptionSchema,
					},
				}),
			},
			"timeout_seconds": intRangeSchema("Maximum seconds to wait for user response when blocking is true (default 300, max 600).", 1, maxClarifyTimeout),
			"timeoutSeconds":  intRangeSchema("Alias for timeout_seconds.", 1, maxClarifyTimeout),
		}),
		s.handleClarifyQuestions,
	)

	s.registerTool(
		"message_agent",
		"Send a message to another agent thread, or omit 'to' to report status upward to this thread's parent/Captain. For a thread that may do more than this one, the user is asked first.",
		objSchema(map[string]any{
			"to":       strSchema("Target thread ID or code. Omit to report upward to this thread's parent or Captain."),
			"message":  strSchema("Message or status report text to deliver."),
			"text":     strSchema("Alias for message."),
			"state":    enumSchema("string", "Reporter state for upward/peer status updates. Defaults to 'working'.", "working", "final", "needs_you"),
			"delivery": enumSchema("string", "Delivery mode if target thread is busy. Defaults to 'auto': your Captain or the thread that started you gets a question (needs_you) within its turn, and other reports once that ends; any other thread gets the message within its turn.", "auto", "queue", "steer", "interrupt"),
			"settles":  strArraySchema("The reportId of each of your earlier needs_you reports to the same thread that was answered elsewhere or no longer matters. One that is still unread is then dropped, so say in the message what the question was and how it was settled."),
		}),
		s.handleMessageAgent,
	)

	// --- Captain Management ---
	s.registerTool(
		"captain_create",
		"Create a new persistent Captain thread attached to a project to coordinate a Crew of worker threads. New Captains only run in a cloud or Docker sandbox that Nova manages: pass host_id, or a project_id of a project on one. It has the same access as you, or approval on when the Nova hub has no record of what you may do.",
		objSchema(map[string]any{
			"name":         strSchema("Captain display name / title."),
			"title":        strSchema("Alias for name."),
			"alias":        strSchema("Short handle/alias for the Captain."),
			"description":  strSchema("Short description of the Captain's ownership area."),
			"avatar_emoji": strSchema("Optional avatar emoji."),
			"avatarEmoji":  strSchema("Alias for avatar_emoji."),
			"color":        strSchema("Optional accent color hex."),
			"system_note":  strSchema("Optional Captain system note / persona instructions."),
			"systemNote":   strSchema("Alias for system_note."),
			"host_id":      strSchema("Host ID or name of the sandbox to run on. Defaults to where the project is, which must then be a sandbox."),
			"hostId":       strSchema("Alias for host_id."),
			"project_id":   strSchema("ID of a project on that sandbox (required when not running inside a project). Defaults to the current project."),
			"projectId":    strSchema("Alias for project_id."),
			"provider_id":  strSchema("Optional provider ID (e.g. 'claude', 'codex')."),
			"providerId":   strSchema("Alias for provider_id."),
			"model_id":     strSchema("Optional model ID."),
			"modelId":      strSchema("Alias for model_id."),
		}),
		s.handleCaptainCreate,
	)

	s.registerTool(
		"captain_list",
		"List all Captains in Nova, optionally filtered by a search query.",
		objSchema(map[string]any{
			"search": strSchema("Optional substring filter over Captain name, alias, description, or code."),
			"query":  strSchema("Alias for search."),
		}),
		s.handleCaptainList,
	)

	s.registerTool(
		"captain_status",
		"Inspect fleet health, crew counts by status (`background`: the agent waits for its own background work and goes on by itself), crew roster (with clickable `link` URLs for Markdown `[Title](nova://thread/<thread_id>)` references), and token usage for a Captain (defaults to 'this').",
		objSchema(map[string]any{
			"captain": strSchema("Captain thread ID, code, alias, name, or 'this'. Defaults to 'this'."),
		}),
		s.handleCaptainStatus,
	)

	s.registerTool(
		"crew_remove",
		"Detach one or more crew threads from the current Captain's crew.",
		objSchema(map[string]any{
			"thread_id":  strSchema("Single crew thread ID to detach."),
			"threadId":   strSchema("Alias for thread_id."),
			"thread_ids": strArraySchema("List of crew thread IDs to detach."),
			"threadIds":  strArraySchema("Alias for thread_ids."),
			"reason":     strSchema("Optional reason recorded in the tool response."),
		}),
		s.handleCrewRemove,
	)

	// --- Subagent Lifecycle ---
	target := func(fields map[string]any) map[string]any {
		fields["ref"] = strSchema("Subagent ordinal, full path, label or thread ID (1, 1.2, Subagent 1.2).")
		fields["subagent"] = strSchema("Alias for ref.")
		fields["thread_id"] = strSchema("Alias for ref.")
		fields["threadId"] = strSchema("Alias for ref.")
		return fields
	}
	placement := func(fields map[string]any) map[string]any {
		fields["placement"] = enumSchema("string", "Shared is read-only. Fresh creates an isolated git branch and worktree. No effect on a Captain's crew.", "shared", "fresh")
		fields["stack_on"] = strSchema("Fresh sibling ref with a pushed branch. No effect on a Captain's crew.")
		fields["stackOn"] = strSchema("Alias for stack_on.")
		fields["base_branch"] = strSchema("Base branch for a fresh worktree.")
		fields["baseBranch"] = strSchema("Alias for base_branch.")
		return fields
	}
	draftFields := func() map[string]any {
		return map[string]any{
			"title":           strSchema("Title for the subagent thread."),
			"prompt":          strSchema("Task brief. Only subagent_create starts it immediately."),
			"initialPrompt":   strSchema("Alias for prompt."),
			"project_id":      strSchema("Project ID. Defaults to the current thread's project."),
			"projectId":       strSchema("Alias for project_id."),
			"host_id":         strSchema("Optional target host ID or unique host name (e.g. 'local', a paired machine, or a managed sandbox host)."),
			"hostId":          strSchema("Alias for host_id."),
			"provider_id":     strSchema("Optional provider ID override."),
			"providerId":      strSchema("Alias for provider_id."),
			"model_id":        strSchema("Optional model ID override."),
			"modelId":         strSchema("Alias for model_id."),
			"effort":          strSchema("Optional reasoning effort override."),
			"permission_mode": enumSchema("string", "Optional permission mode override.", "supervised", "auto_edit", "full_access", "plan"),
			"permissionMode":  enumSchema("string", "Alias for permission_mode.", "supervised", "auto_edit", "full_access", "plan"),
			"worktree":        enumSchema("string", "Folder to work in. 'worktree' is a new Git worktree with a branch of its own; without a Captain it only counts if placement is left out. 'checkout' and 'scratch' are only for a Captain's crew, as in crew_spawn.", "worktree", "checkout", "scratch"),
			"worktreeMode":    enumSchema("string", "Alias for worktree.", "worktree", "checkout", "scratch"),
			"base_branch":     strSchema("Base git branch when worktree is 'worktree'."),
			"baseBranch":      strSchema("Alias for base_branch."),
		}
	}
	s.registerTool("subagent_list", "List direct child subagents (or the full descendant tree with tree=true) with positional path (1, 1.2), status, placement, branch, and PR.", objSchema(map[string]any{"tree": boolSchema("Include all descendants. No effect on a Captain's crew.")}), s.handleSubagentList)
	create := placement(draftFields())
	create["attachments"] = strArraySchema("Only for a Captain's crew: files to attach to the prompt, as in crew_spawn.")
	create["share_with"] = strSchema("Only for a Captain's crew: ID of a crew thread to run beside, as in crew_spawn.")
	create["shareWith"] = strSchema("Alias for share_with.")
	stop := target(map[string]any{
		"refs": strArraySchema("Subagent refs or IDs."), "thread_ids": strArraySchema("Alias for refs."), "threadIds": strArraySchema("Alias for refs."), "all": boolSchema("Stop all working descendants."), "teardown": boolSchema("Close the provider process."),
	})
	delete(stop, "subagent") // It has never taken this one.
	draft := target(draftFields())
	for _, name := range []string{"worktree", "worktreeMode", "base_branch", "baseBranch"} {
		delete(draft, name) // Those are up to subagent_start.
	}
	s.registerTool("subagent_draft", "Draft a child subagent brief (does not run until subagent_start) or revise an unstarted draft by ref. Pass a self-contained prompt; subagents do not see the parent conversation.", objSchema(draft), s.subagentHandler("draft"))
	s.registerTool("subagent_start", "Start a drafted subagent asynchronously in a shared (read-only) or fresh (isolated git worktree/branch) workspace. Completion reports arrive automatically.", objSchema(target(placement(map[string]any{})), "placement"), s.subagentHandler("start"))
	s.registerTool("subagent_create", "Draft a child subagent and start it immediately when prompt is provided (one-call shortcut for subagent_draft + subagent_start). Without a Captain, placement defaults to 'shared' (read-only); pass placement='fresh' for code edits. For a Captain and its crew this works like crew_spawn: placement has no effect, and worktree chooses the folder.", objSchema(create), s.handleSubagentCreate)
	s.registerTool("subagent_message", "Send follow-up feedback, answers, or next steps to a started subagent at rest (cannot message a draft or working subagent; wait for its report or stop it first).", objSchema(target(map[string]any{"text": strSchema("Follow-up task."), "message": strSchema("Alias for text.")})), s.subagentHandler("message"))
	s.registerTool("subagent_read", "Read a descendant subagent's live status, placement, branch/PR metadata, and latest messages.", objSchema(target(map[string]any{"limit": intRangeSchema("Number of latest messages, default 6.", 1, 20)})), s.subagentHandler("read"))
	s.registerTool("subagent_stop", "Stop selected working subagents by ref/ID, or all working descendants with all=true. Stopped runs settle as idle and never emit completion reports.", objSchema(stop), s.handleSubagentStop)
	s.registerTool("subagent_diff", "Inspect a fresh subagent's diff against its base branch, including uncommitted edits. Lockfiles are summarized unless path is specified.", objSchema(target(map[string]any{"path": strSchema("Optional relative file path.")})), s.subagentHandler("diff"))
	s.registerTool("subagent_open_pr", "Requires full daemon authorization (ScopeFull; denied for standard agent-scoped MCP sessions). Commits uncommitted edits on a reviewed fresh subagent branch, verifies origin, pushes, and opens or updates its PR.", objSchema(target(map[string]any{"title": strSchema("PR title."), "body": strSchema("PR description."), "draft": boolSchema("Open as draft."), "commit_message": strSchema("Commit message for uncommitted edits.")})), s.subagentHandler("openPR"))

	// --- Thread Management ---
	s.registerTool(
		"thread_list",
		"List Nova threads with optional host, project, captain, kind, status, or search filters. Each thread includes a clickable `link` (`nova://thread/<thread_id>`) for Markdown `[Title](nova://thread/<thread_id>)` references.",
		objSchema(map[string]any{
			"host_id":           strSchema("Optional host ID filter (e.g. 'local', a machine host ID, or a sandbox host ID)."),
			"hostId":            strSchema("Alias for host_id."),
			"project_id":        strSchema("Project ID filter."),
			"projectId":         strSchema("Alias for project_id."),
			"captain_id":        strSchema("Captain thread ID filter."),
			"captainId":         strSchema("Alias for captain_id."),
			"kind":              enumSchema("string", "Thread kind filter.", "thread", "captain", "side_thread", "subagent", "automation"),
			"status":            enumSchema("string", "Thread status filter. A thread in 'background' has ended its turn until work it started in the background is over.", "idle", "working", "background", "waiting", "error"),
			"query":             strSchema("Search query over title/code."),
			"search":            strSchema("Alias for query."),
			"include_archived":  boolSchema("Include archived threads when true."),
			"includeArchived":   boolSchema("Alias for include_archived."),
			"include_subagents": boolSchema("Include subagent threads when true."),
			"includeSubagents":  boolSchema("Alias for include_subagents."),
			"limit":             intRangeSchema("Maximum number of threads to return (1..200).", 1, 200),
			"offset":            intMinSchema("Pagination offset.", 0),
		}),
		s.handleThreadList,
	)

	s.registerTool(
		"thread_get",
		"Read metadata (and optionally recent messages) for a thread. Defaults to the current thread ('this').",
		objSchema(map[string]any{
			"thread_id":        strSchema("Thread ID or 'this'. Defaults to the current thread."),
			"threadId":         strSchema("Alias for thread_id."),
			"include_messages": boolSchema("Also include recent timeline messages when true."),
			"includeMessages":  boolSchema("Alias for include_messages."),
			"message_limit":    intRangeSchema("Maximum messages to include when include_messages is true (default 20, max 200).", 1, 200),
			"messageLimit":     intRangeSchema("Alias for message_limit.", 1, 200),
		}),
		s.handleThreadGet,
	)

	s.registerTool(
		"thread_rename",
		"Rename a thread (defaults to the current thread 'this') and mark its title as custom.",
		objSchema(map[string]any{
			"thread_id": strSchema("Thread ID or 'this'. Defaults to the current thread."),
			"threadId":  strSchema("Alias for thread_id."),
			"title":     strSchema("New thread title."),
		}, "title"),
		s.handleThreadRename,
	)

	s.registerTool(
		"thread_archive",
		"Archive (or unarchive) a thread. Defaults to archiving the current thread ('this').",
		objSchema(map[string]any{
			"thread_id": strSchema("Thread ID or 'this'. Defaults to the current thread."),
			"threadId":  strSchema("Alias for thread_id."),
			"archived":  boolSchema("Set true to archive (default) or false to unarchive."),
		}),
		s.handleThreadArchive,
	)

	// --- Async Wait ---
	s.registerTool(
		"wait",
		"Wait for specified thread(s) to settle or need attention (return_when: 'any' | 'all'), or sleep for duration_seconds.",
		objSchema(map[string]any{
			"thread_ids":       strArraySchema("Thread IDs to wait on. Omit with duration_seconds for a timed wait."),
			"threadIds":        strArraySchema("Alias for thread_ids."),
			"duration_seconds": intRangeSchema("Maximum seconds to wait (default 120 when waiting on threads, max 600).", 1, maxCrewWaitTimeout),
			"durationSeconds":  intRangeSchema("Alias for duration_seconds.", 1, maxCrewWaitTimeout),
			"return_when":      enumSchema("string", "Resume when 'any' watched thread settles (default) or only when 'all' settle.", "any", "all"),
			"returnWhen":       enumSchema("string", "Alias for return_when.", "any", "all"),
			"description":      strSchema("Optional short present-continuous summary of what is being waited on."),
		}),
		s.handleWait,
	)

	// --- Pull Requests ---
	s.registerTool(
		"pr_list",
		"List GitHub pull requests for the current project or repository.",
		objSchema(map[string]any{
			"project_id": strSchema("Project ID filter. Defaults to the current project."),
			"projectId":  strSchema("Alias for project_id."),
			"repo_path":  strSchema("Optional local git repository path."),
			"repoPath":   strSchema("Alias for repo_path."),
			"state":      enumSchema("string", "Optional PR state filter.", "open", "draft", "merged", "closed"),
			"author":     strSchema("Optional PR author login filter."),
			"refresh":    boolSchema("Force live refresh via gh CLI when true."),
		}),
		s.handlePRList,
	)

	s.registerTool(
		"pr_overview",
		"Read pull request overview, metadata, review decision, and diff stats by PR number.",
		objSchema(map[string]any{
			"number":         intMinSchema("Pull request number.", 1),
			"repo_path":      strSchema("Optional local git repository path. Resolved from current thread/project if omitted."),
			"repoPath":       strSchema("Alias for repo_path."),
			"repo_full_name": strSchema("Optional 'owner/repo' identifier."),
			"repoFullName":   strSchema("Alias for repo_full_name."),
			"refresh":        boolSchema("Force live refresh when true."),
		}, "number"),
		s.handlePROverview,
	)

	s.registerTool(
		"pr_checks",
		"List CI checks for a pull request along with an aggregate verdict (green, failed, running, none, no_pass).",
		objSchema(map[string]any{
			"number":         intMinSchema("Pull request number.", 1),
			"repo_path":      strSchema("Optional local git repository path."),
			"repoPath":       strSchema("Alias for repo_path."),
			"repo_full_name": strSchema("Optional 'owner/repo' identifier."),
			"repoFullName":   strSchema("Alias for repo_full_name."),
			"refresh":        boolSchema("Force live refresh when true."),
		}, "number"),
		s.handlePRChecks,
	)

	s.registerTool(
		"pr_comments",
		"List issue and inline review comments on a pull request.",
		objSchema(map[string]any{
			"number":         intMinSchema("Pull request number.", 1),
			"repo_path":      strSchema("Optional local git repository path."),
			"repoPath":       strSchema("Alias for repo_path."),
			"repo_full_name": strSchema("Optional 'owner/repo' identifier."),
			"repoFullName":   strSchema("Alias for repo_full_name."),
			"refresh":        boolSchema("Force live refresh when true."),
		}, "number"),
		s.handlePRComments,
	)

	s.registerTool(
		"pr_comment",
		"Post a top-level or inline review comment on a pull request.",
		objSchema(map[string]any{
			"number":    intMinSchema("Pull request number.", 1),
			"body":      strSchema("Markdown comment text."),
			"repo_path": strSchema("Optional local git repository path. Resolved from current thread/project if omitted."),
			"repoPath":  strSchema("Alias for repo_path."),
			"path":      strSchema("Optional file path for an inline review comment."),
			"line":      intMinSchema("Optional line number for an inline review comment.", 1),
			"side":      enumSchema("string", "Optional diff side for an inline comment.", "LEFT", "RIGHT"),
		}, "number", "body"),
		s.handlePRComment,
	)

	// --- Automations ---
	s.registerTool(
		"automation_list",
		"List configured Nova automations for the current project or globally.",
		objSchema(map[string]any{
			"project_id": strSchema("Project ID filter. Defaults to the current project."),
			"projectId":  strSchema("Alias for project_id."),
		}),
		s.handleAutomationList,
	)

	s.registerTool(
		"automation_create",
		"Propose/create a scheduled or manual Nova automation. Defaults to enabled=false so a human can review and enable it.",
		objSchema(map[string]any{
			"name":        strSchema("Automation display name."),
			"prompt":      strSchema("Task prompt executed when the automation runs."),
			"description": strSchema("Short description of the automation's purpose."),
			"project_id":  strSchema("Project ID. Defaults to the current project."),
			"projectId":   strSchema("Alias for project_id."),
			"cron_expr":   strSchema("Optional 5-field cron schedule (e.g. '0 9 * * 1')."),
			"cronExpr":    strSchema("Alias for cron_expr."),
			"timezone":    strSchema("Optional IANA timezone (e.g. 'UTC', 'America/Los_Angeles')."),
			"enabled":     boolSchema("Whether the automation starts enabled. Defaults to false for human approval."),
			"provider_id": strSchema("Optional provider ID override."),
			"providerId":  strSchema("Alias for provider_id."),
			"model_id":    strSchema("Optional model ID override."),
			"modelId":     strSchema("Alias for model_id."),
			"effort":      strSchema("Optional reasoning effort override."),
			"permission_mode": enumSchema("string", "Optional permission mode for each run's thread, at most your own. Omit for the default access setting, or your own if that allows less.",
				string(protocol.PermissionSupervised), string(protocol.PermissionAutoEdit), string(protocol.PermissionFullAccess), string(protocol.PermissionPlan)),
			"permissionMode": strSchema("Alias for permission_mode."),
		}, "name", "prompt"),
		s.handleAutomationCreate,
	)

	s.registerTool(
		"automation_update",
		"Edit an existing Nova automation by ID. Only the fields you pass change; omitted fields keep their current values. Set enabled=false to pause it.",
		objSchema(map[string]any{
			"id":          strSchema("Automation ID to update."),
			"name":        strSchema("New display name."),
			"description": strSchema("New short description."),
			"prompt":      strSchema("New task prompt executed when the automation runs."),
			"cron_expr":   strSchema("New 5-field cron schedule (e.g. '0 9 * * 1'). Empty string clears the schedule (manual only)."),
			"cronExpr":    strSchema("Alias for cron_expr."),
			"timezone":    strSchema("New IANA timezone (e.g. 'UTC', 'America/Los_Angeles')."),
			"enabled":     boolSchema("Enable or pause the automation."),
			"provider_id": strSchema("New provider ID override."),
			"providerId":  strSchema("Alias for provider_id."),
			"model_id":    strSchema("New model ID override."),
			"modelId":     strSchema("Alias for model_id."),
			"effort":      strSchema("New reasoning effort override."),
			"permission_mode": enumSchema("string", "New permission mode for each run's thread, at most your own. Empty string reverts to the default access setting, or your own if that allows less.",
				"", string(protocol.PermissionSupervised), string(protocol.PermissionAutoEdit), string(protocol.PermissionFullAccess), string(protocol.PermissionPlan)),
			"permissionMode": strSchema("Alias for permission_mode."),
		}, "id"),
		s.handleAutomationUpdate,
	)

	s.registerTool(
		"automation_trigger",
		"Manually trigger an existing Nova automation by ID.",
		objSchema(map[string]any{
			"id": strSchema("Automation ID to trigger."),
		}, "id"),
		s.handleAutomationTrigger,
	)

	// --- Memory Supersede ---
	s.registerTool(
		"memory_supersede",
		"Mark an existing memory topic as superseded by a permanent rules/docs file and optionally retire (soft-forget) it.",
		objSchema(map[string]any{
			"id":            strSchema("Memory topic ID to supersede."),
			"superseded_by": strSchema("Repository rules/instructions file path that now owns this rule (e.g. 'AGENTS.md' or '.nova/rules/auth.md')."),
			"supersededBy":  strSchema("Alias for superseded_by."),
			"rules_file":    strSchema("Alias for superseded_by."),
			"retire":        boolSchema("Soft-forget the superseded memory topic so it no longer loads into context (defaults to true)."),
		}, "id"),
		s.handleMemorySupersede,
	)
}

// --- Clarify Questions ---

type clarifyQuestionInput struct {
	ID          string            `json:"id"`
	Question    string            `json:"question"`
	Prompt      string            `json:"prompt"`
	MultiSelect *bool             `json:"multi_select"`
	MultiCamel  *bool             `json:"multiSelect"`
	AllowOther  *bool             `json:"allow_other"`
	AllowCamel  *bool             `json:"allowOther"`
	Options     []json.RawMessage `json:"options"`
}

type clarifyAsyncResponse struct {
	Status    string `json:"status"`
	RequestID string `json:"requestId"`
	Title     string `json:"title"`
	Message   string `json:"message"`
}

type clarifyResponse struct {
	RequestID  string                             `json:"requestId"`
	Status     protocol.RuntimeRequestStatus      `json:"status"`
	TimedOut   bool                               `json:"timedOut,omitempty"`
	Decision   string                             `json:"decision,omitempty"`
	Answers    map[string][]string                `json:"answers,omitempty"`
	Note       string                             `json:"note,omitempty"`
	Resolution *protocol.RuntimeRequestResolution `json:"resolution,omitempty"`
	Message    string                             `json:"message,omitempty"`
}

const answerComesAsMessage = "The user has answered. The answer reaches you as a message, so it isn't repeated here."

// stopAwaiting notes that no tool call waits for the card's answer any more, so
// that it comes as a message. If this fails, the daemon finds out by itself.
func (s *Server) stopAwaiting(requestID string) {
	// The call's own context may be over.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.client.RequestCollect(ctx, protocol.RequestCollectParams{ID: requestID, Release: true})
}

func parseClarifyOptions(qIndex int, rawOpts []json.RawMessage) ([]protocol.ClarifyOption, error) {
	out := make([]protocol.ClarifyOption, 0, len(rawOpts))
	for j, raw := range rawOpts {
		var label string
		if err := json.Unmarshal(raw, &label); err == nil {
			label = strings.TrimSpace(label)
			if label == "" {
				return nil, errInvalidArgs("questions[%d].options[%d] cannot be empty", qIndex, j)
			}
			out = append(out, protocol.ClarifyOption{
				ID:    fmt.Sprintf("opt-%d", j+1),
				Label: label,
			})
			continue
		}
		var obj struct {
			ID          string `json:"id"`
			Label       string `json:"label"`
			Description string `json:"description"`
			Recommended bool   `json:"recommended"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, errInvalidArgs("questions[%d].options[%d] must be a string or option object", qIndex, j)
		}
		obj.Label = strings.TrimSpace(obj.Label)
		if obj.Label == "" {
			return nil, errInvalidArgs("questions[%d].options[%d].label is required", qIndex, j)
		}
		id := strings.TrimSpace(obj.ID)
		if id == "" {
			id = fmt.Sprintf("opt-%d", j+1)
		}
		out = append(out, protocol.ClarifyOption{
			ID:          id,
			Label:       obj.Label,
			Description: strings.TrimSpace(obj.Description),
			Recommended: obj.Recommended,
		})
	}
	return out, nil
}

func (s *Server) handleClarifyQuestions(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Title        string                 `json:"title"`
		Description  string                 `json:"description"`
		Questions    []clarifyQuestionInput `json:"questions"`
		Options      []json.RawMessage      `json:"options"`
		AllowOther   *bool                  `json:"allow_other"`
		AllowCamel   *bool                  `json:"allowOther"`
		MultiSelect  *bool                  `json:"multi_select"`
		MultiCamel   *bool                  `json:"multiSelect"`
		Blocking     *bool                  `json:"blocking"`
		Wait         *bool                  `json:"wait"`
		TimeoutSnake *int                   `json:"timeout_seconds"`
		TimeoutCamel *int                   `json:"timeoutSeconds"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(args.Questions) == 0 && len(args.Options) == 0 {
		return nil, errInvalidArgs("questions or options must contain at least one item")
	}

	blocking := false
	if args.Blocking != nil {
		blocking = *args.Blocking
	} else if args.Wait != nil {
		blocking = *args.Wait
	}

	timeoutSec := defaultClarifyTimeout
	if args.TimeoutSnake != nil {
		timeoutSec = *args.TimeoutSnake
	} else if args.TimeoutCamel != nil {
		timeoutSec = *args.TimeoutCamel
	}
	if timeoutSec < 1 || timeoutSec > maxClarifyTimeout {
		return nil, errInvalidArgs("timeout_seconds must be between 1 and %d", maxClarifyTimeout)
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		title = "Clarification needed"
	}
	description := strings.TrimSpace(args.Description)

	var questions []protocol.ClarifyQuestion
	if len(args.Questions) > 0 {
		questions = make([]protocol.ClarifyQuestion, 0, len(args.Questions))
		for i, qi := range args.Questions {
			prompt := firstNonEmptyStr(qi.Question, qi.Prompt)
			if prompt == "" {
				return nil, errInvalidArgs("questions[%d].question is required", i)
			}
			opts, err := parseClarifyOptions(i, qi.Options)
			if err != nil {
				return nil, err
			}
			qID := strings.TrimSpace(qi.ID)
			if qID == "" {
				qID = fmt.Sprintf("q-%d", i+1)
			}
			multi := false
			if qi.MultiSelect != nil {
				multi = *qi.MultiSelect
			} else if qi.MultiCamel != nil {
				multi = *qi.MultiCamel
			}
			allowOther := true
			if qi.AllowOther != nil {
				allowOther = *qi.AllowOther
			} else if qi.AllowCamel != nil {
				allowOther = *qi.AllowCamel
			}
			questions = append(questions, protocol.ClarifyQuestion{
				ID:          qID,
				Prompt:      prompt,
				MultiSelect: multi,
				AllowOther:  allowOther,
				Options:     opts,
			})
		}
	} else {
		opts, err := parseClarifyOptions(0, args.Options)
		if err != nil {
			return nil, err
		}
		multi := false
		if args.MultiSelect != nil {
			multi = *args.MultiSelect
		} else if args.MultiCamel != nil {
			multi = *args.MultiCamel
		}
		allowOther := true
		if args.AllowOther != nil {
			allowOther = *args.AllowOther
		} else if args.AllowCamel != nil {
			allowOther = *args.AllowCamel
		}
		prompt := firstNonEmptyStr(args.Title, description, "Choose an option")
		questions = []protocol.ClarifyQuestion{
			{
				ID:          "q-1",
				Prompt:      prompt,
				MultiSelect: multi,
				AllowOther:  allowOther,
				Options:     opts,
			},
		}
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	created, err := s.client.RequestCreate(ctx, protocol.RequestCreateParams{
		ThreadID:    threadID,
		Kind:        protocol.RequestKindClarify,
		Title:       title,
		Description: description,
		ToolName:    "clarify_questions",
		Questions:   questions,
		Awaited:     blocking,
	})
	if err != nil {
		return nil, err
	}

	if !blocking {
		return clarifyAsyncResponse{
			Status:    "waiting_for_user",
			RequestID: created.ID,
			Title:     created.Title,
			Message:   "Posted Needs you card. End your turn and wait for the user's selection.",
		}, nil
	}

	deadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)
	latest := created
	timedOut := false
	for latest.Status == protocol.RequestStatusPending {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			timedOut = true
			break
		}
		sleepDur := clarifyPollInterval
		if remaining < sleepDur {
			sleepDur = remaining
		}
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			s.stopAwaiting(created.ID)
			return nil, ctx.Err()
		case <-timer.C:
		}
		got, err := s.client.RequestGet(ctx, created.ID)
		if err != nil {
			return nil, err
		}
		latest = got
	}

	resp := clarifyResponse{RequestID: latest.ID, Status: latest.Status, TimedOut: timedOut}
	if timedOut {
		s.stopAwaiting(created.ID)
		resp.Message = "The user hasn't answered yet. The card stays open, and the answer will reach you as a message. Don't ask again."
		return resp, nil
	}
	collected, err := s.client.RequestCollect(ctx, protocol.RequestCollectParams{ID: created.ID})
	if err != nil {
		s.stopAwaiting(created.ID) // It may have been collected, but not come back.
	}
	if err != nil || !collected.Collected {
		resp.Message = answerComesAsMessage
		return resp, nil
	}
	latest = &collected.Request
	resp.Status, resp.Resolution = latest.Status, latest.Resolution
	if latest.Resolution != nil {
		resp.Decision = latest.Resolution.Decision
		resp.Answers = latest.Resolution.Answers
		resp.Note = latest.Resolution.Note
	}
	return resp, nil
}

// --- Message Agent ---

type messageAgentResponse struct {
	FromThreadID       string                      `json:"fromThreadId"`
	ToThreadID         string                      `json:"toThreadId"`
	ToCode             string                      `json:"toCode,omitempty"`
	ToTitle            string                      `json:"toTitle,omitempty"`
	Upward             bool                        `json:"upward"`
	State              string                      `json:"state"`
	NotificationItemID string                      `json:"notificationItemId,omitempty"`
	ReportID           string                      `json:"reportId,omitempty"` // of a question, for settles
	Result             *protocol.MessageSendResult `json:"result,omitempty"`
}

// sendCardWait is how long a tool waits for the user's answer before it lets
// the agent call again: an agent gives a call about a minute.
var sendCardWait = 55 * time.Second

// sendCardResponse is what message_agent says of a message that the user has
// to allow.
type sendCardResponse struct {
	RequestID string `json:"requestId"`
	Sent      bool   `json:"sent"`
	TimedOut  bool   `json:"timedOut,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	Message   string `json:"message"`
}

// sendOrAsk sends a message to a thread that may do more than this one, if the
// user allows it on a card.
func (s *Server) sendOrAsk(ctx context.Context, p protocol.MessageSendParams) (*protocol.MessageSendResult, *sendCardResponse, error) {
	p.MayAskUser = true
	res, err := s.client.MessageSend(ctx, p)
	var (
		rpcErr *protocol.RPCError
		card   protocol.SendNeedsUser
	)
	if !errors.As(err, &rpcErr) || json.Unmarshal(rpcErr.Details, &card) != nil || !card.NeedsUser || card.RequestID == "" {
		return res, nil, err
	}
	out := &sendCardResponse{RequestID: card.RequestID}
	for deadline := time.Now().Add(sendCardWait); ; {
		req, err := s.client.RequestGet(ctx, card.RequestID)
		if err != nil {
			return nil, nil, err
		}
		allowed, note := false, ""
		if req.Resolution != nil {
			allowed, note, out.Outcome = req.Resolution.Decision == "allow", req.Resolution.Note, req.Resolution.Outcome
		}
		switch {
		case out.Outcome == protocol.SendOutcomeSent:
			out.Sent, out.Message = true, "The user allowed it, and the message was sent."
			return nil, out, nil
		case out.Outcome != "":
			out.Message = "The user allowed it, but " + firstNonEmptyStr(note, "the message could not be sent.")
			return nil, out, nil
		case req.Status != protocol.RequestStatusPending && !allowed:
			out.Message = "The user didn't allow it. Nothing was sent."
			return nil, out, nil
		case time.Now().After(deadline):
			out.TimedOut = true
			out.Message = "The user hasn't answered yet. To keep waiting, call again with the same message in this turn, or go on without it. The question goes away when your turn ends."
			return nil, out, nil
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(credentialsPollInterval):
		}
	}
}

func (s *Server) resolveThreadRef(ctx context.Context, ref string) (*protocol.Thread, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "this") {
		threadID, err := s.requireThreadID()
		if err != nil {
			return nil, err
		}
		return s.client.ThreadGet(ctx, threadID)
	}
	if th, err := s.client.ThreadGet(ctx, ref); err == nil && th != nil {
		return th, nil
	}
	list, err := s.client.ThreadList(ctx, protocol.ThreadListParams{
		Query:           ref,
		IncludeArchived: true,
		IncludeSubagent: true,
		Limit:           50,
	})
	if err != nil {
		return nil, err
	}
	if list != nil {
		for i := range list.Threads {
			th := list.Threads[i]
			if th.ID == ref || strings.EqualFold(th.Code, ref) {
				return &th, nil
			}
		}
	}
	return nil, fmt.Errorf("thread %q not found", ref)
}

const reportIDPrefix = "rep_"

func (s *Server) handleMessageAgent(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		To       string   `json:"to"`
		Message  string   `json:"message"`
		Text     string   `json:"text"`
		State    string   `json:"state"`
		Delivery string   `json:"delivery"`
		Settles  []string `json:"settles"`
	}](raw)
	if err != nil {
		return nil, err
	}
	body := firstNonEmptyStr(args.Message, args.Text)
	if body == "" {
		return nil, errInvalidArgs("message is required")
	}
	state := strings.ToLower(strings.TrimSpace(args.State))
	if state == "" {
		state = "working"
	}
	switch state {
	case "working", "final", "needs_you":
	default:
		return nil, errInvalidArgs("state %q must be one of working, final, needs_you", state)
	}
	delivery := strings.ToLower(strings.TrimSpace(args.Delivery))
	if delivery != "" && delivery != "auto" && delivery != "queue" && delivery != "steer" && delivery != "interrupt" {
		return nil, errInvalidArgs("delivery %q must be one of auto, queue, steer, interrupt", delivery)
	}
	for _, id := range args.Settles {
		if !strings.HasPrefix(id, reportIDPrefix) {
			return nil, errInvalidArgs("settles takes the reportId that message_agent returned for a needs_you report, not %q", id)
		}
	}
	reportID := ""
	if state == "needs_you" {
		reportID = reportIDPrefix + uuid.NewString()
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	current, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, err
	}

	var target *protocol.Thread
	upward := false
	if toRef := strings.TrimSpace(args.To); toRef == "" {
		upward = true
		parentID := firstNonEmptyStr(current.ParentThreadID, current.CaptainID)
		if parentID == "" || parentID == current.ID {
			return nil, errors.New("current thread has no parent or captain to report upward to")
		}
		target, err = s.client.ThreadGet(ctx, parentID)
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound && current.CaptainID != "" {
			// It runs on another machine, and the daemon passes the message on.
			target, err = &protocol.Thread{ID: parentID}, nil
		}
		if err != nil {
			return nil, err
		}
	} else {
		target, err = s.resolveThreadRef(ctx, toRef)
		if err != nil {
			return nil, err
		}
	}

	senderTitle := firstNonEmptyStr(current.Title, current.Code, current.ID)
	notifyRes, err := s.client.ThreadNotify(ctx, protocol.ThreadNotifyParams{
		ThreadID:     target.ID,
		FromThreadID: current.ID,
		FromTitle:    senderTitle,
		State:        state,
		Summary:      body,
		Delivery:     delivery,
		ReportID:     reportID,
		Settles:      args.Settles,
	})
	var (
		sendRes            *protocol.MessageSendResult
		notificationItemID string
	)
	if err != nil {
		var rpcErr *protocol.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
			senderLabel := firstNonEmptyStr(current.Code, current.Title, current.ID)
			formatted := fmt.Sprintf("[agent report from %s (%s) | state=%s]\n%s", senderLabel, current.ID, state, body)
			sendRes, err = s.client.MessageSend(ctx, protocol.MessageSendParams{
				ThreadID: target.ID,
				Text:     formatted,
				Delivery: delivery,
			})
			if err != nil {
				return nil, err
			}
		} else if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeForbidden {
			// The ID alone, which doesn't change: the same words again find the
			// same card.
			var card *sendCardResponse
			sendRes, card, err = s.sendOrAsk(ctx, protocol.MessageSendParams{
				ThreadID: target.ID,
				Text:     fmt.Sprintf("[agent report from %s | state=%s]\n%s", current.ID, state, body),
				Delivery: delivery,
			})
			if err != nil {
				return nil, err
			}
			if card != nil {
				return card, nil
			}
		} else {
			return nil, err
		}
	} else if notifyRes != nil {
		resCopy := notifyRes.Result
		sendRes = &resCopy
		notificationItemID = notifyRes.Item.ID
	}
	if notificationItemID == "" || target.ID != current.CaptainID && target.ID != current.ParentThreadID {
		reportID = "" // Only news of crew can be settled.
	}

	return messageAgentResponse{
		FromThreadID:       current.ID,
		ToThreadID:         target.ID,
		ToCode:             target.Code,
		ToTitle:            target.Title,
		Upward:             upward,
		State:              state,
		NotificationItemID: notificationItemID,
		ReportID:           reportID,
		Result:             sendRes,
	}, nil
}

// --- Captain Management ---

func (s *Server) handleCaptainCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Name        string `json:"name"`
		Title       string `json:"title"`
		Alias       string `json:"alias"`
		Description string `json:"description"`
		AvatarSnake string `json:"avatar_emoji"`
		AvatarCamel string `json:"avatarEmoji"`
		Color       string `json:"color"`
		NoteSnake   string `json:"system_note"`
		NoteCamel   string `json:"systemNote"`
		HostSnake   string `json:"host_id"`
		HostCamel   string `json:"hostId"`
		ProjSnake   string `json:"project_id"`
		ProjCamel   string `json:"projectId"`
		ProvSnake   string `json:"provider_id"`
		ProvCamel   string `json:"providerId"`
		ModelSnake  string `json:"model_id"`
		ModelCamel  string `json:"modelId"`
	}](raw)
	if err != nil {
		return nil, err
	}
	title := firstNonEmptyStr(args.Name, args.Title)
	if title == "" {
		return nil, errInvalidArgs("name is required")
	}
	projectID := strings.TrimSpace(s.effectiveProjectID(firstNonEmptyStr(args.ProjSnake, args.ProjCamel)))
	if projectID == "" {
		return nil, errInvalidArgs("project_id is required to create a Captain")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	hostID := firstNonEmptyStr(args.HostSnake, args.HostCamel)
	if hostID != "" {
		if _, isNew := protocol.ParseCloudProviderHostID(hostID); isNew {
			return nil, errInvalidArgs("host_id must be an existing sandbox. Make one with sandbox_create first.")
		}
		host, err := s.resolveTargetHost(ctx, hostID)
		if err != nil {
			return nil, err
		}
		hostID = host.ID
	}
	return s.client.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      title,
		HostID:     hostID,
		ProjectID:  projectID,
		ProviderID: firstNonEmptyStr(args.ProvSnake, args.ProvCamel),
		ModelID:    firstNonEmptyStr(args.ModelSnake, args.ModelCamel),
		Meta: protocol.CaptainMeta{
			Alias:       strings.TrimSpace(args.Alias),
			Description: strings.TrimSpace(args.Description),
			AvatarEmoji: firstNonEmptyStr(args.AvatarSnake, args.AvatarCamel),
			Color:       strings.TrimSpace(args.Color),
			SystemNote:  firstNonEmptyStr(args.NoteSnake, args.NoteCamel),
		},
	})
}

func (s *Server) handleCaptainList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Search string `json:"search"`
		Query  string `json:"query"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	res, err := s.client.CaptainList(ctx)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(firstNonEmptyStr(args.Search, args.Query))
	captains := []protocol.Thread{}
	if res != nil {
		for _, c := range res.Captains {
			if q != "" {
				alias := ""
				desc := ""
				if c.CaptainMeta != nil {
					alias = c.CaptainMeta.Alias
					desc = c.CaptainMeta.Description
				}
				hay := strings.ToLower(c.ID + " " + c.Code + " " + c.Title + " " + alias + " " + desc)
				if !strings.Contains(hay, q) {
					continue
				}
			}
			captains = append(captains, c)
		}
	}
	return protocol.CaptainListResult{Captains: captains}, nil
}

type captainStatusResponse struct {
	AsOf    time.Time           `json:"asOf"`
	Captain crewThreadSummary   `json:"captain"`
	Crew    captainCrewHealth   `json:"crew"`
	Usage   protocol.TokenUsage `json:"usage"`
}

type captainCrewHealth struct {
	Total          int                 `json:"total"`
	Active         int                 `json:"active"`
	NeedsAttention int                 `json:"needsAttention"`
	ByStatus       map[string]int      `json:"byStatus"`
	Threads        []crewThreadSummary `json:"threads"`
}

func (s *Server) resolveCaptainRef(ctx context.Context, ref string) (*protocol.Thread, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "this") {
		threadID, err := s.requireThreadID()
		if err != nil {
			return nil, err
		}
		cur, err := s.client.ThreadGet(ctx, threadID)
		if err != nil {
			return nil, err
		}
		if cur.Kind == protocol.ThreadKindCaptain {
			return cur, nil
		}
		if cur.CaptainID != "" {
			return s.client.ThreadGet(ctx, cur.CaptainID)
		}
		return nil, errors.New("current thread is neither a Captain nor attached to a Captain")
	}

	if th, err := s.client.ThreadGet(ctx, ref); err == nil && th != nil && th.Kind == protocol.ThreadKindCaptain {
		return th, nil
	}
	list, err := s.client.CaptainList(ctx)
	if err != nil {
		return nil, err
	}
	if list != nil {
		for i := range list.Captains {
			c := list.Captains[i]
			alias := ""
			if c.CaptainMeta != nil {
				alias = c.CaptainMeta.Alias
			}
			if c.ID == ref || strings.EqualFold(c.Code, ref) || strings.EqualFold(c.Title, ref) || (alias != "" && strings.EqualFold(alias, ref)) {
				return &c, nil
			}
		}
	}
	return nil, fmt.Errorf("captain %q not found", ref)
}

func (s *Server) handleCaptainStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Captain string `json:"captain"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	capThread, err := s.resolveCaptainRef(ctx, args.Captain)
	if err != nil {
		return nil, err
	}
	crewRes, err := s.client.CaptainCrewList(ctx, capThread.ID)
	if err != nil {
		return nil, err
	}
	childrenRes, err := s.client.ThreadChildren(ctx, capThread.ID)
	if err != nil {
		return nil, err
	}

	byStatus := map[string]int{
		string(protocol.ThreadStatusIdle):       0,
		string(protocol.ThreadStatusWorking):    0,
		string(protocol.ThreadStatusBackground): 0,
		string(protocol.ThreadStatusWaiting):    0,
		string(protocol.ThreadStatusError):      0,
	}
	summaries := []crewThreadSummary{}
	active := 0
	needsAttn := 0

	var totalUsage protocol.TokenUsage
	addUsage := func(u protocol.TokenUsage) {
		totalUsage.InputTokens += u.InputTokens
		totalUsage.OutputTokens += u.OutputTokens
		totalUsage.CacheReadTokens += u.CacheReadTokens
		totalUsage.CacheWriteTokens += u.CacheWriteTokens
		totalUsage.ReasoningTokens += u.ReasoningTokens
		totalUsage.TotalTokens += u.TotalTokens
		totalUsage.EstimatedCostUSD += u.EstimatedCostUSD
	}
	if u, uerr := s.client.UsageThread(ctx, capThread.ID); uerr == nil && u != nil {
		addUsage(u.Usage)
	}

	seenCrew := make(map[string]bool)
	addCrew := func(items []protocol.Thread) {
		for _, th := range items {
			if th.ID == "" || th.ID == capThread.ID || seenCrew[th.ID] {
				continue
			}
			seenCrew[th.ID] = true
			summaries = append(summaries, summarizeCrewThread(th))
			byStatus[string(th.Status)]++
			if isCrewThreadRunning(&th) {
				active++
			}
			if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
				needsAttn++
			}
			if u, uerr := s.client.UsageThread(ctx, th.ID); uerr == nil && u != nil {
				addUsage(u.Usage)
			}
		}
	}
	if crewRes != nil {
		addCrew(crewRes.Threads)
	}
	if childrenRes != nil {
		addCrew(childrenRes.Children)
	}

	return captainStatusResponse{
		AsOf:    time.Now().UTC(),
		Captain: summarizeCrewThread(*capThread),
		Crew: captainCrewHealth{
			Total:          len(summaries),
			Active:         active,
			NeedsAttention: needsAttn,
			ByStatus:       byStatus,
			Threads:        summaries,
		},
		Usage: totalUsage,
	}, nil
}

// stoppedAt is the error of the thread ids[i], and says which ones before it are
// done.
func stoppedAt(done string, ids []string, i int, err error) error {
	if i == 0 {
		return fmt.Errorf("thread %s: %w", ids[i], err)
	}
	return fmt.Errorf("thread %s: %w (%s before it: %s)", ids[i], err, done, strings.Join(ids[:i], ", "))
}

type crewRemoveResponse struct {
	CaptainID string   `json:"captainId"`
	Removed   []string `json:"removed"`
	Reason    string   `json:"reason,omitempty"`
}

func (s *Server) handleCrewRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake  string   `json:"thread_id"`
		ThreadID       string   `json:"threadId"`
		ThreadIDsSnake []string `json:"thread_ids"`
		ThreadIDs      []string `json:"threadIds"`
		Reason         string   `json:"reason"`
	}](raw)
	if err != nil {
		return nil, err
	}

	var ids []string
	seen := make(map[string]bool)
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	addID(args.ThreadIDSnake)
	addID(args.ThreadID)
	for _, id := range args.ThreadIDsSnake {
		addID(id)
	}
	for _, id := range args.ThreadIDs {
		addID(id)
	}
	if len(ids) == 0 {
		return nil, errInvalidArgs("thread_id or thread_ids is required")
	}

	if err := s.requireClient(); err != nil {
		return nil, err
	}
	capThread, err := s.resolveCaptainRef(ctx, "this")
	if err != nil {
		return nil, err
	}
	for i, tid := range ids {
		if _, err := s.client.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{
			CaptainID: capThread.ID,
			ThreadID:  tid,
		}); err != nil {
			return nil, stoppedAt("removed", ids, i, err)
		}
	}
	return crewRemoveResponse{
		CaptainID: capThread.ID,
		Removed:   ids,
		Reason:    strings.TrimSpace(args.Reason),
	}, nil
}

// --- Subagent Lifecycle ---

type subagentListResponse struct {
	ParentThreadID string              `json:"parentThreadId"`
	Subagents      []crewThreadSummary `json:"subagents"`
}

func (s *Server) handleSubagentList(ctx context.Context, raw json.RawMessage) (any, error) {
	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	current, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if s.currentCaptainID(current) == "" {
		args, err := decodeToolArgs[protocol.SubagentListParams](raw)
		if err != nil {
			return nil, err
		}
		args.ParentThreadID = threadID
		return s.client.SubagentList(ctx, args)
	}
	children, elsewhere, err := s.crewChildren(ctx, current)
	if err != nil {
		return nil, err
	}
	out := []crewThreadSummary{}
	for _, ch := range append(children, elsewhere...) {
		out = append(out, summarizeCrewThread(ch))
	}
	return subagentListResponse{
		ParentThreadID: threadID,
		Subagents:      out,
	}, nil
}

func (s *Server) handleSubagentCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	id, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	current, err := s.client.ThreadGet(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.currentCaptainID(current) == "" {
		args, err := decodeToolArgs[struct {
			Attachments    []string `json:"attachments"`
			ShareWithSnake string   `json:"share_with"`
			ShareWith      string   `json:"shareWith"`
			Worktree       string   `json:"worktree"`
			WorktreeMode   string   `json:"worktreeMode"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if len(args.Attachments) > 0 || firstNonEmptyStr(args.ShareWithSnake, args.ShareWith) != "" {
			return nil, errInvalidArgs("attachments and share_with are only for a Captain's crew")
		}
		if worktree := firstNonEmptyStr(args.Worktree, args.WorktreeMode); worktree != "" && worktree != "worktree" {
			return nil, errInvalidArgs("worktree %q is only for a Captain's crew, so nothing was done; use placement 'shared' (read-only) or 'fresh' (a new Git worktree with a branch of its own)", worktree)
		}
		return s.subagentHandler("create")(ctx, raw)
	}
	// Preserve the Captain shortcut without admitting Crew into the state machine.
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, errInvalidArgs("invalid arguments: %v", err)
	}
	if obj == nil {
		obj = map[string]any{}
	}
	obj["kind"] = string(protocol.ThreadKindSubagent)
	patched, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return s.spawnCrew(ctx, patched, true)
}

type subagentStopResponse struct {
	Stopped []string `json:"stopped"`
	Count   int      `json:"count"`
}

func (s *Server) handleSubagentStop(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Ref            string   `json:"ref"`
		Refs           []string `json:"refs"`
		ThreadIDSnake  string   `json:"thread_id"`
		ThreadID       string   `json:"threadId"`
		ThreadIDsSnake []string `json:"thread_ids"`
		ThreadIDs      []string `json:"threadIds"`
		All            bool     `json:"all"`
		Teardown       bool     `json:"teardown"`
	}](raw)
	if err != nil {
		return nil, err
	}

	var requested []string
	seen := make(map[string]bool)
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			requested = append(requested, id)
		}
	}
	addID(args.Ref)
	for _, ref := range args.Refs {
		addID(ref)
	}
	addID(args.ThreadIDSnake)
	addID(args.ThreadID)
	for _, id := range args.ThreadIDsSnake {
		addID(id)
	}
	for _, id := range args.ThreadIDs {
		addID(id)
	}
	if !args.All && len(requested) == 0 {
		return nil, errInvalidArgs("thread_id, thread_ids, or all=true is required")
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	current, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if s.currentCaptainID(current) == "" {
		return s.client.SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: threadID, Refs: requested, All: args.All, Teardown: args.Teardown})
	}
	children, elsewhere, err := s.crewChildren(ctx, current)
	if err != nil {
		return nil, err
	}
	childSet := make(map[string]bool)
	var allChildIDs []string
	for _, ch := range children {
		childSet[ch.ID] = true
		allChildIDs = append(allChildIDs, ch.ID)
	}
	for _, ch := range elsewhere {
		childSet[ch.ID] = true
		// Stopping an idle one would only wake its machine.
		if isCrewThreadRunning(&ch) {
			allChildIDs = append(allChildIDs, ch.ID)
		}
	}

	targets := requested
	if args.All {
		targets = allChildIDs
	} else {
		for _, tid := range targets {
			if !childSet[tid] {
				return nil, fmt.Errorf("thread %q is not a direct child subagent of %q", tid, threadID)
			}
		}
	}

	stopped := make([]string, 0, len(targets))
	for i, tid := range targets {
		if _, err := s.client.ThreadStop(ctx, protocol.ThreadStopParams{
			ThreadID: tid,
			Teardown: args.Teardown,
		}); err != nil {
			return nil, stoppedAt("stopped", targets, i, err)
		}
		stopped = append(stopped, tid)
	}
	return subagentStopResponse{
		Stopped: stopped,
		Count:   len(stopped),
	}, nil
}

// --- Thread Management ---

type threadWithLink struct {
	protocol.Thread
	Link string `json:"link,omitempty"`
}

type threadListResponse struct {
	Threads []threadWithLink `json:"threads"`
	Total   int              `json:"total"`
}

func (s *Server) handleThreadList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		HostSnake string `json:"host_id"`
		HostCamel string `json:"hostId"`
		ProjSnake string `json:"project_id"`
		ProjCamel string `json:"projectId"`
		CapSnake  string `json:"captain_id"`
		CapCamel  string `json:"captainId"`
		Kind      string `json:"kind"`
		Status    string `json:"status"`
		Query     string `json:"query"`
		Search    string `json:"search"`
		ArchSnake bool   `json:"include_archived"`
		ArchCamel bool   `json:"includeArchived"`
		SubSnake  bool   `json:"include_subagents"`
		SubCamel  bool   `json:"includeSubagents"`
		Limit     int    `json:"limit"`
		Offset    int    `json:"offset"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Limit < 0 || args.Limit > 200 {
		return nil, errInvalidArgs("limit must be between 0 and 200")
	}
	if args.Offset < 0 {
		return nil, errInvalidArgs("offset must be >= 0")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	res, err := s.client.ThreadList(ctx, protocol.ThreadListParams{
		HostID:          firstNonEmptyStr(args.HostSnake, args.HostCamel),
		ProjectID:       firstNonEmptyStr(args.ProjSnake, args.ProjCamel),
		CaptainID:       firstNonEmptyStr(args.CapSnake, args.CapCamel),
		Kind:            protocol.ThreadKind(strings.TrimSpace(args.Kind)),
		Status:          protocol.ThreadStatus(strings.TrimSpace(args.Status)),
		Query:           firstNonEmptyStr(args.Query, args.Search),
		IncludeArchived: args.ArchSnake || args.ArchCamel,
		IncludeSubagent: args.SubSnake || args.SubCamel,
		Limit:           args.Limit,
		Offset:          args.Offset,
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return threadListResponse{Threads: []threadWithLink{}}, nil
	}
	items := make([]threadWithLink, 0, len(res.Threads))
	for _, th := range res.Threads {
		items = append(items, threadWithLink{
			Thread: th,
			Link:   threadDeepLink(th.ID),
		})
	}
	return threadListResponse{
		Threads: items,
		Total:   res.Total,
	}, nil
}

type threadGetResponse struct {
	News []protocol.CrewNews `json:"unreadNews,omitempty"`

	Thread   *protocol.Thread   `json:"thread"`
	Link     string             `json:"link,omitempty"`
	Messages []protocol.Message `json:"messages,omitempty"`
}

func (s *Server) handleThreadGet(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake string `json:"thread_id"`
		ThreadID      string `json:"threadId"`
		IncMsgSnake   bool   `json:"include_messages"`
		IncMsgCamel   bool   `json:"includeMessages"`
		LimitSnake    int    `json:"message_limit"`
		LimitCamel    int    `json:"messageLimit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	th, err := s.resolveThreadRef(ctx, firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID))
	if err != nil {
		return nil, err
	}
	resp := threadGetResponse{
		Thread: th,
		Link:   threadDeepLink(th.ID),
	}
	if args.IncMsgSnake || args.IncMsgCamel {
		limit := args.LimitSnake
		if limit == 0 {
			limit = args.LimitCamel
		}
		if limit == 0 {
			limit = 20
		}
		if limit < 1 || limit > 200 {
			return nil, errInvalidArgs("message_limit must be between 1 and 200")
		}
		if msgRes, merr := s.client.MessageList(ctx, protocol.MessageListParams{
			ThreadID: th.ID,
			Limit:    limit,
		}); merr == nil && msgRes != nil {
			resp.Messages = msgRes.Messages
			resp.News = s.unreadNews(ctx, time.Time{}, th.ID)
		}
	}
	return resp, nil
}

func (s *Server) handleThreadRename(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake string `json:"thread_id"`
		ThreadID      string `json:"threadId"`
		Title         string `json:"title"`
	}](raw)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	th, err := s.resolveThreadRef(ctx, firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID))
	if err != nil {
		return nil, err
	}
	custom := true
	return s.client.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:          th.ID,
		Title:       &title,
		TitleCustom: &custom,
	})
}

func (s *Server) handleThreadArchive(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake string `json:"thread_id"`
		ThreadID      string `json:"threadId"`
		Archived      *bool  `json:"archived"`
	}](raw)
	if err != nil {
		return nil, err
	}
	archived := true
	if args.Archived != nil {
		archived = *args.Archived
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	th, err := s.resolveThreadRef(ctx, firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID))
	if err != nil {
		return nil, err
	}
	res, err := s.client.ThreadArchive(ctx, protocol.ThreadToggleParams{
		ID:    th.ID,
		Value: archived,
	})
	if err != nil {
		return nil, err
	}
	done := "Archived"
	if !res.Archived {
		done = "Unarchived"
	}
	whose := "the thread"
	if th.ID == s.threadID {
		whose = "your own thread,"
	}
	return threadArchiveResponse{
		Done:   fmt.Sprintf("%s %s %q (%s).", done, whose, res.Title, res.ID),
		Thread: res,
	}, nil
}

// threadArchiveResponse is the thread, and first of all which one it is.
type threadArchiveResponse struct {
	Done string `json:"done"`
	*protocol.Thread
}

// --- Async Wait ---

type waitResponse struct {
	Description string          `json:"description,omitempty"`
	ReturnWhen  string          `json:"returnWhen,omitempty"`
	Waited      bool            `json:"waited"`
	TimedOut    bool            `json:"timedOut"`
	ElapsedMs   int64           `json:"elapsedMs"`
	Threads     []crewWaitEntry `json:"threads"`
}

func (s *Server) handleWait(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDsSnake []string `json:"thread_ids"`
		ThreadIDs      []string `json:"threadIds"`
		DurSnake       *int     `json:"duration_seconds"`
		DurCamel       *int     `json:"durationSeconds"`
		ReturnSnake    string   `json:"return_when"`
		ReturnCamel    string   `json:"returnWhen"`
		Description    string   `json:"description"`
	}](raw)
	if err != nil {
		return nil, err
	}

	var targetIDs []string
	seen := make(map[string]bool)
	for _, id := range append(append([]string(nil), args.ThreadIDsSnake...), args.ThreadIDs...) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			targetIDs = append(targetIDs, id)
		}
	}

	returnWhen := strings.ToLower(firstNonEmptyStr(args.ReturnSnake, args.ReturnCamel, "any"))
	if returnWhen != "any" && returnWhen != "all" {
		return nil, errInvalidArgs("return_when %q must be 'any' or 'all'", returnWhen)
	}

	durSec := 0
	if args.DurSnake != nil {
		durSec = *args.DurSnake
	} else if args.DurCamel != nil {
		durSec = *args.DurCamel
	} else if len(targetIDs) > 0 {
		durSec = defaultCrewWaitTimeout
	}
	if len(targetIDs) == 0 && durSec <= 0 {
		return nil, errInvalidArgs("thread_ids or duration_seconds is required")
	}
	if durSec < 1 || durSec > maxCrewWaitTimeout {
		return nil, errInvalidArgs("duration_seconds must be between 1 and %d", maxCrewWaitTimeout)
	}

	startedAt := time.Now()
	if len(targetIDs) == 0 {
		timer := time.NewTimer(time.Duration(durSec) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		return waitResponse{
			Description: strings.TrimSpace(args.Description),
			Waited:      true,
			TimedOut:    false,
			ElapsedMs:   time.Since(startedAt).Milliseconds(),
			Threads:     []crewWaitEntry{},
		}, nil
	}

	if err := s.requireClient(); err != nil {
		return nil, err
	}

	deadline := startedAt.Add(time.Duration(durSec) * time.Second)
	timedOut := false
	snapshots := make([]*protocol.Thread, len(targetIDs))
	waitAll := returnWhen == "all"

	for {
		allDone := true
		anyDone := false
		for i, id := range targetIDs {
			th, err := s.client.ThreadGet(ctx, id)
			if err != nil {
				return nil, err
			}
			snapshots[i] = th
			if isCrewThreadRunning(th) {
				allDone = false
			} else {
				anyDone = true
			}
		}
		if (waitAll && allDone) || (!waitAll && anyDone) {
			break
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			timedOut = true
			break
		}
		sleepDur := crewWaitPollInterval
		if remaining < sleepDur {
			sleepDur = remaining
		}
		timer := time.NewTimer(sleepDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}

	entries := make([]crewWaitEntry, 0, len(snapshots))
	for _, th := range snapshots {
		entry := crewWaitEntry{
			Thread:         summarizeCrewThread(*th),
			Settled:        !isCrewThreadRunning(th) && !th.NeedsAttention && th.Status != protocol.ThreadStatusWaiting,
			NeedsAttention: th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting,
		}
		if msgRes, merr := s.client.MessageList(ctx, protocol.MessageListParams{
			ThreadID: th.ID,
			Limit:    20,
		}); merr == nil && msgRes != nil {
			for i := len(msgRes.Messages) - 1; i >= 0; i-- {
				m := msgRes.Messages[i]
				if m.Role == protocol.RoleAssistant {
					entry.LatestAssistantMessage = m.Text
					entry.LatestMessageID = m.ID
					entry.LatestMessageStatus = m.Status
					break
				}
			}
			for _, req := range msgRes.Requests {
				if req.Status == protocol.RequestStatusPending {
					entry.PendingRequests++
				}
			}
		}
		entries = append(entries, entry)
	}

	return waitResponse{
		Description: strings.TrimSpace(args.Description),
		ReturnWhen:  returnWhen,
		Waited:      true,
		TimedOut:    timedOut,
		ElapsedMs:   time.Since(startedAt).Milliseconds(),
		Threads:     entries,
	}, nil
}

// --- Pull Requests ---

func (s *Server) resolveRepoPath(ctx context.Context, explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if s.client == nil {
		return ""
	}
	if s.threadID != "" {
		if th, err := s.client.ThreadGet(ctx, s.threadID); err == nil && th != nil {
			if strings.TrimSpace(th.WorktreePath) != "" {
				return th.WorktreePath
			}
			if th.ProjectID != "" {
				if proj, perr := s.client.ProjectGet(ctx, th.ProjectID); perr == nil && proj != nil && proj.RootPath != "" {
					return proj.RootPath
				}
			}
		}
	}
	if s.projectID != "" {
		if proj, perr := s.client.ProjectGet(ctx, s.projectID); perr == nil && proj != nil {
			return proj.RootPath
		}
	}
	return ""
}

func (s *Server) handlePRList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProjSnake string `json:"project_id"`
		ProjCamel string `json:"projectId"`
		RepoSnake string `json:"repo_path"`
		RepoCamel string `json:"repoPath"`
		State     string `json:"state"`
		Author    string `json:"author"`
		Refresh   bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	state := protocol.PullState(strings.TrimSpace(args.State))
	if state != "" {
		switch state {
		case protocol.PullStateOpen, protocol.PullStateDraft, protocol.PullStateMerged, protocol.PullStateClosed:
		default:
			return nil, errInvalidArgs("state %q must be one of open, draft, merged, closed", state)
		}
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PRList(ctx, protocol.PRListParams{
		ProjectID: s.effectiveProjectID(firstNonEmptyStr(args.ProjSnake, args.ProjCamel)),
		RepoPath:  firstNonEmptyStr(args.RepoSnake, args.RepoCamel),
		State:     state,
		Author:    strings.TrimSpace(args.Author),
		Refresh:   args.Refresh,
	})
}

func (s *Server) handlePROverview(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Number    int    `json:"number"`
		RepoSnake string `json:"repo_path"`
		RepoCamel string `json:"repoPath"`
		FullSnake string `json:"repo_full_name"`
		FullCamel string `json:"repoFullName"`
		Refresh   bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Number <= 0 {
		return nil, errInvalidArgs("number must be > 0")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PRGet(ctx, protocol.PRGetParams{
		RepoPath: s.resolveRepoPath(ctx, firstNonEmptyStr(args.RepoSnake, args.RepoCamel)),
		RepoFull: firstNonEmptyStr(args.FullSnake, args.FullCamel),
		Number:   args.Number,
		Refresh:  args.Refresh,
	})
}

type prChecksResponse struct {
	Number  int                  `json:"number"`
	Verdict string               `json:"verdict"`
	Checks  []protocol.PullCheck `json:"checks"`
}

func computeChecksVerdict(checks []protocol.PullCheck) string {
	if len(checks) == 0 {
		return "none"
	}
	hasFailure := false
	hasRunning := false
	hasPass := false
	for _, ch := range checks {
		st := strings.ToLower(strings.TrimSpace(ch.Status))
		conc := strings.ToLower(strings.TrimSpace(ch.Conclusion))
		if st != "" && st != "completed" {
			hasRunning = true
			continue
		}
		switch conc {
		case "failure", "timed_out", "cancelled", "canceled", "action_required", "startup_failure":
			hasFailure = true
		case "pending", "":
			hasRunning = true
		case "success":
			hasPass = true
		}
	}
	switch {
	case hasFailure:
		return "failed"
	case hasRunning:
		return "running"
	case hasPass:
		return "green"
	default:
		return "no_pass"
	}
}

func (s *Server) handlePRChecks(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Number    int    `json:"number"`
		RepoSnake string `json:"repo_path"`
		RepoCamel string `json:"repoPath"`
		FullSnake string `json:"repo_full_name"`
		FullCamel string `json:"repoFullName"`
		Refresh   bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Number <= 0 {
		return nil, errInvalidArgs("number must be > 0")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	res, err := s.client.PRChecks(ctx, protocol.PRGetParams{
		RepoPath: s.resolveRepoPath(ctx, firstNonEmptyStr(args.RepoSnake, args.RepoCamel)),
		RepoFull: firstNonEmptyStr(args.FullSnake, args.FullCamel),
		Number:   args.Number,
		Refresh:  args.Refresh,
	})
	if err != nil {
		return nil, err
	}
	checks := []protocol.PullCheck{}
	if res != nil && res.Checks != nil {
		checks = res.Checks
	}
	return prChecksResponse{
		Number:  args.Number,
		Verdict: computeChecksVerdict(checks),
		Checks:  checks,
	}, nil
}

func (s *Server) handlePRComments(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Number    int    `json:"number"`
		RepoSnake string `json:"repo_path"`
		RepoCamel string `json:"repoPath"`
		FullSnake string `json:"repo_full_name"`
		FullCamel string `json:"repoFullName"`
		Refresh   bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Number <= 0 {
		return nil, errInvalidArgs("number must be > 0")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PRComments(ctx, protocol.PRGetParams{
		RepoPath: s.resolveRepoPath(ctx, firstNonEmptyStr(args.RepoSnake, args.RepoCamel)),
		RepoFull: firstNonEmptyStr(args.FullSnake, args.FullCamel),
		Number:   args.Number,
		Refresh:  args.Refresh,
	})
}

func (s *Server) handlePRComment(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Number    int    `json:"number"`
		Body      string `json:"body"`
		RepoSnake string `json:"repo_path"`
		RepoCamel string `json:"repoPath"`
		Path      string `json:"path"`
		Line      int    `json:"line"`
		Side      string `json:"side"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Number <= 0 {
		return nil, errInvalidArgs("number must be > 0")
	}
	if strings.TrimSpace(args.Body) == "" {
		return nil, errInvalidArgs("body is required")
	}
	if side := strings.TrimSpace(args.Side); side != "" && side != "LEFT" && side != "RIGHT" {
		return nil, errInvalidArgs("side %q must be LEFT or RIGHT", side)
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PRComment(ctx, protocol.PRCommentParams{
		RepoPath: s.resolveRepoPath(ctx, firstNonEmptyStr(args.RepoSnake, args.RepoCamel)),
		Number:   args.Number,
		Body:     args.Body,
		Path:     strings.TrimSpace(args.Path),
		Line:     args.Line,
		Side:     strings.TrimSpace(args.Side),
	})
}

// --- Automations ---

func (s *Server) handleAutomationList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProjSnake string `json:"project_id"`
		ProjCamel string `json:"projectId"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.AutomationList(ctx, protocol.AutomationListParams{
		ProjectID: s.effectiveProjectID(firstNonEmptyStr(args.ProjSnake, args.ProjCamel)),
	})
}

func (s *Server) handleAutomationCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Prompt      string `json:"prompt"`
		ProjSnake   string `json:"project_id"`
		ProjCamel   string `json:"projectId"`
		CronSnake   string `json:"cron_expr"`
		CronCamel   string `json:"cronExpr"`
		Timezone    string `json:"timezone"`
		Enabled     *bool  `json:"enabled"`
		ProvSnake   string `json:"provider_id"`
		ProvCamel   string `json:"providerId"`
		ModelSnake  string `json:"model_id"`
		ModelCamel  string `json:"modelId"`
		Effort      string `json:"effort"`
		PermSnake   string `json:"permission_mode"`
		PermCamel   string `json:"permissionMode"`
	}](raw)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return nil, errInvalidArgs("name is required")
	}
	prompt := strings.TrimSpace(args.Prompt)
	if prompt == "" {
		return nil, errInvalidArgs("prompt is required")
	}
	permMode := protocol.PermissionMode(firstNonEmptyStr(args.PermSnake, args.PermCamel))
	if !permMode.Valid() {
		return nil, errInvalidArgs("invalid permission_mode %q", permMode)
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	// Per Nova convention, agent-created automations default to enabled=false for human approval.
	enabled := false
	if args.Enabled != nil {
		enabled = *args.Enabled
	}
	return s.client.AutomationCreate(ctx, protocol.AutomationCreateParams{
		Name:           name,
		Description:    strings.TrimSpace(args.Description),
		ProjectID:      s.effectiveProjectID(firstNonEmptyStr(args.ProjSnake, args.ProjCamel)),
		Prompt:         prompt,
		CronExpr:       firstNonEmptyStr(args.CronSnake, args.CronCamel),
		Timezone:       strings.TrimSpace(args.Timezone),
		Enabled:        enabled,
		ProviderID:     firstNonEmptyStr(args.ProvSnake, args.ProvCamel),
		ModelID:        firstNonEmptyStr(args.ModelSnake, args.ModelCamel),
		Effort:         protocol.ReasoningEffort(strings.TrimSpace(args.Effort)),
		PermissionMode: permMode,
	})
}

func (s *Server) handleAutomationUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ID          string  `json:"id"`
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Prompt      *string `json:"prompt"`
		CronSnake   *string `json:"cron_expr"`
		CronCamel   *string `json:"cronExpr"`
		Timezone    *string `json:"timezone"`
		Enabled     *bool   `json:"enabled"`
		ProvSnake   *string `json:"provider_id"`
		ProvCamel   *string `json:"providerId"`
		ModelSnake  *string `json:"model_id"`
		ModelCamel  *string `json:"modelId"`
		Effort      *string `json:"effort"`
		PermSnake   *string `json:"permission_mode"`
		PermCamel   *string `json:"permissionMode"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, errInvalidArgs("id is required")
	}
	if args.Name != nil && strings.TrimSpace(*args.Name) == "" {
		return nil, errInvalidArgs("name cannot be empty")
	}
	if args.Prompt != nil && strings.TrimSpace(*args.Prompt) == "" {
		return nil, errInvalidArgs("prompt cannot be empty")
	}
	p := protocol.AutomationUpdateParams{
		ID:          id,
		Name:        trimmedPtr(args.Name),
		Description: trimmedPtr(args.Description),
		Prompt:      trimmedPtr(args.Prompt),
		CronExpr:    trimmedPtr(cmp.Or(args.CronSnake, args.CronCamel)),
		Timezone:    trimmedPtr(args.Timezone),
		Enabled:     args.Enabled,
		ProviderID:  trimmedPtr(cmp.Or(args.ProvSnake, args.ProvCamel)),
		ModelID:     trimmedPtr(cmp.Or(args.ModelSnake, args.ModelCamel)),
	}
	if args.Effort != nil {
		e := protocol.ReasoningEffort(strings.TrimSpace(*args.Effort))
		p.Effort = &e
	}
	if pm := trimmedPtr(cmp.Or(args.PermSnake, args.PermCamel)); pm != nil {
		mode := protocol.PermissionMode(*pm)
		if !mode.Valid() {
			return nil, errInvalidArgs("invalid permission_mode %q", mode)
		}
		p.PermissionMode = &mode
	}
	if p == (protocol.AutomationUpdateParams{ID: id}) {
		return nil, errInvalidArgs("pass at least one field to update")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.AutomationUpdate(ctx, p)
}

// trimmedPtr returns a pointer to the trimmed value, or nil when v is nil.
func trimmedPtr(v *string) *string {
	if v == nil {
		return nil
	}
	t := strings.TrimSpace(*v)
	return &t
}

func (s *Server) handleAutomationTrigger(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ID string `json:"id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, errInvalidArgs("id is required")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.AutomationTrigger(ctx, id)
}

// --- Memory Supersede ---

type memorySupersedeResponse struct {
	Topic        *protocol.MemoryTopic `json:"topic"`
	SupersededBy string                `json:"supersededBy"`
	SupersededAt string                `json:"supersededAt"`
	Retired      bool                  `json:"retired"`
}

func (s *Server) handleMemorySupersede(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ID              string `json:"id"`
		SupersededSnake string `json:"superseded_by"`
		SupersededCamel string `json:"supersededBy"`
		RulesFile       string `json:"rules_file"`
		Retire          *bool  `json:"retire"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, errInvalidArgs("id is required")
	}
	supersededBy := firstNonEmptyStr(args.SupersededSnake, args.SupersededCamel, args.RulesFile)
	if supersededBy == "" {
		return nil, errInvalidArgs("superseded_by is required")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	existing, err := s.client.MemoryGet(ctx, id)
	if err != nil {
		return nil, err
	}
	today := time.Now().UTC().Format("2006-01-02")
	marker := fmt.Sprintf("[superseded by %s, %s]", supersededBy, today)

	desc := strings.TrimSpace(existing.Description)
	if !strings.Contains(desc, marker) {
		if desc == "" {
			desc = marker
		} else {
			desc = desc + " " + marker
		}
	}
	body := strings.TrimSpace(existing.Body)
	note := fmt.Sprintf("\n\n---\nsuperseded-by: %s\nsuperseded-at: %s\n", supersededBy, today)
	if !strings.Contains(body, "superseded-by:") {
		body = body + note
	}

	saved, err := s.client.MemorySave(ctx, protocol.MemorySaveParams{
		ID:             existing.ID,
		Scope:          existing.Scope,
		ProjectID:      existing.ProjectID,
		File:           existing.File,
		Title:          existing.Title,
		Description:    desc,
		Body:           body,
		SourceThreadID: firstNonEmptyStr(s.threadID, existing.SourceThreadID),
	})
	if err != nil {
		return nil, err
	}

	retire := true
	if args.Retire != nil {
		retire = *args.Retire
	}
	if retire {
		if forgotten, ferr := s.client.MemoryForget(ctx, saved.ID); ferr == nil && forgotten != nil {
			saved = forgotten
		} else if ferr != nil {
			return nil, ferr
		}
	}

	return memorySupersedeResponse{
		Topic:        saved,
		SupersededBy: supersededBy,
		SupersededAt: today,
		Retired:      retire,
	}, nil
}
