package theme

import (
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
)

// InlineEditOptions configures InlineEdit.
type InlineEditOptions struct {
	Label      string
	MaxLength  int
	FontSize   float32
	FontWeight int
	// OnCommit runs on Enter and when the focus leaves the field.
	OnCommit func()
	// OnCancel runs on Escape and when the field leaves the view unsaved, as
	// its host stops rendering it.
	OnCancel func()
}

type inlineEditSelectedKey struct{}

// InlineEdit renders a focused single-line field editing *draft in place of a
// label, with its text selected as it opens. Enter or clicking away commits;
// Escape, or the field leaving the view, cancels.
func InlineEdit(c *ui.Context, draft *string, o InlineEditOptions) ui.Element {
	p := Current(c)
	if o.FontSize == 0 {
		o.FontSize = 13
	}
	if o.FontWeight == 0 {
		o.FontWeight = 500
	}
	in := ui.TextInput(c, draft).
		AutoFocus().
		Grow(1).
		Shrink(1).
		MinWidth(0).
		Height(26).
		Padding(0, 6).
		Radius(ControlRadius).
		Background(p.Surface).
		Border(1, p.Accent).
		FontSize(o.FontSize).
		FontWeight(o.FontWeight).
		TextColor(p.Text).
		MaxLength(o.MaxLength).
		Label(o.Label)

	if selected := ui.Local(in, inlineEditSelectedKey{}, func() bool { return false }); selected != nil && !*selected {
		*selected = true
		in.SetTextSelection(0, utf8.RuneCountInString(*draft))
	}
	cancel := func() {
		if o.OnCancel != nil {
			o.OnCancel()
		}
	}
	in.OnUnmount(cancel)
	commit := func() {
		if o.OnCommit != nil {
			o.OnCommit()
		}
	}
	in.OnSubmit(commit)
	in.OnTextKey(func(k ui.TextKey) bool {
		if k.Key != ui.KeyEscape {
			return false
		}
		cancel()
		return true
	})
	if in.FocusLeft() {
		commit()
	}
	return in
}
