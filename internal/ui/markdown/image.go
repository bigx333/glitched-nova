package markdown

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// imageEntry is an image loading or loaded.
type imageEntry struct {
	mu   sync.Mutex
	src  ui.ImageSource
	err  error
	done bool
}

// FileImages returns a LoadImage for the files of directory dir, which
// paths without a scheme are relative to: PNG, JPEG, GIF, WebP, BMP and
// SVG. Other addresses do not load.
func FileImages(dir string) func(url string) (ui.ImageSource, error) {
	return func(url string) (ui.ImageSource, error) {
		if strings.Contains(url, "://") || strings.HasPrefix(url, "data:") {
			return nil, os.ErrNotExist
		}
		path := strings.TrimPrefix(url, "file:")
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, filepath.FromSlash(path))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(filepath.Ext(path), ".svg") {
			return ui.ParseSVG(data)
		}
		return ui.DecodeBitmap(data)
	}
}

// image returns the image at url once loaded, starting to load it the
// first time.
func (st *viewState) image(url string) ui.ImageSource {
	c := ui.Current()
	o := st.o
	if o.LoadImage == nil || url == "" {
		return nil
	}
	v, loaded := o.images.LoadOrStore(url, &imageEntry{})
	e := v.(*imageEntry)
	if !loaded {
		// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
		load, services := o.LoadImage, c.Services()
		go func() {
			src, err := load(url)
			e.mu.Lock()
			e.src, e.err, e.done = src, err, true
			e.mu.Unlock()
			services.Invalidate()
		}()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.src
}

// images builds a paragraph of images alone: each as large as it is, at
// most as wide as the view, its description showing until it loads.
func (st *viewState) images(i int) ui.Element {
	c := ui.Current()
	th := &st.th
	in := st.doc.Inlines(i)
	// TODO(mygo 1.0): .Gap(th.em(0.5)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Gap(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	row := ui.Row().Style(style.Wrap(true), style.Gap(th.em(0.5)), style.AlignSelf(style.Stretch))
	return row.Children(func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for k := 0; k < len(in); k = in[k].Next {
			n := &in[k]
			if n.Kind != parser.Image {
				continue
			}
			alt := parser.PlainText(in[k+1 : n.Next])
			src := st.image(n.Dest)
			if src == nil || n.Pending {
				label := alt
				if label == "" {
					label = l10nIn(c.Locale()).Image()
				}
				// TODO(mygo 1.0): .Padding(th.em(0.5)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Radius(th.em(0.3)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Radius(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Background(th.CodeBackground) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ph := ui.Row().Style(style.Padding(th.em(0.5), th.em(0.75)), style.Radius(th.em(0.3)), style.Background(th.CodeBackground))
				ph.Role(ui.RoleImage).Label(alt)
				ph.Children(func() {
					// TODO(mygo 1.0): .TextColor(th.Muted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .FontSize(th.em(0.875)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(label).Style(style.TextColor(th.Muted), style.FontSize(th.em(0.875)))
				})
				continue
			}
			// TODO(mygo 1.0): .Radius(th.em(0.3)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Radius(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			img := ui.Image(src).Style(style.Radius(th.em(0.3)), style.MaxWidth(style.Percent(100))).Label(alt)
			var w, h float32
			switch s := src.(type) {
			case *ui.Bitmap:
				iw, ih := s.Size()
				w, h = float32(iw), float32(ih)
			case *ui.SVG:
				w, h = s.Size()
			}
			if w > 0 && h > 0 {
				// TODO(mygo 1.0): .AspectRatio is an attribute now: put s.AspectRatio(…) in the element's Style, given a signal or a function of the state
				img.AspectRatio(w / h)
			}
			if n.Title != "" {
				img.Tooltip(n.Title)
			}
		}
	})
}
