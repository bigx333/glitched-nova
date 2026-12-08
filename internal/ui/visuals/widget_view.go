package visuals

import (
	"fmt"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

const (
	segmentedMaxOptions    = 4
	segmentedMaxLabelRunes = 14
)

// RenderWidget renders a frameless native MyGo view for spec bound to ws.
func RenderWidget(key string, spec visual.WidgetSpec, ws *WidgetState, p theme.Palette, threadID string, actions HostActions) ui.Element {
	if ws == nil {
		ws = NewWidgetState(key, spec.Version, spec.State, "", nil)
	}
	pal := resolvePalette(p)
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space8)).Children(func() {
		renderWidgetNode(key+"-root", spec.Root, ws, pal, threadID, actions)
		RenderActionConfirmBar(key+"-confirm", ws.PendingConfirm, func(act *PendingBridgeAction) {
			ws.PendingConfirm.Set(nil)
			executePendingBridgeAction(act, actions)
		}, func() {
			ws.PendingConfirm.Set(nil)
		})
	})
}

func renderWidgetNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) {
	if node.Key != "" {
		key = key + "-" + node.Key
	}
	if node.When != nil {
		cond := node.When
		ui.Show(func() bool {
			return visual.EvalCondition(cond, ws.Snapshot())
		}, func() {
			renderWidgetNodeBody(key, node, ws, pal, threadID, actions)
		})
		return
	}
	renderWidgetNodeBody(key, node, ws, pal, threadID, actions)
}

func renderWidgetNodeBody(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) {
	var el ui.Element
	switch node.Type {
	case visual.NodeColumn:
		el = renderColumnNode(key, node, ws, pal, threadID, actions)
	case visual.NodeRow:
		el = renderRowNode(key, node, ws, pal, threadID, actions)
	case visual.NodeGrid:
		el = renderGridNode(key, node, ws, pal, threadID, actions)
	case visual.NodeSection:
		el = renderSectionNode(key, node, ws, pal, threadID, actions)
	case visual.NodeDivider:
		el = ui.Box().Key(key).Style(s.Width(s.Fill), s.Padding(theme.Space4, 0)).Children(func() {
			theme.Divider()
		})
	case visual.NodeSpacer:
		h := float32(node.Gap)
		if h <= 0 && node.Grow <= 0 {
			h = theme.Space8
		}
		attrs := []s.Attr{}
		if h > 0 {
			attrs = append(attrs, s.Height(h), s.Width(h))
		}
		el = ui.Box().Key(key).Style(attrs...)
	case visual.NodeText:
		el = renderTextNode(key, node, ws, pal)
	case visual.NodeBadge:
		el = renderBadgeNode(key, node, ws, pal)
	case visual.NodeCallout:
		el = renderCalloutNode(key, node, ws, pal)
	case visual.NodeCode:
		el = renderCodeNode(key, node, ws, pal, actions)
	case visual.NodeKV:
		el = renderKVNode(key, node, ws, pal)
	case visual.NodeStat:
		el = renderStatNode(key, node, ws, pal)
	case visual.NodeProgress:
		el = renderProgressNode(key, node, ws, pal)
	case visual.NodeTable:
		el = renderTableNode(key, node, ws, pal)
	case visual.NodeChart:
		el = renderChartNode(key, node, ws, pal)
	case visual.NodeTabs:
		el = renderTabsNode(key, node, ws, pal)
	case visual.NodeToggle:
		el = renderToggleNode(key, node, ws, pal)
	case visual.NodeSlider:
		el = renderSliderNode(key, node, ws, pal)
	case visual.NodeSelect:
		el = renderSelectNode(key, node, ws, pal)
	case visual.NodeButton:
		el = renderButtonNode(key, node, ws, pal, threadID, actions)
	}
	if el.Valid() && node.Grow > 0 {
		el.Style(s.Grow(float32(node.Grow)))
	}
}

func renderColumnNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) ui.Element {
	gap := nodeGap(node.Gap, theme.Space8)
	attrs := []s.Attr{s.Width(s.Fill), s.Gap(gap)}
	if a, ok := mapAlign(node.Align); ok {
		attrs = append(attrs, s.Align(a))
	}
	if j, ok := mapJustify(node.Justify); ok {
		attrs = append(attrs, s.Justify(j))
	}
	return ui.Column().Key(key).Style(attrs...).Children(func() {
		for i, child := range node.Children {
			renderWidgetNode(fmt.Sprintf("%s-%d", key, i), child, ws, pal, threadID, actions)
		}
	})
}

func renderRowNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) ui.Element {
	gap := nodeGap(node.Gap, theme.Space8)
	attrs := []s.Attr{s.Width(s.Fill), s.Gap(gap)}
	if node.Wrap {
		attrs = append(attrs, s.Wrap(true))
	}
	if a, ok := mapAlign(node.Align); ok {
		attrs = append(attrs, s.Align(a))
	} else {
		attrs = append(attrs, s.Align(s.Center))
	}
	if j, ok := mapJustify(node.Justify); ok {
		attrs = append(attrs, s.Justify(j))
	}
	return ui.Row().Key(key).Style(attrs...).Children(func() {
		for i, child := range node.Children {
			renderWidgetNode(fmt.Sprintf("%s-%d", key, i), child, ws, pal, threadID, actions)
		}
	})
}

func renderGridNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) ui.Element {
	cols := clampInt(node.Columns, 1, 6)
	tracks := make([]s.Track, cols)
	for i := range cols {
		tracks[i] = s.Fr(1)
	}
	gap := nodeGap(node.Gap, theme.Space12)
	return ui.Box().Key(key).Style(
		s.Width(s.Fill),
		s.Columns(s.Tracks(tracks...)),
		s.Gap(gap),
	).Children(func() {
		for i, child := range node.Children {
			renderWidgetNode(fmt.Sprintf("%s-%d", key, i), child, ws, pal, threadID, actions)
		}
	})
}

func renderSectionNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) ui.Element {
	gap := nodeGap(node.Gap, theme.Space8)
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(gap), s.Padding(theme.Space4, 0)).Children(func() {
		if node.Title != "" || node.Subtitle != "" {
			ui.Column().Style(s.Width(s.Fill), s.Gap(theme.Space2)).Children(func() {
				if node.Title != "" {
					theme.Title.Apply(ui.Text(func() string {
						return visual.InterpolateText(node.Title, ws.Snapshot())
					})).Style(s.TextColor(pal.Text))
				}
				if node.Subtitle != "" {
					theme.Small.Apply(ui.Text(func() string {
						return visual.InterpolateText(node.Subtitle, ws.Snapshot())
					})).Style(s.TextColor(pal.TextMuted))
				}
			})
		}
		for i, child := range node.Children {
			renderWidgetNode(fmt.Sprintf("%s-%d", key, i), child, ws, pal, threadID, actions)
		}
	})
}

func renderTextNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	size := float32(13)
	switch node.Size {
	case "xs":
		size = 11
	case "sm":
		size = 12
	case "md":
		size = 13
	case "lg":
		size = 15
	case "xl":
		size = 18
	}
	weight := s.Weight(400)
	switch node.Weight {
	case "medium":
		weight = s.Weight(500)
	case "semibold":
		weight = s.Weight(600)
	case "bold":
		weight = s.Weight(700)
	}
	fg := toneColors(pal, node.Tone).Ink
	attrs := []s.Attr{
		s.FontSize(size),
		s.FontWeight(weight),
		s.TextColor(fg),
	}
	if node.Mono {
		attrs = append(attrs, s.Font("monospace"))
	}
	if node.Size == "lg" || node.Size == "xl" {
		attrs = append(attrs, s.LetterSpacing(-0.2))
	}
	return ui.Text(func() string {
		return visual.InterpolateText(node.Text, ws.Snapshot())
	}).Key(key).Style(attrs...)
}

func renderBadgeNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	tc := toneColors(pal, node.Tone)
	return ui.Row().Key(key).Style(
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Height(20),
		s.Padding(0, theme.Space8),
		s.Radius(theme.PillRadius),
		s.Background(tc.Soft),
		s.NoShrink(true),
	).Children(func() {
		theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
			return visual.InterpolateText(node.Text, ws.Snapshot())
		}))).Style(s.TextColor(tc.Ink), s.SingleLine(true))
	})
}

func renderCalloutNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	tone := node.Tone
	if tone == "" {
		tone = "accent"
	}
	tc := toneColors(pal, tone)
	return ui.Column().Key(key).Style(
		s.Width(s.Fill),
		s.Gap(theme.Space4),
		s.Padding(theme.Space8, theme.Space12),
		s.Background(tc.Soft),
		s.BorderWidth(0, 0, 0, 3),
		s.BorderColor(tc.Solid),
		s.Radius(0, theme.ControlRadius, theme.ControlRadius, 0),
	).Children(func() {
		if node.Title != "" {
			theme.BodyStrong.Apply(ui.Text(func() string {
				return visual.InterpolateText(node.Title, ws.Snapshot())
			})).Style(s.TextColor(tc.Ink))
		}
		if node.Text != "" {
			theme.Body.Apply(ui.Text(func() string {
				return visual.InterpolateText(node.Text, ws.Snapshot())
			})).Style(s.TextColor(pal.TextSecondary))
		}
	})
}

func renderCodeNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, actions HostActions) ui.Element {
	return ui.Column().Key(key).Style(
		s.Width(s.Fill),
		s.Gap(theme.Space6),
		s.Padding(theme.Space8, theme.Space12),
		s.Radius(theme.RowRadius),
		s.Background(pal.CodeBg),
		s.BorderWidth(theme.HairlineWidth),
		s.BorderColor(pal.Hairline),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			lang := node.Language
			if lang == "" {
				lang = "code"
			}
			theme.Caption.Apply(ui.Text(strings.ToUpper(lang))).Style(s.TextColor(pal.TextFaint))
			theme.Button(key+"-copy", theme.ButtonSpec{
				Variant: theme.ButtonGhost,
				Size:    theme.SizeCompact,
				Icon:    "doc.on.doc",
				Label:   "Copy",
				Tooltip: "Copy snippet",
			}).OnClick(func() {
				text := visual.InterpolateText(node.Text, ws.SnapshotUntracked())
				if actions.CopyText != nil {
					actions.CopyText(text)
				}
				if actions.NotifyToast != nil {
					actions.NotifyToast("Copied", "Snippet copied to clipboard")
				}
			})
		})
		theme.Mono.Apply(ui.Text(func() string {
			return visual.InterpolateText(node.Text, ws.Snapshot())
		})).Style(s.TextColor(pal.Text))
	})
}

func renderKVNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	return ui.Column().Key(key).Style(s.Width(s.Fill)).Children(func() {
		for i, item := range node.Items {
			it := item
			if i > 0 {
				theme.Divider()
			}
			ui.Row().Key(fmt.Sprintf("%s-%d", key, i)).Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(theme.Space12),
				s.Padding(theme.Space6, 0),
			).Children(func() {
				theme.Small.Apply(ui.Text(func() string {
					return visual.InterpolateText(it.Key, ws.Snapshot())
				})).Style(s.TextColor(pal.TextMuted))

				valAttrs := []s.Attr{s.TextColor(toneColors(pal, it.Tone).Ink)}
				if it.Mono {
					valAttrs = append(valAttrs, s.Font("monospace"))
				}
				theme.Tabular(theme.BodyStrong.Apply(ui.Text(func() string {
					return visual.InterpolateText(it.Value, ws.Snapshot())
				}))).Style(valAttrs...)
			})
		}
	})
}

func renderStatNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	valColor := pal.Text
	if node.Tone != "" {
		valColor = toneColors(pal, node.Tone).Ink
	}
	sparkCol := pal.Accent
	if node.Tone != "" {
		sparkCol = ToneColor(pal, node.Tone)
	}
	return ui.Column().Key(key).Style(
		s.Width(s.Fill),
		s.Gap(theme.Space4),
		s.Padding(theme.Space6, 0),
		s.BorderWidth(theme.HairlineWidth, 0, 0, 0),
		s.BorderColor(pal.Hairline),
	).Children(func() {
		theme.Caption.Apply(ui.Text(func() string {
			return strings.ToUpper(visual.InterpolateText(node.Label, ws.Snapshot()))
		})).Style(s.TextColor(pal.TextMuted), s.SingleLine(true))

		ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.Wrap(true)).Children(func() {
			theme.Tabular(ui.Text(func() string {
				snap := ws.Snapshot()
				if node.Expr != nil {
					if _, formatted, ok := visual.EvalScaleExpr(node.Expr, snap); ok {
						return formatted
					}
				}
				return visual.InterpolateText(node.Value, snap)
			})).Style(
				s.FontSize(22),
				s.FontWeight(s.Weight(600)),
				s.LetterSpacing(-0.4),
				s.TextColor(valColor),
				s.SingleLine(true),
			)

			if node.Delta != "" {
				dt := node.DeltaTone
				if dt == "" {
					dt = "muted"
				}
				tc := toneColors(pal, dt)
				ui.Row().Style(
					s.Height(20),
					s.Padding(0, theme.Space6),
					s.Radius(theme.PillRadius),
					s.Align(s.Center),
					s.Background(tc.Soft),
					s.NoShrink(true),
				).Children(func() {
					theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
						return visual.InterpolateText(node.Delta, ws.Snapshot())
					}))).Style(s.TextColor(tc.Ink), s.SingleLine(true))
				})
			}
		})

		if len(node.Sparkline) >= 2 {
			renderSparkline(key+"-spark", node.Sparkline, sparkCol)
		}
	})
}

func renderProgressNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	fillCol := pal.Accent
	if node.Tone != "" {
		fillCol = ToneColor(pal, node.Tone)
	}
	maxVal := node.Max
	if maxVal <= 0 {
		maxVal = 100
	}
	ratioFn := func() float64 {
		snap := ws.Snapshot()
		raw := node.Percent
		if node.Expr != nil {
			if val, _, ok := visual.EvalScaleExpr(node.Expr, snap); ok {
				raw = val
			}
		}
		if maxVal <= 0 {
			return 0
		}
		return max(0, min(1, raw/maxVal))
	}
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			if node.Label != "" {
				theme.Small.Apply(ui.Text(func() string {
					return visual.InterpolateText(node.Label, ws.Snapshot())
				})).Style(s.TextColor(pal.TextSecondary))
			}
			theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
				snap := ws.Snapshot()
				if node.Expr != nil {
					if _, formatted, ok := visual.EvalScaleExpr(node.Expr, snap); ok {
						return formatted
					}
				}
				pct := max(0, min(100, (node.Percent/maxVal)*100))
				return fmt.Sprintf("%.0f%%", pct)
			}))).Style(s.TextColor(pal.Text))
		})
		ui.ProgressBar(ratioFn).Style(
			s.Width(s.Fill),
			s.Height(6),
			s.Radius(3),
			s.Background(pal.Hover),
			s.TextColor(fillCol),
		)
	})
}

// shouldUseSegmentedTabs implements Zeron's adaptive tab rule: segmented control
// for <= 4 concise options (<= 14 chars each), dropdown select otherwise.
func shouldUseSegmentedTabs(opts []visual.Option) bool {
	if len(opts) == 0 || len(opts) > segmentedMaxOptions {
		return false
	}
	for _, opt := range opts {
		if utf8.RuneCountInString(opt.Label) > segmentedMaxLabelRunes {
			return false
		}
	}
	return true
}

func renderTabsNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	if !shouldUseSegmentedTabs(node.Options) {
		return renderSelectNode(key, node, ws, pal)
	}
	strSig := ws.StringSignal(node.StateKey)
	initIdx := optionIndex(node.Options, ws.PeekString(node.StateKey))
	if initIdx < 0 {
		initIdx = 0
	}
	idxSig := ui.NewSignal(initIdx)

	ui.Watch(idxSig.Get, func(idx, _ int) {
		if idx >= 0 && idx < len(node.Options) {
			val := node.Options[idx].Value
			ws.syncFromSignal(node.StateKey, val)
			if strSig.Peek() != val {
				strSig.Set(val)
			}
		}
	})
	ui.Watch(strSig.Get, func(val, _ string) {
		if idx := optionIndex(node.Options, val); idx >= 0 && idxSig.Peek() != idx {
			idxSig.Set(idx)
		}
	})

	labels := make([]string, len(node.Options))
	for i, opt := range node.Options {
		labels[i] = opt.Label
	}
	return theme.Segmented(idxSig, labels...).Key(key)
}

func renderToggleNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	boolSig := ws.BoolSignal(node.StateKey)
	ui.Watch(boolSig.Get, func(v, _ bool) {
		ws.syncFromSignal(node.StateKey, v)
	})
	labelText := node.Label
	if labelText == "" {
		labelText = node.Text
	}
	// Resolve static or initial label for accessible Switch name; if templated, pair with reactive Text.
	if !strings.Contains(labelText, "{{") {
		return ui.Switch(boolSig, labelText).Key(key).Style(s.TextColor(pal.Text))
	}
	return ui.Row().Key(key).Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
		ui.Switch(boolSig, "").Key(key + "-sw").Label(visual.InterpolateText(labelText, ws.SnapshotUntracked()))
		theme.Body.Apply(ui.Text(func() string {
			return visual.InterpolateText(labelText, ws.Snapshot())
		})).Style(s.TextColor(pal.Text))
	})
}

func renderSliderNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	floatSig := ws.FloatSignal(node.StateKey)
	ui.Watch(floatSig.Get, func(v, _ float64) {
		ws.syncFromSignal(node.StateKey, v)
	})
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
			if node.Label != "" {
				theme.Small.Apply(ui.Text(func() string {
					return visual.InterpolateText(node.Label, ws.Snapshot())
				})).Style(s.TextColor(pal.TextSecondary))
			}
			theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
				return formatChartValue(node.Prefix, floatSig.Get(), node.Decimals, node.Unit)
			}))).Style(s.TextColor(pal.Text))
		})
		var sliderEl ui.Element
		if node.Step > 0 {
			sliderEl = ui.StepSlider(floatSig, node.Min, node.Max, node.Step)
		} else {
			sliderEl = ui.Slider(floatSig, node.Min, node.Max)
		}
		aria := node.StateKey
		if node.Label != "" {
			aria = node.Label + " slider"
		}
		sliderEl.Key(key + "-track").Label(aria).Style(s.Width(s.Fill))
	})
}

func renderSelectNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	strSig := ws.StringSignal(node.StateKey)
	ui.Watch(strSig.Get, func(v, _ string) {
		ws.syncFromSignal(node.StateKey, v)
	})
	buildSelect := func() ui.Element {
		sel := ui.SelectBase(strSig)
		aria := node.Label
		if aria == "" {
			aria = node.StateKey
		}
		trigger := sel.Trigger.Key(key).Label(aria).Style(
			s.Height(theme.SizeDefault.Height()),
			s.MinWidth(140),
			s.Padding(0, theme.Space12),
			s.Gap(theme.Space8),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Radius(theme.ControlRadius),
			s.Background(pal.Card),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(pal.Border),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(s.Palette.SurfaceHover), s.BorderColor(s.Palette.BorderStrong)),
		)
		trigger.Children(func() {
			theme.SmallStrong.Apply(ui.Text(func() string {
				return optionLabel(node.Options, strSig.Get())
			})).Style(s.TextColor(pal.Text), s.SingleLine(true))
			theme.Icon("chevron.down", 12, pal.TextMuted)
		})
		sel.Popup(func(panel ui.Element) {
			theme.PopoverSurface(panel, pal).Style(
				s.Padding(theme.Space4),
				s.Gap(theme.Space2),
			)
			for i, opt := range node.Options {
				o := opt
				sel.Item(o.Value).Key(fmt.Sprintf("%s-opt-%d", key, i)).Label(o.Label).Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(theme.Space6),
					s.Padding(theme.Space6, theme.Space8),
					s.Radius(theme.ControlRadius-1),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).Children(func() {
					theme.SmallStrong.Apply(ui.Text(func() string {
						if strSig.Get() == o.Value {
							return "✓"
						}
						return ""
					})).Style(s.Width(12), s.TextColor(pal.AccentInk), s.NoShrink(true))
					theme.Small.Apply(ui.Text(o.Label)).Style(s.TextColor(pal.Text), s.SingleLine(true))
				})
			}
		})
		return trigger
	}
	if node.Label == "" {
		return buildSelect()
	}
	return ui.Row().Key(key+"-wrap").Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
		theme.Small.Apply(ui.Text(func() string {
			return visual.InterpolateText(node.Label, ws.Snapshot())
		})).Style(s.TextColor(pal.TextMuted))
		buildSelect()
	})
}

func renderButtonNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette, threadID string, actions HostActions) ui.Element {
	labelText := node.Label
	if labelText == "" {
		labelText = node.Text
	}
	variant := theme.ButtonSecondary
	switch strings.ToLower(node.Tone) {
	case "accent":
		variant = theme.ButtonPrimary
	case "danger":
		variant = theme.ButtonDanger
	case "muted", "faint":
		variant = theme.ButtonGhost
	}
	resolvedLabel := visual.InterpolateText(labelText, ws.SnapshotUntracked())
	btn := theme.Button(key, theme.ButtonSpec{
		Variant: variant,
		Size:    theme.SizeDefault,
		Icon:    node.Icon,
		Label:   resolvedLabel,
	})
	btn.OnClick(func() {
		if node.Action == nil {
			return
		}
		executeWidgetAction(node.Action, ws, threadID, actions)
	})
	return btn
}

func executeWidgetAction(act *visual.Action, ws *WidgetState, threadID string, actions HostActions) {
	snap := ws.SnapshotUntracked()
	switch act.Type {
	case visual.ActionSet:
		ws.Set(act.StateKey, act.Value)
	case visual.ActionSendPrompt:
		prompt := strings.TrimSpace(visual.InterpolateText(act.Prompt, snap))
		if prompt == "" {
			return
		}
		if act.Confirm {
			ws.PendingConfirm.Set(&PendingBridgeAction{
				Type:     "send_prompt",
				ThreadID: threadID,
				VisualID: ws.visualID,
				Prompt:   prompt,
				Summary:  prompt,
			})
			return
		}
		if actions.SendPrompt != nil {
			actions.SendPrompt(threadID, prompt)
		}
	case visual.ActionOpenFile:
		path := strings.TrimSpace(visual.InterpolateText(act.Path, snap))
		if path != "" && actions.OpenFile != nil {
			actions.OpenFile(threadID, path, act.Line)
		}
	case visual.ActionOpenURL:
		rawURL := strings.TrimSpace(visual.InterpolateText(act.URL, snap))
		if isSafeHTTPURL(rawURL) && actions.OpenURL != nil {
			actions.OpenURL(rawURL)
		}
	case visual.ActionCopy:
		text := visual.InterpolateText(act.Text, snap)
		if text != "" && actions.CopyText != nil {
			actions.CopyText(text)
		}
		if actions.NotifyToast != nil {
			actions.NotifyToast("Copied", "Copied to clipboard")
		}
	}
}

func resolvePalette(p theme.Palette) theme.Palette {
	if p != (theme.Palette{}) {
		return p
	}
	return ui.Untrack(theme.Current)
}

func nodeGap(gap int, fallback float32) float32 {
	if gap > 0 {
		return float32(gap)
	}
	return fallback
}

func mapAlign(v string) (s.Alignment, bool) {
	switch v {
	case "start":
		return s.Start, true
	case "center":
		return s.Center, true
	case "end":
		return s.End, true
	case "stretch":
		return s.Stretch, true
	default:
		return s.Start, false
	}
}

func mapJustify(v string) (s.Alignment, bool) {
	switch v {
	case "start":
		return s.Start, true
	case "center":
		return s.Center, true
	case "end":
		return s.End, true
	case "between":
		return s.SpaceBetween, true
	default:
		return s.Start, false
	}
}

func optionIndex(opts []visual.Option, val string) int {
	for i, opt := range opts {
		if opt.Value == val {
			return i
		}
	}
	return -1
}

func optionLabel(opts []visual.Option, val string) string {
	for _, opt := range opts {
		if opt.Value == val {
			return opt.Label
		}
	}
	if len(opts) > 0 {
		return opts[0].Label
	}
	return val
}
