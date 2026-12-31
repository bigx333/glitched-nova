package panes

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
)

func TestDiffLayoutFitsTheWidth(t *testing.T) {
	m := NewManager()
	ds := m.diffsStateFor("a")
	for _, c := range []struct {
		w, side float32
		want    editor.DiffLayout
	}{{0, 220, editor.DiffSplit}, {900, 0, editor.DiffUnified}, {1100, 220, editor.DiffUnified}, {1100, 0, editor.DiffSplit}, {1400, 220, editor.DiffSplit}} {
		if ds.fitLayout(c.w, c.side); ds.layout.Peek() != c.want {
			t.Errorf("%v wide with a list of %v: %v, want %v", c.w, c.side, ds.layout.Peek(), c.want)
		}
	}
	ds.layoutPicked = true
	if ds.fitLayout(500, 0); ds.layout.Peek() != editor.DiffSplit {
		t.Error("the width overrides what the user picked")
	}
}

func TestNovaFolderClosedAndLast(t *testing.T) {
	m := NewManager()
	fs := m.filesStateFor("a")
	fs.rebuildTree([]protocol.FileEntry{{Path: ".nova/drive/x/notes.md"}, {Path: "src/a.go"}, {Path: "README.md"}})
	if want := []string{"src", "README.md", ".nova"}; !slices.Equal(fs.roots, want) {
		t.Errorf("roots %v, want %v", fs.roots, want)
	}
	if !fs.expanded.Has("src") || fs.expanded.Has(".nova") || fs.expanded.Has(".nova/drive") {
		t.Errorf("src open: %v, .nova open: %v", fs.expanded.Has("src"), fs.expanded.Has(".nova"))
	}
}
