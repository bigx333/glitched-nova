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

// win is the window the suite's pages show in, and shown the page it
// shows.
var (
	win   *mygo.Window
	shown browse.Page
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
				if shown != nil {
					shown.Show().Style(s.Width(s.Fill), s.Height(s.Fill))
				}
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
			shown = p
			// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
			win.Invalidate()
		},
	})
}
