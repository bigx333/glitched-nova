package orchestrator

import (
	"context"
	"errors"
	"sync"

	"glitched-nova/internal/protocol"
)

// ErrFolderInUse is returned by ChangeProjectFolder while a thread or a worktree
// is being made in the project's folder.
var ErrFolderInUse = errors.New("a thread or a worktree is being made in the project")

// projectFolders keeps a project's folder from changing under what reads it.
type projectFolders struct {
	mu sync.Mutex
	at map[string]*folderUse
}

type folderUse struct {
	users   int
	changed chan struct{} // closed once the change is over, or nil without one
}

// UseProjectFolder waits for a change of a project's folder to end, and holds off
// the next one until done is called.
func (e *Engine) UseProjectFolder(projectID string) (done func()) {
	if projectID == "" {
		return func() {}
	}
	f := &e.projectFolders
	for {
		f.mu.Lock()
		u := f.of(projectID)
		if u.changed == nil {
			u.users++
			f.mu.Unlock()
			return func() {
				f.mu.Lock()
				u.users--
				f.drop(projectID)
				f.mu.Unlock()
			}
		}
		over := u.changed
		f.mu.Unlock()
		<-over
	}
}

// ChangeProjectFolder has change run while nothing reads the project's folder.
// Turns that were sent before it begins are on record as the active runs of
// their threads, which change has to look at. Later ones wait for it.
func (e *Engine) ChangeProjectFolder(projectID string, change func() error) error {
	f := &e.projectFolders
	f.mu.Lock()
	u := f.of(projectID)
	if u.users > 0 || u.changed != nil {
		f.mu.Unlock()
		return ErrFolderInUse
	}
	u.changed = make(chan struct{})
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		close(u.changed)
		u.changed = nil
		f.drop(projectID)
		f.mu.Unlock()
	}()
	return change()
}

func (f *projectFolders) of(projectID string) *folderUse {
	u := f.at[projectID]
	if u == nil {
		if f.at == nil {
			f.at = make(map[string]*folderUse)
		}
		u = &folderUse{}
		f.at[projectID] = u
	}
	return u
}

func (f *projectFolders) drop(projectID string) {
	if u := f.at[projectID]; u != nil && u.users == 0 && u.changed == nil {
		delete(f.at, projectID)
	}
}

// threadFolder reads the thread of a turn that starts, and the folder that it is
// to work in, once no change of that is under way.
func (e *Engine) threadFolder(ctx context.Context, threadID, instead string) (protocol.Thread, string, error) {
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil || instead != "" {
		return thread, instead, err
	}
	defer e.UseProjectFolder(thread.ProjectID)()
	if thread, err = e.store.GetThread(ctx, threadID); err != nil {
		return thread, "", err
	}
	return thread, e.resolveThreadCwd(ctx, thread), nil
}

// Working reports whether a thread's agent has a turn, or left something running
// that can begin one.
func (e *Engine) Working(threadID string) bool {
	return e.hasActiveRun(threadID) || e.compacting(threadID) || e.RestingStatus(threadID) == protocol.ThreadStatusBackground
}
