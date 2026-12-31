package protocol

import (
	"fmt"
	"strings"
	"testing"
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
