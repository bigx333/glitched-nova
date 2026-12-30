package protocol

import (
	"slices"
	"strings"
	"time"
)

// A launch is the hub's record of setting up a new thread or Captain: creating
// the sandbox, cloning the repository, making the worktree and starting the
// thread. The hub does all of it and keeps going without any client. Clients
// only request a launch and show its record.

type LaunchStatus string

const (
	LaunchRunning   LaunchStatus = "running"
	LaunchFailed    LaunchStatus = "failed"
	LaunchDone      LaunchStatus = "done"
	LaunchDismissed LaunchStatus = "dismissed" // last update of a launch that is gone
)

type LaunchStepStatus string

const (
	LaunchStepPending LaunchStepStatus = "pending"
	LaunchStepRunning LaunchStepStatus = "running"
	LaunchStepDone    LaunchStepStatus = "done"
	LaunchStepError   LaunchStepStatus = "error"
)

// Keys of the steps a launch is planned with. The hub inserts finer sandbox
// steps as they happen.
const (
	LaunchStepCrewQueue = "crew_queue"
	LaunchStepSandbox   = "sandbox"
	LaunchStepClone     = "clone_repo"
	LaunchStepWorktree  = "create_worktree"
	LaunchStepThread    = "create_thread"
)

// LaunchStep is one visible step of a launch.
type LaunchStep struct {
	Key       string           `json:"key"`
	Label     string           `json:"label"`
	Detail    string           `json:"detail,omitempty"`
	Status    LaunchStepStatus `json:"status"`
	Error     string           `json:"error,omitempty"`
	StartedAt time.Time        `json:"startedAt,omitzero"`
	EndedAt   time.Time        `json:"endedAt,omitzero"`
}

// Launch is the state of one launch. Rev grows with every change, so a client
// can drop an update that arrives late.
type Launch struct {
	ID           string       `json:"id"`
	Rev          int64        `json:"rev"`
	Status       LaunchStatus `json:"status"`
	Kind         ThreadKind   `json:"kind"`
	Title        string       `json:"title"`
	HostID       string       `json:"hostId,omitempty"` // as requested, e.g. "cloud:boat"
	ProjectID    string       `json:"projectId,omitempty"`
	ProjectName  string       `json:"projectName,omitempty"`
	WorktreeMode string       `json:"worktreeMode,omitempty"`
	Branch       string       `json:"branch,omitempty"`
	ProviderID   string       `json:"providerId,omitempty"`
	ModelID      string       `json:"modelId,omitempty"`
	Prompt       string       `json:"prompt,omitempty"`
	Attachments  []Attachment `json:"attachments,omitempty"` // of the first message; filled in by the hub
	Steps        []LaunchStep `json:"steps,omitempty"`
	Error        string       `json:"error,omitempty"`
	CaptainID    string       `json:"captainId,omitempty"`  // of a crew thread
	MadeHostID   string       `json:"madeHostId,omitempty"` // the sandbox made for it
	Thread       *Thread      `json:"thread,omitempty"`     // as created; set once done
	StartedAt    time.Time    `json:"startedAt"`
	UpdatedAt    time.Time    `json:"updatedAt"`
}

// LaunchStartParams requests a launch. The client picks ID, and starting the
// same ID again returns the existing launch, so a client that lost the reply
// can safely resend. Exactly one of Thread and Captain is set. Their HostID
// may be a sandbox provider's ("cloud:<provider>").
type LaunchStartParams struct {
	ID          string               `json:"id"`
	Title       string               `json:"title,omitempty"`       // shown while setting up
	ProjectName string               `json:"projectName,omitempty"` // shown while setting up
	Thread      *ThreadCreateParams  `json:"thread,omitempty"`
	Captain     *CaptainCreateParams `json:"captain,omitempty"`
	Crew        *LaunchCrew          `json:"crew,omitempty"` // with Thread; set only by the hub
}

type LaunchListResult struct {
	Launches []Launch `json:"launches"`
}

// NewLaunch returns the record a launch starts with.
func NewLaunch(p LaunchStartParams, now time.Time) Launch {
	l := Launch{ID: p.ID, Status: LaunchRunning, Title: strings.TrimSpace(p.Title), ProjectName: p.ProjectName, StartedAt: now, UpdatedAt: now}
	threadLabel := "Starting thread"
	if c := p.Captain; c != nil {
		threadLabel = "Starting Captain"
		l.Kind = ThreadKindCaptain
		l.HostID, l.ProjectID, l.WorktreeMode, l.Branch = c.HostID, c.ProjectID, c.WorktreeMode, c.Branch
		l.ProviderID, l.ModelID = c.ProviderID, c.ModelID
	} else if t := p.Thread; t != nil {
		l.Kind = ThreadKindThread
		if t.Kind != "" {
			l.Kind = t.Kind
		}
		l.HostID, l.ProjectID, l.WorktreeMode, l.Branch = t.HostID, t.ProjectID, t.WorktreeMode, t.BaseBranch
		l.ProviderID, l.ModelID, l.Prompt = t.ProviderID, t.ModelID, t.InitialPrompt
	}
	if p.Crew != nil {
		l.CaptainID = p.Crew.CaptainID
		if p.Crew.InstaBoxQueue {
			l.Steps = append(l.Steps, LaunchStep{Key: LaunchStepCrewQueue, Label: "Queued for InstaBox"})
		}
	}
	if l.Title == "" {
		l.Title = "New thread"
		if l.Kind == ThreadKindCaptain {
			l.Title = "Captain"
		}
	}
	if provider, ok := ParseCloudProviderHostID(l.HostID); ok {
		l.Steps = append(l.Steps, LaunchStep{Key: LaunchStepSandbox, Label: "Setting up " + SandboxProviderShortName(provider) + " sandbox"})
		if l.ProjectID != "" {
			label := "Cloning repository"
			if p.ProjectName != "" {
				label = "Cloning " + p.ProjectName
			}
			l.Steps = append(l.Steps, LaunchStep{Key: LaunchStepClone, Label: label})
		}
	} else if l.WorktreeMode == "worktree" {
		l.Steps = append(l.Steps, LaunchStep{Key: LaunchStepWorktree, Label: "Creating git worktree", Detail: l.Branch})
	}
	l.Steps = append(l.Steps, LaunchStep{Key: LaunchStepThread, Label: threadLabel})
	for i := range l.Steps {
		l.Steps[i].Status = LaunchStepPending
	}
	l.Steps[0].Status, l.Steps[0].StartedAt = LaunchStepRunning, now
	return l
}

// SetStep updates the step with key, or inserts a new one before the planned
// steps still to come. Empty label and detail keep what the step has.
func (l *Launch) SetStep(key, label, detail string, status LaunchStepStatus, errMsg string, now time.Time) {
	idx := slices.IndexFunc(l.Steps, func(s LaunchStep) bool { return s.Key == key })
	if idx < 0 {
		idx = slices.IndexFunc(l.Steps, func(s LaunchStep) bool {
			return s.Key == LaunchStepThread || (s.Status == LaunchStepPending && (s.Key == LaunchStepClone || s.Key == LaunchStepWorktree))
		})
		if idx < 0 {
			idx = len(l.Steps)
		}
		l.Steps = slices.Insert(l.Steps, idx, LaunchStep{Key: key, Label: key})
	}
	step := &l.Steps[idx]
	if label = strings.TrimSpace(label); label != "" {
		step.Label = label
	}
	if detail != "" {
		step.Detail = detail
	}
	step.Status, step.Error, step.EndedAt = status, "", time.Time{}
	if status != LaunchStepPending && step.StartedAt.IsZero() {
		step.StartedAt = now
	}
	switch status {
	case LaunchStepDone:
		step.EndedAt = now
		if key == LaunchStepSandbox {
			// The finer sandbox steps after it are over too.
			for i := idx + 1; i < len(l.Steps) && !isPlannedLaunchStep(l.Steps[i].Key); i++ {
				l.Steps[i].finish(now)
			}
		}
	case LaunchStepError:
		step.EndedAt, step.Error = now, strings.TrimSpace(errMsg)
	case LaunchStepRunning:
		// A planned step starting means everything before it is over. The
		// finer steps run inside the sandbox step.
		if isPlannedLaunchStep(key) {
			for i := range idx {
				l.Steps[i].finish(now)
			}
		}
	}
	l.UpdatedAt = now
}

// Fail ends the launch with msg on the step it stopped at.
func (l *Launch) Fail(msg string, now time.Time) {
	if msg = strings.TrimSpace(msg); msg == "" {
		msg = "Setup failed"
	}
	l.Status, l.Error, l.UpdatedAt = LaunchFailed, msg, now
	at := -1
	for i, s := range l.Steps {
		if s.Status == LaunchStepRunning {
			at = i
		}
	}
	if at < 0 && !slices.ContainsFunc(l.Steps, func(s LaunchStep) bool { return s.Status == LaunchStepError }) {
		at = slices.IndexFunc(l.Steps, func(s LaunchStep) bool { return s.Status == LaunchStepPending })
	}
	if at < 0 {
		return
	}
	step := &l.Steps[at]
	step.Status, step.Error, step.EndedAt = LaunchStepError, msg, now
	if step.StartedAt.IsZero() {
		step.StartedAt = now
	}
}

func (s *LaunchStep) finish(now time.Time) {
	if s.Status == LaunchStepRunning {
		s.Status, s.EndedAt = LaunchStepDone, now
	}
}

func isPlannedLaunchStep(key string) bool {
	return key == LaunchStepCrewQueue || key == LaunchStepSandbox || key == LaunchStepClone || key == LaunchStepWorktree || key == LaunchStepThread
}

// CloudProviderHostPrefix prefixes virtual host IDs that stand for a new
// sandbox of a provider (e.g. "cloud:boat", "cloud:docker").
const CloudProviderHostPrefix = "cloud:"

// ParseCloudProviderHostID returns the provider of a virtual host ID.
func ParseCloudProviderHostID(hostID string) (SandboxProviderID, bool) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(hostID), CloudProviderHostPrefix)
	raw = strings.TrimSpace(raw)
	return SandboxProviderID(raw), ok && raw != ""
}

// SandboxProviderShortName returns a compact label for a sandbox provider ID.
func SandboxProviderShortName(id SandboxProviderID) string {
	switch id {
	case SandboxProviderBoat:
		return "boat.dev"
	case SandboxProviderInstaBox:
		return "InstaBox"
	case SandboxProviderDocker:
		return "Docker"
	case "":
		return "Sandbox"
	}
	return string(id)
}
