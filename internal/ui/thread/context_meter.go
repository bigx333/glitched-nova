package thread

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	// contextPopoverWidth and its Space16 padding leave contextTrackWidth
	// for the segmented bar.
	contextPopoverWidth float32 = 300
	contextTrackWidth   float32 = contextPopoverWidth - 2*theme.Space16
	contextBarHeight    float32 = 8
	contextTickHeight   float32 = 12
	contextBarGap       float32 = 2
	// contextMinSegment keeps every category with a legend row visible in
	// the bar.
	contextMinSegment float32 = 4
	// contextOtherMinDelta is the smallest gap between UsedTokens and the
	// segment sum worth an "Other" row; below it the breakdown is close
	// enough.
	contextOtherMinDelta int64 = 500
	// contextUsedID marks the single used segment shown when no breakdown is
	// known; it takes the meter's tone color.
	contextUsedID = "used"
	contextFreeID = "free_space"
)

// contextBreakdownRow is one legend row under the bar.
type contextBreakdownRow struct {
	ID     string
	Label  string
	Tokens int64
	IsFree bool
}

// contextBarSegment is one pill of the segmented bar.
type contextBarSegment struct {
	ID     string
	Width  float32
	IsFree bool
}

// contextMeterModel is everything the context pill and popover show for one
// ContextUsage.
type contextMeterModel struct {
	HeaderValue string
	ShortLabel  string
	Pct         float64
	LimitKnown  bool
	Estimated   bool
	Rows        []contextBreakdownRow
	BarSegments []contextBarSegment
	BarGap      float32
	// TickFrac places the auto-compact marker; HasTick is false when the
	// threshold is not inside the window.
	TickFrac        float32
	HasTick         bool
	CompactAtTokens int64
	LimitTokens     int64
}

func buildContextMeterModel(usage *protocol.ContextUsage, estimated bool, trackWidth float32) contextMeterModel {
	m := contextMeterModel{Estimated: estimated, CompactAtTokens: max(usage.CompactAtTokens, 0), LimitTokens: usage.LimitTokens}
	used := formatContextTokens(usage.UsedTokens)
	m.HeaderValue, m.ShortLabel = used, used
	if usage.LimitTokens > 0 {
		m.LimitKnown = true
		m.Pct = usage.PercentUsed
		if m.Pct <= 0 {
			m.Pct = float64(usage.UsedTokens) / float64(usage.LimitTokens) * 100
		}
		m.HeaderValue = fmt.Sprintf("%s / %s (%.0f%%)", used, formatContextTokens(usage.LimitTokens), m.Pct)
		m.ShortLabel = fmt.Sprintf("%.0f%%", m.Pct)
	}
	m.TickFrac, m.HasTick = contextMeterCompactTickFraction(usage)

	var sum int64
	for _, seg := range usage.Segments {
		if seg.Tokens <= 0 {
			continue
		}
		id, label := normalizeContextSegment(seg)
		m.Rows = append(m.Rows, contextBreakdownRow{ID: id, Label: label, Tokens: seg.Tokens})
		sum += seg.Tokens
	}
	switch {
	case len(m.Rows) > 0 && usage.UsedTokens-sum >= contextOtherMinDelta:
		rest := usage.UsedTokens - sum
		if i := slices.IndexFunc(m.Rows, func(r contextBreakdownRow) bool { return r.ID == "other" && r.Label == "Other" }); i >= 0 {
			m.Rows[i].Tokens += rest
		} else {
			m.Rows = append(m.Rows, contextBreakdownRow{ID: "other", Label: "Other", Tokens: rest})
		}
	case len(m.Rows) == 0 && usage.UsedTokens > 0 && m.LimitKnown:
		m.Rows = append(m.Rows, contextBreakdownRow{ID: contextUsedID, Label: "Used", Tokens: usage.UsedTokens})
	}
	if !m.LimitKnown {
		return m
	}
	free := max(usage.LimitTokens-usage.UsedTokens, 0)
	usedFrac := min(max(m.Pct/100, 0), 1)
	var maxUsedEdge float32
	if m.HasTick && float32(usedFrac) < m.TickFrac {
		maxUsedEdge = max(trackWidth*m.TickFrac-1.5, 0)
	}
	m.BarSegments, m.BarGap = layoutContextBar(m.Rows, usedFrac, free > 0, maxUsedEdge, trackWidth)
	m.Rows = append(m.Rows, contextBreakdownRow{ID: contextFreeID, Label: "Free space", Tokens: free, IsFree: true})
	return m
}

// layoutContextBar splits trackWidth into one pill per used row, sized by
// tokens within usedFrac of the track, then a free-space pill, with gap
// between pills. Tiny rows get a minimum width taken from the widest ones,
// capped below maxUsedEdge when set so the fill never crosses an uncrossed
// auto-compact marker.
func layoutContextBar(rows []contextBreakdownRow, usedFrac float64, hasFree bool, maxUsedEdge, trackWidth float32) ([]contextBarSegment, float32) {
	var total int64
	for _, r := range rows {
		total += r.Tokens
	}
	if total <= 0 || usedFrac <= 0 {
		return []contextBarSegment{{ID: contextFreeID, Width: trackWidth, IsFree: true}}, contextBarGap
	}
	hasFree = hasFree && usedFrac < 1
	usedCount := len(rows)
	gap := contextBarGap
	minSeg := contextMinSegment

	var usedW, freeW float32
	if !hasFree {
		if maxW := trackWidth - gap*float32(usedCount-1); maxW < minSeg*float32(usedCount) {
			if trackWidth < gap*float32(usedCount-1)+float32(usedCount) {
				gap = 0
			}
			minSeg = min(minSeg, (trackWidth-gap*float32(usedCount-1))/float32(usedCount))
		}
		usedW = trackWidth - gap*float32(usedCount-1)
	} else {
		maxFreeCap := trackWidth - gap - contextMinSegment
		targetEdge := trackWidth*float32(usedFrac) - gap/2
		minUsedSpan := minSeg*float32(usedCount) + gap*float32(usedCount-1)
		usedSpan := min(max(targetEdge, minUsedSpan), maxFreeCap)
		if maxUsedEdge > 0 && usedSpan > maxUsedEdge {
			// Fit inside maxUsedEdge so minimum-width boosts never push the
			// fill past an uncrossed threshold tick.
			capSpan := min(maxFreeCap, maxUsedEdge)
			usedSpan = min(max(targetEdge, 0), capSpan)
			if usedSpan <= 0 {
				usedSpan = capSpan
			}
			if usedSpan < gap*float32(usedCount-1)+float32(usedCount) {
				gap = min(gap, usedSpan/float32(2*usedCount))
			}
			minSeg = min(minSeg, max((usedSpan-gap*float32(usedCount-1))/float32(usedCount), 0))
		}
		usedW = usedSpan - gap*float32(usedCount-1)
		freeW = trackWidth - usedSpan - gap
	}

	segs := make([]contextBarSegment, usedCount, usedCount+1)
	var excess float32
	for i, r := range rows {
		w := usedW * float32(r.Tokens) / float32(total)
		if w < minSeg {
			excess += minSeg - w
			w = minSeg
		}
		segs[i] = contextBarSegment{ID: r.ID, Width: w}
	}
	// Take the excess from the widest pills first, never below the minimum.
	order := make([]int, len(segs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		switch {
		case segs[a].Width > segs[b].Width:
			return -1
		case segs[a].Width < segs[b].Width:
			return 1
		}
		return 0
	})
	for _, i := range order {
		if excess <= 0 {
			break
		}
		take := min(excess, segs[i].Width-minSeg)
		segs[i].Width -= take
		excess -= take
	}
	if hasFree {
		segs = append(segs, contextBarSegment{ID: contextFreeID, Width: freeW, IsFree: true})
	}
	return segs, gap
}

// normalizeContextSegment gives a segment its canonical ID and display
// label; older values carry only a short lowercase label.
func normalizeContextSegment(seg protocol.ContextSegment) (id, label string) {
	if seg.ID != "" {
		return seg.ID, seg.Label
	}
	switch strings.ToLower(seg.Label) {
	case "system":
		return "system_prompt", "System prompt"
	case "messages":
		return "messages", "Messages"
	case "tools":
		return "tools", "Tools"
	case "instructions", "memory":
		return "memory", "Memory files"
	case "skills":
		return "skills", "Skills"
	case "files":
		return "other", "Files"
	}
	r, n := utf8.DecodeRuneInString(seg.Label)
	return "other", string(unicode.ToUpper(r)) + seg.Label[n:]
}

// formatContextTokens formats a token count as 516, 6.7K, 301.8K or 1.3M,
// dropping a trailing ".0".
func formatContextTokens(n int64) string {
	trim := func(v float64, unit string) string {
		return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + unit
	}
	if n < 1_000 {
		return strconv.FormatInt(n, 10)
	}
	if k := math.Round(float64(n)/100) / 10; k < 1_000 {
		return trim(k, "K")
	}
	return trim(math.Round(float64(n)/100_000)/10, "M")
}

// contextMeterCompactTickFraction places the auto-compact marker along a
// bar scaled to the full context window. ok is false when there is no
// threshold inside the window to mark.
func contextMeterCompactTickFraction(usage *protocol.ContextUsage) (float32, bool) {
	if usage == nil || usage.LimitTokens <= 0 || usage.CompactAtTokens <= 0 || usage.CompactAtTokens >= usage.LimitTokens {
		return 0, false
	}
	return float32(usage.CompactAtTokens) / float32(usage.LimitTokens), true
}

// estimateContextUsage derives a rough usage from the thread's messages
// while the daemon has pushed none.
func estimateContextUsage(st *state.AppState, threadID string) *protocol.ContextUsage {
	var est int64 = 1200
	if st != nil {
		for _, m := range st.MessagesFor(threadID) {
			est += int64(len(m.Text)/4 + 24)
		}
	}
	const limit = int64(200000)
	return &protocol.ContextUsage{
		UsedTokens:  est,
		LimitTokens: limit,
		PercentUsed: float64(est) / float64(limit) * 100,
		Segments: []protocol.ContextSegment{
			{ID: "system_prompt", Label: "System prompt", Tokens: 800},
			{ID: "messages", Label: "Messages", Tokens: max(est-800, 0)},
		},
	}
}

// renderContextMeter renders the token-usage pill and its breakdown popover
// with the Compact button.
func renderContextMeter(st *state.AppState, cs *composerState, threadID string, onCompact func()) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	type meterSnapshot struct {
		contextMeterModel
		dot   style.Color // pill dot: faint until the window fills up
		fg    style.Color
		meter style.Color // the used pill when no breakdown is known
	}
	snapFn := func() meterSnapshot {
		if st != nil {
			st.Track(state.DomainThreads, state.DomainMessages)
		}
		p := pFn()
		var usage *protocol.ContextUsage
		if st != nil {
			if th, ok := st.FindThread(threadID); ok {
				usage = th.ContextUsage
			}
		}
		estimated := usage == nil
		if estimated {
			usage = estimateContextUsage(st, threadID)
		}
		s := meterSnapshot{contextMeterModel: buildContextMeterModel(usage, estimated, contextTrackWidth)}
		s.dot, s.fg, s.meter = p.TextFaint, p.TextMuted, p.Accent
		if s.Pct >= 85 {
			t := p.Tone(theme.ToneDanger)
			s.dot, s.fg, s.meter = t.Solid, t.Ink, t.Solid
		} else if s.Pct >= 65 {
			t := p.Tone(theme.ToneWarning)
			s.dot, s.fg, s.meter = t.Solid, t.Ink, t.Solid
		}
		return s
	}
	colorFor := func(s meterSnapshot, p theme.Palette, id string) style.Color {
		if id == contextUsedID {
			return s.meter
		}
		return p.ContextSegmentColor(id)
	}

	anchor := theme.ButtonFrame("ctx-meter-"+threadID, theme.ButtonGhost, theme.SizeDefault, false).
		Ref(&cs.ContextEl).
		Style(
			style.Padding(0, theme.Space8),
			style.Gap(theme.Space6),
			style.Dynamic(func() style.Attr {
				if cs.ShowContextPop.Get() {
					p := pFn()
					return style.Of(style.Background(p.Active), style.TextColor(p.Text))
				}
				return style.Attr{}
			}),
		).
		Tooltip("Context window usage").
		Label(func() string { return "Context " + snapFn().HeaderValue })
	anchor.OnClick(func() {
		cs.ShowContextPop.Set(!cs.ShowContextPop.Peek())
	})
	anchor.Children(func() {
		ui.Show(func() bool { return cs.toolbarSize != nil && cs.toolbarSize.Get().Width >= 630 }, func() {
			theme.Small.Apply(ui.Text("Context")).Style(style.TextColor(func() style.Color { return pFn().TextSecondary }))
			ui.Dynamic(func() {
				v, p := snapFn(), pFn()
				const width = 52
				ui.Row().Style(style.Width(width), style.Height(5), style.Radius(theme.InnerRadius), style.Overflow(style.Clip), style.Background(p.Active)).Children(func() {
					for _, seg := range v.BarSegments {
						ui.Box().Style(style.Width(width*seg.Width/contextTrackWidth), style.Height(style.Fill), style.Background(colorFor(v, p, seg.ID)))
					}
					if v.HasTick {
						ui.Box().Style(style.Position(style.Absolute), style.Left(width*v.TickFrac), style.Height(style.Fill), style.Width(theme.HairlineWidth), style.Background(p.Text))
					}
				})
			})
		}, func() {
			theme.Dot(ui.Untrack(snapFn).dot).Style(style.Background(func() style.Color { return snapFn().dot }))
		})
		theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string { return snapFn().ShortLabel }))).
			Style(style.TextColor(func() style.Color { return snapFn().fg }), style.SingleLine(true))
	})

	ui.Popover(anchor, cs.ShowContextPop, func(panel ui.Element) {
		panel.Key("ctx-pop-" + threadID)
		ui.Column().Style(style.Width(contextPopoverWidth), style.Padding(theme.Space16), style.Gap(theme.Space12)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("Context")).
					Style(style.TextColor(func() style.Color { return pFn().Text }))
				theme.Tabular(theme.Small.Apply(ui.Text(func() string { return snapFn().HeaderValue }))).
					Style(style.TextColor(func() style.Color { return snapFn().fg }))
			})

			ui.Show(func() bool { return snapFn().LimitKnown }, func() {
				ui.Column().Style(style.Width(contextTrackWidth), style.Height(contextTickHeight), style.Justify(style.Center)).Children(func() {
					ui.Row().Style(
						style.Width(contextTrackWidth),
						style.Height(contextBarHeight),
						style.Gap(func() float32 { return snapFn().BarGap }),
					).
						Role(ui.RoleMeter).
						Label("Context used").
						Value(func() string { return fmt.Sprintf("%.0f%%", snapFn().Pct) }).
						Children(func() {
							ui.Dynamic(func() {
								s := snapFn()
								p := pFn()
								for _, seg := range s.BarSegments {
									ui.Box().Style(
										style.Width(seg.Width),
										style.Height(style.Fill),
										style.Radius(theme.PillRadius),
										style.NoShrink(true),
										style.Background(colorFor(s, p, seg.ID)),
									)
								}
							})
						})
					ui.Show(func() bool { return snapFn().HasTick }, func() {
						ui.Box().Key("ctx-compact-tick-"+threadID).
							Style(
								style.Position(style.Absolute),
								style.Left(func() float32 {
									return min(max(contextTrackWidth*snapFn().TickFrac-0.75, 0), contextTrackWidth-1.5)
								}),
								style.Top(0),
								style.Width(1.5),
								style.Height(contextTickHeight),
								style.Radius(0.75),
								style.Background(func() style.Color { return pFn().Text.Alpha(0.7) }),
							).
							PassThrough(true).
							Role(ui.RoleImage).Label("Auto-compact threshold")
					})
				})
			})

			ui.Dynamic(func() {
				s := snapFn()
				p := pFn()
				if s.Estimated {
					theme.Label(theme.Small, "Estimated from visible messages", p.TextMuted)
				}
				if len(s.Rows) > 0 {
					ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
						for _, row := range s.Rows {
							labelCol := p.Text
							if row.IsFree {
								labelCol = p.TextMuted
							}
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
									ui.Box().Style(
										style.Width(8),
										style.Height(8),
										style.Radius(theme.PillRadius),
										style.NoShrink(true),
										style.Background(colorFor(s, p, row.ID)),
									)
									theme.Label(theme.Small, row.Label, labelCol)
								})
								theme.Tabular(theme.Label(theme.Small, formatContextTokens(row.Tokens), p.TextMuted))
							})
						}
					})
				}
				if s.CompactAtTokens > 0 {
					ui.Row().Style(
						style.Width(style.Fill),
						style.Align(style.Center),
						style.Justify(style.SpaceBetween),
						style.Padding(theme.Space8, theme.Space12),
						style.Radius(theme.RowRadius),
						style.BorderWidth(theme.HairlineWidth),
						style.BorderColor(p.Border),
					).Children(func() {
						theme.Label(theme.Small, "Compact at", p.TextSecondary)
						ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
							theme.Tabular(theme.Label(theme.SmallStrong, formatContextTokens(s.CompactAtTokens), p.Text))
							if s.LimitKnown {
								theme.Tabular(theme.Label(theme.Small, "/ "+formatContextTokens(s.LimitTokens), p.TextMuted))
							}
						})
					})
				}
			})

			renderThreadUsageSection(st, threadID)

			theme.Divider()
			ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
				theme.Button("ctx-compact-"+threadID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: "Compact"}).
					OnClick(func() {
						cs.ShowContextPop.Set(false)
						if onCompact != nil {
							onCompact()
						}
					})
			})
		})
	})
}
