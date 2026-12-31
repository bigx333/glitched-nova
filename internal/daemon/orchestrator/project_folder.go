package orchestrator

import (
	"context"
	"errors"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// ErrFolderInUse is returned by ChangeFolders if threads or worktrees are being
// made all the time that it waits.
var ErrFolderInUse = errors.New("a thread or a worktree is being made")

// folderUse keeps the folders of projects from changing between the moment that
// something reads one and the moment that what it makes there is stored.
type folderUse struct {
	mu      sync.Mutex
	users   int
	changed chan struct{} // closed once the change is over, or nil without one
}

// UseFolders waits for a change of a project's folder to end, and holds off the
// next one until done is called. A user may call it again before that.
func (e *Engine) UseFolders() (done func()) {
	f := &e.folderUse
	for {
		f.mu.Lock()
		over := f.changed
		if over == nil {
			f.users++
			f.mu.Unlock()
			return func() {
				f.mu.Lock()
				f.users--
				f.mu.Unlock()
			}
		}
		f.mu.Unlock()
		<-over
	}
}

// ChangeFolders has change run while nothing uses the folders, one at a time.
// Turns that were sent before it begins are on record as the active runs of
// their threads, which change has to look at. Later ones wait for it.
func (e *Engine) ChangeFolders(change func() error) error {
	f := &e.folderUse
	over := make(chan struct{})
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		free := f.users == 0 && f.changed == nil
		if free {
			f.changed = over
		}
		f.mu.Unlock()
		if free {
			break
		}
		if time.Now().After(until) {
			return ErrFolderInUse
		}
	}
	defer func() {
		f.mu.Lock()
		f.changed = nil
		f.mu.Unlock()
		close(over)
	}()
	return change()
}

// threadFolder reads the thread of a turn that starts, and the folder that it is
// to work in, once no change of that is under way.
func (e *Engine) threadFolder(ctx context.Context, threadID, instead string) (protocol.Thread, string, error) {
	defer e.UseFolders()()
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || instead != "" {
		return thread, instead, err
	}
	return thread, e.resolveThreadCwd(ctx, thread), nil
}

// Working reports whether a thread's agent has a turn, or left something running
// that can begin one.
func (e *Engine) Working(threadID string) bool {
	return e.hasActiveRun(threadID) || e.compacting(threadID) || e.RestingStatus(threadID) == protocol.ThreadStatusBackground
}
