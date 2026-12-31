package shell_test

import (
	"bytes"
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// toastDialogs opens each of the shell's dialogs, all of ui.DialogBase, which
// those of the pages are too.
var toastDialogs = map[string]func(st *state.AppState){
	"new captain": func(st *state.AppState) { st.OpenNewCaptainModal() },
	"add project": func(st *state.AppState) { st.OpenAddProjectModal("", "folder", nil) },
	"palette":     func(st *state.AppState) { st.ToggleCommandPalette("") },
	"confirm": func(st *state.AppState) {
		st.Modal = &state.ModalState{Title: "Remove project?", ConfirmLabel: "Remove", CancelLabel: "Cancel"}
		st.Touch(state.DomainModal)
	},
}

func toastTester(t *testing.T, dark bool, w, h float32) (*state.AppState, *ui.Tester) {
	st := seedTestState()
	st.ThemeMode = map[bool]string{true: "dark", false: "light"}[dark]
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, w, h)
	t.Cleanup(tt.Close)
	tt.SetDark(dark)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	return st, tt
}

// refuse shows the toast of a refused launch and returns where it is.
func refuse(t *testing.T, st *state.AppState, tt *ui.Tester) image.Rectangle {
	t.Helper()
	st.PushToast(state.ToastError, "Captain not started", "The machine refused the project's folder. Check its access, then try again.")
	settleToast(tt)
	title, ok := tt.Find("Captain not started")
	if !ok {
		t.Fatalf("no toast; texts=%q", tt.Texts())
	}
	im := tt.Image().Bounds()
	return image.Rect(im.Max.X-18-340, int(title.Y)-10, im.Max.X-18, im.Max.Y-18)
}

func settleToast(tt *ui.Tester) {
	for range 4 {
		tt.Frame()
		tt.Advance(150 * time.Millisecond)
	}
}

// A dialog and a toast that stay open through an appearance change should
// draw just as they would if opened in the new appearance, icons and all.
func TestOpenDialogAndToastFollowAppearance(t *testing.T) {
	open := func(dark bool) *ui.Tester {
		t.Helper()
		st := seedTestState()
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			shell.GlobalModal(st)
			shell.ToastStack(st)
		}, 800, 600)
		t.Cleanup(tt.Close)
		tt.SetReduceMotion(true)
		tt.SetDark(dark)
		st.Modal = &state.ModalState{Title: "Save changes?", Body: "The file has unsaved edits.", AltLabel: "Discard", ConfirmLabel: "Save"}
		st.Touch(state.DomainModal)
		st.PushStickyToastAction(state.ToastWarning, "Offline", "Changes are local.", "Retry", func() {})
		settleToast(tt)
		if !tt.HasText(st.Modal.Title) || !tt.HasText(st.Modal.Body) || !tt.HasText("Offline") {
			t.Fatalf("missing dialog or toast, texts=%q", tt.Texts())
		}
		if err := tt.Focus("Discard"); err != nil {
			t.Fatal(err)
		}
		return tt
	}
	light, dark := open(false), open(true)
	lightImg, darkImg := light.Image(), dark.Image()
	if bytes.Equal(lightImg.Pix, darkImg.Pix) {
		t.Fatal("Light and Dark look the same")
	}
	light.SetDark(true)
	dark.SetDark(false)
	settleFrame(light)
	settleFrame(dark)
	assertReactiveClean(t, light)
	assertReactiveClean(t, dark)
	if !light.Focused("Discard") || !dark.Focused("Discard") {
		t.Error("the dialog lost focus on the alternate action")
	}
	if !bytes.Equal(light.Image().Pix, darkImg.Pix) {
		t.Error("switching to Dark left the overlays with different colors than opening in Dark")
	}
	if !bytes.Equal(dark.Image().Pix, lightImg.Pix) {
		t.Error("switching to Light left the overlays with different colors than opening in Light")
	}
}

func TestDialogKeepsTypedTextAcrossAppearanceChanges(t *testing.T) {
	st, tt := toastTester(t, false, 1280, 800)
	st.OpenNewCaptainModal()
	settleToast(tt)
	if err := tt.Click("Captain name"); err != nil {
		t.Fatal(err)
	}
	tt.Type("Release")
	for _, mode := range []string{"dark", "light"} {
		st.SetThemeMode(mode)
		settleToast(tt)
		if got := tt.TextInputState().Text; got != "Release" {
			t.Fatalf("after switching to %s, the focused field contains %q", mode, got)
		}
	}
}

// A toast looks the same with a dialog as without one: neither the backdrop nor
// the dialog is over it, whichever of them came first.
func TestToastIsAboveEveryDialog(t *testing.T) {
	for name, open := range toastDialogs {
		for _, dark := range []bool{true, false} {
			for _, toastFirst := range []bool{true, false} {
				st, tt := toastTester(t, dark, 1440, 900)
				at := refuse(t, st, tt).Inset(12) // without the corners, where the page shows
				alone := tt.Image()
				if !toastFirst {
					st.DismissToast(st.Toasts[len(st.Toasts)-1].ID)
					settleToast(tt)
				}
				open(st)
				settleToast(tt)
				if !toastFirst {
					refuse(t, st, tt)
				}
				over, off := tt.Image(), 0
				if over.RGBAAt(300, 890) == alone.RGBAAt(300, 890) {
					t.Fatalf("%s: no backdrop, so no dialog is open", name)
				}
				for y := at.Min.Y; y < at.Max.Y; y++ {
					for x := at.Min.X; x < at.Max.X; x++ {
						if over.RGBAAt(x, y) != alone.RGBAAt(x, y) {
							off++
						}
					}
				}
				if off != 0 {
					t.Errorf("%s, dark %t, toast first %t: %d of %d pixels of the toast changed", name, dark, toastFirst, off, at.Dx()*at.Dy())
				}
			}
		}
	}
}

// The user goes on in the dialog: a toast takes no focus as it comes, is pressed
// or goes, and a press on it doesn't close the dialog.
func TestToastLeavesTheDialogAlone(t *testing.T) {
	st, tt := toastTester(t, true, 1440, 900)
	st.OpenNewCaptainModal()
	settleToast(tt)
	if err := tt.Click("Captain name"); err != nil {
		t.Fatal(err)
	}
	typed := ""
	still := func(when, text string) {
		t.Helper()
		tt.Type(text)
		tt.Frame()
		typed += text
		if !st.ShowNewCaptainModal {
			t.Fatalf("%s, the dialog closed", when)
		}
		if got := tt.TextInputState().Text; got != typed {
			t.Fatalf("%s, the field has %q, want %q", when, got, typed)
		}
	}
	still("before", "a")
	at := refuse(t, st, tt)
	still("as the toast came", "b")
	title, _ := tt.Find("Captain not started")
	for _, p := range []ui.Point{
		{X: float32(at.Min.X + 170), Y: float32(at.Max.Y) - 0.5}, // its border
		{X: float32(at.Min.X + 60), Y: float32(at.Max.Y - 4)},    // its padding
		{X: title.X + 5, Y: title.Y + title.H/2},                 // its text
	} {
		tt.ClickAt(p)
		tt.Frame()
		still("after a press on the toast", "c")
	}
	if len(st.Toasts) == 0 {
		t.Fatal("a press on the toast closed it")
	}
	dismiss, ok := tt.Find("Dismiss")
	if !ok {
		t.Fatal("the toast has no Dismiss")
	}
	tt.ClickAt(ui.Point{X: dismiss.X + dismiss.W/2, Y: dismiss.Y + dismiss.H/2})
	settleToast(tt)
	if tt.HasText("Captain not started") {
		t.Fatal("Dismiss left the toast")
	}
	still("after Dismiss", "d")
	refuse(t, st, tt)
	tt.Key(0, ui.KeyEscape) // with the pointer still on Dismiss: no tooltip takes it
	if st.ShowNewCaptainModal {
		t.Error("Escape no longer closes the dialog under a toast")
	}
}

// Even in the smallest window, two toasts leave the dialogs' buttons free.
func TestToastCoversNoDialogButton(t *testing.T) {
	for name, open := range toastDialogs {
		if name == "palette" {
			continue // A list that scrolls, without buttons.
		}
		for _, size := range [][2]float32{{900, 600}, {1280, 800}, {1440, 900}} {
			st, tt := toastTester(t, true, size[0], size[1])
			open(st)
			settleToast(tt)
			before, buttons := tt.AccessAll(), 0 // of the dialog alone: it hides what is behind it
			refuse(t, st, tt)
			at := refuse(t, st, tt) // from the first title, so of both
			for _, a := range before {
				if a.Role != ui.RoleButton {
					continue
				}
				buttons++
				b := image.Rect(int(a.Bounds.X), int(a.Bounds.Y), int(a.Bounds.X+a.Bounds.W), int(a.Bounds.Y+a.Bounds.H))
				if b.Overlaps(at) {
					t.Errorf("%s at %v: the toast at %v covers %q at %v", name, size, at, a.Name, b)
				}
			}
			if buttons == 0 {
				t.Errorf("%s at %v has no buttons", name, size)
			}
		}
	}
}

// The layer of the toasts outlives the view that made it, but not what it shows.
func TestToastsGoWithTheirView(t *testing.T) {
	st := seedTestState()
	on := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(on.Get, func() { shell.ToastStack(st) })
	}, 800, 600)
	t.Cleanup(tt.Close)
	for range 2 {
		on.Set(true)
		tt.Frame()
		st.PushToast(state.ToastInfo, "Still here", "")
		settleToast(tt)
		if !tt.HasText("Still here") {
			t.Fatal("no toast")
		}
		on.Set(false)
		settleToast(tt)
		if tt.HasText("Still here") {
			t.Fatal("the toast stayed without its view")
		}
	}
}

// With a dialog open, Tab goes round in it and never to a toast, whichever of
// them came first. Without one, a toast's buttons are in Tab's way.
func TestTabStaysInTheDialogUnderAToast(t *testing.T) {
	// tabbed returns the names of what Tab, or Shift+Tab, stops at.
	tabbed := func(tt *ui.Tester, mods ui.Modifiers) map[string]bool {
		names := map[string]bool{}
		for range 60 {
			tt.Key(mods, ui.KeyTab)
			tt.Frame()
			for _, a := range tt.AccessAll() {
				if a.Focused {
					names[a.Name] = true
				}
			}
		}
		return names
	}
	for name, open := range toastDialogs {
		for _, toastFirst := range []bool{true, false} {
			st, tt := toastTester(t, true, 1440, 900)
			acted := 0
			push := func() {
				st.PushStickyToastAction(state.ToastError, "Captain not started", "", "Try again", func() { acted++ })
				settleToast(tt)
			}
			if toastFirst {
				push()
			}
			open(st)
			settleToast(tt)
			if !toastFirst {
				push()
			}
			for _, mods := range []ui.Modifiers{0, ui.Shift} {
				got := tabbed(tt, mods)
				if len(got) == 0 || got["Try again"] || got["Dismiss"] {
					t.Errorf("%s, toast first %t: Tab stops at %v", name, toastFirst, got)
				}
			}
			if acted != 0 {
				t.Errorf("%s: Tab ran the toast's action", name)
			}
			for range 2 { // the first can close the tooltip of what has the focus
				tt.Key(0, ui.KeyEscape)
				settleToast(tt)
			}
			for _, mods := range []ui.Modifiers{0, ui.Shift} {
				if got := tabbed(tt, mods); !got["Try again"] || !got["Dismiss"] {
					t.Errorf("%s, toast first %t: with the dialog closed, Tab stops only at %v", name, toastFirst, got)
				}
			}
			if name != "new captain" {
				continue
			}
			// The action still takes a press, without the focus.
			open(st)
			settleToast(tt)
			if err := tt.Click("Captain name"); err != nil {
				t.Fatal(err)
			}
			if err := tt.Click("Try again"); err != nil {
				t.Fatal(err)
			}
			settleToast(tt)
			tt.Type("x")
			tt.Frame()
			if acted != 1 || tt.HasText("Try again") || !st.ShowNewCaptainModal || tt.TextInputState().Text != "x" {
				t.Errorf("a press on the action: ran %d times, dialog open %t, the field has %q", acted, st.ShowNewCaptainModal, tt.TextInputState().Text)
			}
		}
	}
}
