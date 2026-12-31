package mobile

import (
	"path"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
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
	raw     *ui.Signal[bool] // shows the call as the hub has it
	steps   *ui.Signal[bool] // shows all steps of its subagent
	from    *toolPage        // of the subagent whose step it is, or nil
}

func (sh *toolSheet) leaveHub() {
	sh.open.Set(false)
	sh.pages = nil
}

func (s *Shell) openToolCall(threadID, itemID string) {
	s.tool.show(threadID, itemID, nil)
}

func (sh *toolSheet) show(threadID, itemID string, from *toolPage) {
	key := state.ItemKey{ThreadID: threadID, ItemID: itemID}
	pg := sh.pages[key]
	if pg == nil {
		pg = &toolPage{key: key, loading: ui.NewSignal(false), raw: ui.NewSignal(false), steps: ui.NewSignal(false)}
		if sh.pages == nil {
			sh.pages = make(map[state.ItemKey]*toolPage)
		}
		sh.pages[key] = pg
	}
	pg.from = from
	sh.page.Set(pg)
	sh.open.Set(true)
}

func renderToolSheet(st *state.AppState, s *Shell) {
	sh := s.tool
	Sheet(s, sh.open, SheetSpec{Detents: []float32{0.9}, Label: "Tool call"}, func() {
		ui.DynamicOn(sh.page.Get, func(pg *toolPage) {
			if pg != nil {
				renderToolPage(st, s, pg)
			}
		})
	})
}

func renderToolPage(st *state.AppState, s *Shell, pg *toolPage) {
	sh := s.tool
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

	// Again once it ends: an agent may add to what it asked.
	ui.DynamicOn(func() protocol.TurnItemPhase { return item().Phase }, func(protocol.TurnItemPhase) {
		chat.LoadToolInput(st, phoneRunCall(st), pg.key.ThreadID, ui.Untrack(item))
	})
	names := panes.ToolNames(st, pg.key.ThreadID)
	track := func() {
		_ = st.Track(state.DomainData)
		_ = st.TrackThreadMessages(pg.key.ThreadID) // other threads' output may push this one out
	}
	ui.DynamicOn(func() titleParts { return newToolCall(item(), names).view }, func(title titleParts) {
		ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			if pg.from != nil {
				Button("mobile-tool-back", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "chevron.left", AccessLabel: "Back"}).OnClick(func() { sh.page.Set(pg.from) })
			}
			ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Role(ui.RoleHeading).Level(1).Label(title.head + title.tail).Children(func() {
				title.render(func(s string) ui.Element { return Label(SheetTitle, s, style.Color{}) })
			})
			Button("mobile-tool-done", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Done"}).OnClick(func() { sh.open.Set(false) })
		})
	})
	messageBody(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(16)).Children(func() {
			ui.DynamicOn(func() [2]string { c := newToolCall(item(), names); return [2]string{c.failure, c.took} }, func(c [2]string) {
				failure, took := c[0], c[1]
				if failure == "" && took == "" {
					return
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if failure != "" {
						Label(MetaStrong, failure, theme.Roles.DangerInk)
					}
					if took != "" {
						theme.Tabular(Label(Meta, took, theme.Roles.TextMuted))
					}
				})
			})
			ui.Show(pg.raw.Get, func() {
				ui.Dynamic(func() {
					track()
					codeWell(func() {
						for _, part := range chat.RawTool(st, pg.key.ThreadID, item()) {
							Label(Mono, part, theme.Roles.TextSecondary).Selectable()
						}
					})
				})
			}, func() {
				renderToolAsked(st, sh, pg, item, names)
				renderSubagentSteps(st, s, pg, names)
				ui.Show(func() bool {
					track()
					it := item()
					return it.Kind == protocol.TurnItemCommand || chat.HasToolOutput(st, pg.key.ThreadID, it)
				}, func() { renderToolOutput(st, pg, item, names, track) })
			})
			renderToolActions(st, pg, item, track)
		})
	})
}

// renderToolAsked shows what the call was asked to do.
func renderToolAsked(st *state.AppState, sh *toolSheet, pg *toolPage, item func() protocol.TurnItem, names toolview.Names) {
	type asked struct{ tool, title, summary, input string }
	ui.DynamicOn(func() asked {
		_ = st.Track(state.DomainData)
		it := item()
		return asked{it.ToolName, it.Title, it.InputSummary, chat.ToolInput(st, pg.key.ThreadID, it.ID)}
	}, func(a asked) {
		view := toolview.Of(ui.Untrack(item), a.input, names)
		if view.Command == "" && view.Old == "" && view.New == "" && len(view.Todos) == 0 && len(view.Fields) == 0 {
			return
		}
		ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
			if view.Command != "" {
				codeWell(func() { Label(Mono, view.Command, theme.Roles.Text).Selectable() })
			}
			if view.Old != "" || view.New != "" {
				codeWell(func() {
					for _, line := range toolview.Diff(view.Old, view.New) {
						ink := theme.Roles.TextSecondary
						switch line.Mark {
						case '-':
							ink = theme.Roles.DangerInk
						case '+':
							ink = theme.Roles.DiffAdd
						}
						Label(Mono, line.Text, ink).Selectable()
					}
				})
			}
			if len(view.Todos) > 0 {
				Group(func() {
					for _, todo := range view.Todos {
						ui.Row().Style(style.Width(style.Fill), style.Padding(10, ScreenMargin), style.Gap(rowGap)).Label(chat.TodoLabel(todo)).Children(func() {
							sign, tint, ink := chat.TodoSign(todo.State)
							theme.Icon(sign, IconRow, tint).Style(style.NoShrink(true))
							Label(Body, todo.Text, ink).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
						})
					}
				})
			}
			renderToolFields(view.Fields)
		})
	})
	ui.DynamicOnFunc(func() []string { return item().TouchedPaths }, func(paths []string) {
		if len(paths) == 0 {
			return
		}
		Group(func() {
			for _, file := range paths {
				name, folder := path.Base(file), path.Dir(names.Path(file))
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
}

// renderSubagentSteps shows what the subagent that the call started wrote,
// thought and did. A tap on a call shows it, and leads back.
func renderSubagentSteps(st *state.AppState, s *Shell, pg *toolPage, names toolview.Names) {
	steps := func() []protocol.TurnItem {
		steps, _ := chat.Steps(st, pg.key.ThreadID, pg.key.ItemID, pg.steps.Get())
		return steps
	}
	left := func() int {
		_, left := chat.Steps(st, pg.key.ThreadID, pg.key.ItemID, true)
		return left
	}
	ui.Show(func() bool { return len(steps()) > 0 }, func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			Label(MetaStrong, chat.SubagentSteps, theme.Roles.Text)
			ui.DynamicOn(func() string { return chat.EarlierSteps(left(), pg.steps.Get()) }, func(label string) {
				if label != "" {
					Button("mobile-tool-steps", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: label}).OnClick(func() { pg.steps.Set(!pg.steps.Peek()) })
				}
			})
			ui.For(steps, func(it protocol.TurnItem) string { return it.ID }, func(it protocol.TurnItem) {
				switch it.Kind {
				case protocol.TurnItemSubagentText:
					s.messageMarkdown(false, func(o *markdown.Options) { markdown.View(it.OutputPreview, o).Style(style.Width(style.Fill)) })
				case protocol.TurnItemSubagentThought:
					ui.Column().Style(style.Width(style.Fill)).Children(func() {
						renderThought(s, "reasoning-"+it.ID, func() string { return it.OutputPreview }, it.ID, chat.FindThinking)
					})
				default:
					call := newToolCall(it, names)
					Group(func() {
						GroupRow("mobile-tool-step-"+it.ID, GroupRowSpec{
							Leading: func() { IconTile(toolview.Of(it, "", names).Icon, nil) }, Title: call.title, Value: nonEmpty(call.failure, call.took), Chevron: true,
						}).OnClick(func() {
							mygo.Haptics.Selection()
							s.tool.show(pg.key.ThreadID, it.ID, pg)
						})
					})
				}
			})
		})
	})
}

func renderToolOutput(st *state.AppState, pg *toolPage, item func() protocol.TurnItem, names toolview.Names, track func()) {
	output := func() string {
		track()
		return chat.ToolOutput(st, pg.key.ThreadID, item())
	}
	failed := func() string { return item().Error }
	text := func() string {
		_, s := toolview.Result(output(), names)
		return s
	}
	hasFields := func() bool {
		f, _ := toolview.Result(output(), names)
		return len(f) > 0
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		Label(MetaStrong, "Result", theme.Roles.Text)
		ui.Show(hasFields, func() {
			ui.Dynamic(func() {
				f, _ := toolview.Result(output(), names)
				renderToolFields(f)
			})
		})
		ui.Show(func() bool { return !hasFields() || text() != "" || failed() != "" }, func() {
			codeWell(func() {
				ui.Show(func() bool { return text() != "" || !hasFields() && failed() == "" }, func() {
					LabelBind(Mono, func() string { return nonEmpty(text(), chat.NoOutputYet) }, style.Color{}).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary })).Selectable()
				})
				ui.Show(func() bool { return failed() != "" }, func() {
					LabelBind(Mono, func() string {
						if output() == "" || timeline.Halted(item()) != "" {
							return failed()
						}
						return "Error: " + failed()
					}, style.Color{}).Style(style.TextColor(func() style.Color {
						if timeline.Halted(item()) != "" {
							return theme.Current().TextSecondary
						}
						return theme.Current().DangerInk
					})).Selectable()
				})
			})
		})
	})
}

// renderToolActions is the last line of the sheet.
func renderToolActions(st *state.AppState, pg *toolPage, item func() protocol.TurnItem, track func()) {
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(4)).Children(func() {
		ui.Show(func() bool {
			track()
			return chat.OffersFullOutput(st, pg.key.ThreadID, item())
		}, func() {
			ui.DynamicOn(pg.loading.Get, func(loading bool) {
				Button("mobile-tool-load", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: chat.LoadFullOutput, Loading: loading, Disabled: loading}).OnClick(func() {
					if !loading {
						chat.LoadToolOutput(st, phoneRunCall(st), pg.key, pg.loading)
					}
				})
			})
		})
		ui.DynamicOn(pg.raw.Get, func(raw bool) {
			Button("mobile-tool-raw", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: chat.RawLabel(raw)}).OnClick(func() { pg.raw.Set(!raw) })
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
