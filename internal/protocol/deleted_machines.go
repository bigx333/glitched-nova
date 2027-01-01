package protocol

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	Confirmed  bool              `json:"-"` // Its provider deleted it. Or else it may still run.
}

// SandboxCopyState tells how far the hub's copy of a sandbox's chats is known
// to be up to date.
type SandboxCopyState string

const (
	// SandboxCopyCurrent: every chat was just copied.
	SandboxCopyCurrent SandboxCopyState = "current"
	// SandboxCopyAsleep: the sandbox sleeps, so it was not asked for newer messages.
	SandboxCopyAsleep SandboxCopyState = "asleep"
	// SandboxCopyFailed: the sandbox could not be reached, or some of the chats
	// or their visuals not be copied.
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
	// ShortenedThreads counts the chats of which the hub keeps only the newest part.
	ShortenedThreads int `json:"shortenedThreads,omitempty"`
	// WorkingThreads includes chats that are themselves being deleted.
	WorkingThreads int `json:"workingThreads,omitempty"`
	// WorkingUnknown means the sandbox may be running but couldn't be asked.
	WorkingUnknown bool `json:"workingUnknown,omitempty"`
	// LossIDs identify individual runs and the ends of chats at risk. They
	// are opaque to the app and never include the messages themselves.
	LossIDs []string `json:"lossIds,omitempty"`
	// OnlyRemove is set if the sandbox can only be removed from Nova: it is gone,
	// or the login of the provider that is signed in can't delete it, nor say
	// whether it still exists. MadeWith names the login that can, if known.
	OnlyRemove bool   `json:"onlyRemove,omitempty"`
	MadeWith   string `json:"madeWith,omitempty"`
}

// MayLoseMessages reports whether the sandbox may hold messages, or images and
// other visuals in them, that the hub does not have.
func (p SandboxDeletePreview) MayLoseMessages() bool {
	return p.Copy == SandboxCopyFailed || (p.Copy == SandboxCopyAsleep && p.KeptThreads > 0)
}

const agreeSandbox = "sandbox-"

// AgreeID stands for the user's yes to what Consequences says. Include even
// zero so an older hub won't take it for an unrestricted yes.
func (p SandboxDeletePreview) AgreeID() string {
	if p.OnlyRemove {
		return agreeSandbox + "remove:" + p.SandboxID
	}
	action := agreeSandbox + "delete"
	if p.MayLoseMessages() {
		action += "-unsaved"
	}
	work := strconv.Itoa(p.WorkingThreads)
	if p.WorkingUnknown {
		// A pending call can leave additional work unknown while we
		// still know which runs are already on the machine.
		work = "unknown-" + work
	}
	// Mark even an empty list, so the hub can tell a new risk from an
	// older app that cannot send the list back.
	work += ".v2"
	if len(p.LossIDs) != 0 {
		work += "." + strings.Join(p.LossIDs, ".")
	}
	return action + "-" + work + ":" + p.SandboxID
}

// CoveredBy allows losses to disappear, but not to be replaced by others
// of the same count. A count from an older app cannot name a run or message.
func (p SandboxDeletePreview) CoveredBy(id string) bool {
	action, sandbox, ok := strings.Cut(id, ":")
	if !ok || sandbox == "" || sandbox != p.SandboxID {
		return false
	}
	if p.OnlyRemove {
		return action == agreeSandbox+"remove"
	}
	action, losses, _ := strings.Cut(action, ".")
	if len(p.LossIDs) > 0 {
		allowed := make(map[string]bool)
		for id := range strings.SplitSeq(losses, ".") {
			allowed[id] = true
		}
		for _, id := range p.LossIDs {
			if !allowed[id] {
				return false
			}
		}
	}
	work, ok := strings.CutPrefix(action, agreeSandbox+"delete")
	if !ok {
		return false
	}
	work, unsaved := strings.CutPrefix(work, "-unsaved")
	if p.MayLoseMessages() && !unsaved {
		return false
	}
	switch work {
	case "":
		return !p.WorkingUnknown && p.WorkingThreads == 0
	case "-unknown":
		return p.WorkingUnknown || p.WorkingThreads == 0
	}
	work, unknown := strings.CutPrefix(work, "-unknown")
	count, ok := strings.CutPrefix(work, "-")
	n, err := strconv.Atoi(count)
	return ok && err == nil && (!p.WorkingUnknown || unknown) && n >= p.WorkingThreads
}

// AgreeTo adds the user's yes to what p says. It replaces an earlier one about
// the same sandbox, of which something else was said then.
func (d *ThreadDeleteParams) AgreeTo(p SandboxDeletePreview) {
	if p.SandboxID == "" {
		return
	}
	d.Agreed = slices.DeleteFunc(slices.Clone(d.Agreed), func(id string) bool {
		_, of, _ := strings.Cut(id, ":")
		return strings.HasPrefix(id, agreeSandbox) && of == p.SandboxID
	})
	d.Agreed = append(d.Agreed, p.AgreeID())
}

// AgreesTo reports whether the user agreed to what p says. byID is false if the
// app only has the fields that aren't of one sandbox.
func (d ThreadDeleteParams) AgreesTo(p SandboxDeletePreview) (yes, byID bool) {
	byID = slices.ContainsFunc(d.Agreed, func(id string) bool { return strings.HasPrefix(id, agreeSandbox) })
	return slices.ContainsFunc(d.Agreed, p.CoveredBy), byID
}

// Consequences says in plain sentences what deleting the sandbox does, or
// removing it if Nova can't delete it.
func (p SandboxDeletePreview) Consequences() string {
	if p.Copy == SandboxCopyGone {
		return "This sandbox no longer exists at its provider. " + p.kept()
	}
	if p.OnlyRemove {
		return p.RemovalConsequences()
	}
	out := []string{"This can't be undone. Everything that is only on the sandbox is lost: files, uncommitted and unpushed work, and any issues, memories, automations and Drive files kept there."}
	if p.WorkingUnknown {
		out = append(out, "Nova can't tell whether any chats are still working. Any that are will be stopped.")
	} else if p.WorkingThreads > 0 {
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
			out = append(out, fmt.Sprintf("Nova could not copy everything from the sandbox%s. What it lacks will be lost.", why))
		}
	}
	if p.ShortenedThreads > 0 {
		out = append(out, fmt.Sprintf("Of %s, only the newest messages are kept.", countChats(p.ShortenedThreads, "", "")))
	}
	return strings.Join(out, "\n\n")
}

// RemovalConsequences says what removing a sandbox from Nova alone does, and
// what it leaves.
func (p SandboxDeletePreview) RemovalConsequences() string {
	if p.Copy == SandboxCopyGone {
		return strings.TrimSpace(p.Consequences())
	}
	at := SandboxProviderShortName(cmp.Or(p.ProviderID, SandboxProviderBoat))
	out := []string{"Nova can't delete this sandbox at " + at + ", because it isn't signed in to the account that made it, or the sandbox is already gone there."}
	if p.MadeWith != "" {
		out[0] = fmt.Sprintf("Nova can't delete this sandbox at %s, because it isn't signed in to the account that made it. To delete it, %s first.", at, p.ProviderID.HowToSignIn(p.MadeWith))
	}
	out = append(out, "This only removes it from Nova. The machine isn't deleted at "+at+": if it still exists there, it keeps running and may cost money.")
	kept := p.kept()
	if p.MayLoseMessages() {
		kept += " Messages that Nova has no copy of stay only on the machine."
	}
	if p.ShortenedThreads > 0 {
		kept += fmt.Sprintf(" Of %s, only the newest messages are kept.", countChats(p.ShortenedThreads, "", ""))
	}
	out = append(out, strings.TrimSpace(kept+" Files, images and issue changes that are only on the machine stay there."))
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
