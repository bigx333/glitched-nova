package mobile

import (
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/toolview"
)

// toolSheet shows all of a tool call: its argument, its files and its output.
type toolSheet struct {
	open  *ui.Signal[bool]
	page  *ui.Signal[*toolPage]
	pages map[state.ItemKey]*toolPage // as a load goes on without the sheet
}

type toolPage struct {
	key     state.ItemKey
	loading *ui.Signal[bool] // all of the output
}

func (sh *toolSheet) leaveHub() {
	sh.open.Set(false)
	sh.pages = nil
}

func (s *Shell) openToolCall(threadID, itemID string) {
	sh := s.tool
	key := state.ItemKey{ThreadID: threadID, ItemID: itemID}
	pg := sh.pages[key]
	if pg == nil {
		pg = &toolPage{key: key, loading: ui.NewSignal(false)}
		if sh.pages == nil {
			sh.pages = make(map[state.ItemKey]*toolPage)
		}
		sh.pages[key] = pg
	}
	sh.page.Set(pg)
	sh.open.Set(true)
}

func renderToolSheet(st *state.AppState, s *Shell) {
	sh := s.tool
	Sheet(s, sh.open, SheetSpec{Detents: []float32{0.9}, Label: "Tool call"}, func() {
		ui.DynamicOn(sh.page.Get, func(pg *toolPage) {
			if pg != nil {
				renderToolPage(st, sh, pg)
			}
		})
	})
}

func renderToolPage(st *state.AppState, sh *toolSheet, pg *toolPage) {
	var last protocol.TurnItem // stays if the call goes
	item := ui.NewMemoFunc(func() protocol.TurnItem {
		_ = st.Track(state.DomainData)
		_ = st.TrackThreadMessages(pg.key.ThreadID)
		items := st.TurnItemsFor(pg.key.ThreadID)
		if i := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.ID == pg.key.ItemID }); i >= 0 {
			last = items[i]
		}
		return last
	}, nil).Get

	ui.DynamicOn(func() string { return toolview.Of(item(), toolview.Input(item()), threadTitles(st)).Title }, func(title string) {
		messageHeader(title, func() {
			Button("mobile-tool-done", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Done"}).OnClick(func() { sh.open.Set(false) })
		})
	})
	messageBody(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
			ui.DynamicOn(func() toolCall { return newToolCall(item(), threadTitles(st)) }, func(call toolCall) {
				if call.failure != "" || call.took != "" {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						if call.failure != "" {
							Label(MetaStrong, call.failure, theme.Roles.DangerInk)
						}
						if call.took != "" {
							theme.Tabular(Label(Meta, call.took, theme.Roles.TextMuted))
						}
					})
				}
				it := ui.Untrack(item)
				view := toolview.Of(it, toolview.Input(it), threadTitles(st))
				if view.Command != "" {
					codeWell(func() { Label(Mono, view.Command, theme.Roles.Text).Selectable() })
				}
				if view.Old != "" || view.New != "" {
					codeWell(func() {
						if view.Old != "" {
							Label(Mono, "− "+strings.ReplaceAll(view.Old, "\n", "\n− "), theme.Roles.DiffDel).Selectable()
						}
						if view.New != "" {
							Label(Mono, "+ "+strings.ReplaceAll(view.New, "\n", "\n+ "), theme.Roles.DiffAdd).Selectable()
						}
					})
				}
				renderToolFields(view.Fields)
			})
			ui.DynamicOnFunc(func() []string { return item().TouchedPaths }, func(paths []string) {
				if len(paths) == 0 {
					return
				}
				Group(func() {
					for _, file := range paths {
						name, folder := path.Base(file), path.Dir(file)
						if folder == "." {
							folder = ""
						}
						GroupRow("mobile-tool-file-"+file, GroupRowSpec{
							Leading: func() { IconTile("doc.text", nil) }, Title: name, Subtitle: folder, Chevron: true, AccessLabel: "Open " + file,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							sh.open.Set(false)
							panes.OpenFileFromChat(st, pg.key.ThreadID, file, 0)
						})
					}
				})
			}, slices.Equal)
			ui.Show(func() bool {
				_ = st.Track(state.DomainData)
				_ = st.TrackThreadMessages(pg.key.ThreadID)
				it := item()
				return it.Kind == protocol.TurnItemCommand || chat.HasToolOutput(st, pg.key.ThreadID, it)
			}, func() { renderToolOutput(st, pg, item) })
		})
	})
}

func renderToolOutput(st *state.AppState, pg *toolPage, item func() protocol.TurnItem) {
	track := func() {
		_ = st.Track(state.DomainData)
		_ = st.TrackThreadMessages(pg.key.ThreadID) // other threads' output may push this one out
	}
	output := func() string {
		track()
		return chat.ToolOutput(st, pg.key.ThreadID, item())
	}
	failed := func() string { return item().Error }
	raw := ui.NewSignal(false)
	readable := func() bool {
		f, _ := toolview.Result(output(), nil)
		return !raw.Get() && len(f) > 0 && failed() == ""
	}
	Label(MetaStrong, "Result", theme.Roles.TextMuted)
	defer Button("mobile-tool-raw", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Raw"}).OnClick(func() { raw.Set(!raw.Peek()) })
	// Before the output, whose end may be far down.
	ui.Show(func() bool {
		track()
		return chat.OffersFullOutput(st, pg.key.ThreadID, item())
	}, func() {
		ui.DynamicOn(pg.loading.Get, func(loading bool) {
			Button("mobile-tool-load", ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: chat.LoadFullOutput, Loading: loading, Disabled: loading}).OnClick(func() {
				if !loading {
					chat.LoadToolOutput(st, phoneRunCall(st), pg.key, pg.loading)
				}
			})
		})
	})
	ui.Show(readable, func() {
		ui.Dynamic(func() {
			f, _ := toolview.Result(output(), threadTitles(st))
			renderToolFields(f)
		})
		return
	}, func() {
		codeWell(func() {
			ui.Show(func() bool { return output() != "" || failed() == "" }, func() {
				LabelBind(Mono, func() string { return nonEmpty(output(), chat.NoOutputYet) }, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary })).Selectable()
			})
			ui.Show(func() bool { return failed() != "" }, func() {
				LabelBind(Mono, func() string {
					if output() == "" {
						return failed()
					}
					return "Error: " + failed()
				}, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().DangerInk })).Selectable()
			})
		})
	})
}

// renderToolFields shows labelled lines.
func renderToolFields(fields []toolview.Field) {
	if len(fields) == 0 {
		return
	}
	Group(func() {
		for _, f := range fields {
			ui.Column().Style(style.Width(style.Fill), style.Padding(10, ScreenMargin), style.Gap(2)).Children(func() {
				Label(Meta, f.Label, theme.Roles.TextMuted)
				Label(Body, f.Value, theme.Roles.Text).Selectable()
			})
		}
	})
}

func codeWell(content func()) {
	ui.Column().Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Gap(8), style.Radius(RadiusControl),
		style.Background(func() style.Color { return theme.Current().CodeBg }),
	).Children(content)
}
