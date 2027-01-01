package panes

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/browse"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// annotation is a browser tab's Annotate overlay. The page shows the
// overlay, where the user marks elements and regions; the app shows the
// comment and the send in a popover at the newest mark, over the page,
// which the page can neither read nor forge. Its fields but ops are used
// on the UI thread only; the signals are what the pane shows.
type annotation struct {
	annotating *ui.Signal[bool]
	// annotateRun numbers overlays: the page's ops name the overlay they
	// mean, and the answer of one stopped since, by the toggle, a send, a
	// navigation or the tab closing, is dropped.
	annotateRun    int
	annotateCancel context.CancelFunc
	// annotateHub is the hub epoch the overlay opened under.
	annotateHub uint64
	// sending is set while a send reads the marks and takes the
	// screenshot; the overlay's ending then is the send's to handle, and
	// endedWhileSending records it for when the send's answer lands.
	sending, endedWhileSending bool
	annotateComment            *ui.Signal[string]
	// annotateMarks is how many marks the overlay has, and annotatePop
	// where the newest shows in the page, in CSS pixels: the popover's
	// anchor, nil while it is closed. annotateSeq counts the marks'
	// changes, each focusing the comment again.
	annotateMarks *ui.Signal[int]
	annotatePop   *ui.Signal[*annotate.Rect]
	annotateSeq   *ui.Signal[int]
	popBox        ui.Element
	// pageBox is where the page shows in the pane: its width is the
	// view's in CSS pixels, which the screenshot is cropped by.
	pageBox ui.Element
	// ops runs the tab's overlay ops in the order they were asked for.
	ops opQueue
}

func newAnnotation() annotation {
	return annotation{
		annotating:      ui.NewSignal(false),
		annotateComment: ui.NewSignal(""),
		annotateMarks:   ui.NewSignal(0),
		annotatePop:     ui.NewSignal[*annotate.Rect](nil),
		annotateSeq:     ui.NewSignal(0),
	}
}

// opQueue runs jobs one at a time, in the order they were queued.
type opQueue struct {
	mu   sync.Mutex
	jobs []func()
	busy bool
}

func (q *opQueue) do(job func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, job)
	if q.busy {
		return
	}
	q.busy = true
	go func() {
		for {
			q.mu.Lock()
			if len(q.jobs) == 0 {
				q.busy = false
				q.mu.Unlock()
				return
			}
			job := q.jobs[0]
			q.jobs = q.jobs[1:]
			q.mu.Unlock()
			job()
		}
	}()
}

const (
	// overlayTimeout bounds opening and closing the overlay, reading its
	// marks and taking the screenshot.
	overlayTimeout = 5 * time.Second
	// repaint is how long the page gets to paint without the overlay
	// before the screenshot.
	repaint = 150 * time.Millisecond
	// markGap is the least time between asking the overlay for its marks:
	// a page answering at once, as only a forging one does, is asked at a
	// walk, not as fast as it answers.
	markGap = 100 * time.Millisecond
)

// toggleAnnotate opens the Annotate overlay in bt's page, or closes it.
func (m *Manager) toggleAnnotate(st *state.AppState, bt *browserTab, th annotate.Theme) {
	if bt.annotating.Peek() {
		bt.stopAnnotating(true)
		return
	}
	page := bt.page
	if page == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	bt.annotateRun++
	id := bt.annotateRun
	bt.annotating.Set(true)
	bt.annotateCancel = cancel
	bt.annotateHub = st.HubEpoch()
	bt.annotateComment.Set("")
	bt.annotateMarks.Set(0)
	bt.annotatePop.Set(nil)
	// ended ends overlay id for err, unless it was stopped since or a send
	// is handling it. Whatever ends it, the user, the page or a forged
	// answer, make sure the page shows it no more.
	ended := func(title string, err error) {
		stopped := ctx.Err() != nil // by the app, so no failure to show
		cancel()
		m.postUI(st, func() {
			if bt.annotateRun != id {
				return
			}
			if bt.sending {
				bt.endedWhileSending = true
				return
			}
			bt.stopAnnotating(true)
			if err != nil && !stopped {
				st.PushToast(state.ToastError, title, err.Error())
			}
		})
	}
	bt.ops.do(func() {
		octx, ocancel := context.WithTimeout(ctx, overlayTimeout)
		err := annotate.Open(octx, page, th, id)
		ocancel()
		if err != nil {
			ended("Couldn't annotate this page", err)
			return
		}
		go func() {
			seen := 0
			for {
				if ctx.Err() != nil { // stopped between asks
					ended("", nil)
					return
				}
				asked := time.Now()
				ev, err := annotate.Wait(ctx, page, id, seen)
				if err != nil || ev.Closed {
					ended("Annotating stopped", err)
					return
				}
				seen = ev.Seq
				m.postUI(st, func() {
					if bt.annotateRun != id {
						return
					}
					bt.annotateMarks.Set(ev.Count)
					bt.annotateSeq.Set(ev.Seq)
					// The overlay names the newest mark left; the popover
					// closes only once no mark is.
					if ev.Last != nil || ev.Count == 0 {
						bt.annotatePop.Set(ev.Last)
					}
				})
				select {
				case <-time.After(markGap - time.Since(asked)):
				case <-ctx.Done():
				}
			}
		}()
	})
}

// sendAnnotation reads the marks in bt's overlay, closing it, and adds them
// with the user's comment and a screenshot cropped to them to the chat.
// viewWidth is the page's width in the pane. With nothing marked, the
// overlay and comment stay for the user to mark something.
func (m *Manager) sendAnnotation(st *state.AppState, bt *browserTab, viewWidth float64) {
	page := bt.page
	if !bt.annotating.Peek() || bt.sending || page == nil {
		return
	}
	bt.sending = true
	// The comment and the URL are the app's: the page's word on either
	// could be anything.
	comment, url, hub, id := bt.annotateComment.Peek(), bt.url, bt.annotateHub, bt.annotateRun
	target := annotationTarget(st, bt.threadID)
	bt.ops.do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), overlayTimeout)
		defer cancel()
		a, err := annotate.Collect(ctx, page, id)
		var shot []byte
		var shown *annotate.Rect
		if err == nil {
			a.Comment, a.URL = comment, url
			if b, r, ok := cropShot(ctx, page, a, viewWidth); ok {
				shot, shown = b, &r
			}
		}
		m.postUI(st, func() {
			if st.HubEpoch() != hub || bt.annotateRun != id {
				return // stopped since, or the old hub's
			}
			ended := bt.endedWhileSending
			bt.sending, bt.endedWhileSending = false, false
			switch {
			case errors.Is(err, annotate.ErrNoMarks) && ended:
				bt.stopAnnotating(true) // closed while the marks were read
				return
			case errors.Is(err, annotate.ErrNoMarks):
				st.PushToast(state.ToastInfo, "Mark an element or region first", "")
				return
			case err != nil:
				bt.stopAnnotating(true)
				st.PushToast(state.ToastError, "Annotation not added", err.Error())
				return
			}
			bt.stopAnnotating(false) // Collect closed it
			name := fmt.Sprintf("browser-annotation-%d", time.Now().UnixNano())
			st.AddAnnotationToChat(target, name, annotate.Payload(a, shown, name+".png"), shot)
		})
	})
}

// annotationTarget is the thread whose composer an annotation from a tab
// of threadID goes to. A tab opened for no thread is in the "default"
// layout, whose composer nothing shows: its annotation goes to the thread
// on screen, or Home.
func annotationTarget(st *state.AppState, threadID string) string {
	if threadID != "" && threadID != "default" {
		return threadID
	}
	if r := st.ActiveRoute(); r.Kind == state.RouteThread {
		return r.ID
	}
	return ""
}

// stopAnnotating drops b's overlay: its answer is ignored from now on,
// and with closeOverlay the page is asked to remove it.
func (b *browserTab) stopAnnotating(closeOverlay bool) {
	if !b.annotating.Peek() {
		return
	}
	id := b.annotateRun
	b.annotateRun++
	b.sending, b.endedWhileSending = false, false
	b.annotating.Set(false)
	b.annotatePop.Set(nil)
	if b.annotateCancel != nil {
		b.annotateCancel()
		b.annotateCancel = nil
	}
	if page := b.page; closeOverlay && page != nil {
		b.ops.do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), overlayTimeout)
			defer cancel()
			_ = annotate.Stop(ctx, page, id)
		})
	}
}

// cropShot is a screenshot of page, taken once it has painted without the
// overlay, cropped to a's marks; ok is false when the page can't be
// captured or cropped.
func cropShot(ctx context.Context, page browse.Page, a annotate.Annotation, viewWidth float64) ([]byte, annotate.Rect, bool) {
	cp, ok := page.(browse.Capturer)
	if !ok {
		return nil, annotate.Rect{}, false
	}
	select {
	case <-time.After(repaint):
	case <-ctx.Done():
		return nil, annotate.Rect{}, false
	}
	png, err := cp.CapturePage(ctx)
	if err != nil {
		return nil, annotate.Rect{}, false
	}
	crop, r, err := annotate.Crop(png, a, viewWidth)
	if err != nil {
		return nil, annotate.Rect{}, false
	}
	return crop, r, true
}

// annotateTheme colours the overlay with the app's theme.
func annotateTheme(p theme.Palette) annotate.Theme {
	return annotate.Theme{
		Accent:     cssColor(p.Accent),
		AccentText: cssColor(p.AccentText),
		Surface:    cssColor(p.Popover),
		Text:       cssColor(p.Text),
		Muted:      cssColor(p.TextMuted),
		Border:     cssColor(p.PopoverBorder),
	}
}

func cssColor(c style.Color) string {
	return fmt.Sprintf("rgba(%d,%d,%d,%s)", c.R, c.G, c.B, strconv.FormatFloat(float64(c.A)/255, 'f', -1, 64))
}

// annotateButton is the browser toolbar's Annotate toggle. An overlay
// opened under another hub is stopped as the hub switches.
func (m *Manager) annotateButton(st *state.AppState, bt *browserTab, key string) {
	ui.Watch(func() uint64 {
		st.Track(state.DomainConnection)
		return st.HubEpoch()
	}, func(epoch, _ uint64) {
		if bt.annotating.Peek() && bt.annotateHub != epoch {
			bt.stopAnnotating(true)
		}
	})
	ui.Dynamic(func() {
		on := bt.annotating.Get()
		tip := "Annotate"
		if on {
			tip = "Stop annotating"
		}
		paneIconButton("br-annotate-"+key, "pencil.tip.crop.circle", tip, on).
			Disabled(func() bool {
				_ = bt.pageGen.Get()
				return bt.page == nil
			}).
			OnClick(func() { m.toggleAnnotate(st, bt, annotateTheme(theme.Current())) })
	})
}

const (
	// popoverWidth is the comment popover's width, less in a narrower pane.
	popoverWidth = 320
	// popoverHeight is its height until it has been laid out once.
	popoverHeight = 132
	// popoverGap is the room between it and its mark, popoverMargin that
	// between it and the page's edges.
	popoverGap    = 6
	popoverMargin = 8
)

// popoverAt is where a popover w×h goes by mark in a page box boxW×boxH:
// under the mark, over it without room under it, else at the box's bottom
// over the mark; moved along to stay in the box, popoverMargin in.
func popoverAt(mark annotate.Rect, boxW, boxH, w, h float64) (x, y float64) {
	within := func(v, hi float64) float64 { return math.Max(popoverMargin, math.Min(v, hi)) }
	x = within(mark.X, boxW-popoverMargin-w)
	below := mark.Y + mark.Height + popoverGap
	above := mark.Y - popoverGap - h
	switch {
	case below+h <= boxH-popoverMargin:
		y = below
	case above >= popoverMargin:
		y = above
	default:
		y = boxH - popoverMargin - h
	}
	return x, within(y, boxH-popoverMargin-h)
}

// opaque is c with no transparency, so the popover reads over any page.
func opaque(c style.Color) style.Color {
	c.A = 255
	return c
}

// annotatePopover is the comment and send of an open overlay, at its
// newest mark over the page: the app's, so the page can neither read nor
// forge them. Built inside the page's box, after the page.
func (m *Manager) annotatePopover(st *state.AppState, bt *browserTab, key string) {
	// The page's size, followed from when its box is built, so the popover
	// is placed right as it first shows.
	boxSize := bt.pageBox.Size()
	ui.Show(func() bool { return bt.annotating.Get() && bt.annotatePop.Get() != nil }, func() {
		send := func() { m.sendAnnotation(st, bt, float64(bt.pageBox.Bounds().W)) }
		pop := theme.SurfaceColumn(theme.Roles.Popover).Key("br-annotate-pop-"+key).Ref(&bt.popBox).
			Style(style.Position(style.Absolute), style.Padding(theme.Space8, 10), style.Gap(theme.Space8))
		// place is where the popover goes in the page's box, and how wide,
		// as the box, the popover's own height and the mark change.
		popSize := pop.Size()
		place := func() (x, y, w float64) {
			box := boxSize.Get()
			w = math.Min(popoverWidth, float64(box.Width)-2*popoverMargin)
			h := float64(popSize.Get().Height)
			if h <= 0 {
				h = popoverHeight
			}
			mark := bt.annotatePop.Get()
			if mark == nil {
				return 0, 0, w
			}
			x, y = popoverAt(*mark, float64(box.Width), float64(box.Height), w, h)
			return x, y, w
		}
		pop.Style(
			style.Left(func() float32 { x, _, _ := place(); return float32(x) }),
			style.Top(func() float32 { _, y, _ := place(); return float32(y) }),
			style.Width(func() float32 { _, _, w := place(); return float32(w) }),
		)
		theme.PopoverSurface(pop, ui.Untrack(theme.Current))
		pop.Style(style.Background(func() style.Color { return opaque(theme.Current().Popover) }))
		pop.Children(func() {
			// The field doesn't take the keyboard as a mark lands: the page
			// keeps it, for its V, R and Esc. A click on the field takes it.
			theme.Field(bt.annotateComment, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("What should change here?").
				OnSubmit(send).
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key != ui.KeyEscape {
						return false
					}
					bt.annotatePop.Set(nil) // the marks stay; the next one opens it again
					return true
				}).
				Key("br-annotate-comment-" + key).
				Label("What should change here?")
			ui.Row().Style(style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
				ui.Show(func() bool { return bt.annotateMarks.Get() > 1 }, func() {
					dynLabel(theme.Small, func() string { return fmt.Sprintf("%d marks", bt.annotateMarks.Get()) },
						func(p theme.Palette) style.Color { return p.TextMuted }).
						Style(style.SingleLine(true))
				})
				ui.Box().Style(style.Grow(1))
				paneButton("br-annotate-cancel-"+key, theme.ButtonGhost, "", "Cancel", false).
					OnClick(func() { bt.stopAnnotating(true) })
				paneButton("br-annotate-send-"+key, theme.ButtonPrimary, "", "Add to chat", false).OnClick(send)
			})
		})
	})
}
