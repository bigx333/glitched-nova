package pages

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/artifacts"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/prcontrols"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type pullDetailTab string

const (
	pullFilesWidth = 272 // the Diff tab's list of files
	pullChatWidth  = 340
	// pullMainMin is what the page needs beside the chat: the list of files,
	// and the switch of the review box with its padding.
	pullMainMin = pullFilesWidth + 314
)

const (
	pullTabOverview pullDetailTab = "overview"
	pullTabGuide    pullDetailTab = "guide"
	pullTabDiff     pullDetailTab = "diff"
)

// pullsPageState is what the page shows of the pull requests.
type pullsPageState struct {
	*pulls.State

	SelectedPullID *ui.Signal[string]
	DetailTab      *ui.Signal[pullDetailTab]
	DiffLayout     *ui.Signal[int] // 0=Split, 1=Unified
	ChatPanelOpen  *ui.Signal[bool]
	NewModalOpen   *ui.Signal[bool]

	ListScroll   *ui.ScrollState
	DetailScroll *ui.ScrollState
	SearchEl     ui.Element
}

func newPullsPageState() pullsPageState {
	return pullsPageState{
		State:          pulls.New(),
		SelectedPullID: ui.NewSignal(""),
		DetailTab:      ui.NewSignal(pullTabOverview),
		DiffLayout:     ui.NewSignal(0),
		ChatPanelOpen:  ui.NewSignal(false),
		NewModalOpen:   ui.NewSignal(false),
		ListScroll:     ui.NewScrollState(),
		DetailScroll:   ui.NewScrollState(),
	}
}

// RenderPulls renders Nova's local `gh`-backed Pull Request dashboard and
// 3-tab PR Detail view (Overview, Guide, Diff) with ChatWithNova panel.
func (p *Pages) RenderPulls(st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(st)
	pal := pagePalette(st)
	p.forHub(st)
	ps := &p.Pulls
	ui.Watch(func() string {
		st.Track(state.DomainNav)
		r := st.ActiveRoute()
		if r.Kind == state.RoutePullDetail {
			return r.ID
		}
		return ""
	}, func(id, _ string) {
		if id != "" {
			ps.SelectedPullID.Set(id)
		}
	})

	// Clear SelectedPullID if PR is removed from st.Pulls.
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		sel := ps.SelectedPullID.Get()
		return sel != "" && !slices.ContainsFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == sel })
	}, func(gone, _ bool) {
		if gone {
			ps.SelectedPullID.Set("")
		}
	})

	ps.KeepFresh(st, ps.SelectedPullID.Get)

	root := pageShell("page-pulls", pal)
	root.Children(func() {
		ui.DynamicOn(func() string {
			st.Track(state.DomainData)
			sel := ps.SelectedPullID.Get()
			if sel != "" && slices.ContainsFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == sel }) {
				return sel
			}
			return ""
		}, func(selID string) {
			if selID != "" {
				p.renderPullDetailView(st, selID, pal)
				return
			}
			p.renderPullListView(st, pal)
		})

		renderNewPRModal(st, ps, pal)
	})

	return root
}

func (p *Pages) renderPullListView(st *state.AppState, pal *ui.Memo[theme.Palette]) {
	c := ui.Current()
	ps := &p.Pulls
	pulls.KeepListed(st)
	listState := ui.NewMemo(func() pulls.ListState {
		st.Track(state.DomainData)
		return pulls.ListStateOf(st)
	})
	filtered := ui.NewMemoFunc(func() []protocol.PullRequest {
		st.Track(state.DomainData)
		return ps.Filtered(st.Pulls)
	}, nil)

	pageToolbar("pulls-toolbar", pal, func() {
		toolbarGroup(func() {
			pageSearch("pr-search", ps.Search, &ps.SearchEl, "Filter PRs by title, branch, repo...", 280)
			ghostActionButton("pr-refresh", "arrow.clockwise", "Refresh", func() {
				pulls.Refresh(st, c.Now())
			})
		})
		pageAction("pr-new-btn", "plus", "New PR", func() bool {
			return len(filtered.Get()) > 0
		}, func() {
			ps.NewModalOpen.Set(true)
		})
	})

	counts := ui.NewMemo(func() pulls.Counts {
		st.Track(state.DomainData)
		return pulls.Count(st.Pulls)
	})
	pageTabRow("pulls-tabs", pal, func() {
		for _, t := range []struct {
			key, label string
			tab        pulls.Filter
			count      func(pulls.Counts) int
		}{
			{"pr-tab-open", "Open", pulls.FilterOpen, func(c pulls.Counts) int { return c.Open }},
			{"pr-tab-draft", "Draft", pulls.FilterDraft, func(c pulls.Counts) int { return c.Draft }},
			{"pr-tab-merged", "Merged", pulls.FilterMerged, func(c pulls.Counts) int { return c.Merged }},
			{"pr-tab-all", "All", pulls.FilterAll, func(c pulls.Counts) int { return c.All }},
		} {
			tab := t.tab
			getCount := t.count
			pageTab(pageTabSpec{
				Key: t.key, Group: "pulls", Label: t.label,
				Count:  func() string { return fmt.Sprintf("%d", getCount(counts.Get())) },
				Active: func() bool { return ps.Filter.Get() == tab },
				OnClick: func() {
					ps.Filter.Set(tab)
				},
			}, pal)
		}
	})

	ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
		type emptyKey struct {
			hasAny bool
			list   pulls.ListState
		}
		ui.DynamicOn(func() emptyKey {
			st.Track(state.DomainData)
			return emptyKey{len(st.Pulls) > 0, listState.Get()}
		}, func(k emptyKey) {
			hasAny := k.hasAny
			spec := theme.EmptyStateSpec{
				Icon:  "arrow.triangle.pull",
				Title: "No pull requests",
				Body:  "Pull requests for this project come from the local gh CLI. Refresh to sync them, or open one from a branch.",
				Action: func() {
					primaryActionButton("pr-empty-new", "plus", "New PR", func() {
						ps.NewModalOpen.Set(true)
					})
				},
				Hints: []theme.EmptyHint{
					{Keys: []string{"⌘", "K"}, Text: "Jump to a pull request by number or title"},
					{Keys: []string{"⌘", "N"}, Text: "Start a thread that opens a pull request"},
				},
			}
			if hasAny {
				spec.Title = "No pull requests here"
				spec.Body = "Nothing in this view matches. Try another tab or clear the filter."
				spec.Hints = nil
			}
			switch {
			case k.list.Loading:
				spec.Title, spec.Body, spec.Hints = "Loading pull requests…", "The gh CLI is asked about each project.", nil
			case k.list.Problem != "":
				spec.Title, spec.Body, spec.Hints = "Couldn't load all pull requests", k.list.Problem, nil
			}
			if k.list.Missing != "" {
				spec.Body += "\n" + k.list.Missing
			}
			theme.EmptyStateWith(spec)
		})
	}, func() {
		compact := listHeader("pr-list-hdr", "", func() string {
			return fmt.Sprintf("%d pull requests", len(filtered.Get()))
		}, nil, nil, func() {
			columnTitle("Repository / Branch", colWhere)
			columnTitle("Checks", colPriority)
			columnTitle("Changes", colDiff)
			columnTitle("Author", colAssignee)
			columnTitle("Updated", colDate)
		}, pal, 1070)

		ui.DynamicOn(func() string { return listState.Get().Missing }, func(gone string) {
			if gone != "" {
				ui.Row().Key("pr-list-missing").Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space16), s.NoShrink(true)).Children(func() {
					theme.Small.Apply(ui.Text(gone)).Style(s.TextColor(func() s.Color { return pal.Get().Tone(theme.ToneWarning).Ink }), s.Width(s.Fill))
				})
			}
		})
		pageList("pr-list-scroll", ps.ListScroll).Children(func() {
			ui.Dynamic(func() {
				p := pal.Get()
				list := filtered.Get()
				narrow := compact.Get()
				for _, grp := range pulls.Groups(p, list) {
					g := grp
					ui.Column().Key("pr-grp-" + g.Key).Style(s.Width(s.Fill)).Children(func() {
						groupLabel("pr-grp-hdr-"+g.Key, g.Title, len(g.Items), g.Dot)
						ui.Column().Key("pr-grp-rows-" + g.Key).Style(s.Width(s.Fill)).Children(func() {
							for _, pr := range g.Items {
								renderPullRow(st, ps, pr, pal, narrow)
							}
						})
					})
				}
			})
		})
	})
}

func renderPullRow(st *state.AppState, ps *pullsPageState, item protocol.PullRequest, pal *ui.Memo[theme.Palette], narrow bool) {
	row := theme.ListRow("pr-row-"+item.ID, theme.ListRowSpec{Height: recordHeight(narrow)}).Label(item.Title)
	row.OnClick(func() {
		ps.SelectedPullID.Set(item.ID)
		ps.DetailTab.Set(pullTabOverview)
		if d := ps.Drafts(item.ID); strings.TrimSpace(d.Review.Peek()) == "" {
			d.File.Set("") // the first; what is written stays with its file
		}
		ps.FetchDetail(st, item, false)
	})
	row.Children(func() {
		ui.DynamicOn(func() s.Color { return pulls.StateTone(pal.Get(), item).Solid }, func(c s.Color) {
			theme.Icon("arrow.triangle.pull", theme.IconRow, c)
		})
		code := fmt.Sprintf("#%d", item.Number)
		if !narrow {
			codeCell(code)
		}
		recordLines(narrow, func() {
			rowTitle(item.Title)
			if narrow {
				ui.Spacer()
				dateCell(item.UpdatedAt)
			}
		}, func() {
			if narrow {
				theme.Label(theme.Readout, code, s.Palette.TextMuted).Style(s.SingleLine(true), s.NoShrink(true))
			}
			if why := pulls.Conflicts(&item); why != "" {
				theme.TonalChip(theme.ToneWarning, why).Style(s.NoShrink(true))
			}
			if !narrow || len(item.Labels) > 0 {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
					ui.DynamicOn(func() s.Color { return pal.Get().Info }, func(c s.Color) {
						hues := make([]s.Color, len(item.Labels))
						for i := range hues {
							hues[i] = c
						}
						dotChips(item.Labels, hues)
					})
				})
			}
			if narrow {
				recordMeta(item.RepoFullName + " · " + item.HeadBranch + " → " + item.BaseBranch)
				ui.Spacer()
			} else {
				ui.Spacer()
				// The head branch gives way first, so the target always shows.
				ui.Row().Style(s.Width(colWhere), s.Justify(s.End), s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
					recordMeta(item.RepoFullName + " · " + item.HeadBranch)
					theme.Small.Apply(ui.Text("→ "+item.BaseBranch)).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true), s.MaxWidth(colWhere/2)).Tooltip(item.BaseBranch)
				})
			}
			if !narrow || len(item.Checks) > 0 {
				attrs := []s.Attr{s.Align(s.Center), s.Justify(s.End), s.Gap(theme.Space6), s.NoShrink(true)}
				if !narrow {
					attrs = append(attrs, s.Width(colPriority))
				}
				ui.Row().Style(attrs...).Children(func() {
					sum := pulls.SummarizeChecks(item.Checks)
					if sum.Label == "" {
						return
					}
					if sum.Failed > 0 {
						theme.TonalChip(sum.Tone, sum.Label)
						return
					}
					ui.DynamicOn(func() s.Color { return pal.Get().Tone(sum.Tone).Solid }, func(c s.Color) {
						theme.Icon(sum.Icon, 12, c)
					})
					theme.Tabular(theme.Readout.Apply(ui.Text(sum.Label))).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }))
				})
			}
			if !narrow || item.Additions > 0 || item.Deletions > 0 {
				attrs := []s.Attr{s.Justify(s.End), s.NoShrink(true)}
				if !narrow {
					attrs = append(attrs, s.Width(colDiff))
				}
				ui.Row().Style(attrs...).Children(func() {
					if item.Additions > 0 || item.Deletions > 0 {
						diffStat(item.Additions, item.Deletions)
					}
				})
			}
			author := ""
			if item.Author != "" {
				author = "@" + item.Author
			}
			if narrow {
				if author != "" {
					recordMeta(author).Style(s.MaxWidth(colAssignee))
				}
			} else {
				cell(theme.Small, author, s.Palette.TextMuted, colAssignee)
				dateCell(item.UpdatedAt)
			}
		})
	})
}

func (p *Pages) renderPullDetailView(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest { return pulls.Find(st, prID) }
	pr := findPR()
	if pr == nil {
		return
	}

	// Bar: back, state, number and branches; Chat with Nova on the right.
	pageToolbar("pr-detail-toolbar", pal, func() {
		toolbarGroup(func() {
			theme.Button("pr-det-back", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "chevron.left", Tooltip: "Back to Pull requests"}).OnClick(func() {
				ps.SelectedPullID.Set("")
				if st.ActiveRoute().Kind == state.RoutePullDetail {
					st.Navigate(state.Route{Kind: state.RoutePulls})
				}
			})
			ui.Dynamic(func() {
				st.Track(state.DomainData)
				cp := pal.Get()
				cur := findPR()
				if cur == nil {
					return
				}
				theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: pulls.StateTone(cp, *cur).Solid, Icon: "arrow.triangle.pull", Label: pulls.StateLabel(*cur)})
				theme.Tabular(theme.Mono.Apply(ui.Textf("#%d", cur.Number))).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
				theme.Mono.Apply(ui.Text(cur.HeadBranch+" → "+cur.BaseBranch)).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.Shrink(1))
			})
		})
		ui.DynamicOn(ps.ChatPanelOpen.Get, func(open bool) {
			theme.Button("pr-chat-nova", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "sparkles", Label: "Chat with Nova", Active: open}).OnClick(func() {
				ps.ChatPanelOpen.Set(!ps.ChatPanelOpen.Peek())
			})
		})
	})
	pageTabRow("pr-detail-tabs", pal, func() {
		pageTab(pageTabSpec{
			Key: "pr-sub-overview", Group: "pr-detail", Icon: "doc.text", Label: "Overview",
			Active:  func() bool { return ps.DetailTab.Get() == pullTabOverview },
			OnClick: func() { ps.DetailTab.Set(pullTabOverview) },
		}, pal)
		pageTab(pageTabSpec{
			Key: "pr-sub-guide", Group: "pr-detail", Icon: "sparkles", Label: "Guide",
			Active:  func() bool { return ps.DetailTab.Get() == pullTabGuide },
			OnClick: func() { ps.DetailTab.Set(pullTabGuide) },
		}, pal)
		diffCount := func() string {
			st.Track(state.DomainData)
			_ = ps.DiffRev.Get()
			cur := findPR()
			n := len(ps.DiffFiles[prID])
			if cur != nil {
				n = max(cur.ChangedFiles, n)
			}
			return fmt.Sprintf("%d", n)
		}
		pageTab(pageTabSpec{
			Key: "pr-sub-diff", Group: "pr-detail", Icon: "rectangle.split.2x1", Label: "Diff",
			NameFn: func() string { return "Diff (" + diffCount() + ")" },
			Count:  diffCount,
			Active: func() bool { return ps.DetailTab.Get() == pullTabDiff },
			OnClick: func() {
				ps.DetailTab.Set(pullTabDiff)
				if cur := findPR(); cur != nil {
					ps.FetchDiff(st, *cur, false)
				}
			},
		}, pal)
	})

	body := ui.Row().Key("pr-detail-body").Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip))
	size := body.Size()
	// chatOver says that the chat has no room beside the page and lies over it.
	chatOver := ui.NewMemo(func() bool {
		w := size.Get().Width
		return w > 0 && w-pullChatWidth-theme.HairlineWidth < pullMainMin
	})
	body.Children(func() {
		ui.Column().Key("pr-detail-main").Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
			ui.DynamicOn(ps.DetailTab.Get, func(tab pullDetailTab) {
				switch tab {
				case pullTabGuide:
					p.renderPullGuideTab(st, prID, pal)
				case pullTabDiff:
					p.renderPullDiffTab(st, prID, pal)
				default:
					p.renderPullOverviewTab(st, prID, pal)
				}
			})
		})

		ui.Show(ps.ChatPanelOpen.Get, func() {
			ui.Row().Key("pr-nova-side").
				Style(s.Height(s.Fill), s.NoShrink(true), s.Dynamic(func() s.Attr {
					if !chatOver.Get() {
						return s.Attr{}
					}
					return s.Of(s.Position(s.Absolute), s.Right(0), s.Top(0), s.Bottom(0),
						s.Shadow(s.BoxShadow{X: -6, Blur: 24, Color: pal.Get().ShadowAmbient}))
				})).
				OnHover(func(bool) {}). // so that no press goes through to the page
				Children(func() {
					theme.VerticalDivider()
					renderPullChatWithNovaPanel(st, ps, prID, pal)
				})
			ui.Show(chatOver.Get, func() {
				ui.Shortcut(0, ui.KeyEscape, func() { ps.ChatPanelOpen.Set(false) })
			})
		})
	})
}

func (p *Pages) renderPullOverviewTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest { return pulls.Find(st, prID) }

	ui.ScrollView().Key("pr-overview-scroll").
		TrackScroll(ps.DetailScroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24), s.Align(s.Center)).
		Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.MaxWidth(theme.ReadingWidth), s.Gap(theme.Space24)).Children(func() {
				theme.Heading.Apply(ui.Text(func() string {
					st.Track(state.DomainData)
					if pr := findPR(); pr != nil {
						return pr.Title
					}
					return ""
				})).Style(s.TextColor(s.Palette.Text), s.LineHeight(1.3), s.Width(s.Fill))

				ui.Dynamic(func() {
					st.Track(state.DomainData)
					if pr := findPR(); pr != nil && pulls.IsOpen(pr) {
						prcontrols.Render(st, "pr-auto-"+prID, pr.LinkedThreadID, *pr)
					}
				})

				// Properties
				ui.Dynamic(func() {
					st.Track(state.DomainData)
					cp := pal.Get()
					pr := findPR()
					if pr == nil {
						return
					}
					ui.Column().Style(s.Width(s.Fill)).Children(func() {
						propRow("Repository", func() {
							theme.Mono.Apply(ui.Text(pr.RepoFullName)).Style(s.TextColor(cp.TextSecondary))
						})
						propRow("Branch", func() {
							theme.Mono.Apply(ui.Text(pr.HeadBranch + " → " + pr.BaseBranch)).Style(s.TextColor(cp.TextSecondary))
						})
						if pr.Author != "" {
							propRow("Author", func() {
								theme.Body.Apply(ui.Text("@" + pr.Author)).Style(s.TextColor(cp.TextSecondary))
							})
						}
						if len(pr.Reviewers) > 0 {
							propRow("Reviewers", func() {
								for _, rev := range pr.Reviewers {
									theme.NeutralChip("@" + rev)
								}
							})
						}
						if can := pulls.Mergeable(pr); can != "" {
							propRow("Mergeable", func() {
								theme.Body.Apply(ui.Text(can)).Style(s.TextColor(cp.TextSecondary))
							})
						}
						propRow("Changes", func() {
							diffStat(pr.Additions, pr.Deletions)
							theme.Tabular(theme.Small.Apply(ui.Text("in " + plural(pr.ChangedFiles, "file", "files")))).Style(s.TextColor(s.Palette.TextMuted))
						})
						if len(pr.Labels) > 0 {
							propRow("Labels", func() {
								for _, lb := range pr.Labels {
									theme.DotChip(cp.Info, lb)
								}
							})
						}
					})
				})

				// Description
				detailSection("pr-desc-card", "Description", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						pr := findPR()
						if pr == nil || strings.TrimSpace(pr.Body) == "" {
							theme.Body.Apply(ui.Text("No pull request description provided.")).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }))
						} else {
							markdown.View(pr.Body, &p.MarkdownOpts).Key("pr-body-md-" + pr.ID).Style(s.Width(s.Fill))
						}
					})
				})

				ui.DynamicOn(func() protocol.ArtifactListParams {
					st.Track(state.DomainData)
					q, _ := artifacts.OfPull(findPR())
					return q
				}, func(q protocol.ArtifactListParams) {
					if q.PRNumber > 0 {
						artifacts.Section(st, "pr-artifacts-"+prID, q)
					}
				})

				// CI checks
				detailSection("pr-checks-card", "CI Checks", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						cp := pal.Get()
						pr := findPR()
						if pr == nil || len(pr.Checks) == 0 {
							theme.Small.Apply(ui.Text("No CI checks reported for this pull request.")).Style(s.TextColor(cp.TextFaint))
							return
						}
						el := theme.CardSurface(ui.Column(), cp).Style(s.Width(s.Fill)).Children(func() {
							for i, chk := range pr.Checks {
								tone, icon := pulls.CheckTone(chk)
								ui.Row().Key(fmt.Sprintf("pr-chk-%d", i)).
									Style(s.Width(s.Fill), s.Height(theme.RowHeightPage), s.Padding(0, theme.Space12), s.Align(s.Center), s.Gap(theme.Space8)).
									Children(func() {
										theme.Icon(icon, theme.IconControl, cp.Tone(tone).Solid)
										theme.Body.Apply(ui.Text(chk.Name)).Style(s.TextColor(s.Palette.Text), s.SingleLine(true), s.Grow(1))
										statusText := chk.Conclusion
										if statusText == "" {
											statusText = chk.Status
										}
										if tone == theme.ToneDanger {
											theme.TonalChip(tone, statusText)
										} else {
											theme.Small.Apply(ui.Text(statusText)).Style(s.TextColor(s.Palette.TextMuted))
										}
									})
							}
						})
						el.Dividers(s.Rule{Width: theme.HairlineWidth, Color: cp.Hairline})
					})
				})

				// MergeControls card (Merge / Draft / Ready / Close / Reopen)
				detailSection("pr-merge-controls", "Merge & Lifecycle Controls", -1, nil, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainData)
						cp := pal.Get()
						pr := findPR()
						if pr == nil {
							return
						}
						busy := ps.Busy(prID)
						if pulls.RepoPath(st, pr) == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
							theme.Small.Apply(ui.Text(pulls.RepoMissing)).Style(s.TextColor(cp.TextMuted))
							return
						}
						conflicts := pulls.Conflicts(pr)
						if conflicts != "" {
							ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space8), s.Align(s.Center), s.Padding(0, 0, theme.Space8, 0)).Children(func() {
								theme.TonalChip(theme.ToneWarning, conflicts)
								primaryActionButton("pr-ctrl-resolve", "sparkles", "Resolve Conflicts", func() {
									ps.ResolveConflicts(st, prID, st.OpenOrFocusThread)
								}).Disabled(ps.StartingThread(prID))
							})
						}
						if pulls.CanFixChecks(st, pr) {
							ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space8), s.Align(s.Center), s.Padding(0, 0, theme.Space8, 0)).Children(func() {
								theme.TonalChip(theme.ToneDanger, pulls.FailedChecks(pr))
								subtleActionButton("pr-ctrl-fix-checks", "sparkles", "Fix Failed Checks", false, func() {
									ps.FixChecks(st, prID, st.OpenOrFocusThread)
								}).Disabled(ps.StartingThread(prID))
							})
						}
						ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(theme.Space8), s.Align(s.Center)).Children(func() {
							if pulls.IsOpen(pr) {
								primaryActionButton("pr-ctrl-merge", "checkmark", "Squash & Merge", func() { ps.AskMerge(st, prID) }).Disabled(func() bool { return busy() || conflicts != "" })
								if pr.Draft {
									subtleActionButton("pr-ctrl-ready", "checkmark", "Mark Ready for Review", false, func() { ps.Do(st, prID, pulls.Ready) }).Disabled(busy)
								} else {
									subtleActionButton("pr-ctrl-draft", "doc.text", "Convert to Draft", false, func() { ps.Do(st, prID, pulls.Draft) }).Disabled(busy)
								}
								subtleActionButton("pr-ctrl-close", "xmark", "Close PR", true, func() { ps.Do(st, prID, pulls.Close) }).Disabled(busy)
							} else if pr.State == protocol.PullStateClosed {
								primaryActionButton("pr-ctrl-reopen", "arrow.clockwise", "Reopen PR", func() { ps.Do(st, prID, pulls.Reopen) }).Disabled(busy)
							} else {
								theme.Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: cp.Complete, Icon: "checkmark", Label: "Merged"})
							}
						})
					})
				})

				// PR Comments card (wired to pr.comments & pr.comment with RepoPath)
				detailSection("pr-comments-card", "Comments", -1, nil, func() {
					ui.Dynamic(func() {
						_ = ps.CommentsRev.Get()
						comments := ps.Comments[prID]
						if why := ps.DetailProblem[prID]; why != "" {
							theme.Small.Apply(ui.Text("Couldn't load everything about this pull request: "+why)).Style(s.TextColor(func() s.Color { return pal.Get().DangerInk }), s.Width(s.Fill))
						}
						if len(comments) == 0 && ps.DetailProblem[prID] == "" {
							theme.Small.Apply(ui.Text("No comments yet.")).Style(s.TextColor(func() s.Color { return pal.Get().TextFaint }))
						} else {
							for _, cm := range comments {
								commentCard("pr-cm-"+cm.ID, nonEmpty(cm.Author, "reviewer")+pulls.CommentPlace(cm), cm.CreatedAt, func() {
									markdown.View(cm.Body, &p.MarkdownOpts).Key("pr-cm-md-" + cm.ID).Style(s.Width(s.Fill))
								})
							}
						}
					})
					prCur := findPR()
					prNum := 0
					if prCur != nil {
						prNum = prCur.Number
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
						theme.Field(ps.Drafts(prID).Comment, theme.FieldSpec{}).
							Placeholder("Add a comment on #" + fmt.Sprintf("%d", prNum) + "...").
							Key("pr-cm-draft").
							Style(s.Grow(1))
						subtleActionButton("pr-cm-post", "checkmark", "Comment", false, func() { ps.PostComment(st, prID) }).Disabled(ps.Commenting(prID))
					})
				})
			})
		})
}

func (p *Pages) renderPullGuideTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest { return pulls.Find(st, prID) }
	pr := findPR()
	if pr == nil {
		return
	}
	ui.ScrollView().Key("pr-guide-scroll").
		TrackScroll(ps.DetailScroll).
		Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24), s.Align(s.Center)).
		Children(func() {
			cardBox("pr-guide-card").Style(s.MaxWidth(theme.ReadingWidth)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
					theme.Icon("sparkles", theme.IconRow, s.Palette.TextMuted)
					theme.Title.Apply(ui.Text("Structured PR Walkthrough")).Style(s.TextColor(func() s.Color { return pal.Get().Text }))
				})
				markdown.View(pulls.Guide(pr), &p.MarkdownOpts).Key("pr-guide-md-" + pr.ID).Style(s.Width(s.Fill))
			})
		})
}

func (p *Pages) renderPullDiffTab(st *state.AppState, prID string, pal *ui.Memo[theme.Palette]) {
	ps := &p.Pulls
	findPR := func() *protocol.PullRequest { return pulls.Find(st, prID) }
	pr := findPR()
	if pr == nil {
		return
	}
	if !ps.DiffFetched[prID] && !ps.DiffLoading[prID] {
		ui.Current().Post(func() {
			if cur := findPR(); cur != nil {
				ps.FetchDiff(st, *cur, false)
			}
		})
	}

	ui.Show(func() bool {
		_ = ps.DiffRev.Get()
		if len(ps.DiffFiles[prID]) > 0 {
			return false
		}
		// What is written about a file stays in view if no file is left.
		d := ps.Drafts(prID)
		orphan := d.File.Get() != "" && strings.TrimSpace(d.Review.Get()) != ""
		return !orphan || !ps.DiffFetched[prID] || ps.DiffLoading[prID] || ps.DiffError[prID] != ""
	}, func() {
		ui.Column().Key("pr-diff-empty").Style(s.Grow(1), s.Width(s.Fill), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space8)).Children(func() {
			theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed Files", Trailing: func() {
				ghostActionButton("pr-diff-refresh-empty", "arrow.clockwise", "Refresh Diff", func() {
					if cur := findPR(); cur != nil {
						ps.FetchDiff(st, *cur, true)
					}
				})
			}})
			ui.Dynamic(func() {
				_ = ps.DiffRev.Get()
				switch {
				case ps.DiffLoading[prID]:
					theme.EmptyState("rectangle.split.2x1", "Loading pull request diff...", "Fetching real patch from gh CLI.", nil)
				case ps.DiffError[prID] != "":
					theme.EmptyState("exclamationmark.triangle", "Unable to load PR diff", ps.DiffError[prID], func() {
						primaryActionButton("pr-diff-retry", "arrow.clockwise", "Retry", func() {
							if cur := findPR(); cur != nil {
								ps.FetchDiff(st, *cur, true)
							}
						})
					})
				default:
					theme.EmptyState("rectangle.split.2x1", "No changed files", "No diff files were returned for this pull request.", func() {
						primaryActionButton("pr-diff-reload", "arrow.clockwise", "Refresh Diff", func() {
							if cur := findPR(); cur != nil {
								ps.FetchDiff(st, *cur, true)
							}
						})
					})
				}
			})
		})
	}, func() {
		type diffKey struct {
			rev    uint64
			path   string
			layout int
		}
		chosen := ps.Drafts(prID).File
		// The first file is chosen by name too, so that a refresh doesn't put
		// another in its place.
		ui.Watch(func() string {
			_ = ps.DiffRev.Get()
			if files := ps.DiffFiles[prID]; len(files) > 0 && chosen.Get() == "" {
				return files[0].Path
			}
			return ""
		}, func(first, _ string) {
			if first != "" {
				chosen.Set(first)
			}
		})
		// currentFile is the chosen file. ok is false if the pull request
		// doesn't change it any more; only its path is known then.
		currentFile := func() (f protocol.PullDiffFile, ok bool) {
			_ = ps.DiffRev.Get()
			if f := ps.DiffFile(prID, chosen.Get()); f != nil {
				return *f, true
			}
			f.Path = chosen.Get()
			return f, false
		}

		ui.Row().Key("pr-diff-layout").Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
			// Left file list with per-file Viewed checkboxes
			ui.Column().Key("pr-diff-files").
				Style(s.Width(pullFilesWidth), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Panel }), s.Padding(theme.Space8), s.Gap(theme.Space6), s.NoShrink(true)).
				Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space6), s.Padding(0, 0, 0, theme.Space4)).Children(func() {
						theme.Segmented(ps.DiffLayout, "Split", "Unified").Key("pr-diff-mode").Label("Diff view layout")
						theme.Button("pr-diff-refresh", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "arrow.clockwise", Tooltip: "Refresh diff"}).OnClick(func() {
							if cur := findPR(); cur != nil {
								ps.FetchDiff(st, *cur, true)
							}
						})
					})

					theme.SectionLabel(theme.SectionLabelSpec{Title: "Changed Files"})
					ui.ScrollView().Key("pr-diff-files-scroll").Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
						ui.Dynamic(func() {
							_ = ps.DiffRev.Get()
							files := ps.DiffFiles[prID]
							for i := range files {
								idx := i
								f := files[idx]
								isSel := func() bool { return chosen.Get() == f.Path }
								row := ui.Row().Key(fmt.Sprintf("pr-df-%d", idx)).
									Style(
										s.Width(s.Fill), s.Padding(0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space8),
										s.Height(theme.RowHeight), s.Radius(theme.RowRadius), theme.RowFade,
										s.Dynamic(func() s.Attr {
											cp := pal.Get()
											if isSel() {
												return s.Background(cp.Active)
											}
											return s.Of(s.Background(s.Transparent), s.Hover(s.Background(cp.Hover)))
										}),
									)
								row.Children(func() {
									renderCheckToggle(fmt.Sprintf("pr-df-viewed-%d", idx), func() bool {
										_ = ps.DiffRev.Get()
										fl := ps.DiffFiles[prID]
										return idx < len(fl) && fl[idx].Viewed
									}, func() {
										if fl := ps.DiffFiles[prID]; idx < len(fl) {
											ps.ToggleViewed(st, prID, fl[idx].Path)
										}
									}, pal)
									selBtn := ui.ButtonBase().Key(fmt.Sprintf("pr-df-sel-%d", idx)).
										Style(s.Grow(1), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space6), s.Cursor(s.CursorPointer)).
										Label(f.Path)
									selBtn.OnClick(func() {
										chosen.Set(f.Path)
									})
									selBtn.Children(func() {
										theme.Small.Apply(ui.Text(f.Path)).Style(
											s.TextColor(func() s.Color {
												cp := pal.Get()
												if isSel() {
													return cp.Text
												}
												return cp.TextSecondary
											}),
											s.SingleLine(true), s.Shrink(1),
										)
										diffStat(f.Additions, f.Deletions)
									})
								})
							}
						})
					})
				})

			theme.VerticalDivider()

			// Right DiffView + Review Comment Composer (persistent composer!)
			ui.Column().Key("pr-diff-viewer-col").Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(theme.RowHeightPage), s.Padding(0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).Children(func() {
					theme.Mono.Apply(ui.Text(func() string {
						cur, _ := currentFile()
						return cur.Path
					})).Style(s.TextColor(s.Palette.Text), s.SingleLine(true), s.Shrink(1))
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(func() {
						ui.Dynamic(func() {
							if cur, ok := currentFile(); ok {
								diffStat(cur.Additions, cur.Deletions)
							}
						})
						ui.Show(func() bool { _, ok := currentFile(); return ok }, func() {
							renderCheckToggle("pr-cur-viewed", func() bool {
								cur, _ := currentFile()
								return cur.Viewed
							}, func() {
								if cur, ok := currentFile(); ok {
									ps.ToggleViewed(st, prID, cur.Path)
								}
							}, pal)
							theme.Small.Apply(ui.Text("Viewed")).Style(s.TextColor(s.Palette.TextMuted))
						})
					})
				})
				theme.Divider()

				ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
					ui.DynamicOn(func() diffKey {
						return diffKey{
							rev:    ps.DiffRev.Get(),
							path:   chosen.Get(),
							layout: ps.DiffLayout.Get(),
						}
					}, func(k diffKey) {
						cur := ps.DiffFile(prID, k.path)
						if cur == nil {
							if k.path != "" {
								theme.EmptyState("doc.text", "File not changed any more", k.path+" is no longer part of this pull request. What you wrote about it is kept.", nil)
							}
							return
						}
						// A DiffState per mount: DynamicOn makes this view before
						// the old one's cleanup clears the DiffState it was given.
						d := pulls.DiffOf(*cur, max(st.Preferences.CodeFontSize, 12))
						if k.layout == 1 {
							d.Layout = editor.DiffUnified
						} else {
							d.Layout = editor.DiffSplit
						}
						editor.DiffView(d).Key("pr-diff-view-"+prID).Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill))
					})
				})

				theme.Divider()
				// Review comment composer
				composer := ui.Column().Key("pr-review-composer").Style(s.Width(s.Fill), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space8), s.Background(func() s.Color { return pal.Get().Panel }), s.NoShrink(true)).Children(func() {
					// In a small window, the switch goes below the title.
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(theme.Space8)).Children(func() {
						theme.Caption.Apply(ui.Text("Review & Comment")).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.NoShrink(true))
						theme.Segmented(ps.Drafts(prID).Event, "Comment", "Approve", "Request Changes").Key("pr-rev-event").Label("Review action")
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
						theme.Field(ps.Drafts(prID).Review, theme.FieldSpec{}).
							Placeholder(func() string {
								cur, _ := currentFile()
								return "Leave a review comment on " + cur.Path + "..."
							}).
							Key("pr-rev-draft").
							Style(s.Grow(1))
						primaryActionButton("pr-rev-submit", "checkmark", "Submit Review", func() {
							ps.SubmitReview(st, prID, chosen.Peek())
						}).Disabled(ps.Reviewing(prID))
					})
				})
				// The answer to a review is a toast, which would cover Submit Review.
				size := composer.Size()
				ui.Watch(func() float32 {
					if ps.ChatPanelOpen.Get() {
						return 0 // The toasts are over the chat, not over this box.
					}
					return size.Get().Height
				}, func(h, _ float32) { st.SetToastInset(h) })
				ui.OnCleanup(func() { st.SetToastInset(0) })
			})
		})
	})
}

func renderPullChatWithNovaPanel(st *state.AppState, ps *pullsPageState, prID string, pal *ui.Memo[theme.Palette]) {
	findPR := func() *protocol.PullRequest { return pulls.Find(st, prID) }
	pr := findPR()
	if pr == nil {
		return
	}
	ui.Column().Key("pr-nova-panel").
		Style(s.Width(pullChatWidth), s.Height(s.Fill), s.Background(func() s.Color { return pal.Get().Panel }), s.Padding(theme.Space12, theme.Space16), s.Gap(theme.Space12), s.NoShrink(true)).
		Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(func() {
					theme.Icon("sparkles", theme.IconRow, s.Palette.TextMuted)
					theme.Title.Apply(ui.Text("Chat with Nova")).Style(s.TextColor(s.Palette.Text))
				})
				theme.Button("pr-nova-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close panel"}).OnClick(func() {
					ps.ChatPanelOpen.Set(false)
				})
			})
			ui.Text(func() string {
				st.Track(state.DomainData)
				cur := findPR()
				if cur == nil {
					return ""
				}
				return fmt.Sprintf("Context attached: #%d %s (%s → %s)", cur.Number, cur.Title, cur.HeadBranch, cur.BaseBranch)
			}).Style(s.FontSize(theme.Small.Spec().Size), s.TextColor(s.Palette.TextMuted))

			ui.Show(func() bool {
				st.Track(state.DomainData)
				cur := findPR()
				return cur != nil && cur.LinkedThreadID != ""
			}, func() {
				subtleActionButton("pr-open-linked-thread", "bubble.left.and.bubble.right", "Open Linked Thread", false, func() {
					if cur := findPR(); cur != nil && cur.LinkedThreadID != "" {
						st.OpenOrFocusThread(cur.LinkedThreadID)
					}
				})
			})

			ui.TextArea(ps.Drafts(prID).Chat).
				Placeholder("Ask Nova to review diffs, explain changes, or fix failing checks...").
				Key("pr-nova-prompt").
				Style(s.Width(s.Fill), s.Height(110))

			primaryActionButton("pr-nova-launch", "sparkles", "Open in Thread", func() {
				ps.StartThread(st, prID, st.OpenOrFocusThread)
			}).Disabled(ps.StartingThread(prID))
		})
}

func renderNewPRModal(st *state.AppState, ps *pullsPageState, pal *ui.Memo[theme.Palette]) {
	can := func(pr protocol.Project) bool { return pulls.NoPullsFrom(st, pr) == "" }
	projectOfNew(st, ps.NewModalOpen, func() {
		beside := ""
		for _, pr := range st.Pulls {
			if pr.ID == ps.SelectedPullID.Peek() {
				beside = pr.ProjectID
			}
		}
		ps.ChooseNewProject(st, st.LikelyProject(can, beside, ps.NewProject.Peek()))
	})
	ps.KeepSuggesting(st, ps.NewModalOpen.Get)
	ui.DialogBase(ps.NewModalOpen, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(func() s.Color { return pal.Get().Scrim }), s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("new-pr-modal").
			Style(
				s.Width(520),
				s.Padding(theme.Space20),
				s.Gap(theme.Space12),
				theme.Enter(theme.EnterPop),
			)

		theme.Heading.Apply(ui.Text("New Pull Request")).Style(s.TextColor(s.Palette.Text))
		renderProjectChoice(st, "new-pr-project", ps.NewProject, func(pr protocol.Project) string { return pulls.NoPullsFrom(st, pr) }, "", func(id string) {
			ps.ChooseNewProject(st, id)
		}, pal)
		theme.Field(ps.NewTitle, theme.FieldSpec{}).
			Placeholder("Pull request title...").
			Key("new-pr-title").
			Style(s.Width(s.Fill))
		ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space8)).Children(func() {
			theme.Field(ps.NewHead, theme.FieldSpec{Mono: true}).
				Placeholder("Head branch (e.g. feat/ui)").
				Key("new-pr-head").
				Style(s.Grow(1))
			theme.Field(ps.NewBase, theme.FieldSpec{Mono: true}).
				Placeholder("Base branch (e.g. main)").
				Key("new-pr-base").
				Style(s.Grow(1))
		})
		ui.TextArea(ps.NewBody).
			Placeholder("Summary & test plan...").
			Key("new-pr-body").
			Style(s.Width(s.Fill), s.Height(100))
		ui.DynamicOn(ps.NewNote.Get, func(note string) {
			if note != "" {
				theme.Label(theme.Small, note, s.Palette.TextMuted).Style(s.Width(s.Fill))
			}
		})
		ui.Checkbox(ps.NewDraft, "Open as Draft PR").Key("new-pr-draft")

		theme.SurfaceRow(theme.Roles.Popover).Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(theme.Space8)).Children(func() {
			ghostActionButton("new-pr-cancel", "", "Cancel", func() {
				ps.NewModalOpen.Set(false)
			})
			primaryActionButton("new-pr-submit", "arrow.triangle.pull", "Create PR", func() {
				ps.Create(st, func(prID string) {
					if prID != "" {
						ps.SelectedPullID.Set(prID)
					}
					ps.NewModalOpen.Set(false)
				})
			}).Disabled(ps.Creating())
		})
	})
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}
