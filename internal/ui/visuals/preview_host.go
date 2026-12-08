package visuals

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	defaultPreviewTimeout       = 12 * time.Second
	defaultPreviewPollInterval  = 40 * time.Millisecond
	defaultPreviewPaintWait     = 120 * time.Millisecond
	defaultPreviewInitialHeight = 900
	maxPreviewCaptureHeight     = 2400
)

// PreviewOutput is the rendered PNG and layout/console metrics returned by PreviewHost.
type PreviewOutput struct {
	PNG             []byte
	Width           int
	ContentHeight   int
	CapturedHeight  int
	ConsoleMessages []string
}

// PreviewHostConfig configures an offscreen PreviewHost.
type PreviewHostConfig struct {
	Protocol      *ProtocolHandler
	Factory       WebViewFactory
	OnUI          func(func())
	Timeout       time.Duration
	PollInterval  time.Duration
	PaintWait     time.Duration
	InitialHeight int
}

// PreviewHost renders candidate HTML offscreen inside Nova's desktop window
// using the 1x1 clipped Opacity(0) warm-up pattern, serialized one job at a time.
type PreviewHost struct {
	renderMu      sync.Mutex
	protocol      *ProtocolHandler
	factory       WebViewFactory
	onUI          func(func())
	timeout       time.Duration
	pollInterval  time.Duration
	paintWait     time.Duration
	initialHeight int

	slotMu       sync.RWMutex
	slotSeq      uint64
	activeWV     WebViewHandle
	flushFrameFn func()
	slotIDSig    *ui.Signal[uint64]
	widthSig     *ui.Signal[int]
	heightSig    *ui.Signal[int]
}

// NewPreviewHost creates a PreviewHost with production defaults.
func NewPreviewHost(cfg PreviewHostConfig) *PreviewHost {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultPreviewTimeout
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = defaultPreviewPollInterval
	}
	paintWait := cfg.PaintWait
	if paintWait == 0 {
		paintWait = defaultPreviewPaintWait
	}
	initH := cfg.InitialHeight
	if initH <= 0 {
		initH = defaultPreviewInitialHeight
	}
	return &PreviewHost{
		protocol:      cfg.Protocol,
		factory:       cfg.Factory,
		onUI:          cfg.OnUI,
		timeout:       timeout,
		pollInterval:  poll,
		paintWait:     paintWait,
		initialHeight: initH,
		slotIDSig:     ui.NewSignal(uint64(0)),
		widthSig:      ui.NewSignal(visual.DefaultPreviewWidth),
		heightSig:     ui.NewSignal(initH),
	}
}

// RenderHost returns the root-mounted offscreen host element. It occupies zero
// visual space when idle and mounts the active preview WebView unseen at 1x1
// clipped Opacity(0) during a RenderPreview call.
func (h *PreviewHost) RenderHost() ui.Element {
	return ui.Box().Key("visual-preview-host").
		Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(1), s.Height(1)).
		PassThrough(true).
		Children(func() {
			ui.DynamicOn(h.slotIDSig.Get, func(slotID uint64) {
				if slotID == 0 {
					return
				}
				h.slotMu.RLock()
				wv := h.activeWV
				h.slotMu.RUnlock()
				if wv == nil || wv.IsDestroyed() {
					return
				}
				ui.Box().Key(fmt.Sprintf("visual-preview-slot-%d", slotID)).
					Style(
						s.Position(s.Absolute),
						s.Left(0),
						s.Top(0),
						s.Width(1),
						s.Height(1),
						s.Overflow(s.Clip),
						s.Opacity(0),
					).
					PassThrough(true).
					Children(func() {
						wv.Element().Style(
							s.Position(s.Absolute),
							s.Left(0),
							s.Top(0),
							s.Width(func() float32 { return float32(h.widthSig.Get()) }),
							s.Height(func() float32 { return float32(h.heightSig.Get()) }),
						)
					})
			})
		})
}

const previewMetricsPollJS = `(function() {
  var iw = typeof window.innerWidth === "number" ? window.innerWidth : -1;
  var ih = typeof window.innerHeight === "number" ? window.innerHeight : -1;
  var rs = document.readyState || "";
  var hasFn = typeof window.__novaPreviewMetrics === "function";
  if (rs !== "complete" || !hasFn) {
    return { ready: false, reason: "loading", rs: rs, hasFn: hasFn, iw: iw, ih: ih };
  }
  if (iw >= 0 && (iw < 100 || (ih >= 0 && ih < 50))) {
    return { ready: false, reason: "viewport", rs: rs, hasFn: hasFn, iw: iw, ih: ih };
  }
  if (!window.__novaPreviewSettled) {
    if (!window.__novaPreviewSettling) {
      window.__novaPreviewSettling = true;
      requestAnimationFrame(function() {
        requestAnimationFrame(function() {
          window.__novaPreviewSettled = true;
        });
      });
      setTimeout(function() {
        window.__novaPreviewSettled = true;
      }, 50);
    }
    return { ready: false, reason: "settling", rs: rs, hasFn: hasFn, iw: iw, ih: ih };
  }
  var m = window.__novaPreviewMetrics();
  return {
    ready: true,
    contentHeight: m && m.contentHeight ? m.contentHeight : 0,
    consoleMessages: (m && Array.isArray(m.consoleMessages)) ? m.consoleMessages : []
  };
})()`

// SetFactory updates the offscreen WebViewFactory and UI dispatcher once a window is attached.
func (h *PreviewHost) SetFactory(factory WebViewFactory, onUI func(func())) {
	h.slotMu.Lock()
	h.factory = factory
	h.onUI = onUI
	h.slotMu.Unlock()
}

// SetFrameFlusher sets an optional callback that synchronously runs a UI frame
// when the host window is occluded (MyGo holds display-link frames while
// occluded, which would otherwise leave offscreen preview WebViews unplaced).
func (h *PreviewHost) SetFrameFlusher(fn func()) {
	h.slotMu.Lock()
	h.flushFrameFn = fn
	h.slotMu.Unlock()
}

func (h *PreviewHost) flushFrame() {
	h.slotMu.RLock()
	fn := h.flushFrameFn
	h.slotMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// RenderPreview renders candidate HTML offscreen in an untrusted WebView,
// measures its content height, resizes the unseen container, captures a PNG,
// and tears down the preview WebView and ephemeral protocol entry.
func (h *PreviewHost) RenderPreview(ctx context.Context, html string, width int, appearance string, p theme.Palette) (*PreviewOutput, error) {
	if h.protocol == nil {
		return nil, errors.New("visuals: preview protocol handler is nil")
	}
	h.slotMu.RLock()
	factory := h.factory
	h.slotMu.RUnlock()
	if factory == nil {
		return nil, errors.New("visuals: preview webview factory is nil")
	}

	h.renderMu.Lock()
	defer h.renderMu.Unlock()

	if width <= 0 {
		width = visual.DefaultPreviewWidth
	}
	width = clampInt(width, visual.MinPreviewWidth, visual.MaxPreviewWidth)

	runCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	pal := PaletteForAppearance(appearance, p)
	tokens := ThemeTokensFromPalette(pal)

	previewID, _, rawURL := h.protocol.RegisterPreview(html, tokens)
	defer h.protocol.UnregisterPreview(previewID)

	wv, err := factory(mygo.WebViewOptions{
		URL:               rawURL,
		Transparent:       false,
		ScrollToContainer: false,
		Page: mygo.PageOptions{
			Untrusted:            true,
			BackgroundThrottling: mygo.ThrottlingOff,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create preview webview: %w", err)
	}
	h.protocol.BindPreviewPage(previewID, wv.Page())

	h.slotMu.Lock()
	h.slotSeq++
	slotID := h.slotSeq
	h.activeWV = wv
	h.slotMu.Unlock()

	defer func() {
		h.slotMu.Lock()
		if h.activeWV == wv {
			h.activeWV = nil
		}
		h.slotMu.Unlock()
		h.postUI(func() {
			if h.slotIDSig.Peek() == slotID {
				h.slotIDSig.Set(0)
			}
		})
		wv.Destroy()
	}()

	h.postUI(func() {
		h.widthSig.Set(width)
		h.heightSig.Set(h.initialHeight)
		h.slotIDSig.Set(slotID)
	})

	metrics, flushed, err := h.waitForMetrics(runCtx, wv)
	if err != nil {
		return nil, err
	}

	capturedHeight := clampInt(metrics.contentHeight, visual.MinHeight, maxPreviewCaptureHeight)
	h.postUI(func() {
		h.heightSig.Set(capturedHeight)
	})
	if flushed && runCtx.Err() == nil {
		h.flushFrame()
	}

	const maxCaptureAttempts = 6
	var pngBytes []byte
	for attempt := 0; attempt < maxCaptureAttempts; attempt++ {
		if h.paintWait > 0 {
			if err := sleepContext(runCtx, h.paintWait); err != nil {
				return nil, fmt.Errorf("preview paint wait: %w", err)
			}
		}
		pngBytes, err = wv.CapturePNG(runCtx)
		if err != nil {
			return nil, fmt.Errorf("capture preview png: %w", err)
		}
		if len(pngBytes) > 0 {
			break
		}
		if runCtx.Err() == nil {
			h.flushFrame()
		}
		if h.paintWait <= 0 {
			break
		}
	}
	if len(pngBytes) == 0 {
		return nil, errors.New("capture preview png returned empty image")
	}

	return &PreviewOutput{
		PNG:             pngBytes,
		Width:           width,
		ContentHeight:   metrics.contentHeight,
		CapturedHeight:  capturedHeight,
		ConsoleMessages: metrics.consoleMessages,
	}, nil
}

type previewMetrics struct {
	ready           bool
	contentHeight   int
	consoleMessages []string
}

func (h *PreviewHost) waitForMetrics(ctx context.Context, wv WebViewHandle) (previewMetrics, bool, error) {
	ticker := time.NewTicker(h.pollInterval)
	defer ticker.Stop()

	var (
		lastErr       error
		lastRaw       any
		viewportPolls int
		flushed       bool
	)
	for {
		raw, err := wv.EvalContext(ctx, previewMetricsPollJS)
		if err == nil {
			lastErr = nil
			lastRaw = raw
			if m, ok := parsePreviewMetrics(raw); ok && m.ready {
				return m, flushed, nil
			}
			if pollReason(raw) == "viewport" {
				viewportPolls++
				if (viewportPolls == 2 || viewportPolls%25 == 0) && ctx.Err() == nil {
					h.flushFrame()
					flushed = true
				}
			}
		} else if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			lastErr = err
		} else if lastErr == nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return previewMetrics{}, flushed, fmt.Errorf("wait for preview metrics: %w (last eval err: %v)", ctx.Err(), lastErr)
			}
			if lastRaw != nil {
				return previewMetrics{}, flushed, fmt.Errorf("wait for preview metrics: %w (last poll: %v)", ctx.Err(), lastRaw)
			}
			return previewMetrics{}, flushed, fmt.Errorf("wait for preview metrics: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func pollReason(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	r, _ := m["reason"].(string)
	return r
}

func parsePreviewMetrics(raw any) (previewMetrics, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return previewMetrics{}, false
	}
	ready, _ := m["ready"].(bool)
	if !ready {
		return previewMetrics{}, false
	}
	var out previewMetrics
	out.ready = true
	if ch, ok := toInt(m["contentHeight"]); ok {
		out.contentHeight = ch
	}
	switch msgs := m["consoleMessages"].(type) {
	case []string:
		out.consoleMessages = sanitizeConsoleMessages(msgs)
	case []any:
		list := make([]string, 0, len(msgs))
		for _, item := range msgs {
			if str, ok := item.(string); ok {
				list = append(list, str)
			}
		}
		out.consoleMessages = sanitizeConsoleMessages(list)
	}
	return out, true
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return int(math.Ceil(n)), true
	case float32:
		if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
			return 0, false
		}
		return int(math.Ceil(float64(n))), true
	default:
		return 0, false
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (h *PreviewHost) postUI(fn func()) {
	h.slotMu.RLock()
	onUI := h.onUI
	h.slotMu.RUnlock()
	dispatchUI(onUI, fn)
}
