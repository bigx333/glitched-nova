package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

type pullFilterTab string

const (
	pullFilterOpen   pullFilterTab = "open"
	pullFilterDraft  pullFilterTab = "draft"
	pullFilterMerged pullFilterTab = "merged"
	pullFilterAll    pullFilterTab = "all"
)

type pullDetailTab string

const (
	pullTabOverview pullDetailTab = "overview"
	pullTabGuide    pullDetailTab = "guide"
	pullTabDiff     pullDetailTab = "diff"
)

type pullsPageState struct {
	FilterTab       pullFilterTab
	Search          string
	SelectedPullID  string
	DetailTab       pullDetailTab
	DiffLayout      int // 0=Split, 1=Unified
	SelectedFileIdx int
	ChatPanelOpen   bool
	ChatPromptDraft string

	// Per-PR cached diff files & comments
	DiffFiles    map[string][]protocol.PullDiffFile
	Comments     map[string][]protocol.PullComment
	ReviewDraft  string
	ReviewEvent  int // 0=Comment, 1=Approve, 2=Request Changes
	LoadedDiffID string
	LoadedFile   string
	DiffState    editor.DiffState

	// New PR dialog
	NewModalOpen bool
	NewTitle     string
	NewBody      string
	NewHead      string
	NewBase      string
	NewDraft     bool

	ListScroll   ui.ScrollState
	DetailScroll ui.ScrollState
	SearchHandle ui.Handle
}

func newPullsPageState() pullsPageState {
	return pullsPageState{
		FilterTab: pullFilterOpen,
		DetailTab: pullTabOverview,
		NewBase:   "main",
		DiffFiles: make(map[string][]protocol.PullDiffFile),
		Comments:  make(map[string][]protocol.PullComment),
	}
}

// RenderPulls renders Capy's local `gh`-backed Pull Request dashboard and
// 3-tab PR Detail view (Overview, Guide, Diff) with ChatWithCapy panel.
func (p *Pages) RenderPulls(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	ps := &p.Pulls
	if ps.DiffFiles == nil {
		ps.DiffFiles = make(map[string][]protocol.PullDiffFile)
	}
	if ps.Comments == nil {
		ps.Comments = make(map[string][]protocol.PullComment)
	}
	if route.Kind == state.RoutePullDetail && route.ID != "" {
		ps.SelectedPullID = route.ID
	}

	root := pageShell(c, "page-pulls")
	root.Children(func() {
		// If a PR is selected, show PR detail view; otherwise dashboard list.
		if ps.SelectedPullID != "" {
			if idx := slices.IndexFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == ps.SelectedPullID }); idx >= 0 {
				p.renderPullDetailView(c, st, &st.Pulls[idx])
				if ps.NewModalOpen {
					renderNewPRModal(c, st, ps)
				}
				return
			}
			ps.SelectedPullID = ""
		}

		p.renderPullListView(c, st)
		if ps.NewModalOpen {
			renderNewPRModal(c, st, ps)
		}
	})

	return root
}

func (p *Pages) renderPullListView(c *ui.Context, st *state.AppState) {
	pal := theme.Current(c)
	ps := &p.Pulls

	pageToolbar(c, "pulls-toolbar", func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			counts := countPulls(st.Pulls)
			filterChip(c, "pr-tab-open", "Open", counts.open, ps.FilterTab == pullFilterOpen, func() {
				ps.FilterTab = pullFilterOpen
			})
			filterChip(c, "pr-tab-draft", "Draft", counts.draft, ps.FilterTab == pullFilterDraft, func() {
				ps.FilterTab = pullFilterDraft
			})
			filterChip(c, "pr-tab-merged", "Merged", counts.merged, ps.FilterTab == pullFilterMerged, func() {
				ps.FilterTab = pullFilterMerged
			})
			filterChip(c, "pr-tab-all", "All", counts.all, ps.FilterTab == pullFilterAll, func() {
				ps.FilterTab = pullFilterAll
			})
		})

		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.TextInput(c.Key("pr-search"), &ps.Search).
				Bind(&ps.SearchHandle).
				Placeholder("Filter PRs by title, branch, repo...").
				Width(220).
				Height(28)
			subtleActionButton(c, "pr-refresh", "arrow.clockwise", "Refresh", false, func() {
				runRPC(st, func(ctx context.Context) error {
					res, err := st.Backend.ListPulls(ctx, protocol.PRListParams{Refresh: true})
					if err != nil {
						return err
					}
					st.Dispatch(func() {
						st.Pulls = res.Pulls
					})
					return nil
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastInfo, "Pull requests refreshed", "Showing local cached pull requests")
						return
					}
					st.PushToast(state.ToastSuccess, "Pull requests synced", "Updated from gh CLI")
				})
			})
			primaryActionButton(c, "pr-new-btn", "plus", "New PR", func() {
				ps.NewModalOpen = true
			})
		})
	})

	filtered := filterPulls(st.Pulls, ps)
	if len(filtered) == 0 {
		theme.EmptyState(c, "arrow.triangle.pull", "No pull requests", "Refresh from local gh CLI or create a new pull request from a branch.", func() {
			primaryActionButton(c, "pr-empty-new", "plus", "New PR", func() {
				ps.NewModalOpen = true
			})
		})
		return
	}

	ui.Scroll(c.Key("pr-list-scroll")).
		TrackScroll(&ps.ListScroll).
		Grow(1).
		FillWidth().
		Padding(12, 16).
		Gap(8).
		Children(func() {
			for _, pr := range filtered {
				item := pr
				row := ui.ButtonBase(c.Key("pr-row-"+item.ID)).
					FillWidth().
					Padding(12, 14).
					Radius(9).
					Background(pal.Surface).
					Border(1, pal.BorderSubtle).
					AlignItems(ui.Center).
					Justify(ui.SpaceBetween).
					Gap(12).
					Label(item.Title)
				if row.Hovered() {
					row.Background(pal.SurfaceHover)
				}
				row.OnClick(func() {
					ps.SelectedPullID = item.ID
					ps.DetailTab = pullTabOverview
					ps.SelectedFileIdx = 0
				})

				row.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).Children(func() {
						sfg, sbg, sLbl := pullStateVisuals(pal, item)
						theme.Pill(c, "arrow.triangle.pull", sLbl, sfg, sbg)
						ui.Column(c).Grow(1).Gap(3).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Textf(c, "#%d", item.Number).FontSize(12).Font("monospace").TextColor(pal.TextMuted)
								ui.Text(c, item.Title).FontSize(13).Bold().TextColor(pal.Text).SingleLine()
								for _, lb := range item.Labels {
									theme.Badge(c, lb, pal.Info, pal.InfoSoft)
								}
							})
							meta := fmt.Sprintf("%s · %s → %s", item.RepoFullName, item.HeadBranch, item.BaseBranch)
							if item.Author != "" {
								meta += " · @" + item.Author
							}
							ui.Text(c, meta).FontSize(11.5).TextColor(pal.TextMuted).SingleLine()
						})
					})

					ui.Row(c).AlignItems(ui.Center).Gap(10).Shrink(0).Children(func() {
						if len(item.Checks) > 0 {
							passed, failed := summarizeChecks(item.Checks)
							if failed > 0 {
								theme.Badge(c, fmt.Sprintf("%d failed", failed), pal.Danger, pal.DangerSoft)
							} else {
								theme.Badge(c, fmt.Sprintf("%d/%d checks", passed, len(item.Checks)), pal.Success, pal.SuccessSoft)
							}
						}
						if item.Additions > 0 || item.Deletions > 0 {
							ui.Row(c).Gap(4).Children(func() {
								ui.Textf(c, "+%d", item.Additions).FontSize(11.5).Font("monospace").TextColor(pal.DiffAdd)
								ui.Textf(c, "-%d", item.Deletions).FontSize(11.5).Font("monospace").TextColor(pal.DiffDel)
							})
						}
						ui.Text(c, formatRelTime(item.UpdatedAt)).FontSize(11.5).TextColor(pal.TextFaint)
					})
				})
			}
		})
}

func (p *Pages) renderPullDetailView(c *ui.Context, st *state.AppState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls
	prID := pr.ID

	// Header bar with Back, PR title/branch, tabs, and ChatWithCapy toggle
	pageToolbar(c, "pr-detail-toolbar", func() {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			theme.IconButton(c.Key("pr-det-back"), "chevron.left", "Back to Pull requests", false).OnClick(func() {
				ps.SelectedPullID = ""
				if st.ActiveRoute().Kind == state.RoutePullDetail {
					st.Navigate(state.Route{Kind: state.RoutePulls})
				}
			})
			sfg, sbg, sLbl := pullStateVisuals(pal, *pr)
			theme.Pill(c, "arrow.triangle.pull", sLbl, sfg, sbg)
			ui.Textf(c, "#%d %s", pr.Number, pr.Title).FontSize(13.5).Bold().TextColor(pal.Text).SingleLine()
		})

		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			tabButton(c, "pr-sub-overview", "doc.text", "Overview", ps.DetailTab == pullTabOverview, func() {
				ps.DetailTab = pullTabOverview
			})
			tabButton(c, "pr-sub-guide", "sparkles", "Guide", ps.DetailTab == pullTabGuide, func() {
				ps.DetailTab = pullTabGuide
			})
			tabButton(c, "pr-sub-diff", "rectangle.split.2x1", fmt.Sprintf("Diff (%d)", max(pr.ChangedFiles, len(ps.DiffFiles[prID]))), ps.DetailTab == pullTabDiff, func() {
				ps.DetailTab = pullTabDiff
			})
			primaryActionButton(c, "pr-chat-capy", "sparkles", "Chat with Capy", func() {
				ps.ChatPanelOpen = !ps.ChatPanelOpen
			})
		})
	})

	ui.Row(c.Key("pr-detail-body")).Grow(1).FillWidth().Clip().Children(func() {
		ui.Column(c.Key("pr-detail-main")).Grow(1).FillHeight().Clip().Children(func() {
			switch ps.DetailTab {
			case pullTabGuide:
				p.renderPullGuideTab(c, pr)
			case pullTabDiff:
				p.renderPullDiffTab(c, st, pr)
			default:
				p.renderPullOverviewTab(c, st, pr)
			}
		})

		if ps.ChatPanelOpen {
			theme.VerticalDivider(c)
			renderPullChatWithCapyPanel(c, st, ps, pr)
		}
	})
}

func (p *Pages) renderPullOverviewTab(c *ui.Context, st *state.AppState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls

	ui.Scroll(c.Key("pr-overview-scroll")).
		TrackScroll(&ps.DetailScroll).
		Grow(1).
		FillWidth().
		Padding(16).
		Gap(14).
		Children(func() {
			// Branch + stats metadata bar
			ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
				theme.Badge(c, pr.RepoFullName, pal.TextSecondary, pal.Surface)
				theme.Badge(c, pr.HeadBranch+" → "+pr.BaseBranch, pal.Accent, pal.AccentSoft)
				if pr.Author != "" {
					theme.Badge(c, "Author: @"+pr.Author, pal.TextMuted, pal.Surface)
				}
				if pr.Mergeable != "" {
					theme.Badge(c, pr.Mergeable, pal.Info, pal.InfoSoft)
				}
				for _, rev := range pr.Reviewers {
					theme.Badge(c, "Reviewer: @"+rev, pal.TextSecondary, pal.Surface)
				}
				for _, lb := range pr.Labels {
					theme.Badge(c, lb, pal.Info, pal.InfoSoft)
				}
			})

			// Description card
			cardBox(c, "pr-desc-card").Children(func() {
				ui.Text(c, "Description").FontSize(12).Bold().TextColor(pal.TextMuted)
				if strings.TrimSpace(pr.Body) == "" {
					ui.Text(c, "No pull request description provided.").FontSize(12.5).TextColor(pal.TextFaint)
				} else {
					markdown.View(c.Key("pr-body-md-"+pr.ID), pr.Body, &p.MarkdownOpts).FillWidth()
				}
			})

			// CI ChecksRows card
			cardBox(c, "pr-checks-card").Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "CI Checks").FontSize(12).Bold().TextColor(pal.TextMuted)
					theme.Badge(c, fmt.Sprintf("%d checks", len(pr.Checks)), pal.TextMuted, pal.Panel)
				})
				if len(pr.Checks) == 0 {
					ui.Text(c, "No CI checks reported for this pull request.").FontSize(12).TextColor(pal.TextFaint)
				} else {
					for i, chk := range pr.Checks {
						fg, bg, icon := checkVisuals(pal, chk)
						ui.Row(c.Key(fmt.Sprintf("pr-chk-%d", i))).
							FillWidth().
							Padding(8, 10).
							Radius(7).
							Background(pal.Panel).
							Border(1, pal.BorderSubtle).
							AlignItems(ui.Center).
							Justify(ui.SpaceBetween).
							Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
									theme.Icon(c, icon, 13, fg)
									ui.Text(c, chk.Name).FontSize(12.5).TextColor(pal.Text)
								})
								statusText := chk.Conclusion
								if statusText == "" {
									statusText = chk.Status
								}
								theme.Badge(c, statusText, fg, bg)
							})
					}
				}
			})

			// MergeControls card (Merge / Draft / Ready / Close / Reopen)
			cardBox(c, "pr-merge-controls").Children(func() {
				ui.Text(c, "Merge & Lifecycle Controls").FontSize(12).Bold().TextColor(pal.TextMuted)
				ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
					if pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft {
						primaryActionButton(c, "pr-ctrl-merge", "checkmark", "Squash & Merge", func() {
							pr.State = protocol.PullStateMerged
							pr.Draft = false
							pr.UpdatedAt = time.Now()
							num := pr.Number
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRMerge, protocol.PRMergeParams{
									Number: num,
									Method: "squash",
								}, nil)
							}, nil)
							st.PushToast(state.ToastSuccess, "Pull request merged", fmt.Sprintf("#%d merged", pr.Number))
						})
						if pr.Draft {
							subtleActionButton(c, "pr-ctrl-ready", "checkmark", "Mark Ready for Review", false, func() {
								pr.Draft = false
								pr.State = protocol.PullStateOpen
								num := pr.Number
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{Number: num, Action: "ready"}, nil)
								}, nil)
							})
						} else {
							subtleActionButton(c, "pr-ctrl-draft", "doc.text", "Convert to Draft", false, func() {
								pr.Draft = true
								pr.State = protocol.PullStateDraft
								num := pr.Number
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{Number: num, Action: "draft"}, nil)
								}, nil)
							})
						}
						subtleActionButton(c, "pr-ctrl-close", "xmark", "Close PR", true, func() {
							pr.State = protocol.PullStateClosed
							num := pr.Number
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{Number: num, Action: "close"}, nil)
							}, nil)
						})
					} else if pr.State == protocol.PullStateClosed {
						primaryActionButton(c, "pr-ctrl-reopen", "arrow.clockwise", "Reopen PR", func() {
							pr.State = protocol.PullStateOpen
							num := pr.Number
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{Number: num, Action: "reopen"}, nil)
							}, nil)
						})
					} else {
						theme.Pill(c, "checkmark", "Merged", pal.Success, pal.SuccessSoft)
					}
				})
			})
		})
}

func (p *Pages) renderPullGuideTab(c *ui.Context, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls
	guide := strings.TrimSpace(pr.GuideSummary)
	if guide == "" {
		guide = fmt.Sprintf(
			"## Walkthrough Guide for #%d\n\n"+
				"- **Branch:** `%s` → `%s`\n"+
				"- **Change footprint:** `+%d` / `-%d` across `%d` file(s)\n"+
				"- **Checks:** %d reported\n\n"+
				"### Review Checklist\n"+
				"1. Inspect the modified files in the **Diff** tab and check off each file as viewed.\n"+
				"2. Verify CI checks pass in **Overview**.\n"+
				"3. Use **Chat with Capy** to ask for targeted edge-case or regression analysis.",
			pr.Number, pr.HeadBranch, pr.BaseBranch, pr.Additions, pr.Deletions, pr.ChangedFiles, len(pr.Checks),
		)
	}

	ui.Scroll(c.Key("pr-guide-scroll")).
		TrackScroll(&ps.DetailScroll).
		Grow(1).
		FillWidth().
		Padding(16).
		Gap(12).
		Children(func() {
			cardBox(c, "pr-guide-card").Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					theme.Icon(c, "sparkles", 14, pal.Accent)
					ui.Text(c, "Structured PR Walkthrough").FontSize(13.5).Bold().TextColor(pal.Text)
				})
				markdown.View(c.Key("pr-guide-md-"+pr.ID), guide, &p.MarkdownOpts).FillWidth()
			})
		})
}

func (p *Pages) renderPullDiffTab(c *ui.Context, st *state.AppState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls

	files := ps.DiffFiles[pr.ID]
	if len(files) == 0 {
		files = []protocol.PullDiffFile{
			{
				DiffFile: protocol.DiffFile{
					Path:       "README.md",
					Status:     "modified",
					Additions:  max(pr.Additions, 2),
					Deletions:  max(pr.Deletions, 1),
					OldContent: "# " + pr.RepoFullName + "\n\nBase branch: " + pr.BaseBranch + "\n",
					NewContent: "# " + pr.RepoFullName + "\n\nHead branch: " + pr.HeadBranch + "\nPR #" + fmt.Sprintf("%d", pr.Number) + ": " + pr.Title + "\n",
				},
			},
		}
		ps.DiffFiles[pr.ID] = files
	}

	if ps.SelectedFileIdx < 0 || ps.SelectedFileIdx >= len(files) {
		ps.SelectedFileIdx = 0
	}
	cur := &files[ps.SelectedFileIdx]

	// Sync editor.DiffState when selected PR/file changes
	if ps.LoadedDiffID != pr.ID || ps.LoadedFile != cur.Path {
		ps.LoadedDiffID = pr.ID
		ps.LoadedFile = cur.Path
		ps.DiffState = editor.DiffState{
			Old:        editor.NewBuffer(cur.OldContent),
			New:        editor.NewBuffer(cur.NewContent),
			Font:       ui.Font{Family: "monospace", Size: max(st.Preferences.CodeFontSize, 12)},
			LineHeight: 1.45,
			Wrap:       true,
		}
		if lang := editor.LanguageFor(cur.Path); lang != nil {
			ps.DiffState.Old.SetLanguage(lang)
			ps.DiffState.New.SetLanguage(lang)
		}
		if cur.Patch != "" {
			if parsed, err := editor.ParsePatch(cur.Patch); err == nil && len(parsed) > 0 {
				if cur.OldContent != "" || cur.NewContent != "" {
					_ = ps.DiffState.SetPatchFiles(parsed[0], cur.OldContent, cur.NewContent)
				} else {
					ps.DiffState.SetPatch(parsed[0])
				}
			}
		}
	}
	if ps.DiffLayout == 1 {
		ps.DiffState.Layout = editor.DiffUnified
	} else {
		ps.DiffState.Layout = editor.DiffSplit
	}

	ui.Row(c.Key("pr-diff-layout")).Grow(1).FillWidth().Clip().Children(func() {
		// Left file list with per-file Viewed checkboxes
		ui.Column(c.Key("pr-diff-files")).
			Width(250).
			FillHeight().
			Background(pal.Surface).
			Padding(10).
			Gap(6).
			Shrink(0).
			Children(func() {
				viewedCount := 0
				for _, f := range files {
					if f.Viewed {
						viewedCount++
					}
				}
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "Changed Files").FontSize(11.5).Bold().TextColor(pal.TextMuted)
					theme.Badge(c, fmt.Sprintf("%d/%d viewed", viewedCount, len(files)), pal.Accent, pal.AccentSoft)
				})
				ui.Segmented(c.Key("pr-diff-mode"), &ps.DiffLayout, "Split", "Unified").Label("Diff view layout")

				ui.Scroll(c.Key("pr-diff-files-scroll")).Grow(1).FillWidth().Gap(4).Children(func() {
					for i := range files {
						idx := i
						f := files[idx]
						isSel := idx == ps.SelectedFileIdx
						row := ui.Row(c.Key(fmt.Sprintf("pr-df-%d", idx))).
							FillWidth().
							Padding(6, 8).
							Radius(6).
							AlignItems(ui.Center).
							Gap(6)
						if isSel {
							row.Background(pal.SurfaceActive)
						}
						row.Children(func() {
							renderCheckToggle(c, fmt.Sprintf("pr-df-viewed-%d", idx), f.Viewed, func() {
								files[idx].Viewed = !files[idx].Viewed
								viewed := files[idx].Viewed
								path := files[idx].Path
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRMarkViewed, protocol.PRMarkViewedParams{
										PullID: pr.ID,
										Path:   path,
										Viewed: viewed,
									}, nil)
								}, nil)
							})
							selBtn := ui.ButtonBase(c.Key(fmt.Sprintf("pr-df-sel-%d", idx))).
								Grow(1).
								AlignItems(ui.Center).
								Justify(ui.SpaceBetween).
								Gap(4).
								Label(f.Path)
							selBtn.OnClick(func() {
								ps.SelectedFileIdx = idx
							})
							selBtn.Children(func() {
								ui.Text(c, f.Path).FontSize(12).TextColor(pal.Text).SingleLine().Grow(1)
								ui.Textf(c, "+%d/-%d", f.Additions, f.Deletions).FontSize(10.5).Font("monospace").TextColor(pal.TextMuted).Shrink(0)
							})
						})
					}
				})
			})

		theme.VerticalDivider(c)

		// Right DiffView + Review Comment Composer
		ui.Column(c.Key("pr-diff-viewer-col")).Grow(1).FillHeight().Clip().Children(func() {
			ui.Row(c).FillWidth().Height(36).Padding(0, 12).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Surface).Shrink(0).Children(func() {
				ui.Text(c, cur.Path).FontSize(12).Font("monospace").Bold().TextColor(pal.Text)
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Textf(c, "+%d", cur.Additions).FontSize(11.5).Font("monospace").TextColor(pal.DiffAdd)
					ui.Textf(c, "-%d", cur.Deletions).FontSize(11.5).Font("monospace").TextColor(pal.DiffDel)
					renderCheckToggle(c, "pr-cur-viewed", cur.Viewed, func() {
						cur.Viewed = !cur.Viewed
					})
					ui.Text(c, "Viewed").FontSize(11.5).TextColor(pal.TextMuted)
				})
			})
			theme.Divider(c)

			editor.DiffView(c.Key("pr-diff-view-"+pr.ID), &ps.DiffState).Grow(1).FillWidth()

			theme.Divider(c)
			// Review comment composer
			ui.Column(c.Key("pr-review-composer")).FillWidth().Padding(10, 12).Gap(8).Background(pal.Surface).Shrink(0).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					ui.Text(c, "Review & Comment").FontSize(12).Bold().TextColor(pal.TextMuted)
					ui.Segmented(c.Key("pr-rev-event"), &ps.ReviewEvent, "Comment", "Approve", "Request Changes").Label("Review action")
				})
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.TextInput(c.Key("pr-rev-draft"), &ps.ReviewDraft).Grow(1).Height(30).Placeholder("Leave a review comment on " + cur.Path + "...")
					primaryActionButton(c, "pr-rev-submit", "checkmark", "Submit Review", func() {
						body := strings.TrimSpace(ps.ReviewDraft)
						events := []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}
						ev := events[ps.ReviewEvent]
						if body == "" && ev == "COMMENT" {
							return
						}
						author := st.Preferences.UserName
						if author == "" {
							author = "local"
						}
						ps.Comments[pr.ID] = append(ps.Comments[pr.ID], protocol.PullComment{
							ID:        nextLocalID("prc"),
							Author:    author,
							Body:      body,
							Path:      cur.Path,
							CreatedAt: time.Now(),
							UpdatedAt: time.Now(),
						})
						ps.ReviewDraft = ""
						num := pr.Number
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodPRReview, protocol.PRReviewParams{
								Number: num,
								Event:  ev,
								Body:   body,
							}, nil)
						}, nil)
						st.PushToast(state.ToastSuccess, "Review submitted", fmt.Sprintf("%s on #%d", ev, pr.Number))
					})
				})
			})
		})
	})
}

func renderPullChatWithCapyPanel(c *ui.Context, st *state.AppState, ps *pullsPageState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ui.Column(c.Key("pr-capy-panel")).
		Width(340).
		FillHeight().
		Background(pal.Panel).
		Padding(14).
		Gap(10).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.IconFilled(c, "sparkles", 14, pal.Accent)
					ui.Text(c, "Chat with Capy").FontSize(13).Bold().TextColor(pal.Text)
				})
				theme.IconButton(c.Key("pr-capy-close"), "xmark", "Close panel", false).OnClick(func() {
					ps.ChatPanelOpen = false
				})
			})
			ui.Textf(c, "Context attached: #%d %s (%s → %s)", pr.Number, pr.Title, pr.HeadBranch, pr.BaseBranch).
				FontSize(11.5).TextColor(pal.TextMuted)

			if pr.LinkedThreadID != "" {
				subtleActionButton(c, "pr-open-linked-thread", "bubble.left.and.bubble.right", "Open Linked Thread", false, func() {
					st.OpenOrFocusThread(pr.LinkedThreadID)
				})
			}

			ui.TextArea(c.Key("pr-capy-prompt"), &ps.ChatPromptDraft).
				FillWidth().
				Height(110).
				Placeholder("Ask Capy to review diffs, explain changes, or fix failing checks...")

			primaryActionButton(c, "pr-capy-launch", "sparkles", "Open in Thread", func() {
				prompt := strings.TrimSpace(ps.ChatPromptDraft)
				if prompt == "" {
					prompt = fmt.Sprintf("Review PR #%d: %s", pr.Number, pr.Title)
				}
				now := time.Now()
				th := protocol.Thread{
					ID:        nextLocalID("th"),
					Kind:      protocol.ThreadKindThread,
					ProjectID: pr.ProjectID,
					Title:     fmt.Sprintf("PR #%d: %s", pr.Number, pr.Title),
					Branch:    pr.HeadBranch,
					Status:    protocol.ThreadStatusIdle,
					CreatedAt: now,
					UpdatedAt: now,
				}
				st.UpsertThread(th)
				pr.LinkedThreadID = th.ID
				ps.ChatPromptDraft = ""
				runRPC(st, func(ctx context.Context) error {
					_, err := st.Backend.CreateThread(ctx, protocol.ThreadCreateParams{
						ProjectID:     pr.ProjectID,
						Title:         th.Title,
						BaseBranch:    pr.BaseBranch,
						InitialPrompt: prompt,
					})
					return err
				}, nil)
				st.OpenOrFocusThread(th.ID)
			})
		})
}

func renderNewPRModal(c *ui.Context, st *state.AppState, ps *pullsPageState) {
	pal := theme.Current(c)
	open := true
	ui.DialogBase(c.Key("new-pr-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.45)).Center().Padding(24)
		panel.
			Width(500).
			Radius(12).
			Background(pal.SurfaceElevated).
			Border(1, pal.Border).
			Shadow(0, 16, 40, 0, ui.RGBA(0, 0, 0, 0.35)).
			Padding(20).
			Gap(12)

		ui.Text(c, "New Pull Request").FontSize(15).Bold().TextColor(pal.Text)
		ui.TextInput(c.Key("new-pr-title"), &ps.NewTitle).FillWidth().Placeholder("Pull request title...")
		ui.Row(c).FillWidth().Gap(8).Children(func() {
			ui.TextInput(c.Key("new-pr-head"), &ps.NewHead).Grow(1).Placeholder("Head branch (e.g. feat/ui)")
			ui.TextInput(c.Key("new-pr-base"), &ps.NewBase).Grow(1).Placeholder("Base branch (e.g. main)")
		})
		ui.TextArea(c.Key("new-pr-body"), &ps.NewBody).FillWidth().Height(100).Placeholder("Summary & test plan...")
		ui.Checkbox(c.Key("new-pr-draft"), &ps.NewDraft, "Open as Draft PR")

		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
			ui.Button(c.Key("new-pr-cancel"), "Cancel").OnClick(func() {
				ps.NewModalOpen = false
			})
			primaryActionButton(c, "new-pr-submit", "arrow.triangle.pull", "Create PR", func() {
				title := strings.TrimSpace(ps.NewTitle)
				if title == "" {
					return
				}
				num := len(st.Pulls) + 1
				repo := "local/repo"
				if len(st.Projects) > 0 && st.Projects[0].Name != "" {
					repo = st.Projects[0].Name
				}
				stState := protocol.PullStateOpen
				if ps.NewDraft {
					stState = protocol.PullStateDraft
				}
				now := time.Now()
				pr := protocol.PullRequest{
					ID:           fmt.Sprintf("%s#%d", repo, num),
					RepoFullName: repo,
					Number:       num,
					Title:        title,
					Body:         ps.NewBody,
					State:        stState,
					Draft:        ps.NewDraft,
					HeadBranch:   nonEmpty(ps.NewHead, "HEAD"),
					BaseBranch:   nonEmpty(ps.NewBase, "main"),
					CreatedAt:    now,
					UpdatedAt:    now,
				}
				st.Pulls = append([]protocol.PullRequest{pr}, st.Pulls...)
				ps.SelectedPullID = pr.ID
				ps.NewTitle = ""
				ps.NewBody = ""
				ps.NewModalOpen = false
				runRPC(st, func(ctx context.Context) error {
					return st.Backend.Call(ctx, protocol.MethodPRCreate, protocol.PRCreateParams{
						Title:      pr.Title,
						Body:       pr.Body,
						HeadBranch: pr.HeadBranch,
						BaseBranch: pr.BaseBranch,
						Draft:      pr.Draft,
					}, nil)
				}, nil)
				st.PushToast(state.ToastSuccess, "Pull request created", pr.ID)
			})
		})
	})
	if !open {
		ps.NewModalOpen = false
	}
}

type pullCounts struct {
	open, draft, merged, all int
}

func countPulls(pulls []protocol.PullRequest) pullCounts {
	var c pullCounts
	c.all = len(pulls)
	for _, pr := range pulls {
		switch {
		case pr.State == protocol.PullStateMerged:
			c.merged++
		case pr.Draft || pr.State == protocol.PullStateDraft:
			c.draft++
		case pr.State == protocol.PullStateOpen:
			c.open++
		}
	}
	return c
}

func filterPulls(pulls []protocol.PullRequest, ps *pullsPageState) []protocol.PullRequest {
	out := make([]protocol.PullRequest, 0, len(pulls))
	for _, pr := range pulls {
		switch ps.FilterTab {
		case pullFilterOpen:
			if pr.State != protocol.PullStateOpen || pr.Draft {
				continue
			}
		case pullFilterDraft:
			if !pr.Draft && pr.State != protocol.PullStateDraft {
				continue
			}
		case pullFilterMerged:
			if pr.State != protocol.PullStateMerged {
				continue
			}
		}
		if !matchesQuery(ps.Search, pr.Title, pr.RepoFullName, pr.HeadBranch, pr.BaseBranch, pr.Author) {
			continue
		}
		out = append(out, pr)
	}
	return out
}

func pullStateVisuals(pal theme.Palette, pr protocol.PullRequest) (ui.Color, ui.Color, string) {
	switch {
	case pr.State == protocol.PullStateMerged:
		return pal.Accent, pal.AccentSoft, "Merged"
	case pr.State == protocol.PullStateClosed:
		return pal.Danger, pal.DangerSoft, "Closed"
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return pal.TextMuted, pal.SurfaceHover, "Draft"
	default:
		return pal.Success, pal.SuccessSoft, "Open"
	}
}

func summarizeChecks(checks []protocol.PullCheck) (passed, failed int) {
	for _, chk := range checks {
		switch strings.ToLower(chk.Conclusion) {
		case "success", "neutral", "skipped":
			passed++
		case "failure", "timed_out", "action_required":
			failed++
		}
	}
	return passed, failed
}

func checkVisuals(pal theme.Palette, chk protocol.PullCheck) (ui.Color, ui.Color, string) {
	switch strings.ToLower(chk.Conclusion) {
	case "success":
		return pal.Success, pal.SuccessSoft, "checkmark"
	case "failure":
		return pal.Danger, pal.DangerSoft, "exclamationmark.triangle"
	default:
		return pal.Warning, pal.WarningSoft, "bolt"
	}
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}
