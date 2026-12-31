package state

import (
	"context"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// NoteUncommitted shows how much the hub found uncommitted in a folder on every
// thread that works there.
func (s *AppState) NoteUncommitted(hostID, folder string, stat protocol.DiffStat) {
	news := false
	s.eachThreadCopy(func(th *protocol.Thread) {
		if folder == "" || th.WorktreePath != folder || !s.SameHost(th.HostID, hostID) {
			return
		}
		if th.DiffStat == nil && stat == (protocol.DiffStat{}) || th.DiffStat != nil && *th.DiffStat == stat {
			return
		}
		ds := stat
		th.DiffStat = &ds
		news = true
	})
	if news {
		s.Touch(DomainThreads, DomainData)
	}
}

// WindowFocused says that the user is back at the window. They may have changed
// files elsewhere. Call it on the UI thread.
func (s *AppState) WindowFocused() {
	sig := s.ensureFocusSig()
	sig.Set(sig.Peek() + 1)
}

func (s *AppState) ensureFocusSig() *ui.Signal[uint64] {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	if s.focusSig == nil {
		s.focusSig = ui.NewSignal(uint64(0))
	}
	return s.focusSig
}

// WatchUncommitted has the hub count the changes of the thread on screen again
// when it is opened and when the user comes back to the window: Nova isn't told
// of changes made outside it. The hub counts when they save in Nova.
func (s *AppState) WatchUncommitted(run RunCall, onScreen func() string) {
	type moment struct {
		thread string
		focus  uint64
	}
	ui.Watch(func() moment {
		return moment{onScreen(), s.ensureFocusSig().Get()}
	}, func(now, _ moment) { s.recountUncommitted(run, now.thread) })
}

func (s *AppState) recountUncommitted(run RunCall, threadID string) {
	th, ok := s.KnownThread(threadID)
	if !ok || th.WorktreePath == "" || th.Kind == protocol.ThreadKindCaptain || IsPendingLaunchID(threadID) || s.MachineAsleep(th.HostID) {
		return
	}
	p := protocol.GitDiffParams{HostID: th.HostID, WorktreePath: th.WorktreePath, ThreadID: threadID, Recount: true}
	hub := s.PinHub()
	// The number comes as an event. Without an answer the old one stays.
	run(30*time.Second, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodGitDiff, p, nil)
	}, func(error) {})
}
