package visuals

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

const (
	defaultMaxImageCacheEntries = 32
	singleImageMaxWidth         = 720
	singleImageMaxHeight        = 440
	galleryRowHeight            = 200
	// imageLoadTimeout bounds an ImageItem.Load: the file can be as large as
	// protocol.MaxAttachmentBytes and come from a remote hub.
	imageLoadTimeout = 2 * time.Minute
)

// imageLoad is one fetch in flight. What it brings is dropped if the cache no
// longer waits for it.
type imageLoad struct{ cancel context.CancelFunc }

// ImageItem describes one inline image artifact rendered individually or inside
// a multi-image gallery group.
type ImageItem struct {
	ID           string
	Version      int
	Title        string
	Description  string
	Width        int
	Height       int
	ContentType  string
	FallbackPath string

	// Load, when set, loads the image instead of the cache's fetcher, for one
	// that isn't a visual artifact. It runs on the UI thread, and the function
	// it returns off it. The error is shown to the user as it is.
	Load func() ImageLoader
	// Reloads offers to load the image again, for a file that may change.
	Reloads bool
}

// ImageLoader reads an image file.
type ImageLoader func(ctx context.Context) (LoadedImage, error)

// LoadedImage is an image file as an ImageLoader read it.
type LoadedImage struct {
	Data []byte
	// LocalPath is where the file is on this computer, "" if it isn't.
	LocalPath string
}

// CachedImage holds a decoded image source (bitmap or SVG) and its intrinsic size.
type CachedImage struct {
	Bitmap *ui.Bitmap
	SVG    *ui.SVG
	Width  int
	Height int
	Err    string
	// LocalPath is LoadedImage.LocalPath, also of an image that did not decode.
	LocalPath string

	failedAt time.Time // of a load that may work another time
}

// Valid reports whether c holds a decoded bitmap or SVG.
func (c CachedImage) Valid() bool {
	return c.Bitmap != nil || c.SVG != nil
}

func (c CachedImage) imageElement() *ui.ImageElement {
	if c.Bitmap != nil {
		return ui.Image(c.Bitmap)
	}
	if c.SVG != nil {
		return ui.Image(c.SVG)
	}
	return ui.Image((*ui.Bitmap)(nil))
}

// ImageCache is a bounded LRU cache of decoded image bitmaps fetched async off
// the UI thread through ArtifactFetcher.
type ImageCache struct {
	mu       sync.Mutex
	fetcher  ArtifactFetcher
	onUI     func(func())
	lru      *lruCache[CachedImage]
	loading  map[string]*imageLoad
	rev      *ui.Signal[uint64]
	closed   bool
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

// NewImageCache creates an ImageCache with maxEntries (default 32).
func NewImageCache(fetcher ArtifactFetcher, onUI func(func()), maxEntries int) *ImageCache {
	if maxEntries <= 0 {
		maxEntries = defaultMaxImageCacheEntries
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &ImageCache{
		fetcher:  fetcher,
		onUI:     onUI,
		lru:      newLRUCache[CachedImage](maxEntries),
		loading:  make(map[string]*imageLoad),
		rev:      ui.NewSignal(uint64(0)),
		bgCtx:    bgCtx,
		bgCancel: bgCancel,
	}
}

// Rev returns the reactive revision signal bumped whenever an async image finishes decoding.
func (c *ImageCache) Rev() *ui.Signal[uint64] { return c.rev }

// Len returns the number of entries currently held in the cache.
func (c *ImageCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lru.len()
}

// Put stores a pre-decoded bitmap directly into the cache and notifies UI listeners.
func (c *ImageCache) Put(id string, version int, bmp *ui.Bitmap) {
	if version <= 0 {
		version = 1
	}
	w, h := 0, 0
	if bmp != nil {
		w, h = bmp.Size()
	}
	entry := CachedImage{Bitmap: bmp, Width: w, Height: h}
	c.mu.Lock()
	c.lru.put(visualVersionKey(id, version), entry)
	delete(c.loading, visualVersionKey(id, version))
	c.mu.Unlock()
	c.bump()
}

// PutSVG stores a parsed SVG directly into the cache and notifies UI listeners.
func (c *ImageCache) PutSVG(id string, version int, svg *ui.SVG) {
	if version <= 0 {
		version = 1
	}
	w, h := svg.Size()
	entry := CachedImage{SVG: svg, Width: int(w), Height: int(h)}
	c.mu.Lock()
	c.lru.put(visualVersionKey(id, version), entry)
	delete(c.loading, visualVersionKey(id, version))
	c.mu.Unlock()
	c.bump()
}

// Lookup returns the cached image for item if already decoded. When missing and
// a fetcher is configured, it kicks off a deduplicated async fetch off the UI thread.
func (c *ImageCache) Lookup(item ImageItem) (CachedImage, bool) {
	if c == nil {
		return CachedImage{}, false
	}
	version := item.Version
	if version <= 0 {
		version = 1
	}
	key := visualVersionKey(item.ID, version)

	c.mu.Lock()
	if entry, ok := c.lru.get(key); ok && (entry.failedAt.IsZero() || time.Since(entry.failedAt) < visualRetryAfter) {
		c.mu.Unlock()
		return entry, true
	}
	if c.closed || (c.fetcher == nil && item.Load == nil) || c.loading[key] != nil {
		c.mu.Unlock()
		return CachedImage{}, false
	}
	timeout := 10 * time.Second
	if item.Load != nil {
		timeout = imageLoadTimeout
	}
	ctx, cancel := context.WithTimeout(c.bgCtx, timeout)
	load := &imageLoad{cancel: cancel}
	c.loading[key] = load
	fetcher := c.fetcher
	c.bgWG.Add(1)
	c.mu.Unlock()
	var loader ImageLoader
	if item.Load != nil {
		loader = item.Load()
	}

	go func() {
		defer c.bgWG.Done()
		defer cancel()
		var res CachedImage
		if loader != nil {
			res = loadImage(ctx, loader)
		} else {
			res = fetchImage(ctx, item, version, fetcher)
		}
		c.finish(key, load, res)
	}()
	return CachedImage{}, false
}

// Retry asks again for an image that couldn't be loaded, and reports whether
// item is one.
func (c *ImageCache) Retry(item ImageItem) bool {
	if c == nil {
		return false
	}
	key := visualVersionKey(item.ID, max(item.Version, 1))
	c.mu.Lock()
	entry, ok := c.lru.get(key)
	failed := ok && !entry.Valid()
	if failed {
		c.lru.remove(key)
	}
	c.mu.Unlock()
	if failed {
		c.bump()
	}
	return failed
}

// loadImage reads an image with load and decodes it, unless it has more pixels
// than Nova shows.
func loadImage(ctx context.Context, load ImageLoader) CachedImage {
	file, err := load(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("It took too long to load.")
	}
	if err != nil {
		return CachedImage{Err: err.Error(), LocalPath: file.LocalPath, failedAt: time.Now()}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(file.Data))
	if err == nil && int64(cfg.Width)*int64(cfg.Height) > protocol.MaxPreviewImagePixels {
		return CachedImage{Err: fmt.Sprintf("It is too large to show here: %d × %d pixels.", cfg.Width, cfg.Height), LocalPath: file.LocalPath}
	}
	img, err := ui.DecodeImage(file.Data)
	if err != nil {
		return CachedImage{Err: "The file is damaged, or of a type Nova can’t show.", LocalPath: file.LocalPath}
	}
	w, h := ui.ImageSize(img)
	res := CachedImage{Width: int(w), Height: int(h), LocalPath: file.LocalPath}
	switch img := img.(type) {
	case *ui.Bitmap:
		res.Bitmap = img
	case *ui.SVG:
		res.SVG = img
	}
	return res
}

func fetchImage(ctx context.Context, item ImageItem, version int, fetcher ArtifactFetcher) CachedImage {
	data, contentType, err := fetcher.FetchContent(ctx, item.ID, version, item.FallbackPath)
	var res CachedImage
	if err != nil {
		res = CachedImage{Err: err.Error(), failedAt: time.Now()}
	} else {
		ct := strings.ToLower(strings.TrimSpace(contentType))
		if ct == "" {
			ct = strings.ToLower(strings.TrimSpace(item.ContentType))
		}
		if strings.Contains(ct, "svg") || bytes.Contains(bytes.ToLower(data[:min(len(data), 128)]), []byte("<svg")) {
			svgImg, parseErr := ui.ParseSVG(data)
			if parseErr != nil {
				res = CachedImage{Err: parseErr.Error()}
			} else {
				sw, sh := svgImg.Size()
				res = CachedImage{SVG: svgImg, Width: int(sw), Height: int(sh)}
			}
		} else {
			bmp, decErr := ui.DecodeBitmap(data)
			if decErr != nil {
				res = CachedImage{Err: decErr.Error()}
			} else {
				w, h := bmp.Size()
				res = CachedImage{Bitmap: bmp, Width: w, Height: h}
			}
		}
	}
	return res
}

func (c *ImageCache) finish(key string, load *imageLoad, res CachedImage) {
	c.mu.Lock()
	wanted := !c.closed && c.loading[key] == load
	if wanted {
		delete(c.loading, key)
		c.lru.put(key, res)
	}
	c.mu.Unlock()
	if wanted {
		c.bump()
	}
}

// Forget drops item's image, and stops loading it.
func (c *ImageCache) Forget(item ImageItem) {
	key := visualVersionKey(item.ID, max(item.Version, 1))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lru.remove(key)
	if load := c.loading[key]; load != nil {
		load.cancel()
		delete(c.loading, key)
	}
}

// Reload loads item's image again, also one that shows.
func (c *ImageCache) Reload(item ImageItem) {
	c.Forget(item)
	c.bump()
}

// SetOnUI updates the UI dispatcher used to notify image decode completion.
func (c *ImageCache) SetOnUI(onUI func(func())) {
	c.mu.Lock()
	c.onUI = onUI
	c.mu.Unlock()
}

func (c *ImageCache) bump() {
	c.mu.Lock()
	onUI := c.onUI
	c.mu.Unlock()
	dispatchUI(onUI, func() {
		c.rev.Set(c.rev.Peek() + 1)
	})
}

// Close cancels and waits for in-flight image fetches before returning.
func (c *ImageCache) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.bgCancel()
	c.mu.Unlock()
	c.bgWG.Wait()
}

// RenderImageGroup renders a single inline image constrained to Nova's reading
// width, or a justified concentric rounded gallery tray for consecutive images.
func RenderImageGroup(key string, items []ImageItem, cache *ImageCache, p theme.Palette, onOpenLightbox func(index int)) ui.Element {
	pal := resolvePalette(p)
	if len(items) == 0 {
		return ui.Box().Key(key)
	}
	if len(items) == 1 {
		return renderSingleImage(key, items[0], cache, pal, func() {
			if !cache.Retry(items[0]) && onOpenLightbox != nil {
				onOpenLightbox(0)
			}
		})
	}
	return renderMultiImageGallery(key, items, cache, pal, onOpenLightbox)
}

func renderSingleImage(key string, item ImageItem, cache *ImageCache, pal theme.Palette, onClick func()) ui.Element {
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.MaxWidth(singleImageMaxWidth), s.Gap(theme.Space6)).Children(func() {
		btnLabel := item.Title
		if btnLabel == "" {
			btnLabel = "Inspect image"
		}
		frame := ui.ButtonBase().Key(key+"-btn").Label(btnLabel).Style(
			s.Width(s.Fill),
			s.Radius(theme.CardRadius),
			s.Overflow(s.Clip),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(pal.Hairline),
			s.Background(pal.Surface),
			s.Cursor(s.CursorPointer),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Hover(s.BorderColor(s.Palette.BorderStrong)),
		)
		frame.OnClick(onClick)
		frame.Children(func() {
			renderCachedImageContent(key+"-img", item, cache, pal, ui.Contain, true)
		})

		if item.Title != "" || item.Description != "" {
			ui.Column().Style(s.Gap(theme.Space2), s.Padding(0, theme.Space2)).Children(func() {
				if item.Title != "" {
					theme.SmallStrong.Apply(ui.Text(item.Title)).Style(s.TextColor(pal.TextSecondary))
				}
				if item.Description != "" {
					theme.Small.Apply(ui.Text(item.Description)).Style(s.TextColor(pal.TextMuted))
				}
			})
		}
	})
}

func renderMultiImageGallery(key string, items []ImageItem, cache *ImageCache, pal theme.Palette, onOpenLightbox func(index int)) ui.Element {
	rows := chunkImageRows(items, 3)
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.MaxWidth(singleImageMaxWidth), s.Gap(theme.Space6)).Children(func() {
		// Concentric rounded tray: outer radius = inner radius + padding.
		ui.Column().Key(key+"-tray").Style(
			s.Width(s.Fill),
			s.Padding(theme.Space6),
			s.Gap(theme.Space6),
			s.Radius(theme.CardRadius+4),
			s.Background(pal.Hover),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(pal.Hairline),
		).Children(func() {
			offset := 0
			for ri, rowItems := range rows {
				rowOffset := offset
				offset += len(rowItems)
				ui.Row().Key(fmt.Sprintf("%s-row-%d", key, ri)).Style(
					s.Width(s.Fill),
					s.Gap(theme.Space6),
					s.Align(s.Stretch),
				).Children(func() {
					for ci, it := range rowItems {
						idx := rowOffset + ci
						item := it
						aspect := itemAspectRatio(item)
						tileLabel := item.Title
						if tileLabel == "" {
							tileLabel = fmt.Sprintf("Inspect image %d of %d", idx+1, len(items))
						}
						tile := ui.ButtonBase().Key(fmt.Sprintf("%s-tile-%d", key, idx)).Label(tileLabel).Style(
							s.Grow(aspect),
							s.MinWidth(80),
							s.Height(galleryRowHeight),
							s.Radius(theme.RowRadius),
							s.Overflow(s.Clip),
							s.Background(pal.Surface),
							s.BorderWidth(theme.HairlineWidth),
							s.BorderColor(pal.Hairline),
							s.Cursor(s.CursorPointer),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Hover(s.BorderColor(s.Palette.BorderStrong)),
						)
						tile.OnClick(func() {
							if !cache.Retry(item) && onOpenLightbox != nil {
								onOpenLightbox(idx)
							}
						})
						tile.Children(func() {
							renderCachedImageContent(fmt.Sprintf("%s-img-%d", key, idx), item, cache, pal, ui.Contain, false)
						})
					}
				})
			}
		})

		caption := galleryCaption(items)
		if caption != "" {
			theme.Small.Apply(ui.Text(caption)).Style(s.TextColor(pal.TextMuted), s.Padding(0, theme.Space2))
		}
	})
}

func renderCachedImageContent(key string, item ImageItem, cache *ImageCache, pal theme.Palette, fit ui.Fit, autoSize bool) {
	revFn := func() uint64 {
		if cache == nil {
			return 0
		}
		return cache.Rev().Get()
	}
	ui.DynamicOn(revFn, func(uint64) {
		cached, ok := cache.Lookup(item)
		if !ok {
			w, h := fittedImageBox(item.Width, item.Height, singleImageMaxWidth, singleImageMaxHeight)
			attrs := []s.Attr{s.Align(s.Center), s.Justify(s.Center)}
			if autoSize {
				attrs = append(attrs, s.Width(w), s.Height(h))
			} else {
				attrs = append(attrs, s.Width(s.Fill), s.Height(s.Fill))
			}
			ui.Row().Key(key + "-loading").Style(attrs...).Children(func() {
				theme.Spinner(18, pal.Accent)
			})
			return
		}
		if cached.Err != "" || !cached.Valid() {
			errText := cached.Err
			if errText == "" {
				errText = "Unable to decode image"
			}
			attrs := []s.Attr{s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space12)}
			if autoSize {
				attrs = append(attrs, s.Width(s.Fill), s.Height(140))
			} else {
				attrs = append(attrs, s.Width(s.Fill), s.Height(s.Fill))
			}
			// A click on the image's frame tries again.
			ui.Column().Key(key + "-err").Style(append(attrs, s.Gap(theme.Space4))...).Children(func() {
				theme.Small.Apply(ui.Text(errText)).Style(s.TextColor(pal.TextMuted), s.TextAlign(s.Center), s.MaxWidth(s.Percent(100)))
				theme.SmallStrong.Apply(ui.Text("Try again")).Style(s.TextColor(pal.AccentInk))
			})
			return
		}
		img := cached.imageElement().Fit(fit)
		if autoSize {
			iw, ih := cached.Width, cached.Height
			if iw <= 0 || ih <= 0 {
				iw, ih = item.Width, item.Height
			}
			w, h := fittedImageBox(iw, ih, singleImageMaxWidth, singleImageMaxHeight)
			img.Key(key).Style(s.Width(w), s.Height(h), s.Radius(theme.CardRadius))
		} else {
			img.Key(key).Style(s.Width(s.Fill), s.Height(s.Fill), s.Radius(theme.RowRadius))
		}
	})
}

func fittedImageBox(w, h int, maxW, maxH float32) (float32, float32) {
	if w <= 0 || h <= 0 {
		return min(maxW, 480), min(maxH, 280)
	}
	fw, fh := float32(w), float32(h)
	scale := float32(1)
	if fw > maxW {
		scale = min(scale, maxW/fw)
	}
	if fh > maxH {
		scale = min(scale, maxH/fh)
	}
	return max(80, fw*scale), max(60, fh*scale)
}

func itemAspectRatio(item ImageItem) float32 {
	if item.Width <= 0 || item.Height <= 0 {
		return 1.25
	}
	r := float32(item.Width) / float32(item.Height)
	return max(0.65, min(2.4, r))
}

func chunkImageRows(items []ImageItem, maxPerRow int) [][]ImageItem {
	if len(items) <= maxPerRow {
		return [][]ImageItem{items}
	}
	// Balance 4 images as 2+2 instead of 3+1 for cleaner gallery symmetry.
	if len(items) == 4 {
		return [][]ImageItem{items[:2], items[2:]}
	}
	var rows [][]ImageItem
	for i := 0; i < len(items); i += maxPerRow {
		end := min(i+maxPerRow, len(items))
		rows = append(rows, items[i:end])
	}
	return rows
}

func galleryCaption(items []ImageItem) string {
	var titles []string
	for _, it := range items {
		if t := strings.TrimSpace(it.Title); t != "" {
			titles = append(titles, t)
		}
	}
	if len(titles) == 0 {
		return fmt.Sprintf("%d images", len(items))
	}
	if len(titles) == 1 {
		return fmt.Sprintf("%s (%d images)", titles[0], len(items))
	}
	return strings.Join(titles, " · ")
}
