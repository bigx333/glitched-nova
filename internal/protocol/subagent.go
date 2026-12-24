package protocol

import (
	"strconv"
	"strings"
	"time"
)

const (
	MaxSubagentDepth       = 3
	MaxSubagentsPerThread  = 12
	MaxSubagentReportTurns = 30
)

type SubagentPlacement string

const (
	SubagentPlacementShared SubagentPlacement = "shared"
	SubagentPlacementFresh  SubagentPlacement = "fresh"
)

type SubagentStatus string

const (
	SubagentStatusDraft   SubagentStatus = "draft"
	SubagentStatusWorking SubagentStatus = "working"
	SubagentStatusWaiting SubagentStatus = "waiting"
	SubagentStatusIdle    SubagentStatus = "idle"
	SubagentStatusDone    SubagentStatus = "done"
	SubagentStatusFailed  SubagentStatus = "failed"
)

func SubagentLabel(path string) string { return strings.TrimSpace("Subagent " + path) }
func SubagentDepth(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, ".") + 1
}
func ChildSubagentPath(parentPath string, index int) string {
	if index < 1 {
		return ""
	}
	if parentPath == "" {
		return strconv.Itoa(index)
	}
	return parentPath + "." + strconv.Itoa(index)
}

// ResolveSubagentPath accepts a direct child's ordinal or a fully qualified
// descendant path. An empty result means the reference isn't a valid path.
func ResolveSubagentPath(parentPath, ref string) string {
	ref = strings.TrimSpace(ref)
	if len(ref) >= 9 && strings.EqualFold(ref[:9], "subagent ") {
		ref = strings.TrimSpace(ref[9:])
	}
	for _, part := range strings.Split(ref, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 || strconv.Itoa(n) != part {
			return ""
		}
	}
	if parentPath != "" {
		if !strings.Contains(ref, ".") {
			ref = parentPath + "." + ref
		}
		if !strings.HasPrefix(ref, parentPath+".") {
			return ""
		}
	}
	if SubagentDepth(ref) > MaxSubagentDepth {
		return ""
	}
	return ref
}

type SubagentSummary struct {
	Path            string            `json:"path"`
	Status          SubagentStatus    `json:"status"`
	Placement       SubagentPlacement `json:"placement,omitempty"`
	Prompt          string            `json:"prompt,omitempty"`
	BaseBranch      string            `json:"baseBranch,omitempty"`
	Branch          string            `json:"branch,omitempty"`
	Pushed          bool              `json:"pushed"`
	StackOnThreadID string            `json:"stackOnThreadId,omitempty"`
	SubagentCount   int               `json:"subagentCount"`
	ReportAt        *time.Time        `json:"reportAt,omitempty"`
	PullRequest     *PullRequest      `json:"pullRequest,omitempty"`
}

type SubagentDraftParams struct {
	ParentThreadID string          `json:"parentThreadId"`
	Ref            string          `json:"ref,omitempty"`
	Title          string          `json:"title,omitempty"`
	Prompt         string          `json:"prompt,omitempty"`
	HostID         string          `json:"hostId,omitempty"`
	ProjectID      string          `json:"projectId,omitempty"`
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	PermissionMode PermissionMode  `json:"permissionMode,omitempty"`
}

type SubagentStartParams struct {
	ParentThreadID string            `json:"parentThreadId"`
	Ref            string            `json:"ref"`
	Placement      SubagentPlacement `json:"placement"`
	StackOn        string            `json:"stackOn,omitempty"`
	BaseBranch     string            `json:"baseBranch,omitempty"`

	// Set only by the server for legacy thread.create / reply-action callers
	// after validating the path; never decoded from RPC JSON.
	SharedWorktreePath string   `json:"-"`
	InitialAttachments []string `json:"-"`
}

type SubagentMessageParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Ref            string `json:"ref"`
	Text           string `json:"text"`
}
type SubagentReadParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Ref            string `json:"ref"`
	Limit          int    `json:"limit,omitempty"`
}
type SubagentListParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Tree           bool   `json:"tree,omitempty"`
}
type SubagentStopParams struct {
	ParentThreadID string   `json:"parentThreadId"`
	Ref            string   `json:"ref,omitempty"`
	Refs           []string `json:"refs,omitempty"`
	All            bool     `json:"all,omitempty"`
	Teardown       bool     `json:"teardown,omitempty"`
}
type SubagentDiffParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Ref            string `json:"ref"`
	Path           string `json:"path,omitempty"`
}
type SubagentOpenPRParams struct {
	ParentThreadID string `json:"parentThreadId"`
	Ref            string `json:"ref"`
	Title          string `json:"title,omitempty"`
	Body           string `json:"body,omitempty"`
	Draft          bool   `json:"draft,omitempty"`
	CommitMessage  string `json:"commitMessage,omitempty"`
}

type SubagentResult struct {
	Thread  Thread `json:"thread"`
	Started bool   `json:"started"`
	RunID   string `json:"runId,omitempty"`
}
type SubagentReadResult struct {
	Thread   Thread    `json:"thread"`
	Messages []Message `json:"messages"`
}
type SubagentListResult struct {
	ParentThreadID string   `json:"parentThreadId"`
	Subagents      []Thread `json:"subagents"`
}
type SubagentStopResult struct {
	Stopped []string `json:"stopped"`
	Count   int      `json:"count"`
}
