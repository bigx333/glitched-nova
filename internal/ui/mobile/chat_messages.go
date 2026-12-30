package mobile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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
								s.leaveThread(st, pendingID, isCaptain)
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

// listTab is the tab that lists a thread or a Captain.
func listTab(captain bool) int {
	if captain {
		return TabAgents
	}
	return TabInbox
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
			s.leaveThread(st, threadID, isCaptain)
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
