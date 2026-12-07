package sysweb

import (
	"os"
	"runtime"
	"testing"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browse/conformance"
)

// The suite opens a window and runs the system's web view, so it runs
// only where NOVA_ENGINE_TESTS=1, on a desktop: the app's own event
// loop holds the main thread, and the tests run beside it.
var engine = os.Getenv("NOVA_ENGINE_TESTS") == "1"

// win is the window the suite's pages show in, shown the page it shows,
// and warm a page it places unseen, at opacity 0 inside a one-pixel clip,
// as the app's browser host does (panes.Manager.RenderBrowserHost).
var (
	win   *mygo.Window
	shown = ui.NewSignalFunc[browse.Page](nil, nil)
	warm  = ui.NewSignalFunc[browse.Page](nil, nil)
)

func init() {
	if engine {
		runtime.LockOSThread() // the event loop's
	}
}

func TestMain(m *testing.M) {
	if !engine {
		os.Exit(m.Run())
	}
	code := 0
	mygo.App.WhenReady(func() {
		win = mygo.NewWindow(mygo.WindowOptions{Title: "Nova engine conformance", Width: 900, Height: 640,
			Content: ui.View(func() {
				ui.Dynamic(func() {
					if p := shown.Get(); p != nil {
						p.Show().Style(s.Width(s.Fill), s.Height(s.Fill))
					}
				})
				ui.Dynamic(func() {
					if p := warm.Get(); p != nil {
						ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(1), s.Height(1), s.Overflow(s.Clip), s.Opacity(0)).Children(func() {
							p.Show().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(800), s.Height(500))
						})
					}
				})
			})})
		go func() {
			code = m.Run()
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		panic(err)
	}
	os.Exit(code)
}

// do runs fn on the window's thread and waits for it.
func do(fn func()) {
	done := make(chan struct{})
	win.Update(func() {
		defer close(done)
		fn()
	})
	<-done
}

func TestConformance(t *testing.T) {
	if !engine {
		t.Skip("NOVA_ENGINE_TESTS is not 1: the suite opens a window")
	}
	conformance.Run(t, conformance.Harness{
		Open: Opener(win),
		Do:   do,
		Show: func(p browse.Page) {
			shown.Set(p)
		},
	})
}
