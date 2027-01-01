package git

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
)

// folderGate keeps Nova's git commands out of a worktree while it is deleted. Also
// one that only reads, such as status, writes the index anew, and git can't
// delete a folder in which files appear.
type folderGate struct {
	mu      sync.Mutex
	running map[string]int  // the commands in each folder
	closed  map[string]bool // the worktrees that are deleted now
	changed chan struct{}   // closed at the next change that may end a wait
}

func isIn(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, folder+string(filepath.Separator))
}

// enter waits while dir is in a worktree that is deleted. The command that follows
// calls leave when it ends.
func (g *folderGate) enter(ctx context.Context, dir string) (leave func(), err error) {
	if dir == "" {
		return func() {}, nil
	}
	dir = canonicalPath(dir)
	err = g.when(ctx, func() bool {
		for path := range g.closed {
			if isIn(dir, path) && ctx.Value(aloneIn{}) != path {
				return false
			}
		}
		if g.running == nil {
			g.running = map[string]int{}
		}
		g.running[dir]++
		return true
	})
	if err != nil {
		return nil, err
	}
	return func() {
		g.change(func() {
			if g.running[dir]--; g.running[dir] == 0 {
				delete(g.running, dir)
			}
		})
	}, nil
}

// shut keeps new commands out of a worktree until open, and waits for those that run.
func (g *folderGate) shut(ctx context.Context, worktree string) (open func(), err error) {
	err = g.when(ctx, func() bool {
		if g.closed[worktree] {
			return false
		}
		if g.closed == nil {
			g.closed = map[string]bool{}
		}
		g.closed[worktree] = true
		return true
	})
	if err != nil {
		return nil, err
	}
	open = func() { g.change(func() { delete(g.closed, worktree) }) }
	err = g.when(ctx, func() bool {
		for dir := range g.running {
			if isIn(dir, worktree) {
				return false
			}
		}
		return true
	})
	if err != nil {
		open()
		return nil, err
	}
	return open, nil
}

// aloneIn is the key of the worktree that the commands of a context may enter all the same.
type aloneIn struct{}

// alone runs do while no command of Nova's is in a worktree but those with do's context.
func (g *folderGate) alone(ctx context.Context, worktree string, do func(context.Context) error) error {
	open, err := g.shut(ctx, worktree)
	if err != nil {
		return err
	}
	defer open()
	return do(context.WithValue(ctx, aloneIn{}, worktree))
}

// when waits until ready, which runs with the lock held.
func (g *folderGate) when(ctx context.Context, ready func() bool) error {
	for {
		g.mu.Lock()
		if ready() {
			g.mu.Unlock()
			return nil
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		changed := g.changed
		g.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (g *folderGate) change(do func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	do()
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}
