package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Of several saves that began from the same version, one is made and the others
// are told of a conflict.
func TestConcurrentWritesFromOneVersion(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(root, root+"-link"); err != nil {
		t.Fatal(err)
	}
	ctx, roots := context.Background(), []string{root, root + "-link"}
	last, err := NewFS().WriteFile(ctx, root, "a.md", "first", "")
	if err != nil {
		t.Fatal(err)
	}
	for round := range 20 {
		var wg sync.WaitGroup
		errs := make([]error, 6)
		start := make(chan struct{})
		for i := range errs {
			wg.Go(func() {
				<-start
				_, errs[i] = NewFS().WriteFile(ctx, roots[i%2], "a.md", fmt.Sprint(round, " by ", i), last.SHA256)
			})
		}
		close(start)
		wg.Wait()
		won := -1
		for i, err := range errs {
			if err == nil && won < 0 {
				won = i
			} else if !errors.Is(err, ErrConflict) {
				t.Fatalf("round %d: %d was saved, and %d got %v", round, won, i, err)
			}
		}
		text, err := os.ReadFile(filepath.Join(root, "a.md"))
		if want := fmt.Sprint(round, " by ", won); won < 0 || err != nil || string(text) != want {
			t.Fatalf("the file is %q, want %q (%v)", text, want, err)
		}
		if last, err = NewFS().WriteFile(ctx, root, "a.md", "next", ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(writing.held) != 0 {
		t.Errorf("%d locks are left", len(writing.held))
	}
}

// A write whose caller gave up while it waited for another one changes nothing.
func TestWriteThatIsGivenUpInTheQueue(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a.md")
	if err := os.WriteFile(file, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	abs, err := NewFS().ResolvePath(root, "a.md", true)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := writing.lock(context.Background(), abs)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := NewFS().WriteFile(ctx, root, "a.md", "late", "")
		done <- err
	}()
	for waits := false; !waits; time.Sleep(time.Millisecond) {
		writing.mu.Lock()
		waits = writing.held[strings.ToLower(abs)].users == 2
		writing.mu.Unlock()
	}
	cancel()
	select {
	case err = <-done: // while the other one still has the file
	case <-time.After(10 * time.Second):
		t.Error("it still waits")
		unlock()
		err = <-done
		unlock = func() {}
	}
	unlock()
	if text, _ := os.ReadFile(file); !errors.Is(err, context.Canceled) || string(text) != "first" {
		t.Errorf("the file is %q, and the write ended with %v", text, err)
	}
	if len(writing.held) != 0 {
		t.Errorf("%d locks are left", len(writing.held))
	}
}

// The apps tell a folder that is gone from a file that is gone by this text.
func TestMissingRootIsNamed(t *testing.T) {
	root := t.TempDir()
	for dir, want := range map[string]bool{root: false, filepath.Join(root, "gone"): true} {
		_, err := NewFS().ReadFile(context.Background(), dir, "a.md", 0)
		if !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "workspace fs: resolve root") != want {
			t.Errorf("%s: %v", dir, err)
		}
	}
}
