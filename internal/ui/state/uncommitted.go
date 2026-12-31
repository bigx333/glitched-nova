package state

import (
	"context"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// ThreadFolder is the folder that a thread works in: its own or its project's. It is
// never another project's: what is written, committed or deleted there would be
// someone else's.
func (s *AppState) ThreadFolder(th *protocol.Thread) string {
	if th == nil {
		return ""
	}
	if strings.TrimSpace(th.WorktreePath) != "" {
		return th.WorktreePath
	}
	pr, _ := s.ProjectOfThread(th)
	return pr.RootPath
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
		p     protocol.GitDiffParams
		focus uint64
	}
	ui.Watch(func() moment {
		_ = s.Track(DomainThreads, DomainData)
		return moment{s.recountParams(onScreen()), s.ensureFocusSig().Get()}
	}, func(now, _ moment) {
		if now.p.WorktreePath == "" {
			return
		}
		hub := s.PinHub()
		// The number comes as an event. Without an answer the old one stays.
		run(30*time.Second, func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodGitDiff, now.p, nil)
		}, func(error) {})
	})
}

// recountParams asks for a new count for a thread. They have no folder if there is
// nothing to count, or not yet.
func (s *AppState) recountParams(threadID string) protocol.GitDiffParams {
	th, ok := s.KnownThread(threadID)
	if !ok || th.Kind == protocol.ThreadKindCaptain || IsPendingLaunchID(threadID) || s.MachineAsleep(th.HostID) {
		return protocol.GitDiffParams{}
	}
	return protocol.GitDiffParams{HostID: th.HostID, WorktreePath: s.ThreadFolder(th), ThreadID: threadID, Recount: true}
}
