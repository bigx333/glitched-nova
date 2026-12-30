package mobile

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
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
