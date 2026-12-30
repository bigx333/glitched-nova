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

// List holds the artifacts of a thread or pull request, and follows them for
// as long as the screen that made it is there.
type List struct {
	Items   *ui.Signal[[]protocol.ThreadArtifact]
	Loaded  *ui.Signal[bool]   // the hub has answered
	Busy    *ui.Signal[bool]   // while Scan or Delete runs
	Message *ui.Signal[string] // why the list could not be read, or ""

	Reload func()
	Scan   func() // looks for new files in the thread's folder
	Delete func(id string)

	FilterScroll *ui.ScrollState // where the filter is, however often its row is built

	only  *ui.Signal[Type] // the type that shows alone, or 0
	extra *ui.Signal[int]  // rows shown past the first page
}

// OfPull asks for the artifacts of a pull request: those of its project's
// threads, else of the thread it is linked to. ok is false if it has neither.
func OfPull(pr *protocol.PullRequest) (q protocol.ArtifactListParams, ok bool) {
	if pr == nil || pr.Number == 0 || pr.ProjectID == "" && pr.LinkedThreadID == "" {
		return q, false
	}
	q = protocol.ArtifactListParams{ProjectID: pr.ProjectID, PRNumber: pr.Number, PRURL: pr.URL}
	if pr.ProjectID == "" {
		q.ThreadID = pr.LinkedThreadID
	}
	return q, true
}

// NewList reads the artifacts of q.
func NewList(st *state.AppState, q protocol.ArtifactListParams) *List {
	c := ui.Current()
	lifetime, dispose := context.WithCancel(context.Background())
	ui.OnCleanup(dispose)
	l := &List{
		Items:  ui.NewSignalFunc([]protocol.ThreadArtifact(nil), slices.Equal[[]protocol.ThreadArtifact]),
		Loaded: ui.NewSignal(false), Busy: ui.NewSignal(false), Message: ui.NewSignal(""),
		only: ui.NewSignal(Type(0)), extra: ui.NewSignal(0), FilterScroll: ui.NewScrollState(),
	}
	// Once the last file of the chosen type is gone, or none of another is left,
	// everything shows, also when some come back.
	ui.Watch(func() bool { return l.only.Get() != 0 && l.Chosen(l.Types()) < 0 }, func(gone, _ bool) {
		if gone {
			l.Choose(nil, -1)
		}
	})
	epoch := st.HubEpoch()
	var generation uint64
	var cancelLoad context.CancelFunc
	ui.OnCleanup(func() {
		if cancelLoad != nil {
			cancelLoad()
		}
	})
	l.Reload = func() {
		if cancelLoad != nil {
			cancelLoad()
		}
		generation++
		gen := generation
		backend := st.PinHub()
		if epoch != st.HubEpoch() { // another hub, which knows none of these
			epoch = st.HubEpoch()
			l.Items.Set(nil)
			l.Loaded.Set(false)
		}
		reqCtx, cancel := context.WithTimeout(lifetime, 15*time.Second)
		cancelLoad = cancel
		go func() {
			defer cancel()
			var res protocol.ArtifactListResult
			err := backend.Call(reqCtx, protocol.MethodArtifactList, q, &res)
			if errors.Is(err, state.ErrBackendUnavailable) || lifetime.Err() != nil || errors.Is(reqCtx.Err(), context.Canceled) {
				return
			}
			c.Post(func() {
				if lifetime.Err() != nil || generation != gen || epoch != st.HubEpoch() {
					return
				}
				if err != nil {
					l.Message.Set("Could not load artifacts")
					return
				}
				l.Message.Set("")
				l.Items.Set(res.Artifacts)
				l.Loaded.Set(true)
			})
		}()
	}
	type watchKey struct {
		seq      uint64
		conn     state.ConnectionStatus
		hubEpoch uint64
		stream   uint64 // hints may have been missed before it started again
	}
	ui.Watch(func() watchKey {
		st.Track(state.DomainArtifacts, state.DomainConnection)
		return watchKey{seq: st.ArtifactsSeq, conn: st.Connection, hubEpoch: st.HubEpoch(), stream: st.EventStreamSeq}
	}, func(_, _ watchKey) { l.Reload() })
	running := 0
	deleting := make(map[string]bool)
	mutate := func(id string) {
		if lifetime.Err() != nil || epoch != st.HubEpoch() {
			return
		}
		running++
		deleting[id] = id != ""
		backend, asked := st.PinHub(), epoch
		l.Busy.Set(true)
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
				running--
				l.Busy.Set(running > 0)
				if err != nil {
					delete(deleting, id)
				}
				if asked != st.HubEpoch() {
					return
				}
				if err != nil {
					st.PushToast(state.ToastError, "Could not update artifacts", err.Error())
					return
				}
				if len(result.Skipped) > 0 {
					st.PushToast(state.ToastInfo, "Some files were skipped", result.Skipped[0])
				}
				l.Reload()
			})
		}()
	}
	l.Scan = func() {
		if !l.Busy.Peek() {
			mutate("")
		}
	}
	l.Delete = func(id string) {
		// The question may be from before a switch to another hub. A yes to it
		// counts while a scan or another delete still runs.
		if !deleting[id] && slices.ContainsFunc(l.Items.Peek(), func(a protocol.ThreadArtifact) bool { return a.ID == id }) {
			mutate(id)
		}
	}
	return l
}

// Section lists the artifacts of a pane. A PR section is read-only and hidden
// when the PR has no linked verification files.
func Section(st *state.AppState, key string, q protocol.ArtifactListParams) {
	l := NewList(st, q)
	thread := q.PRNumber == 0
	types := ui.NewMemoFunc(l.Types, slices.Equal)
	type head struct {
		n   int
		msg string
	}
	ui.DynamicOn(func() head { return head{len(l.Items.Get()), l.Message.Get()} }, func(h head) {
		if !thread && h.n == 0 && h.msg == "" {
			return
		}
		spec := theme.SectionLabelSpec{Title: "Artifacts"}
		if h.n > 0 {
			spec.Count = fmt.Sprint(h.n)
		}
		if thread {
			spec.Trailing = func() {
				theme.Button(key+"-scan", theme.ButtonSpec{Label: "Scan", Icon: "arrow.clockwise", Size: theme.SizeCompact, Variant: theme.ButtonGhost, Tooltip: "Scan the thread’s artifacts folder"}).Disabled(l.Busy).OnClick(l.Scan)
			}
		}
		ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space4)).Children(func() {
			theme.SectionLabel(spec)
			if h.msg == "" && h.n == 0 {
				h.msg = "No screenshots, recordings or files yet."
			}
			if h.msg != "" {
				theme.Small.Apply(ui.Text(h.msg)).Style(s.Width(s.Fill), s.Padding(0, theme.Space8), s.TextColor(func() s.Color { return theme.Current().TextSecondary }))
			}
			ui.Dynamic(func() { filter(l, key, types.Get()) })
			ui.Dynamic(func() {
				v := l.View()
				for _, a := range v.Rows {
					var remove func()
					if thread {
						remove = func() { l.ConfirmDelete(st, a) }
					}
					row(st, key+"-"+a.ID, a, remove)
				}
				paging(l, key, v)
			})
		})
	})
}

// filter is the switch between the types, which looks as the crew's does. It
// scrolls where it doesn't fit, with the bar below it.
func filter(l *List, key string, types []TypeCount) {
	if len(types) == 0 {
		return
	}
	items := make([]theme.SegmentedItem, len(types))
	for i, c := range types {
		items[i].Label = fmt.Sprintf("%s %d", c.Type, c.N)
	}
	chosen := ui.NewSignal(ui.Untrack(func() int { return l.Chosen(types) }))
	ui.Watch(chosen.Get, func(i, _ int) { l.Choose(types, i) })
	ui.ScrollView().Key(key+"-filter-scroll").TrackScroll(l.FilterScroll).Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Width(s.Fill), s.NoShrink(true), s.Padding(0, 0, theme.Space8, theme.Space8)).Children(func() {
		theme.SegmentedToggle(chosen, theme.SizeCompact, items...).Key(key + "-filter").Label("Filter artifacts")
	})
}

func paging(l *List, key string, v View) {
	if v.Left == 0 && !v.Expanded {
		return
	}
	button := func(id, icon, label string, press func()) {
		theme.Button(key+"-"+id, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Label: label}).OnClick(press)
	}
	ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space4), s.Align(s.Center)).Children(func() {
		if v.Left > 0 {
			button("more", "chevron.down", fmt.Sprintf("Show more (%d left)", v.Left), l.ShowMore)
		}
		if v.Expanded {
			button("less", "chevron.up", "Show less", l.ShowLess)
		}
	})
}

// Metadata is the size of an artifact, and how long a recording is.
func Metadata(a protocol.ThreadArtifact) string {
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
	loading := ui.NewSignal(false)
	ctx, cancel := context.WithCancel(context.Background())
	ui.OnCleanup(cancel)
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space4)).Children(func() {
		theme.ListRow(key+"-open", theme.ListRowSpec{Height: theme.RowHeightTwoLine}).
			Style(s.Width(0), s.Grow(1), s.MinWidth(0)).
			Label("Open " + a.FileName).Tooltip(a.FileName).Disabled(loading).
			OnClick(func() { Open(ctx, st, a, loading) }).Children(func() {
			ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
				theme.BodyStrong.Apply(ui.Text(a.FileName)).Style(s.Width(s.Fill), s.SingleLine(true), s.TextColor(s.Palette.Text))
				ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space6), s.Align(s.Center)).Children(func() {
					theme.NeutralChip(KindName(a.Kind))
					theme.Tabular(theme.Small.Apply(ui.Text(Metadata(a)))).Style(s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.TextColor(func() s.Color { return theme.Current().TextSecondary }))
				})
			})
		})
		if remove != nil {
			theme.Button(key+"-delete", theme.ButtonSpec{Size: theme.SizeCompact, Variant: theme.ButtonDanger, Icon: "trash", Tooltip: "Delete " + a.FileName}).OnClick(remove)
		}
	})
}

// KindName is what a kind of artifact is called.
func KindName(k protocol.ArtifactKind) string {
	return map[protocol.ArtifactKind]string{protocol.ArtifactScreenshot: "Screenshot", protocol.ArtifactRecording: "Recording", protocol.ArtifactFile: "File"}[k]
}
