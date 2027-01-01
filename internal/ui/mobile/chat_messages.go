package mobile

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
	"glitched-nova/internal/ui/timeline"
)

// history is what loads the messages of threadID. It stays when the chat closes,
// so that a chat opened again only loads what it may have missed.
func (s *Shell) history(st *state.AppState, threadID string) *chat.History {
	h := s.histories[threadID]
	if h == nil {
		h = chat.NewHistory(st, threadID)
		h.OnLoaded = func() { hydrateMobileThreadVisuals(st, threadID) }
		if s.histories == nil {
			s.histories = make(map[string]*chat.History)
		}
		s.histories[threadID] = h
	}
	return h
}

// folds are the finished turns of threadID's chat. They stay as they are when it
// closes.
func (s *Shell) folds(threadID string) *chat.Folds {
	f := s.turnFolds[threadID]
	if f == nil {
		f = chat.NewFolds()
		if s.turnFolds == nil {
			s.turnFolds = make(map[string]*chat.Folds)
		}
		s.turnFolds[threadID] = f
	}
	return f
}

// bindMarkdownTheme keeps the markdown of the screen being built in the app's
// colors.
func (s *Shell) bindMarkdownTheme(st *state.AppState) {
	s.MarkdownOpts.CodeBlock = func(b *markdown.CodeBlockView) { s.codeBlock(st, b) }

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

// messageMarkdown is markdownView for a message in the chat, whose text can't
// be selected: holding it opens what the message offers. That of the user
// reads at Text rank, as on the desktop.
func (s *Shell) messageMarkdown(user bool, view func(*markdown.Options)) {
	s.markdownView(func(o *markdown.Options) {
		th := *o.Theme
		if user {
			th.Text = theme.PaletteFor(s.markdownDark, s.markdownColors).Text
		}
		view(&markdown.Options{
			Theme: &th, WrapCode: o.WrapCode, CodeBlock: o.CodeBlock, Code: o.Code,
			InlineLink: o.InlineLink, CodeLink: o.CodeLink, OnLink: o.OnLink, Resolve: o.Resolve, ShareSelection: true,
		})
	})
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

// codeBlock draws a fenced code block: a header strip with the language and a
// ghost Copy button in a 44-point hit area, over code on the code surface. A
// chat's shell commands can be sent to a shell of its thread as well.
func (s *Shell) codeBlock(st *state.AppState, b *markdown.CodeBlockView) {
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
			if thread := ui.Untrack(func() string { return s.currentChatThreadID(st) }); thread != "" && state.IsShellLanguage(b.Language) {
				ui.DynamicOn(func() bool {
					_, ok := state.PrepareShellCommand(b.Language, b.Code())
					return ok && !b.Open() && !state.IsPendingLaunchID(thread)
				}, func(ready bool) {
					Button(nil, ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "terminal", AccessLabel: "Send to terminal", Disabled: !ready}).OnClick(func() {
						if cmd, ok := state.PrepareShellCommand(b.Language, b.Code()); ok {
							s.sendToShell(c, st, thread, cmd)
						}
					})
				})
			}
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

func renderMobileSetupProgressCard(st *state.AppState, s *Shell, p theme.Palette, pl *state.PendingLaunch) {
	c := ui.Current()
	if pl == nil {
		return
	}
	title := "Setting up workspace…"
	if pl.Waiting {
		title = state.WaitingForHub
	} else if pl.Failed {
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
		elapsed = timeline.FormatElapsed(end.Sub(pl.StartedAt))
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
				status, ink := StatusRunning, theme.Roles.Text
				if pl.Failed {
					status, ink = StatusFailed, theme.Roles.DangerInk
				}
				StatusGlyph(status)
				Label(RowTitle, title, ink).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				if elapsed != "" {
					theme.Tabular(Label(Meta, elapsed, theme.Roles.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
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
							status, ink := StatusIdle, theme.Roles.TextFaint
							switch stItem.Status {
							case state.LaunchStepRunning:
								status, ink = StatusRunning, theme.Roles.Text
							case state.LaunchStepDone:
								status, ink = StatusSettled, theme.Roles.TextSecondary
							case state.LaunchStepError:
								status, ink = StatusFailed, theme.Roles.DangerInk
							}
							StatusGlyph(status)
							ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
								Label(Body, stItem.Label, ink)
								if detail := strings.TrimSpace(stItem.Detail); detail != "" {
									Label(Meta, detail, theme.Roles.TextMuted)
								}
							})
						})
				}
			})
		}

		// Failure error + recovery hint + Retry / Dismiss buttons
		if pl.Failed {
			errText := state.LocalTimes(strings.TrimSpace(pl.Error))
			if errText == "" {
				errText = "Setup could not be completed."
			}
			pendingID := pl.ID
			isCaptain := pl.Kind == protocol.ThreadKindCaptain
			retryFn := pl.RetryFn
			RowSeparator(0)
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(14, ScreenMargin), mygostyle.Gap(12)).Children(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(4)).Children(func() {
					Label(Body, errText, theme.Roles.Text)
					Label(Meta, state.ErrorRecoveryHint(errText), theme.Roles.TextSecondary)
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
					if pl.CanEditPrompt() {
						Button("mobile-setup-edit-"+pendingID, ButtonSpec{Label: "Edit"}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() { s.dismissLaunch(st, pendingID, false) })
						Button("mobile-setup-discard-"+pendingID, ButtonSpec{Variant: ButtonDanger, Label: "Discard"}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() {
								st.DismissPendingLaunch(pendingID)
								if st.PendingLaunch(pendingID) == nil {
									s.leaveThread(st, pendingID, false)
								}
							})
						return
					}
					Button("mobile-setup-dismiss-"+pendingID, ButtonSpec{Variant: ButtonDanger, Label: "Dismiss"}).
						Style(mygostyle.Grow(1), mygostyle.Basis(0)).
						OnClick(func() {
							mygo.Haptics.Medium()
							s.dismissLaunch(st, pendingID, isCaptain)
							st.Touch(state.DomainThreads, state.DomainData)
						})
				})
			})
		}
	}).Key("mobile-setup-card-" + pl.ID)
}

// historyNotice is why the chat of threadID may lack messages.
func (s *Shell) historyNotice(st *state.AppState, threadID string) chat.Notice {
	_ = st.Track(state.DomainThreads, state.DomainData, state.DomainMessages, state.DomainConnection)
	st.TrackThreadMessages(threadID)
	return s.history(st, threadID).Notice()
}

// historyAction is the button that may bring the messages n says are missing,
// or nil.
func historyAction(st *state.AppState, s *Shell, threadID string, n chat.Notice, compact bool) func() {
	if n.Action == "" {
		return nil
	}
	key, do := "mobile-chat-reload", s.history(st, threadID).TryAgain
	if n.HostID != "" {
		key, do = "mobile-chat-wake", func() { st.WakeMachine(n.HostID) }
	}
	return func() {
		Button(key, ButtonSpec{Variant: ButtonTonal, Compact: compact, Label: n.Action, Loading: n.Busy, Disabled: n.Busy}).OnClick(func() {
			mygo.Haptics.Light()
			do()
		})
	}
}

// renderNoMessages shows a chat without messages: why they aren't here if the
// thread may have some, and otherwise the greeting of a new chat.
func renderNoMessages(st *state.AppState, s *Shell, threadID string) {
	ui.DynamicOn(func() chat.Notice { return s.historyNotice(st, threadID) }, func(n chat.Notice) {
		if n.Title == "" {
			renderChatEmpty(st, s, threadID)
			return
		}
		EmptyState(theme.EmptyStateSpec{Icon: n.Icon, Title: n.Title, Body: n.Detail, Action: historyAction(st, s, threadID, n, false)})
	})
}

// renderHistoryNotice says over a chat that shows something why newer messages
// may be missing.
func renderHistoryNotice(st *state.AppState, s *Shell, threadID string) {
	ui.DynamicOn(func() chat.Notice { return s.historyNotice(st, threadID) }, func(n chat.Notice) {
		if n.Title == "" {
			return
		}
		ui.Row().Key("mobile-history-notice-"+threadID).
			Style(
				mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(6, ScreenMargin),
				mygostyle.Align(mygostyle.Center), mygostyle.Gap(10), mygostyle.NoShrink(true),
				mygostyle.Background(func() mygostyle.Color { return theme.Current().Tone(n.Tone).Soft }),
			).
			Children(func() {
				theme.Icon(n.Icon, 16, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
					Label(MetaStrong, n.Title, theme.Role(func(p theme.Palette) mygostyle.Color { return p.Tone(n.Tone).Ink }))
					if n.Detail != "" {
						Label(Meta, n.Detail, mygostyle.Color{}) // whole: what to do can be its end
					}
				})
				if act := historyAction(st, s, threadID, n, true); act != nil {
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
		if status := st.SandboxStatus(hostID); status.Label != "" {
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
	window := ui.Current().Size()
	// On a short phone the suggestions would start below the fold.
	short := func() bool { return threadID == "" && window.Get().Height < 700 }
	size := func(tall, small float32) func() float32 {
		return func() float32 {
			if short() {
				return small
			}
			return tall
		}
	}
	ui.Column().Key("mobile-chat-empty").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.PaddingTop(size(38, 0)), mygostyle.PaddingBottom(size(24, 16)), mygostyle.Gap(8)).
		Children(func() {
			theme.Wave("mobile-new-wave", s.draftTextSig.Get, nil).Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(528), mygostyle.Height(size(136, 64)), mygostyle.NoShrink(true))
			Label(LargeTitle, "What should we build?", mygostyle.Color{}).Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.Balance(true))
			LabelBind(Body, subtitleFn, mygostyle.Palette.TextMuted).Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.MaxLines(2))
		})
	if threadID == "" {
		renderSuggestions(st, s)
	}
}

// renderMessageItem shows a message, or the part of a reply that entry says.
func renderMessageItem(st *state.AppState, s *Shell, threadID, key string, entry func() timeline.Entry) {
	msgFn := func() protocol.Message {
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		if i := entry().MessageIdx; i >= 0 && i < len(msgs) && (msgs[i].ID == key || msgs[i].ID == "") {
			return msgs[i]
		}
		return protocol.Message{} // the row is going away
	}
	msg := ui.Untrack(msgFn)
	ui.DynamicOn(func() timeline.Kind {
		if kind := timeline.MessageKind(msgFn()); kind != timeline.KindAgentMessage {
			return kind
		}
		return entry().Kind
	}, func(kind timeline.Kind) {
		switch kind {
		case timeline.KindErrorRow:
			// The turn can end before what it says has come.
			ui.DynamicOn(func() string { return timeline.ErrorDetail(msgFn()) }, func(string) {
				renderMobileErrorBubble(st, s, ui.Untrack(theme.Current), threadID, key, ui.Untrack(msgFn))
			})
		case timeline.KindSummaryCard:
			renderMobileSummary(s, key, msgFn)
		case timeline.KindCaptainBootstrap:
			renderMobileCaptainBootstrap(s, key, msg)
		case timeline.KindUserMessage:
			renderMobileUserMessage(st, s, threadID, key, msgFn)
		case timeline.KindThinking:
			e := ui.Untrack(entry)
			ui.Column().Key("a-"+e.Key).
				OnLongPress(func() { s.openMessage(st, threadID, key) }).
				Style(mygostyle.Width(mygostyle.Fill)).
				Children(func() {
					renderThought(s, "reasoning-"+e.Key, func() string { return entry().Part.Thinking(msgFn()) }, key, chat.FindReply(e))
				})
		default:
			renderMobileAgentMessage(st, s, threadID, key, msgFn, entry)
		}
	})
}

func renderMobileUserMessage(st *state.AppState, s *Shell, threadID, key string, msgFn func() protocol.Message) {
	p := ui.Untrack(theme.Current)
	waiting := func() bool { return msgFn().SteerPending }
	ui.Column().Key("u-"+key).
		OnLongPress(func() { s.openMessage(st, threadID, key) }).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.End)).
		Children(func() {
			renderSentAttachments(st, s, threadID, key, func() []protocol.Attachment { return msgFn().Attachments })
			ui.Show(func() bool {
				m := msgFn()
				return strings.TrimSpace(m.Text) != "" || len(m.Attachments) == 0
			}, func() {
				bubble := ui.Column().
					Style(mygostyle.MaxWidth(mygostyle.Percent(82)), mygostyle.Padding(10, 14), mygostyle.Radius(18, 18, 6, 18))
				CardFill(bubble, p).Style(
					mygostyle.Background(func() mygostyle.Color { fill, _ := thread.BubbleColors(theme.Current(), waiting()); return fill }),
					mygostyle.BorderWidth(theme.HairlineWidth),
					mygostyle.BorderColor(func() mygostyle.Color { _, border := thread.BubbleColors(theme.Current(), waiting()); return border }),
				).Children(func() {
					s.messageMarkdown(true, func(o *markdown.Options) {
						s.find.Mark(markdown.View(func() string { return s.UserMarkdown.Text(key, msgFn().Text) }, o).Key("u-md-"+key), key, chat.FindText)
					})
				})
			})
			renderMessageFoot(st, mygostyle.End, key, waiting, func() string {
				if version, of := chat.Version(msgFn()); of > 1 {
					return fmt.Sprintf("%d/%d", version, of)
				}
				return ""
			}, func() time.Time { return msgFn().CreatedAt })
		})
}

func renderMobileAgentMessage(st *state.AppState, s *Shell, threadID, key string, msgFn func() protocol.Message, entry func() timeline.Entry) {
	e := ui.Untrack(entry)
	src := func() string { return entry().Part.Text(msgFn()) }
	mounted := ui.Untrack(src)
	done := func() bool {
		m := msgFn()
		// What came before the row was made, as when it scrolls back into
		// view, shows at once rather than word by word again.
		return m.Status != "streaming" || !entry().Part.Open() || src() == mounted
	}
	ui.Column().Key("a-"+e.Key).
		OnLongPress(func() { s.openMessage(st, threadID, key) }).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).
		Children(func() {
			ui.Show(func() bool { return strings.TrimSpace(src()) != "" }, func() {
				s.messageMarkdown(false, func(o *markdown.Options) {
					s.find.Mark(markdown.Stream(src, done, o).Key("md-"+e.Key), key, chat.FindReply(e))
				})
			})
			ui.Show(func() bool { return entry().Part.End }, func() { renderMobileMessageEnd(st, s, threadID, key, msgFn) })
		})
}

// renderMobileMessageEnd shows what belongs to all of a reply: its files, its
// buttons, and once it is written, who wrote it and when.
func renderMobileMessageEnd(st *state.AppState, s *Shell, threadID, key string, msgFn func() protocol.Message) {
	written := func() bool { return !timeline.Writes(st, threadID, msgFn()) }
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6)).
		Children(func() {
			ui.Dynamic(func() {
				files := thread.MessageFiles(msgFn())
				if len(files) == 0 {
					return
				}
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.GapX(6)).Children(func() {
					for i, f := range files {
						renderMessageFile(st, s, threadID, fmt.Sprintf("a-file-%s-%d", key, i), f)
					}
				})
			})
			renderMobileReplyActions(st, s, "a-actions-"+key, threadID, func() []protocol.ReplyAction {
				return st.ReplyActionsForMessage(threadID, msgFn().ID)
			})
			ui.Dynamic(func() {
				if why := chat.StoppedLabel(msgFn()); why != "" {
					Label(Meta, why+".", mygostyle.Color{})
				}
			})
			// Reasoning alone, or only that it was stopped, has none.
			answered := func() bool { return written() && timeline.HasAnswer(st, threadID, msgFn()) }
			renderMessageFoot(st, mygostyle.Start, key, func() bool { return false }, func() string {
				if id := msgFn().ModelID; id != "" && answered() {
					return thread.ModelName(st, id)
				}
				return ""
			}, func() time.Time {
				m := msgFn()
				if !answered() {
					return time.Time{}
				}
				return thread.AgentMessageTime(st, threadID, &m)
			})
		})
}

// renderMessageFoot says under a message about, which is the model that wrote it
// or the version that shows, and how long ago, once at is set, with a clock
// while the agent doesn't have it yet. A tap on the time shows the exact one
// instead.
func renderMessageFoot(st *state.AppState, align mygostyle.Alignment, key string, waiting func() bool, about func() string, at func() time.Time) {
	timed := func() bool { return !at().IsZero() }
	ui.Show(func() bool { return timed() || about() != "" }, func() {
		ui.Row().Style(mygostyle.MaxWidth(mygostyle.Percent(100)), mygostyle.AlignSelf(align), mygostyle.MinHeight(messageFootHeight), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				if text := about(); text != "" {
					Label(MetaStrong, text, mygostyle.Color{}).
						Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
				}
			})
			thread.WaitingClock(waiting, 14)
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

// renderMobileSummary is the line of a compaction or a move to another machine,
// which a tap opens to what the agent was told, if it says more than the line.
func renderMobileSummary(s *Shell, key string, msgFn func() protocol.Message) {
	ui.Column().Key("sum-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).Children(func() {
		title := timeline.SummaryTitle(ui.Untrack(msgFn))
		if timeline.SummaryDetail(ui.Untrack(msgFn)) == "" {
			Label(MetaStrong, title, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.TextAlign(mygostyle.Center))
			return
		}
		renderDisclosure(s, mygostyle.Center, "summary-"+key, title, func() {
			s.messageMarkdown(false, func(o *markdown.Options) {
				s.find.Mark(markdown.View(func() string { return timeline.SummaryDetail(msgFn()) }, o).Key("sum-md-"+key), key, chat.FindText)
			})
		})
	})
}

// renderThought is a thought: its first lines, which a tap opens to all of it.
func renderThought(s *Shell, key string, text func() string, of, in string) {
	isOpen := func() bool {
		_ = s.track()
		return s.ExpandedItems[key]
	}
	header := renderDisclosure(s, mygostyle.Start, key, "Thinking", func() {
		s.find.Mark(LabelBind(Body, text, mygostyle.Color{}), of, in)
	})
	ui.Show(func() bool { return !isOpen() }, func() {
		open := func() {
			mygo.Haptics.Selection()
			s.holdChat()
			s.ExpandedItems[key] = true
			s.touch()
		}
		shown := LabelBind(Meta, func() string { return chat.FirstLines(text()) }, mygostyle.Color{}).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextMuted }), mygostyle.MaxLines(chat.ThoughtLines)).
			OnClick(open)
		ui.Show(chat.HidesMore(text, shown), func() {
			Button("m-all-"+key, ButtonSpec{Variant: ButtonGhost, Compact: true, Label: chat.ShowAll}).
				OnClick(func() {
					open()
					header.Focus(ui.FocusOptions{PreventScroll: true}) // This button goes.
				}).
				Style(mygostyle.AlignSelf(mygostyle.Start), mygostyle.Margin(0, 0, 0, -12)) // its text in line with the thought
		})
	})
}

// renderDisclosure is a quiet line that a tap opens to body. It returns the line.
func renderDisclosure(s *Shell, align mygostyle.Alignment, key, title string, body func()) ui.Element {
	isOpen := func() bool {
		_ = s.track()
		return s.ExpandedItems[key]
	}
	line := ui.ButtonBase().Key("m-open-"+key).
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
		).Children(body)
	})
	return line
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
				toggleText := "✦ Captain initialized · Show instructions ▸"
				action, chevron := "Show instructions", "chevron.right"
				if open {
					toggleText = "✦ Captain initialized · Hide instructions ▾"
					action, chevron = "Hide instructions", "chevron.down"
				}
				ButtonFrame("mob-cap-boot-toggle-"+key, ButtonSpec{Variant: ButtonGhost, Compact: true, AccessLabel: toggleText}, func(mygostyle.Color) {
					theme.Icon("sparkles", 14, theme.Roles.AccentInk)
					Label(MetaStrong, "Captain initialized", theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true))
					Label(Meta, action, theme.Roles.TextMuted).Style(mygostyle.SingleLine(true))
					theme.Icon(chevron, 11, theme.Roles.TextFaint)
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
				body := timeline.BootstrapText(msg)
				if body != "" {
					well := ui.Column().Key("mob-cap-boot-body-"+key).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 14), mygostyle.Radius(RadiusGroup))
					CardFill(well, theme.Current()).Children(func() {
						s.messageMarkdown(false, func(o *markdown.Options) {
							s.find.Mark(markdown.View(s.UserMarkdown.Text(key, body), o).Key("mob-cap-boot-md-"+key), key, chat.FindText)
						})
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

func renderMobileErrorBubble(st *state.AppState, s *Shell, p theme.Palette, threadID, key string, msg protocol.Message) {
	detail := cmp.Or(timeline.ErrorDetail(msg), "An unexpected error occurred during this run.")
	dangerWell(ui.Column().Key("err-"+key), p).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(12, 14), mygostyle.Gap(6)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(6)).Children(func() {
				theme.Icon("exclamationmark.triangle", 14, theme.Roles.DangerInk).Style(mygostyle.NoShrink(true))
				Label(MetaStrong, "Run ended with an error.", theme.Roles.DangerInk)
			})
			s.find.Mark(Label(Body, detail, theme.Roles.TextSecondary), key, chat.FindError)
			ui.DynamicOn(func() chat.TurnError { return chat.ErrorOfRow(st, threadID, msg.ID) }, func(e chat.TurnError) {
				if e.MessageID == "" {
					return
				}
				if e.Unsaid {
					Label(Body, e.Why, theme.Roles.DangerInk)
				}
				Label(Meta, state.ErrorRecoveryHint(e.Why), theme.Roles.TextMuted)
				if state.ErrorNeedsModelsSettings(e.Why) {
					Button("err-models-"+key, ButtonSpec{Variant: ButtonTonal, Icon: "gearshape", Label: "Models & Providers"}).
						Style(mygostyle.Width(mygostyle.Fill)).
						OnClick(func() {
							mygo.Haptics.Selection()
							s.openPage(settingsPage("models"), "")
						})
				}
			})
			if msg.ID != "" {
				ui.DynamicOn(func() bool { return st.CanRetry(threadID) }, func(can bool) {
					Button("err-retry-"+key, ButtonSpec{Label: "Retry", Disabled: !can}).OnClick(func() {
						mygo.Haptics.Selection()
						chat.RetryMessage(st, phoneRunCall(st), threadID, msg.ID)
					})
				})
			}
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
							theme.Icon("exclamationmark.triangle", 16, theme.Roles.DangerInk).Style(mygostyle.NoShrink(true))
							Label(RowTitle, title, theme.Roles.DangerInk).Style(mygostyle.SingleLine(true))
						})
						Label(Body, detail, theme.Roles.TextSecondary)
						Label(Meta, hint, theme.Roles.TextMuted)
					})

					if state.ErrorNeedsModelsSettings(errMsg) {
						Button("mobile-err-models-"+threadID, ButtonSpec{Variant: ButtonTonal, Icon: "gearshape", Label: "Models & Providers"}).
							Style(mygostyle.Width(mygostyle.Fill)).
							OnClick(func() {
								mygo.Haptics.Selection()
								s.openPage(settingsPage("models"), "")
							})
					}
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8)).Children(func() {
						Button("mobile-err-retry-"+threadID, ButtonSpec{Label: "Retry"}).
							Style(mygostyle.Grow(1), mygostyle.Basis(0)).
							OnClick(func() {
								mygo.Haptics.Selection()
								retryMobileThread(st, s, th, threadID)
							})
						Button("mobile-err-delete-"+threadID, ButtonSpec{Variant: ButtonDanger, Label: deleteLabel}).
							Style(mygostyle.NoShrink(true)).
							OnClick(func() {
								mygo.Haptics.Warning()
								deleteMobileThread(st, s, th, threadID, protocol.ThreadDeleteParams{})
							})
					})
				})
		})
}

func retryMobileThread(st *state.AppState, s *Shell, th *protocol.Thread, threadID string) {
	if st == nil || st.Backend == nil || threadID == "" {
		return
	}
	if msgID := st.LastUserMessageID(threadID); msgID != "" {
		chat.RetryMessage(st, phoneRunCall(st), threadID, msgID)
		return
	}
	// It names no access: the hub goes by what the thread has.
	provID, modelID, effort, speed, _, _, _ := activeComposerConfig(st, s, th)
	prompt := "Retry starting this session and report your status."
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		prompt = "Retry starting this Captain session and report your status."
	}
	params := protocol.MessageSendParams{
		ThreadID:   threadID,
		Text:       prompt,
		ProviderID: provID,
		ModelID:    modelID,
		Effort:     effort,
		Speed:      speed,
	}
	st.PostMessage(params, nil, false, false)
}

// listTab is the tab that lists a thread or a Captain.
func listTab(captain bool) int {
	if captain {
		return TabAgents
	}
	return TabInbox
}

func deleteMobileThread(st *state.AppState, s *Shell, th *protocol.Thread, threadID string, how protocol.ThreadDeleteParams) {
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
		s.dismissLaunch(st, threadID, isCaptain)
		return
	}
	toastTitle := "Thread deleted"
	if isCaptain {
		toastTitle = "Captain deleted"
	}
	run := func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		runBackendWithTimeout(st, timeout, work, done)
	}
	how.ID = threadID
	st.DeleteThreadAsAgreed(run, how, func(err error) {
		if err != nil {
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
			title := Label(RowTitle, data.Title, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			if s != nil {
				s.find.Mark(title, it.ID, chat.FindTitle)
			}
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Label: data.StatusLabel})
			chev := "chevron.right"
			if expanded {
				chev = "chevron.down"
			}
			theme.Icon(chev, 12, theme.Roles.TextFaint).Style(mygostyle.NoShrink(true))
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
						Label(Meta, previews.Text(key, data.Preview), theme.Roles.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
					}
					crewPlaceMark(st, data.FromThreadID)
				})
			}
			return
		}
		ui.Column().Key("m-ntf-body-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(10), mygostyle.Padding(0, 14, 14, 14)).Children(func() {
			s.markdownView(func(o *markdown.Options) {
				s.find.Mark(markdown.View(data.FullBody, o).Key("m-ntf-md-"+key).Style(mygostyle.Width(mygostyle.Fill)), it.ID, chat.FindText)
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
					theme.Icon("sparkles", 18, theme.Roles.AccentInk)
				})
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(4)).Children(func() {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(6)).Children(func() {
					Label(Caption, "Interactive Visual", theme.Roles.AccentInk).Style(mygostyle.SingleLine(true))
					if vis.Version > 1 {
						Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Label: fmt.Sprintf("v%d", vis.Version)})
					}
				})
				Label(RowTitle, vis.Title, theme.Roles.Text).Style(mygostyle.MaxLines(2))
				if vis.Description != "" {
					Label(Meta, vis.Description, theme.Roles.TextMuted).Style(mygostyle.MaxLines(2))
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
		})
	})
}

// renderBackgroundRow says that the agent waits for its work in the
// background. The composer sends as in an idle thread, so the stop is here.
func renderBackgroundRow(st *state.AppState, threadID string, stop func()) {
	ui.Column().Key("mobile-background").Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			chat.BackgroundSign(st, threadID, typeScale[Meta].Size)
			Button("mobile-background-stop", ButtonSpec{Label: "Stop", Compact: true}).OnClick(stop)
		})
		chat.BackgroundList(st, threadID, func(name, stopID string, took func() string) {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8), mygostyle.Padding(3, 0, 3, 24)).Children(func() {
				Label(Meta, name, theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0), mygostyle.Grow(1), mygostyle.Basis(0))
				theme.Tabular(LabelBind(Meta, took, theme.Roles.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				if stopID != "" {
					Button("mobile-background-stop-"+stopID, ButtonSpec{Label: "Stop", AccessLabel: "Stop " + name, Compact: true}).OnClick(func() {
						st.StopBackground(phoneRunCall(st), threadID, stopID)
					})
				}
			})
		})
	})
}
