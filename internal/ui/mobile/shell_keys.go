package mobile

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
)

// renderShellKeys shows the keys that a phone's keyboard doesn't have, above
// it. They leave the keyboard open.
func renderShellKeys(sh *phoneShell) {
	c := ui.Current()
	theme.Divider()
	edgeScroll(ui.ScrollView().Key("mobile-shell-keys").KeepFocus().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.NoShrink(true)), 8, 0, func() {
		key := func(id, text, icon, label string, press func()) {
			Button("mobile-shell-key-"+id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: text, Icon: icon, AccessLabel: label}).OnClick(func() {
				mygo.Haptics.Selection()
				press()
			})
		}
		typed := func(k terminals.Key) func() { return func() { sh.Press(k) } }
		key("esc", "Esc", "", "Escape", typed(terminals.KeyEsc))
		key("tab", "Tab", "", "Tab", typed(terminals.KeyTab))
		ui.DynamicOn(sh.Ctrl.Get, func(held bool) {
			ChoiceChip("mobile-shell-key-ctrl", ChoiceChipSpec{Label: "Ctrl", Selected: held}).OnClick(func() {
				mygo.Haptics.Selection()
				sh.ToggleCtrl()
			})
		})
		key("left", "", "arrow.left", "Left", typed(terminals.KeyLeft))
		key("down", "", "arrow.down", "Down", typed(terminals.KeyDown))
		key("up", "", "arrow.up", "Up", typed(terminals.KeyUp))
		key("right", "", "arrow.right", "Right", typed(terminals.KeyRight))
		key("paste", "Paste", "", "Paste", func() { sh.PasteText(c.Clipboard().Text()) })
	})
}

// endFind closes the bar to find text, and gives the keyboard back to the shell.
func (sh *phoneShell) endFind() {
	sh.finding.Set(false)
	sh.query.Set("")
	if sh.Term.Peek() != nil {
		sh.View.Focus()
	}
}

// renderShellFind shows the bar to find text in the shell's output.
func renderShellFind(sh *phoneShell) {
	var input *ui.TextInputElement
	ui.Watch(sh.query.Get, func(q, _ string) {
		if t := sh.Term.Peek(); t != nil {
			t.Search(q)
		}
	})
	// A new link brings a new terminal.
	ui.Watch(sh.Term.Get, func(t, _ *terminal.Terminal) {
		if t != nil {
			t.Search(sh.query.Peek())
		}
	})
	ui.OnCleanup(func() {
		if t := sh.Term.Peek(); t != nil {
			t.EndSearch()
		}
	})
	step := func(back bool) {
		t := sh.Term.Peek()
		switch {
		case t == nil:
		case back:
			t.SearchPrevious()
		default:
			t.SearchNext()
		}
	}
	ui.Row().Key("mobile-shell-find").KeepFocus().Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true), style.Padding(4, navPad, 4, ScreenMargin)).Children(func() {
		ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			input = Field("mobile-shell-find-in", sh.query, FieldSpec{Trailing: func() {
				ui.Show(func() bool { return sh.query.Get() != "" }, func() {
					LabelBind(Meta, func() string { return sh.SearchLabel(sh.query.Get()) }, style.Color{}).Style(style.SingleLine(true), style.NoShrink(true), style.Padding(0, 8, 0, 0))
				})
			}}).Placeholder("Find").ReturnKey(ui.ReturnSearch).OnSubmit(func() { step(false) })
			input.Label("Find in the shell")
		})
		navIconButton("mobile-shell-find-prev", "Previous match", func() {
			theme.Icon("chevron.left", IconNav, style.Palette.Text)
		}).OnClick(func() { step(true) })
		navIconButton("mobile-shell-find-next", "Next match", func() {
			theme.Icon("chevron.right", IconNav, style.Palette.Text)
		}).OnClick(func() { step(false) })
		navIconButton("mobile-shell-find-close", "Close find", func() {
			theme.Icon("xmark", IconNav, style.Palette.Text)
		}).OnClick(sh.endFind)
	})
	theme.Divider()
	ui.Current().Post(func() { input.Focus() })
}
