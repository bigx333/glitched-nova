package pulls

import (
	"fmt"

	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
)

// DiffOf returns what editor.DiffView shows of a changed file. Each view
// needs its own: one that goes clears the state it was given.
func DiffOf(f protocol.PullDiffFile, fontSize float32) *editor.DiffState {
	d := &editor.DiffState{
		Old:        editor.NewBuffer(f.OldContent),
		New:        editor.NewBuffer(f.NewContent),
		Font:       editor.Font{Family: "monospace", Size: fontSize},
		LineHeight: 1.45,
		Wrap:       true,
	}
	if lang := editor.LanguageFor(f.Path); lang != nil {
		d.Old.SetLanguage(lang)
		d.New.SetLanguage(lang)
	}
	if f.Patch == "" {
		return d
	}
	parsed, err := diffpatch.Parse(f.Patch)
	if err != nil || len(parsed) == 0 {
		parsed, err = diffpatch.Parse(fmt.Sprintf("--- a/%s\n+++ b/%s\n%s", f.Path, f.Path, f.Patch))
	}
	whole := f.OldContent != "" || f.NewContent != ""
	switch {
	case err == nil && len(parsed) > 0 && whole:
		_ = d.SetPatchFiles(parsed[0], f.OldContent, f.NewContent)
	case err == nil && len(parsed) > 0:
		d.SetPatch(parsed[0])
	case !whole:
		d.New = editor.NewBuffer(f.Patch)
	}
	return d
}
