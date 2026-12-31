package protocol

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// WorkLossNames is how many files and commits of a kind a WorkLoss names.
const WorkLossNames = 200

// WorkLoss is what goes with a worktree's folder when it is deleted, or with the
// copy that Nova kept as a thread was rolled back.
type WorkLoss struct {
	// ID stands for this folder with exactly these files and commits. A caller
	// confirms with it, so work that came later isn't covered. It is empty if
	// nothing would be lost.
	ID   string `json:"id,omitempty"`
	Path string `json:"path"`
	// Machine is where the folder is, or empty if on the one that was asked.
	Machine string `json:"machine,omitempty"`
	Branch  string `json:"branch,omitempty"`

	// The lists have the first WorkLossNames, and the counts are of all.
	Changed      []string `json:"changed,omitempty"` // not committed
	ChangedCount int      `json:"changedCount,omitempty"`
	Ignored      []string `json:"ignored,omitempty"`
	IgnoredCount int      `json:"ignoredCount,omitempty"`
	Commits      []string `json:"commits,omitempty"` // titles of those that aren't pushed
	CommitCount  int      `json:"commitCount,omitempty"`

	CommitsKept bool   `json:"commitsKept,omitempty"` // the project's repository has them on Branch
	Submodules  bool   `json:"submodules,omitempty"`  // their commits aren't looked at
	Rift        bool   `json:"rift,omitempty"`        // a copy with a repository of its own
	Trash       string `json:"trash,omitempty"`       // where Rift moves it, or "" if it is deleted for good
	Unchecked   string `json:"unchecked,omitempty"`   // why Nova couldn't look

	// RolledBack is when a rollback took Changed out of Path. They are only in
	// Nova's copy, which goes with the thread. The folder itself stays.
	RolledBack *time.Time `json:"rolledBack,omitempty"`
}

// OnlyKept reports that all there is are commits that stay on their branch.
func (l WorkLoss) OnlyKept() bool {
	return l.CommitsKept && l.ChangedCount+l.IgnoredCount == 0 && !l.Submodules && l.Unchecked == ""
}

// Consequences says in plain sentences what deleting the folder does.
func (l WorkLoss) Consequences() string {
	if l.RolledBack != nil {
		return "Taken out by the rollback of " + l.RolledBack.Local().Format("Jan 2, 15:04") + ", and only in the copy that Nova kept: " + someOf(l.Changed, l.ChangedCount, "file") + "."
	}
	var out []string
	if l.Unchecked != "" {
		out = append(out, "Nova couldn't check it for work that is only there: "+strings.TrimRight(l.Unchecked, ".")+".")
	}
	if l.ChangedCount > 0 {
		out = append(out, "Not committed: "+someOf(l.Changed, l.ChangedCount, "file")+".")
	}
	if l.IgnoredCount > 0 {
		out = append(out, "Ignored by Git: "+someOf(l.Ignored, l.IgnoredCount, "entry")+".")
	}
	if l.CommitCount > 0 {
		line := "Not pushed: " + someOf(l.Commits, l.CommitCount, "commit") + "."
		it, stay, are, goes, them := "They", "stay", "are", "they go", "them"
		if l.CommitCount == 1 {
			it, stay, are, goes, them = "It", "stays", "is", "it goes", "it"
		}
		switch {
		case l.CommitsKept:
			line += " " + it + " " + stay + " in the project's repository on the branch " + l.Branch + "."
		case l.Rift:
			line += " The project's repository doesn't have " + them + "."
		default:
			line += " " + it + " " + are + " on no branch, so " + goes + " too."
		}
		out = append(out, line)
	}
	if l.Submodules {
		out = append(out, "It has submodules. Nova doesn't check them for commits that aren't pushed.")
	}
	switch {
	case l.Rift && l.Trash != "":
		out = append(out, l.riftBranch()+" Rift moves it to "+l.Trash+", where it stays until \"rift gc\" is run.")
	case l.Rift && l.ID == "":
		out = append(out, l.riftBranch()+" Rift isn't installed on that machine. Nova needs it to delete the copy.")
	case l.Rift:
		out = append(out, l.riftBranch()+" Rift isn't installed on that machine, so Nova deletes the folder for good.")
	}
	return strings.Join(out, "\n")
}

func (l WorkLoss) riftBranch() string {
	if l.Branch == "" {
		return "This is a Rift copy with its own repository, which goes with it."
	}
	return "This is a Rift copy with its own repository, so its branch " + l.Branch + " goes with it."
}

// someOf is "3 files (a, b and 1 more)".
func someOf(names []string, n int, one string) string {
	many := one + "s"
	if one == "entry" {
		many = "entries"
	}
	word := many
	if n == 1 {
		word = one
	}
	more := n - len(names)
	if len(names) > 5 { // One under the other, or nobody could read them.
		list := "\n– " + strings.Join(names, "\n– ")
		if more > 0 {
			list += fmt.Sprintf("\n– and %d more", more)
		}
		return fmt.Sprintf("%d %s:%s", n, word, list)
	}
	list := strings.Join(names, ", ")
	if more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("%d %s (%s)", n, word, list)
}

// WorkLossNeedsConfirm is the Details of the conflict error for a call that
// would delete work without saying so.
type WorkLossNeedsConfirm struct {
	ConfirmWorkLoss []WorkLoss `json:"confirmWorkLoss"`
}

// NewWorkLossNeedsConfirm refuses a deletion until the caller names the losses
// in agreed.
func NewWorkLossNeedsConfirm(losses ...WorkLoss) *RPCError {
	more := ""
	if n := len(losses) - 6; n > 0 {
		more = fmt.Sprintf(" The same goes for %d more folders.", n)
	}
	few := slices.Clone(losses[:min(6, len(losses))])
	for i := range few { // A text for people and agents, not the question.
		l := &few[i]
		l.Changed, l.Ignored, l.Commits = l.Changed[:min(5, len(l.Changed))], l.Ignored[:min(5, len(l.Ignored))], l.Commits[:min(5, len(l.Commits))]
	}
	e := NewRPCError(ErrCodeConflict, "This would delete work that isn't committed or pushed. "+strings.ReplaceAll(DescribeWorkLosses(few), "\n", " ")+more+
		" Confirm it in an up-to-date Nova app, or name each id in agreed.", false)
	e.Details, _ = json.Marshal(WorkLossNeedsConfirm{ConfirmWorkLoss: losses})
	return e
}

// DescribeWorkLosses names each folder and what goes with it.
func DescribeWorkLosses(losses []WorkLoss) string {
	var parts []string
	for _, l := range losses {
		where := l.Path
		if l.Machine != "" {
			where += " on " + l.Machine
		}
		parts = append(parts, where+":\n"+l.Consequences())
	}
	return strings.Join(parts, "\n\n")
}

// WorkLossesToConfirm returns the work that a refused call would have deleted.
func WorkLossesToConfirm(err error) []WorkLoss {
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != ErrCodeConflict || len(rpcErr.Details) == 0 {
		return nil
	}
	var d WorkLossNeedsConfirm
	if json.Unmarshal(rpcErr.Details, &d) != nil {
		return nil
	}
	return d.ConfirmWorkLoss
}

// WorkLossFrom is a refusal by another machine, to pass on: the folders on that
// machine get its name.
func WorkLossFrom(err error, machine string) error {
	losses := WorkLossesToConfirm(err)
	var was *RPCError
	if len(losses) == 0 || !errors.As(err, &was) {
		return err
	}
	e := *was
	e.Details, _ = json.Marshal(struct {
		SandboxDeleteNeedsConfirm
		WorkLossNeedsConfirm
	}{
		SandboxDeleteNeedsConfirm{SandboxDeletesToConfirm(err)},
		WorkLossNeedsConfirm{ThreadDeletePreviewResult{Losses: losses}.From(machine).Losses},
	})
	return &e
}

// Counted is "1 file" or "3 files".
func Counted(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// JoinNeedsConfirm makes one refusal of two, so that the user is asked once.
// Either can be nil. One that nobody can confirm stands alone.
func JoinNeedsConfirm(sandboxes, work error) error {
	var a, b *RPCError
	if !errors.As(sandboxes, &a) || !errors.As(work, &b) || len(a.Details) == 0 {
		return cmp.Or(sandboxes, work)
	}
	e := NewRPCError(ErrCodeConflict, a.Message+" "+b.Message, false)
	e.Details, _ = json.Marshal(struct {
		SandboxDeleteNeedsConfirm
		WorkLossNeedsConfirm
	}{SandboxDeleteNeedsConfirm{SandboxDeletesToConfirm(a)}, WorkLossNeedsConfirm{WorkLossesToConfirm(b)}})
	return e
}

// Add adds what other has and r lacks.
func (r *ThreadDeletePreviewResult) Add(other ThreadDeletePreviewResult) {
	for _, l := range other.Losses {
		if l.ID != "" && !slices.ContainsFunc(r.Losses, func(have WorkLoss) bool { return have.ID == l.ID }) {
			r.Losses = append(r.Losses, l)
		}
	}
	for _, p := range other.Sandboxes {
		if p.SandboxID == "" || !slices.ContainsFunc(r.Sandboxes, func(have SandboxDeletePreview) bool { return have.SandboxID == p.SandboxID }) {
			r.Sandboxes = append(r.Sandboxes, p)
		}
	}
}

// From is r as a machine told it, to pass on: its own folders get its name.
func (r ThreadDeletePreviewResult) From(machine string) ThreadDeletePreviewResult {
	r.Losses = slices.Clone(r.Losses)
	for i := range r.Losses {
		r.Losses[i].Machine = cmp.Or(r.Losses[i].Machine, machine, "another machine")
	}
	return r
}
