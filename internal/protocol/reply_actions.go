package protocol

import (
	"sort"
	"strings"
	"time"
)

// ReplyActionTarget is what pressing a reply action launches.
type ReplyActionTarget string

const (
	// ReplyActionTargetThread starts a standalone top-level thread.
	ReplyActionTargetThread ReplyActionTarget = "thread"
	// ReplyActionTargetSubagent starts a child thread attached to the reply's thread.
	ReplyActionTargetSubagent ReplyActionTarget = "subagent"
)

func (t ReplyActionTarget) Valid() bool {
	return t == ReplyActionTargetThread || t == ReplyActionTargetSubagent
}

// ReplyActionState is the press lifecycle of a reply action:
// ready -> started, ready -> failed -> started. Started is terminal.
type ReplyActionState string

const (
	ReplyActionStateReady   ReplyActionState = "ready"
	ReplyActionStateStarted ReplyActionState = "started"
	ReplyActionStateFailed  ReplyActionState = "failed"
)

func (s ReplyActionState) Valid() bool {
	return s == ReplyActionStateReady || s == ReplyActionStateStarted || s == ReplyActionStateFailed
}

// ReplyAction is a clickable button an agent attached to its reply. Pressing
// it launches Prompt as a new thread or subagent.
type ReplyAction struct {
	ID              string            `json:"id"`
	ThreadID        string            `json:"threadId"`
	MessageID       string            `json:"messageId,omitempty"`
	RunID           string            `json:"runId,omitempty"`
	Ordinal         int               `json:"ordinal"`
	Label           string            `json:"label"`
	Prompt          string            `json:"prompt"`
	Target          ReplyActionTarget `json:"target"`
	ModelID         string            `json:"modelId,omitempty"`
	Cwd             string            `json:"cwd,omitempty"`
	State           ReplyActionState  `json:"state"`
	StartedThreadID string            `json:"startedThreadId,omitempty"`
	StartedAt       *time.Time        `json:"startedAt,omitempty"`
	Error           string            `json:"error,omitempty"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// ReplyActionInput is one button an agent asks to attach.
type ReplyActionInput struct {
	Label   string            `json:"label"`
	Prompt  string            `json:"prompt"`
	Target  ReplyActionTarget `json:"target"`
	ModelID string            `json:"modelId,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

func (a ReplyAction) started() bool {
	return a.State == ReplyActionStateStarted && a.StartedThreadID != ""
}

// ReplyActionSupersedes reports whether incoming should replace existing, a
// snapshot of the same action. A started action never regresses to a
// non-started snapshot; otherwise started beats non-started, then the newer
// UpdatedAt wins.
func ReplyActionSupersedes(incoming, existing ReplyAction) bool {
	if existing.started() != incoming.started() {
		return incoming.started()
	}
	return incoming.UpdatedAt.After(existing.UpdatedAt)
}

// MergeReplyActions merges incoming snapshots into existing by ID with
// ReplyActionSupersedes and returns a new slice ordered by
// (CreatedAt, Ordinal, ID). Neither input is modified.
func MergeReplyActions(existing, incoming []ReplyAction) []ReplyAction {
	byID := make(map[string]ReplyAction, len(existing)+len(incoming))
	for _, a := range existing {
		if cur, ok := byID[a.ID]; !ok || ReplyActionSupersedes(a, cur) {
			byID[a.ID] = a
		}
	}
	for _, a := range incoming {
		if cur, ok := byID[a.ID]; !ok || ReplyActionSupersedes(a, cur) {
			byID[a.ID] = a
		}
	}
	out := make([]ReplyAction, 0, len(byID))
	for _, a := range byID {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		if a.Ordinal != b.Ordinal {
			return a.Ordinal < b.Ordinal
		}
		return a.ID < b.ID
	})
	return out
}

// ReplyActionDelta pushes the latest snapshot of one reply action.
type ReplyActionDelta struct {
	Action ReplyAction `json:"action"`
}

// --- reply_action.* ---

type ReplyActionCreateParams struct {
	ThreadID  string             `json:"threadId"`
	MessageID string             `json:"messageId,omitempty"`
	RunID     string             `json:"runId,omitempty"`
	Actions   []ReplyActionInput `json:"actions"`
}

type ReplyActionCreateResult struct {
	Actions []ReplyAction `json:"actions"`
}

type ReplyActionListParams struct {
	ThreadID  string `json:"threadId"`
	MessageID string `json:"messageId,omitempty"`
}

type ReplyActionListResult struct {
	Actions []ReplyAction `json:"actions"`
}

type ReplyActionPressParams struct {
	ThreadID string `json:"threadId,omitempty"`
	ActionID string `json:"actionId"`
}

type ReplyActionPressResult struct {
	Action         ReplyAction `json:"action"`
	Thread         *Thread     `json:"thread,omitempty"`
	AlreadyStarted bool        `json:"alreadyStarted,omitempty"`
}

// ReplyActionLinkPrefix is the destination scheme of a Markdown link that
// places a reply action button inline in a reply: [Label](action:<id>).
const ReplyActionLinkPrefix = "action:"

// FormatReplyActionMarkdown renders a as [Label](action:<id>), or "" when its
// ID cannot form a link.
func FormatReplyActionMarkdown(a ReplyAction) string {
	if !validThreadLinkID(a.ID) {
		return ""
	}
	label := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`).Replace(a.Label)
	return "[" + label + "](" + ReplyActionLinkPrefix + a.ID + ")"
}

// ParseReplyActionLink returns the action ID of an action:<id> link
// destination. The scheme is case-insensitive.
func ParseReplyActionLink(dest string) (actionID string, ok bool) {
	raw := strings.TrimSpace(dest)
	if len(raw) < len(ReplyActionLinkPrefix) || !strings.EqualFold(raw[:len(ReplyActionLinkPrefix)], ReplyActionLinkPrefix) {
		return "", false
	}
	id := strings.TrimSpace(raw[len(ReplyActionLinkPrefix):])
	if !validThreadLinkID(id) {
		return "", false
	}
	return id, true
}

// ExtractReplyActionLinkIDs returns the IDs of the action:<id> links in
// text, in order of first appearance, skipping fenced code blocks and inline
// code spans.
func ExtractReplyActionLinkIDs(text string) []string {
	return extractLinkIDs(text, ParseReplyActionLink, "")
}
