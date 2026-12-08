package panes

import "testing"

// TestPruneOfDetachedPageDoesNotBumpFloat: pruning a thread whose page is
// already detached changes nothing, so it doesn't tell the floats and the
// header globe to look again.
func TestPruneOfDetachedPageDoesNotBumpFloat(t *testing.T) {
	m := NewManager()
	defer m.Close()
	bt := m.browserTabForPane("th", "tab-1", "http://x.example/")
	bt.userFloat = true // kept as its pane tab goes
	m.PruneThread("th", nil)
	if !bt.detached {
		t.Fatal("the user's float wasn't kept, detached, as its pane tab went")
	}
	rev := m.floatSig().Peek()
	for range 5 {
		m.PruneThread("th", nil)
	}
	if got := m.floatSig().Peek() - rev; got != 0 {
		t.Fatalf("5 prunes of a detached page bumped the floats %d times, want 0", got)
	}
}
