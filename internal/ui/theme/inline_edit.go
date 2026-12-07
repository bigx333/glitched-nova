package theme

import (
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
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

// InlineEdit renders a focused single-line field editing draft in place of a
// label, with its text selected as it opens. Enter or clicking away commits;
// Escape, or the field leaving the view without committing, cancels.
func InlineEdit(draft *ui.Signal[string], o InlineEditOptions) *ui.TextInputElement {
	if o.FontSize == 0 {
		o.FontSize = 13
	}
	if o.FontWeight == 0 {
		o.FontWeight = 500
	}
	in := ui.TextInput(draft).
		MaxLength(o.MaxLength)

	finished := false
	cancel := func() {
		if finished {
			return
		}
		finished = true
		if o.OnCancel != nil {
			o.OnCancel()
		}
	}
	commit := func() {
		if finished {
			return
		}
		finished = true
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
	in.SetTextSelection(0, utf8.RuneCountInString(draft.Peek()))

	in.Style(
		s.Grow(1),
		s.Shrink(1),
		s.MinWidth(0),
		s.Height(26),
		s.Padding(0, 6),
		s.Radius(ControlRadius),
		s.Background(func() s.Color { return Current().Surface }),
		s.BorderWidth(1),
		s.BorderColor(func() s.Color { return Current().Accent }),
		s.FontSize(o.FontSize),
		s.FontWeight(s.Weight(o.FontWeight)),
		s.TextColor(func() s.Color { return Current().Text }),
	).Label(o.Label).AutoFocus().OnFocusLeave(commit)

	ui.OnCleanup(cancel)
	return in
}
