package mobile

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func renderAgentsTab(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette) {
	activeRuns, captains, crew := collectAgentsView(st)

	ui.Scroll(c.Key("mobile-agents-scroll")).
		TrackScroll(&s.AgentsScroll).
		Fill().
		Children(func() {
			ui.Column(c).
				FillWidth().
				Padding(12, 0, 32, 0).
				Gap(18).
				Children(func() {
					if len(activeRuns) == 0 && len(captains) == 0 && len(crew) == 0 {
						ui.Column(c.Key("mobile-agents-empty")).
							FillWidth().
							AlignItems(ui.Center).
							Padding(56, 24).
							Gap(8).
							Children(func() {
								ui.Text(c, "No active agents").FontSize(16).FontWeight(600).TextColor(p.Text)
								ui.Text(c, "Running threads, captains, and subagents across your hosts appear here.").
									FontSize(14).
									TextColor(p.TextMuted).
									TextAlign(ui.Center)
							})
						return
					}

					if len(activeRuns) > 0 {
						umobile.Section(c.Key("agents-sec-active"), "Active runs", func() {
							for _, th := range activeRuns {
								renderAgentRow(c, st, s, p, "run", th)
							}
						})
					}

					if len(captains) > 0 {
						umobile.Section(c.Key("agents-sec-captains"), "Captains", func() {
							for _, capThread := range captains {
								renderCaptainRow(c, st, s, p, capThread)
							}
						})
					}

					if len(crew) > 0 {
						umobile.Section(c.Key("agents-sec-crew"), "Crew & subagents", func() {
							for _, sub := range crew {
								renderAgentRow(c, st, s, p, "crew", sub)
							}
						})
					}
				})
		})
}

func renderCaptainRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, th protocol.Thread) {
	tid := th.ID
	name := threadDisplayTitle(th)
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Alias) != "" {
		name = strings.TrimSpace(th.CaptainMeta.Alias)
	}

	var parts []string
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.Description) != "" {
		parts = append(parts, strings.TrimSpace(th.CaptainMeta.Description))
	}
	if th.CaptainMeta != nil && len(th.CaptainMeta.CrewIDs) > 0 {
		parts = append(parts, fmt.Sprintf("%d crew", len(th.CaptainMeta.CrewIDs)))
	}
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	sub := strings.Join(parts, " · ")

	avatarBg := p.Accent
	if th.CaptainMeta != nil && th.CaptainMeta.Color != "" {
		if parsed, ok := theme.ParseHex(th.CaptainMeta.Color); ok {
			avatarBg = parsed
		}
	}
	glyph := initialGlyph(name)
	if th.CaptainMeta != nil && strings.TrimSpace(th.CaptainMeta.AvatarEmoji) != "" {
		glyph = strings.TrimSpace(th.CaptainMeta.AvatarEmoji)
	}

	dotCol, active := threadStatusColor(st, p, th)
	row := umobile.ListRow(c.Key("captain-"+tid), umobile.RowOptions{
		Title:      name,
		Subtitle:   sub,
		Disclosure: true,
		Leading: func() {
			ui.Row(c).
				Size(34, 34).
				Center().
				Radius(10).
				Background(avatarBg.Alpha(0.18)).
				Border(1, avatarBg.Alpha(0.35)).
				Shrink(0).
				Children(func() {
					ui.Text(c, glyph).FontSize(14).FontWeight(700).TextColor(avatarBg).SingleLine()
				})
		},
		Trailing: func() {
			if active {
				ui.Box(c).Size(8, 8).Radius(4).Background(dotCol).Shrink(0)
			}
		},
	})
	if row.Clicked() {
		mygo.Haptics.Selection()
		s.openThread(st, tid)
	}
}

func renderAgentRow(c *ui.Context, st *state.AppState, s *Shell, p theme.Palette, prefix string, th protocol.Thread) {
	tid := th.ID
	title := threadDisplayTitle(th)
	var parts []string
	if host := st.HostDisplayName(th.HostID); host != "" {
		parts = append(parts, host)
	}
	if th.ModelID != "" {
		parts = append(parts, shortModelLabel(st, th.HostID, th.ModelID))
	}
	if th.Kind == protocol.ThreadKindSubagent {
		parts = append(parts, "Subagent")
	}
	sub := strings.Join(parts, " · ")
	dotCol, _ := threadStatusColor(st, p, th)

	statusText := agentStatusLabel(st, th)
	row := umobile.ListRow(c.Key(prefix+"-"+tid), umobile.RowOptions{
		Title:      title,
		Subtitle:   sub,
		Disclosure: true,
		Leading: func() {
			if th.ProviderID != "" {
				theme.ProviderTile(c, th.ProviderID, 26)
			} else {
				ui.Box(c).Size(10, 10).Radius(5).Background(dotCol).Shrink(0)
			}
		},
		Trailing: func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Box(c).Size(7, 7).Radius(3.5).Background(dotCol).Shrink(0)
				ui.Text(c, statusText).FontSize(12).FontWeight(500).TextColor(p.TextMuted).SingleLine()
			})
		},
	})
	if row.Clicked() {
		mygo.Haptics.Selection()
		s.openThread(st, tid)
	}
}

func collectAgentsView(st *state.AppState) (activeRuns, captains, crew []protocol.Thread) {
	if st == nil {
		return nil, nil, nil
	}
	seenCaptains := make(map[string]bool)
	for _, capThread := range st.Captains {
		if capThread.Archived || capThread.ArchivedAt != nil {
			continue
		}
		seenCaptains[capThread.ID] = true
		captains = append(captains, capThread)
	}

	for _, th := range st.Threads {
		if th.Archived || th.ArchivedAt != nil {
			continue
		}
		if th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusWaiting || th.ActiveRunID != "" || len(st.PendingRequestsFor(th.ID)) > 0 {
			activeRuns = append(activeRuns, th)
		}
		if th.Kind == protocol.ThreadKindCaptain && !seenCaptains[th.ID] {
			seenCaptains[th.ID] = true
			captains = append(captains, th)
		}
		if th.Kind == protocol.ThreadKindSubagent || th.ParentThreadID != "" || (th.CaptainID != "" && th.Kind != protocol.ThreadKindCaptain) {
			crew = append(crew, th)
		}
	}
	sortThreadsDesc(activeRuns)
	sortThreadsDesc(captains)
	sortThreadsDesc(crew)
	return activeRuns, captains, crew
}

func agentStatusLabel(st *state.AppState, th protocol.Thread) string {
	if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(th.ID)) > 0 {
		return "Waiting"
	}
	if th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "" {
		return "Running"
	}
	if th.Status == protocol.ThreadStatusError {
		return "Error"
	}
	return "Idle"
}

func initialGlyph(s string) string {
	s = strings.TrimSpace(s)
	if r, _ := utf8.DecodeRuneInString(s); r != utf8.RuneError && r != 0 {
		return string(unicode.ToUpper(r))
	}
	return "A"
}
