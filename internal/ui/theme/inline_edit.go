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

// InlineEdit renders a focused single-line field editing *draft in place of a
// label, with its text selected as it opens. Enter or clicking away commits;
// Escape, or the field leaving the view, cancels.
func InlineEdit(draft *string, o InlineEditOptions) ui.Element {
	p := Current()
	if o.FontSize == 0 {
		o.FontSize = 13
	}
	if o.FontWeight == 0 {
		o.FontWeight = 500
	}
	// TODO(mygo 1.0): .Background(p.Surface) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Border(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .FontSize(o.FontSize) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .FontWeight(o.FontWeight) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontWeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	in := ui.TextInput(draft).
		MaxLength(o.MaxLength).AutoFocus().
		Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Height(26), s.Padding(0, 6), s.Radius(ControlRadius), s.Background(p.Surface), s.BorderWidth(1), s.BorderColor(p.Accent), s.FontSize(o.FontSize), s.FontWeight(s.Weight(

			o.FontWeight)), s.TextColor(p.Text)).
		Label(o.Label)

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if selected := ui.Local(in, inlineEditSelectedKey{}, func() bool { return false }); selected != nil && !*selected {
		*selected = true
		in.SetTextSelection(0, utf8.RuneCountInString(*draft))
	}
	cancel := func() {
		if o.OnCancel != nil {
			o.OnCancel()
		}
	}
	// TODO(mygo 1.0): OnUnmount is gone: call ui.OnCleanup(fn) in the component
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
	in.OnFocusLeave(func() {
		commit()
	})
	return in
}
