package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DeletedMachine is a sandbox that no longer exists. The hub still has the
// chats that ran on it, for reading only.
type DeletedMachine struct {
	HostID     string            `json:"hostId"`
	Name       string            `json:"name"`
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	DeletedAt  time.Time         `json:"deletedAt"`
	Threads    int               `json:"threads"`
}

// SandboxCopyState tells how far the hub's copy of a sandbox's chats is known
// to be up to date.
type SandboxCopyState string

const (
	// SandboxCopyCurrent: every chat was just copied.
	SandboxCopyCurrent SandboxCopyState = "current"
	// SandboxCopyAsleep: the sandbox sleeps, so it was not asked for newer messages.
	SandboxCopyAsleep SandboxCopyState = "asleep"
	// SandboxCopyFailed: the sandbox could not be reached, or some chats not read.
	SandboxCopyFailed SandboxCopyState = "failed"
	// SandboxCopyGone: the provider has already deleted the sandbox.
	SandboxCopyGone SandboxCopyState = "gone"
)

// SandboxDeletePreview is what the hub knows about deleting a sandbox.
type SandboxDeletePreview struct {
	HostID     string            `json:"hostId,omitempty"`
	ProviderID SandboxProviderID `json:"providerId,omitempty"`
	SandboxID  string            `json:"sandboxId,omitempty"`
	Name       string            `json:"name"`
	Copy       SandboxCopyState  `json:"copy"`
	CopyError  string            `json:"copyError,omitempty"`
	// KeptThreads counts the chats that stay readable on the hub.
	KeptThreads int `json:"keptThreads"`
	// UncopiedThreads counts the chats of which some messages could not be copied.
	UncopiedThreads int `json:"uncopiedThreads,omitempty"`
	// UnsavedVisualThreads counts the chats of which some images or other visuals
	// could not be copied.
	UnsavedVisualThreads int `json:"unsavedVisualThreads,omitempty"`
	// ShortenedThreads counts the chats of which the hub keeps only the newest part.
	ShortenedThreads int `json:"shortenedThreads,omitempty"`
	// WorkingThreads counts the chats with a turn running now.
	WorkingThreads int `json:"workingThreads,omitempty"`
}

// MayLoseMessages reports whether the sandbox may hold messages, or images and
// other visuals in them, that the hub does not have.
func (p SandboxDeletePreview) MayLoseMessages() bool {
	return p.UnsavedVisualThreads > 0 || p.Copy == SandboxCopyFailed || (p.Copy == SandboxCopyAsleep && p.KeptThreads > 0)
}

// Consequences says in plain sentences what deleting the sandbox does.
func (p SandboxDeletePreview) Consequences() string {
	if p.Copy == SandboxCopyGone {
		return "This sandbox no longer exists at its provider. " + p.kept()
	}
	out := []string{"This can't be undone. Everything that is only on the sandbox is lost: files, uncommitted and unpushed work, and any issues, memories, automations and Drive files kept there."}
	if p.WorkingThreads > 0 {
		out = append(out, fmt.Sprintf("%s still working and will be stopped.", countChats(p.WorkingThreads, "is", "are")))
	}
	if k := p.kept(); k != "" {
		out = append(out, k)
	}
	switch p.Copy {
	case SandboxCopyAsleep:
		if p.KeptThreads > 0 {
			out = append(out, "The sandbox is asleep, so Nova could not check it for messages newer than its copy. Wake it first to be sure.")
		}
	case SandboxCopyFailed:
		why := strings.TrimRight(strings.TrimSpace(p.CopyError), ".")
		if why != "" {
			why = " (" + why + ")"
		}
		if p.UncopiedThreads > 0 {
			out = append(out, fmt.Sprintf("Nova could not copy all messages of %s%s. Those it lacks will be lost.", countChats(p.UncopiedThreads, "", ""), why))
		} else {
			out = append(out, fmt.Sprintf("Nova could not check the sandbox for newer messages%s. Any it has will be lost.", why))
		}
	}
	if p.UnsavedVisualThreads > 0 {
		out = append(out, fmt.Sprintf("Nova could not save all images and other visuals of %s. Those it lacks will be lost. Try again in a moment to save them.", countChats(p.UnsavedVisualThreads, "", "")))
	}
	if p.ShortenedThreads > 0 {
		out = append(out, fmt.Sprintf("Of %s, only the newest messages are kept.", countChats(p.ShortenedThreads, "", "")))
	}
	return strings.Join(out, "\n\n")
}

func (p SandboxDeletePreview) kept() string {
	if p.KeptThreads == 0 {
		return ""
	}
	return fmt.Sprintf("%s in Nova for reading.", countChats(p.KeptThreads, "stays", "stay"))
}

func countChats(n int, one, many string) string {
	if n == 1 {
		return strings.TrimSpace("1 chat " + one)
	}
	return strings.TrimSpace(fmt.Sprintf("%d chats %s", n, many))
}

// SandboxDeleteNeedsConfirm is the Details of the conflict error for a call
// that would destroy sandboxes, or lose messages, without saying so.
type SandboxDeleteNeedsConfirm struct {
	ConfirmSandboxDelete []SandboxDeletePreview `json:"confirmSandboxDelete"`
}

// NewSandboxDeleteNeedsConfirm refuses a call until the caller confirms with
// the parameters that hint names.
func NewSandboxDeleteNeedsConfirm(lead, hint string, previews ...SandboxDeletePreview) *RPCError {
	parts := []string{lead}
	for _, p := range previews {
		parts = append(parts, strings.ReplaceAll(p.Consequences(), "\n\n", " "))
	}
	e := NewRPCError(ErrCodeConflict, strings.Join(append(parts, hint), " "), false)
	e.Details, _ = json.Marshal(SandboxDeleteNeedsConfirm{ConfirmSandboxDelete: previews})
	return e
}

// SandboxDeletesToConfirm returns the sandboxes that a refused call would
// have destroyed.
func SandboxDeletesToConfirm(err error) []SandboxDeletePreview {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeConflict || len(rpcErr.Details) == 0 {
		return nil
	}
	var d SandboxDeleteNeedsConfirm
	if json.Unmarshal(rpcErr.Details, &d) != nil {
		return nil
	}
	return d.ConfirmSandboxDelete
}
