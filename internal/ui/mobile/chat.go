package mobile

import (
	"fmt"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// chatThread returns the thread with id for its chat, from the cache or else
// from the crew rosters, which hold crew that never reach the cache.
func chatThread(st *state.AppState, id string) (*protocol.Thread, bool) {
	return st.KnownThread(id)
}

func renderChatView(st *state.AppState, s *Shell, threadID string, bottomBarVisible bool) {
	c := ui.Current()
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	st.ShowChat(threadID)
	s.history(st, threadID).Watch()

	type historyState struct{ working, deferred bool }
	ui.Watch(func() historyState {
		_ = st.Track(state.DomainThreads, state.DomainData)
		th, ok := chatThread(st, threadID)
		return historyState{working: ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != ""), deferred: st.ThreadSandboxStatus(threadID).DeferReads}
	}, func(cur, _ historyState) {
		if threadID == "" {
			return
		}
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
			chatHeight := renderChatTimeline(st, s, threadID)
			if threadID != "" || !bottomBarVisible {
				needsYouBar(st, s)
			}

			renderArchivedNotice(st, s, threadID)
			renderCutOffNotice(st, threadID)
			renderLimitNotice(st, threadID)
			renderSandboxGitHubNotice(st, threadID)

			// Actionable error banner docked above the composer when a thread/Captain errored.
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads, state.DomainData)
				if threadID == "" || st.PendingLaunch(threadID) != nil {
					return
				}
				if th, ok := chatThread(st, threadID); ok && th.Status == protocol.ThreadStatusError {
					if _, inChat := chat.ErrorInChat(st, *th); !inChat {
						renderMobileErrorBanner(st, s, theme.Current(), th, threadID)
					}
				}
			})

			st.ShowCards(func() string {
				if reqs, at := s.takeovers(st, threadID); len(reqs) > 0 && !s.TakeoverMinimized[threadID] {
					return reqs[at].Key()
				}
				return st.OpenPlanKey(threadID)
			})
			s.holdSecretAnswers()
			guard := chat.NewCardGuard()
			// Interactive takeover card docked directly above the composer.
			type takeoverKey struct {
				hub       uint64
				reqID     string
				kind      protocol.RuntimeRequestKind
				minimized bool
				activeIdx int
				total     int
			}
			ui.DynamicOn(func() takeoverKey {
				_ = st.Track(state.DomainThreads, state.DomainData)
				st.TrackThreadMessages(threadID) // A plan moves into the chat once its call is there.
				_ = s.track()
				pendingReqs, activeIdx := s.takeovers(st, threadID)
				if len(pendingReqs) == 0 {
					return takeoverKey{}
				}
				return takeoverKey{
					hub:       st.HubEpoch(),
					reqID:     pendingReqs[activeIdx].Key(),
					kind:      pendingReqs[activeIdx].Kind,
					minimized: s.TakeoverMinimized[threadID],
					activeIdx: activeIdx,
					total:     len(pendingReqs),
				}
			}, func(tk takeoverKey) {
				if tk.reqID == "" || tk.minimized {
					guard.Show("")
				} else {
					guard.Show(fmt.Sprint(tk.hub, " ", tk.reqID))
				}
				if tk.reqID == "" {
					return
				}
				pendingReqs := st.CardsAboveComposer(threadID)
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
							renderTakeoverCard(st, s, guard, p, threadID, req, tk.activeIdx, tk.total)
						})
				})
			})

			renderTouchComposer(st, s, threadID, bottomBarVisible, chatHeight)
		})
	})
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
