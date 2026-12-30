package mobile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/timeline"
)

func ensureThreadMessages(st *state.AppState, s *Shell, threadID string, force bool) {
	if st == nil || st.Backend == nil || s == nil || threadID == "" || state.IsPendingLaunchID(threadID) {
		return
	}
	s.ensureMaps()
	cache, hasCache := st.Backend.(state.LocalHistoryCache)
	var localCachedSeq int64
	if hasCache && !s.MessagesLoaded[threadID] && !s.CacheMessagesLoaded[threadID] && len(st.ActiveMessages[threadID]) == 0 {
		s.CacheMessagesLoaded[threadID] = true
		if cached, ok := cache.LoadCachedMessages(protocol.MessageListParams{ThreadID: threadID, Limit: 200}); ok {
			localCachedSeq = cached.HighSeq
			if len(cached.Messages) > 0 || len(cached.TurnItems) > 0 || len(cached.Requests) > 0 || len(cached.Queue) > 0 || len(cached.ReplyActions) > 0 {
				st.ApplyMessageList(threadID, cached)
			}
		}
	}
	if st.ThreadBoatStatus(threadID).DeferReads {
		if hasCache && st.Connection == state.ConnConnected && !s.MessagesLoaded[threadID] && !s.HubCacheChecked[threadID] && !s.HubCacheLoading[threadID] {
			s.HubCacheLoading[threadID] = true
			sinceSeq := localCachedSeq
			var res protocol.MessageListResult
			runBackend(st, func(ctx context.Context) error {
				var err error
				res, err = cache.FetchHubCachedMessages(ctx, protocol.MessageListParams{
					ThreadID:  threadID,
					Limit:     200,
					CacheOnly: true,
					SinceSeq:  sinceSeq,
				})
				return err
			}, func(err error) {
				s.HubCacheLoading[threadID] = false
				s.HubCacheChecked[threadID] = true
				if err == nil && !s.MessagesLoaded[threadID] && st.UpToDate(threadID, res) {
					noteEarlierMessages(st, threadID, res)
				} else if err == nil && !s.MessagesLoaded[threadID] &&
					(len(res.Messages) > 0 || len(res.TurnItems) > 0 || len(res.Requests) > 0 || len(res.Queue) > 0 || len(res.ReplyActions) > 0) {
					st.ApplyMessageList(threadID, res)
				}
				st.Touch(state.DomainMessages, state.DomainData)
			})
		}
		return
	}
	stream := st.ThreadStreamSeq(threadID)
	if force || s.messagesStream[threadID] != stream {
		delete(s.MessagesLoaded, threadID)
		delete(s.MessagesFailures, threadID)
		delete(s.MessagesRetryAfter, threadID)
	} else {
		if s.MessagesLoaded[threadID] || s.MessagesLoading[threadID] != 0 {
			return
		}
		if s.MessagesFailures[threadID] >= 3 {
			return
		}
		if retryAt := s.MessagesRetryAfter[threadID]; !retryAt.IsZero() && time.Now().Before(retryAt) {
			return
		}
	}
	s.messagesStream[threadID] = stream
	s.messageLoads++
	load, epoch := s.messageLoads, st.HubEpoch()
	s.MessagesLoading[threadID] = load
	var res protocol.MessageListResult
	runBackend(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 200})
		return err
	}, func(err error) {
		if s.MessagesLoading[threadID] != load {
			return // a newer load, or one still to come, has newer messages
		}
		delete(s.MessagesLoading, threadID)
		delete(s.messagesError, threadID)
		if st.HubEpoch() != epoch {
			return // from another hub
		}
		if err == nil {
			delete(s.MessagesFailures, threadID)
			delete(s.MessagesRetryAfter, threadID)
			s.MessagesLoaded[threadID] = true
			s.messagesCopy[threadID] = res.Cached
			if st.UpToDate(threadID, res) {
				noteEarlierMessages(st, threadID, res)
			} else {
				st.ApplyMessageList(threadID, res)
			}
			hydrateMobileThreadVisuals(st, threadID)
		} else if errors.Is(err, state.ErrBackendUnavailable) {
			// It loads again by itself once the hub is back.
			s.MessagesLoaded[threadID] = true
			s.messagesError[threadID] = loadErrorText(err)
		} else {
			s.messagesError[threadID] = loadErrorText(err)
			failures := s.MessagesFailures[threadID] + 1
			s.MessagesFailures[threadID] = failures
			backoff := min(2*time.Second<<min(failures-1, 4), 30*time.Second)
			s.MessagesRetryAfter[threadID] = time.Now().Add(backoff)
			if failures >= 3 {
				s.MessagesLoaded[threadID] = true
			}
		}
		st.Touch(state.DomainMessages, state.DomainData)
	})
}

// loadErrorText says why messages couldn't be loaded, without the network's
// details.
func loadErrorText(err error) string {
	switch {
	case errors.Is(err, state.ErrBackendUnavailable):
		return "The app isn't connected to the hub."
	case errors.Is(err, client.ErrConnectionLost):
		return "The app lost its connection to the hub."
	case errors.Is(err, context.DeadlineExceeded):
		return "The hub didn't answer in time."
	}
	return err.Error()
}

// loadingChat reports whether the messages of threadID are still to come. It is
// false once loading them has failed.
func (s *Shell) loadingChat(st *state.AppState, threadID string) bool {
	if threadID == "" || state.IsPendingLaunchID(threadID) {
		return false
	}
	if st.ThreadBoatStatus(threadID).DeferReads {
		return s.HubCacheLoading[threadID]
	}
	return s.MessagesLoading[threadID] != 0 || !s.MessagesLoaded[threadID] && s.MessagesFailures[threadID] == 0
}

// noteEarlierMessages keeps what a latest page without news says about earlier
// messages, unless older pages are here already and know better.
func noteEarlierMessages(st *state.AppState, threadID string, res protocol.MessageListResult) {
	if res.HasMore && len(st.MessagesFor(threadID)) <= 200 {
		st.NoteEarlierMessages(threadID)
	}
}

func ensurePromptSuggestion(st *state.AppState, s *Shell, threadID string, th *protocol.Thread, isWorking bool) {
	if st == nil || st.Backend == nil || s == nil || threadID == "" || state.IsPendingLaunchID(threadID) || st.ThreadBoatStatus(threadID).DeferReads {
		return
	}
	if !st.Preferences.PromptSuggestionsEnabled() {
		return
	}
	if isWorking || th == nil || th.Archived {
		return
	}
	s.ensureMaps()
	if s.PromptSuggestionLoaded[threadID] || s.PromptSuggestionLoading[threadID] {
		return
	}
	if existing, ok := st.PromptSuggestions[threadID]; ok && strings.TrimSpace(existing.Text) != "" {
		s.PromptSuggestionLoaded[threadID] = true
		return
	}
	s.PromptSuggestionLoading[threadID] = true
	var res protocol.ThreadPromptSuggestionResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadPromptSuggestion, protocol.IDParams{ID: threadID}, &res)
	}, func(err error) {
		s.PromptSuggestionLoading[threadID] = false
		s.PromptSuggestionLoaded[threadID] = true
		if err != nil {
			if errors.Is(err, state.ErrBackendUnavailable) {
				return
			}
			return
		}
		if res.Suggestion == nil || strings.TrimSpace(res.Suggestion.Text) == "" {
			return
		}
		if curTh, ok := chatThread(st, threadID); !ok || curTh.Archived || curTh.Status == protocol.ThreadStatusWorking || curTh.ActiveRunID != "" {
			return
		}
		if curSug, exists := st.PromptSuggestions[threadID]; exists && strings.TrimSpace(curSug.Text) != "" {
			return
		}
		st.SetPromptSuggestion(threadID, res.Suggestion)
		st.Touch(state.DomainData)
	})
}

// chatThread returns the thread with id for its chat, from the cache or else
// from the crew rosters, which hold crew that never reach the cache.
func chatThread(st *state.AppState, id string) (*protocol.Thread, bool) {
	if th, ok := st.FindThread(id); ok {
		return th, true
	}
	for _, roster := range st.CaptainRosters {
		for i := range roster {
			if roster[i].ID == id {
				return &roster[i], true
			}
		}
	}
	return nil, false
}

// bindMarkdownTheme keeps the markdown of the screen being built in the app's
// colors.
func (s *Shell) bindMarkdownTheme(st *state.AppState) {
	s.MarkdownOpts.CodeBlock = mobileCodeBlock

	// Markdown views take their theme as they mount. Rebuild options and
	// remount views when appearance or custom colors change, using concrete
	// palette colors so repeated custom themes never exhaust LightDark pairs.
	type mdThemeKey struct {
		dark bool
		ov   theme.Overrides
	}
	ui.Watch(func() mdThemeKey {
		_ = st.Track(state.DomainTheme)
		return mdThemeKey{dark: theme.Current().Dark, ov: st.ThemeColors()}
	}, func(k, _ mdThemeKey) {
		if s.MarkdownOpts.Theme != nil && k.dark == s.markdownDark && k.ov == s.markdownColors {
			return
		}
		remake := s.MarkdownOpts.Theme != nil
		s.markdownDark = k.dark
		s.markdownColors = k.ov
		pal := theme.PaletteFor(k.dark, k.ov)
		s.MarkdownOpts.Theme = mobileMarkdownTheme(pal)
		// A phone's message column is about 340 DIPs wide: diagrams fit it
		// rather than letterbox in a taller box.
		s.MarkdownOpts.Code = mermaid.CodeHooks(mermaid.Options{Palette: pal, MaxWidth: 340, OnExpand: st.VisualRuntime.SVGLightbox()})
		if remake {
			s.markdownRev.Set(s.markdownRev.Peek() + 1)
		}
	})
}

func renderChatView(st *state.AppState, s *Shell, threadID string, bottomBarVisible bool) {
	c := ui.Current()
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)

	type historyState struct{ working, deferred bool }
	ui.Watch(func() historyState {
		_ = st.Track(state.DomainThreads, state.DomainData)
		th, ok := chatThread(st, threadID)
		return historyState{working: ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""), deferred: st.ThreadBoatStatus(threadID).DeferReads}
	}, func(cur, _ historyState) {
		if threadID == "" {
			return
		}
		ensureThreadMessages(st, s, threadID, false)
		if cur.deferred {
			return
		}
		if st.PendingLaunch(threadID) == nil {
			var th *protocol.Thread
			if found, ok := chatThread(st, threadID); ok {
				th = found
			}
			ensurePromptSuggestion(st, s, threadID, th, cur.working)
		}
	})

	ui.Box().Key("mobile-chat-root-"+threadID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
		ui.Show(func() bool {
			_ = st.Track(state.DomainTheme, state.DomainData)
			return st.ActiveBackgroundMode() == theme.BgEffectAurora
		}, func() {
			ui.Box().Key("mobile-chat-aurora-bg").
				Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).
				PassThrough(true).
				Draw(func(painter *ui.Painter, r ui.Rect) {
					theme.DrawBackgroundEffect(painter, r, theme.BgEffectAurora, theme.Current(), c.Preferences().ReduceMotion, -1, -1)
				})
		}, func() {
			theme.AmbientGlow(ui.Untrack(theme.Current).Accent)
		})

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			renderTodoStrip(st, s, threadID)
			renderChatTimeline(st, s, threadID)
			if threadID != "" || !bottomBarVisible {
				needsYouBar(st, s)
			}

			// Actionable error banner docked above the composer when a thread/Captain errored.
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				if threadID == "" || st.PendingLaunch(threadID) != nil {
					return
				}
				if th, ok := chatThread(st, threadID); ok && th.Status == protocol.ThreadStatusError {
					renderMobileErrorBanner(st, s, theme.Current(), th, threadID)
				}
			})

			// Interactive takeover card docked directly above the composer.
			type takeoverKey struct {
				reqID     string
				kind      protocol.RuntimeRequestKind
				minimized bool
				activeIdx int
				total     int
			}
			ui.DynamicOn(func() takeoverKey {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				pendingReqs := st.RequestsShownIn(threadID)
				if len(pendingReqs) == 0 {
					delete(s.TakeoverShown, threadID)
					return takeoverKey{}
				}
				activeIdx := max(slices.IndexFunc(pendingReqs, func(r protocol.RuntimeRequest) bool { return r.Key() == s.TakeoverShown[threadID] }), 0)
				s.TakeoverShown[threadID] = pendingReqs[activeIdx].Key()
				return takeoverKey{
					reqID:     pendingReqs[activeIdx].Key(),
					kind:      pendingReqs[activeIdx].Kind,
					minimized: s.TakeoverMinimized[threadID],
					activeIdx: activeIdx,
					total:     len(pendingReqs),
				}
			}, func(tk takeoverKey) {
				if tk.reqID == "" {
					return
				}
				pendingReqs := st.RequestsShownIn(threadID)
				if tk.activeIdx < 0 || tk.activeIdx >= len(pendingReqs) {
					return
				}
				req := pendingReqs[tk.activeIdx]
				p := ui.Untrack(theme.Current)
				// It shrinks and scrolls when the card does not fit above
				// the composer, so the composer stays whole on a short phone.
				// It reaches 24 under the dock, which draws over it, so the
				// card's shadow is not cut where the dock starts.
				ui.ScrollView().Key("mobile-takeovers-scroll-"+threadID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(0), mygostyle.Margin(0, 0, -24, 0)).Children(func() {
					ui.Column().Key("mobile-takeovers-"+threadID).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(4, 12, 30, 12), mygostyle.Gap(10)).
						Children(func() {
							if tk.minimized {
								renderMobileTakeoverBar(st, s, p, threadID, req, tk.activeIdx, tk.total)
								return
							}
							renderTakeoverCard(st, s, p, threadID, req, tk.activeIdx, tk.total)
						})
				})
			})

			renderTouchComposer(st, s, threadID, bottomBarVisible)
		})
	})
}

func findMessageByKey(st *state.AppState, threadID, key string) (protocol.Message, bool) {
	if st == nil {
		return protocol.Message{}, false
	}
	msgs := st.MessagesFor(threadID)
	for i, m := range msgs {
		k := m.ID
		if k == "" {
			k = fmt.Sprintf("msg-%d", i)
		}
		if k == key {
			return m, true
		}
	}
	return protocol.Message{}, false
}

// markdownView makes a Markdown view with s's options, anew whenever new
// custom colors remake them; with no Shell, with the defaults.
func (s *Shell) markdownView(view func(*markdown.Options)) {
	if s == nil {
		view(nil)
		return
	}
	ui.DynamicOn(s.markdownRev.Get, func(int) { view(&s.MarkdownOpts) })
}

// mobileMarkdownTheme is chat prose on the phone: the Prose step, headings on
// the phone scale, quiet inline code, code one step below the screen, and
// tables and quotes drawn with hairlines.
func mobileMarkdownTheme(p theme.Palette) *markdown.Theme {
	prose := typeScale[Prose]
	th := &markdown.Theme{
		FontSize:            prose.Size,
		LineHeight:          prose.LineHeight,
		Text:                p.TextSecondary,
		Muted:               p.TextMuted,
		Link:                p.TextLink,
		Strong:              p.Text,
		Code:                p.Text,
		CodeBackground:      p.Hover,
		CodeSize:            typeScale[Mono].Size / prose.Size,
		CodeBlockBackground: p.CodeBg,
		CodeBlockBorder:     p.CodeBg,
		CodeBlockRadius:     RadiusControl,
		ItemSpacing:         0.4,
		ListIndent:          1.5,
		QuoteBar:            p.BorderStrong,
		QuoteText:           p.TextSecondary,
		QuoteBarWidth:       2,
		Alerts: [5]mygostyle.Color{
			p.InfoInk,
			p.SuccessInk,
			p.AccentInk,
			p.WarningInk,
			p.DangerInk,
		},
		Rule:        p.Hairline,
		TableBorder: p.Hairline,
		TableHeader: p.Hover,
		Checkbox:    p.Accent,
	}
	for i, ts := range [6]TextStyle{SheetTitle, NavTitle, RowTitle, RowTitle, RowTitle, RowTitle} {
		h := typeScale[ts]
		th.Headings[i] = markdown.HeadingStyle{Size: h.Size / prose.Size, Weight: mygostyle.Weight(600), Color: p.Text, Top: 1.2, Bottom: 0.4}
	}
	th.Headings[3].Weight, th.Headings[4].Weight, th.Headings[5].Weight = 500, 500, 500
	th.Headings[5].Color = p.TextMuted
	return th
}

// mobileCodeBlock draws a fenced code block: a header strip with the
// language and a ghost Copy button in a 44-point hit area, over code on the
// code surface.
func mobileCodeBlock(b *markdown.CodeBlockView) {
	c := ui.Current()
	copied := ui.NewSignal(false)
	stopCopy := func() {}
	ui.OnCleanup(func() { stopCopy() })

	box := ui.Column().Style(
		mygostyle.AlignSelf(mygostyle.Stretch),
		mygostyle.Radius(RadiusControl),
		mygostyle.Background(func() mygostyle.Color { return theme.Current().CodeBg }),
		mygostyle.BorderWidth(func() float32 {
			if !theme.Current().Dark {
				return theme.HairlineWidth
			}
			return 0
		}),
		mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Hairline }),
		mygostyle.Overflow(mygostyle.Clip),
	)
	lang := strings.TrimSpace(b.Language)
	box.Role(ui.RoleGroup).Label(nonEmpty(strings.TrimSpace("Code "+lang), "Code"))
	box.Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, 4, 0, 14)).Children(func() {
			Label(Caption, lang, mygostyle.Color{}).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			ui.Dynamic(func() {
				isCopied := copied.Get()
				isOpen := b.Open()
				ic, label := "doc.on.doc", "Copy"
				if isCopied {
					ic, label = "checkmark", "Copied"
				}
				Button(nil, ButtonSpec{
					Variant:     ButtonGhost,
					Compact:     true,
					Icon:        ic,
					Label:       label,
					AccessLabel: "Copy code",
					Disabled:    isOpen,
				}).OnClick(func() {
					mygo.Haptics.Selection()
					c.WriteClipboard(b.Code())
					copied.Set(true)
					stopCopy()
					stopCopy = c.After(2*time.Second, func() {
						copied.Set(false)
					})
				})
			})
		})
		b.Body()
	})
}

func formatMobileElapsedSetup(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	return fmt.Sprintf("%dm %02ds", secs/60, secs%60)
}

func renderMobileSetupProgressCard(st *state.AppState, s *Shell, p theme.Palette, pl *state.PendingLaunch) {
	c := ui.Current()
	if pl == nil {
		return
	}
	title := "Setting up workspace…"
	if pl.Failed {
		title = "Setup failed"
	} else if strings.TrimSpace(pl.HostLabel) != "" {
		title = "Setting up " + strings.TrimSpace(pl.HostLabel) + "…"
	}

	var elapsed string
	if !pl.StartedAt.IsZero() {
		now := c.Now()
		end := now
		if pl.Failed {
			for i := len(pl.Steps) - 1; i >= 0; i-- {
				if !pl.Steps[i].EndedAt.IsZero() {
					end = pl.Steps[i].EndedAt
					break
				}
			}
		}
		elapsed = formatMobileElapsedSetup(end.Sub(pl.StartedAt))
	}

	var chips []string
	if h := strings.TrimSpace(pl.HostLabel); h != "" {
		chips = append(chips, h)
	}
	if pn := strings.TrimSpace(pl.ProjectName); pn != "" {
		chips = append(chips, pn)
	}
	if br := strings.TrimSpace(pl.Branch); br != "" {
		chips = append(chips, br)
	}
	if pl.ModelID != "" {
		if ml := strings.TrimSpace(shortModelLabel(st, pl.HostID, pl.ModelID)); ml != "" {
			chips = append(chips, ml)
		}
	}

	const stepInset = ScreenMargin + IconRow + rowGap
	Group(func() {
		// Header: status, title, elapsed, then the launch's properties.
		RowSeparator(0)
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14, ScreenMargin), mygostyle.Gap(10)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(rowGap)).Children(func() {
				status, ink := StatusRunning, p.Text
				if pl.Failed {
					status, ink = StatusFailed, p.DangerInk
				}
				StatusGlyph(status)
				Label(RowTitle, title, ink).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				if elapsed != "" {
					theme.Tabular(Label(Meta, elapsed, p.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				}
			})
			if len(chips) > 0 {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6), mygostyle.Padding(0, 0, 0, IconRow+rowGap)).Children(func() {
					for idx, chip := range chips {
						ui.Box().Key(fmt.Sprintf("mobile-setup-chip-%s-%d", pl.ID, idx)).Children(func() {
							Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: chip})
						})
					}
				})
			}
		})

		// Step rows
		if len(pl.Steps) > 0 {
			ui.Column().Key("mobile-setup-steps-" + pl.ID).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
				for _, step := range pl.Steps {
					stItem := step
					RowSeparator(stepInset)
					ui.Row().Key("mobile-setup-step-"+pl.ID+"-"+stItem.Key).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(44), mygostyle.Padding(10, ScreenMargin), mygostyle.Align(mygostyle.Center), mygostyle.Gap(rowGap)).
						Children(func() {
							status, ink := StatusIdle, p.TextFaint
							switch stItem.Status {
							case state.LaunchStepRunning:
								status, ink = StatusRunning, p.Text
							case state.LaunchStepDone:
								status, ink = StatusSettled, p.TextSecondary
							case state.LaunchStepError:
								status, ink = StatusFailed, p.DangerInk
							}
							StatusGlyph(status)
							ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
								Label(Body, stItem.Label, ink)
								if detail := strings.TrimSpace(stItem.Detail); detail != "" {
									Label(Meta, detail, p.TextMuted)
								}
							})
						})
				}
			})
		}

		// Failure error + recovery hint + Retry / Dismiss buttons
		if pl.Failed {
			errText := strings.TrimSpace(pl.Error)
			if errText == "" {
				errText = "Setup could not be completed."
			}
			pendingID := pl.ID
			isCaptain := pl.Kind == protocol.ThreadKindCaptain
			retryFn := pl.RetryFn
			RowSeparator(0)
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14, ScreenMargin), mygostyle.Gap(12)).Children(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
					Label(Body, errText, p.Text)
					Label(Meta, state.ErrorRecoveryHint(errText), p.TextSecondary)
				})
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
					if retryFn != nil {
						Button("mobile-setup-retry-"+pendingID, ButtonSpec{Label: "Retry"}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() {
								mygo.Haptics.Selection()
								retryFn()
							})
					}
					Button("mobile-setup-dismiss-"+pendingID, ButtonSpec{Variant: ButtonDanger, Label: "Dismiss"}).
						Style(mygostyle.Grow(1), mygostyle.Basis(0)).
						OnClick(func() {
							mygo.Haptics.Medium()
							st.DismissPendingLaunch(pendingID)
							if s != nil {
								if s.ActiveThreadID == pendingID {
									s.ActiveThreadID = ""
								}
								if s.LastThreadID == pendingID {
									s.LastThreadID = ""
								}
								s.ComposingNew = false
								if isCaptain {
									s.ActiveTab = TabAgents
									s.activeTabSig.Set(TabAgents)
								} else {
									s.ActiveTab = TabInbox
									s.activeTabSig.Set(TabInbox)
								}
								s.touch()
							}
							st.Touch(state.DomainThreads, state.DomainData)
						})
				})
			})
		}
	}).Key("mobile-setup-card-" + pl.ID)
}

// historyProblem is why a chat may lack messages.
type historyProblem struct {
	boat   state.BoatStatus // of a machine that messages can't be read from now
	failed string           // why the last load failed
	away   string           // the machine that couldn't be reached, so that these are saved messages
	busy   bool             // messages load
	saved  bool             // the chat has something of its history, not just what runs
}

func (s *Shell) historyProblem(st *state.AppState, threadID string) historyProblem {
	_ = st.Track(state.DomainThreads, state.DomainData, state.DomainMessages, state.DomainConnection)
	if _, ok := chatThread(st, threadID); !ok || state.IsPendingLaunchID(threadID) {
		return historyProblem{}
	}
	saved := len(st.MessagesFor(threadID)) > 0 || len(st.ActiveTurnItems[threadID]) > 0
	if boat := st.ThreadBoatStatus(threadID); boat.DeferReads {
		return historyProblem{boat: boat, saved: saved}
	}
	p := historyProblem{failed: s.messagesError[threadID], busy: s.MessagesLoading[threadID] != 0, saved: saved}
	if p.failed == "" && s.messagesCopy[threadID] {
		p.away = "The machine"
		if th, ok := chatThread(st, threadID); ok {
			p.away = nonEmpty(st.HostDisplayName(th.HostID), p.away)
		}
	}
	return p
}

func (p historyProblem) why() string {
	if p.failed == "" && p.away != "" {
		return p.away + " can't be reached right now."
	}
	return p.failed
}

// action is the button that may solve p, or nil.
func (p historyProblem) action(st *state.AppState, s *Shell, threadID string, compact bool) func() {
	key, label, do := "mobile-chat-reload", "Try again", func() {
		if s.MessagesLoading[threadID] != 0 {
			return // another load would discard what this one brings
		}
		ensureThreadMessages(st, s, threadID, true)
		st.Touch(state.DomainMessages)
	}
	if p.boat.DeferReads {
		if !p.boat.CanWake && !p.boat.CanConnect {
			return nil
		}
		key, label, do = "mobile-chat-wake", "Wake machine", func() {
			if th, ok := chatThread(st, threadID); ok {
				thread.WakeBoatHost(st, th.HostID)
			}
		}
		if p.boat.CanConnect {
			label = "Reconnect"
		}
	}
	return func() {
		Button(key, ButtonSpec{Variant: ButtonTonal, Compact: compact, Label: label, Loading: p.busy, Disabled: p.busy}).OnClick(func() {
			mygo.Haptics.Light()
			do()
		})
	}
}

// renderNoMessages shows a chat without messages: why they aren't here if the
// thread may have some, and otherwise the greeting of a new chat.
func renderNoMessages(st *state.AppState, s *Shell, threadID string) {
	ui.DynamicOn(func() historyProblem { return s.historyProblem(st, threadID) }, func(p historyProblem) {
		switch {
		case p.boat.DeferReads:
			EmptyState(theme.EmptyStateSpec{Icon: p.boat.Icon(), Title: p.boat.Label, Body: p.boat.Detail, Action: p.action(st, s, threadID, false)})
		case p.failed != "" || p.away != "":
			EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "The messages couldn't be loaded", Body: p.why(), Action: p.action(st, s, threadID, false)})
		default:
			renderChatEmpty(st, s, threadID)
		}
	})
}

// renderHistoryNotice says over a chat that shows something why newer messages
// may be missing. Without the hub it says nothing: the connection comes back by
// itself, and the chat then loads.
func renderHistoryNotice(st *state.AppState, s *Shell, threadID string) {
	ui.DynamicOn(func() historyProblem {
		p := s.historyProblem(st, threadID)
		if st.Connection != state.ConnConnected {
			return historyProblem{}
		}
		return p
	}, func(p historyProblem) {
		icon, title, detail, tone := "exclamationmark.triangle", "Newer messages couldn't be loaded", p.why(), theme.ToneWarning
		if !p.saved {
			title = "The messages couldn't be loaded"
		}
		switch {
		case p.boat.DeferReads && p.boat.IsSleeping() && p.boat.CanWake && p.saved:
			icon, title, detail, tone = p.boat.Icon(), "Asleep, showing saved messages", "", theme.ToneNeutral
		case p.boat.DeferReads:
			icon, title, detail, tone = p.boat.Icon(), p.boat.Label, p.boat.Detail, p.boat.Tone
		case p.failed != "", p.away != "" && !p.saved:
		case p.away != "":
			icon, title, tone = "cloud", "Showing saved messages", theme.ToneNeutral
		default:
			return
		}
		ui.Row().Key("mobile-history-notice-"+threadID).
			Style(
				mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(6, ScreenMargin),
				mygostyle.Align(mygostyle.Center), mygostyle.Gap(10), mygostyle.NoShrink(true),
				mygostyle.Background(func() mygostyle.Color { return theme.Current().Tone(tone).Soft }),
			).
			Children(func() {
				theme.Icon(icon, 16, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
					Label(MetaStrong, title, mygostyle.Color{})
					if detail != "" {
						Label(Meta, detail, mygostyle.Color{}).Style(mygostyle.MaxLines(2))
					}
				})
				if act := p.action(st, s, threadID, true); act != nil {
					act()
				}
			})
	})
}

func renderChatEmpty(st *state.AppState, s *Shell, threadID string) {
	subtitleFn := func() string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		hostID := s.DraftHostID
		projID := s.DraftProjectID
		if threadID != "" {
			if th, ok := chatThread(st, threadID); ok {
				if th.HostID != "" {
					hostID = th.HostID
				}
				if th.ProjectID != "" {
					projID = th.ProjectID
				}
			}
		}
		hostLabel := st.HostDisplayName(hostID)
		if status := st.BoatHostStatus(hostID); status.Label != "" {
			if status.CanWake {
				return hostLabel + " · " + status.Label + "\nSend a message to wake this machine."
			}
			return hostLabel + " · " + status.Label
		}
		projLabel := projectNameByID(st, projID)
		if projLabel != "" {
			return projLabel + " · " + hostLabel
		}
		return "Running on " + hostLabel
	}
	ui.Column().Key("mobile-chat-empty").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(38, 0, 24, 0), mygostyle.Gap(8)).
		Children(func() {
			theme.Wave("mobile-new-wave", s.draftTextSig.Get, nil).Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(528), mygostyle.Height(136), mygostyle.NoShrink(true))
			Label(LargeTitle, "What should we build?", mygostyle.Color{}).Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.Balance(true))
			LabelBind(Body, subtitleFn, mygostyle.Palette.TextMuted).Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.MaxLines(2))
		})
}

func renderMessageItem(st *state.AppState, s *Shell, threadID, key string) {
	msg, ok := findMessageByKey(st, threadID, key)
	if !ok {
		return
	}
	msgFn := func() protocol.Message {
		_ = st.TrackThreadMessages(threadID)
		m, _ := findMessageByKey(st, threadID, key)
		return m
	}
	ui.DynamicOn(func() timeline.Kind { return timeline.MessageKind(msgFn()) }, func(kind timeline.Kind) {
		switch kind {
		case timeline.KindErrorRow:
			renderMobileErrorBubble(ui.Untrack(theme.Current), key, ui.Untrack(msgFn))
		case timeline.KindSummaryCard:
			renderMobileSummary(s, key, msgFn)
		case timeline.KindCaptainBootstrap:
			renderMobileCaptainBootstrap(s, key, msg)
		case timeline.KindUserMessage:
			renderMobileUserMessage(st, s, threadID, key, msgFn)
		default:
			renderMobileAgentMessage(st, s, threadID, key, msgFn)
		}
	})
}

func renderMobileUserMessage(st *state.AppState, s *Shell, threadID, key string, msgFn func() protocol.Message) {
	p := ui.Untrack(theme.Current)
	ui.Column().Key("u-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.End)).
		Children(func() {
			renderSentAttachments(st, threadID, key, func() []protocol.Attachment { return msgFn().Attachments })
			ui.Show(func() bool {
				m := msgFn()
				return strings.TrimSpace(m.Text) != "" || len(m.Attachments) == 0
			}, func() {
				bubble := ui.Column().
					Style(mygostyle.MaxWidth(mygostyle.Percent(82)), mygostyle.Padding(10, 14), mygostyle.Radius(18, 18, 6, 18))
				CardFill(bubble, p).Style(
					mygostyle.Background(func() mygostyle.Color { p := theme.Current(); return p.Card.Mix(p.Accent, 0.094) }),
					mygostyle.BorderWidth(theme.HairlineWidth),
					mygostyle.BorderColor(func() mygostyle.Color { p := theme.Current(); return p.Border.Mix(p.Accent.Alpha(0.38), 0.55) }),
				).Children(func() {
					s.markdownView(func(o *markdown.Options) {
						markdown.View(func() string { return s.UserMarkdown.Text(key, msgFn().Text) }, o).Key("u-md-" + key)
					})
				})
			})
			ui.Show(func() bool { return msgFn().SteerPending }, func() { renderPendingSteer(st, threadID, ui.Untrack(msgFn).ID) })
			renderMessageFoot(st, mygostyle.End, key, func() string { return "" }, func() time.Time { return msgFn().CreatedAt })
		})
}

func renderMobileAgentMessage(st *state.AppState, s *Shell, threadID, key string, msgFn func() protocol.Message) {
	mounted := ui.Untrack(msgFn).Text
	src := func() string { return msgFn().Text }
	done := func() bool {
		m := msgFn()
		// What came before the row was made, as when it scrolls back into
		// view, shows at once rather than word by word again.
		return m.Status != "streaming" || m.Text == mounted
	}
	ui.Column().Key("a-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).
		Children(func() {
			ui.Show(func() bool { return strings.TrimSpace(msgFn().Reasoning) != "" }, func() {
				renderDisclosure(s, mygostyle.Start, "reasoning-"+key, "Thinking", func() string { return msgFn().Reasoning })
			})
			ui.Show(func() bool { return strings.TrimSpace(src()) != "" }, func() {
				s.markdownView(func(o *markdown.Options) {
					markdown.Stream(src, done, o).Key("md-" + key)
				})
			})
			ui.Dynamic(func() {
				files := thread.MessageFiles(msgFn())
				if len(files) == 0 {
					return
				}
				// The phone has nowhere to open them.
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(6)).Children(func() {
					for _, f := range files {
						Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: f.Icon, Label: f.Label}).Style(mygostyle.Shrink(1), mygostyle.MinWidth(0))
					}
				})
			})
			renderMobileReplyActions(st, s, "a-actions-"+key, threadID, func() []protocol.ReplyAction {
				return st.ReplyActionsForMessage(threadID, msgFn().ID)
			})
			ui.Show(func() bool { return msgFn().Status == "aborted" }, func() {
				Label(Meta, "Stopped.", mygostyle.Color{})
			})
			renderMessageFoot(st, mygostyle.Start, key, func() string { return msgFn().ModelID }, func() time.Time {
				m := msgFn()
				return thread.AgentMessageTime(&m)
			})
		})
}

// renderMessageFoot says under a message which model wrote it, if one did, and
// how long ago, once at is set. A tap on the time shows the exact one instead.
func renderMessageFoot(st *state.AppState, align mygostyle.Alignment, key string, modelID func() string, at func() time.Time) {
	timed := func() bool { return !at().IsZero() }
	ui.Show(func() bool { return timed() || modelID() != "" }, func() {
		ui.Row().Style(mygostyle.MaxWidth(mygostyle.Percent(100)), mygostyle.AlignSelf(align), mygostyle.MinHeight(messageFootHeight), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				if id := modelID(); id != "" {
					Label(MetaStrong, thread.ModelName(st, id), mygostyle.Color{}).
						Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
				}
			})
			ui.Show(timed, func() {
				exact := ui.NewSignal(false)
				ago := thread.RelativeTime(at)
				when := func() string {
					if exact.Get() {
						return thread.ExactTime(at())
					}
					return ago()
				}
				ui.ButtonBase().Key("m-time-"+key).
					Style(mygostyle.MinHeight(messageFootHeight), mygostyle.MinWidth(HitMin), mygostyle.Justify(align), mygostyle.HitSlop((HitMin-messageFootHeight)/2, 0), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).
					Label(func() string { return "Sent " + when() }).
					OnClick(func() {
						mygo.Haptics.Selection()
						exact.Set(!exact.Peek())
					}).
					Children(func() {
						theme.Tabular(LabelBind(Meta, when, mygostyle.Color{})).Style(mygostyle.SingleLine(true))
					})
			})
		})
	})
}

// messageFootHeight is what the line takes; a finger has HitMin.
const messageFootHeight float32 = 24

// renderPendingSteer says that the agent hasn't taken the message yet, and
// lets the user stop its step for that.
func renderPendingSteer(st *state.AppState, threadID, msgID string) {
	ui.Row().Style(mygostyle.MaxWidth(mygostyle.Percent(100)), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
		theme.Icon("clock", 14, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
		Label(Meta, thread.PendingSteerNote, mygostyle.Color{}).Style(mygostyle.Shrink(1), mygostyle.MinWidth(0))
		Button("m-steer-"+msgID, ButtonSpec{Variant: ButtonDanger, Compact: true, Label: "Interrupt now"}).OnClick(func() {
			mygo.Haptics.Warning()
			thread.InterruptPendingSteer(st, threadID, msgID)
		})
	})
}

// renderMobileSummary is the line of a compaction or a move to another machine,
// which a tap opens to what the agent was told.
func renderMobileSummary(s *Shell, key string, msgFn func() protocol.Message) {
	ui.Column().Key("sum-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).Children(func() {
		renderDisclosure(s, mygostyle.Center, "summary-"+key, timeline.SummaryTitle(ui.Untrack(msgFn)), func() string { return msgFn().Text })
	})
}

// renderDisclosure is a quiet line that a tap opens to text.
func renderDisclosure(s *Shell, align mygostyle.Alignment, key, title string, text func() string) {
	isOpen := func() bool {
		_ = s.track()
		return s.ExpandedItems[key]
	}
	ui.ButtonBase().Key("m-open-"+key).
		Style(mygostyle.AlignSelf(align), mygostyle.MinHeight(HitMin), mygostyle.MinWidth(HitMin), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).
		Label(title).
		Expanded(isOpen).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.holdChat()
			s.ExpandedItems[key] = !s.ExpandedItems[key]
			s.touch()
		}).
		Children(func() {
			Label(MetaStrong, title, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.SingleLine(true))
			ui.DynamicOn(isOpen, func(open bool) {
				chev := "chevron.right"
				if open {
					chev = "chevron.down"
				}
				theme.Icon(chev, 11, mygostyle.Palette.TextMuted)
			})
		})
	ui.Show(isOpen, func() {
		ui.Column().Style(
			mygostyle.Width(mygostyle.Fill), mygostyle.Padding(2, 0, 2, 12),
			mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Border }),
			mygostyle.BorderWidth(mygostyle.Pad(0, 0, 0, theme.HairlineWidth).Logical()),
		).Children(func() { LabelBind(Body, text, mygostyle.Color{}) })
	})
}

func renderMobileCaptainBootstrap(s *Shell, key string, msg protocol.Message) {
	if s != nil {
		s.ensureMaps()
	}
	stateKey := "captain-bootstrap-" + key
	isOpen := func() bool {
		_ = s.track()
		return s != nil && s.ExpandedItems[stateKey]
	}

	ui.Column().Key("mob-cap-boot-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).
		Children(func() {
			ui.DynamicOn(isOpen, func(open bool) {
				p := ui.Untrack(theme.Current)
				toggleText := "✦ Captain initialized · Show instructions ▸"
				action, chevron := "Show instructions", "chevron.right"
				if open {
					toggleText = "✦ Captain initialized · Hide instructions ▾"
					action, chevron = "Hide instructions", "chevron.down"
				}
				ButtonFrame("mob-cap-boot-toggle-"+key, ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: toggleText}, func(mygostyle.Color) {
					theme.Icon("sparkles", 14, p.AccentInk)
					Label(MetaStrong, "Captain initialized", p.TextSecondary).Style(mygostyle.SingleLine(true))
					Label(Meta, action, p.TextMuted).Style(mygostyle.SingleLine(true))
					theme.Icon(chevron, 11, p.TextFaint)
				}).OnClick(func() {
					mygo.Haptics.Selection()
					if s != nil {
						s.holdChat()
						s.ensureMaps()
						s.ExpandedItems[stateKey] = !open
						s.touch()
					}
				})
			})

			ui.Show(isOpen, func() {
				body := strings.TrimSpace(msg.Text)
				if body == "" {
					for _, pt := range msg.Parts {
						if t := strings.TrimSpace(pt.Text); t != "" {
							body = t
							break
						}
					}
				}
				if body != "" {
					well := ui.Column().Key("mob-cap-boot-body-"+key).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 14), mygostyle.Radius(RadiusGroup))
					CardFill(well, theme.Current()).Children(func() {
						Label(Meta, body, mygostyle.Color{}).Style(
							mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }),
							mygostyle.LineHeight(1.45),
						)
					})
				}
			})
		})
}

// dangerWell styles el as the danger message surface: danger at 10% behind
// danger-ink titles and secondary body text, no border.
func dangerWell(el ui.Element, _ theme.Palette) ui.Element {
	return el.Style(
		mygostyle.Radius(RadiusGroup),
		mygostyle.Background(func() mygostyle.Color { return theme.Current().Danger.Alpha(0.10) }),
	)
}

func renderMobileErrorBubble(p theme.Palette, key string, msg protocol.Message) {
	detail := cmp.Or(timeline.ErrorDetail(msg), "An unexpected error occurred during this run.")
	dangerWell(ui.Column().Key("err-"+key), p).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 14), mygostyle.Gap(6)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6)).Children(func() {
				theme.Icon("exclamationmark.triangle", 14, p.DangerInk).Style(mygostyle.NoShrink(true))
				Label(MetaStrong, "Run ended with an error.", p.DangerInk)
			})
			Label(Body, detail, p.TextSecondary)
		})
}

func renderMobileErrorBanner(

	st *state.AppState,
	s *Shell,
	p theme.Palette,
	th *protocol.Thread,
	threadID string,
) {
	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain
	title := "Thread error"
	deleteLabel := "Delete Thread"
	if isCaptain {
		title = "Captain failed"
		deleteLabel = "Delete Captain"
	}

	errMsg := ""
	if th != nil {
		errMsg = st.ThreadErrorMessage(*th)
	}
	detail := errMsg
	if detail == "" {
		detail = "The last run exited with an error."
	}
	hint := state.ErrorRecoveryHint(errMsg)

	ui.Column().Key("mobile-err-banner-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(4, 12, 6, 12), mygostyle.NoShrink(true)).
		Children(func() {
			dangerWell(ui.Column(), p).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14, 14, 10, 14), mygostyle.Gap(10)).
				Children(func() {
					ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
						ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
							theme.Icon("exclamationmark.triangle", 16, p.DangerInk).Style(mygostyle.NoShrink(true))
							Label(RowTitle, title, p.DangerInk).Style(mygostyle.SingleLine(true))
						})
						Label(Body, detail, p.TextSecondary)
						Label(Meta, hint, p.TextMuted)
					})

					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
						Button("mobile-err-retry-"+threadID, ButtonSpec{Label: "Retry"}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() {
								mygo.Haptics.Selection()
								retryMobileThread(st, s, th, threadID)
							})
						Button("mobile-err-delete-"+threadID, ButtonSpec{Variant: ButtonDanger, Label: deleteLabel}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() {
								mygo.Haptics.Warning()
								deleteMobileThread(st, s, th, threadID)
							})
					})
				})
		})
}

func retryMobileThread(st *state.AppState, s *Shell, th *protocol.Thread, threadID string) {
	if st == nil || st.Backend == nil || threadID == "" {
		return
	}
	delete(st.ThreadErrors, threadID)
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	st.Touch(state.DomainThreads, state.DomainToasts)

	if msgID := st.LastUserMessageID(threadID); msgID != "" {
		runBackendWithTimeout(st, st.MessageTimeout(threadID, 15*time.Second), func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
				ThreadID:  threadID,
				MessageID: msgID,
			}, nil)
		}, func(err error) {
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				st.PushToast(state.ToastError, "Retry failed", err.Error())
			}
		})
		return
	}

	provID, modelID, effort, speed, perm, _, _ := activeComposerConfig(st, s, th)
	prompt := "Retry starting this session and report your status."
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		perm = "" // The hub goes by what the Captain has.
		prompt = "Retry starting this Captain session and report your status."
	}
	params := protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           prompt,
		ProviderID:     provID,
		ModelID:        modelID,
		Effort:         effort,
		Speed:          speed,
		PermissionMode: perm,
	}
	runBackendWithTimeout(st, st.MessageTimeout(threadID, 15*time.Second), func(ctx context.Context) error {
		_, err := st.Backend.SendMessage(ctx, params)
		if errors.Is(err, state.ErrBackendUnavailable) {
			return st.Backend.Call(ctx, protocol.MethodMessageSend, params, nil)
		}
		return err
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			st.PushToast(state.ToastError, "Retry failed", err.Error())
		}
	})
}

func deleteMobileThread(st *state.AppState, s *Shell, th *protocol.Thread, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain
	title := ""
	if th != nil {
		title = th.Title
	}
	gone := func() {
		st.RemoveThread(threadID)
		if s != nil {
			if s.LastThreadID == threadID {
				s.LastThreadID = ""
			}
			if s.ActiveThreadID == threadID {
				s.ActiveThreadID = ""
				s.ComposingNew = false
				tab := TabInbox
				if isCaptain {
					tab = TabAgents
				}
				s.ActiveTab = tab
				s.activeTabSig.Set(tab)
			}
			s.touch()
		}
		st.Touch(state.DomainThreads, state.DomainData, state.DomainNav)
	}
	if state.IsPendingLaunchID(threadID) {
		st.DismissPendingLaunch(threadID)
		gone()
		return
	}
	toastTitle := "Thread deleted"
	if isCaptain {
		toastTitle = "Captain deleted"
	}
	run := func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		runBackendWithTimeout(st, timeout, work, done)
	}
	st.DeleteThread(run, threadID, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			st.PushToast(state.ToastError, "Delete failed", err.Error())
			return
		}
		gone()
		st.PushToast(state.ToastInfo, toastTitle, title)
	})
}

var (
	mobileNotifBellSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 6a4 4 0 0 0-8 0c0 3.5-1.5 5-1.5 5h11S12 9.5 12 6z"/><path d="M6.7 13a1.5 1.5 0 0 0 2.6 0"/></svg>`))
	mobileMinimizeSVG  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><line x1="4" y1="8" x2="12" y2="8"/></svg>`))
	mobileExpandSVG    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="9.5 3 13 3 13 6.5"/><line x1="8.5" y1="7.5" x2="13" y2="3"/><polyline points="6.5 13 3 13 3 9.5"/><line x1="7.5" y1="8.5" x2="3" y2="13"/></svg>`))
	mobileChevronUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 10 8 5.5 12.5 10"/></svg>`))
	mobileChevronDnSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 6 8 10.5 12.5 6"/></svg>`))
)

func renderMobileNotificationCard(st *state.AppState, s *Shell, p theme.Palette, key string, it protocol.TurnItem) {
	if s != nil {
		s.ensureMaps()
	}
	data := state.ParseNotificationTurnItem(it)
	expanded := s != nil && s.ExpandedItems[key]

	tone := theme.ToneSuccess
	switch data.StatusKind {
	case "failed":
		tone = theme.ToneDanger
	case "needs_you":
		tone = theme.ToneWarning
	case "working":
		tone = theme.ToneInfo
	}
	tc := p.Tone(tone)

	card := ui.Column().Key("m-ntf-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Radius(RadiusGroup), mygostyle.Overflow(mygostyle.Clip))
	CardFill(card, p).Children(func() {
		hdr := ui.Row().Key("m-ntf-hdr-"+key).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(10, 12, 10, 14), mygostyle.Align(mygostyle.Center), mygostyle.Gap(rowGap)).
			Role(ui.RoleButton).
			Label(data.Title).
			OnClick(func() {
				mygo.Haptics.Selection()
				if s != nil {
					s.holdChat()
					s.ensureMaps()
					s.ExpandedItems[key] = !expanded
					s.touch()
				}
			})
		PressFill(hdr, p).Children(func() {
			ui.Row().Style(
				mygostyle.Width(leadingSlot),
				mygostyle.Height(leadingSlot),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Justify(mygostyle.Center),
				mygostyle.Radius(8),
				mygostyle.Background(tc.Solid.Alpha(tonalAlpha)),
				mygostyle.NoShrink(true),
			).Children(func() {
				ui.Icon(mobileNotifBellSVG).Style(mygostyle.Width(16), mygostyle.Height(16), mygostyle.TextColor(tc.Ink))
			})
			Label(RowTitle, data.Title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Label: data.StatusLabel})
			chev := "chevron.right"
			if expanded {
				chev = "chevron.down"
			}
			theme.Icon(chev, 12, p.TextFaint).Style(mygostyle.NoShrink(true))
		})

		bodyInset := float32(14 + leadingSlot + rowGap)
		if !expanded {
			if data.Preview != "" || data.FromThreadID != "" {
				var previews *state.PlainPreviewCache
				if s != nil {
					previews = &s.NotifPreviews
				}
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 14, 12, bodyInset), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
					if data.Preview != "" {
						Label(Meta, previews.Text(key, data.Preview), p.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
					}
					crewPlaceMark(st, data.FromThreadID)
				})
			}
			return
		}
		ui.Column().Key("m-ntf-body-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10), mygostyle.Padding(0, 14, 14, 14)).Children(func() {
			s.markdownView(func(o *markdown.Options) {
				markdown.View(data.FullBody, o).Key("m-ntf-md-" + key).Style(mygostyle.Width(mygostyle.Fill))
			})
			if data.FromThreadID != "" {
				targetID := data.FromThreadID
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center)).Children(func() {
					Button("m-ntf-open-"+key, ButtonSpec{
						Variant: ButtonTonal,
						Compact: true,
						Icon:    "bubble.left.and.bubble.right",
						Label:   "Open crew thread",
					}).OnClick(func() {
						mygo.Haptics.Selection()
						s.openThread(st, targetID)
					})
					crewPlaceMark(st, targetID)
				})
			}
		})
	})
}

func renderMobileHTMLVisualCard(st *state.AppState, s *Shell, p theme.Palette, threadID, key string, vis state.VisualTurnData) {
	if st != nil && vis.ID != "" {
		if meta, ok := st.LatestVisualMeta(vis.ID); ok {
			if meta.Version > vis.Version {
				vis.Version = meta.Version
			}
			if strings.TrimSpace(meta.Title) != "" {
				vis.Title = strings.TrimSpace(meta.Title)
			}
			if strings.TrimSpace(meta.Description) != "" {
				vis.Description = strings.TrimSpace(meta.Description)
			}
			if vis.FileURL == "" && meta.FileURL != "" {
				vis.FileURL = state.NormalizeVisualURL(meta.FileURL)
			}
		}
	}
	hasTarget := strings.TrimSpace(vis.FileURL) != "" || strings.TrimSpace(vis.ID) != ""

	card := ui.Column().Key("m-vis-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14), mygostyle.Gap(12), mygostyle.Radius(RadiusGroup))
	CardFill(card, p).Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Start), mygostyle.Gap(rowGap)).Children(func() {
			ui.Row().
				Style(
					mygostyle.Width(36),
					mygostyle.Height(36),
					mygostyle.Align(mygostyle.Center),
					mygostyle.Justify(mygostyle.Center),
					mygostyle.Radius(10),
					mygostyle.Background(p.Accent.Alpha(tonalAlpha)),
					mygostyle.NoShrink(true),
				).
				Children(func() {
					theme.Icon("sparkles", 18, p.AccentInk)
				})
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(4)).Children(func() {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(6)).Children(func() {
					Label(Caption, "Interactive Visual", p.AccentInk).Style(mygostyle.SingleLine(true))
					if vis.Version > 1 {
						Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: fmt.Sprintf("v%d", vis.Version)})
					}
				})
				Label(RowTitle, vis.Title, p.Text).Style(mygostyle.MaxLines(2))
				if vis.Description != "" {
					Label(Meta, vis.Description, p.TextMuted).Style(mygostyle.MaxLines(2))
				}
			})
		})

		openBtn := Button("m-vis-open-"+key, ButtonSpec{
			Variant:  ButtonTonal,
			Icon:     "sparkles",
			Label:    "Open Visual",
			Disabled: !hasTarget,
		}).Style(mygostyle.Width(mygostyle.Fill))
		openBtn.OnClick(func() {
			if !hasTarget {
				return
			}
			mygo.Haptics.Selection()
			s.openVisualSheet(st, threadID, vis)
			artifactURL := vis.FileURL
			if artifactURL == "" && s != nil {
				artifactURL = s.VisualSheetURL
			}
			// A file of the hub's machine isn't here; the sheet shows its page.
			isHubFile := strings.HasPrefix(strings.ToLower(artifactURL), "file:") && st.IsRemoteHub()
			if st != nil && artifactURL != "" && !isHubFile {
				st.OpenVisualArtifact(threadID, artifactURL, vis.Title)
			}
		})
	})
}

func renderThinkingRow() {
	c := ui.Current()
	ui.Row().Key("mobile-thinking").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8), mygostyle.Padding(2, 0)).
		Children(func() {
			theme.Activity(16, true)
			ui.Show(func() bool { return c.Preferences().ReduceMotion }, func() {
				Label(Meta, "Thinking…", mygostyle.Color{})
			}, func() {
				theme.ShimmerText("Thinking…", typeScale[Meta].Size, mygostyle.Color{}, mygostyle.Color{})
			})
		})
}

// renderBackgroundRow says that the agent waits for its work in the
// background. The composer sends as in an idle thread, so the stop is here.
func renderBackgroundRow(stop func()) {
	ui.Row().Key("mobile-background").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).
		Children(func() {
			theme.Activity(16, false)
			Label(Meta, state.BackgroundTitle, mygostyle.Color{}).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			Button("mobile-background-stop", ButtonSpec{Label: "Stop", Compact: true}).OnClick(stop)
		})
}

// --- Touch-Native Interactive Takeover Cards ---

func renderTakeoverCard(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
	if pendingCount > 1 && req.Kind != protocol.RequestKindClarify { // whose card has its own
		turn := func(by int) func() {
			return func() {
				mygo.Haptics.Selection()
				s.turnTakeover(st, threadID, req.Key(), by)
				s.touch()
			}
		}
		ui.Row().Key("m-takeover-turn-"+req.Key()).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, 4, 0, 16)).Children(func() {
			Label(MetaStrong, fmt.Sprintf("Needs you %d/%d", pendingIdx+1, pendingCount), p.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.Grow(1))
			mobileTakeoverIconButton("m-takeover-prev-"+req.Key(), "Previous", mobileChevronUpSVG, turn(-1))
			mobileTakeoverIconButton("m-takeover-next-"+req.Key(), "Next", mobileChevronDnSVG, turn(1))
		})
	}
	switch req.Kind {
	case protocol.RequestKindPermission:
		renderPermissionTakeover(st, s, p, threadID, req)
	case protocol.RequestKindClarify:
		renderClarifyTakeover(st, s, p, threadID, req, pendingIdx, pendingCount)
	case protocol.RequestKindEnvRequest:
		renderEnvTakeover(st, s, p, threadID, req)
	}
}

// takeoverCard draws the frame of a takeover: the Popover surface, radius 16,
// its shadow, and the amber bar on the left edge that says it needs you.
//
// In another chat than that of the thread that asks, it first says which thread
// that is and where it runs.
func takeoverCard(st *state.AppState, s *Shell, key string, p theme.Palette, threadID string, req protocol.RuntimeRequest, content func()) {
	card := ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 12, 14, 16), mygostyle.Gap(12))
	theme.PopoverSurface(card, p).Style(mygostyle.Radius(takeoverRadius), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
		ui.Box().Style(
			mygostyle.Position(mygostyle.Absolute),
			mygostyle.Top(0),
			mygostyle.Bottom(0),
			mygostyle.Left(0),
			mygostyle.Width(3),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
		).PassThrough(true)
		renderRequestOrigin(st, s, threadID, req)
		content()
	})
}

// renderRequestOrigin names the crew thread that asks, as a link to it, and its
// machine.
func renderRequestOrigin(st *state.AppState, s *Shell, threadID string, req protocol.RuntimeRequest) {
	if req.ThreadID == threadID {
		return
	}
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads, state.DomainData)
		title, place, _ := st.RequestOrigin(threadID, req)
		p := theme.Current()
		ui.Column().Key("m-req-origin-" + req.Key()).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
			ButtonFrame("m-req-origin-open-"+req.Key(), ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: "Open thread " + title}, func(mygostyle.Color) {
				Label(Meta, "Crew thread", p.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(MetaStrong, title, p.TextLink).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0))
			}).Role(ui.RoleLink).Style(mygostyle.Margin(-10, 0, -10, -12), mygostyle.Shrink(1)).OnClick(func() { s.openThread(st, req.ThreadID) })
			Label(Meta, "Runs on "+place.NamedLabel(), p.TextSecondary)
		})
	})
}

// turnTakeover shows the card by places after the one of reqID.
func (s *Shell) turnTakeover(st *state.AppState, threadID, reqID string, by int) {
	reqs := st.RequestsShownIn(threadID)
	if n := len(reqs); n > 0 {
		i := slices.IndexFunc(reqs, func(r protocol.RuntimeRequest) bool { return r.Key() == reqID })
		s.TakeoverShown[threadID] = reqs[((i+by)%n+n)%n].Key()
	}
}

const takeoverRadius float32 = 16

// takeoverTitle is a takeover's title: SheetTitle at 18.
func takeoverTitle(text string) ui.Element {
	return Label(SheetTitle, text, mygostyle.Color{}).Style(mygostyle.FontSize(18))
}

// renderMobileTakeoverBar is the minimized takeover: "● Needs you i/N · <title>".
// Tapping it or Expand restores the card with its drafts intact.
func renderMobileTakeoverBar(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, idx, total int) {
	expand := func() {
		mygo.Haptics.Selection()
		delete(s.TakeoverMinimized, threadID)
		s.touch()
	}
	title := mobileTakeoverTitle(req)
	if who, _, crew := st.RequestOrigin(threadID, req); crew {
		title = who + " · " + title
	}
	bar := ui.Row().Key("m-takeover-bar-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(ButtonHeight), mygostyle.Padding(0, 4, 0, 16), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6))
	theme.PopoverSurface(bar, p).Style(mygostyle.Radius(theme.PillRadius)).Children(func() {
		ui.Row().Key("m-takeover-bar-open-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.MinHeight(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).
			Role(ui.RoleButton).
			Label("Needs you: " + title).
			OnClick(expand).
			Children(func() {
				ui.Box().Style(
					mygostyle.Width(8),
					mygostyle.Height(8),
					mygostyle.Radius(4),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
					mygostyle.NoShrink(true),
				)
				Label(MetaStrong, "Needs you", p.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				theme.Tabular(Label(Meta, fmt.Sprintf("%d/%d", idx+1, total), p.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(Meta, "·", p.TextFaint).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				Label(Body, title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0))
			})
		mobileTakeoverIconButton("m-takeover-bar-expand-"+threadID, "Expand", mobileExpandSVG, expand)
	})
}

func mobileTakeoverTitle(req protocol.RuntimeRequest) string {
	if t := strings.TrimSpace(req.Title); t != "" {
		return t
	}
	switch req.Kind {
	case protocol.RequestKindClarify:
		if len(req.Questions) > 0 {
			if q := strings.TrimSpace(req.Questions[0].Prompt); q != "" {
				return q
			}
		}
		return "Clarification needed"
	case protocol.RequestKindEnvRequest:
		return "Credentials needed"
	default:
		return "Permission required"
	}
}

// mobileTakeoverIconButton is a ghost icon button in a 44-point hit area.
func mobileTakeoverIconButton(key, label string, icon *ui.SVG, onClick func()) {
	Button(key, ButtonSpec{Variant: ButtonGhost, Compact: true, SVG: icon, AccessLabel: label}).OnClick(onClick)
}

func mobileTakeoverMinimizeButton(s *Shell, p theme.Palette, threadID, reqID string) {
	mobileTakeoverIconButton("m-takeover-min-"+reqID, "Minimize", mobileMinimizeSVG, func() {
		mygo.Haptics.Selection()
		s.TakeoverMinimized[threadID] = true
		s.touch()
	})
}

func renderPermissionTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	title := nonEmpty(req.Title, "Permission required")
	summary := nonEmpty(req.Command, nonEmpty(req.Description, req.TargetPath))
	reqID := req.Key()
	resolve := func(decision string) {
		resolveMobileRequest(st, req.ThreadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: decision,
		})
	}

	takeoverCard(st, s, "perm-card-"+req.Key(), p, threadID, req, func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			takeoverTitle(title).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			if req.ToolName != "" && req.ToolName != protocol.ToolCrossThreadSend {
				Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: req.ToolName})
			}
			mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
		})

		if summary != "" {
			// The whole command shows: the takeover area scrolls a tall card.
			ui.Box().
				Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Padding(10, 12),
					mygostyle.Radius(RadiusChip),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().CodeBg }),
				).
				Children(func() {
					Label(Mono, summary, p.Text)
				})
		}
		if req.Reason != "" {
			Label(Body, state.RequestReason(req), p.Text)
		}

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
			Button("perm-allow-"+reqID, ButtonSpec{Variant: ButtonPrimary, Label: "Allow once"}).
				Style(mygostyle.Width(mygostyle.Fill)).
				OnClick(func() {
					mygo.Haptics.Selection()
					resolve("allow")
				})
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				// A message to another thread is allowed that once only.
				if req.ToolName != protocol.ToolCrossThreadSend && !req.OnceOnly {
					Button("perm-always-"+reqID, ButtonSpec{Label: "Always allow"}).
						Style(mygostyle.Grow(1), mygostyle.Basis(0)).
						OnClick(func() {
							mygo.Haptics.Selection()
							resolve("always")
						})
				}
				Button("perm-deny-"+reqID, ButtonSpec{Variant: ButtonDanger, Label: "Deny"}).
					Style(mygostyle.Grow(1), mygostyle.Basis(0)).
					OnClick(func() {
						mygo.Haptics.Warning()
						resolve("deny")
					})
			})
		})
	})
}

func renderClarifyTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
	c := ui.Current()
	questions := req.Questions
	if len(questions) == 0 {
		questions = []protocol.ClarifyQuestion{
			{
				ID:         "q-default",
				Prompt:     req.Description,
				AllowOther: true,
			},
		}
	}

	reqID := req.Key()

	ui.DynamicOn(func() int {
		_ = s.track()
		stVal := s.ClarifyStep[reqID]
		if stVal < 0 {
			stVal = 0
		}
		if stVal >= len(questions) {
			stVal = len(questions) - 1
		}
		return stVal
	}, func(step int) {
		q := questions[step]
		qID := q.ID
		if qID == "" {
			qID = fmt.Sprintf("q-%d", step)
		}
		draftKey := reqID + ":" + qID
		selMap := s.ClarifySelected[draftKey]
		if selMap == nil {
			selMap = make(map[string]bool)
			s.ClarifySelected[draftKey] = selMap
		}

		otherPtr := s.clarifyOtherPtr(draftKey)
		otherSig := s.clarifyOtherSig(draftKey)
		allowOther := q.AllowOther || len(q.Options) == 0
		useOtherFn := func() bool {
			_ = s.track()
			return s.ClarifyUseOther[draftKey] || len(q.Options) == 0
		}
		canConfirmFn := func() bool {
			_ = s.track()
			for _, opt := range q.Options {
				oid := opt.ID
				if oid == "" {
					oid = opt.Label
				}
				if selMap[oid] {
					return true
				}
			}
			return useOtherFn() && strings.TrimSpace(otherSig.Get()) != ""
		}

		counterIdx := 1
		counterTotal := 1
		var onPrev, onNext func()
		if len(questions) > 1 {
			counterIdx = step + 1
			counterTotal = len(questions)
			onPrev = func() {
				if step > 0 {
					s.ClarifyStep[reqID] = step - 1
				} else if pendingCount > 1 {
					s.turnTakeover(st, threadID, reqID, -1)
				} else {
					s.ClarifyStep[reqID] = len(questions) - 1
				}
				s.touch()
			}
			onNext = func() {
				if step < len(questions)-1 {
					s.ClarifyStep[reqID] = step + 1
				} else if pendingCount > 1 {
					s.turnTakeover(st, threadID, reqID, 1)
				} else {
					s.ClarifyStep[reqID] = 0
				}
				s.touch()
			}
		} else if pendingCount > 1 {
			counterIdx = pendingIdx + 1
			counterTotal = pendingCount
			onPrev = func() {
				s.turnTakeover(st, threadID, reqID, -1)
				s.touch()
			}
			onNext = func() {
				s.turnTakeover(st, threadID, reqID, 1)
				s.touch()
			}
		}

		cardTitle := nonEmpty(strings.TrimSpace(req.Title), nonEmpty(strings.TrimSpace(q.Prompt), "Clarification needed"))
		relTime := state.FormatRelativeAgo(c.Now(), req.CreatedAt)

		dismissClarify := func() {
			mygo.Haptics.Selection()
			resolveMobileRequest(st, req.ThreadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
				Decision: "dismiss",
			})
		}
		confirmClarify := func() {
			if !canConfirmFn() {
				return
			}
			mygo.Haptics.Success()
			answers := make(map[string][]string, len(questions))
			for qi, qq := range questions {
				qqID := qq.ID
				if qqID == "" {
					qqID = fmt.Sprintf("q-%d", qi)
				}
				dk := reqID + ":" + qqID
				var vals []string
				for _, opt := range qq.Options {
					oid := opt.ID
					if oid == "" {
						oid = opt.Label
					}
					if s.ClarifySelected[dk][oid] {
						vals = append(vals, oid)
					}
				}
				otherVal := ""
				if pOther := s.ClarifyOther[dk]; pOther != nil {
					otherVal = strings.TrimSpace(*pOther)
				}
				if sig, ok := s.clarifyOtherSigs[dk]; ok && sig != nil {
					if sv := strings.TrimSpace(sig.Peek()); sv != "" {
						otherVal = sv
					}
				}
				if otherVal != "" && (s.ClarifyUseOther[dk] || len(vals) == 0) {
					vals = append(vals, otherVal)
				}
				if len(vals) > 0 {
					answers[qqID] = vals
				}
				delete(s.ClarifySelected, dk)
				delete(s.ClarifyOther, dk)
				delete(s.clarifyOtherSigs, dk)
				delete(s.ClarifyUseOther, dk)
			}
			delete(s.ClarifyStep, reqID)
			resolveMobileRequest(st, req.ThreadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
				Decision: "confirm",
				Answers:  answers,
			})
		}

		// choice draws one lettered answer row in the options group.
		choice := func(key, label, letter, meta string, recommended, chosen bool, onClick func()) {
			RowSeparator(ScreenMargin + leadingSlot + rowGap)
			attrs := []mygostyle.Attr{
				mygostyle.Width(mygostyle.Fill),
				mygostyle.MinHeight(RowHeight),
				mygostyle.Padding(10, ScreenMargin),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Gap(rowGap),
			}
			ink, tagFill, tagInk := p.Text, p.Hover, p.TextMuted
			if chosen {
				attrs = append(attrs, mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent.Alpha(tonalAlpha) }))
				ink, tagFill, tagInk = p.AccentInk, p.Accent, p.AccentText
			}
			row := ui.Row().Key(key).
				Style(attrs...).
				Role(ui.RoleButton).
				Label(label).
				Checked(chosen).
				OnClick(func() {
					mygo.Haptics.Selection()
					onClick()
					s.touch()
				})
			if !chosen {
				PressFill(row, p)
			}
			row.Children(func() {
				ui.Row().Style(
					mygostyle.Width(leadingSlot),
					mygostyle.Height(leadingSlot),
					mygostyle.Align(mygostyle.Center),
					mygostyle.Justify(mygostyle.Center),
					mygostyle.Radius(8),
					mygostyle.Background(tagFill),
					mygostyle.NoShrink(true),
				).Children(func() {
					Label(MetaStrong, letter, tagInk).Style(mygostyle.SingleLine(true))
				})
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Baseline), mygostyle.Wrap(true), mygostyle.Gap(6)).Children(func() {
						Label(RowTitle, label, ink)
						if recommended {
							Label(Meta, "· Recommended", p.TextMuted).Style(mygostyle.SingleLine(true))
						}
					})
					if meta != "" {
						Label(Meta, meta, p.TextMuted).Style(mygostyle.MaxLines(2))
					}
				})
			})
		}

		takeoverCard(st, s, "clarify-card-"+req.Key(), p, threadID, req, func() {
			// 1. Header: "Needs you" + "1/N" | ^ / v cyclers, minimize, close
			ui.Row().Key("m-clarify-hdr-"+req.Key()).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(4), mygostyle.Margin(-4, 0, -4, 0)).
				Children(func() {
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(6), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
						ui.Box().Style(
							mygostyle.Width(8),
							mygostyle.Height(8),
							mygostyle.Radius(4),
							mygostyle.Background(func() mygostyle.Color { return theme.Current().Warning }),
							mygostyle.NoShrink(true),
						)
						Label(MetaStrong, "Needs you", p.TextSecondary).Style(mygostyle.SingleLine(true))
						theme.Tabular(Label(Meta, fmt.Sprintf("%d/%d", counterIdx, counterTotal), p.TextFaint)).Style(mygostyle.SingleLine(true))
					})
					if counterTotal > 1 {
						mobileTakeoverIconButton("m-clarify-prev-"+req.Key(), "Previous", mobileChevronUpSVG, func() {
							mygo.Haptics.Selection()
							onPrev()
						})
						mobileTakeoverIconButton("m-clarify-next-"+req.Key(), "Next", mobileChevronDnSVG, func() {
							mygo.Haptics.Selection()
							onNext()
						})
					}
					mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
					Button("m-clarify-close-"+req.Key(), ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: "Close"}).
						OnClick(dismissClarify)
				})

			// 2. Title + relative timestamp, context, and a distinct prompt
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
				takeoverTitle(cardTitle)
				Label(Meta, relTime, p.TextFaint).Style(mygostyle.SingleLine(true))
				desc := strings.TrimSpace(req.Description)
				prompt := strings.TrimSpace(q.Prompt)
				if desc != "" && desc != cardTitle {
					Label(Body, desc, p.TextSecondary).Style(mygostyle.Margin(4, 0, 0, 0))
				}
				if prompt != "" && prompt != cardTitle && prompt != desc {
					Label(RowTitle, prompt, p.Text).Style(mygostyle.Margin(6, 0, 0, 0))
				}
			})

			// 3. Lettered option rows ([A], [B], ..., [E] Other)
			ui.Column().Key("clarify-q-"+draftKey).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					_ = s.track()
					useOther := useOtherFn()
					Group(func() {
						for idx, opt := range q.Options {
							o := opt
							oid := o.ID
							if oid == "" {
								oid = o.Label
							}
							choice("clarify-opt-"+draftKey+"-"+oid, o.Label, string(rune('A'+idx%26)), o.Description, o.Recommended, selMap[oid], func() {
								if !q.MultiSelect {
									for k := range selMap {
										delete(selMap, k)
									}
									selMap[oid] = true
									s.ClarifyUseOther[draftKey] = false
								} else {
									selMap[oid] = !selMap[oid]
								}
							})
						}
						if allowOther {
							choice("clarify-other-opt-"+draftKey, "Other", string(rune('A'+len(q.Options)%26)), "", false, useOther, func() {
								s.ClarifyUseOther[draftKey] = true
								if !q.MultiSelect {
									for k := range selMap {
										delete(selMap, k)
									}
								}
							})
						}
					})
				})
				ui.Show(func() bool {
					return allowOther && useOtherFn()
				}, func() {
					Field("clarify-other-"+draftKey, otherSig, FieldSpec{}).
						Placeholder("Type a custom answer…").
						OnChange(func() {
							*otherPtr = otherSig.Peek()
							s.touch()
						}).
						Label("Other answer")
				})
			})

			// 4. Footer: Dismiss + the forward action
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.End), mygostyle.Gap(8)).Children(func() {
				Button("clarify-dismiss-"+reqID, ButtonSpec{Variant: ButtonGhost, Label: "Dismiss"}).
					OnClick(dismissClarify)
				ui.DynamicOn(canConfirmFn, func(canConfirm bool) {
					if step < len(questions)-1 {
						next := Button("clarify-step-next-"+reqID, ButtonSpec{
							Variant:     ButtonPrimary,
							Label:       "Next",
							AccessLabel: "Next question",
							Disabled:    !canConfirm,
						}).Style(mygostyle.MinWidth(112))
						next.OnClick(func() {
							if canConfirm {
								mygo.Haptics.Selection()
								s.ClarifyStep[reqID] = step + 1
								s.touch()
							}
						})
					} else {
						confirm := Button("clarify-confirm-"+reqID, ButtonSpec{
							Variant:  ButtonPrimary,
							Label:    "Confirm",
							Disabled: !canConfirm,
						}).Style(mygostyle.MinWidth(112))
						confirm.OnClick(confirmClarify)
					}
				})
			})
		})
	})
}

func renderEnvTakeover(st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	c := ui.Current()
	title := nonEmpty(req.Title, "Credentials needed")
	envFile := nonEmpty(req.EnvFile, ".env")

	takeoverCard(st, s, "env-card-"+req.Key(), p, threadID, req, func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
				takeoverTitle(title).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				mobileTakeoverMinimizeButton(s, p, threadID, req.Key())
			})
			if req.Description != "" {
				Label(Body, req.Description, p.TextSecondary)
			}
			note := fmt.Sprintf("Saved to git-ignored %s. Values are never exposed to the model.", envFile)
			if req.ThreadID != threadID {
				note = state.CrewSecretNote
				if req.EnvFile != "" {
					note += " Also written to git-ignored " + req.EnvFile + " in its folder."
				}
			}
			Label(Meta, note, p.TextMuted)
		})

		for _, field := range req.EnvFields {
			f := field
			dKey := req.Key() + ":" + f.Key
			valPtr := s.envDraftPtr(dKey, f.DefaultVal)
			valSig := s.envDraftSig(dKey, f.DefaultVal)

			ui.Column().Key("env-field-"+dKey).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).Children(func() {
				Label(Mono, f.Key, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Padding(0, 4))
				if f.URL != "" {
					// The link has its own line, so the destination host shows whole.
					urlStr := f.URL
					dest := urlStr
					if u, err := url.Parse(urlStr); err == nil && u.Host != "" {
						dest = u.Host
					}
					ui.Row().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
						ButtonFrame("env-url-"+dKey, ButtonSpec{
							Variant:     ButtonGhost,
							Compact:     true,
							AccessLabel: "Get key " + urlStr,
						}, func(mygostyle.Color) {
							ui.Text("Get key").Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
							Label(Meta, "· "+dest, p.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0))
						}).Role(ui.RoleLink).Style(mygostyle.Margin(-10, 0, -10, -8), mygostyle.Shrink(1)).OnClick(func() {
							c.OpenURL(urlStr)
						})
					})
				}
				if f.Description != "" {
					Label(Meta, f.Description, p.TextMuted).Style(mygostyle.Padding(0, 4))
				}

				var trailing func()
				if f.Secret {
					trailing = func() {
						ui.DynamicOn(func() bool {
							_ = s.track()
							return s.EnvRevealed[dKey]
						}, func(revealed bool) {
							toggleText := "Show"
							if revealed {
								toggleText = "Hide"
							}
							Button("env-eye-"+dKey, ButtonSpec{
								Variant:     ButtonGhost,
								Compact:     true,
								Label:       toggleText,
								AccessLabel: toggleText + " " + f.Key,
							}).OnClick(func() {
								s.EnvRevealed[dKey] = !s.EnvRevealed[dKey]
								s.touch()
							})
						})
					}
				}
				in := Field("env-in-"+dKey, valSig, FieldSpec{Mono: true, Trailing: trailing}).
					Placeholder("Enter " + f.Key).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					OnChange(func() {
						*valPtr = valSig.Peek()
					})
				if f.Secret {
					in.Password(func() bool {
						_ = s.track()
						return !s.EnvRevealed[dKey]
					})
				}
				in.Label(f.Key)
			})
		}

		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
			reqID := req.Key()
			Button("env-save-"+reqID, ButtonSpec{Variant: ButtonPrimary, Label: "Save secrets"}).
				Style(mygostyle.Grow(1), mygostyle.Basis(0)).
				Disabled(func() bool {
					for _, f := range req.EnvFields {
						if f.Required && strings.TrimSpace(s.envDraftSig(reqID+":"+f.Key, f.DefaultVal).Get()) == "" {
							return true
						}
					}
					return false
				}).
				OnClick(func() {
					mygo.Haptics.Success()
					vals := make(map[string]string, len(req.EnvFields))
					savedKeys := make([]string, 0, len(req.EnvFields))
					for _, f := range req.EnvFields {
						dKey := reqID + ":" + f.Key
						val := ""
						if vPtr := s.EnvDrafts[dKey]; vPtr != nil {
							val = *vPtr
						}
						if sig, ok := s.envDraftSigs[dKey]; ok && sig != nil && sig.Peek() != "" {
							val = sig.Peek()
						}
						if val != "" {
							vals[f.Key] = val
							savedKeys = append(savedKeys, f.Key)
						}
						delete(s.EnvDrafts, dKey)
						delete(s.envDraftSigs, dKey)
						delete(s.EnvRevealed, dKey)
					}
					scope := protocol.EnvScopeProject
					if req.ThreadID != threadID { // a crew thread's alone
						scope = protocol.EnvScopeThread
					}
					resolveMobileRequest(st, req.ThreadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
						Decision:    "submit",
						EnvValues:   vals,
						EnvScope:    scope,
						SavedKeys:   savedKeys,
						EnvFilePath: req.EnvFile,
					})
				})

			Button("env-dismiss-"+reqID, ButtonSpec{Variant: ButtonGhost, Label: "Dismiss"}).
				OnClick(func() {
					for _, f := range req.EnvFields {
						dKey := reqID + ":" + f.Key
						delete(s.EnvDrafts, dKey)
						delete(s.envDraftSigs, dKey)
						delete(s.EnvRevealed, dKey)
					}
					resolveMobileRequest(st, req.ThreadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
						Decision: "later",
					})
				})
		})
	})
}

func resolveMobileRequest(
	st *state.AppState,
	threadID, reqID string,
	newStatus protocol.RuntimeRequestStatus,
	res protocol.RuntimeRequestResolution,
) {
	if st == nil || reqID == "" {
		return
	}
	answer := st.AnswerParams(threadID, reqID, res)
	takeBack := st.AnswerRequest(threadID, reqID, newStatus, res)
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.ResolveRequest(ctx, answer)
	}, func(err error) { st.AnswerDone(err, takeBack) })
}

// --- Glitched Touch Composer ---

const (
	composerActionGap   float32 = 8                       // from the send circle to the card's edge around it
	composerActionInset         = theme.HairlineWidth + 6 // from the send circle to the corner of the card's box
	composerNotchSize           = CompactHeight + composerActionGap + composerActionInset
	// composerHitInset places the button, whose hit area is larger than the
	// circle it draws.
	composerHitInset = composerActionInset - (HitMin-CompactHeight)/2
)

// composerContour is the composer card's outline: the card steps in around
// the send button, which sits in its bottom right corner.
var composerContour = theme.NotchedContour(RadiusComposer, theme.Notch{
	Width:  composerNotchSize,
	Height: composerNotchSize,
	Radius: CompactHeight/2 + composerActionGap,
})

// renderComposerSurface paints card's surface and edge along composerContour,
// with an accent ring and glow while card holds the focus.
func renderComposerSurface(card ui.Element) {
	focus := ui.AnimateTo(func() float32 {
		if card.FocusWithin() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
	theme.ContourSurface(theme.ContourSpec{
		Outline: composerContour,
		Fill:    func() mygostyle.Color { return theme.Current().Card },
		Border:  func() mygostyle.Color { return theme.Current().Border },
		Shadows: func() []mygostyle.BoxShadow {
			k := focus.Get()
			if k <= 0.01 {
				return nil
			}
			accent := theme.Current().Accent
			return []mygostyle.BoxShadow{
				{Spread: 1, Color: accent.Alpha(0.6 * k)},
				{Y: 8, Blur: 30, Color: accent.Alpha(0.14 * k)},
			}
		},
	})
}

func renderTouchComposer(
	st *state.AppState,
	s *Shell,
	threadID string,
	bottomBarVisible bool,
) {
	_ = bottomBarVisible

	configOf := func() (
		provID, modelID string,
		effort protocol.ReasoningEffort,
		speed protocol.ModelSpeed,
		perm protocol.PermissionMode,
		hostID, projID string,
		th *protocol.Thread,
		isCaptain, isPending, isWorking bool,
	) {
		if threadID != "" {
			if found, ok := chatThread(st, threadID); ok {
				th = found
			}
		}
		isCaptain = th != nil && th.Kind == protocol.ThreadKindCaptain
		provID, modelID, effort, speed, perm, hostID, projID = activeComposerConfig(st, s, th)
		isPending = st.PendingLaunch(threadID) != nil
		isWorking = th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
		return provID, modelID, effort, speed, perm, hostID, projID, th, isCaptain, isPending, isWorking
	}

	if threadID == "" {
		s.watchNewThread(st)
	}

	send := func(busyDelivery string) {
		provID, modelID, effort, speed, perm, hostID, projID, _, _, _, _ := configOf()
		sendMobileMessage(st, s, threadID, provID, modelID, effort, speed, perm, hostID, projID, busyDelivery)
	}
	sendAgain := func(commandID string) {
		provID, modelID, effort, speed, perm, hostID, _, _, _, isPending, isWorking := configOf()
		if isPending {
			return
		}
		msg, ok := st.TakeUnsentMessage(threadID, commandID)
		if !ok {
			return
		}
		s.postMessage(st, protocol.MessageSendParams{
			CommandID:      msg.CommandID,
			ThreadID:       threadID,
			Text:           msg.Text,
			AttachmentIDs:  msg.AttachmentIDs(),
			Delivery:       st.BusyDelivery(st.CanSteer(threadID, provID, hostID)),
			ProviderID:     provID,
			ModelID:        modelID,
			Effort:         effort,
			Speed:          speed,
			PermissionMode: perm,
		}, msg.Attachments, isWorking)
	}
	workingFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return canStop(st, threadID)
	}
	canSteerFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		provID, _, _, _, _, hostID, _, _, _, _, _ := configOf()
		return st.CanSteer(threadID, provID, hostID)
	}

	// otherDeliveryFn is the way a message would not go now, or "" when there
	// is one way only.
	otherDeliveryFn := func() string {
		if !workingFn() || !canSteerFn() {
			return ""
		}
		if st.BusyDelivery(true) == "steer" {
			return "queue"
		}
		return "steer"
	}

	ui.Column().Key("mobile-composer-dock").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(6, 12, 4, 12), mygostyle.Gap(8), mygostyle.NoShrink(true)).
		Children(func() {
			// 1-tap prompt suggestion pill directly above the composer card.
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				draft := s.draftTextSig.Get()
				_, _, _, _, _, _, _, _, _, isPending, isWorking := configOf()
				if threadID != "" && !isPending && !isWorking && strings.TrimSpace(draft) == "" {
					if suggestedText, _, ok := st.ActivePromptSuggestion(threadID); ok {
						renderMobilePromptSuggestionPill(st, s, theme.Current(), threadID, suggestedText)
					}
				}
			})

			renderMobileUnsent(st, threadID, sendAgain)
			s.renderMobileQueue(st, threadID)

			// The composer card: Card surface, accent ring and glow on focus,
			// the working glow while an agent runs. It steps in around the
			// send button at its corner.
			card := ui.Column().Key("mobile-composer-card").
				Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Padding(9, 9, composerHitInset, 15),
					mygostyle.Gap(4),
				)

			card.Children(func() {
				renderComposerSurface(card)
				theme.ContourGlow(workingFn, composerContour, ui.Untrack(theme.Current).Accent, s.draftTextSig.Get)

				renderDraftFiles(st, s)

				placeholderFn := func() string {
					_ = st.Track(state.DomainThreads, state.DomainData)
					if pl := st.PendingLaunch(threadID); pl != nil {
						if pl.Failed {
							return "Setup failed — retry or dismiss above"
						}
						return "Setting up environment…"
					}
					if workingFn() {
						if st.BusyDelivery(canSteerFn()) == "steer" {
							return "Steer the agent…"
						}
						return "Queue a follow-up…"
					}
					return "Message Glitched Nova…"
				}
				input := ui.TextArea(s.draftTextSig).
					Lines(1, 5).
					Placeholder(placeholderFn).
					Key("mobile-composer-input").
					Ref(&s.ComposerEl)
				RowTitle.Apply(input).Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.MinHeight(0),
					mygostyle.Padding(13, 6, 13, 0),
					mygostyle.Background(mygostyle.Transparent),
					mygostyle.BorderWidth(0),
					mygostyle.BorderColor(mygostyle.Transparent),
					mygostyle.FontWeight(mygostyle.Weight(typeScale[Body].Weight)),
					mygostyle.TextColor(func() mygostyle.Color { return theme.Current().Text }),
					mygostyle.PlaceholderColor(func() mygostyle.Color { return theme.Current().TextMuted }),
				).Label("Message")

				// Control row: the model, speed and access chips in one row that
				// scrolls sideways, then the attach button beside the notch.
				ui.Row().Key("mobile-composer-controls").
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, composerNotchSize-9+6, 0, 0)).
					Children(func() {
						chips := ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Margin(0, 0, 0, -6)).Key("mobile-composer-chips")
						edgeScroll(chips, 0, 6, func() {
							ui.Dynamic(func() {
								_ = st.Track(state.DomainThreads, state.DomainData)
								_ = s.track()
								provID, modelID, effort, speed, perm, hostID, _, _, isCaptain, _, _ := configOf()
								renderComposerChips(st, s, theme.Current(), provID, modelID, hostID, effort, speed, perm, isCaptain)
							})
						})
						renderAttachButton(st, s, threadID)
					})

				// Send or Stop, in the notch of the card's corner. Send follows
				// Settings -> "Messages sent while the agent is working"; holding
				// it offers the other way for one message, and Stop.
				ui.Box().Key("mobile-composer-action").
					Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Right(composerHitInset), mygostyle.Bottom(composerHitInset)).
					Children(func() {
						renderActionButton(st, s, threadID, workingFn, otherDeliveryFn, send)
					})
			})

			// Target line under the composer -> opens the Project & Host sheet.
			ctxTextFn := func() string {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				_, _, _, _, _, hostID, projID, _, _, _, _ := configOf()
				hostName := st.HostDisplayName(hostID)
				if status := st.BoatHostStatus(hostID); status.Label != "" {
					return status.Label + " · " + hostName
				}
				if projName := projectNameByID(st, projID); projName != "" {
					return hostName + " · " + projName
				}
				return hostName + " · Scratch workspace"
			}
			noteFn := func() string {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				return s.newThreadNote(st)
			}
			bar := ui.Row().Key("mobile-project-host-bar").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(0, 10), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.Radius(RadiusControl)).
				Role(ui.RoleButton).
				Label(func() string {
					if threadID == "" {
						return "Project and host " + ctxTextFn() + " · " + noteFn()
					}
					return "Project and host " + ctxTextFn()
				}).
				Description(func() string {
					if workingFn() {
						return "Has Stop run while the agent works"
					}
					return ""
				}).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.ProjectSheetOpen = true
					s.projectSheetSig.Set(true)
					s.touch()
				})
			PressFill(bar, theme.Palette{}).Children(func() {
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
					ink := mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted })
					LabelBind(Meta, ctxTextFn, mygostyle.Color{}).Style(ink, mygostyle.SingleLine(true))
					if threadID == "" {
						LabelBind(Meta, noteFn, mygostyle.Color{}).Style(ink, mygostyle.SingleLine(true))
					}
				})
				ui.Show(func() bool {
					_ = st.Track(state.DomainThreads)
					_ = s.track()
					return !fixedPlacement(st, threadID)
				}, func() {
					Label(Meta, "Change", mygostyle.Color{}).Style(
						mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }),
						mygostyle.SingleLine(true),
						mygostyle.NoShrink(true),
					)
				})
				theme.Icon("chevron.right", 11, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
			})
		})
}

// composerChip is a control in the composer's chip row: a 36-point face on
// the quiet hover fill, in a 44-point hit area, with no outline. fill
// replaces the hover fill when it is set, as for a speed or access tint.
func composerChip(key, label string, fill mygostyle.Color, content func(face ui.Element)) ui.Element {
	hit := ui.ButtonBase().Key(key).Style(mygostyle.Height(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Label(label)
	pressed := ui.NewSignal(false)
	hit.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressed.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
		}
	})
	return hit.Children(func() {
		face := ui.Row().
			Style(
				mygostyle.Height(CompactHeight),
				mygostyle.Padding(0, 10),
				mygostyle.Gap(6),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Radius(RadiusChip),
				mygostyle.Background(func() mygostyle.Color {
					cur := theme.Current()
					base := fill
					if base == (mygostyle.Color{}) {
						base = cur.Hover
					}
					if pressed.Get() {
						return theme.Over(cur.Active, base)
					}
					return base
				}),
				theme.PressFade,
			)
		face.Children(func() { content(face) })
	})
}

func renderComposerChips(
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	provID, modelID, hostID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	isCaptain bool,
) {
	openModel := func() {
		mygo.Haptics.Selection()
		s.ModelSheetOpen = true
		s.modelSheetSig.Set(true)
		s.touch()
	}

	// Model: provider tile, short name, effort as a tonal chip. As on the
	// desktop, the chip itself carries the speed: an electric border and a
	// bolt for Fast and Superfast, the effort border otherwise.
	name := shortModelLabel(st, hostID, modelID)
	if modelID == "" && provID != "" {
		name = strings.TrimSpace(theme.LabName(provID) + " Default")
	}
	label := name
	if effort != "" {
		label += " · " + effortShortLabel(effort)
	}
	hasSpeed := speed == protocol.ModelSpeedFast || speed == protocol.ModelSpeedUltrafast
	spLabel, spFG, _ := speedModeVisuals(speed)
	composerChip("mobile-model-pill", "Model "+label, mygostyle.Color{}, func(face ui.Element) {
		glowFn := func() float32 {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			if hasSpeed {
				return 0
			}
			return theme.EffortGlowStrength(string(effort))
		}
		theme.EffortGlow(face, glowFn, func() bool { return effort == protocol.EffortMax }, false, RadiusChip)
		if hasSpeed {
			theme.ElectricBorder(string(speed), s.SpeedChangedAt, RadiusChip)
		}
		theme.ProviderTile(provID, 20)
		Label(MetaStrong, name, p.Text).Style(mygostyle.SingleLine(true), mygostyle.MaxWidth(145))
		if effort != "" {
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: theme.EffortColor(string(effort), p.Dark), Label: effortShortLabel(effort)}).Style(mygostyle.Height(22))
		}
		if hasSpeed {
			theme.ZapIcon("mobile-model-zap", 14, speed == protocol.ModelSpeedUltrafast, true, spFG, s.SpeedChangedAt, true).Label("Speed " + spLabel)
		}
	}).OnClick(openModel)

	// Access: strictly 3 levels. A Captain's is in the header.
	if !isCaptain {
		accLabel, accIcon, accFG, accBG := accessModeVisuals(p, perm)
		if perm != protocol.PermissionAutoEdit && perm != protocol.PermissionFullAccess {
			// The default level is a quiet ghost chip, not a muted one.
			accFG, accBG = p.TextSecondary, mygostyle.Color{}
		}
		composerChip("mobile-access-pill", "Access "+accLabel, accBG, func(ui.Element) {
			if accIcon != nil {
				ui.Icon(accIcon).Style(mygostyle.Width(16), mygostyle.Height(16), mygostyle.TextColor(accFG))
			}
			Label(MetaStrong, accLabel, accFG).Style(mygostyle.SingleLine(true))
		}).OnClick(func() {
			mygo.Haptics.Selection()
			s.AccessSheetOpen = true
			s.accessSheetSig.Set(true)
			s.touch()
		})
	}
}

// renderMobileQueue lists the messages waiting for the turn to end, each to
// send now or cancel.
func (s *Shell) renderMobileQueue(st *state.AppState, threadID string) {
	queued := func() []protocol.QueuedMessage {
		_ = st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		return st.QueuedFollowUps(threadID)
	}
	waiting := func() []protocol.QueuedMessage {
		_ = st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		return st.WaitingMessages(threadID)
	}
	renderWaitingMessages("mobile-waiting", waiting, func() string {
		title, _ := state.WaitingTitle(waiting())
		return title
	}, func() string {
		_, reason := state.WaitingTitle(waiting())
		return reason
	}, func(qm protocol.QueuedMessage) waitingMessage {
		m := waitingMessage{id: qm.ID, text: qm.Text, icon: "moon.zzz", drop: "Cancel message", onDrop: func() { st.CancelQueued(threadID, qm.ID) }}
		if qm.Error != "" {
			m.icon, m.drop = "exclamationmark.triangle", "Discard"
			m.send, m.onSend = "Retry", func() { st.RetryWaiting(threadID, qm.ID) }
		}
		return m
	})
	renderWaitingMessages("mobile-queue", queued, func() string {
		return fmt.Sprintf("Queued for after this turn (%d)", len(queued()))
	}, nil, func(qm protocol.QueuedMessage) waitingMessage {
		return waitingMessage{
			id: qm.ID, text: qm.Text, icon: "clock",
			send: "Send now", onSend: func() {
				st.SendQueuedNow(threadID, qm)
				s.ChatScroll.ScrollTo(0, math.MaxFloat32)
			},
			drop: "Cancel queued message", onDrop: func() { st.CancelQueued(threadID, qm.ID) },
		}
	})
}

// renderMobileUnsent lists the messages the hub didn't take, each to send
// again or discard.
func renderMobileUnsent(st *state.AppState, threadID string, sendAgain func(commandID string)) {
	unsent := func() []state.UnsentMessage {
		st.TrackThreadMessages(threadID)
		return st.Unsent(threadID)
	}
	renderWaitingMessages("mobile-unsent", unsent, func() string {
		msgs := unsent()
		return fmt.Sprintf("%s (%d)", state.UnsentTitle(msgs), len(msgs))
	}, nil, func(m state.UnsentMessage) waitingMessage {
		return waitingMessage{
			id: m.CommandID, text: m.Text, icon: "exclamationmark.triangle",
			send: "Send again", onSend: func() { sendAgain(m.CommandID) },
			drop: "Discard", onDrop: func() { st.TakeUnsentMessage(threadID, m.CommandID) },
		}
	})
}

// waitingMessage is a message above the composer with its two actions.
type waitingMessage struct {
	id, text, icon string
	send, drop     string // what the buttons are called; without send, there is only drop
	onSend, onDrop func()
}

// renderWaitingMessages lists messages above the composer under a title and an
// optional note. More than two scroll, with the third showing in part.
func renderWaitingMessages[T any](key string, items func() []T, title, note func() string, row func(T) waitingMessage) {
	ui.Show(func() bool { return len(items()) > 0 }, func() {
		ui.Column().Key(key).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, 10), mygostyle.Gap(4), mygostyle.NoShrink(true)).
			Children(func() {
				LabelBind(Meta, title, mygostyle.Palette.TextMuted).Style(mygostyle.SingleLine(true))
				if note != nil {
					ui.Show(func() bool { return note() != "" }, func() {
						LabelBind(Meta, note, mygostyle.Palette.TextMuted).Style(mygostyle.MaxLines(3))
					})
				}
				ui.ScrollView().Key(key+"-scroll").Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxHeight(2.5*HitMin), mygostyle.NoShrink(true)).Children(func() {
					ui.For(items, func(it T) string { return row(it).id + row(it).send }, func(it T) {
						m := row(it)
						_, text := protocol.SplitMessageLinkedThreads(m.text)
						text = cmp.Or(strings.TrimSpace(text), "Attachments")
						ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
							theme.Icon(m.icon, 14, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
							Label(Meta, text, mygostyle.Color{}).
								Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }), mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
							if m.send != "" {
								Button("qsend-"+m.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: m.send, AccessLabel: m.send + ": " + text}).OnClick(func() {
									mygo.Haptics.Light()
									m.onSend()
								})
							}
							Button("qcancel-"+m.id, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "xmark", AccessLabel: m.drop + ": " + text}).OnClick(func() {
								mygo.Haptics.Selection()
								m.onDrop()
							})
						})
					})
				})
			})
	})
}

// stopGuard is how long a new Stop takes no tap, which may be meant for the
// Send that was in its place.
const stopGuard = 700 * time.Millisecond

// renderActionButton is the composer's one round button: Stop while the agent
// works and nothing is drafted, else Send, faint while there is nothing to
// send. Send, held while the agent works, offers otherFn's delivery, where
// there is one, and Stop. send gets the delivery, or "" for the usual one.
func renderActionButton(st *state.AppState, s *Shell, threadID string, workingFn func() bool, otherFn func() string, send func(delivery string)) {
	c := ui.Current()
	draftedFn := func() bool {
		_ = s.track()
		return strings.TrimSpace(s.draftTextSig.Get()) != "" || len(s.shownFiles()) > 0
	}
	canSendFn := func() bool {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return draftedFn() && st.PendingLaunch(threadID) == nil && !st.StartingTurn(threadID) && (threadID != "" || !s.checkingProject(st))
	}
	stopFn := func() bool { return !draftedFn() && workingFn() }
	stop := func() {
		if ui.Untrack(workingFn) {
			mygo.Haptics.Medium()
			stopMobileThread(st, threadID)
		}
	}
	submit := func(delivery string) {
		if ui.Untrack(canSendFn) {
			mygo.Haptics.Light()
			// Without the focus, a keyboard's Enter can't press it again.
			c.Blur()
			send(delivery)
		}
	}

	stopReady := false
	guard := func() {}
	ui.OnCleanup(func() { guard() })
	ui.Watch(stopFn, func(on, _ bool) {
		guard()
		stopReady = false
		if on {
			guard = c.After(stopGuard, func() { stopReady = true })
		}
	})
	// face is what a tap does now.
	face := func() string {
		switch {
		case !ui.Untrack(stopFn):
			return "send"
		case stopReady:
			return "stop"
		}
		return "wait"
	}

	pressed := ui.NewSignal(false)
	pressedOn, presses := "", 0 // the face under the finger as it came down
	btn := ui.ButtonBase().Key("mobile-action-btn").Style(mygostyle.Width(HitMin), mygostyle.Height(HitMin), mygostyle.NoShrink(true))
	btn.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressedOn = face()
				presses++
				pressed.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
			// Not every press ends in a click, which would come right away.
			n := presses
			c.Post(func() {
				if n == presses {
					pressedOn = ""
				}
			})
		}
	})
	btn.Label(func() string {
		if stopFn() {
			return "Stop run"
		}
		return "Send message"
	}).
		Description(func() string {
			other := otherFn()
			switch {
			case !workingFn() || !draftedFn():
				return ""
			case other == "":
				return "Hold to stop the run"
			}
			return "Hold to " + strings.ToLower(deliveryTitle(other)) + " instead, or to stop the run"
		}).
		Disabled(func() bool { return !stopFn() && !canSendFn() }).
		DimDisabled(false).
		OnClick(func() {
			// A tap on a button that changed under the finger does nothing.
			now := face()
			if cmp.Or(pressedOn, now) != now {
				return
			}
			switch now {
			case "stop":
				stop()
			case "send":
				submit("")
			}
		})
	btn.Draw(func(pt *ui.Painter, r ui.Rect) {
		cur := theme.Current()
		stopping, down := ui.Untrack(stopFn), pressed.Peek()
		off := disabledFace(cur)
		fill, ink := off.fill, off.ink
		switch {
		case stopping && down:
			fill = cur.Danger.Alpha(0.26)
		case stopping:
			fill = cur.Danger.Alpha(0.16)
		case ui.Untrack(canSendFn):
			fill, ink = cur.Accent, cur.AccentText
			if down {
				fill = cur.AccentPressed
			}
		}
		// The face is opaque, as it sits outside the card.
		const size = CompactHeight
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		pt.Fill(ui.Rect{X: cx - size/2, Y: cy - size/2, W: size, H: size}, theme.Over(fill, cur.Card), size/2)
		if stopping {
			pt.Fill(ui.Rect{X: cx - 6, Y: cy - 6, W: 12, H: 12}, cur.DangerInk, 3)
			return
		}
		var path ui.Path
		path.MoveTo(cx, cy+6).LineTo(cx, cy-6)
		path.MoveTo(cx-5, cy-1).LineTo(cx, cy-6).LineTo(cx+5, cy-1)
		pt.StrokePath(&path, 2, ink)
	})
	ui.Effect(func() {
		_, _ = stopFn(), canSendFn()
		_ = pressed.Get()
		_ = st.Track(state.DomainTheme)
		btn.Repaint()
	})

	held := ui.NewSignal("") // the delivery that the sheet offers
	open := ui.NewSignal(false)
	ui.Effect(func() {
		other, down := otherFn(), pressed.Get()
		switch {
		case workingFn() && draftedFn():
			btn.OnLongPress(func() {
				held.Set(other)
				open.Set(true)
			})
		case !down:
			// A slow press is a press, sent as the finger lifts. A finger that
			// is down as the agent finishes keeps its hold, or MyGo would drop
			// the press.
			btn.OnLongPress(nil)
		}
	})
	renderHoldSheet(open, held, submit, stop)
}

// deliveryTitle names a way to send a message while the agent works.
func deliveryTitle(delivery string) string {
	if delivery == "steer" {
		return "Steer the agent"
	}
	return "Queue the message"
}

// renderHoldSheet offers to send the draft by delivery, if there is one, for
// this message only, and to stop the agent.
func renderHoldSheet(open *ui.Signal[bool], delivery *ui.Signal[string], submit func(delivery string), stop func()) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	Sheet(open, SheetSpec{
		DetentsFunc: func() []float32 {
			height := 20 + 48 + RowHeight + sheetScrollBottom
			if delivery.Get() != "" {
				height += RowHeightTwoLine
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Title: "While the agent works",
	}, func() {
		sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			ui.DynamicOn(delivery.Get, func(d string) {
				icon, subtitle := "clock", "Send it after this turn"
				if d == "steer" {
					icon, subtitle = "bolt", "Send it into the current turn"
				}
				Group(func() {
					if d != "" {
						GroupRow("mobile-send-"+d, GroupRowSpec{
							Leading:  func() { IconTile(icon, nil) },
							Title:    deliveryTitle(d),
							Subtitle: subtitle,
						}).OnClick(func() {
							open.Set(false)
							submit(d)
						})
					}
					GroupRow("mobile-hold-stop", GroupRowSpec{Leading: func() { IconTile("stop.fill", nil) }, Title: "Stop run"}).OnClick(func() {
						open.Set(false)
						stop()
					})
				})
			})
		})
	})
}

func renderMobilePromptSuggestionPill(
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	threadID string,
	suggestedText string,
) {
	pill := ui.Row().Key("mobile-prompt-suggestion-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(ButtonHeight), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true))
	theme.PopoverSurface(pill, p).Style(mygostyle.Radius(24), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
		accept := ui.Row().Key("mobile-prompt-suggestion-accept-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MinHeight(ButtonHeight), mygostyle.Padding(8, 4, 8, 16), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center)).
			Role(ui.RoleButton).
			Label("Use suggested prompt: " + suggestedText).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.DraftText = suggestedText
				s.draftTextSig.Set(suggestedText)
				s.touch()
				if s.ComposerEl != (ui.Element{}) {
					s.ComposerEl.Focus()
				}
			})
		PressFill(accept, p).Children(func() {
			theme.Icon("sparkles", 16, p.AccentInk).Style(mygostyle.NoShrink(true))
			Label(Body, suggestedText, p.Text).Style(mygostyle.MaxLines(2), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
		})
		Button("mobile-prompt-suggestion-dismiss-"+threadID, ButtonSpec{
			Variant:     ButtonGhost,
			Compact:     true,
			Icon:        "xmark",
			AccessLabel: "Dismiss suggested prompt",
		}).Style(mygostyle.Margin(0, 4, 0, 0)).OnClick(func() {
			mygo.Haptics.Selection()
			st.DismissPromptSuggestion(threadID)
			st.Touch(state.DomainThreads, state.DomainData)
		})
	})
}

func sendMobileMessage(
	st *state.AppState,
	s *Shell,
	threadID, providerID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	hostID, projectID string,
	busyDelivery string,
) {
	text := strings.TrimSpace(s.draftTextSig.Peek())
	if text == "" {
		text = strings.TrimSpace(s.DraftText)
	}
	if text == "" && len(s.shownFiles()) == 0 || st == nil || st.Backend == nil || state.IsPendingLaunchID(threadID) {
		return
	}
	launchHostID := st.NormalizeLaunchHostID(hostID)
	if threadID == "" && launchHostID == "" && st.IsRemoteHost(hostID) {
		// The chosen sandbox or machine is gone or signed out. Its work must
		// not run on the hub instead.
		st.PushToast(state.ToastError, "Host unavailable", "Nothing was sent. Choose where to run this under Project & host.")
		return
	}
	if s.sendBlocked(st, providerID, hostID) {
		return
	}
	atts := s.draftAttachments()
	s.clearDraft()
	s.touch()

	if threadID == "" {
		// Create new thread immediately with a live PendingLaunch chat view.
		title := text
		if len(title) > 56 {
			title = title[:56] + "…"
		}
		if title == "" {
			title = "New thread"
		}
		// It has no title: another thread of that title would share its worktree.
		params := s.completeNewThread(st, protocol.ThreadCreateParams{
			HostID:         launchHostID,
			ProjectID:      projectID,
			ProviderID:     providerID,
			ModelID:        modelID,
			Effort:         effort,
			Speed:          speed,
			PermissionMode: perm,
			InitialPrompt:  text,
			AttachmentIDs:  attachmentIDs(atts),
		})
		s.openThread(st, st.StartLaunch(protocol.LaunchStartParams{Title: title, ProjectName: projectNameByID(st, projectID), Thread: &params}, atts...))
		return
	}
	th, ok := chatThread(st, threadID)
	s.postMessage(st, protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           text,
		AttachmentIDs:  attachmentIDs(atts),
		Delivery:       cmp.Or(busyDelivery, st.BusyDelivery(st.CanSteer(threadID, providerID, hostID))),
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         effort,
		Speed:          speed,
		PermissionMode: perm,
	}, atts, ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""))
}

// postMessage sends a message and goes to the end of the chat, as the desktop
// does, so that it also shows to a user who scrolled up.
func (s *Shell) postMessage(st *state.AppState, params protocol.MessageSendParams, atts []protocol.Attachment, isRunning bool) {
	st.PostMessage(params, atts, isRunning, true)
	s.ChatScroll.ScrollTo(0, math.MaxFloat32)
}

// canStop reports whether threadID has a run to stop.
func canStop(st *state.AppState, threadID string) bool {
	th, ok := chatThread(st, threadID)
	return ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") &&
		st.PendingLaunch(threadID) == nil && !st.StartingTurn(threadID)
}

func stopMobileThread(st *state.AppState, threadID string) {
	if st == nil || st.Backend == nil || threadID == "" {
		return
	}
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.StopThread(ctx, protocol.ThreadStopParams{ThreadID: threadID})
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Stop failed", err.Error())
			return
		}
		if th, ok := chatThread(st, threadID); ok {
			th.Status = protocol.ThreadStatusIdle
			th.ActiveRunID = ""
		}
		st.Touch(state.DomainThreads, state.DomainData)
	})
}

// --- Model & Effort Bottom Sheet ---

func renderModelSheet(st *state.AppState, s *Shell) {
	Sheet(s.modelSheetSig, SheetSpec{
		Detents: []float32{0.62, 0.9},
		Title:   "Model & effort",
		Label:   "Model and effort",
	}, func() {
		configOf := func() (curProv, curModel string, curEffort protocol.ReasoningEffort, curSpeed protocol.ModelSpeed, hostID string, th *protocol.Thread) {
			threadID := s.currentChatThreadID(st)
			if threadID != "" {
				if found, ok := chatThread(st, threadID); ok {
					th = found
				}
			}
			curProv, curModel, curEffort, curSpeed, _, hostID, _ = activeComposerConfig(st, s, th)
			return curProv, curModel, curEffort, curSpeed, hostID, th
		}

		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Gap(16)).Children(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
					SectionLabel(theme.SectionLabelSpec{Title: "Reasoning effort"})
					efforts := []protocol.ReasoningEffort{protocol.EffortLow, protocol.EffortMedium, protocol.EffortHigh, protocol.EffortMax}
					ui.DynamicOn(func() int {
						_ = st.Track(state.DomainThreads, state.DomainData)
						_ = s.track()
						_, _, curEffort, _, _, _ := configOf()
						selIdx := 1
						for i, ef := range efforts {
							if ef == curEffort {
								selIdx = i
							}
						}
						return selIdx
					}, func(selIdx int) {
						renderSegmentedControl("mobile-effort-seg", selIdx, []string{"Low", "Medium", "High", "Max"}, func(idx int) {
							chosen := efforts[idx]
							_, _, _, _, _, th := configOf()
							changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{Effort: &chosen})
						})
					})
				})

				// Fast and Superfast show only when the selected model supports them.
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					curProv, curModel, _, curSpeed, hostID, th := configOf()
					if curMod, ok := findMobileModelInfo(st, hostID, curProv, curModel); ok && modelHasAnySpeed(curMod) {
						ui.Column().Key("mobile-speed-section").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
							SectionLabel(theme.SectionLabelSpec{Title: "Speed"})
							ui.Row().Key("mobile-speed-toggles").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
								renderSpeedChoiceButton(theme.Current(), s, st, th, curSpeed, protocol.ModelSpeedStandard, "Standard")
								if slices.Contains(curMod.Speeds, protocol.ModelSpeedFast) {
									renderSpeedChoiceButton(theme.Current(), s, st, th, curSpeed, protocol.ModelSpeedFast, "Fast")
								}
								if slices.Contains(curMod.Speeds, protocol.ModelSpeedUltrafast) {
									renderSpeedChoiceButton(theme.Current(), s, st, th, curSpeed, protocol.ModelSpeedUltrafast, "Superfast")
								}
							})
						})
					}
				})

				SectionLabel(theme.SectionLabelSpec{Title: "Model"}).Style(mygostyle.Margin(0, 0, -4, 0))
			})

			edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-model-prov-tabs"), ScreenMargin, 8, func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					_, _, _, _, hostID, _ := configOf()
					curP := theme.Current()
					renderProviderFilterPill(curP, s, "", "All")
					for _, pr := range availableProviders(st, hostID) {
						renderProviderFilterPill(curP, s, pr.ID, theme.LabName(pr.ID))
					}
				})
			})

			ui.ScrollView().Key("mobile-models-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
				sheetInset().Style(mygostyle.Padding(8, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainThreads, state.DomainData)
						_ = s.track()
						curProv, curModel, _, _, hostID, _ := configOf()
						models := availableModels(st, hostID, s.ModelProviderFilter)
						Group(func() {
							for _, m := range models {
								mod := m
								GroupRow("mod-"+mod.ProviderID+"-"+mod.ID, GroupRowSpec{
									Leading:  func() { theme.ProviderTile(mod.ProviderID, leadingSlot) },
									Title:    nonEmpty(mod.Name, mod.ID),
									Subtitle: mobileModelRowSubtitle(st, hostID, mod),
									Checked:  mod.ID == curModel && (curProv == "" || mod.ProviderID == curProv),
								}).OnClick(func() {
									mygo.Haptics.Selection()
									_, _, _, nextSpeed, _, th := configOf()
									if nextSpeed != protocol.ModelSpeedStandard && !modelSupportsSpeed(mod, nextSpeed) {
										nextSpeed = protocol.ModelSpeedStandard
									}
									s.ModelSheetOpen = false
									s.modelSheetSig.Set(false)
									changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{
										ProviderID: &mod.ProviderID,
										ModelID:    &mod.ID,
										Speed:      &nextSpeed,
									})
								})
							}
						})
					})
				})
			})
		})
	})
}

// sheetScrollBottom is the space under the last item of a scrolling sheet,
// so it clears the sheet's bottom edge when scrolled to the end.
const sheetScrollBottom float32 = 32

// renderSpeedChoiceButton draws one speed choice. Fast and Superfast keep
// their electric hue as a tonal fill when selected; Standard is neutral.
func renderSpeedChoiceButton(
	p theme.Palette,
	s *Shell,
	st *state.AppState,
	th *protocol.Thread,
	curSpeed, speed protocol.ModelSpeed,
	label string,
) {
	active := curSpeed == speed
	electric := speed != protocol.ModelSpeedStandard
	fill, ink, iconInk := p.Hover, p.TextSecondary, p.TextMuted
	if active {
		fill, ink = p.Active, p.Text
		if electric {
			_, hue, _ := speedModeVisuals(speed)
			fill, ink = hue.Alpha(tonalAlpha), p.Tint(hue).Ink
		}
		iconInk = ink
	}
	tappable("speed-opt-"+label, CompactHeight, func(face ui.Element, pressed *ui.Signal[bool]) {
		MetaStrong.Apply(face).Style(
			mygostyle.Padding(0, 10),
			mygostyle.Gap(6),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color {
				if pressed.Get() && !active {
					return theme.Current().Active
				}
				return fill
			}),
			mygostyle.TextColor(ink),
		)
		face.Children(func() {
			if electric {
				ui.Icon(theme.ZapSVG(active)).Style(mygostyle.Width(14), mygostyle.Height(14), mygostyle.TextColor(iconInk), mygostyle.NoShrink(true))
			}
			ui.Text(label).Style(mygostyle.SingleLine(true))
		})
	}).
		Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).
		Label(label).
		Checked(active).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.SpeedChangedAt = ui.Current().Now()
			changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{Speed: &speed})
		})
}

func renderProviderFilterPill(_ theme.Palette, s *Shell, provID, label string) {
	spec := ChoiceChipSpec{Label: label, Selected: s.ModelProviderFilter == provID}
	if provID != "" {
		spec.Leading = func() { theme.ProviderTile(provID, 18) }
	}
	ChoiceChip("prov-filter-"+provID, spec).OnClick(func() {
		mygo.Haptics.Selection()
		s.ModelProviderFilter = provID
		s.touch()
	})
}

// --- Access Permission Bottom Sheet ---

func renderAccessSheet(st *state.AppState, s *Shell) {
	Sheet(s.accessSheetSig, SheetSpec{
		Detents: []float32{0.5},
		Title:   "Access mode",
	}, func() {
		options := []struct {
			mode protocol.PermissionMode
			name string
			desc string
		}{
			{protocol.PermissionSupervised, "Ask for approval", "Ask before editing files or running shell commands"},
			{protocol.PermissionAutoEdit, "Approve for me", "Edit files automatically; ask before shell commands"},
			{protocol.PermissionFullAccess, "Full access", "Run commands and edit files without asking"},
		}

		ui.ScrollView().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					_ = s.track()
					curP := theme.Current()
					shown := func() *protocol.Thread {
						if found, ok := chatThread(st, s.currentChatThreadID(st)); ok {
							return found
						}
						return nil
					}
					th := shown()
					_, _, _, _, curPerm, _, _ := activeComposerConfig(st, s, th)
					if th != nil && th.Kind == protocol.ThreadKindCaptain {
						curPerm = st.CaptainAccess(th)
					}

					Group(func() {
						for _, opt := range options {
							o := opt
							_, icon, fg, bg := accessModeVisuals(curP, o.mode)
							row := GroupRow("access-"+string(o.mode), GroupRowSpec{
								Leading: func() {
									ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Height(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(8), mygostyle.Background(bg), mygostyle.NoShrink(true)).Children(func() {
										ui.Icon(icon).Style(mygostyle.Width(16), mygostyle.Height(16), mygostyle.TextColor(fg))
									})
								},
								Title:    o.name,
								Subtitle: o.desc,
								Checked:  curPerm == o.mode,
							})
							row.OnClick(func() {
								mygo.Haptics.Selection()
								s.AccessSheetOpen = false
								s.accessSheetSig.Set(false)
								th := shown()
								if th != nil && th.Kind == protocol.ThreadKindCaptain {
									// Not in the draft, which the next new chat starts with.
									st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &o.mode}, func(func(*protocol.Thread)) {})
									return
								}
								changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{PermissionMode: &o.mode})
							})
						}
					})
				})
			})
		})
	})
}

// renderCaptainAccessButton shows the access of the Captain whose chat is open,
// and opens the sheet to change it.
func renderCaptainAccessButton(st *state.AppState, s *Shell) {
	ui.DynamicOn(func() protocol.PermissionMode {
		_ = s.track()
		_ = st.Track(state.DomainThreads, state.DomainData)
		id := s.currentChatThreadID(st)
		if th, ok := chatThread(st, id); ok && th.Kind == protocol.ThreadKindCaptain && !state.IsPendingLaunchID(id) {
			return st.CaptainAccess(th)
		}
		return ""
	}, func(mode protocol.PermissionMode) {
		if mode == "" {
			return
		}
		label, icon, _, _ := accessModeVisuals(ui.Untrack(theme.Current), mode)
		if mode == protocol.PermissionPlan {
			label = "Plan"
		}
		navIconButton("mobile-captain-access", "Captain access: "+label, func() {
			ui.Icon(icon).Style(mygostyle.Width(IconNav), mygostyle.Height(IconNav), mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }))
		}).OnClick(func() {
			mygo.Haptics.Selection()
			s.AccessSheetOpen = true
			s.accessSheetSig.Set(true)
			s.touch()
		})
	})
}

// --- Project & Host Bottom Sheet ---

var mobileArrowUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M8 13V3"/><path d="M3.5 7.5 8 3l4.5 4.5"/></svg>`))

func (s *Shell) resetProjectSheetCache() {
	if s == nil {
		return
	}
	s.ProjectGHRequestSeq++
	s.ProjectGHHostID = ""
	s.ProjectGHLoaded = false
	s.ProjectGHLoading = false
	s.ProjectGHAvailable = false
	s.ProjectGHAuthenticated = false
	s.ProjectGHAccount = ""
	s.ProjectGHError = ""
	s.ProjectGHRepos = nil

	s.ProjectBrowseRequestSeq++
	s.ProjectBrowseHostID = ""
	s.ProjectBrowseLoaded = false
	s.ProjectBrowseLoading = false
	s.ProjectBrowsePath = ""
	s.ProjectBrowseParentPath = ""
	s.ProjectBrowseHomePath = ""
	s.ProjectBrowseQuickRoots = nil
	s.ProjectBrowseEntries = nil
	s.ProjectBrowseError = ""
	s.ProjectBrowseShowAll = false

	s.ProjectCheckoutsRequestSeq++
	s.ProjectCheckoutsHostID = ""
	s.ProjectCheckoutsLoaded = false
	s.ProjectCheckoutsLoading = false
	s.ProjectCheckouts = nil
	s.ProjectCheckoutsError = ""
	s.ProjectCheckoutsShowAll = false

	s.ProjectInspectRequestSeq++
	s.ProjectInspectHostID = ""
	s.ProjectInspectPath = ""
	s.ProjectInspectLoading = false
	s.ProjectInspectResult = nil
}

func renderProjectHostSheet(st *state.AppState, s *Shell) {
	Sheet(s.projectSheetSig, SheetSpec{
		Detents: []float32{0.92},
		Title:   "Project & host",
		Label:   "Project and host",
	}, func() {
		// Stop, also for who can't hold Send, as with a screen reader.
		ui.Show(func() bool {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			return canStop(st, s.currentChatThreadID(st))
		}, func() {
			sheetInset().Style(mygostyle.Margin(0, 0, 12, 0)).Children(func() {
				Group(func() {
					GroupRow("mobile-sheet-stop", GroupRowSpec{Leading: func() { IconTile("stop.fill", nil) }, Title: "Stop run"}).OnClick(func() {
						mygo.Haptics.Medium()
						s.ProjectSheetOpen = false
						s.projectSheetSig.Set(false)
						stopMobileThread(st, s.currentChatThreadID(st))
					})
				})
			})
		})
		ui.Show(func() bool {
			_ = st.Track(state.DomainThreads)
			_ = s.track()
			return fixedPlacement(st, s.currentChatThreadID(st))
		}, func() { renderFixedPlacement(st, s) }, func() { renderProjectHostPicker(st, s) })
	})
}

// fixedPlacement reports whether the hub keeps a thread on the host and in the
// project it was made with, as it does managed subagents.
func fixedPlacement(st *state.AppState, threadID string) bool {
	th, ok := chatThread(st, threadID)
	return ok && th.Subagent != nil
}

// renderFixedPlacement shows where a managed subagent runs and that it stays.
func renderFixedPlacement(st *state.AppState, s *Shell) {
	type placement struct {
		place         state.HostPlace
		host, project string
	}
	ui.DynamicOn(func() placement {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		th, ok := chatThread(st, s.currentChatThreadID(st))
		if !ok {
			return placement{}
		}
		return placement{st.HostPlace(th.HostID), st.HostDisplayName(th.HostID), firstNonEmptyStr(projectNameByID(st, th.ProjectID), th.ProjectID, "Scratch workspace")}
	}, func(at placement) {
		hostNote := "Host"
		if at.place.Kind == state.HostPlaceDeleted {
			hostNote += " · " + at.place.Title
		}
		sheetInset().Style(mygostyle.Gap(12)).Children(func() {
			Group(func() {
				GroupRow("fixed-host", GroupRowSpec{Static: true, Leading: func() { IconTile(at.place.Icon, nil) }, Title: at.host, Subtitle: hostNote})
				GroupRow("fixed-project", GroupRowSpec{Static: true, Leading: func() { IconTile("folder", nil) }, Title: at.project, Subtitle: "Project"})
			})
			Label(Meta, "A subagent keeps the host and project it was started with, so they can't be changed here.", mygostyle.Color{}).Style(mygostyle.Padding(0, 4))
		})
	})
}

func renderProjectHostPicker(st *state.AppState, s *Shell) {
	ui.Watch(func() string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		if s.currentChatThreadID(st) == "" && s.DraftHostID != "" {
			return st.NormalizeLaunchHostID(s.DraftHostID)
		}
		return ""
	}, func(norm, _ string) {
		if norm != "" && norm != s.DraftHostID {
			s.DraftHostID = norm
			s.touch()
		}
	})

	configOf := func() (curHostID, curProjID string, th *protocol.Thread) {
		threadID := s.currentChatThreadID(st)
		if threadID != "" {
			if found, ok := chatThread(st, threadID); ok {
				th = found
			}
		}
		_, _, _, _, _, curHostID, curProjID = activeComposerConfig(st, s, th)
		if th == nil && s.DraftHostID != "" {
			curHostID = st.NormalizeLaunchHostID(s.DraftHostID)
		}
		return curHostID, curProjID, th
	}

	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
		sheetInset().Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: "Target host"})
		})
		edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-host-pills"), ScreenMargin, 8, func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				curP := theme.Current()
				curHostID, _, th := configOf()
				renderHostChoicePill(st, curP, s, "", st.ActiveHubLabel(), curHostID == "" || curHostID == "local")
				if th == nil {
					for _, sp := range st.ConfiguredSandboxProviders() {
						cloudID := state.CloudProviderHostID(sp.ID)
						renderHostChoicePill(st, curP, s, cloudID, st.HostDisplayName(cloudID), curHostID == cloudID)
					}
				}
				for _, h := range st.Hosts {
					if h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox {
						continue
					}
					renderHostChoicePill(st, curP, s, h.ID, nonEmpty(h.Name, h.ID), curHostID == h.ID)
				}
			})
		})

		sheetInset().Style(mygostyle.Margin(12, 0, 4, 0)).Children(func() {
			ui.DynamicOn(func() int {
				_ = s.track()
				mode := s.ProjectSheetMode
				if mode < 0 || mode > 3 {
					mode = 0
				}
				return mode
			}, func(mode int) {
				renderSegmentedControl("mobile-proj-mode", mode, []string{"Projects", "GitHub", "Browse", "Clone URL"}, func(idx int) {
					s.ProjectSheetMode = idx
					s.ProjectActionStatus = ""
					s.ProjectActionIsErr = false
					s.touch()
				})
			})
		})

		type projectTabKey struct {
			mode      int
			curHostID string
			threadID  string
		}
		ui.DynamicOn(func() projectTabKey {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			curHostID, _, _ := configOf()
			mode := s.ProjectSheetMode
			if mode < 0 || mode > 3 {
				mode = 0
			}
			return projectTabKey{mode: mode, curHostID: curHostID, threadID: s.currentChatThreadID(st)}
		}, func(k projectTabKey) {
			var th *protocol.Thread
			if k.threadID != "" {
				if found, ok := chatThread(st, k.threadID); ok {
					th = found
				}
			}
			switch k.mode {
			case 0:
				renderProjectListTab(st, s, th, k.curHostID)
			case 1:
				renderProjectGitHubTab(st, s, th, k.curHostID)
			case 2:
				renderProjectBrowseTab(st, s, th, k.curHostID)
			case 3:
				renderProjectCloneURLTab(st, s, th, k.curHostID)
			}
		})
	})
}

func renderProjectListTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	ui.ScrollView().Key("mobile-proj-list").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				_ = s.track()
				_, _, _, _, _, _, curProjID := activeComposerConfig(st, s, th)
				projects := st.ProjectsForHost(curHostID)
				Group(func() {
					GroupRow("proj-scratch", GroupRowSpec{
						Leading:  func() { IconTile("sparkles", nil) },
						Title:    "Scratch workspace",
						Subtitle: "Run without attaching a project directory",
						Checked:  curProjID == "",
					}).OnClick(func() {
						mygo.Haptics.Selection()
						s.DraftProjectID = ""
						s.ProjectSheetOpen = false
						s.projectSheetSig.Set(false)
						s.touch()
						st.Touch(state.DomainThreads, state.DomainData)
					})
					for _, proj := range projects {
						pr := proj
						GroupRow("proj-"+pr.ID, GroupRowSpec{
							Leading:  func() { IconTile("folder", nil) },
							Title:    firstNonEmptyStr(pr.Name, pr.RootPath, pr.RepoIdentity),
							Subtitle: firstNonEmptyStr(pr.RootPath, state.ProjectCloneURL(pr), pr.RepoIdentity),
							Checked:  pr.ID == curProjID,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							selectProjectFromSheet(st, s, th, pr)
						})
					}
				})
			})
		})
	})
}

func renderProjectGitHubTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)
	ghHostID := projectRPCHostID(st, curHostID)

	ui.Watch(func() bool {
		_ = s.track()
		return s.projectSheetSig.Get() && (!s.ProjectGHLoaded || s.ProjectGHHostID != ghHostID) && !s.ProjectGHLoading
	}, func(shouldFetch, _ bool) {
		if shouldFetch {
			searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek()))
		}
	})
	search := func() {
		mygo.Haptics.Selection()
		searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek()))
	}

	ui.Column().Key("mobile-gh-tab").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, 0, ScreenMargin), mygostyle.Gap(12)).Children(func() {
			Field("mobile-gh-search-in", s.projectGHQuerySig, FieldSpec{
				Leading: func() {
					theme.Icon("magnifyingglass", IconRow, mygostyle.Color{}).Style(mygostyle.NoShrink(true))
				},
				Trailing: func() {
					ui.Dynamic(func() {
						_ = s.track()
						Button("mobile-gh-search-btn", ButtonSpec{
							Variant:  ButtonTonal,
							Compact:  true,
							Label:    "Search",
							Loading:  s.ProjectGHLoading,
							Disabled: s.ProjectGHLoading,
						}).OnClick(search)
					})
				},
			}).
				Placeholder("Search GitHub or owner/repo…").
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				OnSubmit(func() { searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.projectGHQuerySig.Peek())) }).
				Label("Search GitHub repositories")

			ui.Dynamic(func() {
				_ = s.track()
				if s.ProjectGHLoaded && s.ProjectGHAuthenticated && s.ProjectGHAccount != "" {
					Label(Meta, "Signed in as @"+s.ProjectGHAccount, theme.Current().TextMuted).Style(mygostyle.Padding(0, 4))
				}
			})

			if !isCloud {
				Field("mobile-gh-basedir-in", s.ghCloneBaseDirSig, FieldSpec{}).
					Placeholder(func() string {
						_ = st.Track(state.DomainData)
						return cloneBaseDirPlaceholder(st)
					}).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					Label("Clone folder (optional)")
			}

			ui.Dynamic(func() {
				_ = s.track()
				renderProjectActionStatus(s, theme.Current())
			})
		})

		ui.ScrollView().Key("mobile-gh-list").TrackScroll(s.ProjectGHScroll).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill), mygostyle.Margin(12, 0, 0, 0)).Children(func() {
			sheetInset().Style(mygostyle.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					_ = s.track()
					curP := theme.Current()
					if s.ProjectGHLoading {
						ui.Row().Style(mygostyle.Gap(8), mygostyle.Padding(0, 4), mygostyle.Align(mygostyle.Center)).Children(func() {
							theme.Spinner(14, curP.TextMuted)
							Label(Meta, "Searching GitHub repositories…", curP.TextMuted)
						})
						return
					}
					if s.ProjectGHLoaded && (!s.ProjectGHAvailable || !s.ProjectGHAuthenticated) {
						hint := nonEmpty(s.ProjectGHError, "GitHub CLI (gh) is not signed in on this host. Run gh auth login or paste a Git URL.")
						renderSheetCard("mobile-gh-unauth-card", "GitHub CLI not connected", hint, func() {
							Button("mobile-gh-jump-clone", ButtonSpec{Variant: ButtonTonal, Label: "Use Clone URL"}).
								Style(mygostyle.Width(mygostyle.Fill)).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.ProjectSheetMode = 3
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
									s.touch()
								})
						})
						return
					}
					if s.ProjectGHError != "" {
						Group(func() {
							ui.Column().Key("mobile-gh-err-card").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(16), mygostyle.Gap(12)).Children(func() {
								Notice(theme.ToneDanger, s.ProjectGHError)
								Button("mobile-gh-retry-btn", ButtonSpec{Label: "Retry", AccessLabel: "Retry search"}).
									Style(mygostyle.Width(mygostyle.Fill)).
									OnClick(search)
							})
						})
						return
					}
					if len(s.ProjectGHRepos) == 0 {
						Label(Meta, "No matching GitHub repositories.", curP.TextMuted).Style(mygostyle.Padding(0, 4))
						return
					}
					Group(func() {
						for _, r := range s.ProjectGHRepos {
							repo := r
							name := nonEmpty(repo.FullName, repo.Name)
							dupProj, isAdded := findDuplicateProjectForGitHubRepo(st, curHostID, repo)
							actionText := "Clone"
							if isAdded {
								actionText = "Added"
							} else if isCloud {
								actionText = "Add"
							}
							var meta []string
							if repo.Language != "" {
								meta = append(meta, repo.Language)
							}
							if repo.Stars > 0 {
								meta = append(meta, "★ "+formatStarCount(repo.Stars))
							}
							renderSheetActionRow("gh-repo-"+name, actionText+" "+name, s.ProjectActionBusy, func() {
								mygo.Haptics.Selection()
								if isAdded {
									selectProjectFromSheet(st, s, th, dupProj)
									return
								}
								if isCloud {
									addCloudGitHubRepo(st, s, th, repo)
									return
								}
								cloneGitHubRepo(st, s, th, curHostID, repo)
							}, func() {
								ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
									Label(RowTitle, name, curP.Text).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
									if repo.Private {
										Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: "Private"})
									}
								})
								if desc := strings.TrimSpace(repo.Description); desc != "" {
									Label(Meta, desc, curP.TextMuted).Style(mygostyle.MaxLines(2))
								}
								if len(meta) > 0 {
									theme.Tabular(Label(Meta, strings.Join(meta, " · "), curP.TextFaint)).Style(mygostyle.SingleLine(true))
								}
							}, func() {
								if isAdded {
									Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Icon: "checkmark", Label: actionText})
								} else {
									renderRowActionFace(curP, actionText)
								}
							})
						}
					})
				})
			})
		})
	})
}

// renderSheetCard draws a message card in a sheet: a title, one line of
// body and an action under it.
func renderSheetCard(key, title, body string, action func()) {
	p := theme.Current()
	Group(func() {
		ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(16), mygostyle.Gap(6)).Children(func() {
			Label(RowTitle, title, p.Text)
			Label(Meta, body, p.TextSecondary)
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8), mygostyle.Margin(10, 0, 0, 0)).Children(action)
		})
	})
}

// renderSheetActionRow draws a tappable row in a Group whose trailing edge
// names what a tap does. The whole row is the button, so the trailing face
// is drawn, not tappable on its own.
func renderSheetActionRow(key, label string, disabled bool, onClick, body, trailing func()) {
	p := theme.Current()
	RowSeparator(ScreenMargin)
	row := ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeightTwoLine), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
		Role(ui.RoleButton).
		Label(label).
		Disabled(disabled).
		OnClick(onClick)
	PressFill(row, p).Children(func() {
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(body)
		ui.Row().Style(mygostyle.NoShrink(true)).Children(trailing)
	})
}

// renderRowActionFace draws the face of a compact tonal button for a row
// that is itself the button.
func renderRowActionFace(_ theme.Palette, label string) {
	MetaStrong.Apply(ui.Row()).
		Style(
			mygostyle.Height(CompactHeight),
			mygostyle.Padding(0, 12),
			mygostyle.Align(mygostyle.Center),
			mygostyle.Justify(mygostyle.Center),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent.Alpha(tonalAlpha) }),
			mygostyle.TextColor(func() mygostyle.Color { return theme.Current().AccentInk }),
			mygostyle.NoShrink(true),
		).
		Children(func() { ui.Text(label).Style(mygostyle.SingleLine(true)) })
}

// renderShowAllRow draws the last row of a capped Group, which shows or
// hides the rest.
func renderShowAllRow(key, label string, onClick func()) {
	p := theme.Current()
	RowSeparator(ScreenMargin)
	row := ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(0, ScreenMargin), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
		Role(ui.RoleButton).
		Label(label).
		OnClick(func() {
			mygo.Haptics.Selection()
			onClick()
		})
	PressFill(row, p).Children(func() {
		Label(MetaStrong, label, p.TextSecondary).Style(mygostyle.SingleLine(true))
	})
}

func renderProjectBrowseTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	if pid, ok := state.ParseCloudProviderHostID(curHostID); ok {
		hintTitle := "Cloud sandboxes clone repositories on launch"
		hintBody := "Select a repository from GitHub or paste a Git URL to attach it to Cloud."
		if state.SandboxProviderIsLocal(pid) {
			hintTitle = "Docker sandboxes clone repositories on launch"
			hintBody = "Select a repository from GitHub or paste a Git URL to attach it to Docker."
		}
		sheetInset().Style(mygostyle.Padding(8, ScreenMargin, 0, ScreenMargin)).Children(func() {
			renderSheetCard("mobile-browse-cloud-hint", hintTitle, hintBody, func() {
				Button("mobile-cloud-to-gh", ButtonSpec{Variant: ButtonTonal, Label: "GitHub", AccessLabel: "Open GitHub"}).
					Style(mygostyle.Grow(1), mygostyle.Basis(0)).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.ProjectSheetMode = 1
						s.touch()
					})
				Button("mobile-cloud-to-clone", ButtonSpec{Label: "Clone URL", AccessLabel: "Open Clone URL"}).
					Style(mygostyle.Grow(1), mygostyle.Basis(0)).
					OnClick(func() {
						mygo.Haptics.Selection()
						s.ProjectSheetMode = 3
						s.touch()
					})
			})
		})
		return
	}

	rpcHostID := projectRPCHostID(st, curHostID)
	ui.Watch(func() bool {
		_ = s.track()
		return s.projectSheetSig.Get() && (!s.ProjectCheckoutsLoaded || s.ProjectCheckoutsHostID != rpcHostID) && !s.ProjectCheckoutsLoading
	}, func(shouldLoad, _ bool) {
		if shouldLoad {
			loadDiscoveredCheckouts(st, s, rpcHostID)
		}
	})
	ui.Watch(func() bool {
		_ = s.track()
		return s.projectSheetSig.Get() && (!s.ProjectBrowseLoaded || s.ProjectBrowseHostID != rpcHostID) && !s.ProjectBrowseLoading
	}, func(shouldBrowse, _ bool) {
		if shouldBrowse {
			browseProjectDirs(st, s, rpcHostID, "")
		}
	})

	const (
		mobileBrowseDefaultLimit     = 6
		mobileDiscoveredDefaultLimit = 5
	)

	ui.ScrollView().Key("mobile-browse-scroll").TrackScroll(s.ProjectBrowseScroll).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(GroupGap), mygostyle.Padding(12, 0, sheetScrollBottom, 0)).Children(func() {
			// 1. Folder browser, capped to six entries with Show all / Show less.
			ui.Dynamic(func() {
				_ = s.track()
				curP := theme.Current()
				if !(s.ProjectBrowseLoading || s.ProjectBrowsePath != "" || len(s.ProjectBrowseQuickRoots) > 0 || s.ProjectBrowseError != "") {
					return
				}
				ui.Column().Key("mobile-browse-sec").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
					sheetInset().Children(func() {
						SectionLabel(theme.SectionLabelSpec{Title: "Browse folders"})
					})

					if len(s.ProjectBrowseQuickRoots) > 0 {
						edgeScroll(ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Key("mobile-browse-roots"), ScreenMargin, 8, func() {
							for _, root := range s.ProjectBrowseQuickRoots {
								r := root
								ChoiceChip("browse-root-"+r, ChoiceChipSpec{
									Label:    formatQuickRootLabel(r, s.ProjectBrowseHomePath),
									Selected: cleanProjectPath(r) == cleanProjectPath(s.ProjectBrowsePath),
								}).OnClick(func() {
									mygo.Haptics.Selection()
									browseProjectDirs(st, s, rpcHostID, r)
								})
							}
						})
					}

					sheetInset().Style(mygostyle.Margin(8, 0, 0, 0), mygostyle.Gap(12)).Children(func() {
						if s.ProjectBrowsePath != "" {
							ui.Row().Key("mobile-browse-nav").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center)).Children(func() {
								Button("mobile-browse-up", ButtonSpec{
									Compact:  true,
									SVG:      mobileArrowUpSVG,
									Label:    "Up",
									Disabled: s.ProjectBrowseParentPath == "" || s.ProjectBrowseLoading,
								}).OnClick(func() {
									mygo.Haptics.Selection()
									browseProjectDirs(st, s, rpcHostID, s.ProjectBrowseParentPath)
								})
								Label(Mono, s.ProjectBrowsePath, curP.TextMuted).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MaxLines(2))
							})
						}

						switch {
						case s.ProjectBrowseLoading:
							Label(Meta, "Loading folders…", curP.TextMuted).Style(mygostyle.Padding(0, 4))
						case s.ProjectBrowseError != "":
							Notice(theme.ToneDanger, s.ProjectBrowseError)
						case len(s.ProjectBrowseEntries) > 0:
							visibleEntries := s.ProjectBrowseEntries
							hasMoreEntries := len(visibleEntries) > mobileBrowseDefaultLimit
							if hasMoreEntries && !s.ProjectBrowseShowAll {
								visibleEntries = visibleEntries[:mobileBrowseDefaultLimit]
							}
							ui.Column().Key("mobile-browse-entries").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
								Group(func() {
									for _, de := range visibleEntries {
										entry := de
										GroupRow("browse-dir-"+entry.Path, GroupRowSpec{
											Leading: func() { IconTile("folder", nil) },
											Title:   entry.Name,
											Trailing: func() {
												if entry.IsGitRepo {
													Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "arrow.triangle.branch", Label: "Git"})
												}
											},
											Chevron:     true,
											AccessLabel: "Folder " + entry.Name,
										}).OnClick(func() {
											mygo.Haptics.Selection()
											browseProjectDirs(st, s, rpcHostID, entry.Path)
										})
									}
									if hasMoreEntries {
										toggleLbl := fmt.Sprintf("Show all (%d)", len(s.ProjectBrowseEntries))
										if s.ProjectBrowseShowAll {
											toggleLbl = "Show less"
										}
										renderShowAllRow("mobile-browse-toggle-all", toggleLbl, func() {
											s.ProjectBrowseShowAll = !s.ProjectBrowseShowAll
											s.touch()
										})
									}
								})
							})
						}

						if s.ProjectBrowsePath != "" {
							Button("mobile-browse-use", ButtonSpec{Variant: ButtonPrimary, Label: "Use this folder"}).
								Style(mygostyle.Width(mygostyle.Fill)).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.RemotePathInput = s.ProjectBrowsePath
									s.remotePathSig.Set(s.ProjectBrowsePath)
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
									s.touch()
									inspectProjectDir(st, s, rpcHostID, s.ProjectBrowsePath)
								})
						}
					})
				})
			})

			// 2. Manual path, inspection preview, git init toggle and attach.
			sheetInset().Key("mobile-browse-path-sec").Children(func() {
				SectionLabel(theme.SectionLabelSpec{Title: "Path & options"})
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(12)).Children(func() {
					Field("mobile-remote-path-in", s.remotePathSig, FieldSpec{Mono: true}).
						Placeholder("/srv/repos/my-app").
						Capitalize(ui.CapitalizeNone).
						Autocorrect(false).
						Label("Remote path")

					ui.Dynamic(func() {
						_ = s.track()
						curPath := s.remotePathSig.Get()
						inspected := s.ProjectInspectResult != nil &&
							cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(curPath)
						if inspected && cleanProjectPath(s.ProjectInspectResult.Path) != "" {
							insp := s.ProjectInspectResult
							ui.Row().Key("mobile-inspect-badges").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(6), mygostyle.Padding(0, 4)).Children(func() {
								if insp.IsGitRepo {
									lbl := "Git repo"
									if insp.Branch != "" {
										lbl += " · " + insp.Branch
									}
									Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneSuccess, Icon: "arrow.triangle.branch", Label: lbl})
								} else if insp.Exists && insp.IsDir {
									Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: "Not a Git repo"})
								}
								for _, tech := range insp.DetectedStack {
									Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: tech})
								}
							})
						}
					})

					Field("mobile-remote-name-in", s.remoteProjNameSig, FieldSpec{}).
						Placeholder(func() string {
							_ = s.track()
							curPath := s.remotePathSig.Get()
							inspected := s.ProjectInspectResult != nil &&
								cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(curPath)
							if inspected && s.ProjectInspectResult.SuggestedName != "" {
								return "Project name (default: " + s.ProjectInspectResult.SuggestedName + ")"
							}
							return "Project name (optional)"
						}).
						Label("Project name")

					Group(func() {
						GroupRow("mobile-init-git-row", GroupRowSpec{
							Title:    "Initialize Git repository",
							Subtitle: "Run git init if this folder is not a repo yet",
							Static:   true,
							Trailing: func() {
								umobile.Switch(s.projectInitGitSig, "Toggle Initialize Git repository").Key("mobile-init-git-sw")
							},
						})
					})
					ui.Watch(s.projectInitGitSig.Get, func(on, _ bool) {
						if on != s.ProjectInitGit {
							s.ProjectInitGit = on
							mygo.Haptics.Selection()
							s.touch()
						}
					})

					ui.Dynamic(func() {
						_ = st.Track(state.DomainData)
						_ = s.track()
						curP := theme.Current()
						dupProj, hasDup := findDuplicateProjectByPath(st, curHostID, s.remotePathSig.Get())
						if hasDup {
							Notice(theme.ToneWarning, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath))
						}

						renderProjectActionStatus(s, curP)

						btnLbl := "Attach project"
						if s.ProjectActionBusy {
							btnLbl = "Attaching…"
						} else if hasDup {
							btnLbl = "Select existing project"
						}
						Button("mobile-attach-path-btn", ButtonSpec{
							Variant:  ButtonTonal,
							Label:    btnLbl,
							Loading:  s.ProjectActionBusy,
							Disabled: s.ProjectActionBusy,
						}).
							Style(mygostyle.Width(mygostyle.Fill)).
							OnClick(func() {
								mygo.Haptics.Selection()
								attachRemotePath(st, s, th, curHostID)
							})
					})
				})
			})

			// 3. Unlinked Git repositories found on the host, capped to five
			// with Show all / Show less.
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				_ = s.track()
				curP := theme.Current()
				unlinked := unlinkedCheckouts(st, curHostID, s.ProjectCheckouts)
				if !(s.ProjectCheckoutsLoading || len(unlinked) > 0) {
					return
				}
				visibleUnlinked := unlinked
				hasMoreCheckouts := len(visibleUnlinked) > mobileDiscoveredDefaultLimit
				if hasMoreCheckouts && !s.ProjectCheckoutsShowAll {
					visibleUnlinked = visibleUnlinked[:mobileDiscoveredDefaultLimit]
				}
				sheetInset().Key("mobile-browse-disc-sec").Children(func() {
					count := ""
					if len(unlinked) > 0 {
						count = fmt.Sprint(len(unlinked))
					}
					SectionLabel(theme.SectionLabelSpec{Title: "Discovered repositories", Count: count})
					if s.ProjectCheckoutsLoading {
						Label(Meta, "Scanning host for Git repos…", curP.TextMuted).Style(mygostyle.Padding(0, 4, 8, 4))
					}
					if len(visibleUnlinked) == 0 {
						return
					}
					Group(func() {
						for _, co := range visibleUnlinked {
							checkout := co
							displayName := firstNonEmptyStr(checkout.RepoFullName, path.Base(strings.TrimRight(checkout.Path, "/")), checkout.Path)
							renderSheetActionRow("disc-co-"+checkout.Path, "Attach "+displayName, s.ProjectActionBusy, func() {
								mygo.Haptics.Selection()
								attachDiscoveredCheckout(st, s, th, curHostID, checkout)
							}, func() {
								ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
									Label(RowTitle, displayName, curP.Text).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
									if checkout.Branch != "" {
										Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: checkout.Branch})
									}
								})
								Label(Meta, checkout.Path, curP.TextMuted).Style(mygostyle.SingleLine(true))
							}, func() {
								renderRowActionFace(curP, "Attach")
							})
						}
						if hasMoreCheckouts {
							toggleLbl := fmt.Sprintf("Show all (%d)", len(unlinked))
							if s.ProjectCheckoutsShowAll {
								toggleLbl = "Show less"
							}
							renderShowAllRow("mobile-discovered-toggle-all", toggleLbl, func() {
								s.ProjectCheckoutsShowAll = !s.ProjectCheckoutsShowAll
								s.touch()
							})
						}
					})
				})
			})
		})
	})
}

func renderProjectCloneURLTab(st *state.AppState, s *Shell, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)

	ui.ScrollView().Key("mobile-clone-scroll").Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
		sheetInset().Key("mobile-clone-sec").Style(mygostyle.Padding(12, ScreenMargin, sheetScrollBottom, ScreenMargin), mygostyle.Gap(16)).Children(func() {
			Field("mobile-clone-url-in", s.cloneURLSig, FieldSpec{Label: "Git repository URL"}).
				Placeholder("owner/repo or https://github.com/org/repo.git").
				Keyboard(ui.KeyboardURL).
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false)

			if !isCloud {
				Field("mobile-clone-basedir-in", s.cloneBaseDirSig, FieldSpec{Label: "Clone destination folder"}).
					Placeholder(func() string {
						_ = st.Track(state.DomainData)
						return cloneBaseDirPlaceholder(st)
					}).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false)
			}

			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				_ = s.track()
				curURL := s.cloneURLSig.Get()
				dupProj, hasDup := findDuplicateProjectByRemoteURL(st, curHostID, curURL)
				if hasDup {
					Notice(theme.ToneWarning, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath))
				}

				renderProjectActionStatus(s, theme.Current())

				btnLbl := "Clone on host"
				if s.ProjectActionBusy {
					if isCloud {
						btnLbl = "Adding…"
					} else {
						btnLbl = "Cloning…"
					}
				} else if hasDup {
					btnLbl = "Select existing project"
				} else if pid, ok := state.ParseCloudProviderHostID(curHostID); ok {
					if state.SandboxProviderIsLocal(pid) {
						btnLbl = "Add to Docker"
					} else {
						btnLbl = "Add to Cloud"
					}
				}
				Button("mobile-clone-url-btn", ButtonSpec{
					Variant:  ButtonPrimary,
					Label:    btnLbl,
					Loading:  s.ProjectActionBusy,
					Disabled: s.ProjectActionBusy,
				}).
					Style(mygostyle.Width(mygostyle.Fill)).
					OnClick(func() {
						mygo.Haptics.Selection()
						if isCloud {
							addCloudRepoURL(st, s, th, curHostID, s.cloneURLSig.Peek())
							return
						}
						cloneRemoteRepo(st, s, th, curHostID)
					})
			})
		})
	})
}

func renderProjectActionStatus(s *Shell, _ theme.Palette) {
	if s.ProjectActionStatus == "" {
		return
	}
	tone := theme.ToneSuccess
	if s.ProjectActionIsErr {
		tone = theme.ToneDanger
	}
	Notice(tone, s.ProjectActionStatus)
}

func renderHostChoicePill(st *state.AppState, _ theme.Palette, s *Shell, hostID, label string, active bool) {
	ChoiceChip("host-choice-"+hostID, ChoiceChipSpec{
		Label:       label,
		Selected:    active,
		AccessLabel: "Host " + label,
	}).OnClick(func() {
		mygo.Haptics.Selection()
		s.DraftHostID = hostID
		s.ProjectActionStatus = ""
		s.ProjectActionIsErr = false
		if s.DraftProviderID != "" || s.DraftModelID != "" {
			s.DraftProviderID, s.DraftModelID = listedMobileModel(st, hostID, s.DraftProviderID, s.DraftModelID)
		}
		s.touch()
	})
}

func projectRPCHostID(st *state.AppState, hostID string) string {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return ""
	}
	if st != nil && (st.IsCloudProviderHost(trimmed) || !st.IsRemoteHost(trimmed)) {
		return ""
	}
	return trimmed
}

func cloneBaseDirPlaceholder(st *state.AppState) string {
	if st != nil && strings.TrimSpace(st.Preferences.CloneFolder) != "" {
		return "Clone folder (default: " + strings.TrimSpace(st.Preferences.CloneFolder) + ")"
	}
	return "Clone folder (optional)"
}

func formatStarCount(stars int) string {
	if stars >= 1000 {
		return fmt.Sprintf("%.1fk", float64(stars)/1000.0)
	}
	return fmt.Sprintf("%d", stars)
}

func formatQuickRootLabel(root, homePath string) string {
	cleanRoot := cleanProjectPath(root)
	cleanHome := cleanProjectPath(homePath)
	if cleanHome != "" && cleanRoot == cleanHome {
		return "~"
	}
	if cleanHome != "" && strings.HasPrefix(cleanRoot, cleanHome+"/") {
		return "~/" + strings.TrimPrefix(cleanRoot, cleanHome+"/")
	}
	if base := path.Base(cleanRoot); base != "" && base != "." && base != "/" {
		return base
	}
	return cleanRoot
}

func cleanProjectPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func normalizeRepoKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "root:") || strings.HasPrefix(lower, "gitdir:") || strings.HasPrefix(lower, "/") || strings.HasPrefix(lower, ".") {
		return ""
	}
	if strings.HasPrefix(lower, "remote:") {
		lower = strings.TrimSpace(lower[len("remote:"):])
	}
	lower = strings.TrimRight(lower, "/")
	lower = strings.TrimSuffix(lower, ".git")
	switch {
	case strings.HasPrefix(lower, "https://"):
		lower = strings.TrimPrefix(lower, "https://")
	case strings.HasPrefix(lower, "http://"):
		lower = strings.TrimPrefix(lower, "http://")
	case strings.HasPrefix(lower, "ssh://"):
		lower = strings.TrimPrefix(lower, "ssh://")
		if at := strings.Index(lower, "@"); at >= 0 {
			lower = lower[at+1:]
		}
	case strings.HasPrefix(lower, "git@"):
		lower = strings.TrimPrefix(lower, "git@")
		lower = strings.Replace(lower, ":", "/", 1)
	}
	lower = strings.TrimPrefix(lower, "www.")
	lower = strings.TrimPrefix(lower, "github.com/")
	lower = strings.Trim(lower, "/")
	if !strings.Contains(lower, "/") || strings.ContainsAny(lower, " \t\n\r") {
		return ""
	}
	return lower
}

func normalizeRepoURLForProject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git@") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, ".") && !strings.ContainsAny(trimmed, " \t\n\r:\\") {
		parts := strings.Split(trimmed, "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".." {
			repo := strings.TrimSuffix(parts[1], ".git")
			if repo != "" {
				return "https://github.com/" + parts[0] + "/" + repo + ".git"
			}
		}
	}
	return trimmed
}

func deriveRepoNameFromInput(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if idx := strings.LastIndexAny(trimmed, "/:"); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	name := strings.TrimSuffix(trimmed, ".git")
	if name == "" || name == "." || name == ".." {
		return "Cloned repo"
	}
	return name
}

func projectMatchesRepoKey(pr protocol.Project, wantKey string) bool {
	if wantKey == "" {
		return false
	}
	if normalizeRepoKey(pr.RepoIdentity) == wantKey {
		return true
	}
	if normalizeRepoKey(state.ProjectCloneURL(pr)) == wantKey {
		return true
	}
	for _, r := range pr.Repos {
		if normalizeRepoKey(r.RepoFullName) == wantKey || normalizeRepoKey(r.RemoteURL) == wantKey {
			return true
		}
	}
	return false
}

func findDuplicateProjectForGitHubRepo(st *state.AppState, hostID string, repo protocol.GitHubRepo) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	keys := []string{
		normalizeRepoKey(repo.FullName),
		normalizeRepoKey(repo.CloneURL),
		normalizeRepoKey(repo.URL),
		normalizeRepoKey(repo.SSHURL),
	}
	fullName := strings.TrimSpace(repo.FullName)
	shortName := strings.TrimSpace(repo.Name)
	for _, pr := range st.ProjectsForHost(hostID) {
		for _, key := range keys {
			if projectMatchesRepoKey(pr, key) {
				return pr, true
			}
		}
		if fullName != "" && strings.EqualFold(strings.TrimSpace(pr.Name), fullName) {
			return pr, true
		}
		if shortName != "" && normalizeRepoKey(pr.RepoIdentity) == "" && len(pr.Repos) == 0 && strings.EqualFold(strings.TrimSpace(pr.Name), shortName) {
			return pr, true
		}
	}
	return protocol.Project{}, false
}

func findDuplicateProjectByPath(st *state.AppState, hostID, rawPath string) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	want := cleanProjectPath(rawPath)
	if want == "" {
		return protocol.Project{}, false
	}
	for _, pr := range st.ProjectsForHost(hostID) {
		if cleanProjectPath(pr.RootPath) == want {
			return pr, true
		}
		for _, r := range pr.Repos {
			if cleanProjectPath(r.LocalPath) == want {
				return pr, true
			}
		}
	}
	return protocol.Project{}, false
}

func findDuplicateProjectByRemoteURL(st *state.AppState, hostID, rawURL string) (protocol.Project, bool) {
	if st == nil {
		return protocol.Project{}, false
	}
	wantKey := normalizeRepoKey(rawURL)
	if wantKey == "" {
		return protocol.Project{}, false
	}
	for _, pr := range st.ProjectsForHost(hostID) {
		if projectMatchesRepoKey(pr, wantKey) {
			return pr, true
		}
		if strings.EqualFold(strings.TrimSpace(pr.Name), wantKey) {
			return pr, true
		}
	}
	return protocol.Project{}, false
}

func unlinkedCheckouts(st *state.AppState, hostID string, checkouts []protocol.CheckoutInfo) []protocol.CheckoutInfo {
	if len(checkouts) == 0 {
		return nil
	}
	out := make([]protocol.CheckoutInfo, 0, len(checkouts))
	for _, co := range checkouts {
		if _, exists := findDuplicateProjectByPath(st, hostID, co.Path); exists {
			continue
		}
		out = append(out, co)
	}
	return out
}

func selectProjectFromSheet(st *state.AppState, s *Shell, th *protocol.Thread, proj protocol.Project) {
	if s == nil {
		return
	}
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.ProjectSheetOpen = false
	s.projectSheetSig.Set(false)
	if proj.ID == "" {
		th = nil // Nothing to ask the hub for.
	}
	changeThreadSettings(st, s, th, protocol.ThreadUpdateParams{ProjectID: &proj.ID})
}

func upsertAndSelectProject(st *state.AppState, s *Shell, th *protocol.Thread, created protocol.Project) {
	if st != nil && created.ID != "" {
		if idx := slices.IndexFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == created.ID }); idx >= 0 {
			st.Projects[idx] = created
		} else {
			st.Projects = append([]protocol.Project{created}, st.Projects...)
		}
	}
	selectProjectFromSheet(st, s, th, created)
}

func searchGitHubRepos(st *state.AppState, s *Shell, ghHostID, query string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectGHHostID = ghHostID
		s.ProjectGHLoaded = true
		s.ProjectGHLoading = false
		s.touch()
		return
	}
	s.ProjectGHRequestSeq++
	seq := s.ProjectGHRequestSeq
	s.ProjectGHHostID = ghHostID
	s.ProjectGHLoading = true
	s.ProjectGHError = ""
	s.touch()

	var res protocol.ProjectSearchGitHubResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectSearchGitHub, protocol.ProjectSearchGitHubParams{
			HostID: ghHostID,
			Query:  query,
			Limit:  25,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectGHRequestSeq {
			return
		}
		s.ProjectGHLoading = false
		s.ProjectGHLoaded = true
		s.ProjectGHHostID = ghHostID
		if err != nil {
			s.ProjectGHAvailable = true
			s.ProjectGHAuthenticated = true
			s.ProjectGHError = err.Error()
			s.ProjectGHRepos = nil
			s.touch()
			return
		}
		s.ProjectGHAvailable = res.GHAvailable
		s.ProjectGHAuthenticated = res.GHAuthenticated
		s.ProjectGHAccount = res.Account
		s.ProjectGHError = res.Error
		s.ProjectGHRepos = res.Repos
		s.touch()
	})
}

func loadDiscoveredCheckouts(st *state.AppState, s *Shell, rpcHostID string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectCheckoutsHostID = rpcHostID
		s.ProjectCheckoutsLoaded = true
		s.ProjectCheckoutsLoading = false
		s.touch()
		return
	}
	s.ProjectCheckoutsRequestSeq++
	seq := s.ProjectCheckoutsRequestSeq
	s.ProjectCheckoutsHostID = rpcHostID
	s.ProjectCheckoutsLoading = true
	s.ProjectCheckoutsError = ""
	s.touch()

	var res protocol.ProjectFindCheckoutsResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectFindCheckout, protocol.ProjectFindCheckoutsParams{
			HostID: rpcHostID,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectCheckoutsRequestSeq {
			return
		}
		s.ProjectCheckoutsLoading = false
		s.ProjectCheckoutsLoaded = true
		s.ProjectCheckoutsHostID = rpcHostID
		if err != nil {
			s.ProjectCheckoutsError = err.Error()
			s.ProjectCheckouts = nil
			s.touch()
			return
		}
		s.ProjectCheckouts = res.Checkouts
		s.touch()
	})
}

func browseProjectDirs(st *state.AppState, s *Shell, rpcHostID, dirPath string) {
	if s == nil {
		return
	}
	if st == nil || st.Backend == nil {
		s.ProjectBrowseHostID = rpcHostID
		s.ProjectBrowseLoaded = true
		s.ProjectBrowseLoading = false
		s.touch()
		return
	}
	s.ProjectBrowseRequestSeq++
	seq := s.ProjectBrowseRequestSeq
	s.ProjectBrowseHostID = rpcHostID
	s.ProjectBrowseLoading = true
	s.ProjectBrowseError = ""
	s.ProjectBrowseShowAll = false
	s.touch()

	var res protocol.ProjectBrowseDirsResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectBrowseDirs, protocol.ProjectBrowseDirsParams{
			HostID: rpcHostID,
			Path:   dirPath,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectBrowseRequestSeq {
			return
		}
		s.ProjectBrowseLoading = false
		s.ProjectBrowseLoaded = true
		s.ProjectBrowseHostID = rpcHostID
		if err != nil {
			s.ProjectBrowseError = err.Error()
			s.touch()
			return
		}
		s.ProjectBrowsePath = res.Path
		s.ProjectBrowseParentPath = res.ParentPath
		s.ProjectBrowseHomePath = res.HomePath
		s.ProjectBrowseQuickRoots = res.QuickRoots
		s.ProjectBrowseEntries = res.Entries
		s.touch()
	})
}

func inspectProjectDir(st *state.AppState, s *Shell, rpcHostID, dirPath string) {
	if s == nil || strings.TrimSpace(dirPath) == "" || st == nil || st.Backend == nil {
		return
	}
	s.ProjectInspectRequestSeq++
	seq := s.ProjectInspectRequestSeq
	s.ProjectInspectHostID = rpcHostID
	s.ProjectInspectPath = dirPath
	s.ProjectInspectLoading = true
	s.touch()

	var res protocol.ProjectInspectDirResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectInspectDir, protocol.ProjectInspectDirParams{
			HostID: rpcHostID,
			Path:   dirPath,
		}, &res)
	}, func(err error) {
		if seq != s.ProjectInspectRequestSeq {
			return
		}
		s.ProjectInspectLoading = false
		if err != nil || res.Path == "" {
			s.touch()
			return
		}
		inspCopy := res
		s.ProjectInspectResult = &inspCopy
		s.touch()
	})
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func addCloudGitHubRepo(st *state.AppState, s *Shell, th *protocol.Thread, repo protocol.GitHubRepo) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := firstNonEmptyStr(repo.CloneURL, repo.URL, normalizeRepoURLForProject(repo.FullName))
	if repoURL == "" {
		s.ProjectActionStatus = "Repository URL is missing."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			Name:          firstNonEmptyStr(repo.Name, repo.FullName, deriveRepoNameFromInput(repoURL)),
			RepoURL:       repoURL,
			DefaultBranch: repo.DefaultBranch,
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = nonEmpty(repo.FullName, repoURL)
		}
		upsertAndSelectProject(st, s, th, created)
	})
}

func cloneGitHubRepo(st *state.AppState, s *Shell, th *protocol.Thread, hostID string, repo protocol.GitHubRepo) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := firstNonEmptyStr(repo.CloneURL, repo.URL, repo.FullName)
	if repoURL == "" {
		s.ProjectActionStatus = "Repository URL is missing."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.ghCloneBaseDirSig.Peek())
	if baseDir == "" {
		baseDir = strings.TrimSpace(s.ProjectGHCloneBaseDir)
	}
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	runBackendWithTimeout(st, 2*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
			Branch:    repo.DefaultBranch,
			CreateProject: &protocol.ProjectCreateParams{
				Name:          firstNonEmptyStr(repo.Name, repo.FullName, deriveRepoNameFromInput(repoURL)),
				RepoURL:       nonEmpty(repo.CloneURL, repo.URL),
				DefaultBranch: repo.DefaultBranch,
			},
		}, &cloned); err != nil {
			return err
		}
		if cloned.Project != nil {
			created = *cloned.Project
			return nil
		}
		// An older hub only clones.
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          firstNonEmptyStr(repo.Name, cloned.Checkout.RepoFullName, repo.FullName, deriveRepoNameFromInput(repoURL)),
			RootPath:      cloned.Path,
			RepoURL:       nonEmpty(repo.CloneURL, repo.URL),
			DefaultBranch: nonEmpty(repo.DefaultBranch, cloned.Checkout.DefaultBranch),
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = firstNonEmptyStr(repo.FullName, cloned.Checkout.RepoIdentity, repo.CloneURL)
		}
		upsertAndSelectProject(st, s, th, created)
	})
}

func attachDiscoveredCheckout(st *state.AppState, s *Shell, th *protocol.Thread, hostID string, co protocol.CheckoutInfo) {
	if s.ProjectActionBusy {
		return
	}
	if existing, ok := findDuplicateProjectByPath(st, hostID, co.Path); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	name := firstNonEmptyStr(co.RepoFullName, path.Base(strings.TrimRight(co.Path, "/")), co.Path)
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          name,
			RootPath:      co.Path,
			RepoURL:       co.RemoteURL,
			DefaultBranch: nonEmpty(co.DefaultBranch, co.Branch),
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		upsertAndSelectProject(st, s, th, created)
	})
}

func attachRemotePath(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	rootPath := strings.TrimSpace(s.remotePathSig.Peek())
	if rootPath == "" {
		rootPath = strings.TrimSpace(s.RemotePathInput)
	}
	if rootPath == "" {
		s.ProjectActionStatus = "Enter a path on the host."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByPath(st, hostID, rootPath); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	name := strings.TrimSpace(s.remoteProjNameSig.Peek())
	if name == "" {
		name = strings.TrimSpace(s.RemoteProjectName)
	}
	if name == "" {
		if s.ProjectInspectResult != nil && cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(rootPath) && s.ProjectInspectResult.SuggestedName != "" {
			name = s.ProjectInspectResult.SuggestedName
		} else {
			name = path.Base(strings.TrimRight(rootPath, "/"))
		}
	}
	rpcHostID := projectRPCHostID(st, hostID)
	initGit := s.projectInitGitSig.Peek() || s.ProjectInitGit
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:   rpcHostID,
			Name:     name,
			RootPath: rootPath,
			InitGit:  initGit,
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		s.RemotePathInput = ""
		s.RemoteProjectName = ""
		s.ProjectInitGit = false
		s.remotePathSig.Set("")
		s.remoteProjNameSig.Set("")
		s.projectInitGitSig.Set(false)
		s.ProjectInspectResult = nil
		upsertAndSelectProject(st, s, th, created)
	})
}

func addCloudRepoURL(st *state.AppState, s *Shell, th *protocol.Thread, hostID, rawURL string) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := strings.TrimSpace(rawURL)
	if repoURL == "" {
		s.ProjectActionStatus = "Enter a Git repository URL or owner/repo."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByRemoteURL(st, hostID, repoURL); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	normalized := normalizeRepoURLForProject(repoURL)
	name := deriveRepoNameFromInput(repoURL)
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var created protocol.Project
	runBackend(st, func(ctx context.Context) error {
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			Name:    name,
			RepoURL: normalized,
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = normalized
		}
		s.CloneURLInput = ""
		s.cloneURLSig.Set("")
		upsertAndSelectProject(st, s, th, created)
	})
}

func cloneRemoteRepo(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := strings.TrimSpace(s.cloneURLSig.Peek())
	if repoURL == "" {
		repoURL = strings.TrimSpace(s.CloneURLInput)
	}
	if repoURL == "" {
		s.ProjectActionStatus = "Enter a Git repository URL or owner/repo."
		s.ProjectActionIsErr = true
		s.touch()
		return
	}
	if existing, ok := findDuplicateProjectByRemoteURL(st, hostID, repoURL); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.cloneBaseDirSig.Peek())
	if baseDir == "" {
		baseDir = strings.TrimSpace(s.CloneBaseDirInput)
	}
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.touch()

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	runBackendWithTimeout(st, 2*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
			CreateProject: &protocol.ProjectCreateParams{
				RepoURL: normalizeRepoURLForProject(repoURL),
			},
		}, &cloned); err != nil {
			return err
		}
		if cloned.Project != nil {
			created = *cloned.Project
			return nil
		}
		// An older hub only clones.
		name := deriveRepoNameFromInput(repoURL)
		if cloned.Checkout.RepoFullName != "" {
			name = cloned.Checkout.RepoFullName
		}
		var err error
		created, err = st.Backend.CreateProject(ctx, protocol.ProjectCreateParams{
			HostID:        rpcHostID,
			Name:          nonEmpty(name, "Cloned repo"),
			RootPath:      cloned.Path,
			RepoURL:       normalizeRepoURLForProject(repoURL),
			DefaultBranch: cloned.Checkout.DefaultBranch,
		})
		return err
	}, func(err error) {
		s.ProjectActionBusy = false
		if err != nil {
			s.ProjectActionStatus = err.Error()
			s.ProjectActionIsErr = true
			s.touch()
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = nonEmpty(cloned.Checkout.RepoIdentity, normalizeRepoURLForProject(repoURL))
		}
		s.CloneURLInput = ""
		s.CloneBaseDirInput = ""
		s.cloneURLSig.Set("")
		s.cloneBaseDirSig.Set("")
		upsertAndSelectProject(st, s, th, created)
	})
}

// changeThreadSettings changes settings of th, or those of the new chat when th
// is nil, which the hub gets with its first message.
func changeThreadSettings(st *state.AppState, s *Shell, th *protocol.Thread, p protocol.ThreadUpdateParams) {
	if st == nil || th == nil {
		if s.DraftSettingsOf != "" && s.ActiveThreadID == "" {
			s.forgetPicks()
		}
		s.editDraftSettings(func(t *protocol.Thread) { state.ApplyThreadSettings(t, p) })
	} else {
		p.ID = th.ID
		st.ChangeThreadSettings(p, func(edit func(*protocol.Thread)) {
			if !s.ComposingNew && (s.LastThreadID == p.ID || s.currentChatThreadID(st) == p.ID) {
				s.editDraftSettings(edit)
			}
		})
	}
	if st != nil {
		st.Touch(state.DomainThreads, state.DomainData)
	}
}

// editDraftSettings edits the composer's settings as those of a thread.
func (s *Shell) editDraftSettings(edit func(*protocol.Thread)) {
	t := protocol.Thread{
		ProviderID: s.DraftProviderID, ModelID: s.DraftModelID, Effort: s.DraftEffort,
		Speed: s.DraftSpeed, PermissionMode: s.DraftPermission, ProjectID: s.DraftProjectID,
	}
	edit(&t)
	s.DraftProviderID, s.DraftModelID, s.DraftEffort = t.ProviderID, t.ModelID, t.Effort
	s.DraftSpeed, s.DraftPermission, s.DraftProjectID = t.Speed, t.PermissionMode, t.ProjectID
	s.touch()
}

func (s *Shell) currentChatThreadID(st *state.AppState) string {
	if s.ActiveThreadID != "" {
		return s.ActiveThreadID
	}
	if !s.ComposingNew && s.ActiveTab == TabChat {
		return s.chatTabThreadID(st)
	}
	return ""
}

func activeComposerConfig(st *state.AppState, s *Shell, th *protocol.Thread) (
	provID, modelID string,
	effort protocol.ReasoningEffort,
	speed protocol.ModelSpeed,
	perm protocol.PermissionMode,
	hostID, projID string,
) {
	provID = s.DraftProviderID
	modelID = s.DraftModelID
	effort = s.DraftEffort
	speed = s.DraftSpeed
	perm = s.DraftPermission
	hostID = s.DraftHostID
	projID = s.DraftProjectID
	if th == nil && st != nil && s.currentChatThreadID(st) == "" {
		p := s.newThreadParams(st)
		provID, modelID, effort, speed, perm = p.ProviderID, p.ModelID, p.Effort, p.Speed, p.PermissionMode
	}

	if th != nil {
		if th.ProviderID != "" {
			provID, modelID = th.ProviderID, ""
		}
		if th.ModelID != "" {
			modelID = th.ModelID
		}
		if th.Effort != "" {
			effort = th.Effort
		}
		if th.Speed != "" {
			speed = th.Speed
		}
		if th.PermissionMode != "" {
			perm = th.PermissionMode
		}
		if th.HostID != "" {
			hostID = th.HostID
		}
		if th.ProjectID != "" {
			projID = th.ProjectID
		}
	}
	if provID == "" && st != nil && st.Preferences.DefaultProviderID != "" {
		provID = st.Preferences.DefaultProviderID
	}
	if modelID == "" && st != nil && provID == st.Preferences.DefaultProviderID {
		modelID = st.Preferences.DefaultModelID
	}
	// A model that is not listed is kept, unless it is clearly another
	// provider's or a new thread gets a new sandbox.
	if modelID == "" || protocol.IsOtherProvidersModel(provID, modelID) || (th == nil && st.IsCloudProviderHost(hostID)) {
		provID, modelID = listedMobileModel(st, hostID, provID, modelID)
		if th != nil && th.ProviderID != "" && (provID != th.ProviderID || len(st.ModelsForHost(hostID)) == 0) {
			provID, modelID = th.ProviderID, "" // A thread keeps its provider.
		}
	}
	if provID == "" {
		provID = "claude"
	}
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		perm = th.PermissionMode
	} else if perm == "" || perm == protocol.PermissionPlan {
		perm = protocol.PermissionSupervised
	}
	if speed != protocol.ModelSpeedStandard {
		if mod, ok := findMobileModelInfo(st, hostID, provID, modelID); !ok || !modelSupportsSpeed(mod, speed) {
			speed = protocol.ModelSpeedStandard
		}
	}
	return provID, modelID, effort, speed, perm, hostID, projID
}

func availableProviders(st *state.AppState, hostID string) []protocol.ProviderInfo {
	if st != nil {
		if provs := st.ProvidersForHost(hostID); len(provs) > 0 {
			return provs
		}
	}
	return []protocol.ProviderInfo{
		{ID: "claude", Name: theme.LabName("claude")},
		{ID: "codex", Name: theme.LabName("codex")},
		{ID: "antigravity", Name: theme.LabName("antigravity")},
	}
}

// listedMobileModel is the pair to run on hostID: the given one when it is
// listed, else the provider's default, else the first model of any provider.
// A provider that is signed in without a model list keeps a model of its own,
// and else has none.
func listedMobileModel(st *state.AppState, hostID, provID, modelID string) (string, string) {
	models := availableModels(st, hostID, "") // Never empty.
	own := -1
	for i, m := range models {
		if provID != "" && m.ProviderID != provID {
			continue
		}
		if m.ID == modelID && (modelID != "" || provID != "") {
			return m.ProviderID, m.ID
		}
		if provID != "" && (own < 0 || isDefaultMobileModel(st, hostID, m)) {
			own = i
		}
	}
	if own < 0 {
		own = 0
	} else if models[own].ID == "" && protocol.ModelOwner(modelID) == provID {
		return provID, modelID
	}
	return models[own].ProviderID, models[own].ID
}

// availableModels lists the models to choose from. A provider that is signed
// in without a model list, as with accounts from the pool, has one entry
// without an ID, which runs the provider's own default.
func availableModels(st *state.AppState, hostID, providerFilter string) []protocol.ModelInfo {
	var list []protocol.ModelInfo
	if st != nil {
		list = st.ModelsForHost(hostID)
		for _, pr := range st.ProvidersForHost(hostID) {
			if pr.Available && pr.Authenticated && !slices.ContainsFunc(list, func(m protocol.ModelInfo) bool { return m.ProviderID == pr.ID }) {
				list = append(list, protocol.ModelInfo{ProviderID: pr.ID, Name: theme.LabName(pr.ID) + " Default", Enabled: true})
			}
		}
	}
	if len(list) == 0 {
		list = []protocol.ModelInfo{
			{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true},
			{ID: "claude-opus-4-5", ProviderID: "claude", Name: "Claude Opus 4.5", Enabled: true},
			{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
			{ID: "gemini-2.5-pro", ProviderID: "antigravity", Name: "Gemini 2.5 Pro", Enabled: true},
		}
	}
	if providerFilter == "" {
		return list
	}
	filtered := make([]protocol.ModelInfo, 0, len(list))
	for _, m := range list {
		if m.ProviderID == providerFilter {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func findMobileModelInfo(st *state.AppState, hostID, provID, modelID string) (protocol.ModelInfo, bool) {
	models := availableModels(st, hostID, "")
	for _, m := range models {
		if m.ID == modelID && (provID == "" || m.ProviderID == provID) {
			return m, true
		}
	}
	for _, m := range models {
		if m.ID == modelID && modelID != "" {
			return m, true
		}
	}
	return protocol.ModelInfo{}, false
}

func modelHasAnySpeed(mod protocol.ModelInfo) bool {
	for _, sp := range mod.Speeds {
		if sp == protocol.ModelSpeedFast || sp == protocol.ModelSpeedUltrafast {
			return true
		}
	}
	return false
}

func modelSupportsSpeed(mod protocol.ModelInfo, sp protocol.ModelSpeed) bool {
	if sp == protocol.ModelSpeedStandard {
		return true
	}
	return slices.Contains(mod.Speeds, sp)
}

func speedModeVisuals(speed protocol.ModelSpeed) (label string, fg, bg mygostyle.Color) {
	switch speed {
	case protocol.ModelSpeedUltrafast:
		return "Superfast", theme.UltrafastColor, theme.UltrafastColor.Alpha(0.16)
	case protocol.ModelSpeedFast:
		return "Fast", theme.ElectricBlue, theme.ElectricBlue.Alpha(0.16)
	default:
		return "Standard", mygostyle.Color{}, mygostyle.Color{}
	}
}

func shortModelLabel(st *state.AppState, hostID, modelID string) string {
	if modelID == "" {
		return "Model"
	}
	// A remote host that has not reported its models falls back to the hub's.
	for _, host := range []string{hostID, ""} {
		for _, m := range availableModels(st, host, "") {
			if m.ID == modelID && strings.TrimSpace(m.Name) != "" {
				return shortName(m.Name)
			}
		}
	}
	return shortName(modelID)
}

func shortName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 18 {
		return s[:17] + "…"
	}
	return s
}

func providerDisplayName(id string) string {
	return theme.LabName(id)
}

func isDefaultMobileModel(st *state.AppState, hostID string, mod protocol.ModelInfo) bool {
	if st == nil || mod.ID == "" {
		return false
	}
	for _, pr := range st.ProvidersForHost(hostID) {
		if pr.ID == mod.ProviderID && pr.DefaultModel != "" && pr.DefaultModel == mod.ID {
			return true
		}
	}
	return false
}

func mobileModelRowSubtitle(st *state.AppState, hostID string, mod protocol.ModelInfo) string {
	lab := theme.LabName(mod.ProviderID)
	if isDefaultMobileModel(st, hostID, mod) {
		if lab != "" {
			return lab + " · Default"
		}
		return "Default"
	}
	return lab
}

func effortShortLabel(e protocol.ReasoningEffort) string {
	switch e {
	case protocol.EffortLow:
		return "Low"
	case protocol.EffortMedium:
		return "Medium"
	case protocol.EffortHigh:
		return "High"
	case protocol.EffortMax, protocol.EffortXHigh:
		return "Max"
	default:
		return string(e)
	}
}

func accessModeVisuals(p theme.Palette, mode protocol.PermissionMode) (label string, icon *ui.SVG, fg, bg mygostyle.Color) {
	switch mode {
	case protocol.PermissionAutoEdit:
		t := p.Tone(theme.ToneInfo)
		return "Approve for me", theme.GlitchedSVG("shield-check"), t.Ink, t.Soft
	case protocol.PermissionFullAccess:
		t := p.Tone(theme.ToneDanger)
		return "Full access", theme.GlitchedSVG("shield-warning"), t.Ink, t.Soft
	default:
		return "Ask for approval", theme.GlitchedSVG("hand"), p.TextMuted, p.Hover
	}
}
