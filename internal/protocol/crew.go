package protocol

import (
	"fmt"
	"strings"
)

// MethodCaptainCrewStart starts a crew thread where the placement rules say.
// The hub decides, so that crew can run on any machine connected to it.
const MethodCaptainCrewStart = "captain.crewStart"

// CrewStartParams asks for a crew thread. At most one of ShareWith and HostID is
// set. With neither, the thread gets a new VM of its own, or runs on the
// Captain's machine if the hub has no sandbox account.
type CrewStartParams struct {
	// ID is picked by the caller. The same ID starts only one thread.
	ID string `json:"id"`
	// CaptainID and ParentThreadID are set by the daemon when an agent asks.
	CaptainID      string          `json:"captainId,omitempty"`
	ParentThreadID string          `json:"parentThreadId,omitempty"`
	Kind           ThreadKind      `json:"kind,omitempty"`
	Title          string          `json:"title"`
	Prompt         string          `json:"prompt,omitempty"`
	ProjectID      string          `json:"projectId,omitempty"` // empty means the Captain's
	ProviderID     string          `json:"providerId,omitempty"`
	ModelID        string          `json:"modelId,omitempty"`
	Effort         ReasoningEffort `json:"effort,omitempty"`
	PermissionMode PermissionMode  `json:"permissionMode,omitempty"`
	WorktreeMode   string          `json:"worktreeMode,omitempty"` // "worktree" | "checkout" | "scratch"
	BaseBranch     string          `json:"baseBranch,omitempty"`
	AttachmentIDs  []string        `json:"attachmentIds,omitempty"` // for the prompt

	// ShareWith is a crew thread of the same Captain. The new one runs on its
	// machine, and in its folder with WorktreeMode "checkout".
	ShareWith string `json:"shareWith,omitempty"`
	// HostID is a machine connected to the hub, or "cloud:<provider>" for a new
	// VM of that provider.
	HostID string `json:"hostId,omitempty"`
}

type CrewStartResult struct {
	Thread Thread    `json:"thread"`
	Place  CrewPlace `json:"place"`
	// Starting means that the thread doesn't exist yet. It will have the ID in
	// Thread. The Captain is told if the start fails.
	Starting bool   `json:"starting,omitempty"`
	LaunchID string `json:"launchId,omitempty"`
	RunID    string `json:"runId,omitempty"`
}

// CrewPlace says where a crew thread runs.
type CrewPlace struct {
	HostID     string   `json:"hostId,omitempty"`
	Machine    string   `json:"machine"` // its name, or what the VM to come is
	VM         bool     `json:"vm,omitempty"`
	New        bool     `json:"new,omitempty"`        // a VM that is still to come
	SharedWith []string `json:"sharedWith,omitempty"` // crew threads on the same VM
}

func (p CrewPlace) String() string {
	switch {
	case !p.VM:
		return p.Machine
	case p.New:
		return "a new " + p.Machine + " VM of its own"
	case len(p.SharedWith) > 0:
		return fmt.Sprintf("VM %s, shared with %s", p.Machine, strings.Join(p.SharedWith, ", "))
	}
	return fmt.Sprintf("VM %s, its own", p.Machine)
}

// LaunchProject is a project of another machine than the hub.
type LaunchProject struct {
	Name          string `json:"name"`
	CloneURL      string `json:"cloneUrl,omitempty"`
	RepoIdentity  string `json:"repoIdentity,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
}

// LaunchCrew makes a launch one of a crew thread on another machine.
type LaunchCrew struct {
	ThreadID       string `json:"threadId"` // the ID the thread will have
	CaptainID      string `json:"captainId"`
	ParentThreadID string `json:"parentThreadId,omitempty"`
	AskedBy        string `json:"askedBy,omitempty"` // the thread on the hub whose agent starts it, which gives no more than it has
	ShareWith      string `json:"shareWith,omitempty"`
	OwnProject     bool   `json:"ownProject,omitempty"` // the project was named, so not simply that of ShareWith
	// Project is set when the Captain's machine isn't the hub, which may not
	// have the project.
	Project *LaunchProject `json:"project,omitempty"`
	Stopped bool           `json:"stopped,omitempty"` // its start was stopped, so the thread must not run
	// Automatic says that the hub chose the provider of the VM, so that another may
	// take its place. Notice then tells the user why one did.
	Automatic bool   `json:"automatic,omitempty"`
	Notice    string `json:"notice,omitempty"`
}
