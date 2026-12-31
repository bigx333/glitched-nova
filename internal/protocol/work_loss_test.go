package protocol

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The dialog names every folder that a yes is for; only the error text is short.
func TestEveryFolderIsNamed(t *testing.T) {
	var losses []WorkLoss
	for i := range 8 {
		losses = append(losses, WorkLoss{ID: fmt.Sprint("id", i), Path: fmt.Sprintf("/work/folder-%d", i), Changed: []string{"a"}, ChangedCount: 1})
	}
	if text := DescribeWorkLosses(losses); !strings.Contains(text, "/work/folder-7") {
		t.Errorf("the last folder is missing:\n%s", text)
	}
	err := NewWorkLossNeedsConfirm(losses...)
	if text := err.Error(); strings.Contains(text, "folder-6") || !strings.Contains(text, "2 more folders") {
		t.Errorf("got %s", text)
	}
	if got := WorkLossesToConfirm(err); len(got) != 8 {
		t.Errorf("got %d of 8", len(got))
	}
}

// A yes is for one sandbox, and for losing its messages only if that was asked.
func TestAYesIsForOneSandbox(t *testing.T) {
	saved := SandboxDeletePreview{SandboxID: "a", Copy: SandboxCopyCurrent}
	unsaved, removed, other := saved, saved, saved
	unsaved.Copy, removed.OnlyRemove, other.SandboxID = SandboxCopyFailed, true, "b"
	for _, c := range []struct {
		agreed, asked SandboxDeletePreview
		want          bool
	}{
		{saved, saved, true}, {unsaved, unsaved, true}, {removed, removed, true},
		{unsaved, saved, true}, // it could be copied after all
		{saved, unsaved, false}, {saved, removed, false}, {removed, saved, false}, {saved, other, false},
	} {
		p := ThreadDeleteParams{DeleteSandbox: true, AllowHistoryLoss: true, Agreed: []string{"work", c.agreed.AgreeID()}}
		if yes, byID := p.AgreesTo(c.asked); yes != c.want || !byID {
			t.Errorf("%s for %s: %v, %v", c.agreed.AgreeID(), c.asked.AgreeID(), yes, byID)
		}
	}
	if yes, byID := (ThreadDeleteParams{DeleteSandbox: true, Agreed: []string{"work"}}).AgreesTo(saved); yes || byID {
		t.Error("an app without IDs passes for one with them")
	}
}

func TestSandboxAgreementLimitsWorkAndHistorySeparately(t *testing.T) {
	idle := SandboxDeletePreview{SandboxID: "a", Copy: SandboxCopyCurrent}
	one, two, unknown, lost := idle, idle, idle, idle
	one.WorkingThreads, two.WorkingThreads = 1, 2
	unknown.WorkingUnknown, lost.Copy = true, SandboxCopyFailed
	for _, c := range []struct {
		agreed string
		ask    SandboxDeletePreview
		want   bool
	}{
		{idle.AgreeID(), one, false}, {one.AgreeID(), two, false},
		{two.AgreeID(), one, true}, {two.AgreeID(), idle, true},
		{two.AgreeID(), unknown, false}, {unknown.AgreeID(), unknown, true},
		{unknown.AgreeID(), one, false}, {one.AgreeID(), lost, false},
		{lost.AgreeID(), one, false}, {"sandbox-delete:a", idle, true},
		{"sandbox-delete:a", one, false}, {"sandbox-delete-unsaved:a", unknown, false},
		{"sandbox-delete-not-a-count:a", idle, false},
	} {
		p := ThreadDeleteParams{DeleteSandbox: true, AllowHistoryLoss: true, Agreed: []string{c.agreed}}
		if yes, byID := p.AgreesTo(c.ask); yes != c.want || !byID {
			t.Errorf("%s for %s: %v, %v", c.agreed, c.ask.AgreeID(), yes, byID)
		}
	}
	if idle.AgreeID() == "sandbox-delete:a" || lost.AgreeID() == "sandbox-delete-unsaved:a" {
		t.Fatal("an older hub would accept a confirmation limited to zero chats")
	}
}

func TestSandboxAgreementOnlyCoversTheListedLosses(t *testing.T) {
	p := SandboxDeletePreview{SandboxID: "a", Copy: SandboxCopyFailed, WorkingThreads: 1, LossIDs: []string{"run1", "chat1-end"}}
	id := p.AgreeID()
	for _, ids := range [][]string{{"run2", "chat1-end"}, {"run1", "chat1-new-end"}, {"run1", "chat1-end", "chat2-end"}} {
		p.LossIDs = ids
		if p.CoveredBy(id) {
			t.Errorf("the first answer covered %v", ids)
		}
	}
	p.LossIDs = []string{"run1"}
	if !p.CoveredBy(id) || p.CoveredBy("sandbox-delete-unsaved-1:a") {
		t.Error("only an answer naming the run should still count after the copy catches up")
	}
}

func TestSandboxAgreementKeepsKnownRunsWhenACallIsPending(t *testing.T) {
	p := SandboxDeletePreview{SandboxID: "box", WorkingThreads: 1, WorkingUnknown: true, LossIDs: []string{"run", "pending"}}
	yes := p.AgreeID()
	p.WorkingUnknown = false
	p.LossIDs = []string{"run"}
	if !p.CoveredBy(yes) {
		t.Error("the unfinished call ended, but the same approved run is still working")
	}
	p.LossIDs = []string{"another run"}
	if p.CoveredBy(yes) {
		t.Error("unknown activity authorized a different run")
	}
}

// The last answer about a sandbox is the one that counts.
func TestAgreeToReplacesWhatWasSaidBefore(t *testing.T) {
	a, b := SandboxDeletePreview{SandboxID: "a", Copy: SandboxCopyCurrent}, SandboxDeletePreview{SandboxID: "b", Copy: SandboxCopyCurrent}
	p := ThreadDeleteParams{Agreed: []string{"work"}}
	p.AgreeTo(a)
	p.AgreeTo(b)
	removable := a
	removable.OnlyRemove = true
	p.AgreeTo(removable)
	if yes, _ := p.AgreesTo(a); yes {
		t.Error("the old yes to deleting it still counts")
	}
	for _, still := range []SandboxDeletePreview{removable, b} {
		if yes, _ := p.AgreesTo(still); !yes {
			t.Errorf("no yes to %+v in %v", still, p.Agreed)
		}
	}
	if p.Agreed[0] != "work" {
		t.Errorf("the yes to the work is gone: %v", p.Agreed)
	}
}

func TestWorkLossFromKeepsWhereTheWorkIs(t *testing.T) {
	box := SandboxDeletePreview{SandboxID: "sb", Name: "box"}
	err := JoinNeedsConfirm(NewSandboxDeleteNeedsConfirm("lead", "hint", box), NewWorkLossNeedsConfirm(WorkLoss{ID: "a", Path: "/a"}, WorkLoss{ID: "b", Path: "/b", Machine: "third"}))
	got := WorkLossFrom(err, "worker")
	losses := WorkLossesToConfirm(got)
	if len(losses) != 2 || losses[0].Machine != "worker" || losses[1].Machine != "third" {
		t.Errorf("got %+v", losses)
	}
	if len(SandboxDeletesToConfirm(got)) != 1 || got.Error() != err.Error() {
		t.Errorf("the rest changed: %v", got)
	}
	if WorkLossesToConfirm(err)[0].Machine != "" {
		t.Error("it changed the original")
	}
	if other := NewRPCError(ErrCodeConflict, "no", false); WorkLossFrom(other, "worker") != error(other) {
		t.Error("another error changed")
	}
}

func TestARollbacksEditsAreNamed(t *testing.T) {
	at := time.Date(2026, 12, 31, 11, 5, 0, 0, time.Local)
	l := WorkLoss{ID: "r", Path: "/shop", Changed: []string{"a.go"}, ChangedCount: 1, RolledBack: &at}
	if got, want := DescribeWorkLosses([]WorkLoss{l}), "/shop:\nTaken out by the rollback of Dec 31, 11:05, and only in the copy that Nova kept: 1 file (a.go)."; got != want {
		t.Errorf("says %q, not %q", got, want)
	}
}
