package panes

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/browse"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// annotation is a browser tab's Annotate overlay. Its fields are used on
// the UI thread only.
type annotation struct {
	annotating bool
	// annotateRun numbers overlays, so the answer of one stopped since, by the
	// toggle, a navigation or the tab closing, is dropped.
	annotateRun    int
	annotateCancel context.CancelFunc
}

// overlayTimeout bounds closing the overlay and taking the screenshot.
const overlayTimeout = 5 * time.Second

// toggleAnnotate opens the Annotate overlay in bt's page, or closes it.
// What the user sends goes into bt's thread's composer as a fenced block,
// with a screenshot cropped to the marks.
func (m *Manager) toggleAnnotate(st *state.AppState, bt *browserTab, th annotate.Theme) {
	if bt.annotating {
		bt.stopAnnotating(true)
		return
	}
	page := bt.page
	if page == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	bt.annotateRun++
	run, threadID := bt.annotateRun, bt.threadID
	bt.annotating, bt.annotateCancel = true, cancel
	go func() {
		defer cancel()
		a, err := annotate.Start(ctx, page, th)
		var shot []byte
		if err == nil {
			shot = cropShot(ctx, page, a)
		}
		m.postUI(st, func() {
			if bt.annotateRun != run {
				return
			}
			bt.annotating, bt.annotateCancel = false, nil
			switch {
			case err == nil:
				var images [][]byte
				if shot != nil {
					images = append(images, shot)
				}
				st.AddBlockToChat(threadID, annotate.Block(a, shot != nil), images...)
			case errors.Is(err, annotate.ErrCanceled):
			default:
				st.PushToast(state.ToastError, "Annotation failed", err.Error())
			}
		})
	}()
}

// stopAnnotating drops bt's overlay: its answer is ignored from now on,
// and with closeOverlay the page is asked to remove it.
func (b *browserTab) stopAnnotating(closeOverlay bool) {
	if !b.annotating {
		return
	}
	b.annotateRun++
	b.annotating = false
	if b.annotateCancel != nil {
		b.annotateCancel()
		b.annotateCancel = nil
	}
	if page := b.page; closeOverlay && page != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), overlayTimeout)
			defer cancel()
			_ = annotate.Stop(ctx, page)
		}()
	}
}

// cropShot is a screenshot of page cropped to a's marks, or nil when the
// page can't be captured.
func cropShot(ctx context.Context, page browse.Page, a annotate.Annotation) []byte {
	cp, ok := page.(browse.Capturer)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, overlayTimeout)
	defer cancel()
	png, err := cp.CapturePage(ctx)
	if err != nil {
		return nil
	}
	crop, err := annotate.Crop(png, a)
	if err != nil {
		return nil
	}
	return crop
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

func cssColor(c ui.Color) string {
	return fmt.Sprintf("rgba(%d,%d,%d,%s)", c.R, c.G, c.B, strconv.FormatFloat(float64(c.A)/255, 'f', -1, 64))
}

// annotateButton is the browser toolbar's Annotate toggle.
func (m *Manager) annotateButton(c *ui.Context, st *state.AppState, bt *browserTab, key string, p theme.Palette) {
	tip := "Annotate"
	if bt.annotating {
		tip = "Stop annotating"
	}
	b := paneIconButton(c, "br-annotate-"+key, "pencil.tip.crop.circle", tip, bt.annotating)
	if bt.page == nil {
		b.Disabled(true)
	}
	b.OnClick(func() { m.toggleAnnotate(st, bt, annotateTheme(p)) })
}
