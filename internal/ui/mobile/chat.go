package mobile

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func ensureThreadMessages(st *state.AppState, s *Shell, threadID string, force bool) {
	if st == nil || st.Backend == nil || s == nil || threadID == "" || state.IsPendingLaunchID(threadID) {
		return
	}
	s.ensureMaps()
	if force {
		delete(s.MessagesLoaded, threadID)
		delete(s.MessagesFailures, threadID)
		delete(s.MessagesRetryAfter, threadID)
	} else {
		if s.MessagesLoaded[threadID] || s.MessagesLoading[threadID] {
			return
		}
		if s.MessagesFailures[threadID] >= 3 {
			return
		}
		if retryAt := s.MessagesRetryAfter[threadID]; !retryAt.IsZero() && time.Now().Before(retryAt) {
			return
		}
		if len(st.MessagesFor(threadID)) > 0 {
			s.MessagesLoaded[threadID] = true
			return
		}
	}
	s.MessagesLoading[threadID] = true
	var res protocol.MessageListResult
	runBackend(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.ListMessages(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 200})
		return err
	}, func(err error) {
		s.MessagesLoading[threadID] = false
		if err == nil {
			delete(s.MessagesFailures, threadID)
			delete(s.MessagesRetryAfter, threadID)
			s.MessagesLoaded[threadID] = true
			st.ApplyMessageList(threadID, res)
		} else if errors.Is(err, state.ErrBackendUnavailable) {
			s.MessagesLoaded[threadID] = true
		} else {
			failures := s.MessagesFailures[threadID] + 1
			s.MessagesFailures[threadID] = failures
			backoff := min(2*time.Second<<min(failures-1, 4), 30*time.Second)
			s.MessagesRetryAfter[threadID] = time.Now().Add(backoff)
			if failures >= 3 {
				s.MessagesLoaded[threadID] = true
			}
		}
	})
}

func ensurePromptSuggestion(st *state.AppState, s *Shell, threadID string, th *protocol.Thread, isWorking bool) {
	if st == nil || st.Backend == nil || s == nil || threadID == "" || state.IsPendingLaunchID(threadID) {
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
		if curTh, ok := st.FindThread(threadID); !ok || curTh.Archived || curTh.Status == protocol.ThreadStatusWorking || curTh.ActiveRunID != "" {
			return
		}
		if curSug, exists := st.PromptSuggestions[threadID]; exists && strings.TrimSpace(curSug.Text) != "" {
			return
		}
		st.SetPromptSuggestion(threadID, res.Suggestion)
	})
}

func renderChatView(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, bottomBarVisible bool) {
	s.ensureMarkdownLinks(c, st)
	if threadID != "" {
		ensureThreadMessages(st, s, threadID, false)
	}

	var th *protocol.Thread
	if threadID != "" {
		if found, ok := st.FindThread(threadID); ok {
			th = found
		}
	}

	pl := st.PendingLaunch(threadID)
	isWorking := th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
	if threadID != "" && pl == nil {
		ensurePromptSuggestion(st, s, threadID, th, isWorking)
	}
	msgs := st.MessagesFor(threadID)
	items := st.TurnItemsFor(threadID)
	pendingReqs := st.PendingRequestsFor(threadID)

	bgMode := st.ActiveBackgroundMode()
	reduceMotion := c.Preferences().ReduceMotion
	ui.Box(c.Key("mobile-chat-root-"+threadID)).Fill().Children(func() {
		if bgMode == theme.BgEffectAurora {
			pal := p
			ui.Box(c.Key("mobile-chat-aurora-bg")).
				Absolute().
				Fill().
				PassThrough().
				Draw(func(painter *ui.Painter, r ui.Rect) {
					theme.DrawBackgroundEffect(painter, r, theme.BgEffectAurora, pal, reduceMotion, -1, -1)
				})
		} else {
			// Glitched ambient accent wash pinned to the top of the chat canvas.
			theme.AmbientGlow(c, p.Accent)
		}

		ui.Column(c).Fill().Children(func() {
			// Scrollable conversation timeline
			scroll := ui.Scroll(c.Key("mobile-chat-scroll-"+threadID)).
				TrackScroll(&s.ChatScroll).
				Grow(1).
				Basis(0).
				FillWidth()

			scroll.Children(func() {
				ui.Column(c).
					FillWidth().
					Padding(16, 14, 16, 14).
					Gap(14).
					Children(func() {
						if pl == nil && len(msgs) == 0 && len(items) == 0 && !isWorking {
							renderChatEmpty(c, st, s, p, th)
							return
						}

						for i, msg := range msgs {
							renderMessageItem(c, s, p, i, msg)
						}

						if pl != nil {
							renderMobileSetupProgressCard(c, st, s, p, pl)
						}

						if len(items) > 0 {
							renderToolActivityList(c, st, s, p, threadID, items)
						}

						if isWorking && pl == nil {
							renderThinkingRow(c, p)
						}
					})
			})

			// Actionable error banner docked above the composer when a thread/Captain errored.
			if th != nil && th.Status == protocol.ThreadStatusError && pl == nil {
				renderMobileErrorBanner(c, st, s, p, th, threadID)
			}

			// Interactive takeover card docked directly above the composer.
			if len(pendingReqs) == 0 {
				delete(s.TakeoverMinimized, threadID)
			}
			if len(pendingReqs) > 0 {
				activeIdx := s.ClarifyActiveIdx[threadID]
				if activeIdx < 0 || activeIdx >= len(pendingReqs) {
					activeIdx = 0
					s.ClarifyActiveIdx[threadID] = 0
				}
				ui.Column(c.Key("mobile-takeovers-"+threadID)).
					FillWidth().
					Padding(4, 12, 6, 12).
					Gap(10).
					Shrink(0).
					Children(func() {
						if s.TakeoverMinimized[threadID] {
							renderMobileTakeoverBar(c, s, p, threadID, pendingReqs[activeIdx], activeIdx, len(pendingReqs))
							return
						}
						renderTakeoverCard(c, st, s, p, threadID, pendingReqs[activeIdx], activeIdx, len(pendingReqs))
					})
			}

			// Glitched floating frosted touch composer + host/project bar.
			renderTouchComposer(c, st, s, p, threadID, th, isWorking, bottomBarVisible)
		})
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

func renderMobileSetupProgressCard(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, pl *state.PendingLaunch) {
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

	cardBG := p.Surface
	cardBorder := p.Border
	if pl.Failed {
		cardBG = p.DangerSoft
		cardBorder = p.Red.Alpha(0.45)
	}

	card := ui.Column(c.Key("mobile-setup-card-"+pl.ID)).
		FillWidth().
		Padding(14, 14).
		Gap(10).
		Radius(16).
		Background(cardBG).
		Border(1, cardBorder)
	if !pl.Failed {
		theme.Frosted(c, card, p)
	}

	card.Children(func() {
		// Header: status icon + title + elapsed
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				if pl.Failed {
					theme.Icon(c, "exclamationmark.triangle", 15, p.Red).Shrink(0)
					ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.Red).MaxLines(1)
				} else {
					theme.Spinner(c, 14, p.AccentInk)
					ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.Text).MaxLines(1)
				}
			})
			if elapsed != "" {
				ui.Text(c, elapsed).
					FontSize(11.5).
					TextColor(p.TextMuted).
					Font("monospace").
					FontFeatures("tnum").
					SingleLine().
					Shrink(0)
			}
		})

		// Compact metadata chips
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
		if len(chips) > 0 {
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(6).Children(func() {
				for idx, chip := range chips {
					ui.Row(c.Key(fmt.Sprintf("mobile-setup-chip-%s-%d", pl.ID, idx))).
						Padding(2, 8).
						Radius(theme.PillRadius).
						Background(p.SurfaceHover).
						Border(1, p.BorderSubtle).
						AlignItems(ui.Center).
						Children(func() {
							ui.Text(c, chip).FontSize(11).FontWeight(500).TextColor(p.TextMuted).SingleLine()
						})
				}
			})
		}

		// Step rows
		if len(pl.Steps) > 0 {
			ui.Column(c.Key("mobile-setup-steps-"+pl.ID)).FillWidth().Gap(8).Children(func() {
				for _, step := range pl.Steps {
					stItem := step
					ui.Row(c.Key("mobile-setup-step-"+pl.ID+"-"+stItem.Key)).
						FillWidth().
						AlignItems(ui.Start).
						Gap(8).
						Children(func() {
							ui.Row(c).Size(18, 18).Center().Shrink(0).Children(func() {
								switch stItem.Status {
								case state.LaunchStepRunning:
									theme.Spinner(c, 13, p.AccentInk)
								case state.LaunchStepDone:
									ui.Row(c).
										Size(16, 16).
										Center().
										Radius(8).
										Background(p.SuccessSoft).
										Children(func() {
											theme.Icon(c, "checkmark", 10, p.Success)
										})
								case state.LaunchStepError:
									theme.Icon(c, "exclamationmark.triangle", 13.5, p.Red)
								default:
									ui.Box(c).Size(8, 8).Radius(4).Border(1.2, p.TextFaint)
								}
							})

							lblColor := p.TextFaint
							lblWeight := 450
							switch stItem.Status {
							case state.LaunchStepRunning:
								lblColor = p.Text
								lblWeight = 600
							case state.LaunchStepDone:
								lblColor = p.TextSecondary
							case state.LaunchStepError:
								lblColor = p.Red
								lblWeight = 600
							}
							ui.Column(c).Grow(1).Gap(2).Children(func() {
								ui.Text(c, stItem.Label).FontSize(13).FontWeight(lblWeight).TextColor(lblColor)
								if detail := strings.TrimSpace(stItem.Detail); detail != "" {
									ui.Text(c, detail).FontSize(11.5).TextColor(p.TextMuted)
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
			ui.Text(c, errText).FontSize(13).TextColor(p.Text)
			ui.Text(c, state.ErrorRecoveryHint(errText)).FontSize(12).TextColor(p.TextSecondary)

			pendingID := pl.ID
			isCaptain := pl.Kind == protocol.ThreadKindCaptain
			retryFn := pl.RetryFn
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
				if retryFn != nil {
					ui.Row(c.Key("mobile-setup-retry-"+pendingID)).
						MinHeight(38).
						Padding(8, 14).
						Radius(10).
						Background(p.Surface).
						Border(1, p.BorderStrong).
						AlignItems(ui.Center).
						Gap(6).
						Role(ui.RoleButton).
						Label("Retry").
						OnClick(func() {
							mygo.Haptics.Selection()
							retryFn()
						}).
						Children(func() {
							ui.Text(c, "Retry").FontSize(13).FontWeight(600).TextColor(p.Text).SingleLine()
						})
				}

				ui.Row(c.Key("mobile-setup-dismiss-"+pendingID)).
					MinHeight(38).
					Padding(8, 14).
					Radius(10).
					Background(p.Red.Alpha(0.14)).
					Border(1, p.Red.Alpha(0.45)).
					AlignItems(ui.Center).
					Gap(6).
					Role(ui.RoleButton).
					Label("Dismiss").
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
							} else {
								s.ActiveTab = TabInbox
							}
						}
					}).
					Children(func() {
						ui.Text(c, "Dismiss").FontSize(13).FontWeight(600).TextColor(p.Red).SingleLine()
					})
			})
		}
	})
}

func renderChatEmpty(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th *protocol.Thread) {
	hostID := s.DraftHostID
	projID := s.DraftProjectID
	if th != nil {
		if th.HostID != "" {
			hostID = th.HostID
		}
		if th.ProjectID != "" {
			projID = th.ProjectID
		}
	}
	hostLabel := st.HostDisplayName(hostID)
	projLabel := projectNameByID(st, projID)
	subtitle := "Running on " + hostLabel
	if projLabel != "" {
		subtitle = projLabel + " · " + hostLabel
	}
	ui.Column(c.Key("mobile-chat-empty")).
		FillWidth().
		AlignItems(ui.Center).
		Padding(56, 20, 24, 20).
		Gap(8).
		Children(func() {
			ui.Text(c, "What should we build?").
				FontSize(20).
				FontWeight(600).
				TextColor(p.Text).
				TextAlign(ui.Center)
			ui.Text(c, subtitle).
				FontSize(13).
				TextColor(p.TextMuted).
				TextAlign(ui.Center)
		})
}

func renderMessageItem(c *ui.Context, s *Shell, p theme.Palette, idx int, msg protocol.Message) {
	key := msg.ID
	if key == "" {
		key = fmt.Sprintf("msg-%d", idx)
	}
	switch msg.Role {
	case protocol.RoleUser:
		if state.IsCaptainBootstrapMessage(msg) {
			renderMobileCaptainBootstrap(c, s, p, key, msg)
			return
		}
		ui.Row(c.Key("u-"+key)).
			FillWidth().
			Justify(ui.End).
			Children(func() {
				ui.Column(c).
					MaxWidth(310).
					Padding(10, 14).
					Radius(18, 18, 4, 18).
					Background(p.AccentSoft).
					Border(1, p.Accent.Alpha(0.22)).
					Children(func() {
						markdown.View(c.Key("u-md-"+key), s.UserMarkdown.Text(key, msg.Text), &s.MarkdownOpts)
					})
			})

	case protocol.RoleSystem:
		if isMobileErrorMessage(msg) {
			renderMobileErrorBubble(c, p, key, msg)
			return
		}
		ui.Row(c.Key("sys-"+key)).
			FillWidth().
			Justify(ui.Center).
			Padding(2, 12).
			Children(func() {
				ui.Text(c, msg.Text).
					FontSize(12).
					TextColor(p.TextMuted).
					TextAlign(ui.Center)
			})

	default:
		if isMobileErrorMessage(msg) {
			renderMobileErrorBubble(c, p, key, msg)
			return
		}
		ui.Column(c.Key("a-"+key)).
			FillWidth().
			Gap(6).
			Children(func() {
				if strings.TrimSpace(msg.Text) != "" {
					if msg.Status == "streaming" {
						markdown.Stream(c.Key("md-"+key), msg.Text, &s.MarkdownOpts)
					} else {
						markdown.View(c.Key("md-"+key), msg.Text, &s.MarkdownOpts)
					}
				}
				if msg.Status == "aborted" {
					ui.Text(c, "Stopped.").FontSize(12).TextColor(p.TextMuted)
				}
			})
	}
}

func renderMobileCaptainBootstrap(c *ui.Context, s *Shell, p theme.Palette, key string, msg protocol.Message) {
	if s != nil {
		s.ensureMaps()
	}
	stateKey := "captain-bootstrap-" + key
	open := s != nil && s.ExpandedItems[stateKey]

	toggleText := "✦ Captain initialized · Show instructions ▸"
	if open {
		toggleText = "✦ Captain initialized · Hide instructions ▾"
	}

	ui.Column(c.Key("mob-cap-boot-"+key)).
		FillWidth().
		AlignItems(ui.Center).
		Gap(8).
		Children(func() {
			pill := ui.Row(c.Key("mob-cap-boot-toggle-"+key)).
				MinHeight(30).
				Padding(5, 12).
				Radius(15).
				Background(p.Surface).
				Border(1, p.Border).
				AlignItems(ui.Center).
				Role(ui.RoleButton).
				Label(toggleText).
				OnClick(func() {
					mygo.Haptics.Selection()
					if s != nil {
						s.ensureMaps()
						s.ExpandedItems[stateKey] = !open
					}
				})
			pill.Children(func() {
				ui.Text(c, toggleText).
					FontSize(12).
					FontWeight(500).
					TextColor(p.TextMuted).
					SingleLine()
			})

			if open {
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
					ui.Column(c.Key("mob-cap-boot-body-"+key)).
						FillWidth().
						Padding(10, 12).
						Radius(12).
						Background(p.Surface).
						Border(1, p.Border).
						Children(func() {
							ui.Text(c, body).
								FontSize(12.5).
								LineHeight(1.45).
								TextColor(p.TextMuted)
						})
				}
			}
		})
}

func isMobileErrorMessage(msg protocol.Message) bool {
	if msg.Status == "error" {
		return true
	}
	for _, pt := range msg.Parts {
		if pt.Type == "error" {
			return true
		}
	}
	return false
}

func mobileErrorMessageDetail(msg protocol.Message) string {
	if text := strings.TrimSpace(msg.Text); text != "" {
		return text
	}
	for _, pt := range msg.Parts {
		if pt.Type == "error" && strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	for _, pt := range msg.Parts {
		if strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	return "An unexpected error occurred during this run."
}

func renderMobileErrorBubble(c *ui.Context, p theme.Palette, key string, msg protocol.Message) {
	detail := mobileErrorMessageDetail(msg)
	ui.Column(c.Key("err-"+key)).
		FillWidth().
		Padding(10, 12).
		Gap(6).
		Radius(12).
		Background(p.DangerSoft).
		Border(1, p.Red.Alpha(0.40)).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", 13, p.Red).Shrink(0)
				ui.Text(c, "Run ended with an error.").FontSize(12.5).FontWeight(600).TextColor(p.Red)
			})
			ui.Text(c, detail).FontSize(13.5).TextColor(p.Red)
		})
}

func renderMobileErrorBanner(
	c *ui.Context,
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

	ui.Column(c.Key("mobile-err-banner-"+threadID)).
		FillWidth().
		Padding(4, 12, 6, 12).
		Shrink(0).
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(12, 14).
				Gap(8).
				Radius(16).
				Background(p.DangerSoft).
				Border(1, p.Red.Alpha(0.45)).
				Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						theme.Icon(c, "exclamationmark.triangle", 14, p.Red).Shrink(0)
						ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.Red).SingleLine()
					})

					ui.Text(c, detail).FontSize(13).TextColor(p.Text)
					ui.Text(c, hint).FontSize(12).TextColor(p.TextSecondary)

					ui.Row(c).FillWidth().Gap(8).Children(func() {
						ui.Row(c.Key("mobile-err-retry-"+threadID)).
							Grow(1).
							Basis(0).
							MinHeight(44).
							Center().
							Radius(10).
							Background(p.Surface).
							Border(1, p.Border).
							Role(ui.RoleButton).
							Label("Retry").
							OnClick(func() {
								mygo.Haptics.Selection()
								retryMobileThread(st, s, th, threadID)
							}).
							Children(func() {
								ui.Text(c, "Retry").FontSize(13).FontWeight(600).TextColor(p.Text).SingleLine()
							})

						ui.Row(c.Key("mobile-err-delete-"+threadID)).
							Grow(1).
							Basis(0).
							MinHeight(44).
							Center().
							Radius(10).
							Background(p.Red.Alpha(0.14)).
							Border(1, p.Red.Alpha(0.45)).
							Role(ui.RoleButton).
							Label(deleteLabel).
							OnClick(func() {
								mygo.Haptics.Warning()
								deleteMobileThread(st, s, th, threadID)
							}).
							Children(func() {
								ui.Text(c, deleteLabel).FontSize(13).FontWeight(600).TextColor(p.Red).SingleLine()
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

	if msgID := st.LastUserMessageID(threadID); msgID != "" {
		runBackend(st, func(ctx context.Context) error {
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
		perm = protocol.PermissionFullAccess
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
	runBackend(st, func(ctx context.Context) error {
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
	isPending := state.IsPendingLaunchID(threadID)
	if isPending {
		st.DismissPendingLaunch(threadID)
	} else {
		st.RemoveThread(threadID)
	}
	if s != nil {
		if s.ActiveThreadID == threadID {
			s.ActiveThreadID = ""
		}
		if s.LastThreadID == threadID {
			s.LastThreadID = ""
		}
		s.ComposingNew = false
		if isCaptain {
			s.ActiveTab = TabAgents
		} else {
			s.ActiveTab = TabInbox
		}
	}
	if isPending {
		return
	}
	toastTitle := "Thread deleted"
	if isCaptain {
		toastTitle = "Captain deleted"
	}
	st.PushToast(state.ToastInfo, toastTitle, title)
	runBackend(st, func(ctx context.Context) error {
		err := st.Backend.DeleteThread(ctx, threadID)
		if errors.Is(err, state.ErrBackendUnavailable) {
			err = st.Backend.Call(ctx, protocol.MethodThreadDelete, protocol.IDParams{ID: threadID}, nil)
		}
		return err
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			st.PushToast(state.ToastError, "Delete failed", err.Error())
		}
	})
}

var (
	mobileNotifBellSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 6a4 4 0 0 0-8 0c0 3.5-1.5 5-1.5 5h11S12 9.5 12 6z"/><path d="M6.7 13a1.5 1.5 0 0 0 2.6 0"/></svg>`))
	mobileMinimizeSVG  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><line x1="4" y1="8" x2="12" y2="8"/></svg>`))
	mobileExpandSVG    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="9.5 3 13 3 13 6.5"/><line x1="8.5" y1="7.5" x2="13" y2="3"/><polyline points="6.5 13 3 13 3 9.5"/><line x1="7.5" y1="8.5" x2="3" y2="13"/></svg>`))
	mobileChevronUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 10 8 5.5 12.5 10"/></svg>`))
	mobileChevronDnSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 6 8 10.5 12.5 6"/></svg>`))
)

func renderToolActivityList(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, items []protocol.TurnItem) {
	ui.Column(c.Key("mobile-tool-items")).
		FillWidth().
		Gap(8).
		Children(func() {
			for i, it := range items {
				key := it.ID
				if key == "" {
					key = fmt.Sprintf("ti-%d", i)
				}
				if it.Kind == protocol.TurnItemKindNotification {
					renderMobileNotificationCard(c, st, s, p, key, it)
					continue
				}
				liveOut := ""
				if st != nil {
					liveOut = st.CommandOutputs[it.ID]
				}
				if vis, ok := state.ParseHTMLVisualTurnItem(it, liveOut); ok {
					renderMobileHTMLVisualCard(c, st, p, threadID, key, vis)
					continue
				}

				dotColor := p.TextMuted
				switch it.Phase {
				case protocol.TurnPhaseRunning, protocol.TurnPhaseForming:
					dotColor = p.Accent
				case protocol.TurnPhaseDone:
					dotColor = p.Green
				case protocol.TurnPhaseFailed:
					dotColor = p.Red
				}
				title := nonEmpty(it.Title, nonEmpty(it.ToolName, string(it.Kind)))
				detail := nonEmpty(it.InputSummary, it.Error)

				ui.Row(c.Key("ti-"+key)).
					FillWidth().
					Padding(8, 12).
					Gap(8).
					AlignItems(ui.Center).
					Radius(10).
					Background(p.Surface).
					Border(1, p.Border).
					Children(func() {
						ui.Box(c).Size(7, 7).Radius(3.5).Background(dotColor).Shrink(0)
						ui.Column(c).Grow(1).Basis(0).Gap(1).Children(func() {
							ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).MaxLines(1)
							if detail != "" {
								ui.Text(c, detail).FontSize(12).TextColor(p.TextMuted).MaxLines(1)
							}
						})
					})
			}
		})
}

func renderMobileNotificationCard(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, key string, it protocol.TurnItem) {
	if s != nil {
		s.ensureMaps()
	}
	data := state.ParseNotificationTurnItem(it)
	expanded := s != nil && s.ExpandedItems[key]

	badgeFg, badgeBg := p.Success, p.SuccessSoft
	cardBg := p.AccentSoft.Alpha(0.28)
	borderCol := p.Accent.Alpha(0.32)
	iconCol := p.AccentInk
	switch data.StatusKind {
	case "failed":
		badgeFg, badgeBg = p.Red, p.DangerSoft
		cardBg = p.DangerSoft.Alpha(0.55)
		borderCol = p.Red.Alpha(0.38)
		iconCol = p.Red
	case "needs_you":
		badgeFg, badgeBg = p.AccentInk, p.AccentSoft
		cardBg = p.AccentSoft.Alpha(0.45)
		borderCol = p.Accent.Alpha(0.42)
		iconCol = p.AccentInk
	case "working":
		badgeFg, badgeBg = p.Info, p.InfoSoft
		cardBg = p.InfoSoft.Alpha(0.40)
		borderCol = p.Info.Alpha(0.38)
		iconCol = p.Info
	}

	ui.Column(c.Key("m-ntf-"+key)).
		FillWidth().
		Padding(10, 12).
		Gap(6).
		Radius(12).
		Background(cardBg).
		Border(1, borderCol).
		Children(func() {
			ui.Row(c.Key("m-ntf-hdr-"+key)).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Role(ui.RoleButton).
				Label(data.Title).
				OnClick(func() {
					mygo.Haptics.Selection()
					if s != nil {
						s.ensureMaps()
						s.ExpandedItems[key] = !expanded
					}
				}).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Basis(0).Children(func() {
						ui.Row(c).
							Size(24, 24).
							Center().
							Radius(6).
							Background(badgeBg).
							Shrink(0).
							Children(func() {
								ui.Icon(c, mobileNotifBellSVG).Size(13, 13).TextColor(iconCol)
							})
						ui.Text(c, data.Title).FontSize(13.5).FontWeight(600).TextColor(p.Text).MaxLines(1)
					})
					ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
						ui.Row(c).
							Padding(2, 7).
							Radius(theme.PillRadius).
							Background(badgeBg).
							AlignItems(ui.Center).
							Children(func() {
								ui.Text(c, data.StatusLabel).FontSize(11).FontWeight(600).TextColor(badgeFg).SingleLine()
							})
						chev := "chevron.right"
						if expanded {
							chev = "chevron.down"
						}
						theme.Icon(c, chev, 11, p.TextMuted)
					})
				})

			if !expanded {
				if data.Preview != "" {
					var previews *state.PlainPreviewCache
					if s != nil {
						previews = &s.NotifPreviews
					}
					ui.Text(c, previews.Text(key, data.Preview)).FontSize(12.5).TextColor(p.TextMuted).MaxLines(1)
				}
			} else {
				var mdOpts *markdown.Options
				if s != nil {
					mdOpts = &s.MarkdownOpts
				}
				ui.Column(c.Key("m-ntf-body-"+key)).FillWidth().Gap(8).Padding(2, 0, 0, 0).Children(func() {
					markdown.View(c.Key("m-ntf-md-"+key), data.FullBody, mdOpts).FillWidth()
					if data.FromThreadID != "" {
						targetID := data.FromThreadID
						ui.Row(c.Key("m-ntf-open-"+key)).
							MinHeight(36).
							Padding(6, 12).
							Radius(10).
							Background(p.AccentSoft).
							Border(1, p.Accent.Alpha(0.35)).
							AlignItems(ui.Center).
							Gap(6).
							Role(ui.RoleButton).
							Label("Open crew thread").
							OnClick(func() {
								mygo.Haptics.Selection()
								s.openThread(st, targetID)
							}).
							Children(func() {
								theme.Icon(c, "bubble.left.and.bubble.right", 12, p.AccentInk)
								ui.Text(c, "Open crew thread").FontSize(12.5).FontWeight(600).TextColor(p.AccentInk).SingleLine()
							})
					}
				})
			}
		})
}

func renderMobileHTMLVisualCard(c *ui.Context, st *state.AppState, p theme.Palette, threadID, key string, vis state.HTMLVisualData) {
	services := c.Services()
	hasURL := strings.TrimSpace(vis.FileURL) != ""

	ui.Column(c.Key("m-vis-"+key)).
		FillWidth().
		Padding(12, 14).
		Gap(10).
		Radius(14).
		Background(p.Surface).
		Border(1, p.Accent.Alpha(0.42)).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Row(c).
					Size(32, 32).
					Center().
					Radius(8).
					Background(p.AccentSoft).
					Shrink(0).
					Children(func() {
						theme.Icon(c, "sparkles", 15, p.AccentInk)
					})
				ui.Column(c).Grow(1).Basis(0).Gap(3).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(6).Children(func() {
						ui.Row(c).
							Padding(2, 7).
							Radius(theme.PillRadius).
							Background(p.AccentSoft).
							AlignItems(ui.Center).
							Children(func() {
								ui.Text(c, "Interactive Visual").FontSize(10.5).FontWeight(600).TextColor(p.AccentInk).SingleLine()
							})
						ui.Text(c, vis.Title).FontSize(14).FontWeight(600).TextColor(p.Text).MaxLines(1)
					})
					if vis.Description != "" {
						ui.Text(c, vis.Description).FontSize(12.5).TextColor(p.TextMuted).MaxLines(2)
					}
				})
			})

			openBtn := ui.Row(c.Key("m-vis-open-"+key)).
				FillWidth().
				MinHeight(40).
				Center().
				Radius(theme.PillRadius).
				Background(p.Accent).
				Gap(6).
				Role(ui.RoleButton).
				Label("Open Visual")
			if !hasURL {
				openBtn.Disabled(true).Opacity(0.45)
			}
			openBtn.OnClick(func() {
				if !hasURL {
					return
				}
				mygo.Haptics.Selection()
				st.OpenVisualArtifact(threadID, vis.FileURL, vis.Title)
				services.OpenURL(vis.FileURL)
			})
			openBtn.Children(func() {
				theme.Icon(c, "sparkles", 12.5, p.AccentText)
				ui.Text(c, "Open Visual").FontSize(13).FontWeight(600).TextColor(p.AccentText).SingleLine()
			})
		})
}

func renderThinkingRow(c *ui.Context, p theme.Palette) {
	ui.Row(c.Key("mobile-thinking")).
		FillWidth().
		AlignItems(ui.Center).
		Gap(8).
		Padding(2, 2).
		Children(func() {
			ui.Box(c).Size(7, 7).Radius(3.5).Background(p.Accent).Shrink(0)
			if c.Preferences().ReduceMotion {
				ui.Text(c, "Thinking…").FontSize(12).TextColor(p.TextMuted)
			} else {
				theme.ShimmerText(c, "Thinking…", 12, p.TextMuted, p.Text)
			}
		})
}

// --- Touch-Native Interactive Takeover Cards ---

func renderTakeoverCard(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
	switch req.Kind {
	case protocol.RequestKindPermission:
		renderPermissionTakeover(c, st, s, p, threadID, req)
	case protocol.RequestKindClarify:
		renderClarifyTakeover(c, st, s, p, threadID, req, pendingIdx, pendingCount)
	case protocol.RequestKindEnvRequest:
		renderEnvTakeover(c, st, s, p, threadID, req)
	}
}

// renderMobileTakeoverBar is the minimized takeover: "● Needs you i/N · <title>".
// Tapping it or Expand restores the card with its drafts intact.
func renderMobileTakeoverBar(c *ui.Context, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, idx, total int) {
	expand := func() {
		mygo.Haptics.Selection()
		delete(s.TakeoverMinimized, threadID)
	}
	title := mobileTakeoverTitle(req)
	ui.Row(c.Key("m-takeover-bar-"+threadID)).
		FillWidth().
		MinHeight(44).
		Padding(0, 4, 0, 12).
		AlignItems(ui.Center).
		Gap(6).
		Radius(12).
		Background(p.Surface).
		Border(1, p.Border).
		Children(func() {
			ui.Row(c.Key("m-takeover-bar-open-"+threadID)).
				Grow(1).
				Shrink(1).
				MinWidth(0).
				MinHeight(44).
				AlignItems(ui.Center).
				Gap(6).
				Role(ui.RoleButton).
				Label("Needs you: " + title).
				OnClick(expand).
				Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(p.Accent).Shrink(0)
					ui.Text(c, "Needs you").FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine().Shrink(0)
					ui.Text(c, fmt.Sprintf("%d/%d", idx+1, total)).
						FontSize(12).
						FontWeight(500).
						TextColor(p.TextFaint).
						FontFeatures("tnum").
						SingleLine().
						Shrink(0)
					ui.Text(c, "·").FontSize(12).TextColor(p.TextFaint).SingleLine().Shrink(0)
					ui.Text(c, title).
						FontSize(13).
						FontWeight(500).
						TextColor(p.Text).
						SingleLine().
						Grow(1).
						Shrink(1).
						MinWidth(0)
				})
			mobileTakeoverIconButton(c, p, "m-takeover-bar-expand-"+threadID, "Expand", mobileExpandSVG, expand)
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

func mobileTakeoverIconButton(c *ui.Context, p theme.Palette, key, label string, icon *ui.SVG, onClick func()) {
	ui.Row(c.Key(key)).
		Size(28, 28).
		Center().
		Radius(6).
		Shrink(0).
		Role(ui.RoleButton).
		Label(label).
		OnClick(onClick).
		Children(func() {
			ui.Icon(c, icon).Size(12, 12).TextColor(p.TextMuted)
		})
}

func mobileTakeoverMinimizeButton(c *ui.Context, s *Shell, p theme.Palette, threadID, reqID string) {
	mobileTakeoverIconButton(c, p, "m-takeover-min-"+reqID, "Minimize", mobileMinimizeSVG, func() {
		mygo.Haptics.Selection()
		s.TakeoverMinimized[threadID] = true
	})
}

func renderPermissionTakeover(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	title := nonEmpty(req.Title, "Permission required")
	summary := nonEmpty(req.Command, nonEmpty(req.Description, req.TargetPath))

	ui.Column(c.Key("perm-card-"+req.ID)).
		FillWidth().
		Padding(14).
		Gap(10).
		Radius(16).
		Background(p.Surface).
		Border(1, p.Amber.Alpha(0.55)).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.Text)
				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					if req.ToolName != "" {
						ui.Text(c, req.ToolName).FontSize(12).FontWeight(500).TextColor(p.Amber)
					}
					mobileTakeoverMinimizeButton(c, s, p, threadID, req.ID)
				})
			})

			if summary != "" {
				ui.Box(c).
					FillWidth().
					Padding(10, 12).
					Radius(10).
					Background(p.CodeBg).
					Border(1, p.Border).
					Children(func() {
						ui.Text(c, summary).FontSize(13).TextColor(p.Text).MaxLines(4)
					})
			}

			ui.Row(c).FillWidth().Gap(8).Children(func() {
				reqID := req.ID
				ui.Row(c.Key("perm-allow-"+reqID)).
					Grow(1).
					Basis(0).
					MinHeight(44).
					Center().
					Radius(10).
					Background(p.Accent).
					Role(ui.RoleButton).
					Label("Allow once").
					OnClick(func() {
						mygo.Haptics.Selection()
						resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
							Decision: "allow",
						})
					}).
					Children(func() {
						ui.Text(c, "Allow once").FontSize(13).FontWeight(600).TextColor(p.AccentText).SingleLine()
					})

				ui.Row(c.Key("perm-always-"+reqID)).
					Grow(1).
					Basis(0).
					MinHeight(44).
					Center().
					Radius(10).
					Background(p.SurfaceHover).
					Border(1, p.Border).
					Role(ui.RoleButton).
					Label("Always allow").
					OnClick(func() {
						mygo.Haptics.Selection()
						resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
							Decision: "always",
						})
					}).
					Children(func() {
						ui.Text(c, "Always allow").FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
					})

				ui.Row(c.Key("perm-deny-"+reqID)).
					MinWidth(74).
					MinHeight(44).
					PaddingX(12).
					Center().
					Radius(10).
					Background(p.DangerSoft).
					Role(ui.RoleButton).
					Label("Deny").
					OnClick(func() {
						mygo.Haptics.Warning()
						resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
							Decision: "deny",
						})
					}).
					Children(func() {
						ui.Text(c, "Deny").FontSize(13).FontWeight(600).TextColor(p.Red).SingleLine()
					})
			})
		})
}

func renderClarifyTakeover(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest, pendingIdx, pendingCount int) {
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

	step := s.ClarifyStep[req.ID]
	if step < 0 {
		step = 0
	}
	if step >= len(questions) {
		step = len(questions) - 1
	}
	q := questions[step]
	qID := q.ID
	if qID == "" {
		qID = fmt.Sprintf("q-%d", step)
	}
	draftKey := req.ID + ":" + qID
	selMap := s.ClarifySelected[draftKey]
	if selMap == nil {
		selMap = make(map[string]bool)
		s.ClarifySelected[draftKey] = selMap
	}

	otherPtr := s.clarifyOtherPtr(draftKey)
	allowOther := q.AllowOther || len(q.Options) == 0
	useOther := s.ClarifyUseOther[draftKey] || len(q.Options) == 0

	hasSelectedOpt := false
	for _, opt := range q.Options {
		oid := opt.ID
		if oid == "" {
			oid = opt.Label
		}
		if selMap[oid] {
			hasSelectedOpt = true
			break
		}
	}
	canConfirm := hasSelectedOpt || (useOther && strings.TrimSpace(*otherPtr) != "")

	counterIdx := 1
	counterTotal := 1
	var onPrev, onNext func()
	if len(questions) > 1 {
		counterIdx = step + 1
		counterTotal = len(questions)
		onPrev = func() {
			if step > 0 {
				s.ClarifyStep[req.ID] = step - 1
			} else if pendingCount > 1 {
				s.ClarifyActiveIdx[threadID] = (pendingIdx - 1 + pendingCount) % pendingCount
			} else {
				s.ClarifyStep[req.ID] = len(questions) - 1
			}
		}
		onNext = func() {
			if step < len(questions)-1 {
				s.ClarifyStep[req.ID] = step + 1
			} else if pendingCount > 1 {
				s.ClarifyActiveIdx[threadID] = (pendingIdx + 1) % pendingCount
			} else {
				s.ClarifyStep[req.ID] = 0
			}
		}
	} else if pendingCount > 1 {
		counterIdx = pendingIdx + 1
		counterTotal = pendingCount
		onPrev = func() {
			s.ClarifyActiveIdx[threadID] = (pendingIdx - 1 + pendingCount) % pendingCount
		}
		onNext = func() {
			s.ClarifyActiveIdx[threadID] = (pendingIdx + 1) % pendingCount
		}
	}

	cardTitle := nonEmpty(strings.TrimSpace(req.Title), nonEmpty(strings.TrimSpace(q.Prompt), "Clarification needed"))
	relTime := state.FormatRelativeAgo(c.Now(), req.CreatedAt)

	reqID := req.ID
	dismissClarify := func() {
		mygo.Haptics.Selection()
		resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
			Decision: "dismiss",
		})
	}
	confirmClarify := func() {
		if !canConfirm {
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
			if pOther := s.ClarifyOther[dk]; pOther != nil {
				if other := strings.TrimSpace(*pOther); other != "" && (s.ClarifyUseOther[dk] || len(vals) == 0) {
					vals = append(vals, other)
				}
			}
			if len(vals) > 0 {
				answers[qqID] = vals
			}
			delete(s.ClarifySelected, dk)
			delete(s.ClarifyOther, dk)
			delete(s.ClarifyUseOther, dk)
		}
		delete(s.ClarifyStep, reqID)
		resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "confirm",
			Answers:  answers,
		})
	}

	ui.Column(c.Key("clarify-card-"+req.ID)).
		FillWidth().
		Padding(14).
		Gap(10).
		Radius(16).
		Background(p.Surface).
		Border(1, p.Border).
		Children(func() {
			// 1. Top header bar: "Needs you" + "1/N" | ^ / v cyclers + x dismiss
			ui.Row(c.Key("m-clarify-hdr-"+req.ID)).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Box(c).Size(6, 6).Radius(3).Background(p.Accent).Shrink(0)
						ui.Text(c, "Needs you").FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine()
						ui.Text(c, fmt.Sprintf("%d/%d", counterIdx, counterTotal)).
							FontSize(12).
							FontWeight(500).
							TextColor(p.TextFaint).
							FontFeatures("tnum").
							SingleLine()
					})

					ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
						if counterTotal > 1 {
							ui.Row(c.Key("m-clarify-prev-"+req.ID)).
								Size(28, 28).
								Center().
								Radius(6).
								Background(p.SurfaceHover).
								Role(ui.RoleButton).
								Label("Previous").
								OnClick(func() {
									mygo.Haptics.Selection()
									onPrev()
								}).
								Children(func() {
									ui.Icon(c, mobileChevronUpSVG).Size(12, 12).TextColor(p.TextMuted)
								})

							ui.Row(c.Key("m-clarify-next-"+req.ID)).
								Size(28, 28).
								Center().
								Radius(6).
								Background(p.SurfaceHover).
								Role(ui.RoleButton).
								Label("Next").
								OnClick(func() {
									mygo.Haptics.Selection()
									onNext()
								}).
								Children(func() {
									ui.Icon(c, mobileChevronDnSVG).Size(12, 12).TextColor(p.TextMuted)
								})
						}

						mobileTakeoverMinimizeButton(c, s, p, threadID, req.ID)

						ui.Row(c.Key("m-clarify-close-"+req.ID)).
							Size(28, 28).
							Center().
							Radius(6).
							Role(ui.RoleButton).
							Label("Close").
							OnClick(dismissClarify).
							Children(func() {
								theme.Icon(c, "xmark", 12, p.TextMuted)
							})
					})
				})

			// 2. Title + relative timestamp
			ui.Column(c).FillWidth().Gap(2).Children(func() {
				ui.Text(c, cardTitle).FontSize(16).FontWeight(600).TextColor(p.Text)
				ui.Text(c, relTime).FontSize(12).TextColor(p.TextMuted).SingleLine()
			})

			// 3. Context description + distinct prompt
			desc := strings.TrimSpace(req.Description)
			prompt := strings.TrimSpace(q.Prompt)
			if desc != "" && desc != cardTitle {
				ui.Text(c, desc).FontSize(13).TextColor(p.TextMuted)
			}
			if prompt != "" && prompt != cardTitle && prompt != desc {
				ui.Text(c, prompt).FontSize(13.5).FontWeight(500).TextColor(p.Text)
			}

			// 4. Lettered option rows ([A], [B], ..., [E] Other)
			ui.Column(c.Key("clarify-q-"+draftKey)).FillWidth().Gap(6).Children(func() {
				for idx, opt := range q.Options {
					o := opt
					oid := o.ID
					if oid == "" {
						oid = o.Label
					}
					letter := string(rune('A' + idx%26))
					chosen := selMap[oid]

					row := ui.Row(c.Key("clarify-opt-"+draftKey+"-"+oid)).
						FillWidth().
						MinHeight(44).
						Padding(8, 10).
						AlignItems(ui.Center).
						Gap(10).
						Radius(10).
						Role(ui.RoleButton).
						Label(o.Label).
						Checked(chosen).
						OnClick(func() {
							mygo.Haptics.Selection()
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
					if chosen {
						row.Background(p.AccentSoft).Border(1, p.Accent.Alpha(0.55))
					} else {
						row.Background(ui.Transparent).Border(1, p.Border)
					}
					row.Children(func() {
						kcBg := p.SurfaceHover
						kcFg := p.TextMuted
						if chosen {
							kcBg = p.Accent
							kcFg = p.AccentText
						}
						ui.Row(c).
							Size(24, 24).
							Center().
							Radius(5).
							Background(kcBg).
							Shrink(0).
							Children(func() {
								ui.Text(c, letter).FontSize(12).FontWeight(600).TextColor(kcFg).SingleLine()
							})

						ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(6).Children(func() {
								ui.Text(c, o.Label).FontSize(14).FontWeight(500).TextColor(p.Text)
								if o.Recommended {
									ui.Text(c, "· Recommended").FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine()
								}
							})
							if o.Description != "" {
								ui.Text(c, o.Description).FontSize(12).TextColor(p.TextMuted).MaxLines(2)
							}
						})
					})
				}

				if allowOther {
					otherLetter := string(rune('A' + len(q.Options)%26))
					otherRow := ui.Row(c.Key("clarify-other-opt-"+draftKey)).
						FillWidth().
						MinHeight(44).
						Padding(8, 10).
						AlignItems(ui.Center).
						Gap(10).
						Radius(10).
						Role(ui.RoleButton).
						Label("Other").
						Checked(useOther).
						OnClick(func() {
							mygo.Haptics.Selection()
							s.ClarifyUseOther[draftKey] = true
							if !q.MultiSelect {
								for k := range selMap {
									delete(selMap, k)
								}
							}
						})
					if useOther {
						otherRow.Background(p.AccentSoft).Border(1, p.Accent.Alpha(0.55))
					} else {
						otherRow.Background(ui.Transparent).Border(1, p.Border)
					}
					otherRow.Children(func() {
						kcBg := p.SurfaceHover
						kcFg := p.TextMuted
						if useOther {
							kcBg = p.Accent
							kcFg = p.AccentText
						}
						ui.Row(c).
							Size(24, 24).
							Center().
							Radius(5).
							Background(kcBg).
							Shrink(0).
							Children(func() {
								ui.Text(c, otherLetter).FontSize(12).FontWeight(600).TextColor(kcFg).SingleLine()
							})
						ui.Text(c, "Other").FontSize(14).FontWeight(500).TextColor(p.Text)
					})

					if useOther {
						ui.TextInput(c.Key("clarify-other-"+draftKey), otherPtr).
							FillWidth().
							MinHeight(44).
							Padding(10, 12).
							Radius(10).
							Background(p.Canvas).
							Border(1, p.Border).
							FontSize(14).
							Placeholder("Type a custom answer…").
							Label("Other answer")
					}
				}
			})

			// 5. Right-aligned footer: Dismiss + Confirm
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.End).Gap(8).Children(func() {
				ui.Row(c.Key("clarify-dismiss-"+reqID)).
					MinWidth(84).
					MinHeight(40).
					Padding(0, 14).
					Center().
					Radius(theme.PillRadius).
					Background(p.SurfaceHover).
					Role(ui.RoleButton).
					Label("Dismiss").
					OnClick(dismissClarify).
					Children(func() {
						ui.Text(c, "Dismiss").FontSize(13).FontWeight(500).TextColor(p.TextMuted).SingleLine()
					})

				if step < len(questions)-1 {
					nextBtn := ui.Row(c.Key("clarify-step-next-"+reqID)).
						MinWidth(92).
						MinHeight(40).
						Padding(0, 18).
						Center().
						Radius(theme.PillRadius).
						Background(p.Accent).
						Role(ui.RoleButton).
						Label("Next question")
					if !canConfirm {
						nextBtn.Disabled(true).Opacity(0.45)
					}
					nextBtn.OnClick(func() {
						if canConfirm {
							mygo.Haptics.Selection()
							s.ClarifyStep[reqID] = step + 1
						}
					})
					nextBtn.Children(func() {
						ui.Text(c, "Next").FontSize(13).FontWeight(600).TextColor(p.AccentText).SingleLine()
					})
				} else {
					confirmBtn := ui.Row(c.Key("clarify-confirm-"+reqID)).
						MinWidth(96).
						MinHeight(40).
						Padding(0, 18).
						Center().
						Radius(theme.PillRadius).
						Background(p.Accent).
						Role(ui.RoleButton).
						Label("Confirm")
					if !canConfirm {
						confirmBtn.Disabled(true).Opacity(0.45)
					}
					confirmBtn.OnClick(confirmClarify)
					confirmBtn.Children(func() {
						ui.Text(c, "Confirm").FontSize(13).FontWeight(600).TextColor(p.AccentText).SingleLine()
					})
				}
			})
		})
}

func renderEnvTakeover(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, threadID string, req protocol.RuntimeRequest) {
	services := c.Services()
	title := nonEmpty(req.Title, "Credentials needed")
	envFile := nonEmpty(req.EnvFile, ".env")

	ui.Column(c.Key("env-card-"+req.ID)).
		FillWidth().
		Padding(14).
		Gap(10).
		Radius(16).
		Background(p.Surface).
		Border(1, p.Accent.Alpha(0.5)).
		Children(func() {
			ui.Column(c).FillWidth().Gap(3).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					ui.Text(c, title).FontSize(14).FontWeight(600).TextColor(p.Text)
					mobileTakeoverMinimizeButton(c, s, p, threadID, req.ID)
				})
				if req.Description != "" {
					ui.Text(c, req.Description).FontSize(13).TextColor(p.TextMuted)
				}
				ui.Text(c, fmt.Sprintf("Saved to git-ignored %s. Values are never exposed to the model.", envFile)).
					FontSize(12).
					TextColor(p.TextMuted)
			})

			for _, field := range req.EnvFields {
				f := field
				dKey := req.ID + ":" + f.Key
				valPtr := s.envDraftPtr(dKey, f.DefaultVal)
				revealed := s.EnvRevealed[dKey]

				ui.Column(c.Key("env-field-"+dKey)).FillWidth().Gap(4).Children(func() {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
						ui.Text(c, f.Key).FontSize(13).FontWeight(600).TextColor(p.Text)
						if f.URL != "" {
							urlStr := f.URL
							ui.Row(c.Key("env-url-"+dKey)).
								Padding(2, 6).
								Radius(6).
								Role(ui.RoleLink).
								Label("Get key " + urlStr).
								OnClick(func() {
									services.OpenURL(urlStr)
								}).
								Children(func() {
									ui.Text(c, urlStr).FontSize(11).TextColor(p.TextLink).MaxLines(1)
								})
						}
					})
					if f.Description != "" {
						ui.Text(c, f.Description).FontSize(12).TextColor(p.TextMuted)
					}

					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						in := ui.TextInput(c.Key("env-in-"+dKey), valPtr).
							Grow(1).
							Basis(0).
							MinHeight(44).
							Padding(10, 12).
							Radius(10).
							Background(p.Canvas).
							Border(1, p.Border).
							FontSize(14).
							Placeholder("Enter " + f.Key).
							Capitalize(ui.CapitalizeNone).
							Autocorrect(false).
							Label(f.Key)
						if !revealed {
							in.Password()
						}

						toggleText := "Show"
						if revealed {
							toggleText = "Hide"
						}
						ui.Row(c.Key("env-eye-"+dKey)).
							MinHeight(44).
							MinWidth(56).
							PaddingX(10).
							Center().
							Radius(10).
							Background(p.Canvas).
							Border(1, p.Border).
							Role(ui.RoleButton).
							Label(toggleText + " " + f.Key).
							OnClick(func() {
								s.EnvRevealed[dKey] = !s.EnvRevealed[dKey]
							}).
							Children(func() {
								ui.Text(c, toggleText).FontSize(12).FontWeight(500).TextColor(p.TextMuted)
							})
					})
				})
			}

			ui.Row(c).FillWidth().Gap(8).Children(func() {
				reqID := req.ID
				ui.Row(c.Key("env-save-"+reqID)).
					Grow(1).
					Basis(0).
					MinHeight(44).
					Center().
					Radius(10).
					Background(p.Accent).
					Role(ui.RoleButton).
					Label("Save secrets").
					OnClick(func() {
						mygo.Haptics.Success()
						vals := make(map[string]string, len(req.EnvFields))
						savedKeys := make([]string, 0, len(req.EnvFields))
						for _, f := range req.EnvFields {
							dKey := reqID + ":" + f.Key
							if vPtr := s.EnvDrafts[dKey]; vPtr != nil && *vPtr != "" {
								vals[f.Key] = *vPtr
								savedKeys = append(savedKeys, f.Key)
							}
							delete(s.EnvDrafts, dKey)
							delete(s.EnvRevealed, dKey)
						}
						scope := s.EnvScopes[reqID]
						if scope == "" {
							scope = protocol.EnvScopeProject
						}
						resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
							Decision:    "submit",
							EnvValues:   vals,
							EnvScope:    scope,
							SavedKeys:   savedKeys,
							EnvFilePath: req.EnvFile,
						})
					}).
					Children(func() {
						ui.Text(c, "Save secrets").FontSize(13).FontWeight(600).TextColor(p.AccentText)
					})

				ui.Row(c.Key("env-dismiss-"+reqID)).
					MinWidth(84).
					MinHeight(44).
					PaddingX(12).
					Center().
					Radius(10).
					Background(p.SurfaceHover).
					Border(1, p.Border).
					Role(ui.RoleButton).
					Label("Dismiss").
					OnClick(func() {
						for _, f := range req.EnvFields {
							dKey := reqID + ":" + f.Key
							delete(s.EnvDrafts, dKey)
							delete(s.EnvRevealed, dKey)
						}
						resolveMobileRequest(st, threadID, reqID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
							Decision: "later",
						})
					}).
					Children(func() {
						ui.Text(c, "Dismiss").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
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
	now := time.Now()
	reqs := st.ActiveRequests[threadID]
	for i := range reqs {
		if reqs[i].ID == reqID {
			reqs[i].Status = newStatus
			resCopy := res
			resCopy.EnvValues = nil // Never retain raw secret values in UI memory.
			reqs[i].Resolution = &resCopy
			reqs[i].ResolvedAt = &now
			break
		}
	}
	st.ActiveRequests[threadID] = reqs

	if th, ok := st.FindThread(threadID); ok {
		hasPending := len(st.PendingRequestsFor(threadID)) > 0
		th.NeedsAttention = hasPending
		if !hasPending {
			th.AttentionReason = ""
			if th.Status == protocol.ThreadStatusWaiting {
				if newStatus == protocol.RequestStatusDismissed && th.ActiveRunID == "" {
					th.Status = protocol.ThreadStatusIdle
				} else {
					th.Status = protocol.ThreadStatusWorking
				}
			}
		}
	}

	params := protocol.RequestResolveParams{
		ID:         reqID,
		Resolution: res,
	}
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.ResolveRequest(ctx, params)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Request failed", err.Error())
		}
	})
}

// --- Glitched Touch Composer ---

func renderTouchComposer(
	c *ui.Context,
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	threadID string,
	th *protocol.Thread,
	isWorking bool,
	bottomBarVisible bool,
) {
	_ = bottomBarVisible
	padBottom := float32(10)

	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain
	provID, modelID, effort, speed, perm, hostID, projID := activeComposerConfig(st, s, th)
	if isCaptain {
		perm = protocol.PermissionFullAccess
	}

	pl := st.PendingLaunch(threadID)
	isPending := pl != nil
	composerPlaceholder := "Message Glitched Nova…"
	if isPending {
		if pl.Failed {
			composerPlaceholder = "Setup failed — retry or dismiss above"
		} else {
			composerPlaceholder = "Setting up environment…"
		}
	}

	ui.Column(c.Key("mobile-composer-dock")).
		FillWidth().
		Padding(6, 12, padBottom, 12).
		Gap(6).
		Shrink(0).
		Children(func() {
			// 1-tap ghost prompt suggestion pill directly above the composer input card.
			if threadID != "" && !isPending && !isWorking && !s.Sending && strings.TrimSpace(s.DraftText) == "" {
				if suggestedText, _, ok := st.ActivePromptSuggestion(threadID); ok {
					renderMobilePromptSuggestionPill(c, st, s, p, threadID, suggestedText)
				}
			}

			// Floating Radius(20) frosted card with Glitched WorkingGlow.
			card := ui.Column(c.Key("mobile-composer-card")).
				FillWidth().
				Radius(20).
				Padding(10, 12, 10, 12).
				Gap(8)
			theme.Frosted(c, card, p)
			theme.WorkingGlow(c, card, isWorking && !isPending, 20, p.Accent)

			card.Children(func() {
				// Multiline text input
				ui.TextArea(c.Key("mobile-composer-input"), &s.DraftText).
					Bind(&s.ComposerHandle).
					FillWidth().
					MinHeight(44).
					MaxHeight(120).
					Padding(4, 2).
					Background(ui.Transparent).
					Border(0, ui.Transparent).
					FontSize(15).
					TextColor(p.Text).
					Placeholder(composerPlaceholder).
					Label("Message")

				// Bottom control strip: Model pill, optional Speed pill, Access pill, circular 36x36 Send/Stop button
				ui.Row(c.Key("mobile-composer-controls")).
					FillWidth().
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(8).
					Children(func() {
						ui.Row(c).AlignItems(ui.Center).Wrap().Gap(6).Grow(1).Basis(0).Children(func() {
							// Model & effort trigger pill
							modelLabel := shortModelLabel(st, hostID, modelID)
							if effort != "" {
								modelLabel += " · " + effortShortLabel(effort)
							}
							ui.Row(c.Key("mobile-model-pill")).
								MinHeight(36).
								Padding(6, 10).
								Gap(6).
								AlignItems(ui.Center).
								Radius(18).
								Background(p.SurfaceHover).
								Border(1, p.Border).
								Role(ui.RoleButton).
								Label("Model " + modelLabel).
								OnClick(func() {
									mygo.Haptics.Selection()
									s.ModelSheetOpen = true
								}).
								Children(func() {
									theme.ProviderTile(c, provID, 18)
									ui.Text(c, modelLabel).
										FontSize(12).
										FontWeight(500).
										TextColor(p.Text).
										MaxLines(1).
										SingleLine()
								})

							// Active electric lightning speed pill (Fast / Superfast)
							if speed == protocol.ModelSpeedFast || speed == protocol.ModelSpeedUltrafast {
								spLabel, spFG, spBG := speedModeVisuals(speed)
								ui.Box(c.Key("mobile-speed-pill-wrap")).Shrink(0).Children(func() {
									ui.Row(c.Key("mobile-speed-pill")).
										MinHeight(36).
										Padding(6, 10).
										Gap(5).
										AlignItems(ui.Center).
										Radius(18).
										Background(spBG).
										Border(1, spFG.Alpha(0.45)).
										Role(ui.RoleButton).
										Label("Speed " + spLabel).
										OnClick(func() {
											mygo.Haptics.Selection()
											s.ModelSheetOpen = true
										}).
										Children(func() {
											ui.Icon(c, theme.ZapSVG(true)).FontSize(13).TextColor(spFG)
											ui.Text(c, spLabel).
												FontSize(12).
												FontWeight(600).
												TextColor(spFG).
												SingleLine()
										})
									theme.ElectricBorder(c, string(speed), s.SpeedChangedAt, 18)
								})
							}

							// Access permission trigger pill (strictly 3 levels; hidden for Captains which always run Full access)
							if !isCaptain {
								accLabel, accIcon, accFG, accBG := accessModeVisuals(p, perm)
								ui.Row(c.Key("mobile-access-pill")).
									MinHeight(36).
									Padding(6, 10).
									Gap(5).
									AlignItems(ui.Center).
									Radius(18).
									Background(accBG).
									Border(1, accFG.Alpha(0.28)).
									Role(ui.RoleButton).
									Label("Access " + accLabel).
									OnClick(func() {
										mygo.Haptics.Selection()
										s.AccessSheetOpen = true
									}).
									Children(func() {
										if accIcon != nil {
											ui.Icon(c, accIcon).FontSize(13).TextColor(accFG)
										}
										ui.Text(c, accLabel).
											FontSize(12).
											FontWeight(600).
											TextColor(accFG).
											SingleLine()
									})
							}
						})

						// Circular 36x36 Radius(18) Send / Stop button
						if isWorking && !isPending {
							stopBtn := ui.Row(c.Key("mobile-stop-btn")).
								Size(36, 36).
								Center().
								Radius(18).
								Background(p.Red).
								Role(ui.RoleButton).
								Label("Stop run").
								OnClick(func() {
									mygo.Haptics.Medium()
									stopMobileThread(st, threadID)
								})
							stopBtn.Draw(func(pt *ui.Painter, r ui.Rect) {
								sq := ui.Rect{X: r.X + 12, Y: r.Y + 12, W: 12, H: 12}
								pt.Fill(sq, ui.Hex("#ffffff"), 2.5)
							})
						} else {
							canSend := !isPending && strings.TrimSpace(s.DraftText) != "" && !s.Sending
							sendBG := p.Accent
							if !canSend {
								sendBG = p.BorderStrong
							}
							sendBtn := ui.Row(c.Key("mobile-send-btn")).
								Size(36, 36).
								Center().
								Radius(18).
								Background(sendBG).
								Role(ui.RoleButton).
								Label("Send message").
								Disabled(!canSend).
								OnClick(func() {
									if canSend {
										mygo.Haptics.Light()
										sendMobileMessage(st, s, threadID, provID, modelID, effort, speed, perm, hostID, projID)
									}
								})
							sendBtn.Draw(func(pt *ui.Painter, r ui.Rect) {
								cx, cy := r.X+r.W/2, r.Y+r.H/2
								var path ui.Path
								path.MoveTo(cx, cy+6).LineTo(cx, cy-6)
								path.MoveTo(cx-5, cy-1).LineTo(cx, cy-6).LineTo(cx+5, cy-1)
								pt.StrokePath(&path, 2, ui.Hex("#ffffff"))
							})
						}
					})
			})

			// Subtle host & project bar below composer -> opens Project & Host Sheet
			hostName := st.HostDisplayName(hostID)
			projName := projectNameByID(st, projID)
			ctxText := hostName
			if projName != "" {
				ctxText = hostName + " · " + projName
			} else {
				ctxText = hostName + " · Scratch workspace"
			}
			ui.Row(c.Key("mobile-project-host-bar")).
				FillWidth().
				MinHeight(32).
				Padding(4, 10).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Radius(10).
				Role(ui.RoleButton).
				Label("Project and host " + ctxText).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.ProjectSheetOpen = true
				}).
				Children(func() {
					ui.Text(c, ctxText).FontSize(12).TextColor(p.TextMuted).MaxLines(1).SingleLine()
					ui.Text(c, "Change ›").FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine()
				})
		})
}

func renderMobilePromptSuggestionPill(
	c *ui.Context,
	st *state.AppState,
	s *Shell,
	p theme.Palette,
	threadID string,
	suggestedText string,
) {
	pill := ui.Row(c.Key("mobile-prompt-suggestion-" + threadID)).
		FillWidth().
		MinHeight(44).
		Radius(16).
		AlignItems(ui.Center).
		Shrink(0)
	theme.Frosted(c, pill, p)
	pill.Border(1, p.Accent.Alpha(0.32))

	pill.Children(func() {
		ui.Row(c.Key("mobile-prompt-suggestion-accept-"+threadID)).
			Grow(1).
			Basis(0).
			MinHeight(44).
			Padding(8, 6, 8, 12).
			Gap(8).
			AlignItems(ui.Center).
			Role(ui.RoleButton).
			Label("Use suggested prompt: " + suggestedText).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.DraftText = suggestedText
				s.ComposerHandle.Focus(c)
			}).
			Children(func() {
				theme.Icon(c, "sparkles", 14, p.AccentInk).Shrink(0)
				ui.Column(c).Grow(1).Basis(0).Children(func() {
					ui.Text(c, suggestedText).
						FontSize(13.5).
						FontWeight(500).
						TextColor(p.Text).
						MaxLines(2)
				})
			})

		ui.Row(c.Key("mobile-prompt-suggestion-dismiss-"+threadID)).
			Size(44, 44).
			Center().
			Radius(16).
			Shrink(0).
			Role(ui.RoleButton).
			Label("Dismiss suggested prompt").
			OnClick(func() {
				mygo.Haptics.Selection()
				st.DismissPromptSuggestion(threadID)
			}).
			Children(func() {
				theme.Icon(c, "xmark", 12, p.TextMuted)
			})
	})
}

type mobileThreadLaunchSnapshot struct {
	Params          protocol.ThreadCreateParams
	Prompt          string
	Title           string
	ProjectName     string
	IsCloud         bool
	CloudProviderID protocol.SandboxProviderID
	SelectedProj    protocol.Project
	HasSelectedProj bool
	CloudRepoURL    string
}

func runMobileThreadLaunch(st *state.AppState, s *Shell, pendingID string, snap mobileThreadLaunchSnapshot) {
	if st == nil || st.Backend == nil || s == nil {
		return
	}
	now := time.Now()
	params := snap.Params
	params.LaunchID = pendingID

	var steps []state.LaunchStep
	switch {
	case snap.IsCloud:
		steps = append(steps, state.LaunchStep{
			Key:       "sandbox",
			Label:     "Setting up " + state.SandboxProviderShortName(snap.CloudProviderID) + " sandbox",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
		if snap.HasSelectedProj && snap.CloudRepoURL != "" {
			cloneLabel := "Cloning repository"
			if snap.ProjectName != "" {
				cloneLabel = "Cloning " + snap.ProjectName
			}
			steps = append(steps, state.LaunchStep{
				Key:    "clone_repo",
				Label:  cloneLabel,
				Status: state.LaunchStepPending,
			})
		}
		steps = append(steps, state.LaunchStep{
			Key:    "create_thread",
			Label:  "Starting thread",
			Status: state.LaunchStepPending,
		})
	case params.WorktreeMode == "worktree":
		steps = append(steps,
			state.LaunchStep{
				Key:       "create_worktree",
				Label:     "Creating git worktree",
				Detail:    params.BaseBranch,
				Status:    state.LaunchStepRunning,
				StartedAt: now,
			},
			state.LaunchStep{
				Key:    "create_thread",
				Label:  "Starting thread",
				Status: state.LaunchStepPending,
			},
		)
	default:
		steps = append(steps, state.LaunchStep{
			Key:       "create_thread",
			Label:     "Starting thread",
			Status:    state.LaunchStepRunning,
			StartedAt: now,
		})
	}

	pl := &state.PendingLaunch{
		ID:            pendingID,
		Kind:          protocol.ThreadKindThread,
		Title:         snap.Title,
		HostID:        params.HostID,
		HostLabel:     st.HostDisplayName(params.HostID),
		ProjectID:     params.ProjectID,
		ProjectName:   snap.ProjectName,
		WorktreeMode:  params.WorktreeMode,
		Branch:        params.BaseBranch,
		ProviderID:    params.ProviderID,
		ModelID:       params.ModelID,
		InitialPrompt: snap.Prompt,
		StartedAt:     now,
		Steps:         steps,
		RetryFn: func() {
			runMobileThreadLaunch(st, s, pendingID, snap)
		},
	}
	st.StartPendingLaunch(pl)
	s.openThread(st, pendingID)

	timeout := 15 * time.Second
	if snap.IsCloud {
		timeout = state.SandboxProvisionTimeout
	}

	reportStep := func(stepKey, label, detail, phase, errMsg string) {
		st.Dispatch(func() {
			st.ApplySetupProgress(pendingID, stepKey, label, detail, phase, errMsg)
		})
	}

	var (
		created       protocol.Thread
		createdSB     protocol.SandboxCreateResult
		createdHostID string
		hasCreatedSB  bool
		remoteProj    protocol.Project
		hasRemoteProj bool
	)
	runBackendWithTimeout(st, timeout, func(ctx context.Context) error {
		if snap.IsCloud {
			reportStep("sandbox", "", "Provisioning sandbox environment", "running", "")
			sbRes, targetHostID, err := state.EnsureCloudSandboxWithLaunchID(ctx, st.Backend, snap.CloudProviderID, snap.Prompt, snap.CloudRepoURL, pendingID)
			if err != nil {
				return err
			}
			createdSB = sbRes
			createdHostID = targetHostID
			hasCreatedSB = true
			params.HostID = targetHostID
			reportStep("sandbox", "", "Sandbox ready", "done", "")
			if snap.HasSelectedProj && snap.CloudRepoURL != "" {
				reportStep("clone_repo", "", snap.CloudRepoURL, "running", "")
				if rp, ok := state.PrepareCloudSandboxProjectWithLaunchID(ctx, st.Backend, targetHostID, snap.SelectedProj, snap.CloudRepoURL, "", pendingID); ok {
					remoteProj = rp
					hasRemoteProj = true
					params.ProjectID = rp.ID
					params.WorktreeMode = "checkout"
					if rp.DefaultBranch != "" {
						params.BaseBranch = rp.DefaultBranch
					}
					reportStep("clone_repo", "", rp.RootPath, "done", "")
				} else {
					params.ProjectID = ""
					params.WorktreeMode = "scratch"
					reportStep("clone_repo", "", "Continuing in scratch workspace", "done", "")
				}
			} else {
				params.ProjectID = ""
				params.WorktreeMode = "scratch"
			}
			reportStep("create_thread", "", "", "running", "")
		} else if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", params.BaseBranch, "running", "")
		} else {
			reportStep("create_thread", "", "", "running", "")
		}

		var err error
		created, err = st.Backend.CreateThread(ctx, params)
		if err != nil || strings.TrimSpace(created.ID) == "" {
			if hasCreatedSB {
				state.CleanupCloudSandbox(ctx, st.Backend, snap.CloudProviderID, createdSB, createdHostID)
				hasCreatedSB = false
				hasRemoteProj = false
			}
			if err != nil {
				return err
			}
			return errors.New("daemon returned an empty thread ID")
		}
		if params.WorktreeMode == "worktree" {
			reportStep("create_worktree", "", created.Branch, "done", "")
		}
		reportStep("create_thread", "", "", "done", "")
		return nil
	}, func(err error) {
		if err != nil {
			st.FailPendingLaunch(pendingID, err.Error())
			st.PushToast(state.ToastError, "Could not start thread", err.Error())
			return
		}
		if created.ID == "" {
			msg := "daemon returned an empty thread ID"
			st.FailPendingLaunch(pendingID, msg)
			st.PushToast(state.ToastError, "Could not start thread", msg)
			return
		}
		if hasCreatedSB {
			st.ApplyCreatedSandbox(createdSB)
		}
		if hasRemoteProj {
			st.UpsertProject(remoteProj)
		}
		st.CompletePendingLaunch(pendingID, created)
		if s.ActiveThreadID == pendingID {
			s.ActiveThreadID = created.ID
		}
		if s.LastThreadID == pendingID {
			s.LastThreadID = created.ID
		}
		s.ComposingNew = false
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
) {
	text := strings.TrimSpace(s.DraftText)
	if text == "" || st == nil || st.Backend == nil || s.Sending || state.IsPendingLaunchID(threadID) {
		return
	}
	s.DraftText = ""

	if threadID == "" {
		// Create new thread immediately with a live PendingLaunch chat view.
		title := text
		if len(title) > 56 {
			title = title[:56] + "…"
		}
		params := protocol.ThreadCreateParams{
			HostID:         st.NormalizeLaunchHostID(hostID),
			ProjectID:      projectID,
			ProviderID:     providerID,
			ModelID:        modelID,
			Effort:         effort,
			Speed:          speed,
			PermissionMode: perm,
			InitialPrompt:  text,
		}
		cloudProviderID, isCloud := state.ParseCloudProviderHostID(params.HostID)
		var (
			selectedProj    protocol.Project
			hasSelectedProj bool
			cloudRepoURL    string
			projName        string
		)
		if projectID != "" {
			for _, pr := range st.Projects {
				if pr.ID == projectID {
					selectedProj = pr
					hasSelectedProj = true
					projName = strings.TrimSpace(pr.Name)
					if isCloud {
						cloudRepoURL = state.ProjectCloneURL(pr)
					}
					break
				}
			}
		}
		snap := mobileThreadLaunchSnapshot{
			Params:          params,
			Prompt:          text,
			Title:           title,
			ProjectName:     projName,
			IsCloud:         isCloud,
			CloudProviderID: cloudProviderID,
			SelectedProj:    selectedProj,
			HasSelectedProj: hasSelectedProj,
			CloudRepoURL:    cloudRepoURL,
		}
		pendingID := st.NextPendingLaunchID()
		runMobileThreadLaunch(st, s, pendingID, snap)
		return
	}
	s.Sending = true

	// Optimistically append user message to active thread timeline.
	now := time.Now()
	st.ActiveMessages[threadID] = append(st.ActiveMessages[threadID], protocol.Message{
		ID:        fmt.Sprintf("local-u-%d", now.UnixNano()),
		ThreadID:  threadID,
		Role:      protocol.RoleUser,
		Status:    "complete",
		Text:      text,
		CreatedAt: now,
		UpdatedAt: now,
	})

	params := protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           text,
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         effort,
		Speed:          speed,
		PermissionMode: perm,
	}
	var res protocol.MessageSendResult
	runBackend(st, func(ctx context.Context) error {
		var err error
		res, err = st.Backend.SendMessage(ctx, params)
		return err
	}, func(err error) {
		s.Sending = false
		if err != nil {
			s.DraftText = text
			st.PushToast(state.ToastError, "Send failed", err.Error())
			return
		}
		if res.Run != nil {
			if th, ok := st.FindThread(threadID); ok {
				th.Status = protocol.ThreadStatusWorking
				th.ActiveRunID = res.Run.ID
			}
		}
	})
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
		if th, ok := st.FindThread(threadID); ok {
			th.Status = protocol.ThreadStatusIdle
			th.ActiveRunID = ""
		}
	})
}

// --- Model & Effort Bottom Sheet ---

func renderModelSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.ModelSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.62, 0.9},
		Background: &bg,
		Label:      "Model and effort",
	}, func() {
		threadID := s.currentChatThreadID(st)
		var th *protocol.Thread
		if threadID != "" {
			if found, ok := st.FindThread(threadID); ok {
				th = found
			}
		}
		curProv, curModel, curEffort, curSpeed, _, hostID, _ := activeComposerConfig(st, s, th)

		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(14).Children(func() {
			ui.Text(c, "Model & effort").FontSize(18).FontWeight(600).TextColor(p.Text)

			// Effort selector
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Text(c, "Reasoning effort").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
				efforts := []struct {
					val   protocol.ReasoningEffort
					label string
				}{
					{protocol.EffortLow, "Low"},
					{protocol.EffortMedium, "Medium"},
					{protocol.EffortHigh, "High"},
					{protocol.EffortMax, "Max"},
				}
				selIdx := 1
				for i, ef := range efforts {
					if ef.val == curEffort {
						selIdx = i
					}
				}
				labels := []string{"Low", "Medium", "High", "Max"}
				renderSegmentedControl(c, "mobile-effort-seg", p, selIdx, labels, func(idx int) {
					chosen := efforts[idx].val
					s.DraftEffort = chosen
					if th != nil {
						th.Effort = chosen
						persistThreadUpdate(st, protocol.ThreadUpdateParams{ID: th.ID, Effort: &chosen})
					}
				})
			})

			// Fast & Superfast speed selector (shown ONLY when selected model supports them)
			if curMod, ok := findMobileModelInfo(st, hostID, curProv, curModel); ok && modelHasAnySpeed(curMod) {
				hasFast := slices.Contains(curMod.Speeds, protocol.ModelSpeedFast)
				hasUltra := slices.Contains(curMod.Speeds, protocol.ModelSpeedUltrafast)
				ui.Column(c.Key("mobile-speed-section")).FillWidth().Gap(6).Children(func() {
					ui.Text(c, "Speed").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
					ui.Row(c.Key("mobile-speed-toggles")).FillWidth().Gap(8).Children(func() {
						renderSpeedChoiceButton(c, p, s, st, th, curSpeed, protocol.ModelSpeedStandard, "Standard")
						if hasFast {
							renderSpeedChoiceButton(c, p, s, st, th, curSpeed, protocol.ModelSpeedFast, "Fast")
						}
						if hasUltra {
							renderSpeedChoiceButton(c, p, s, st, th, curSpeed, protocol.ModelSpeedUltrafast, "Superfast")
						}
					})
				})
			}

			// Provider filter row (Anthropic, OpenAI, Google)
			provs := availableProviders(st, hostID)
			ui.Row(c.Key("mobile-model-prov-tabs")).FillWidth().Gap(6).Wrap().Children(func() {
				renderProviderFilterPill(c, p, s, "", "All")
				for _, pr := range provs {
					renderProviderFilterPill(c, p, s, pr.ID, theme.LabName(pr.ID))
				}
			})

			// Scrollable models list
			models := availableModels(st, hostID, s.ModelProviderFilter)
			ui.Scroll(c.Key("mobile-models-scroll")).Grow(1).Basis(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Dividers(0.5, p.Border).Children(func() {
					for _, m := range models {
						mod := m
						selected := mod.ID == curModel && (curProv == "" || mod.ProviderID == curProv)
						row := umobile.ListRow(c.Key("mod-"+mod.ProviderID+"-"+mod.ID), umobile.RowOptions{
							Title:    nonEmpty(mod.Name, mod.ID),
							Subtitle: mobileModelRowSubtitle(st, hostID, mod),
							Leading: func() {
								theme.ProviderTile(c, mod.ProviderID, 24)
							},
							Trailing: func() {
								if selected {
									ui.Text(c, "✓").FontSize(16).FontWeight(700).TextColor(p.Accent)
								}
							},
						})
						if row.Clicked() {
							mygo.Haptics.Selection()
							s.DraftProviderID = mod.ProviderID
							s.DraftModelID = mod.ID
							nextSpeed := s.DraftSpeed
							if nextSpeed != protocol.ModelSpeedStandard && !modelSupportsSpeed(mod, nextSpeed) {
								nextSpeed = protocol.ModelSpeedStandard
								s.DraftSpeed = nextSpeed
							}
							if th != nil {
								th.ProviderID = mod.ProviderID
								th.ModelID = mod.ID
								th.Speed = nextSpeed
								pID, mID, sp := mod.ProviderID, mod.ID, nextSpeed
								persistThreadUpdate(st, protocol.ThreadUpdateParams{
									ID:         th.ID,
									ProviderID: &pID,
									ModelID:    &mID,
									Speed:      &sp,
								})
							}
							s.ModelSheetOpen = false
						}
					}
				})
			})
		})
	})
}

func renderSpeedChoiceButton(
	c *ui.Context,
	p theme.Palette,
	s *Shell,
	st *state.AppState,
	th *protocol.Thread,
	curSpeed, speed protocol.ModelSpeed,
	label string,
) {
	active := curSpeed == speed
	_, spFG, spBG := speedModeVisuals(speed)
	if speed == protocol.ModelSpeedStandard {
		spFG = p.Text
		spBG = p.SurfaceHover
	}
	now := c.Now()
	ui.Box(c.Key("speed-opt-wrap-"+label)).Grow(1).Basis(0).Children(func() {
		btn := ui.Row(c.Key("speed-opt-"+label)).
			FillWidth().
			MinHeight(42).
			Padding(8, 10).
			Gap(5).
			Center().
			Radius(10).
			Role(ui.RoleButton).
			Label(label).
			Checked(active).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.DraftSpeed = speed
				s.SpeedChangedAt = now
				if th != nil {
					th.Speed = speed
					sp := speed
					persistThreadUpdate(st, protocol.ThreadUpdateParams{ID: th.ID, Speed: &sp})
				}
			})
		if active {
			btn.Background(spBG).Border(1, spFG.Alpha(0.65))
		} else {
			btn.Background(p.Canvas).Border(1, p.Border)
		}
		btn.Children(func() {
			if speed != protocol.ModelSpeedStandard {
				iconCol := p.TextMuted
				if active {
					iconCol = spFG
				}
				ui.Icon(c, theme.ZapSVG(active)).FontSize(14).TextColor(iconCol)
			}
			txtCol := p.TextMuted
			if active {
				txtCol = spFG
			}
			ui.Text(c, label).FontSize(13).FontWeight(600).TextColor(txtCol).SingleLine()
		})
		if active && speed != protocol.ModelSpeedStandard {
			theme.ElectricBorder(c, string(speed), s.SpeedChangedAt, 10)
		}
	})
}

func renderProviderFilterPill(c *ui.Context, p theme.Palette, s *Shell, provID, label string) {
	active := s.ModelProviderFilter == provID
	pill := ui.Row(c.Key("prov-filter-"+provID)).
		MinHeight(36).
		Padding(6, 12).
		Gap(6).
		AlignItems(ui.Center).
		Radius(18).
		Role(ui.RoleTab).
		Label(label).
		Checked(active).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.ModelProviderFilter = provID
		})
	if active {
		pill.Background(p.AccentSoft).Border(1, p.Accent)
	} else {
		pill.Background(p.Canvas).Border(1, p.Border)
	}
	pill.Children(func() {
		if provID != "" {
			theme.ProviderTile(c, provID, 16)
		}
		col := p.TextMuted
		if active {
			col = p.AccentInk
		}
		ui.Text(c, label).FontSize(12).FontWeight(500).TextColor(col).SingleLine()
	})
}

// --- Access Permission Bottom Sheet ---

func renderAccessSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.AccessSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.5},
		Background: &bg,
		Label:      "Access mode",
	}, func() {
		threadID := s.currentChatThreadID(st)
		var th *protocol.Thread
		if threadID != "" {
			if found, ok := st.FindThread(threadID); ok {
				th = found
			}
		}
		_, _, _, _, curPerm, _, _ := activeComposerConfig(st, s, th)

		options := []struct {
			mode protocol.PermissionMode
			name string
			desc string
		}{
			{protocol.PermissionSupervised, "Ask for approval", "Ask before editing files or running shell commands"},
			{protocol.PermissionAutoEdit, "Approve for me", "Edit files automatically; ask before shell commands"},
			{protocol.PermissionFullAccess, "Full access", "Run commands and edit files without asking"},
		}

		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(10).Children(func() {
			ui.Text(c, "Access mode").FontSize(18).FontWeight(600).TextColor(p.Text)
			ui.Column(c).FillWidth().Dividers(0.5, p.Border).Children(func() {
				for _, opt := range options {
					o := opt
					selected := curPerm == o.mode
					_, icon, fg, _ := accessModeVisuals(p, o.mode)
					row := umobile.ListRow(c.Key("access-"+string(o.mode)), umobile.RowOptions{
						Title:    o.name,
						Subtitle: o.desc,
						Leading: func() {
							if icon != nil {
								ui.Icon(c, icon).FontSize(18).TextColor(fg)
							} else {
								ui.Box(c).Size(10, 10).Radius(5).Background(fg).Shrink(0)
							}
						},
						Trailing: func() {
							if selected {
								ui.Text(c, "✓").FontSize(16).FontWeight(700).TextColor(p.Accent)
							}
						},
					})
					if row.Clicked() {
						mygo.Haptics.Selection()
						s.DraftPermission = o.mode
						if th != nil {
							th.PermissionMode = o.mode
							pm := o.mode
							persistThreadUpdate(st, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &pm})
						}
						s.AccessSheetOpen = false
					}
				}
			})
		})
	})
}

// --- Project & Host Bottom Sheet ---

var mobileLockSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><rect x="3.5" y="7" width="9" height="6.5" rx="1.5"/><path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2"/></svg>`))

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

func renderProjectHostSheet(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	bg := p.Surface
	umobile.Sheet(c, &s.ProjectSheetOpen, umobile.SheetOptions{
		Detents:    []float32{0.92},
		Background: &bg,
		Label:      "Project and host",
	}, func() {
		threadID := s.currentChatThreadID(st)
		var th *protocol.Thread
		if threadID != "" {
			if found, ok := st.FindThread(threadID); ok {
				th = found
			}
		}
		_, _, _, _, _, curHostID, curProjID := activeComposerConfig(st, s, th)
		if th == nil && s.DraftHostID != "" {
			s.DraftHostID = st.NormalizeLaunchHostID(s.DraftHostID)
			curHostID = s.DraftHostID
		}

		ui.Column(c).Fill().Padding(6, 16, 16, 16).Gap(12).Children(func() {
			ui.Text(c, "Project & host").FontSize(18).FontWeight(600).TextColor(p.Text)

			// Host selector pills
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Text(c, "Target host").FontSize(13).FontWeight(500).TextColor(p.TextMuted)
				ui.Row(c.Key("mobile-host-pills")).FillWidth().Wrap().Gap(8).Children(func() {
					renderHostChoicePill(c, st, p, s, "", st.ActiveHubLabel(), curHostID == "" || curHostID == "local")
					if th == nil {
						for _, sp := range st.ConfiguredSandboxProviders() {
							cloudID := state.CloudProviderHostID(sp.ID)
							lbl := st.HostDisplayName(cloudID)
							renderHostChoicePill(c, st, p, s, cloudID, lbl, curHostID == cloudID)
						}
					}
					for _, h := range st.Hosts {
						if h.IsLocal || h.Kind == protocol.HostKindLocal || h.Kind == protocol.HostKindSandbox {
							continue
						}
						renderHostChoicePill(c, st, p, s, h.ID, nonEmpty(h.Name, h.ID), curHostID == h.ID)
					}
				})
			})

			if s.ProjectSheetMode < 0 || s.ProjectSheetMode > 3 {
				s.ProjectSheetMode = 0
			}

			// Mode toggle: Projects | GitHub | Browse | Clone URL
			renderSegmentedControl(c, "mobile-proj-mode", p, s.ProjectSheetMode, []string{"Projects", "GitHub", "Browse", "Clone URL"}, func(idx int) {
				s.ProjectSheetMode = idx
				s.ProjectActionStatus = ""
				s.ProjectActionIsErr = false
			})

			switch s.ProjectSheetMode {
			case 0:
				renderProjectListTab(c, st, s, p, th, curHostID, curProjID)
			case 1:
				renderProjectGitHubTab(c, st, s, p, th, curHostID)
			case 2:
				renderProjectBrowseTab(c, st, s, p, th, curHostID)
			case 3:
				renderProjectCloneURLTab(c, st, s, p, th, curHostID)
			}
		})
	})
}

func renderProjectListTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th *protocol.Thread, curHostID, curProjID string) {
	projects := st.ProjectsForHost(curHostID)
	ui.Scroll(c.Key("mobile-proj-list")).Grow(1).Basis(0).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Dividers(0.5, p.Border).Children(func() {
			if umobile.ListRow(c.Key("proj-scratch"), umobile.RowOptions{
				Title:    "Scratch workspace",
				Subtitle: "Run without attaching a project directory",
				Trailing: func() {
					if curProjID == "" {
						ui.Text(c, "✓").FontSize(16).FontWeight(700).TextColor(p.Accent)
					}
				},
			}).Clicked() {
				mygo.Haptics.Selection()
				s.DraftProjectID = ""
				s.ProjectSheetOpen = false
			}
			for _, proj := range projects {
				pr := proj
				selected := pr.ID == curProjID
				subtitle := firstNonEmptyStr(pr.RootPath, state.ProjectCloneURL(pr), pr.RepoIdentity)
				if umobile.ListRow(c.Key("proj-"+pr.ID), umobile.RowOptions{
					Title:    firstNonEmptyStr(pr.Name, pr.RootPath, pr.RepoIdentity),
					Subtitle: subtitle,
					Trailing: func() {
						if selected {
							ui.Text(c, "✓").FontSize(16).FontWeight(700).TextColor(p.Accent)
						}
					},
				}).Clicked() {
					mygo.Haptics.Selection()
					selectProjectFromSheet(st, s, th, pr)
				}
			}
		})
	})
}

func renderProjectGitHubTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)
	ghHostID := projectRPCHostID(st, curHostID)

	if s.ProjectSheetOpen && (!s.ProjectGHLoaded || s.ProjectGHHostID != ghHostID) && !s.ProjectGHLoading {
		searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.ProjectGHQuery))
	}

	ui.Column(c.Key("mobile-gh-tab")).Grow(1).Basis(0).FillWidth().Gap(10).Children(func() {
		// Search bar row
		ui.Row(c.Key("mobile-gh-search-row")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("mobile-gh-search-in"), &s.ProjectGHQuery).
				Grow(1).
				Basis(0).
				MinHeight(48).
				Padding(12, 14).
				Radius(12).
				Background(p.Canvas).
				Border(1, p.Border).
				FontSize(15).
				Placeholder("Search GitHub or owner/repo…").
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				Label("Search GitHub repositories").
				OnSubmit(func() {
					searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.ProjectGHQuery))
				})

			searchLbl := "Search"
			if s.ProjectGHLoading {
				searchLbl = "…"
			}
			ui.Row(c.Key("mobile-gh-search-btn")).
				MinHeight(48).
				Padding(0, 14).
				Center().
				Radius(12).
				Background(p.Accent).
				Role(ui.RoleButton).
				Label("Search").
				Disabled(s.ProjectGHLoading).
				OnClick(func() {
					mygo.Haptics.Selection()
					searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.ProjectGHQuery))
				}).
				Children(func() {
					ui.Text(c, searchLbl).FontSize(14).FontWeight(600).TextColor(p.AccentText).SingleLine()
				})
		})

		if s.ProjectGHLoaded && s.ProjectGHAuthenticated && s.ProjectGHAccount != "" {
			ui.Text(c, "Signed in as @"+s.ProjectGHAccount).FontSize(12).TextColor(p.TextMuted)
		}

		if !isCloud {
			ui.TextInput(c.Key("mobile-gh-basedir-in"), &s.ProjectGHCloneBaseDir).
				FillWidth().
				MinHeight(48).
				Padding(12, 14).
				Radius(12).
				Background(p.Canvas).
				Border(1, p.Border).
				FontSize(14).
				Placeholder(cloneBaseDirPlaceholder(st)).
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				Label("Clone folder (optional)")
		}

		renderProjectActionStatus(c, s, p)

		ui.Scroll(c.Key("mobile-gh-list")).TrackScroll(&s.ProjectGHScroll).Grow(1).Basis(0).FillWidth().Children(func() {
			ui.Column(c).FillWidth().Gap(8).Children(func() {
				if s.ProjectGHLoading {
					ui.Text(c, "Searching GitHub repositories…").FontSize(13).TextColor(p.TextMuted)
					return
				}
				if s.ProjectGHLoaded && (!s.ProjectGHAvailable || !s.ProjectGHAuthenticated) {
					hint := nonEmpty(s.ProjectGHError, "GitHub CLI (gh) is not signed in on this host. Run gh auth login or paste a Git URL.")
					ui.Column(c.Key("mobile-gh-unauth-card")).
						FillWidth().
						Padding(14).
						Gap(10).
						Radius(12).
						Background(p.Canvas).
						Border(1, p.Border).
						Children(func() {
							ui.Text(c, "GitHub CLI not connected").FontSize(15).FontWeight(600).TextColor(p.Text)
							ui.Text(c, hint).FontSize(13).TextColor(p.TextMuted)
							ui.Row(c.Key("mobile-gh-jump-clone")).
								FillWidth().
								MinHeight(48).
								Center().
								Radius(12).
								Background(p.Accent).
								Role(ui.RoleButton).
								Label("Use Clone URL").
								OnClick(func() {
									mygo.Haptics.Selection()
									s.ProjectSheetMode = 3
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
								}).
								Children(func() {
									ui.Text(c, "Use Clone URL").FontSize(14).FontWeight(600).TextColor(p.AccentText)
								})
						})
					return
				}
				if s.ProjectGHError != "" {
					ui.Column(c.Key("mobile-gh-err-card")).
						FillWidth().
						Padding(14).
						Gap(10).
						Radius(12).
						Background(p.Canvas).
						Border(1, p.Border).
						Children(func() {
							ui.Text(c, s.ProjectGHError).FontSize(13).TextColor(p.Red)
							ui.Row(c.Key("mobile-gh-retry-btn")).
								FillWidth().
								MinHeight(48).
								Center().
								Radius(12).
								Background(p.AccentSoft).
								Border(1, p.Accent).
								Role(ui.RoleButton).
								Label("Retry search").
								OnClick(func() {
									mygo.Haptics.Selection()
									searchGitHubRepos(st, s, ghHostID, strings.TrimSpace(s.ProjectGHQuery))
								}).
								Children(func() {
									ui.Text(c, "Retry").FontSize(14).FontWeight(600).TextColor(p.AccentInk)
								})
						})
					return
				}
				if len(s.ProjectGHRepos) == 0 {
					ui.Text(c, "No matching GitHub repositories.").FontSize(13).TextColor(p.TextMuted)
					return
				}
				for _, r := range s.ProjectGHRepos {
					repo := r
					dupProj, isAdded := findDuplicateProjectForGitHubRepo(st, curHostID, repo)
					actionText := "Clone"
					if isAdded {
						actionText = "Added"
					} else if isCloud {
						actionText = "Add"
					}
					rowLabel := actionText + " " + nonEmpty(repo.FullName, repo.Name)
					ui.Row(c.Key("gh-repo-"+nonEmpty(repo.FullName, repo.Name))).
						FillWidth().
						MinHeight(60).
						Padding(10, 12).
						Gap(10).
						AlignItems(ui.Center).
						Radius(12).
						Background(p.Canvas).
						Border(1, p.Border).
						Role(ui.RoleButton).
						Label(rowLabel).
						Disabled(s.ProjectActionBusy).
						OnClick(func() {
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
						}).
						Children(func() {
							ui.Column(c).Grow(1).Basis(0).Gap(3).Children(func() {
								ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Text(c, nonEmpty(repo.FullName, repo.Name)).
										FontSize(14).
										FontWeight(600).
										TextColor(p.Text).
										MaxLines(1).
										SingleLine()
									if repo.Private {
										ui.Row(c).
											Padding(2, 6).
											Gap(3).
											AlignItems(ui.Center).
											Radius(999).
											Background(p.Surface).
											Border(1, p.Border).
											Shrink(0).
											Children(func() {
												ui.Icon(c, mobileLockSVG).Size(11, 11).TextColor(p.TextMuted)
												ui.Text(c, "Private").FontSize(11).FontWeight(500).TextColor(p.TextMuted).SingleLine()
											})
									}
								})
								if desc := strings.TrimSpace(repo.Description); desc != "" {
									ui.Text(c, desc).FontSize(12).TextColor(p.TextMuted).MaxLines(2)
								}
								if repo.Language != "" || repo.Stars > 0 {
									ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
										if repo.Language != "" {
											ui.Text(c, repo.Language).FontSize(11).FontWeight(500).TextColor(p.TextMuted).SingleLine()
										}
										if repo.Stars > 0 {
											ui.Text(c, "★ "+formatStarCount(repo.Stars)).FontSize(11).TextColor(p.TextMuted).SingleLine()
										}
									})
								}
							})

							pillBg := p.Accent
							pillFg := p.AccentText
							if isAdded {
								pillBg = p.AccentSoft
								pillFg = p.Green
							}
							ui.Row(c).
								MinHeight(34).
								Padding(0, 12).
								Center().
								Radius(999).
								Background(pillBg).
								Shrink(0).
								Children(func() {
									ui.Text(c, actionText).FontSize(12).FontWeight(600).TextColor(pillFg).SingleLine()
								})
						})
				}
			})
		})
	})
}

func renderProjectBrowseTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th *protocol.Thread, curHostID string) {
	if pid, ok := state.ParseCloudProviderHostID(curHostID); ok {
		hintTitle := "Cloud sandboxes clone repositories on launch"
		hintBody := "Select a repository from GitHub or paste a Git URL to attach it to Cloud."
		if state.SandboxProviderIsLocal(pid) {
			hintTitle = "Docker sandboxes clone repositories on launch"
			hintBody = "Select a repository from GitHub or paste a Git URL to attach it to Docker."
		}
		ui.Column(c.Key("mobile-browse-cloud-hint")).
			FillWidth().
			Padding(14).
			Gap(10).
			Radius(12).
			Background(p.Canvas).
			Border(1, p.Border).
			Children(func() {
				ui.Text(c, hintTitle).FontSize(15).FontWeight(600).TextColor(p.Text)
				ui.Text(c, hintBody).FontSize(13).TextColor(p.TextMuted)
				ui.Row(c).FillWidth().Gap(8).Children(func() {
					ui.Row(c.Key("mobile-cloud-to-gh")).
						Grow(1).
						Basis(0).
						MinHeight(48).
						Center().
						Radius(12).
						Background(p.Accent).
						Role(ui.RoleButton).
						Label("Open GitHub").
						OnClick(func() {
							mygo.Haptics.Selection()
							s.ProjectSheetMode = 1
						}).
						Children(func() {
							ui.Text(c, "GitHub").FontSize(14).FontWeight(600).TextColor(p.AccentText)
						})
					ui.Row(c.Key("mobile-cloud-to-clone")).
						Grow(1).
						Basis(0).
						MinHeight(48).
						Center().
						Radius(12).
						Background(p.Surface).
						Border(1, p.Border).
						Role(ui.RoleButton).
						Label("Open Clone URL").
						OnClick(func() {
							mygo.Haptics.Selection()
							s.ProjectSheetMode = 3
						}).
						Children(func() {
							ui.Text(c, "Clone URL").FontSize(14).FontWeight(600).TextColor(p.Text)
						})
				})
			})
		return
	}

	rpcHostID := projectRPCHostID(st, curHostID)
	if s.ProjectSheetOpen {
		if (!s.ProjectCheckoutsLoaded || s.ProjectCheckoutsHostID != rpcHostID) && !s.ProjectCheckoutsLoading {
			loadDiscoveredCheckouts(st, s, rpcHostID)
		}
		if (!s.ProjectBrowseLoaded || s.ProjectBrowseHostID != rpcHostID) && !s.ProjectBrowseLoading {
			browseProjectDirs(st, s, rpcHostID, "")
		}
	}

	unlinked := unlinkedCheckouts(st, curHostID, s.ProjectCheckouts)
	dupProj, hasDup := findDuplicateProjectByPath(st, curHostID, s.RemotePathInput)

	const (
		mobileBrowseDefaultLimit     = 6
		mobileDiscoveredDefaultLimit = 5
	)

	ui.Scroll(c.Key("mobile-browse-scroll")).TrackScroll(&s.ProjectBrowseScroll).Grow(1).Basis(0).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(12).Padding(0, 0, 12, 0).Children(func() {
			// 1. Interactive Folder Browser (capped to 6 entries with Show all / Show less toggle)
			if s.ProjectBrowseLoading || s.ProjectBrowsePath != "" || len(s.ProjectBrowseQuickRoots) > 0 || s.ProjectBrowseError != "" {
				ui.Column(c.Key("mobile-browse-sec")).FillWidth().Gap(8).Children(func() {
					ui.Text(c, "Browse folders").FontSize(13).FontWeight(600).TextColor(p.TextMuted)

					if len(s.ProjectBrowseQuickRoots) > 0 {
						ui.Row(c.Key("mobile-browse-roots")).FillWidth().Wrap().Gap(6).Children(func() {
							for _, root := range s.ProjectBrowseQuickRoots {
								r := root
								lbl := formatQuickRootLabel(r, s.ProjectBrowseHomePath)
								active := cleanProjectPath(r) == cleanProjectPath(s.ProjectBrowsePath)
								chip := ui.Row(c.Key("browse-root-"+r)).
									MinHeight(48).
									Padding(0, 12).
									Center().
									Radius(24).
									Role(ui.RoleButton).
									Label(lbl).
									Checked(active).
									OnClick(func() {
										mygo.Haptics.Selection()
										browseProjectDirs(st, s, rpcHostID, r)
									})
								if active {
									chip.Background(p.AccentSoft).Border(1, p.Accent)
								} else {
									chip.Background(p.Canvas).Border(1, p.Border)
								}
								chip.Children(func() {
									fg := p.TextMuted
									if active {
										fg = p.AccentInk
									}
									ui.Text(c, lbl).FontSize(13).FontWeight(500).TextColor(fg).SingleLine()
								})
							}
						})
					}

					if s.ProjectBrowsePath != "" {
						ui.Text(c, s.ProjectBrowsePath).FontSize(12).TextColor(p.TextMuted).MaxLines(2)
						ui.Row(c.Key("mobile-browse-nav")).FillWidth().Gap(8).Children(func() {
							upDisabled := s.ProjectBrowseParentPath == "" || s.ProjectBrowseLoading
							ui.Row(c.Key("mobile-browse-up")).
								MinHeight(48).
								Padding(0, 14).
								Center().
								Radius(12).
								Background(p.Canvas).
								Border(1, p.Border).
								Role(ui.RoleButton).
								Label("Up").
								Disabled(upDisabled).
								OnClick(func() {
									mygo.Haptics.Selection()
									browseProjectDirs(st, s, rpcHostID, s.ProjectBrowseParentPath)
								}).
								Children(func() {
									fg := p.Text
									if upDisabled {
										fg = p.TextMuted
									}
									ui.Text(c, "↑ Up").FontSize(14).FontWeight(600).TextColor(fg).SingleLine()
								})

							ui.Row(c.Key("mobile-browse-use")).
								Grow(1).
								Basis(0).
								MinHeight(48).
								Padding(0, 14).
								Center().
								Radius(12).
								Background(p.AccentSoft).
								Border(1, p.Accent).
								Role(ui.RoleButton).
								Label("Use this folder").
								OnClick(func() {
									mygo.Haptics.Selection()
									s.RemotePathInput = s.ProjectBrowsePath
									s.ProjectActionStatus = ""
									s.ProjectActionIsErr = false
									inspectProjectDir(st, s, rpcHostID, s.ProjectBrowsePath)
								}).
								Children(func() {
									ui.Text(c, "Use this folder").FontSize(14).FontWeight(600).TextColor(p.AccentInk).SingleLine()
								})
						})
					}

					if s.ProjectBrowseLoading {
						ui.Text(c, "Loading folders…").FontSize(13).TextColor(p.TextMuted)
					} else if s.ProjectBrowseError != "" {
						ui.Text(c, s.ProjectBrowseError).FontSize(13).TextColor(p.Red)
					} else if len(s.ProjectBrowseEntries) > 0 {
						visibleEntries := s.ProjectBrowseEntries
						hasMoreEntries := len(visibleEntries) > mobileBrowseDefaultLimit
						if hasMoreEntries && !s.ProjectBrowseShowAll {
							visibleEntries = visibleEntries[:mobileBrowseDefaultLimit]
						}
						ui.Column(c.Key("mobile-browse-entries")).
							FillWidth().
							Radius(12).
							Background(p.Canvas).
							Border(1, p.Border).
							Dividers(0.5, p.Border).
							Children(func() {
								for _, de := range visibleEntries {
									entry := de
									ui.Row(c.Key("browse-dir-"+entry.Path)).
										FillWidth().
										MinHeight(48).
										Padding(10, 12).
										Gap(8).
										AlignItems(ui.Center).
										Role(ui.RoleButton).
										Label("Folder " + entry.Name).
										OnClick(func() {
											mygo.Haptics.Selection()
											browseProjectDirs(st, s, rpcHostID, entry.Path)
										}).
										Children(func() {
											theme.Icon(c, "folder", 16, p.TextMuted)
											ui.Text(c, entry.Name).
												Grow(1).
												Basis(0).
												FontSize(14).
												TextColor(p.Text).
												MaxLines(1).
												SingleLine()
											if entry.IsGitRepo {
												ui.Row(c).
													Padding(2, 6).
													Radius(999).
													Background(p.AccentSoft).
													Shrink(0).
													Children(func() {
														ui.Text(c, "Git").FontSize(11).FontWeight(600).TextColor(p.AccentInk).SingleLine()
													})
											}
											theme.Icon(c, "chevron.right", 14, p.TextMuted)
										})
								}
								if hasMoreEntries {
									toggleLbl := fmt.Sprintf("Show all (%d)", len(s.ProjectBrowseEntries))
									if s.ProjectBrowseShowAll {
										toggleLbl = "Show less"
									}
									ui.Row(c.Key("mobile-browse-toggle-all")).
										FillWidth().
										MinHeight(44).
										Center().
										Role(ui.RoleButton).
										Label(toggleLbl).
										OnClick(func() {
											mygo.Haptics.Selection()
											s.ProjectBrowseShowAll = !s.ProjectBrowseShowAll
										}).
										Children(func() {
											ui.Text(c, toggleLbl).FontSize(13).FontWeight(600).TextColor(p.AccentInk).SingleLine()
										})
								}
							})
					}
				})
			}

			// 2. Manual path, inspection preview, git init toggle, and attach button
			ui.Column(c.Key("mobile-remote-path-form")).FillWidth().Gap(10).Children(func() {
				ui.Text(c, "Path & options").FontSize(13).FontWeight(600).TextColor(p.TextMuted)

				ui.TextInput(c.Key("mobile-remote-path-in"), &s.RemotePathInput).
					FillWidth().
					MinHeight(48).
					Padding(12, 14).
					Radius(12).
					Background(p.Canvas).
					Border(1, p.Border).
					FontSize(15).
					Placeholder("/srv/repos/my-app").
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					Label("Remote path")

				if s.ProjectInspectResult != nil &&
					cleanProjectPath(s.ProjectInspectResult.Path) != "" &&
					cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(s.RemotePathInput) {
					insp := s.ProjectInspectResult
					ui.Row(c.Key("mobile-inspect-badges")).FillWidth().Wrap().Gap(6).Children(func() {
						if insp.IsGitRepo {
							lbl := "Git repo"
							if insp.Branch != "" {
								lbl += " · " + insp.Branch
							}
							ui.Row(c).Padding(3, 8).Radius(999).Background(p.AccentSoft).Children(func() {
								ui.Text(c, lbl).FontSize(11).FontWeight(600).TextColor(p.AccentInk).SingleLine()
							})
						} else if insp.Exists && insp.IsDir {
							ui.Row(c).Padding(3, 8).Radius(999).Background(p.Canvas).Border(1, p.Border).Children(func() {
								ui.Text(c, "Not a Git repo").FontSize(11).TextColor(p.TextMuted).SingleLine()
							})
						}
						for _, tech := range insp.DetectedStack {
							ui.Row(c).Padding(3, 8).Radius(999).Background(p.Canvas).Border(1, p.Border).Children(func() {
								ui.Text(c, tech).FontSize(11).TextColor(p.TextMuted).SingleLine()
							})
						}
					})
				}

				namePlaceholder := "Project name (optional)"
				if s.ProjectInspectResult != nil &&
					cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(s.RemotePathInput) &&
					s.ProjectInspectResult.SuggestedName != "" {
					namePlaceholder = "Project name (default: " + s.ProjectInspectResult.SuggestedName + ")"
				}
				ui.TextInput(c.Key("mobile-remote-name-in"), &s.RemoteProjectName).
					FillWidth().
					MinHeight(48).
					Padding(12, 14).
					Radius(12).
					Background(p.Canvas).
					Border(1, p.Border).
					FontSize(15).
					Placeholder(namePlaceholder).
					Label("Project name")

				// Initialize Git repository toggle
				ui.Row(c.Key("mobile-init-git-row")).
					FillWidth().
					MinHeight(48).
					Padding(10, 12).
					Gap(10).
					AlignItems(ui.Center).
					Radius(12).
					Background(p.Canvas).
					Border(1, p.Border).
					Children(func() {
						ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
							ui.Text(c, "Initialize Git repository").FontSize(14).FontWeight(500).TextColor(p.Text)
							ui.Text(c, "Run git init if this folder is not a repo yet").FontSize(12).TextColor(p.TextMuted)
						})
						if umobile.Switch(c.Key("mobile-init-git-sw"), &s.ProjectInitGit).Label("Toggle Initialize Git repository").Changed() {
							mygo.Haptics.Selection()
						}
					})

				if hasDup {
					ui.Text(c, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath)).FontSize(13).TextColor(p.AccentInk)
				}

				renderProjectActionStatus(c, s, p)

				btnLbl := "Attach project"
				if s.ProjectActionBusy {
					btnLbl = "Attaching…"
				} else if hasDup {
					btnLbl = "Select existing project"
				}
				ui.Row(c.Key("mobile-attach-path-btn")).
					FillWidth().
					MinHeight(48).
					Center().
					Radius(12).
					Background(p.Accent).
					Role(ui.RoleButton).
					Label(btnLbl).
					Disabled(s.ProjectActionBusy).
					OnClick(func() {
						mygo.Haptics.Selection()
						attachRemotePath(st, s, th, curHostID)
					}).
					Children(func() {
						ui.Text(c, btnLbl).FontSize(15).FontWeight(600).TextColor(p.AccentText)
					})
			})

			// 3. Discovered unlinked git repositories on host (capped to 5 items with Show all / Show less toggle)
			if s.ProjectCheckoutsLoading || len(unlinked) > 0 {
				visibleUnlinked := unlinked
				hasMoreCheckouts := len(visibleUnlinked) > mobileDiscoveredDefaultLimit
				if hasMoreCheckouts && !s.ProjectCheckoutsShowAll {
					visibleUnlinked = visibleUnlinked[:mobileDiscoveredDefaultLimit]
				}
				ui.Column(c.Key("mobile-discovered-sec")).FillWidth().Gap(8).Children(func() {
					ui.Text(c, "Discovered repositories").FontSize(13).FontWeight(600).TextColor(p.TextMuted)
					if s.ProjectCheckoutsLoading {
						ui.Text(c, "Scanning host for Git repos…").FontSize(13).TextColor(p.TextMuted)
					}
					for _, co := range visibleUnlinked {
						checkout := co
						displayName := firstNonEmptyStr(checkout.RepoFullName, path.Base(strings.TrimRight(checkout.Path, "/")), checkout.Path)
						ui.Row(c.Key("disc-co-"+checkout.Path)).
							FillWidth().
							MinHeight(56).
							Padding(10, 12).
							Gap(10).
							AlignItems(ui.Center).
							Radius(12).
							Background(p.Canvas).
							Border(1, p.Border).
							Role(ui.RoleButton).
							Label("Attach " + displayName).
							Disabled(s.ProjectActionBusy).
							OnClick(func() {
								mygo.Haptics.Selection()
								attachDiscoveredCheckout(st, s, th, curHostID, checkout)
							}).
							Children(func() {
								ui.Column(c).Grow(1).Basis(0).Gap(2).Children(func() {
									ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
										ui.Text(c, displayName).FontSize(14).FontWeight(600).TextColor(p.Text).MaxLines(1).SingleLine()
										if checkout.Branch != "" {
											ui.Row(c).
												Padding(1, 6).
												Radius(999).
												Background(p.Surface).
												Border(1, p.Border).
												Shrink(0).
												Children(func() {
													ui.Text(c, checkout.Branch).FontSize(11).TextColor(p.TextMuted).SingleLine()
												})
										}
									})
									ui.Text(c, checkout.Path).FontSize(12).TextColor(p.TextMuted).MaxLines(1).SingleLine()
								})
								ui.Row(c).
									MinHeight(34).
									Padding(0, 12).
									Center().
									Radius(999).
									Background(p.AccentSoft).
									Shrink(0).
									Children(func() {
										ui.Text(c, "Attach").FontSize(12).FontWeight(600).TextColor(p.AccentInk).SingleLine()
									})
							})
					}
					if hasMoreCheckouts {
						toggleLbl := fmt.Sprintf("Show all (%d)", len(unlinked))
						if s.ProjectCheckoutsShowAll {
							toggleLbl = "Show less"
						}
						ui.Row(c.Key("mobile-discovered-toggle-all")).
							FillWidth().
							MinHeight(44).
							Center().
							Radius(12).
							Background(p.Canvas).
							Border(1, p.Border).
							Role(ui.RoleButton).
							Label(toggleLbl).
							OnClick(func() {
								mygo.Haptics.Selection()
								s.ProjectCheckoutsShowAll = !s.ProjectCheckoutsShowAll
							}).
							Children(func() {
								ui.Text(c, toggleLbl).FontSize(13).FontWeight(600).TextColor(p.AccentInk).SingleLine()
							})
					}
				})
			}
		})
	})
}

func renderProjectCloneURLTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th *protocol.Thread, curHostID string) {
	isCloud := st.IsCloudProviderHost(curHostID)
	dupProj, hasDup := findDuplicateProjectByRemoteURL(st, curHostID, s.CloneURLInput)

	ui.Scroll(c.Key("mobile-clone-scroll")).Grow(1).Basis(0).FillWidth().Children(func() {
		ui.Column(c.Key("mobile-clone-url-form")).FillWidth().Gap(10).Children(func() {
			ui.TextInput(c.Key("mobile-clone-url-in"), &s.CloneURLInput).
				FillWidth().
				MinHeight(48).
				Padding(12, 14).
				Radius(12).
				Background(p.Canvas).
				Border(1, p.Border).
				FontSize(15).
				Placeholder("owner/repo or https://github.com/org/repo.git").
				Keyboard(ui.KeyboardURL).
				Capitalize(ui.CapitalizeNone).
				Autocorrect(false).
				Label("Git repository URL")

			if !isCloud {
				ui.TextInput(c.Key("mobile-clone-basedir-in"), &s.CloneBaseDirInput).
					FillWidth().
					MinHeight(48).
					Padding(12, 14).
					Radius(12).
					Background(p.Canvas).
					Border(1, p.Border).
					FontSize(14).
					Placeholder(cloneBaseDirPlaceholder(st)).
					Capitalize(ui.CapitalizeNone).
					Autocorrect(false).
					Label("Clone destination folder")
			}

			if hasDup {
				ui.Text(c, "Already linked as "+nonEmpty(dupProj.Name, dupProj.RootPath)).FontSize(13).TextColor(p.AccentInk)
			}

			renderProjectActionStatus(c, s, p)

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
			ui.Row(c.Key("mobile-clone-url-btn")).
				FillWidth().
				MinHeight(48).
				Center().
				Radius(12).
				Background(p.Accent).
				Role(ui.RoleButton).
				Label(btnLbl).
				Disabled(s.ProjectActionBusy).
				OnClick(func() {
					mygo.Haptics.Selection()
					if isCloud {
						addCloudRepoURL(st, s, th, curHostID, s.CloneURLInput)
						return
					}
					cloneRemoteRepo(st, s, th, curHostID)
				}).
				Children(func() {
					ui.Text(c, btnLbl).FontSize(15).FontWeight(600).TextColor(p.AccentText)
				})
		})
	})
}

func renderProjectActionStatus(c *ui.Context, s *Shell, p theme.Palette) {
	if s.ProjectActionStatus == "" {
		return
	}
	col := p.Green
	if s.ProjectActionIsErr {
		col = p.Red
	}
	ui.Text(c, s.ProjectActionStatus).FontSize(13).TextColor(col)
}

func renderHostChoicePill(c *ui.Context, st *state.AppState, p theme.Palette, s *Shell, hostID, label string, active bool) {
	pill := ui.Row(c.Key("host-choice-"+hostID)).
		MinHeight(38).
		Padding(6, 12).
		AlignItems(ui.Center).
		Radius(18).
		Role(ui.RoleButton).
		Label("Host " + label).
		Checked(active).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.DraftHostID = hostID
			s.ProjectActionStatus = ""
			s.ProjectActionIsErr = false
			if models := availableModels(st, hostID, ""); len(models) > 0 {
				found := false
				for _, m := range models {
					if m.ID == s.DraftModelID && (s.DraftProviderID == "" || m.ProviderID == s.DraftProviderID) {
						found = true
						break
					}
				}
				if !found {
					s.DraftProviderID = models[0].ProviderID
					s.DraftModelID = models[0].ID
				}
			}
		})
	if active {
		pill.Background(p.AccentSoft).Border(1, p.Accent)
	} else {
		pill.Background(p.Canvas).Border(1, p.Border)
	}
	pill.Children(func() {
		col := p.TextMuted
		if active {
			col = p.AccentInk
		}
		ui.Text(c, label).FontSize(13).FontWeight(500).TextColor(col).SingleLine()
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
	s.DraftProjectID = proj.ID
	if th != nil && proj.ID != "" {
		th.ProjectID = proj.ID
		id := proj.ID
		persistThreadUpdate(st, protocol.ThreadUpdateParams{ID: th.ID, ProjectID: &id})
	}
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false
	s.ProjectSheetOpen = false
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
		return
	}
	s.ProjectGHRequestSeq++
	seq := s.ProjectGHRequestSeq
	s.ProjectGHHostID = ghHostID
	s.ProjectGHLoading = true
	s.ProjectGHError = ""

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
			return
		}
		s.ProjectGHAvailable = res.GHAvailable
		s.ProjectGHAuthenticated = res.GHAuthenticated
		s.ProjectGHAccount = res.Account
		s.ProjectGHError = res.Error
		s.ProjectGHRepos = res.Repos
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
		return
	}
	s.ProjectCheckoutsRequestSeq++
	seq := s.ProjectCheckoutsRequestSeq
	s.ProjectCheckoutsHostID = rpcHostID
	s.ProjectCheckoutsLoading = true
	s.ProjectCheckoutsError = ""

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
			return
		}
		s.ProjectCheckouts = res.Checkouts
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
		return
	}
	s.ProjectBrowseRequestSeq++
	seq := s.ProjectBrowseRequestSeq
	s.ProjectBrowseHostID = rpcHostID
	s.ProjectBrowseLoading = true
	s.ProjectBrowseError = ""
	s.ProjectBrowseShowAll = false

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
			return
		}
		s.ProjectBrowsePath = res.Path
		s.ProjectBrowseParentPath = res.ParentPath
		s.ProjectBrowseHomePath = res.HomePath
		s.ProjectBrowseQuickRoots = res.QuickRoots
		s.ProjectBrowseEntries = res.Entries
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
			return
		}
		inspCopy := res
		s.ProjectInspectResult = &inspCopy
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
		return
	}
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false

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
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.ProjectGHCloneBaseDir)
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	runBackendWithTimeout(st, 2*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
			Branch:    repo.DefaultBranch,
		}, &cloned); err != nil {
			return err
		}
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
			return
		}
		upsertAndSelectProject(st, s, th, created)
	})
}

func attachRemotePath(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	rootPath := strings.TrimSpace(s.RemotePathInput)
	if rootPath == "" {
		s.ProjectActionStatus = "Enter a path on the host."
		s.ProjectActionIsErr = true
		return
	}
	if existing, ok := findDuplicateProjectByPath(st, hostID, rootPath); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	name := strings.TrimSpace(s.RemoteProjectName)
	if name == "" {
		if s.ProjectInspectResult != nil && cleanProjectPath(s.ProjectInspectResult.Path) == cleanProjectPath(rootPath) && s.ProjectInspectResult.SuggestedName != "" {
			name = s.ProjectInspectResult.SuggestedName
		} else {
			name = path.Base(strings.TrimRight(rootPath, "/"))
		}
	}
	rpcHostID := projectRPCHostID(st, hostID)
	initGit := s.ProjectInitGit
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false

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
			return
		}
		s.RemotePathInput = ""
		s.RemoteProjectName = ""
		s.ProjectInitGit = false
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
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = normalized
		}
		s.CloneURLInput = ""
		upsertAndSelectProject(st, s, th, created)
	})
}

func cloneRemoteRepo(st *state.AppState, s *Shell, th *protocol.Thread, hostID string) {
	if s.ProjectActionBusy {
		return
	}
	repoURL := strings.TrimSpace(s.CloneURLInput)
	if repoURL == "" {
		s.ProjectActionStatus = "Enter a Git repository URL or owner/repo."
		s.ProjectActionIsErr = true
		return
	}
	if existing, ok := findDuplicateProjectByRemoteURL(st, hostID, repoURL); ok {
		selectProjectFromSheet(st, s, th, existing)
		return
	}
	rpcHostID := projectRPCHostID(st, hostID)
	baseDir := strings.TrimSpace(s.CloneBaseDirInput)
	s.ProjectActionBusy = true
	s.ProjectActionStatus = ""
	s.ProjectActionIsErr = false

	var cloned protocol.ProjectCloneResult
	var created protocol.Project
	runBackendWithTimeout(st, 2*time.Minute, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID:    rpcHostID,
			RemoteURL: repoURL,
			BaseDir:   baseDir,
		}, &cloned); err != nil {
			return err
		}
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
			return
		}
		if strings.TrimSpace(created.RepoIdentity) == "" {
			created.RepoIdentity = nonEmpty(cloned.Checkout.RepoIdentity, normalizeRepoURLForProject(repoURL))
		}
		s.CloneURLInput = ""
		s.CloneBaseDirInput = ""
		upsertAndSelectProject(st, s, th, created)
	})
}

func persistThreadUpdate(st *state.AppState, params protocol.ThreadUpdateParams) {
	if st == nil || st.Backend == nil || params.ID == "" {
		return
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateThread(ctx, params)
		return err
	}, nil)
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

	if th != nil {
		if th.ProviderID != "" {
			provID = th.ProviderID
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
	if modelID == "" && st != nil && st.Preferences.DefaultModelID != "" {
		modelID = st.Preferences.DefaultModelID
	}
	if th == nil && st != nil && st.IsCloudProviderHost(hostID) {
		if models := availableModels(st, hostID, ""); len(models) > 0 {
			found := false
			for _, m := range models {
				if m.ID == modelID && (provID == "" || m.ProviderID == provID) {
					if provID == "" {
						provID = m.ProviderID
					}
					found = true
					break
				}
			}
			if !found {
				provID = models[0].ProviderID
				modelID = models[0].ID
			}
		}
	}
	if modelID == "" {
		if models := availableModels(st, hostID, ""); len(models) > 0 {
			modelID = models[0].ID
			if provID == "" {
				provID = models[0].ProviderID
			}
		}
	}
	if provID == "" {
		provID = "claude"
	}
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		perm = protocol.PermissionFullAccess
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

func availableModels(st *state.AppState, hostID, providerFilter string) []protocol.ModelInfo {
	var list []protocol.ModelInfo
	if st != nil {
		list = st.ModelsForHost(hostID)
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
		if m.ID == modelID {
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

func speedModeVisuals(speed protocol.ModelSpeed) (label string, fg, bg ui.Color) {
	switch speed {
	case protocol.ModelSpeedUltrafast:
		return "Superfast", theme.UltrafastColor, theme.UltrafastColor.Alpha(0.16)
	case protocol.ModelSpeedFast:
		return "Fast", theme.ElectricBlue, theme.ElectricBlue.Alpha(0.16)
	default:
		return "Standard", ui.Color{}, ui.Color{}
	}
}

func shortModelLabel(st *state.AppState, hostID, modelID string) string {
	if modelID == "" {
		return "Model"
	}
	for _, m := range availableModels(st, hostID, "") {
		if m.ID == modelID && strings.TrimSpace(m.Name) != "" {
			return shortName(m.Name)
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

func accessModeVisuals(p theme.Palette, mode protocol.PermissionMode) (label string, icon *ui.SVG, fg, bg ui.Color) {
	switch mode {
	case protocol.PermissionAutoEdit:
		return "Approve for me", theme.GlitchedSVG("shield-check"), p.Blue, p.InfoSoft
	case protocol.PermissionFullAccess:
		return "Full access", theme.GlitchedSVG("shield-warning"), p.Danger, p.DangerSoft
	default:
		return "Ask for approval", theme.GlitchedSVG("hand"), p.TextMuted, p.SurfaceHover
	}
}
