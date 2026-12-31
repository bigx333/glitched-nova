package server

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// recountTimeout is for one folder. The next one waits meanwhile.
const recountTimeout = time.Minute

// recounts are the folders whose uncommitted changes are to be counted again, one
// after the other: a folder that is saved to often is counted once for all saves
// that came meanwhile.
type recounts struct {
	mu     sync.Mutex
	queued []string
	wake   chan struct{}
}

func (r *recounts) signal() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

// recount asks for the count of dir, and doesn't wait for it.
func (r *recounts) recount(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	wake := r.signal()
	r.mu.Lock()
	if !slices.Contains(r.queued, dir) {
		r.queued = append(r.queued, dir)
	}
	r.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// next takes the folder that waits longest, or "" without one.
func (r *recounts) next() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queued) == 0 {
		return ""
	}
	dir := r.queued[0]
	r.queued = r.queued[1:]
	return dir
}

func (s *Server) recountUncommitted(ctx context.Context) {
	wake := s.uncommitted.signal()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		for dir := s.uncommitted.next(); dir != "" && ctx.Err() == nil; dir = s.uncommitted.next() {
			s.countUncommitted(ctx, dir)
		}
	}
}

// countUncommitted stores how much is uncommitted in dir, as Diffs shows it, and
// tells the apps if that is news. Only the one worker calls it, so that an older
// count never replaces a newer one.
func (s *Server) countUncommitted(ctx context.Context, dir string) {
	if s.checkGitDir(dir) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recountTimeout)
	defer cancel()
	stat, err := s.git.CountUncommitted(ctx, dir)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("count the uncommitted changes", "folder", dir, "err", err)
		}
		return
	}
	news, err := s.store.SetUncommitted(ctx, dir, stat)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("store the uncommitted changes", "folder", dir, "err", err)
		}
		return
	}
	if !news {
		return
	}
	s.engine.Hub().PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaGitChange,
		Timestamp: time.Now().UTC(),
		GitChange: &protocol.GitChangeDelta{WorktreePath: dir, Cause: "count", DiffStat: &stat},
	})
}

// compareUncommitted has dir counted again if its threads show another number than
// stat, which Diffs is about to show.
func (s *Server) compareUncommitted(ctx context.Context, dir string, stat protocol.DiffStat) {
	if same, err := s.store.UncommittedIs(ctx, dir, stat); err == nil && !same {
		s.uncommitted.recount(dir)
	}
}
