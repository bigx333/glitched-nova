// Package artifacts renders the shared thread and pull request capture list.
package artifacts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Section owns its requests for the lifetime of the pane. A PR section is
// read-only and hidden when the PR has no linked verification files.
func Section(st *state.AppState, key string, q protocol.ArtifactListParams) {
	c := ui.Current()
	backend := st.Backend
	lifetime, dispose := context.WithCancel(context.Background())
	ui.OnCleanup(dispose)
	list := ui.NewSignalFunc([]protocol.ThreadArtifact(nil), slices.Equal[[]protocol.ThreadArtifact])
	busy := ui.NewSignal(false)
	message := ui.NewSignal("")
	thread := q.PRNumber == 0
	var generation uint64
	var cancelLoad context.CancelFunc
	ui.OnCleanup(func() {
		if cancelLoad != nil {
			cancelLoad()
		}
	})
	load := func() {
		if cancelLoad != nil {
			cancelLoad()
		}
		generation++
		gen := generation
		reqCtx, cancel := context.WithTimeout(lifetime, 15*time.Second)
		cancelLoad = cancel
		go func() {
			defer cancel()
			var res protocol.ArtifactListResult
			err := backend.Call(reqCtx, protocol.MethodArtifactList, q, &res)
			if errors.Is(err, state.ErrBackendUnavailable) || lifetime.Err() != nil || reqCtx.Err() != nil {
				return
			}
			c.Post(func() {
				if lifetime.Err() != nil || generation != gen {
					return
				}
				if err != nil {
					message.Set("Could not load artifacts")
					return
				}
				message.Set("")
				list.Set(res.Artifacts)
			})
		}()
	}
	type watchKey struct {
		seq      uint64
		conn     state.ConnectionStatus
		hubEpoch uint64
	}
	ui.Watch(func() watchKey {
		st.Track(state.DomainArtifacts, state.DomainConnection)
		return watchKey{seq: st.ArtifactsSeq, conn: st.Connection, hubEpoch: st.HubEpoch()}
	}, func(_, _ watchKey) { load() })
	mutate := func(id string) {
		if busy.Peek() {
			return
		}
		busy.Set(true)
		go func() {
			ctx, cancel := context.WithTimeout(lifetime, time.Minute)
			defer cancel()
			var err error
			var result protocol.ArtifactListResult
			if id == "" {
				err = backend.Call(ctx, protocol.MethodArtifactScan, protocol.ArtifactScanParams{ThreadID: q.ThreadID}, &result)
			} else {
				err = backend.Call(ctx, protocol.MethodArtifactDelete, protocol.ArtifactDeleteParams{ID: id}, &protocol.OKResult{})
			}
			c.Post(func() {
				if lifetime.Err() != nil {
					return
				}
				busy.Set(false)
				if err != nil {
					st.PushToast(state.ToastError, "Could not update artifacts", err.Error())
					return
				}
				if len(result.Skipped) > 0 {
					st.PushToast(state.ToastInfo, "Some files were skipped", result.Skipped[0])
				}
				load()
			})
		}()
	}
	ui.Dynamic(func() {
		items := list.Get()
		msg := message.Get()
		if !thread && len(items) == 0 && msg == "" {
			return
		}
		spec := theme.SectionLabelSpec{Title: "Artifacts"}
		if len(items) > 0 {
			spec.Count = fmt.Sprint(len(items))
		}
		if thread {
			spec.Trailing = func() {
				theme.Button(key+"-scan", theme.ButtonSpec{Label: "Scan", Icon: "arrow.clockwise", Size: theme.SizeCompact, Variant: theme.ButtonGhost, Tooltip: "Scan the thread’s artifacts folder"}).Disabled(busy).OnClick(func() { mutate("") })
			}
		}
		ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(spec)
			if msg == "" && len(items) == 0 {
				msg = "No screenshots, recordings or files yet."
			}
			if msg != "" {
				theme.Small.Apply(ui.Text(msg)).Style(s.Width(s.Fill), s.Padding(0, theme.Space8), s.TextColor(func() s.Color { return theme.Current().TextSecondary }))
			}
			for _, a := range items {
				var remove func()
				if thread {
					remove = func() { mutate(a.ID) }
				}
				row(st, key+"-"+a.ID, a, remove)
			}
		})
	})
}

func metadata(a protocol.ThreadArtifact) string {
	size := fmt.Sprintf("%d B", a.SizeBytes)
	if a.SizeBytes >= 1<<20 {
		size = fmt.Sprintf("%.1f MiB", float64(a.SizeBytes)/(1<<20))
	} else if a.SizeBytes >= 1024 {
		size = fmt.Sprintf("%.1f KiB", float64(a.SizeBytes)/1024)
	}
	if a.DurationSeconds > 0 {
		sec := int(a.DurationSeconds + 0.5)
		size += fmt.Sprintf(" · %d:%02d", sec/60, sec%60)
	}
	return size
}

func row(st *state.AppState, key string, a protocol.ThreadArtifact, remove func()) {
	kind := map[protocol.ArtifactKind]string{protocol.ArtifactScreenshot: "Screenshot", protocol.ArtifactRecording: "Recording", protocol.ArtifactFile: "File"}[a.Kind]
	preview := ui.NewSignal[ui.ImageSource](nil)
	loading := ui.NewSignal(false)
	ctx, cancel := context.WithCancel(context.Background())
	ui.OnCleanup(cancel)
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space4)).Children(func() {
		theme.ListRow(key+"-open", theme.ListRowSpec{Height: theme.RowHeightTwoLine}).
			Style(s.Width(0), s.Grow(1), s.MinWidth(0)).
			Label("Open " + a.FileName).Tooltip(a.FileName).Disabled(loading).
			OnClick(func() {
				if preview.Peek() != nil {
					preview.Set(nil)
					return
				}
				open(ctx, st, a, preview, loading)
			}).Children(func() {
			ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
				theme.BodyStrong.Apply(ui.Text(a.FileName)).Style(s.Width(s.Fill), s.SingleLine(true), s.TextColor(s.Palette.Text))
				ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space6), s.Align(s.Center)).Children(func() {
					theme.NeutralChip(kind)
					theme.Tabular(theme.Small.Apply(ui.Text(metadata(a)))).Style(s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.TextColor(func() s.Color { return theme.Current().TextSecondary }))
				})
			})
		})
		if remove != nil {
			theme.Button(key+"-delete", theme.ButtonSpec{Size: theme.SizeCompact, Variant: theme.ButtonDanger, Icon: "trash", Tooltip: "Delete " + a.FileName}).OnClick(remove)
		}
	})
	ui.Show(func() bool { return preview.Get() != nil }, func() {
		image := func() ui.Element {
			return ui.Image(preview.Get).Fit(ui.Contain).Style(s.Width(s.Fill), s.Height(theme.SidebarDefaultWidth), s.Radius(theme.CardRadius)).Label("Preview " + a.FileName)
		}
		if st.VisualRuntime == nil {
			image()
			return
		}
		ui.ButtonBase().Key(key+"-enlarge").Label("Enlarge "+a.FileName).Style(
			s.Width(s.Fill),
			s.Radius(theme.CardRadius),
			s.Overflow(s.Clip),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(s.Palette.Border),
			s.Hover(s.BorderColor(s.Palette.BorderStrong)),
			s.Cursor(s.CursorZoomIn),
		).OnClick(func() {
			st.VisualRuntime.OpenImageLightbox("artifact-"+a.SHA256, preview.Peek(), a.FileName)
		}).Children(func() {
			image()
			ui.Row().Style(
				s.Position(s.Absolute),
				s.Top(theme.Space8),
				s.Right(theme.Space8),
				s.Align(s.Center),
				s.Gap(theme.Space4),
				s.Padding(theme.Space4, theme.Space8),
				s.Radius(theme.RowRadius),
				s.Background(func() s.Color { return theme.Current().Popover }),
				s.BorderWidth(theme.HairlineWidth),
				s.BorderColor(func() s.Color { return theme.Current().Border }),
			).Children(func() {
				theme.Icon("arrow.up.left.and.arrow.down.right", theme.IconControl, s.Palette.Text)
				theme.SmallStrong.Apply(ui.Text("Enlarge")).Style(s.TextColor(func() s.Color { return theme.Current().Text }))
			})
		})
	})
}
