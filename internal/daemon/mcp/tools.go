package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"mime"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	defaultCrewWaitTimeout = 120
	maxCrewWaitTimeout     = 600
	crewWaitPollInterval   = 100 * time.Millisecond
)

type toolHandler func(ctx context.Context, args json.RawMessage) (any, error)

type registeredTool struct {
	def     ToolDefinition
	handler toolHandler
	schema  map[string]any
}

// call runs the tool, unless args has a parameter that the tool doesn't know:
// ignoring a misspelt thread_id would act on the caller's own thread.
func (t registeredTool) call(ctx context.Context, args json.RawMessage) (any, error) {
	if _, err := decodeToolArgs[map[string]json.RawMessage](args); err != nil {
		return nil, err
	}
	if err := t.refuseUnknown("", t.schema, args); err != nil {
		return nil, err
	}
	return t.handler(ctx, args)
}

// refuseUnknown looks for names in value that its schema doesn't have, also in
// the objects inside it. at is where value is in the arguments, such as
// questions[0]. A value of another type is up to the tool.
func (t registeredTool) refuseUnknown(at string, schema map[string]any, value json.RawMessage) error {
	if items, ok := schema["items"].(map[string]any); ok {
		var list []json.RawMessage
		_ = json.Unmarshal(value, &list)
		for i, item := range list {
			if err := t.refuseUnknown(fmt.Sprintf("%s[%d]", at, i), items, item); err != nil {
				return err
			}
		}
		return nil
	}
	params, ok := schema["properties"].(map[string]any)
	var given map[string]json.RawMessage
	if !ok || json.Unmarshal(value, &given) != nil {
		return nil // Free-form, or not an object.
	}
	known := slices.Collect(maps.Keys(params))
	names := slices.Sorted(maps.Keys(given))
	var unknown []string
	inside := map[string]map[string]any{}
	for _, name := range names {
		// The case doesn't matter to encoding/json either.
		if i := slices.IndexFunc(known, func(p string) bool { return strings.EqualFold(p, name) }); i < 0 {
			unknown = append(unknown, strconv.Quote(name))
		} else {
			inside[name], _ = params[known[i]].(map[string]any)
		}
	}
	if len(unknown) == 0 {
		for _, name := range names {
			if err := t.refuseUnknown(strings.TrimPrefix(at+"."+name, "."), inside[name], given[name]); err != nil {
				return err
			}
		}
		return nil
	}
	what, where, it := "unknown parameter", "", "it"
	if len(unknown) > 1 {
		what += "s"
	}
	if at != "" {
		where, it = " in "+at, at
	}
	takes := "no parameters"
	if names := mainParams(params); len(names) > 0 {
		takes = strings.Join(names, ", ")
	}
	return errInvalidArgs("%s %s%s for %s, so nothing was done; %s takes %s", what, strings.Join(unknown, ", "), where, t.def.Name, it, takes)
}

// mainParams names the parameters without their aliases.
func mainParams(params map[string]any) []string {
	var names []string
	for name, schema := range params {
		m, _ := schema.(map[string]any)
		if desc, _ := m["description"].(string); !strings.HasPrefix(desc, "Alias for ") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (s *Server) registerTool(name, description string, schema map[string]any, handler toolHandler) {
	rawSchema, err := json.Marshal(schema)
	if err != nil {
		panic(fmt.Sprintf("mcp: marshal schema for %s: %v", name, err))
	}
	if _, exists := s.tools[name]; !exists {
		s.toolOrder = append(s.toolOrder, name)
	}
	s.tools[name] = registeredTool{
		schema: schema,
		def: ToolDefinition{
			Name:        name,
			Description: description,
			InputSchema: rawSchema,
		},
		handler: handler,
	}
}

func decodeToolArgs[T any](raw json.RawMessage) (T, error) {
	var dst T
	if err := json.Unmarshal(raw, &dst); err != nil {
		return dst, errInvalidArgs("invalid arguments: %v", err)
	}
	return dst, nil
}

func (s *Server) requireClient() error {
	if s.client == nil {
		return errors.New("daemon client is not connected")
	}
	return nil
}

func (s *Server) requireThreadID() (string, error) {
	if s.threadID == "" {
		return "", errors.New("mcp server is not pinned to a threadId")
	}
	return s.threadID, nil
}

func (s *Server) effectiveProjectID(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return s.projectID
}

// registerDefaultTools wires all Nova-native MCP tools pinned to s.threadID and s.projectID.
//
// Daemon RPC methods invoked by these tools:
//   - Memory:    memory.list, memory.get, memory.save, memory.forget
//   - Issues:    issue.list, issue.create, issue.update, issue.addComment
//   - Drive:     drive.volumeList, drive.volumeCreate, drive.tree, drive.read, drive.write
//   - Todos:     thread.get, thread.update
//   - Crew:      thread.get, thread.children, thread.create, thread.stop, captain.crewList, captain.crewAdd, message.send, message.list
//   - Workspace: ports.list, skill.list
//   - Hosts:     host.list, sandbox.providers, sandbox.list, sandbox.create, sandbox.start, sandbox.stop
//   - Pool:      pool.status
func (s *Server) registerDefaultTools() {
	s.registerDiscoveryTools()

	// --- Memory ---
	s.registerTool(
		"memory_list",
		"List Nova memory topics, optionally filtered by scope, project, or search query.",
		objSchema(map[string]any{
			"scope":            enumSchema("string", "Memory scope filter.", "user", "project", "project_user"),
			"projectId":        strSchema("Project ID filter. Defaults to the current project unless scope is 'user'."),
			"query":            strSchema("Case-insensitive substring search across title, description, body, and filename."),
			"includeForgotten": boolSchema("Include soft-forgotten memory topics when true."),
		}),
		s.handleMemoryList,
	)

	s.registerTool(
		"memory_get",
		"Read a single Nova memory topic by ID.",
		objSchema(map[string]any{
			"id": strSchema("Memory topic ID."),
		}, "id"),
		s.handleMemoryGet,
	)

	s.registerTool(
		"memory_save",
		"Create or update a persistent Nova Markdown memory topic attributed to the current thread.",
		objSchema(map[string]any{
			"id":          strSchema("Existing memory topic ID to update. Omit to create a new topic."),
			"scope":       enumSchema("string", "Memory scope. Defaults to 'project' when a projectId is available, otherwise 'user'.", "user", "project", "project_user"),
			"projectId":   strSchema("Project ID for project-scoped memory. Defaults to the current project."),
			"file":        strSchema("Optional filename slug (e.g. 'architecture.md'). Derived from title if omitted."),
			"title":       strSchema("Human-readable memory topic title."),
			"description": strSchema("Short one-line summary of the memory topic."),
			"body":        strSchema("Markdown body content to persist."),
		}, "title", "body"),
		s.handleMemorySave,
	)

	s.registerTool(
		"memory_forget",
		"Soft-forget (archive) a Nova memory topic by ID.",
		objSchema(map[string]any{
			"id": strSchema("Memory topic ID to forget."),
		}, "id"),
		s.handleMemoryForget,
	)

	// --- Issues ---
	s.registerTool(
		"issue_list",
		"List local Nova issues along with configured workflow states and labels.",
		objSchema(map[string]any{
			"projectId":       strSchema("Project ID filter. Defaults to the current project. On a VM, for a project that the Nova hub doesn't have, the result is all issues of this VM and its Captain that have no project on the hub, so check that an issue is about your project before you change it."),
			"captainId":       strSchema("Captain thread ID filter."),
			"stateId":         strSchema("Workflow state ID filter."),
			"labelId":         strSchema("Label ID filter."),
			"priority":        intRangeSchema("Priority filter (0=none, 1=urgent, 2=high, 3=medium, 4=low).", 0, 4),
			"query":           strSchema("Search query over issue code, title, and description."),
			"includeArchived": boolSchema("Include archived issues when true."),
		}),
		s.handleIssueList,
	)

	s.registerTool(
		"issue_create",
		"Create a new local Nova issue in the current project.",
		objSchema(map[string]any{
			"title":       strSchema("Issue title."),
			"description": strSchema("Markdown issue description."),
			"projectId":   strSchema("Project ID. Defaults to the current project."),
			"captainId":   strSchema("Optional captain thread ID to associate with the issue."),
			"stateId":     strSchema("Initial workflow state ID. Uses the default state if omitted."),
			"priority":    intRangeSchema("Priority level (0=none, 1=urgent, 2=high, 3=medium, 4=low).", 0, 4),
			"assignee":    strSchema("Assignee name or identifier."),
			"labelIds":    strArraySchema("Optional list of label IDs to attach."),
		}, "title"),
		s.handleIssueCreate,
	)

	s.registerTool(
		"issue_update",
		"Update fields on an existing local Nova issue.",
		objSchema(map[string]any{
			"id":              strSchema("Issue ID to update."),
			"title":           strSchema("Updated title."),
			"description":     strSchema("Updated Markdown description."),
			"stateId":         strSchema("Updated workflow state ID."),
			"priority":        intRangeSchema("Updated priority (0=none, 1=urgent, 2=high, 3=medium, 4=low).", 0, 4),
			"assignee":        strSchema("Updated assignee."),
			"labelIds":        strArraySchema("Replacement list of label IDs."),
			"linkedThreadIds": strArraySchema("Replacement list of linked thread IDs."),
			"linkedPrUrls":    strArraySchema("Replacement list of linked PR URLs."),
			"unread":          boolSchema("Mark issue read/unread."),
		}, "id"),
		s.handleIssueUpdate,
	)

	s.registerTool(
		"issue_comment",
		"Add a Markdown comment to a local Nova issue.",
		objSchema(map[string]any{
			"issueId": strSchema("Target issue ID."),
			"body":    strSchema("Markdown comment body."),
			"author":  strSchema("Optional author label. Defaults to 'agent'."),
		}, "issueId", "body"),
		s.handleIssueComment,
	)

	// --- Drive ---
	s.registerTool(
		"drive_volumes",
		"List versioned Nova Drive volumes, optionally filtered by scope and scopeId.",
		objSchema(map[string]any{
			"scope":    enumSchema("string", "Drive volume scope filter.", "user", "project", "captain", "automation", "thread"),
			"scopeId":  strSchema("Owning entity ID for the selected scope."),
			"scope_id": strSchema("Alias for scopeId."),
		}),
		s.handleDriveVolumes,
	)

	s.registerTool(
		"drive_create_volume",
		"Create a versioned Nova Drive volume for a user, project, captain, automation, or thread scope.",
		objSchema(map[string]any{
			"scope":    enumSchema("string", "Drive volume scope. Defaults to 'captain' for Captain threads, 'project' when a projectId is set, or 'user'.", "user", "project", "captain", "automation", "thread"),
			"scopeId":  strSchema("Owning entity ID for the selected scope. Defaults to the current captain, thread, or project ID when omitted."),
			"scope_id": strSchema("Alias for scopeId."),
			"name":     strSchema("Human-readable Drive volume name. Auto-generated when omitted."),
		}),
		s.handleDriveCreateVolume,
	)

	s.registerTool(
		"drive_tree",
		"List files and directories inside a Nova Drive volume.",
		objSchema(map[string]any{
			"volumeId":  strSchema("Drive volume ID. Optional for Captain threads (defaults to the Captain's own Drive volume)."),
			"volume_id": strSchema("Alias for volumeId."),
			"prefix":    strSchema("Optional relative path prefix filter."),
		}),
		s.handleDriveTree,
	)

	s.registerTool(
		"drive_read",
		"Read a file from a versioned Nova Drive volume.",
		objSchema(map[string]any{
			"volumeId":  strSchema("Drive volume ID. Optional for Captain threads (defaults to the Captain's own Drive volume)."),
			"volume_id": strSchema("Alias for volumeId."),
			"path":      strSchema("Volume-relative file path."),
			"version":   intMinSchema("Optional historical version number (0 or omitted reads latest).", 0),
		}, "path"),
		s.handleDriveRead,
	)

	s.registerTool(
		"drive_write",
		"Write or update a file inside a versioned Nova Drive volume.",
		objSchema(map[string]any{
			"volumeId":  strSchema("Drive volume ID. Optional for Captain threads (defaults to the Captain's own Drive volume, auto-creating it if missing)."),
			"volume_id": strSchema("Alias for volumeId."),
			"path":      strSchema("Volume-relative file path."),
			"content":   strSchema("UTF-8 file content to write."),
			"message":   strSchema("Optional version commit message."),
		}, "path", "content"),
		s.handleDriveWrite,
	)

	// --- Todos & Thread ---
	s.registerTool(
		"todos_get",
		"Get the current thread's agent todo list.",
		objSchema(map[string]any{}),
		s.handleTodosGet,
	)

	s.registerTool(
		"todos_set",
		"Replace the current thread's agent todo list. Not for agents with `TodoWrite`, `update_plan` or an ACP plan, whose list Nova shows by itself.",
		objSchema(map[string]any{
			"todos": map[string]any{
				"type":        "array",
				"description": "Ordered list of todo items for the current thread.",
				"items": objSchema(map[string]any{
					"id":     strSchema("Stable todo item ID. Auto-generated if omitted."),
					"title":  strSchema("Short imperative description of the task."),
					"status": enumSchema("string", "Todo status. Defaults to 'pending'.", "pending", "in_progress", "completed", "canceled"),
				}, "title"),
			},
		}, "todos"),
		s.handleTodosSet,
	)

	// --- Captains / Crew & Subagents ---
	s.registerTool(
		"crew_list",
		"List all crew and child threads under the current Captain/thread with status (`background`: the turn ended, but it still waits for work it started; not finished), provider/model, branch/worktree, attention metadata, and clickable `link` (`nova://thread/<thread_id>`) for Markdown `[Title](nova://thread/<thread_id>)` references.",
		objSchema(map[string]any{}),
		s.handleCrewList,
	)

	s.registerTool(
		"crew_spawn",
		"Start a crew thread. Only the user can select an existing InstaBox VM for sharing. Report quota failures without retrying locally. InstaBox, Boat and Docker give each crew a new VM, cloned from the project's Git remote, so push the branch it needs first. Without a sandbox account on the hub it runs on your machine, in its own worktree. Crew never run on the Captain's own VM. The reply says where the thread runs (`place`). A thread on another machine may still be `starting`: the reply has its final ID, you are told if the start fails, and its reports arrive as usual. Its results come to the thread that starts it; the Captain gets them if that thread is gone or stopped, and always for `kind` `thread` or `side_thread`. `thread.link` (`nova://thread/<thread_id>`) is for clickable Markdown references.",
		objSchema(map[string]any{
			"title":           strSchema("Title for the spawned crew/child thread."),
			"prompt":          strSchema("Optional initial prompt to immediately send to the spawned thread via message.send."),
			"initialPrompt":   strSchema("Alias for prompt."),
			"attachments":     strArraySchema("Files to attach to the prompt: paths inside the workspace, at most 63 MB each. They are copied to the machine that the thread runs on. If one can't be, the call or the start fails."),
			"kind":            enumSchema("string", "Spawned thread kind. Defaults to 'subagent'.", "subagent", "thread", "side_thread"),
			"project_id":      strSchema("Project ID. Defaults to the current thread's project."),
			"projectId":       strSchema("Alias for project_id."),
			"share_with":      strSchema("ID of a crew thread of the same Captain, to run on its machine instead of a new VM. With worktree 'checkout' the new thread works in that thread's folder, for example to review uncommitted files. Crew may name themselves."),
			"shareWith":       strSchema("Alias for share_with."),
			"host_id":         strSchema("ID or unique name of a machine connected to the hub, from host_list ('local' is the hub's own). A machine that wasn't made for crew needs the project there already, unless worktree is 'scratch'. Or 'cloud:boat', 'cloud:docker' or 'cloud:instabox' for a new VM of that provider. Not together with share_with."),
			"hostId":          strSchema("Alias for host_id."),
			"provider_id":     strSchema("Optional provider ID override (e.g. 'claude', 'codex')."),
			"providerId":      strSchema("Alias for provider_id."),
			"model_id":        strSchema("Optional model ID override."),
			"modelId":         strSchema("Alias for model_id."),
			"effort":          strSchema("Optional reasoning effort override."),
			"permission_mode": enumSchema("string", "Optional permission mode override.", "supervised", "auto_edit", "full_access", "plan"),
			"permissionMode":  enumSchema("string", "Alias for permission_mode.", "supervised", "auto_edit", "full_access", "plan"),
			"worktree":        enumSchema("string", "Folder to work in. 'worktree' is a new Git worktree with a branch of its own, 'checkout' the clone on a new VM or the folder of the share_with thread, 'scratch' an empty folder. InstaBox requires a separate Git worktree. Other new VMs default to the clone.", "worktree", "checkout", "scratch"),
			"worktreeMode":    enumSchema("string", "Alias for worktree.", "worktree", "checkout", "scratch"),
			"placement":       enumSchema("string", "Only without a Captain, for kind 'subagent': as in subagent_create.", "shared", "fresh"),
			"stack_on":        strSchema("Only without a Captain, for kind 'subagent': as in subagent_create."),
			"stackOn":         strSchema("Alias for stack_on."),
			"base_branch":     strSchema("Git branch to start from. For another machine it has to be on the Git remote."),
			"baseBranch":      strSchema("Alias for base_branch."),
		}, "title"),
		s.handleCrewSpawn,
	)

	s.registerTool(
		"crew_message",
		"Send a message or in-flight steer to an existing crew/child thread owned by the current Captain/thread.",
		objSchema(map[string]any{
			"thread_id":       strSchema("Target crew thread ID."),
			"threadId":        strSchema("Alias for thread_id."),
			"text":            strSchema("Message or steering instruction to send."),
			"attachments":     strArraySchema("Files to attach: paths inside the workspace, at most 63 MB each. They are copied to the machine that the thread runs on. If one can't be, the call or the start fails."),
			"delivery":        enumSchema("string", "Delivery mode when the crew thread is busy. Defaults to 'auto'.", "auto", "queue", "steer", "interrupt"),
			"provider_id":     strSchema("Optional provider ID override."),
			"providerId":      strSchema("Alias for provider_id."),
			"model_id":        strSchema("Optional model ID override."),
			"modelId":         strSchema("Alias for model_id."),
			"effort":          strSchema("Optional reasoning effort override."),
			"permission_mode": enumSchema("string", "Optional permission mode override.", "supervised", "auto_edit", "full_access", "plan"),
			"permissionMode":  enumSchema("string", "Alias for permission_mode.", "supervised", "auto_edit", "full_access", "plan"),
		}, "thread_id", "text"),
		s.handleCrewMessage,
	)

	s.registerTool(
		"crew_read",
		"Read recent messages and current live status of a crew/child thread owned by the current Captain/thread. `unreadNews` has its reports and results that you haven't read yet; they won't come to you again.",
		objSchema(map[string]any{
			"thread_id": strSchema("Target crew thread ID."),
			"threadId":  strSchema("Alias for thread_id."),
			"limit":     intRangeSchema("Maximum number of messages to return (default 20, max 200).", 1, 200),
			"before_id": strSchema("Optional pagination cursor message ID."),
			"beforeId":  strSchema("Alias for before_id."),
		}, "thread_id"),
		s.handleCrewRead,
	)

	s.registerTool(
		"crew_wait",
		"Wait until specified crew thread(s) (or all crew threads if omitted) settle, report or need attention, returning final status, latest assistant message and, in `unreadNews`, their reports and results that you haven't read yet; those won't come to you again.",
		objSchema(map[string]any{
			"thread_ids":      strArraySchema("Crew thread IDs to wait on. Omit to wait on all crew/child threads under the current Captain/thread."),
			"threadIds":       strArraySchema("Alias for thread_ids."),
			"thread_id":       strSchema("Convenience single crew thread ID to wait on."),
			"threadId":        strSchema("Alias for thread_id."),
			"timeout_seconds": intRangeSchema("Maximum seconds to wait (default 120, max 600).", 1, maxCrewWaitTimeout),
			"timeoutSeconds":  intRangeSchema("Alias for timeout_seconds.", 1, maxCrewWaitTimeout),
			"wait_all":        boolSchema("Wait until all specified crew threads settle/need attention (default true). Set false to return as soon as any thread settles."),
			"waitAll":         boolSchema("Alias for wait_all."),
		}),
		s.handleCrewWait,
	)

	s.registerTool(
		"crew_stop",
		"Stop an active run on a crew/child thread owned by the current Captain/thread.",
		objSchema(map[string]any{
			"thread_id": strSchema("Target crew thread ID to stop."),
			"threadId":  strSchema("Alias for thread_id."),
			"teardown":  boolSchema("When true, tear down the crew thread's provider subprocess; when false (default), stop only the active turn."),
		}, "thread_id"),
		s.handleCrewStop,
	)

	// --- Workspace ---
	s.registerTool(
		"ports_list",
		"List locally listening TCP ports associated with the current thread's workspace and terminals.",
		objSchema(map[string]any{
			"worktreePath": strSchema("Optional explicit worktree path. Defaults to the current thread's worktree."),
		}),
		s.handlePortsList,
	)

	s.registerTool(
		"skills_list",
		"List available Nova agent skills (SKILL.md) for the current project and global scope.",
		objSchema(map[string]any{
			"projectId": strSchema("Project ID filter. Defaults to the current project."),
			"scope":     strSchema("Optional scope filter (e.g. 'global', 'project', 'drive', 'catalog')."),
		}),
		s.handleSkillsList,
	)

	s.registerOrchestrationTools()
	s.registerPRAutopilotTools()
	s.registerReplyActionTools()
	s.registerMultiHostTools()
	s.registerSecretsTools()
	s.registerItemAndVisualTools()
	s.registerArtifactTools()
	s.registerProviderCapabilityTools()
	s.registerPoolTools()
}

// --- Memory handlers ---

func (s *Server) handleMemoryList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Scope            string `json:"scope"`
		ProjectID        string `json:"projectId"`
		Query            string `json:"query"`
		IncludeForgotten bool   `json:"includeForgotten"`
	}](raw)
	if err != nil {
		return nil, err
	}
	scope, err := parseMemoryScope(args.Scope, true)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	projectID := strings.TrimSpace(args.ProjectID)
	if projectID == "" && scope != protocol.MemoryScopeUser {
		projectID = s.projectID
	}
	return s.client.MemoryList(ctx, protocol.MemoryListParams{
		Scope:            scope,
		ProjectID:        projectID,
		Query:            strings.TrimSpace(args.Query),
		IncludeForgotten: args.IncludeForgotten,
	})
}

func (s *Server) handleMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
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
	return s.client.MemoryGet(ctx, id)
}

func (s *Server) handleMemorySave(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ID          string `json:"id"`
		Scope       string `json:"scope"`
		ProjectID   string `json:"projectId"`
		File        string `json:"file"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Body        string `json:"body"`
	}](raw)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}
	if strings.TrimSpace(args.Body) == "" {
		return nil, errInvalidArgs("body is required")
	}
	scope, err := parseMemoryScope(args.Scope, true)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	projectID := strings.TrimSpace(args.ProjectID)
	if scope == "" {
		if projectID != "" || s.projectID != "" {
			scope = protocol.MemoryScopeProject
		} else {
			scope = protocol.MemoryScopeUser
		}
	}
	if projectID == "" && scope != protocol.MemoryScopeUser {
		projectID = s.projectID
	}

	file := strings.TrimSpace(args.File)
	if file == "" {
		file = slugifyFilename(title) + ".md"
	}

	return s.client.MemorySave(ctx, protocol.MemorySaveParams{
		ID:             strings.TrimSpace(args.ID),
		Scope:          scope,
		ProjectID:      projectID,
		File:           file,
		Title:          title,
		Description:    strings.TrimSpace(args.Description),
		Body:           args.Body,
		SourceThreadID: s.threadID,
	})
}

func (s *Server) handleMemoryForget(ctx context.Context, raw json.RawMessage) (any, error) {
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
	return s.client.MemoryForget(ctx, id)
}

// --- Issue handlers ---

func (s *Server) handleIssueList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProjectID       string `json:"projectId"`
		CaptainID       string `json:"captainId"`
		StateID         string `json:"stateId"`
		LabelID         string `json:"labelId"`
		Priority        *int   `json:"priority"`
		Query           string `json:"query"`
		IncludeArchived bool   `json:"includeArchived"`
	}](raw)
	if err != nil {
		return nil, err
	}
	var priority *protocol.IssuePriority
	if args.Priority != nil {
		if *args.Priority < 0 || *args.Priority > 4 {
			return nil, errInvalidArgs("priority must be between 0 and 4")
		}
		p := protocol.IssuePriority(*args.Priority)
		priority = &p
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.IssueList(ctx, protocol.IssueListParams{
		ProjectID:       s.effectiveProjectID(args.ProjectID),
		CaptainID:       strings.TrimSpace(args.CaptainID),
		StateID:         strings.TrimSpace(args.StateID),
		LabelID:         strings.TrimSpace(args.LabelID),
		Priority:        priority,
		Query:           strings.TrimSpace(args.Query),
		IncludeArchived: args.IncludeArchived,
	})
}

func (s *Server) handleIssueCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Title       string   `json:"title"`
		Description string   `json:"description"`
		ProjectID   string   `json:"projectId"`
		CaptainID   string   `json:"captainId"`
		StateID     string   `json:"stateId"`
		Priority    int      `json:"priority"`
		Assignee    string   `json:"assignee"`
		LabelIDs    []string `json:"labelIds"`
	}](raw)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}
	if args.Priority < 0 || args.Priority > 4 {
		return nil, errInvalidArgs("priority must be between 0 and 4")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.IssueCreate(ctx, protocol.IssueCreateParams{
		ProjectID:   s.effectiveProjectID(args.ProjectID),
		CaptainID:   strings.TrimSpace(args.CaptainID),
		Title:       title,
		Description: args.Description,
		StateID:     strings.TrimSpace(args.StateID),
		Priority:    protocol.IssuePriority(args.Priority),
		Assignee:    strings.TrimSpace(args.Assignee),
		LabelIDs:    args.LabelIDs,
	})
}

func (s *Server) handleIssueUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ID              string   `json:"id"`
		Title           *string  `json:"title"`
		Description     *string  `json:"description"`
		StateID         *string  `json:"stateId"`
		Priority        *int     `json:"priority"`
		Assignee        *string  `json:"assignee"`
		LabelIDs        []string `json:"labelIds"`
		LinkedThreadIDs []string `json:"linkedThreadIds"`
		LinkedPRURLs    []string `json:"linkedPrUrls"`
		Unread          *bool    `json:"unread"`
	}](raw)
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, errInvalidArgs("id is required")
	}
	var priority *protocol.IssuePriority
	if args.Priority != nil {
		if *args.Priority < 0 || *args.Priority > 4 {
			return nil, errInvalidArgs("priority must be between 0 and 4")
		}
		p := protocol.IssuePriority(*args.Priority)
		priority = &p
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.IssueUpdate(ctx, protocol.IssueUpdateParams{
		ID:              id,
		Title:           args.Title,
		Description:     args.Description,
		StateID:         args.StateID,
		Priority:        priority,
		Assignee:        args.Assignee,
		LabelIDs:        args.LabelIDs,
		LinkedThreadIDs: args.LinkedThreadIDs,
		LinkedPRURLs:    args.LinkedPRURLs,
		Unread:          args.Unread,
	})
}

func (s *Server) handleIssueComment(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		IssueID string `json:"issueId"`
		Body    string `json:"body"`
		Author  string `json:"author"`
	}](raw)
	if err != nil {
		return nil, err
	}
	issueID := strings.TrimSpace(args.IssueID)
	if issueID == "" {
		return nil, errInvalidArgs("issueId is required")
	}
	if strings.TrimSpace(args.Body) == "" {
		return nil, errInvalidArgs("body is required")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	author := strings.TrimSpace(args.Author)
	if author == "" {
		author = "agent"
	}
	return s.client.IssueAddComment(ctx, protocol.IssueAddCommentParams{
		IssueID: issueID,
		Author:  author,
		Body:    args.Body,
	})
}

// --- Drive handlers ---

func (s *Server) currentCaptainInfo(ctx context.Context) (title string, isCaptain bool, err error) {
	if err := s.requireClient(); err != nil {
		return "", false, err
	}
	if s.threadID == "" {
		return "", false, nil
	}
	th, getErr := s.client.ThreadGet(ctx, s.threadID)
	if getErr == nil && th != nil {
		if strings.EqualFold(strings.TrimSpace(string(th.Kind)), string(protocol.ThreadKindCaptain)) {
			return strings.TrimSpace(th.Title), true, nil
		}
		return strings.TrimSpace(th.Title), false, nil
	}
	s.threadKindMu.Lock()
	tk := s.threadRole.kind
	s.threadKindMu.Unlock()
	if tk == protocol.ThreadKindCaptain {
		return "", true, nil
	}
	return "", false, getErr
}

func (s *Server) ensureCurrentCaptainDriveVolume(ctx context.Context) (protocol.DriveVolume, error) {
	if err := s.requireClient(); err != nil {
		return protocol.DriveVolume{}, err
	}
	threadID, err := s.requireThreadID()
	if err != nil {
		return protocol.DriveVolume{}, err
	}

	title := ""
	isCaptain := false
	th, getErr := s.client.ThreadGet(ctx, threadID)
	if getErr == nil && th != nil {
		if !strings.EqualFold(strings.TrimSpace(string(th.Kind)), string(protocol.ThreadKindCaptain)) {
			return protocol.DriveVolume{}, errors.New("current thread is not a Captain")
		}
		isCaptain = true
		title = strings.TrimSpace(th.Title)
	} else {
		// Fallback when ThreadGet fails: check configured thread kind and existing captain volumes.
		s.threadKindMu.Lock()
		isCaptain = s.threadRole.kind == protocol.ThreadKindCaptain
		s.threadKindMu.Unlock()
	}

	vols, listErr := s.client.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: threadID,
	})
	if listErr == nil && vols != nil && len(vols.Volumes) > 0 {
		return vols.Volumes[0], nil
	}
	if !isCaptain {
		if getErr != nil {
			return protocol.DriveVolume{}, getErr
		}
		return protocol.DriveVolume{}, errors.New("current thread is not a Captain")
	}

	name := firstNonEmptyStr(title, "Captain") + " Drive"
	created, err := s.client.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: threadID,
		Name:    name,
	})
	if err != nil {
		return protocol.DriveVolume{}, err
	}
	return *created, nil
}

func (s *Server) isCaptainVolumePlaceholder(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" {
		return true
	}
	if s.threadID != "" && v == s.threadID {
		return true
	}
	switch strings.ToLower(v) {
	case "captain", "default", "this":
		return true
	default:
		return false
	}
}

func isDriveVolumeNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "volume not found") || strings.Contains(msg, "not found")
}

func (s *Server) resolveDriveVolumeID(ctx context.Context, rawVolumeID string, autoCreate bool) (volumeID string, wasPlaceholder bool, err error) {
	raw := strings.TrimSpace(rawVolumeID)
	if !s.isCaptainVolumePlaceholder(raw) {
		return raw, false, nil
	}
	if s.threadID != "" {
		if autoCreate {
			if vol, cerr := s.ensureCurrentCaptainDriveVolume(ctx); cerr == nil && vol.ID != "" {
				return vol.ID, true, nil
			}
		} else {
			if vols, lerr := s.client.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
				Scope:   protocol.DriveScopeCaptain,
				ScopeID: s.threadID,
			}); lerr == nil && vols != nil && len(vols.Volumes) > 0 {
				return vols.Volumes[0].ID, true, nil
			}
			if vol, cerr := s.ensureCurrentCaptainDriveVolume(ctx); cerr == nil && vol.ID != "" {
				return vol.ID, true, nil
			}
		}
	}
	if raw == "" {
		return "", true, errInvalidArgs("volumeId is required")
	}
	return raw, true, nil
}

func (s *Server) handleDriveVolumes(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Scope        string `json:"scope"`
		ScopeID      string `json:"scopeId"`
		ScopeIDSnake string `json:"scope_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	scope, err := parseDriveScope(args.Scope)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	scopeID := firstNonEmptyStr(args.ScopeID, args.ScopeIDSnake)
	res, err := s.client.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
		Scope:   scope,
		ScopeID: scopeID,
	})
	if err != nil {
		return nil, err
	}
	if (scope == "" || scope == protocol.DriveScopeCaptain) && (scopeID == "" || scopeID == s.threadID) && s.threadID != "" {
		hasCaptainVol := false
		for _, v := range res.Volumes {
			if v.Scope == protocol.DriveScopeCaptain && v.ScopeID == s.threadID {
				hasCaptainVol = true
				break
			}
		}
		if !hasCaptainVol {
			if vol, cerr := s.ensureCurrentCaptainDriveVolume(ctx); cerr == nil && vol.ID != "" {
				res.Volumes = append(res.Volumes, vol)
			}
		}
	}
	return res, nil
}

func (s *Server) handleDriveCreateVolume(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Scope        string `json:"scope"`
		ScopeID      string `json:"scopeId"`
		ScopeIDSnake string `json:"scope_id"`
		Name         string `json:"name"`
	}](raw)
	if err != nil {
		return nil, err
	}
	scope, err := parseDriveScope(args.Scope)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	if scope == "" {
		if _, isCap, _ := s.currentCaptainInfo(ctx); isCap {
			scope = protocol.DriveScopeCaptain
		} else if s.projectID != "" {
			scope = protocol.DriveScopeProject
		} else {
			scope = protocol.DriveScopeUser
		}
	}
	scopeID := firstNonEmptyStr(args.ScopeID, args.ScopeIDSnake)
	if scopeID == "" {
		switch scope {
		case protocol.DriveScopeCaptain, protocol.DriveScopeThread:
			scopeID = s.threadID
		case protocol.DriveScopeProject:
			scopeID = s.projectID
		}
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		switch scope {
		case protocol.DriveScopeCaptain:
			title := ""
			if scopeID != "" {
				if th, gerr := s.client.ThreadGet(ctx, scopeID); gerr == nil && th != nil {
					title = strings.TrimSpace(th.Title)
				}
			}
			name = firstNonEmptyStr(title, "Captain") + " Drive"
		case protocol.DriveScopeProject:
			name = "Project Drive"
		case protocol.DriveScopeAutomation:
			name = "Automation Drive"
		case protocol.DriveScopeThread:
			name = "Thread Drive"
		default:
			name = "User Drive"
		}
	}
	return s.client.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   scope,
		ScopeID: scopeID,
		Name:    name,
	})
}

func (s *Server) handleDriveTree(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		VolumeID      string `json:"volumeId"`
		VolumeIDSnake string `json:"volume_id"`
		Prefix        string `json:"prefix"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	rawVolID := firstNonEmptyStr(args.VolumeID, args.VolumeIDSnake)
	volumeID, _, err := s.resolveDriveVolumeID(ctx, rawVolID, false)
	if err != nil {
		return nil, err
	}
	return s.client.DriveTree(ctx, protocol.DriveTreeParams{
		VolumeID: volumeID,
		Prefix:   strings.TrimSpace(args.Prefix),
	})
}

func (s *Server) handleDriveRead(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		VolumeID      string `json:"volumeId"`
		VolumeIDSnake string `json:"volume_id"`
		Path          string `json:"path"`
		Version       int    `json:"version"`
	}](raw)
	if err != nil {
		return nil, err
	}
	path := strings.TrimSpace(args.Path)
	if path == "" {
		return nil, errInvalidArgs("path is required")
	}
	if args.Version < 0 {
		return nil, errInvalidArgs("version must be >= 0")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	rawVolID := firstNonEmptyStr(args.VolumeID, args.VolumeIDSnake)
	volumeID, _, err := s.resolveDriveVolumeID(ctx, rawVolID, false)
	if err != nil {
		return nil, err
	}
	return s.client.DriveRead(ctx, protocol.DriveReadParams{
		VolumeID: volumeID,
		Path:     path,
		Version:  args.Version,
	})
}

func (s *Server) handleDriveWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		VolumeID      string  `json:"volumeId"`
		VolumeIDSnake string  `json:"volume_id"`
		Path          string  `json:"path"`
		Content       *string `json:"content"`
		Message       string  `json:"message"`
	}](raw)
	if err != nil {
		return nil, err
	}
	path := strings.TrimSpace(args.Path)
	if path == "" {
		return nil, errInvalidArgs("path is required")
	}
	if args.Content == nil {
		return nil, errInvalidArgs("content is required")
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	rawVolID := firstNonEmptyStr(args.VolumeID, args.VolumeIDSnake)
	volumeID, wasPlaceholder, err := s.resolveDriveVolumeID(ctx, rawVolID, true)
	if err != nil {
		return nil, err
	}
	// A crew member cannot bypass its read-only captain/ checkout by
	// passing the parent volume ID directly to drive_write.
	if s.threadID != "" && !wasPlaceholder {
		current, err := s.client.ThreadGet(ctx, s.threadID)
		if err != nil {
			return nil, err
		}
		if current.CaptainID != "" && current.CaptainID != current.ID {
			vols, err := s.client.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
				Scope: protocol.DriveScopeCaptain, ScopeID: current.CaptainID,
			})
			if err != nil {
				return nil, err
			}
			for _, vol := range vols.Volumes {
				if vol.ID == volumeID {
					return nil, errors.New("Captain Drive is read-only for crew")
				}
			}
		}
	}
	msg := strings.TrimSpace(args.Message)
	res, err := s.client.DriveWrite(ctx, protocol.DriveWriteParams{
		VolumeID: volumeID,
		Path:     path,
		Content:  *args.Content,
		Message:  msg,
	})
	if err != nil && isDriveVolumeNotFoundError(err) && s.threadID != "" {
		shouldRetry := wasPlaceholder || strings.Contains(strings.ToLower(rawVolID), "captain")
		if !shouldRetry {
			if _, isCap, _ := s.currentCaptainInfo(ctx); isCap {
				if vols, lerr := s.client.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
					Scope:   protocol.DriveScopeCaptain,
					ScopeID: s.threadID,
				}); lerr == nil && vols != nil && len(vols.Volumes) == 0 {
					shouldRetry = true
				}
			}
		}
		if shouldRetry {
			if vol, cerr := s.ensureCurrentCaptainDriveVolume(ctx); cerr == nil && vol.ID != "" && vol.ID != volumeID {
				return s.client.DriveWrite(ctx, protocol.DriveWriteParams{
					VolumeID: vol.ID,
					Path:     path,
					Content:  *args.Content,
					Message:  msg,
				})
			}
		}
	}
	return res, err
}

// --- Todos & Thread handlers ---

type todosResponse struct {
	ThreadID string              `json:"threadId"`
	Todos    []protocol.TodoItem `json:"todos"`
}

func (s *Server) handleTodosGet(ctx context.Context, _ json.RawMessage) (any, error) {
	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	th, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, err
	}
	todos := th.Todos
	if todos == nil {
		todos = []protocol.TodoItem{}
	}
	return todosResponse{
		ThreadID: th.ID,
		Todos:    todos,
	}, nil
}

func (s *Server) handleTodosSet(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Todos *[]protocol.TodoItem `json:"todos"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Todos == nil {
		return nil, errInvalidArgs("todos array is required")
	}
	items := make([]protocol.TodoItem, len(*args.Todos))
	for i, item := range *args.Todos {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			return nil, errInvalidArgs("todos[%d].title is required", i)
		}
		status := strings.TrimSpace(item.Status)
		if status == "" {
			status = "pending"
		}
		switch status {
		case "pending", "in_progress", "completed", "canceled":
		default:
			return nil, errInvalidArgs("todos[%d].status %q must be one of pending, in_progress, completed, canceled", i, status)
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("todo-%d", i+1)
		}
		items[i] = protocol.TodoItem{
			ID:     id,
			Title:  title,
			Status: status,
		}
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	updated, err := s.client.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:    threadID,
		Todos: &items,
	})
	if err != nil {
		return nil, err
	}
	todos := updated.Todos
	if todos == nil {
		todos = []protocol.TodoItem{}
	}
	return todosResponse{
		ThreadID: updated.ID,
		Todos:    todos,
	}, nil
}

// --- Captains / Crew & Subagents handlers ---

type crewThreadSummary struct {
	ID             string                `json:"id"`
	Link           string                `json:"link,omitempty"`
	HostID         string                `json:"hostId,omitempty"`
	Code           string                `json:"code,omitempty"`
	Kind           protocol.ThreadKind   `json:"kind"`
	Title          string                `json:"title"`
	Status         protocol.ThreadStatus `json:"status"`
	ActiveRunID    string                `json:"activeRunId,omitempty"`
	ProjectID      string                `json:"projectId,omitempty"`
	ParentThreadID string                `json:"parentThreadId,omitempty"`
	CaptainID      string                `json:"captainId,omitempty"`
	ProviderID     string                `json:"providerId,omitempty"`
	ModelID        string                `json:"modelId,omitempty"`
	Branch         string                `json:"branch,omitempty"`
	WorktreePath   string                `json:"worktreePath,omitempty"`
	WorktreeMode   string                `json:"worktreeMode,omitempty"`
	Place          string                `json:"place,omitempty"`
	LastError      string                `json:"lastError,omitempty"`
	UnreadCount    int                   `json:"unreadCount"`
	NeedsAttention bool                  `json:"needsAttention"`
	Settled        bool                  `json:"settled"`
	UpdatedAt      time.Time             `json:"updatedAt"`
}

func threadDeepLink(threadID string) string {
	id := strings.TrimSpace(threadID)
	if id == "" {
		return ""
	}
	return "nova://thread/" + id
}

func summarizeCrewThread(th protocol.Thread) crewThreadSummary {
	place := ""
	if th.CrewPlace != nil {
		place = th.CrewPlace.String()
	}
	return crewThreadSummary{
		ID:             th.ID,
		Link:           threadDeepLink(th.ID),
		HostID:         th.HostID,
		Code:           th.Code,
		Kind:           th.Kind,
		Title:          th.Title,
		Status:         th.Status,
		ActiveRunID:    th.ActiveRunID,
		ProjectID:      th.ProjectID,
		ParentThreadID: th.ParentThreadID,
		CaptainID:      th.CaptainID,
		ProviderID:     th.ProviderID,
		ModelID:        th.ModelID,
		Branch:         th.Branch,
		WorktreePath:   th.WorktreePath,
		WorktreeMode:   th.WorktreeMode,
		Place:          place,
		LastError:      th.LastError,
		UnreadCount:    th.UnreadCount,
		NeedsAttention: th.NeedsAttention,
		Settled:        th.Settled,
		UpdatedAt:      th.UpdatedAt,
	}
}

type crewListResponse struct {
	ThreadID  string              `json:"threadId"`
	CaptainID string              `json:"captainId,omitempty"`
	Crew      []crewThreadSummary `json:"crew"`
}

func (s *Server) currentCaptainID(current *protocol.Thread) string {
	if current == nil {
		return ""
	}
	if current.Kind == protocol.ThreadKindCaptain {
		return current.ID
	}
	return current.CaptainID
}

// crewChildren returns the crew that current, a Captain or crew, has started:
// those on its own machine, and those elsewhere, which only the crew list has.
func (s *Server) crewChildren(ctx context.Context, current *protocol.Thread) (here, elsewhere []protocol.Thread, err error) {
	children, err := s.client.ThreadChildren(ctx, current.ID)
	if err != nil {
		return nil, nil, err
	}
	crew, err := s.client.CaptainCrewList(ctx, s.currentCaptainID(current))
	if err != nil {
		return nil, nil, err
	}
	if children != nil {
		here = children.Children
	}
	if crew != nil {
		for _, th := range crew.Threads {
			if th.ParentThreadID == current.ID && !slices.ContainsFunc(here, func(c protocol.Thread) bool { return c.ID == th.ID }) {
				elsewhere = append(elsewhere, th)
			}
		}
	}
	return here, elsewhere, nil
}

func (s *Server) collectOwnedCrew(ctx context.Context) (*protocol.Thread, string, []protocol.Thread, error) {
	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, "", nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, "", nil, err
	}
	current, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, "", nil, err
	}
	captainID := s.currentCaptainID(current)

	seen := make(map[string]bool)
	var merged []protocol.Thread
	add := func(items []protocol.Thread) {
		for _, th := range items {
			if th.ID == "" || th.ID == current.ID || seen[th.ID] {
				continue
			}
			seen[th.ID] = true
			merged = append(merged, th)
		}
	}

	if captainID != "" {
		crewRes, err := s.client.CaptainCrewList(ctx, captainID)
		if err != nil {
			return nil, "", nil, err
		}
		if crewRes != nil {
			add(crewRes.Threads)
		}
	}

	childrenRes, err := s.client.ThreadChildren(ctx, threadID)
	if err != nil {
		return nil, "", nil, err
	}
	if childrenRes != nil {
		add(childrenRes.Children)
	}
	return current, captainID, merged, nil
}

func (s *Server) verifyCrewThreadOwnedWithCurrent(ctx context.Context, targetID string) (*protocol.Thread, *protocol.Thread, error) {
	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, nil, err
	}
	current, err := s.client.ThreadGet(ctx, threadID)
	if err != nil {
		return nil, nil, err
	}
	target, err := s.client.ThreadGet(ctx, targetID)
	if err != nil {
		return nil, nil, err
	}
	captainID := s.currentCaptainID(current)
	owned := target.ParentThreadID == current.ID || (captainID != "" && target.CaptainID == captainID && target.ID != current.ID)
	if !owned {
		return nil, nil, fmt.Errorf("thread %q is not a crew or child thread owned by %q", targetID, current.ID)
	}
	return current, target, nil
}

func (s *Server) verifyCrewThreadOwned(ctx context.Context, targetID string) (*protocol.Thread, error) {
	_, target, err := s.verifyCrewThreadOwnedWithCurrent(ctx, targetID)
	return target, err
}

func isCrewThreadRunning(th *protocol.Thread) bool {
	if th == nil {
		return false
	}
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
		return false
	}
	switch th.Status {
	case protocol.ThreadStatusWorking, protocol.ThreadStatusBackground, protocol.ThreadStatus("running"), protocol.ThreadStatus("starting"):
		return true
	case protocol.ThreadStatusIdle, protocol.ThreadStatusError:
		return false
	default:
		return th.ActiveRunID != ""
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (s *Server) handleCrewList(ctx context.Context, _ json.RawMessage) (any, error) {
	current, captainID, threads, err := s.collectOwnedCrew(ctx)
	if err != nil {
		return nil, err
	}
	crew := make([]crewThreadSummary, 0, len(threads))
	for _, th := range threads {
		crew = append(crew, summarizeCrewThread(th))
	}
	return crewListResponse{
		ThreadID:  current.ID,
		CaptainID: captainID,
		Crew:      crew,
	}, nil
}

// Flush synchronously before dispatch. A missing workspace or an older daemon
// must not prevent delegation.
func (s *Server) flushCaptainDrive(ctx context.Context, current *protocol.Thread) {
	if current.Kind == protocol.ThreadKindCaptain {
		if _, err := s.client.DriveSyncMount(ctx, protocol.DriveSyncMountParams{ThreadID: current.ID, Action: "flush"}); err != nil {
			log.Printf("mcp: flush Captain Drive for %s: %v", current.ID, err)
		}
	}
}

type crewSpawnResponse struct {
	Thread  crewThreadSummary `json:"thread"`
	Started bool              `json:"started"`
	RunID   string            `json:"runId,omitempty"`
	// Where the thread runs, and whether it is still being set up there.
	Place    string `json:"place,omitempty"`
	Starting bool   `json:"starting,omitempty"`
}

func (s *Server) handleCrewSpawn(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.spawnCrew(ctx, raw, false)
}

// spawnCrew starts a thread. With needOnline it refuses a machine that is
// away. Otherwise the hub tries to connect to it when it is for crew.
func (s *Server) spawnCrew(ctx context.Context, raw json.RawMessage, needOnline bool) (any, error) {
	args, err := decodeToolArgs[struct {
		Title          string   `json:"title"`
		Prompt         string   `json:"prompt"`
		InitialPrompt  string   `json:"initialPrompt"`
		Attachments    []string `json:"attachments"`
		Kind           string   `json:"kind"`
		ProjectIDSnake string   `json:"project_id"`
		ProjectID      string   `json:"projectId"`
		HostIDSnake    string   `json:"host_id"`
		HostID         string   `json:"hostId"`
		ShareWithSnake string   `json:"share_with"`
		ShareWith      string   `json:"shareWith"`
		ProviderSnake  string   `json:"provider_id"`
		ProviderID     string   `json:"providerId"`
		ModelSnake     string   `json:"model_id"`
		ModelID        string   `json:"modelId"`
		Effort         string   `json:"effort"`
		PermSnake      string   `json:"permission_mode"`
		PermissionMode string   `json:"permissionMode"`
		Worktree       string   `json:"worktree"`
		WorktreeMode   string   `json:"worktreeMode"`
		BaseBranchSnk  string   `json:"base_branch"`
		BaseBranch     string   `json:"baseBranch"`
	}](raw)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}

	kind := protocol.ThreadKindSubagent
	if rawKind := strings.TrimSpace(args.Kind); rawKind != "" {
		switch protocol.ThreadKind(rawKind) {
		case protocol.ThreadKindSubagent, protocol.ThreadKindThread, protocol.ThreadKindSideThread:
			kind = protocol.ThreadKind(rawKind)
		default:
			return nil, errInvalidArgs("kind %q must be one of subagent, thread, side_thread", rawKind)
		}
	}

	worktreeMode := firstNonEmptyStr(args.Worktree, args.WorktreeMode)
	if worktreeMode != "" && worktreeMode != "worktree" && worktreeMode != "checkout" && worktreeMode != "scratch" {
		return nil, errInvalidArgs("worktree %q must be one of worktree, checkout, scratch", worktreeMode)
	}

	permMode := protocol.PermissionMode(firstNonEmptyStr(args.PermSnake, args.PermissionMode))
	if permMode != "" {
		switch permMode {
		case protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess, protocol.PermissionPlan:
		default:
			return nil, errInvalidArgs("permission_mode %q is invalid", permMode)
		}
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

	if err := enforcePermissionCeiling(current.PermissionMode, permMode); err != nil {
		return nil, err
	}

	requestedHost := firstNonEmptyStr(args.HostIDSnake, args.HostID)
	captainID := s.currentCaptainID(current)
	if _, isNew := protocol.ParseCloudProviderHostID(requestedHost); requestedHost != "" && !isNew {
		machine, err := s.findHost(ctx, requestedHost, captainID != "")
		if err != nil {
			return nil, err
		}
		if needOnline || captainID == "" {
			if err := checkReachable(*machine); err != nil {
				return nil, err
			}
		}
		requestedHost = machine.ID
	}
	prompt := firstNonEmptyStr(args.Prompt, args.InitialPrompt)
	providerID := firstNonEmptyStr(args.ProviderSnake, args.ProviderID, current.ProviderID)
	modelID := firstNonEmptyStr(args.ModelSnake, args.ModelID)
	if modelID == "" && providerID == current.ProviderID {
		modelID = current.ModelID
	}

	if len(args.Attachments) > 0 && (captainID == "" || prompt == "") {
		return nil, errInvalidArgs("attachments go with the prompt of a Captain's crew")
	}
	if captainID != "" {
		attachments, err := s.uploadFiles(ctx, args.Attachments)
		if err != nil {
			return nil, err
		}
		s.flushCaptainDrive(ctx, current)
		res, err := s.client.CaptainCrewStart(ctx, protocol.CrewStartParams{
			ID:             "crew_" + uuid.NewString(),
			CaptainID:      captainID,
			ParentThreadID: current.ID,
			Kind:           kind,
			Title:          title,
			Prompt:         prompt,
			AttachmentIDs:  attachments,
			ProjectID:      firstNonEmptyStr(args.ProjectIDSnake, args.ProjectID),
			ProviderID:     providerID,
			ModelID:        modelID,
			Effort:         protocol.ReasoningEffort(firstNonEmptyStr(args.Effort, string(current.Effort))),
			PermissionMode: protocol.PermissionMode(firstNonEmptyStr(string(permMode), string(current.PermissionMode))),
			WorktreeMode:   worktreeMode,
			BaseBranch:     firstNonEmptyStr(args.BaseBranchSnk, args.BaseBranch),
			ShareWith:      firstNonEmptyStr(args.ShareWithSnake, args.ShareWith),
			HostID:         requestedHost,
		})
		if err != nil {
			return nil, err
		}
		return crewSpawnResponse{
			Thread:   summarizeCrewThread(res.Thread),
			Started:  prompt != "" && !res.Starting,
			RunID:    res.RunID,
			Place:    res.Place.String(),
			Starting: res.Starting,
		}, nil
	}
	if kind == protocol.ThreadKindSubagent {
		return s.subagentHandler("create")(ctx, raw)
	}
	// A thread without a Captain starts one beside it.
	targetHostID, sameHost := current.HostID, true
	if requestedHost != "" {
		targetHostID = requestedHost
		sameHost = isSameHost(current.HostID, protocol.Host{ID: requestedHost})
	}
	projectID := s.effectiveProjectID(firstNonEmptyStr(args.ProjectIDSnake, args.ProjectID))
	if projectID == "" {
		projectID = current.ProjectID
	}
	effort := protocol.ReasoningEffort(firstNonEmptyStr(args.Effort, string(current.Effort)))
	if permMode == "" {
		permMode = current.PermissionMode
	}

	createParams := protocol.ThreadCreateParams{
		HostID:         targetHostID,
		Kind:           kind,
		ProjectID:      projectID,
		ParentThreadID: current.ID,
		Title:          title,
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         effort,
		PermissionMode: permMode,
		WorktreeMode:   worktreeMode,
		BaseBranch:     firstNonEmptyStr(args.BaseBranchSnk, args.BaseBranch),
	}
	if kind == protocol.ThreadKindSideThread && sameHost && worktreeMode == "" && current.WorktreePath != "" {
		createParams.WorktreePath = current.WorktreePath
		createParams.WorktreeMode = current.WorktreeMode
	}

	s.flushCaptainDrive(ctx, current)
	created, err := s.client.ThreadCreate(ctx, createParams)
	if err != nil {
		return nil, err
	}
	started := false
	runID := ""
	if prompt != "" && created != nil && created.ID != "" {
		sendRes, err := s.client.MessageSend(ctx, protocol.MessageSendParams{
			ThreadID:       created.ID,
			Text:           prompt,
			ProviderID:     providerID,
			ModelID:        modelID,
			Effort:         effort,
			PermissionMode: permMode,
		})
		if err != nil {
			return nil, err
		}
		started = true
		if sendRes != nil && sendRes.Run != nil {
			runID = sendRes.Run.ID
		}
		if fresh, ferr := s.client.ThreadGet(ctx, created.ID); ferr == nil && fresh != nil {
			created = fresh
		}
	}

	return crewSpawnResponse{
		Thread:  summarizeCrewThread(*created),
		Started: started,
		RunID:   runID,
	}, nil
}

// uploadFiles stores files of the workspace as attachments on this thread's own
// daemon, which passes them on.
func (s *Server) uploadFiles(ctx context.Context, paths []string) ([]string, error) {
	var ids []string
	for _, path := range paths {
		data, realPath, err := s.readWorkspaceFile(ctx, path, protocol.MaxAttachmentBytes-(1<<20), "attachment") // The upload adds to it.
		if err != nil {
			return nil, err
		}
		name := filepath.Base(realPath)
		att, err := s.client.UploadAttachment(ctx, s.threadID, name, mime.TypeByExtension(filepath.Ext(name)), bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("attach %s: %w", path, err)
		}
		ids = append(ids, att.ID)
	}
	return ids, nil
}

func (s *Server) handleCrewMessage(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake  string   `json:"thread_id"`
		ThreadID       string   `json:"threadId"`
		Text           string   `json:"text"`
		Attachments    []string `json:"attachments"`
		Delivery       string   `json:"delivery"`
		ProviderSnake  string   `json:"provider_id"`
		ProviderID     string   `json:"providerId"`
		ModelSnake     string   `json:"model_id"`
		ModelID        string   `json:"modelId"`
		Effort         string   `json:"effort"`
		PermSnake      string   `json:"permission_mode"`
		PermissionMode string   `json:"permissionMode"`
	}](raw)
	if err != nil {
		return nil, err
	}

	targetID := firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID)
	if targetID == "" {
		return nil, errInvalidArgs("thread_id is required")
	}
	if strings.TrimSpace(args.Text) == "" {
		return nil, errInvalidArgs("text is required")
	}

	delivery := strings.ToLower(strings.TrimSpace(args.Delivery))
	if delivery != "" && delivery != "auto" && delivery != "queue" && delivery != "steer" && delivery != "interrupt" {
		return nil, errInvalidArgs("delivery %q must be one of auto, queue, steer, interrupt", delivery)
	}

	permMode := protocol.PermissionMode(firstNonEmptyStr(args.PermSnake, args.PermissionMode))
	if permMode != "" {
		switch permMode {
		case protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess, protocol.PermissionPlan:
		default:
			return nil, errInvalidArgs("permission_mode %q is invalid", permMode)
		}
	}

	current, _, err := s.verifyCrewThreadOwnedWithCurrent(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if err := enforcePermissionCeiling(current.PermissionMode, permMode); err != nil {
		return nil, err
	}

	attachments, err := s.uploadFiles(ctx, args.Attachments)
	if err != nil {
		return nil, err
	}
	s.flushCaptainDrive(ctx, current)
	res, err := s.client.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:       targetID,
		Text:           args.Text,
		AttachmentIDs:  attachments,
		Delivery:       delivery,
		ProviderID:     firstNonEmptyStr(args.ProviderSnake, args.ProviderID),
		ModelID:        firstNonEmptyStr(args.ModelSnake, args.ModelID),
		Effort:         protocol.ReasoningEffort(strings.TrimSpace(args.Effort)),
		PermissionMode: permMode,
	})
	if err != nil {
		return nil, err
	}
	out := crewMessageResponse{MessageSendResult: *res}
	if res.Queued != nil && res.Queued.Mode == protocol.QueuedMessageModeWaiting {
		out.Note = "Kept until the thread's machine is awake. Don't send it again: you are told if it can't be delivered."
	}
	return out, nil
}

type crewMessageResponse struct {
	Note string `json:"note,omitempty"`
	protocol.MessageSendResult
}

type crewReadResponse struct {
	News []protocol.CrewNews `json:"unreadNews,omitempty"` // First, so that a long chat doesn't cut it off.

	Thread   crewThreadSummary         `json:"thread"`
	Messages []protocol.Message        `json:"messages"`
	Requests []protocol.RuntimeRequest `json:"requests,omitempty"`
	HasMore  bool                      `json:"hasMore"`
	HighSeq  int64                     `json:"highSeq"`
}

func (s *Server) handleCrewRead(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake string `json:"thread_id"`
		ThreadID      string `json:"threadId"`
		Limit         int    `json:"limit"`
		BeforeSnake   string `json:"before_id"`
		BeforeID      string `json:"beforeId"`
	}](raw)
	if err != nil {
		return nil, err
	}

	targetID := firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID)
	if targetID == "" {
		return nil, errInvalidArgs("thread_id is required")
	}
	limit := args.Limit
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 200 {
		return nil, errInvalidArgs("limit must be between 1 and 200")
	}

	target, err := s.verifyCrewThreadOwned(ctx, targetID)
	if err != nil {
		return nil, err
	}

	msgRes, err := s.client.MessageList(ctx, protocol.MessageListParams{
		ThreadID: targetID,
		BeforeID: firstNonEmptyStr(args.BeforeSnake, args.BeforeID),
		Limit:    limit,
	})
	if err != nil {
		return nil, err
	}

	msgs := []protocol.Message{}
	var reqs []protocol.RuntimeRequest
	var hasMore bool
	var highSeq int64
	if msgRes != nil {
		if msgRes.Messages != nil {
			msgs = msgRes.Messages
		}
		reqs = msgRes.Requests
		for i := range reqs {
			reqs[i].Files = nil // For the user, who decides.
		}
		hasMore = msgRes.HasMore
		highSeq = msgRes.HighSeq
	}
	return crewReadResponse{
		News:     s.unreadNews(ctx, time.Time{}, targetID),
		Thread:   summarizeCrewThread(*target),
		Messages: msgs,
		Requests: reqs,
		HasMore:  hasMore,
		HighSeq:  highSeq,
	}, nil
}

type crewWaitEntry struct {
	Thread                 crewThreadSummary `json:"thread"`
	Settled                bool              `json:"settled"`
	NeedsAttention         bool              `json:"needsAttention"`
	LatestAssistantMessage string            `json:"latestAssistantMessage,omitempty"`
	LatestMessageID        string            `json:"latestMessageId,omitempty"`
	LatestMessageStatus    string            `json:"latestMessageStatus,omitempty"`
	PendingRequests        int               `json:"pendingRequests,omitempty"`
}

type crewWaitResponse struct {
	News []protocol.CrewNews `json:"unreadNews,omitempty"`

	TimedOut  bool            `json:"timedOut"`
	ElapsedMs int64           `json:"elapsedMs"`
	Threads   []crewWaitEntry `json:"threads"`
}

func (s *Server) handleCrewWait(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDsSnake []string `json:"thread_ids"`
		ThreadIDs      []string `json:"threadIds"`
		ThreadIDSnake  string   `json:"thread_id"`
		ThreadID       string   `json:"threadId"`
		TimeoutSnake   *int     `json:"timeout_seconds"`
		TimeoutSeconds *int     `json:"timeoutSeconds"`
		WaitAllSnake   *bool    `json:"wait_all"`
		WaitAll        *bool    `json:"waitAll"`
	}](raw)
	if err != nil {
		return nil, err
	}

	timeoutSec := defaultCrewWaitTimeout
	if args.TimeoutSnake != nil {
		timeoutSec = *args.TimeoutSnake
	} else if args.TimeoutSeconds != nil {
		timeoutSec = *args.TimeoutSeconds
	}
	if timeoutSec < 1 || timeoutSec > maxCrewWaitTimeout {
		return nil, errInvalidArgs("timeout_seconds must be between 1 and %d", maxCrewWaitTimeout)
	}

	waitAll := true
	if args.WaitAllSnake != nil {
		waitAll = *args.WaitAllSnake
	} else if args.WaitAll != nil {
		waitAll = *args.WaitAll
	}

	// Collect explicit target IDs (deduplicated) or default to all owned crew threads.
	var targetIDs []string
	seenID := make(map[string]bool)
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seenID[id] {
			seenID[id] = true
			targetIDs = append(targetIDs, id)
		}
	}
	for _, id := range args.ThreadIDsSnake {
		addID(id)
	}
	for _, id := range args.ThreadIDs {
		addID(id)
	}
	addID(args.ThreadIDSnake)
	addID(args.ThreadID)

	if len(targetIDs) == 0 {
		_, _, owned, err := s.collectOwnedCrew(ctx)
		if err != nil {
			return nil, err
		}
		for _, th := range owned {
			addID(th.ID)
		}
	} else {
		for _, id := range targetIDs {
			if _, err := s.verifyCrewThreadOwned(ctx, id); err != nil {
				return nil, err
			}
		}
	}

	if len(targetIDs) == 0 {
		return crewWaitResponse{
			TimedOut:  false,
			ElapsedMs: 0,
			Threads:   []crewWaitEntry{},
		}, nil
	}

	startedAt := time.Now()
	deadline := startedAt.Add(time.Duration(timeoutSec) * time.Second)
	timedOut := false
	snapshots := make([]*protocol.Thread, len(targetIDs))
	waited := map[string]bool{}
	polls := 0 // for news alone, which the hub gets from other machines each second
	var news []protocol.CrewNews

	for {
		allDone := true
		anyDone := false
		// A thread that has reported or asked is done, even if its run goes on.
		told := map[string]bool{}
		urgent := false // Then the others can wait.
		news = s.unreadNews(ctx, deadline, targetIDs...)
		for _, n := range news {
			urgent = urgent || n.State == "needs_you" || n.State == "failed"
			told[n.ThreadID] = told[n.ThreadID] || n.State == "final"
		}
		silent := false // One has ended just now, and its news may still be on its way.
		for i, id := range targetIDs {
			th, err := s.client.ThreadGet(ctx, id)
			if err != nil {
				return nil, err
			}
			snapshots[i] = th
			if isCrewThreadRunning(th) && !told[id] {
				allDone = false
				waited[id] = true
			} else {
				anyDone = true
				silent = silent || waited[id] && !told[id]
			}
		}
		if urgent || (waitAll && allDone) || (!waitAll && anyDone) {
			if polls++; urgent || !silent || polls > 20 {
				break
			}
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
		if msgRes, err := s.client.MessageList(ctx, protocol.MessageListParams{
			ThreadID: th.ID,
			Limit:    20,
		}); err == nil && msgRes != nil {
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

	return crewWaitResponse{
		News:      news,
		TimedOut:  timedOut,
		ElapsedMs: time.Since(startedAt).Milliseconds(),
		Threads:   entries,
	}, nil
}

type crewStopResponse struct {
	OK     bool              `json:"ok"`
	Thread crewThreadSummary `json:"thread"`
}

func (s *Server) handleCrewStop(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ThreadIDSnake string `json:"thread_id"`
		ThreadID      string `json:"threadId"`
		Teardown      bool   `json:"teardown"`
	}](raw)
	if err != nil {
		return nil, err
	}

	targetID := firstNonEmptyStr(args.ThreadIDSnake, args.ThreadID)
	if targetID == "" {
		return nil, errInvalidArgs("thread_id is required")
	}

	target, err := s.verifyCrewThreadOwned(ctx, targetID)
	if err != nil {
		return nil, err
	}

	if _, err := s.client.ThreadStop(ctx, protocol.ThreadStopParams{
		ThreadID: targetID,
		Teardown: args.Teardown,
	}); err != nil {
		return nil, err
	}
	if fresh, ferr := s.client.ThreadGet(ctx, targetID); ferr == nil && fresh != nil {
		target = fresh
	}
	return crewStopResponse{
		OK:     true,
		Thread: summarizeCrewThread(*target),
	}, nil
}

// --- Workspace handlers ---

func (s *Server) handlePortsList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		WorktreePath string `json:"worktreePath"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PortsList(ctx, protocol.PortsListParams{
		WorktreePath: strings.TrimSpace(args.WorktreePath),
		ThreadID:     s.threadID,
	})
}

func (s *Server) handleSkillsList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ProjectID string `json:"projectId"`
		Scope     string `json:"scope"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.SkillList(ctx, protocol.SkillListParams{
		ProjectID: s.effectiveProjectID(args.ProjectID),
		Scope:     strings.TrimSpace(args.Scope),
	})
}

// --- Validation & JSON Schema helpers ---

func parseMemoryScope(raw string, allowEmpty bool) (protocol.MemoryScope, error) {
	s := strings.TrimSpace(raw)
	if s == "" && allowEmpty {
		return "", nil
	}
	switch protocol.MemoryScope(s) {
	case protocol.MemoryScopeUser, protocol.MemoryScopeProject, protocol.MemoryScopeProjectUser:
		return protocol.MemoryScope(s), nil
	default:
		return "", errInvalidArgs("scope %q must be one of user, project, project_user", s)
	}
}

func parseDriveScope(raw string) (protocol.DriveVolumeScope, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	switch protocol.DriveVolumeScope(s) {
	case protocol.DriveScopeUser, protocol.DriveScopeProject, protocol.DriveScopeCaptain, protocol.DriveScopeAutomation, protocol.DriveScopeThread:
		return protocol.DriveVolumeScope(s), nil
	default:
		return "", errInvalidArgs("scope %q must be one of user, project, captain, automation, thread", s)
	}
}

func slugifyFilename(title string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "memory"
	}
	return out
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strSchema(desc string) map[string]any {
	return map[string]any{
		"type":        "string",
		"description": desc,
	}
}

func boolSchema(desc string) map[string]any {
	return map[string]any{
		"type":        "boolean",
		"description": desc,
	}
}

func intMinSchema(desc string, min int) map[string]any {
	return map[string]any{
		"type":        "integer",
		"description": desc,
		"minimum":     min,
	}
}

func intRangeSchema(desc string, min, max int) map[string]any {
	return map[string]any{
		"type":        "integer",
		"description": desc,
		"minimum":     min,
		"maximum":     max,
	}
}

func enumSchema(typ, desc string, vals ...string) map[string]any {
	return map[string]any{
		"type":        typ,
		"description": desc,
		"enum":        vals,
	}
}

func strArraySchema(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items": map[string]any{
			"type": "string",
		},
	}
}
