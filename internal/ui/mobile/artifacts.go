package mobile

import (
	"context"
	"fmt"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/artifacts"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const artifactsPage = "artifacts"

func init() {
	registerPage(phonePage{Key: artifactsPage, Title: "Artifacts", InThread: true, Render: renderArtifactsPage})
}

// renderArtifactsPage lists the screenshots, recordings and files of a thread.
func renderArtifactsPage(st *state.AppState, s *Shell, threadID string) {
	scroll := s.screenScroll(st)
	list := artifacts.NewList(st, protocol.ArtifactListParams{ThreadID: threadID})
	pulled := ui.NewSignal(false)
	ui.Watch(list.Busy.Get, func(on, _ bool) {
		if !on {
			pulled.Set(false)
		}
	})
	ui.ScrollView().Key("mobile-artifacts-scroll").TrackScroll(scroll).
		PullToRefresh(pulled, func() {
			pulled.Set(true)
			list.Scan()
		}).
		Style(style.Width(style.Fill), style.Height(style.Fill)).
		Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
				ui.Dynamic(func() {
					if why := list.Message.Get(); why != "" {
						Notice(theme.ToneWarning, why)
					} else if issuesOffline(st) {
						Notice(theme.ToneWarning, "Not connected to the hub.")
					}
				})
				has := func() bool { return len(list.Items.Get()) > 0 }
				ui.Show(has, func() { artifactRows(st, list, true) })
				ui.Dynamic(func() {
					switch {
					case has():
					case list.Loaded.Get():
						EmptyState(theme.EmptyStateSpec{Icon: "photo", Title: "No artifacts", Body: "No screenshots, recordings or files yet."})
					case list.Message.Get() == "" && !issuesOffline(st):
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(48)).Children(func() {
							theme.Spinner(24, style.Palette.Accent)
						})
					}
				})
				ui.DynamicOn(list.Busy.Get, func(busy bool) {
					Button("mobile-artifacts-scan", ButtonSpec{
						Variant: ButtonTonal, Tone: theme.ToneNeutral, Icon: "arrow.clockwise", Label: "Scan",
						AccessLabel: "Scan the thread’s artifacts folder", Loading: busy, Disabled: busy,
					}).OnClick(list.Scan)
				})
			})
		})
}

// artifactRows shows what list has, with the filter and paging that the
// desktop's section has too.
func artifactRows(st *state.AppState, list *artifacts.List, deletes bool) {
	types := ui.NewMemoFunc(list.Types, slices.Equal)
	ui.Column().Style(style.Width(style.Fill)).Children(func() {
		ui.Show(func() bool { return len(types.Get()) > 0 }, func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(0, 0, LabelGap, 0), style.NoShrink(true)).Children(func() {
				SegmentedToggle("artifacts-filter", list.FilterScroll, func() []Segment {
					var out []Segment
					for _, c := range types.Get() {
						out = append(out, Segment{Label: c.Type.String(), Count: fmt.Sprint(c.N), AccessLabel: fmt.Sprintf("%s artifacts, %d", c.Type, c.N)})
					}
					return out
				}, func() int { return list.Chosen(types.Get()) }, func(i int) { list.Choose(types.Peek(), i) })
			})
		})
		ui.Dynamic(func() {
			v := list.View()
			Group(func() {
				for _, a := range v.Rows {
					artifactRow(st, list, a, deletes)
				}
			})
			renderPaging("artifacts", v.Left, v.Expanded, list.ShowMore, list.ShowLess)
		})
	})
}

// artifactRow is an artifact in a Group. Only its thread's page deletes it.
func artifactRow(st *state.AppState, list *artifacts.List, a protocol.ThreadArtifact, deletes bool) {
	loading := ui.NewSignal(false)
	ctx, cancel := context.WithCancel(context.Background())
	ui.OnCleanup(cancel)
	icon := map[protocol.ArtifactKind]string{protocol.ArtifactScreenshot: "photo", protocol.ArtifactRecording: "play"}[a.Kind]
	GroupRow("artifact-"+a.ID, GroupRowSpec{
		Leading:     func() { IconTile(nonEmpty(icon, "doc"), nil) },
		Title:       a.FileName,
		Subtitle:    artifacts.KindName(a.Kind) + " · " + artifacts.Metadata(a),
		AccessLabel: "Open " + a.FileName,
		Trailing: func() {
			if !deletes {
				return
			}
			ui.DynamicOn(func() bool { return loading.Get() || list.Busy.Get() }, func(busy bool) {
				Button("artifact-delete-"+a.ID, ButtonSpec{
					Variant: ButtonGhost, Compact: true, Icon: "trash", AccessLabel: "Delete " + a.FileName, Loading: loading.Peek(), Disabled: busy,
				}).OnClick(func() {
					list.ConfirmDelete(st, a)
				})
			})
		},
	}).Disabled(loading).OnClick(func() {
		mygo.Haptics.Selection()
		artifacts.Open(ctx, st, a, loading)
	})
}
