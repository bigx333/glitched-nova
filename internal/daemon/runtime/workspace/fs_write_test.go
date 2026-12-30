package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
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
