package mobile

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// refusedScene is the New Captain sheet, long enough to scroll, after the hub's
// project turned out to have no remote to clone.
func refusedScene(w float32) func(g *mobileGallery) {
	return func(g *mobileGallery) {
		captainScene(w, false)(g)
		g.sh.NewCaptainError = "Selected project has no Git remote URL to clone into the sandbox."
		g.sh.touch()
	}
}

// longWhy is a reason as a tool on the hub can give it, longer than the sheet.
var longWhy = "fatal: the remote end hung up\n" + strings.Repeat("remote: the server refused the request because the repository is locked\n", 12) + "last line"

// keyboardScene is a refused form on a small phone, above the keyboard.
func keyboardScene(g *mobileGallery) {
	captainScene(320, false)(g)
	g.tt.Resize(320, 568)
	g.tt.SetInsets(20, 0, 260, 0)
	g.sh.NewCaptainError = longWhy
	g.sh.touch()
}

// inView fails unless all of text is between two heights of the screen.
func inView(t *testing.T, tt *ui.Tester, when, text string, top, bottom float32) {
	t.Helper()
	if !tt.HasText(text) {
		t.Fatalf("%s: no %q; texts=%q", when, text, tt.Texts())
	}
	if r := findRect(t, tt, text); r.H <= 0 || r.Y < top || r.Y+r.H > bottom {
		t.Errorf("%s: %q is at %v to %v, out of view: want it between %v and %v", when, text, r.Y, r.Y+r.H, top, bottom)
	}
}

// The reason why a Captain wasn't launched shows wherever the form is scrolled to.
func TestRefusedCaptainSaysWhy(t *testing.T) {
	const why = "Selected project has no Git remote URL to clone into the sandbox."
	for _, size := range [][2]float32{{390, 844}, {320, 568}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			hub, st, sh, tt := captainPhone(t)
			st.Projects[0].RepoIdentity = ""
			tt.Resize(size[0], size[1])
			advanceFrames(tt, time.Second)
			press(t, tt, "Launch Captain")
			advanceFrames(tt, time.Second)
			if sh.NewCaptainError != why {
				t.Fatalf("the error is %q", sh.NewCaptainError)
			}
			head := findRect(t, tt, "New Captain")
			for _, dy := range []float32{0, 5000, -5000} {
				tt.Scroll(ui.Point{X: size[0] / 2, Y: size[1] / 2}, 0, dy)
				advanceFrames(tt, time.Second)
				inView(t, tt, fmt.Sprintf("scrolled by %v", dy), why, head.Y, findRect(t, tt, "Launch Captain").Y)
			}
			// It was about that choice.
			sh.NewCaptainHostID = "cloud:boat"
			selectMobileCaptainHost(st, sh, "box")
			advanceFrames(tt, time.Second)
			wantNoTexts(t, tt, why)
			hub.mu.Lock()
			defer hub.mu.Unlock()
			for _, c := range hub.rpcCalls {
				if _, ok := c.Params.(protocol.LaunchStartParams); ok {
					t.Error("it was launched")
				}
			}
		})
	}
}

// A long reason leaves the button its place above the keyboard, and scrolls.
func TestLongReasonLeavesTheButton(t *testing.T) {
	_, _, sh, tt := captainPhone(t)
	tt.Resize(320, 568)
	tt.SetInsets(20, 0, 260, 0)
	sh.NewCaptainError = longWhy
	sh.touch()
	advanceFrames(tt, time.Second)
	button := findRect(t, tt, "Launch Captain")
	if button.Y+button.H > 568-260 {
		t.Fatalf("the button is at %+v, the keyboard from %v", button, 568-260)
	}
	sheet, text := findRect(t, tt, "New Captain"), findRect(t, tt, longWhy)
	if text.Y < sheet.Y || text.Y+text.H < button.Y {
		t.Fatalf("the reason is at %+v, not cut between %v and %v", text, sheet.Y, button.Y)
	}
	tt.Scroll(ui.Point{X: 160, Y: text.Y + 10}, 0, 5000)
	advanceFrames(tt, time.Second)
	if end := findRect(t, tt, longWhy); end.Y+end.H > button.Y {
		t.Errorf("its end can't be read: %+v, the button from %v", end, button.Y)
	}
}

// What came of a project that the user has left the tab or the machine of isn't
// said there, as if it were about what is on the screen now.
func TestRefusedProjectElsewhere(t *testing.T) {
	const why = "The address can't be reached."
	for name, leave := range map[string]func(sh *Shell){
		"stays":   func(*Shell) {},
		"tab":     func(sh *Shell) { sh.ProjectSheetMode = 0 },
		"machine": func(sh *Shell) { sh.DraftHostID = "box" },
	} {
		t.Run(name, func(t *testing.T) {
			_, st, sh, tt := captainPhone(t)
			sh.newCaptainSheetSig.Set(false)
			sh.NewCaptainSheetOpen = false
			sh.ActiveTab, sh.ComposingNew = TabChat, true
			sh.ProjectSheetOpen, sh.ProjectSheetMode = true, 3
			sh.Sync()
			advanceFrames(tt, time.Second)
			session := sh.startProjectAction(st, "acme/app")
			leave(sh)
			sh.touch()
			advanceFrames(tt, time.Second)
			sh.endProjectAction(st, session, errors.New(why))
			advanceFrames(tt, time.Second)
			here, toast := sh.ProjectActionStatus == why, lastToastBody(st) == "acme/app: "+why
			if want := name == "stays"; here != want || toast == want {
				t.Errorf("in the sheet %v, as a toast %v (%q)", here, toast, lastToastBody(st))
			}
		})
	}
}

// A toast is above the sheets, whether it comes before or after one, and takes
// neither the focus nor the sheet away.
func TestToastAboveSheets(t *testing.T) {
	const title = "Create file failed"
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprintf("toast first %v", first), func(t *testing.T) {
			_, st, sh, tt := captainPhone(t)
			tt.Resize(390, 844)
			tt.SetInsets(47, 0, 34, 0)
			sh.newCaptainSheetSig.Set(false)
			advanceFrames(tt, time.Second)
			if first {
				st.PushToast(state.ToastError, title, "The name is taken.")
				advanceFrames(tt, time.Second)
				if r := findRect(t, tt, title); r.Y < 500 {
					t.Errorf("without a sheet, the toast is at %+v", r)
				}
			}
			openMobileNewCaptainSheet(st, sh)
			advanceFrames(tt, time.Second)
			if r := findRect(t, tt, "Launch Captain"); first && findRect(t, tt, title).Y > r.Y {
				t.Error("the toast didn't move clear of the button")
			}
			if err := tt.Focus("Captain name"); err != nil {
				t.Fatal(err)
			}
			tt.SetInsets(47, 0, 336, 0)
			if !first {
				st.PushToast(state.ToastError, title, "The name is taken.")
			}
			advanceFrames(tt, time.Second)
			toast := findRect(t, tt, "The name is taken.")
			if button := findRect(t, tt, "Launch Captain"); toast.Y < 844/3 || toast.Y+toast.H > button.Y {
				t.Errorf("the toast is at %+v, the button at %+v", toast, button)
			}
			if !tt.Focused("Captain name") {
				t.Error("the toast took the focus")
			}
			if err := tt.Click(title); err != nil || len(st.Toasts) != 0 {
				t.Errorf("a tap didn't reach the toast: %v, %d left", err, len(st.Toasts))
			}
			advanceFrames(tt, time.Second)
			if tt.HasText(title) || !sh.newCaptainSheetSig.Peek() {
				t.Errorf("after the tap: the toast %v, the sheet %v", tt.HasText(title), sh.newCaptainSheetSig.Peek())
			}
			if !tt.Focused("Captain name") {
				t.Error("the tap closed the keyboard")
			}
		})
	}
	// Above a sheet that leaves it the room, also with its whole text.
	for _, height := range []float32{568, 844} {
		t.Run(fmt.Sprintf("a short sheet at %v", height), func(t *testing.T) {
			_, st, sh, tt := captainPhone(t)
			sh.newCaptainSheetSig.Set(false)
			tt.Resize(390, height)
			tt.SetInsets(47, 0, 34, 0)
			ds := perHub(sh, newDriveUI)
			sh.openPage(drivePage, "")
			advanceFrames(tt, time.Second)
			ds.newSheet.Set(true)
			why := strings.Repeat("The name is taken. ", 40)
			st.PushToast(state.ToastError, title, why)
			advanceFrames(tt, time.Second)
			sheet := height * 0.4 // where it begins
			if r := findRect(t, tt, title); r.Y < 47 || r.Y > sheet-40 {
				t.Errorf("the toast is at %+v, the sheet from %v", r, sheet)
			}
			tapByLabel(t, tt, title)
			advanceFrames(tt, time.Second)
			if r := findRect(t, tt, title); !st.ToastOpen(st.Toasts[0].ID) || r.Y < 47 || r.Y > sheet-40 {
				t.Errorf("its whole text begins at %+v", r)
			}
		})
	}
	t.Run("as the sheet closes", func(t *testing.T) {
		_, st, sh, tt := captainPhone(t)
		tt.Resize(390, 844)
		tt.SetInsets(47, 0, 34, 0)
		advanceFrames(tt, time.Second)
		sh.newCaptainSheetSig.Set(false)
		st.PushToast(state.ToastSuccess, title, "")
		advanceFrames(tt, time.Second)
		if r := findRect(t, tt, title); r.Y < 500 {
			t.Errorf("the toast is at %+v, as if there were a sheet", r)
		}
	})
	t.Run("it goes by itself", func(t *testing.T) {
		_, st, _, tt := captainPhone(t)
		if err := tt.Focus("Captain name"); err != nil {
			t.Fatal(err)
		}
		st.PushToast(state.ToastInfo, title, "")
		advanceFrames(tt, time.Second)
		st.PruneExpiredToasts(time.Now().Add(time.Hour))
		st.Touch(state.DomainToasts)
		advanceFrames(tt, time.Second)
		if tt.HasText(title) || !tt.Focused("Captain name") {
			t.Errorf("the toast %v, the focus %v", tt.HasText(title), tt.Focused("Captain name"))
		}
	})
}

// A toast is in the part of the window that the keyboard leaves, also where that
// is hardly higher than the toast.
func TestToastFitsAboveTheKeyboard(t *testing.T) {
	const title = "Create file failed"
	why := strings.Repeat("The name is taken. ", 40)
	for _, at := range []string{"a page", "a chat", "a tall sheet", "a short sheet"} {
		for _, keyboard := range []float32{180, 250} {
			t.Run(fmt.Sprintf("%s, %v", at, keyboard), func(t *testing.T) {
				_, st, sh, tt := captainPhone(t)
				if at != "a tall sheet" {
					sh.newCaptainSheetSig.Set(false)
				}
				switch at {
				case "a chat":
					messagesLoaded(st, sh, "th-1")
					sh.openThread(st, "th-1")
				case "a short sheet":
					sh.openPage(drivePage, "")
					advanceFrames(tt, time.Second)
					perHub(sh, newDriveUI).newSheet.Set(true)
				}
				tt.Resize(568, 320)
				tt.SetInsets(0, 0, keyboard, 0)
				advanceFrames(tt, time.Second)
				st.PushToast(state.ToastError, title, why)
				advanceFrames(tt, time.Second)
				const padding = 10
				fits := func(when, last string) {
					t.Helper()
					top, end := findRect(t, tt, title), findRect(t, tt, last)
					if top.Y < padding-1 || end.Y+end.H > 320-keyboard-padding+1 {
						t.Errorf("%s its texts are from %+v to %+v, the keyboard from %v", when, top, end, 320-keyboard)
					}
				}
				fits("at first", why)
				tapByLabel(t, tt, title)
				advanceFrames(tt, time.Second)
				if !st.ToastOpen(st.Toasts[0].ID) {
					t.Fatal("the tap didn't show the whole text")
				}
				fits("opened", title)
			})
		}
	}
}

// The Shell knows the sheets of its window, and only while they are open.
func TestShellKnowsItsOpenSheets(t *testing.T) {
	_, _, sh, tt := captainPhone(t)
	_, _, other, _ := faultRig(t)
	if n, m := len(sh.sheets.Peek().list), len(other.sheets.Peek().list); n != 1 || m != 0 {
		t.Fatalf("%d sheets are open, and %d in the other window", n, m)
	}
	tt.Close()
	if n := len(sh.sheets.Peek().list); n != 0 {
		t.Errorf("%d are open in a closed window", n)
	}
}

// A toast moves in and out, on a page and over a sheet.
func TestToastMoves(t *testing.T) {
	for _, sheet := range []bool{false, true} {
		_, st, sh, tt := faultRig(t) // on a page where nothing else moves
		tt.Resize(390, 844)
		if sheet {
			openMobileNewCaptainSheet(st, sh)
		}
		advanceFrames(tt, time.Second)
		look := func(after time.Duration) []uint8 {
			advanceFrames(tt, after)
			return tt.Image().Pix
		}
		empty := look(0)
		st.PushToast(state.ToastInfo, "Hello", "there")
		in, rest := look(50*time.Millisecond), look(time.Second)
		st.DismissToast(st.Toasts[0].ID)
		out, end := look(50*time.Millisecond), look(time.Second)
		if slices.Equal(in, rest) || slices.Equal(rest, empty) {
			t.Errorf("sheet %v: the toast is there at once, or never", sheet)
		}
		if slices.Equal(out, empty) || !slices.Equal(end, empty) {
			t.Errorf("sheet %v: the toast is gone at once, or never", sheet)
		}
	}
}

// What came of adding a project shows on each tab, however far down the row was
// that was tapped.
func TestRefusedProjectSaysWhy(t *testing.T) {
	const why = "The folder is not a Git repository."
	_, st, sh, tt := captainPhone(t)
	sh.newCaptainSheetSig.Set(false)
	sh.NewCaptainSheetOpen = false
	tt.Resize(390, 568)
	sh.ProjectSheetOpen = true
	sh.Sync()
	advanceFrames(tt, time.Second)
	for i, tab := range []string{"GitHub", "Browse", "Clone URL"} {
		sh.ProjectSheetMode = i + 1
		sh.touch()
		advanceFrames(tt, time.Second)
		sh.ProjectCheckouts, sh.ProjectCheckoutsLoading, sh.ProjectCheckoutsShowAll = nil, false, true
		for n := range 12 { // rows to attach, longer than the screen
			sh.ProjectCheckouts = append(sh.ProjectCheckouts, protocol.CheckoutInfo{Path: fmt.Sprintf("/srv/repo-%d", n)})
		}
		sh.endProjectAction(st, sh.startProjectAction(st, "acme/app"), errors.New(why))
		advanceFrames(tt, time.Second)
		tt.Scroll(ui.Point{X: 195, Y: 480}, 0, 5000)
		advanceFrames(tt, time.Second)
		tabs := findRect(t, tt, tab)
		inView(t, tt, tab, why, tabs.Y+tabs.H, 568)
		if n := strings.Count(allText(tt), why); n != 1 {
			t.Errorf("%s: it is there %d times", tab, n)
		}
	}
}

// The form of an MCP server keeps its button and the reason above what scrolls.
func TestRefusedMCPServerSaysWhy(t *testing.T) {
	_, st, sh, tt := captainPhone(t)
	sh.newCaptainSheetSig.Set(false)
	sh.NewCaptainSheetOpen = false
	tt.Resize(390, 330) // as a keyboard leaves it
	es := perHub(sh, newExploreUI)
	es.form.Set(true)
	es.problem.Set("the name is taken")
	st.Notify()
	advanceFrames(tt, time.Second)
	tt.Scroll(ui.Point{X: 195, Y: 280}, 0, 5000)
	advanceFrames(tt, time.Second)
	head := findRect(t, tt, "Add MCP server")
	inView(t, tt, "at the end", "Not saved. the name is taken", head.Y+head.H, 330)
}
