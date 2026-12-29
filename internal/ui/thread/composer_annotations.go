package thread

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// annotationCard is the card of a browser annotation's JSON, or nil for
// any other file, or one that isn't an annotation after all.
func annotationCard(mimeType string, data []byte) *annotate.Card {
	if mimeType != protocol.AnnotationMIME {
		return nil
	}
	card, err := annotate.ReadCard(data)
	if err != nil {
		return nil
	}
	return &card
}

// saveAnnotationFiles writes an annotation's screenshot (when it has one)
// and JSON as files named name, for the composer to attach, screenshot
// first: the paths, in that order.
func saveAnnotationFiles(name string, annotation, png []byte) ([]string, error) {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = fmt.Sprintf("browser-annotation-%d", time.Now().UnixNano())
	}
	dir := pastedImagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	prunePastedImages(dir, pastedImageRetention, time.Now())
	var paths []string
	write := func(file string, data []byte) error {
		p := filepath.Join(dir, file)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return err
		}
		paths = append(paths, p)
		return nil
	}
	if len(png) > 0 {
		if err := write(name+".png", png); err != nil {
			return nil, err
		}
	}
	if err := write(name+protocol.AnnotationFileSuffix, annotation); err != nil {
		return nil, err
	}
	return paths, nil
}

// quotesIntoDraft appends the text quotes among quotes to draft, by the
// blank-line rule, and returns the browser annotations apart, for
// attachAnnotations: they never go into the draft.
func quotesIntoDraft(draft string, quotes []state.ChatQuote) (string, []state.ChatQuote) {
	var anns []state.ChatQuote
	for _, q := range quotes {
		if q.Annotation != nil {
			anns = append(anns, q)
			continue
		}
		draft = state.AppendQuoteToDraft(draft, q.Text)
	}
	return draft, anns
}

// attachAnnotations attaches each annotation to the composer as files,
// shown as a card: its screenshot first, which the JSON names, then the
// JSON; the JSON alone where the composer's provider takes no images.
func attachAnnotations(st *state.AppState, cs *composerState, threadID string, anns []state.ChatQuote) {
	for _, q := range anns {
		// A chat that takes no images gets no screenshot, and the JSON
		// then names none.
		if q.Image != nil {
			if reason := composerImagesUnsupported(st, cs, threadID); reason != "" {
				if data, err := annotate.WithoutScreenshot(q.Annotation); err == nil {
					q.Annotation, q.Image = data, nil
					st.PushToast(state.ToastWarning, "Screenshot not attached", reason)
				}
			}
		}
		paths, err := saveAnnotationFiles(q.Name, q.Annotation, q.Image)
		if err != nil {
			st.PushToast(state.ToastError, "Annotation not attached", err.Error())
			continue
		}
		for _, path := range paths {
			attachLocalFile(st, cs, threadID, path)
		}
	}
}

// dropCardScreenshots drops the cards' screenshots, hidden in them, from a
// send the provider can't take images in (the agent's envelope then names
// none), saying why. false, dropping nothing, while another image is
// attached: the user's own still blocks the send.
func dropCardScreenshots(st *state.AppState, cs *composerState, reason string) bool {
	atts := cs.Attachments.Peek()
	cardImages := annotationImages(attachmentCards(atts))
	if slices.ContainsFunc(atts, func(a composerAttachment) bool { return isImageMIME(a.MimeType) && !cardImages[a.Filename] }) {
		return false
	}
	cs.Attachments.Set(slices.DeleteFunc(slices.Clone(atts), func(a composerAttachment) bool { return cardImages[a.Filename] }))
	if st != nil {
		st.PushToast(state.ToastWarning, "Screenshot not attached", reason)
	}
	return true
}

// postMountAnnotations attaches the annotations a view took as it mounted
// once it has, as attaching writes the composer's signals.
func postMountAnnotations(c *ui.Context, st *state.AppState, cs *composerState, threadID string) {
	anns := cs.mountAnnotations
	cs.mountAnnotations = nil
	if len(anns) == 0 {
		return
	}
	hubEpoch := st.HubEpoch()
	c.Post(func() {
		if st.HubEpoch() != hubEpoch {
			return
		}
		attachAnnotations(st, cs, threadID, anns)
	})
}

// annotationImages are the file names of the screenshots cards show, which
// show only in their card.
func annotationImages(cards []*annotate.Card) map[string]bool {
	names := map[string]bool{}
	for _, c := range cards {
		if c != nil && isCardImage(*c, c.Image) {
			names[c.Image] = true
		}
	}
	return names
}

// attachmentCards are the cards among a composer's attachments, nil for
// the files that aren't annotations.
func attachmentCards(atts []composerAttachment) []*annotate.Card {
	var cards []*annotate.Card
	for _, a := range atts {
		cards = append(cards, a.Card)
	}
	return cards
}

// shownApart reports whether a composer attachment shows on its own, as a
// thumbnail or chip: not a card, nor a card's screenshot.
func shownApart(a composerAttachment, cardImages map[string]bool) bool {
	return a.Card == nil && !cardImages[a.Filename]
}

// renderComposerAnnotations shows the composer's annotations as cards,
// each removable with its screenshot and opening to its detail.
func renderComposerAnnotations(st *state.AppState, cs *composerState, keyPrefix string, pFn func() theme.Palette) {
	cardItems := func() []composerAttachment {
		var out []composerAttachment
		for _, a := range cs.Attachments.Get() {
			if a.Card != nil {
				out = append(out, a)
			}
		}
		return out
	}
	ui.Show(func() bool { return len(cardItems()) > 0 }, func() {
		ui.Column().Key(keyPrefix+"-annotations").
			Style(s.Width(s.Fill), s.Padding(theme.Space12, theme.Space12, 0, theme.Space12), s.Gap(theme.Space6)).
			Children(func() {
				ui.For(cardItems, func(a composerAttachment) string { return a.ID }, func(a composerAttachment) {
					card := *a.Card
					thumb := func() *ui.Bitmap {
						for _, other := range cs.Attachments.Get() {
							if isCardImage(card, other.Filename) && other.Thumb != nil {
								return other.Thumb
							}
						}
						return nil
					}
					openImage := func() {
						for _, other := range cs.Attachments.Peek() {
							if isCardImage(card, other.Filename) {
								openComposerImage(st, cs, other.ID)
								return
							}
						}
					}
					open := func() bool { return cs.OpenAnnotation.Get() == a.ID }
					annotationCardView(keyPrefix+"-ann-"+a.ID, card, thumb, openImage, open, pFn,
						func() {
							if cs.OpenAnnotation.Peek() == a.ID {
								cs.OpenAnnotation.Set("")
							} else {
								cs.OpenAnnotation.Set(a.ID)
							}
						},
						func() {
							cs.Attachments.Update(func(prev []composerAttachment) []composerAttachment {
								return slices.DeleteFunc(slices.Clone(prev), func(x composerAttachment) bool {
									return x.ID == a.ID || isCardImage(card, x.Filename)
								})
							})
						})
				})
			})
	})
}

// annotationWhere is a card's second line: the page's host and the first
// thing marked.
func annotationWhere(card annotate.Card) string {
	var parts []string
	if card.Host != "" {
		parts = append(parts, card.Host)
	} else if card.Page != "" {
		parts = append(parts, card.Page)
	}
	if card.Target != "" {
		parts = append(parts, card.Target)
	} else if t := card.Targets(); t != "" {
		parts = append(parts, t)
	}
	return strings.Join(parts, " · ")
}

// annotationCardView is a browser annotation as a card, in the composer
// and on sent messages: its screenshot, comment and where it is, opening
// to its page, URL and what it marks. openImage opens the screenshot, and is
// nil if the annotation has none. onRemove nil shows no remove button.
func annotationCardView(key string, card annotate.Card, thumb func() *ui.Bitmap, openImage func(), open func() bool, pFn func() theme.Palette, onToggle, onRemove func()) {
	tkFn := func() novaTokens { return novaStyle(pFn()) }
	label := card.Label()
	ui.Column().Key(key).
		Style(
			s.MaxWidth(420),
			s.Radius(theme.RowRadius),
			s.Background(func() s.Color { return tkFn().Secondary }),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(func() s.Color { return tkFn().Border2 }),
			s.Overflow(s.Clip),
		).
		Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space4), s.Padding(theme.Space4)).Children(func() {
				picture := ui.Box()
				if openImage != nil {
					picture = ui.ButtonBase().Key(key + "-image").Label("Open screenshot of " + label).OnClick(openImage)
				}
				picture.
					Style(s.Width(40), s.Height(40), s.NoShrink(true), s.Radius(theme.RowRadius), s.Overflow(s.Clip),
						s.Background(func() s.Color { return pFn().Hover }), s.Align(s.Center), s.Justify(s.Center)).
					Children(func() {
						ui.Dynamic(func() {
							if t := thumb(); t != nil {
								ui.Image(t).Fit(ui.Cover).Style(s.Width(40), s.Height(40)).Label("Annotation screenshot")
							} else {
								theme.Icon("cursorarrow.rays", 16, ui.Untrack(pFn).TextMuted)
							}
						})
					})
				btn := ui.ButtonBase().Key(key+"-open").
					Style(
						s.Grow(1),
						s.Radius(theme.RowRadius),
						s.Dynamic(func() s.Attr { return s.Hover(s.Background(pFn().Hover)) }),
						theme.HoverFade,
					).
					Label("Open annotation " + label)
				btn.OnClick(onToggle)
				btn.Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Height(40), s.Padding(0, theme.Space4), s.Align(s.Center)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.Gap(theme.Space2)).Children(func() {
							theme.Label(theme.SmallStrong, label, ui.Untrack(pFn).Text).Style(s.SingleLine(true))
							if where := annotationWhere(card); where != "" {
								theme.Label(theme.Small, where, ui.Untrack(pFn).TextMuted).Style(s.SingleLine(true))
							}
						})
					})
				})
				if onRemove != nil {
					rm := ui.ButtonBase().Key(key+"-rm").
						Style(
							s.Width(18),
							s.Height(18),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.NoShrink(true),
							s.Radius(theme.PillRadius),
							s.Dynamic(func() s.Attr { return s.Hover(s.Background(pFn().Active)) }),
							theme.HoverFade,
						).
						Label("Remove annotation " + label)
					rm.OnClick(onRemove)
					rm.Children(func() { theme.Icon("xmark", 9, ui.Untrack(pFn).TextMuted) })
				}
			})
			ui.Show(open, func() {
				ui.Column().Style(s.Padding(0, theme.Space12, theme.Space8, theme.Space12), s.Gap(theme.Space4)).Children(func() {
					p := ui.Untrack(pFn)
					if card.Page != "" {
						theme.Label(theme.BodyStrong, card.Page, p.Text)
					}
					if card.URL != "" {
						theme.Label(theme.Small, card.URL, p.TextMuted)
					}
					if t := card.Targets(); t != "" {
						theme.Label(theme.Small, t, p.TextSecondary)
					}
					if card.Comment != "" && card.Comment != label {
						theme.Label(theme.Body, card.Comment, p.Text)
					}
				})
			})
		})
}

// sentCards caches the cards of annotations on sent messages by attachment
// ID: the composer's, as it sends, or read from the attachment once.
// sentCardsRev counts loads that finished, for the messages to show them.
var (
	sentCardsRev = ui.NewSignal(uint64(0))
	sentCards    = struct {
		sync.Mutex
		m map[string]sentCard
	}{m: map[string]sentCard{}}
)

// sentCard is the card of one sent annotation; a failed load retries with
// the sent-thumb backoff unless it failed permanently.
type sentCard struct {
	card *annotate.Card
	sentThumb
}

func (e sentCard) failed() bool { return e.card == nil && !e.loading && e.failures > 0 }

// errNotACard reports an attachment that loaded but isn't a card.
var errNotACard = errors.New("not a browser annotation")

// cacheSentCard records the card the composer already read, so the sent
// message shows it without reading the file again.
func cacheSentCard(attachmentID, sha256 string, card *annotate.Card) {
	if attachmentID == "" || card == nil {
		return
	}
	sentCards.Lock()
	storeSentCardLocked(attachmentID, sha256, card)
	sentCards.Unlock()
}

func storeSentCardLocked(attachmentID, sha256 string, card *annotate.Card) {
	sentCards.m[attachmentID] = sentCard{card: card}
	if key := attachmentContentKey(sha256); key != "" {
		sentCards.m[key] = sentCard{card: card}
	}
}

// isAnnotationAttachment reports whether a is a browser annotation's JSON.
func isAnnotationAttachment(a protocol.Attachment) bool {
	return a.MimeType == protocol.AnnotationMIME || strings.HasSuffix(a.Filename, protocol.AnnotationFileSuffix)
}

// sentAnnotationCard is the card of an annotation on a sent message,
// starting a read of its JSON on first use: from LocalPath when the hub is
// local, else downloaded. nil while it loads, or when it can't be read
// (a passing failure retries on a later render, with the sent-thumb backoff),
// and the message then shows the attachment as a file. A finished load
// bumps sentCardsRev: on the UI thread, or posted to c without a window.
func sentAnnotationCard(c *ui.Context, st *state.AppState, a protocol.Attachment) (card *annotate.Card, failed bool) {
	if st == nil || a.ID == "" || a.Size > annotate.MaxCardBytes {
		return nil, true
	}
	sentCards.Lock()
	entry := sentCards.m[a.ID]
	if same := sentCards.m[attachmentContentKey(a.SHA256)]; entry.card == nil && same.card != nil {
		entry = same
		sentCards.m[a.ID] = same
	}
	if entry.card != nil || entry.loading || !entry.retryDue(time.Now()) {
		sentCards.Unlock()
		return entry.card, entry.failed()
	}
	localPath := ""
	if !st.IsRemoteHub() {
		localPath = a.LocalPath
	}
	downloader, canDownload := st.Backend.(attachmentDownloader)
	if localPath == "" && !canDownload {
		sentCards.m[a.ID] = sentCard{sentThumb: sentThumb{failures: 1, permanent: true}}
		sentCards.Unlock()
		return nil, true
	}
	sentCards.m[a.ID] = sentCard{sentThumb: sentThumb{loading: true, failures: entry.failures, failedAt: entry.failedAt}}
	sentCards.Unlock()

	var read *annotate.Card
	inline := st.Window() == nil // runBackend applies at once
	runBackend(st, func(ctx context.Context) error {
		var data []byte
		var err error
		if localPath != "" {
			data, err = readLimitedFile(localPath)
		}
		if localPath == "" || (err != nil && canDownload) {
			data, err = downloader.DownloadAttachment(ctx, a.ID)
		}
		if err != nil {
			return err
		}
		card, err := annotate.ReadCard(data)
		if err != nil {
			return fmt.Errorf("%w: %v", errNotACard, err)
		}
		read = &card
		return nil
	}, func(err error) {
		sentCards.Lock()
		if err != nil {
			sentCards.m[a.ID] = sentCard{sentThumb: sentThumb{
				failures:  entry.failures + 1,
				failedAt:  time.Now(),
				permanent: errors.Is(err, errNotACard) || sentThumbLoadPermanent(err),
			}}
		} else {
			storeSentCardLocked(a.ID, a.SHA256, read)
		}
		sentCards.Unlock()
		notify := func() { sentCardsRev.Set(sentCardsRev.Peek() + 1) }
		switch {
		case !inline:
			notify()
		case c != nil:
			c.Post(notify)
		}
	})
	sentCards.Lock()
	defer sentCards.Unlock()
	e := sentCards.m[a.ID]
	return e.card, e.failed()
}

// isCardImage reports whether filename is card's screenshot. Only a name the
// browser pane gives one counts, so a card's JSON can't hide or remove a file
// the user attached themselves.
func isCardImage(card annotate.Card, filename string) bool {
	return filename == card.Image && strings.HasPrefix(filename, "browser-annotation-") && strings.HasSuffix(filename, ".png")
}
