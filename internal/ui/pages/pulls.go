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

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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
	DiffFiles     map[string][]protocol.PullDiffFile
	DiffFetched   map[string]bool
	DiffLoading   map[string]bool
	DiffError     map[string]string
	DetailFetched map[string]bool
	DetailLoading map[string]bool
	Comments      map[string][]protocol.PullComment
	CommentDraft  string
	ReviewDraft   string
	ReviewEvent   int // 0=Comment, 1=Approve, 2=Request Changes
	LoadedDiffID  string
	LoadedFile    string
	DiffState     editor.DiffState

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
		FilterTab:     pullFilterOpen,
		DetailTab:     pullTabOverview,
		NewBase:       "main",
		DiffFiles:     make(map[string][]protocol.PullDiffFile),
		DiffFetched:   make(map[string]bool),
		DiffLoading:   make(map[string]bool),
		DiffError:     make(map[string]string),
		DetailFetched: make(map[string]bool),
		DetailLoading: make(map[string]bool),
		Comments:      make(map[string][]protocol.PullComment),
	}
}

func ensurePullsMaps(ps *pullsPageState) {
	if ps.DiffFiles == nil {
		ps.DiffFiles = make(map[string][]protocol.PullDiffFile)
	}
	if ps.DiffFetched == nil {
		ps.DiffFetched = make(map[string]bool)
	}
	if ps.DiffLoading == nil {
		ps.DiffLoading = make(map[string]bool)
	}
	if ps.DiffError == nil {
		ps.DiffError = make(map[string]string)
	}
	if ps.DetailFetched == nil {
		ps.DetailFetched = make(map[string]bool)
	}
	if ps.DetailLoading == nil {
		ps.DetailLoading = make(map[string]bool)
	}
	if ps.Comments == nil {
		ps.Comments = make(map[string][]protocol.PullComment)
	}
}

func repoPathForPull(st *state.AppState, pr *protocol.PullRequest) string {
	if st == nil {
		return ""
	}
	if pr != nil {
		if pr.ProjectID != "" {
			for _, proj := range st.Projects {
				if proj.ID == pr.ProjectID {
					if pr.RepoFullName != "" {
						for _, r := range proj.Repos {
							if r.RepoFullName == pr.RepoFullName && r.LocalPath != "" {
								return r.LocalPath
							}
						}
					}
					if proj.RootPath != "" {
						return proj.RootPath
					}
				}
			}
		}
		if pr.RepoFullName != "" {
			for _, proj := range st.Projects {
				for _, r := range proj.Repos {
					if r.RepoFullName == pr.RepoFullName && r.LocalPath != "" {
						return r.LocalPath
					}
				}
				if proj.RepoIdentity == pr.RepoFullName && proj.RootPath != "" {
					return proj.RootPath
				}
			}
		}
	}
	return defaultRepoPath(st)
}

// projectIDForRepoPath returns the project rooted at repoPath, or "".
func projectIDForRepoPath(st *state.AppState, repoPath string) string {
	if st == nil || repoPath == "" {
		return ""
	}
	for _, proj := range st.Projects {
		if proj.RootPath == repoPath {
			return proj.ID
		}
	}
	return ""
}

func defaultRepoPath(st *state.AppState) string {
	if st == nil {
		return ""
	}
	for _, proj := range st.Projects {
		if proj.RootPath != "" {
			return proj.RootPath
		}
	}
	return ""
}

func mergePullUpdate(dst *protocol.PullRequest, src protocol.PullRequest) {
	if src.ID == "" {
		src.ID = dst.ID
	}
	if src.ProjectID == "" {
		src.ProjectID = dst.ProjectID
	}
	if src.LinkedThreadID == "" {
		src.LinkedThreadID = dst.LinkedThreadID
	}
	if len(src.Checks) == 0 && len(dst.Checks) > 0 {
		src.Checks = dst.Checks
	}
	if src.ChangedFiles == 0 && dst.ChangedFiles > 0 {
		src.ChangedFiles = dst.ChangedFiles
	}
	if src.Body == "" && dst.Body != "" {
		src.Body = dst.Body
	}
	*dst = src
}

func fetchPullDetailAndChecks(st *state.AppState, ps *pullsPageState, pr protocol.PullRequest, refresh bool) {
	ensurePullsMaps(ps)
	if !refresh && (ps.DetailFetched[pr.ID] || ps.DetailLoading[pr.ID]) {
		return
	}
	ps.DetailLoading[pr.ID] = true
	repoPath := repoPathForPull(st, &pr)
	params := protocol.PRGetParams{
		RepoPath: repoPath,
		RepoFull: pr.RepoFullName,
		Number:   pr.Number,
		Refresh:  refresh,
	}
	prID := pr.ID
	var detail protocol.PullRequest
	var detailOK bool
	var checksRes protocol.PRChecksResult
	var checksOK bool
	var commentsRes protocol.PRCommentsResult
	var commentsOK bool
	runRPC(st, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodPRGet, params, &detail); err == nil && (detail.ID != "" || detail.Number > 0) {
			detailOK = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodPRChecks, params, &checksRes); err == nil {
			checksOK = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodPRComments, params, &commentsRes); err == nil {
			commentsOK = true
		}
		return nil
	}, func(_ error) {
		ps.DetailLoading[prID] = false
		ps.DetailFetched[prID] = true
		if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
			if detailOK {
				if detail.ID == "" {
					detail.ID = prID
				}
				if detail.ProjectID == "" {
					detail.ProjectID = st.Pulls[idx].ProjectID
				}
				if detail.LinkedThreadID == "" {
					detail.LinkedThreadID = st.Pulls[idx].LinkedThreadID
				}
				if len(detail.Checks) == 0 && len(st.Pulls[idx].Checks) > 0 {
					detail.Checks = st.Pulls[idx].Checks
				}
				if detail.ChangedFiles == 0 && st.Pulls[idx].ChangedFiles > 0 {
					detail.ChangedFiles = st.Pulls[idx].ChangedFiles
				}
				if detail.Body == "" && st.Pulls[idx].Body != "" {
					detail.Body = st.Pulls[idx].Body
				}
				st.Pulls[idx] = detail
			}
			if checksOK && len(checksRes.Checks) > 0 {
				st.Pulls[idx].Checks = checksRes.Checks
			}
		}
		if commentsOK {
			ps.Comments[prID] = commentsRes.Comments
		}
	})
}

func fetchPullDiff(st *state.AppState, ps *pullsPageState, pr protocol.PullRequest, refresh bool) {
	ensurePullsMaps(ps)
	if !refresh && (ps.DiffFetched[pr.ID] || ps.DiffLoading[pr.ID]) {
		return
	}
	ps.DiffLoading[pr.ID] = true
	ps.DiffError[pr.ID] = ""
	repoPath := repoPathForPull(st, &pr)
	params := protocol.PRGetParams{
		RepoPath: repoPath,
		RepoFull: pr.RepoFullName,
		Number:   pr.Number,
		Refresh:  refresh,
	}
	prID := pr.ID
	var res protocol.PRDiffResult
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodPRDiff, params, &res)
	}, func(err error) {
		ps.DiffLoading[prID] = false
		ps.DiffFetched[prID] = true
		if err != nil {
			ps.DiffError[prID] = err.Error()
			return
		}
		ps.DiffFiles[prID] = res.Files
		ps.LoadedDiffID = ""
		ps.LoadedFile = ""
	})
}

// RenderPulls renders Nova's local `gh`-backed Pull Request dashboard and
// 3-tab PR Detail view (Overview, Guide, Diff) with ChatWithNova panel.
func (p *Pages) RenderPulls(c *ui.Context, st *state.AppState, route state.Route) ui.Element {
	p.ensureMarkdownLinks(c, st)
	ps := &p.Pulls
	ensurePullsMaps(ps)
	if route.Kind == state.RoutePullDetail && route.ID != "" {
		ps.SelectedPullID = route.ID
	}

	root := pageShell(c, "page-pulls")
	root.Children(func() {
		// If a PR is selected, show PR detail view; otherwise dashboard list.
		if ps.SelectedPullID != "" {
			if idx := slices.IndexFunc(st.Pulls, func(pr protocol.PullRequest) bool { return pr.ID == ps.SelectedPullID }); idx >= 0 {
				if !ps.DetailFetched[st.Pulls[idx].ID] && !ps.DetailLoading[st.Pulls[idx].ID] {
					fetchPullDetailAndChecks(st, ps, st.Pulls[idx], false)
				}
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
	filtered := filterPulls(st.Pulls, ps)

	pageToolbar(c, "pulls-toolbar", func() {
		toolbarGroup(c, func() {
			pageSearch(c, "pr-search", &ps.Search, &ps.SearchHandle, "Filter PRs by title, branch, repo...", 280)
			ghostActionButton(c, "pr-refresh", "arrow.clockwise", "Refresh", func() {
				repoPath := defaultRepoPath(st)
				var res protocol.PRListResult
				runRPC(st, func(ctx context.Context) error {
					var err error
					res, err = st.Backend.ListPulls(ctx, protocol.PRListParams{RepoPath: repoPath, Refresh: true})
					return err
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastInfo, "Pull requests refreshed", "Showing local cached pull requests")
						return
					}
					// Only this repo's entries: Overview panes keep other projects' PRs here.
					st.ReplaceRepoPulls(projectIDForRepoPath(st, repoPath), res.Pulls)
					st.PushToast(state.ToastSuccess, "Pull requests synced", "Updated from gh CLI")
				})
			})
		})
		pageAction(c, "pr-new-btn", "plus", "New PR", len(filtered) > 0, func() {
			ps.NewModalOpen = true
		})
	})

	counts := countPulls(st.Pulls)
	pageTabRow(c, "pulls-tabs", func() {
		for _, t := range []struct {
			key, label string
			tab        pullFilterTab
			n          int
		}{
			{"pr-tab-open", "Open", pullFilterOpen, counts.open},
			{"pr-tab-draft", "Draft", pullFilterDraft, counts.draft},
			{"pr-tab-merged", "Merged", pullFilterMerged, counts.merged},
			{"pr-tab-all", "All", pullFilterAll, counts.all},
		} {
			tab := t.tab
			pageTab(c, pageTabSpec{
				Key: t.key, Group: "pulls", Label: t.label, Count: fmt.Sprintf("%d", t.n),
				Active: ps.FilterTab == tab, OnClick: func() { ps.FilterTab = tab },
			})
		}
	})

	if len(filtered) == 0 {
		spec := theme.EmptyStateSpec{
			Icon:  "arrow.triangle.pull",
			Title: "No pull requests",
			Body:  "Pull requests for this project come from the local gh CLI. Refresh to sync them, or open one from a branch.",
			Action: func() {
				primaryActionButton(c, "pr-empty-new", "plus", "New PR", func() {
					ps.NewModalOpen = true
				})
			},
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "K"}, Text: "Jump to a pull request by number or title"},
				{Keys: []string{"⌘", "N"}, Text: "Start a thread that opens a pull request"},
			},
		}
		if len(st.Pulls) > 0 {
			spec.Title = "No pull requests here"
			spec.Body = "Nothing in this view matches. Try another tab or clear the filter."
			spec.Hints = nil
		}
		theme.EmptyStateWith(c, spec)
		return
	}

	type prGroup struct {
		key   string
		title string
		dot   ui.Color
		items []protocol.PullRequest
	}
	groupOrder := []struct {
		key   string
		title string
		dot   ui.Color
	}{
		{"open", "Open", pal.Tone(theme.ToneSuccess).Solid},
		{"draft", "Draft", pal.TextFaint},
		{"merged", "Merged", pal.Complete},
		{"closed", "Closed", pal.Tone(theme.ToneDanger).Solid},
	}
	byGroup := make(map[string][]protocol.PullRequest, 4)
	for _, pr := range filtered {
		switch {
		case pr.State == protocol.PullStateMerged:
			byGroup["merged"] = append(byGroup["merged"], pr)
		case pr.State == protocol.PullStateClosed:
			byGroup["closed"] = append(byGroup["closed"], pr)
		case pr.Draft || pr.State == protocol.PullStateDraft:
			byGroup["draft"] = append(byGroup["draft"], pr)
		default:
			byGroup["open"] = append(byGroup["open"], pr)
		}
	}
	var groups []prGroup
	for _, g := range groupOrder {
		if items := byGroup[g.key]; len(items) > 0 {
			groups = append(groups, prGroup{key: g.key, title: g.title, dot: g.dot, items: items})
		}
	}

	listHeader(c, "pr-list-hdr", "", fmt.Sprintf("%d pull requests", len(filtered)), nil, false, func() {
		columnTitle(c, "Repository / Branch", colWhere)
		columnTitle(c, "Checks", colPriority)
		columnTitle(c, "Changes", colDiff)
		columnTitle(c, "Author", colAssignee)
		columnTitle(c, "Updated", colDate)
	})

	pageList(c, "pr-list-scroll", &ps.ListScroll).Children(func() {
		for _, grp := range groups {
			g := grp
			ui.Column(c.Key("pr-grp-" + g.key)).FillWidth().Children(func() {
				groupLabel(c, "pr-grp-hdr-"+g.key, g.title, len(g.items), g.dot)
				ui.Column(c.Key("pr-grp-rows-" + g.key)).FillWidth().Children(func() {
					for _, pr := range g.items {
						renderPullRow(c, st, ps, pr)
					}
				})
			})
		}
	})
}

func renderPullRow(c *ui.Context, st *state.AppState, ps *pullsPageState, item protocol.PullRequest) {
	pal := theme.Current(c)
	row := theme.ListRow(c, "pr-row-"+item.ID, theme.ListRowSpec{Height: theme.RowHeightPage}).Label(item.Title)
	row.OnClick(func() {
		ps.SelectedPullID = item.ID
		ps.DetailTab = pullTabOverview
		ps.SelectedFileIdx = 0
		fetchPullDetailAndChecks(st, ps, item, false)
	})
	row.Children(func() {
		theme.Icon(c, "arrow.triangle.pull", theme.IconRow, pullStateTone(pal, item).Solid)
		codeCell(c, fmt.Sprintf("#%d", item.Number))
		rowTitle(c, item.Title)
		hues := make([]ui.Color, len(item.Labels))
		for i := range hues {
			hues[i] = pal.Info
		}
		ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Children(func() {
			dotChips(c, item.Labels, hues)
		})
		ui.Box(c).Grow(1)
		// The head branch gives way first, so the target always shows.
		ui.Row(c).Width(colWhere).Justify(ui.End).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
			theme.Small.Apply(ui.Text(c, item.RepoFullName+" · "+item.HeadBranch)).TextColor(pal.TextMuted).SingleLine().Shrink(1)
			theme.Small.Apply(ui.Text(c, "→ "+item.BaseBranch)).TextColor(pal.TextMuted).SingleLine().Shrink(0)
		})
		ui.Row(c).Width(colPriority).AlignItems(ui.Center).Justify(ui.End).Gap(theme.Space6).Shrink(0).Children(func() {
			if len(item.Checks) == 0 {
				return
			}
			passed, failed := summarizeChecks(item.Checks)
			if failed > 0 {
				theme.TonalChip(c, theme.ToneDanger, fmt.Sprintf("%d failed", failed))
				return
			}
			theme.Icon(c, "checkmark", 12, pal.Tone(theme.ToneSuccess).Solid)
			theme.Tabular(theme.Small.Apply(ui.Text(c, fmt.Sprintf("%d/%d", passed, len(item.Checks))))).TextColor(pal.TextSecondary)
		})
		ui.Row(c).Width(colDiff).Justify(ui.End).Shrink(0).Children(func() {
			if item.Additions > 0 || item.Deletions > 0 {
				diffStat(c, item.Additions, item.Deletions)
			}
		})
		author := ""
		if item.Author != "" {
			author = "@" + item.Author
		}
		cell(c, theme.Small, author, pal.TextMuted, colAssignee)
		dateCell(c, item.UpdatedAt)
	})
}

func (p *Pages) renderPullDetailView(c *ui.Context, st *state.AppState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls
	prID := pr.ID

	// Bar: back, state, number and branches; Chat with Nova on the right.
	pageToolbar(c, "pr-detail-toolbar", func() {
		toolbarGroup(c, func() {
			theme.Button(c, "pr-det-back", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "chevron.left", Tooltip: "Back to Pull requests"}).OnClick(func() {
				ps.SelectedPullID = ""
				if st.ActiveRoute().Kind == state.RoutePullDetail {
					st.Navigate(state.Route{Kind: state.RoutePulls})
				}
			})
			theme.Chip(c, theme.ChipSpec{Kind: theme.ChipTonal, Hue: pullStateTone(pal, *pr).Solid, Icon: "arrow.triangle.pull", Label: pullStateLabel(*pr)})
			theme.Tabular(theme.Mono.Apply(ui.Text(c, fmt.Sprintf("#%d", pr.Number)))).TextColor(pal.TextMuted).SingleLine()
			theme.Mono.Apply(ui.Text(c, pr.HeadBranch+" → "+pr.BaseBranch)).TextColor(pal.TextMuted).SingleLine().Shrink(1)
		})
		theme.Button(c, "pr-chat-nova", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "sparkles", Label: "Chat with Nova", Active: ps.ChatPanelOpen}).OnClick(func() {
			ps.ChatPanelOpen = !ps.ChatPanelOpen
		})
	})
	pageTabRow(c, "pr-detail-tabs", func() {
		pageTab(c, pageTabSpec{Key: "pr-sub-overview", Group: "pr-detail", Icon: "doc.text", Label: "Overview", Active: ps.DetailTab == pullTabOverview, OnClick: func() {
			ps.DetailTab = pullTabOverview
		}})
		pageTab(c, pageTabSpec{Key: "pr-sub-guide", Group: "pr-detail", Icon: "sparkles", Label: "Guide", Active: ps.DetailTab == pullTabGuide, OnClick: func() {
			ps.DetailTab = pullTabGuide
		}})
		n := max(pr.ChangedFiles, len(ps.DiffFiles[prID]))
		pageTab(c, pageTabSpec{Key: "pr-sub-diff", Group: "pr-detail", Icon: "rectangle.split.2x1", Label: "Diff", Name: fmt.Sprintf("Diff (%d)", n), Count: fmt.Sprintf("%d", n), Active: ps.DetailTab == pullTabDiff, OnClick: func() {
			ps.DetailTab = pullTabDiff
			fetchPullDiff(st, ps, *pr, false)
		}})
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
			renderPullChatWithNovaPanel(c, st, ps, pr)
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
		Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24).
		AlignItems(ui.Center).
		Children(func() {
			ui.Column(c).FillWidth().MaxWidth(theme.ReadingWidth).Gap(theme.Space24).Children(func() {
				theme.Heading.Apply(ui.Text(c, pr.Title)).TextColor(pal.Text).LineHeight(1.3).FillWidth()

				// Properties
				ui.Column(c).FillWidth().Children(func() {
					propRow(c, "Repository", func() {
						theme.Mono.Apply(ui.Text(c, pr.RepoFullName)).TextColor(pal.TextSecondary)
					})
					propRow(c, "Branch", func() {
						theme.Mono.Apply(ui.Text(c, pr.HeadBranch+" → "+pr.BaseBranch)).TextColor(pal.TextSecondary)
					})
					if pr.Author != "" {
						propRow(c, "Author", func() {
							theme.Body.Apply(ui.Text(c, "@"+pr.Author)).TextColor(pal.TextSecondary)
						})
					}
					if len(pr.Reviewers) > 0 {
						propRow(c, "Reviewers", func() {
							for _, rev := range pr.Reviewers {
								theme.NeutralChip(c, "@"+rev)
							}
						})
					}
					if pr.Mergeable != "" {
						propRow(c, "Mergeable", func() {
							theme.Body.Apply(ui.Text(c, pr.Mergeable)).TextColor(pal.TextSecondary)
						})
					}
					propRow(c, "Changes", func() {
						diffStat(c, pr.Additions, pr.Deletions)
						theme.Tabular(theme.Small.Apply(ui.Text(c, fmt.Sprintf("in %d files", pr.ChangedFiles)))).TextColor(pal.TextMuted)
					})
					if len(pr.Labels) > 0 {
						propRow(c, "Labels", func() {
							for _, lb := range pr.Labels {
								theme.DotChip(c, pal.Info, lb)
							}
						})
					}
				})

				// Description
				detailSection(c, "pr-desc-card", "Description", -1, nil, func() {
					if strings.TrimSpace(pr.Body) == "" {
						theme.Body.Apply(ui.Text(c, "No pull request description provided.")).TextColor(pal.TextFaint)
					} else {
						markdown.View(c.Key("pr-body-md-"+pr.ID), pr.Body, &p.MarkdownOpts).FillWidth()
					}
				})

				// CI checks
				detailSection(c, "pr-checks-card", "CI Checks", len(pr.Checks), nil, func() {
					if len(pr.Checks) == 0 {
						theme.Small.Apply(ui.Text(c, "No CI checks reported for this pull request.")).TextColor(pal.TextFaint)
						return
					}
					theme.CardSurface(ui.Column(c), pal).FillWidth().Dividers(theme.HairlineWidth, pal.Hairline).Children(func() {
						for i, chk := range pr.Checks {
							tone, icon := checkTone(chk)
							ui.Row(c.Key(fmt.Sprintf("pr-chk-%d", i))).
								FillWidth().
								Height(theme.RowHeightPage).
								Padding(0, theme.Space12).
								AlignItems(ui.Center).
								Gap(theme.Space8).
								Children(func() {
									theme.Icon(c, icon, theme.IconControl, pal.Tone(tone).Solid)
									theme.Body.Apply(ui.Text(c, chk.Name)).TextColor(pal.Text).SingleLine().Grow(1)
									statusText := chk.Conclusion
									if statusText == "" {
										statusText = chk.Status
									}
									if tone == theme.ToneDanger {
										theme.TonalChip(c, tone, statusText)
									} else {
										theme.Small.Apply(ui.Text(c, statusText)).TextColor(pal.TextMuted)
									}
								})
						}
					})
				})

				// MergeControls card (Merge / Draft / Ready / Close / Reopen)
				repoPath := repoPathForPull(st, pr)
				prID := pr.ID
				detailSection(c, "pr-merge-controls", "Merge & Lifecycle Controls", -1, nil, func() {
					ui.Row(c).FillWidth().Wrap().Gap(theme.Space8).AlignItems(ui.Center).Children(func() {
						if pr.State == protocol.PullStateOpen || pr.State == protocol.PullStateDraft {
							primaryActionButton(c, "pr-ctrl-merge", "checkmark", "Squash & Merge", func() {
								num := pr.Number
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRMerge, protocol.PRMergeParams{
										RepoPath: repoPath,
										Number:   num,
										Method:   "squash",
									}, nil)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Merge failed", err.Error())
										return
									}
									if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
										st.Pulls[idx].State = protocol.PullStateMerged
										st.Pulls[idx].Draft = false
										st.Pulls[idx].UpdatedAt = time.Now()
									}
									st.PushToast(state.ToastSuccess, "Pull request merged", fmt.Sprintf("#%d merged", num))
								})
							})
							if pr.Draft {
								subtleActionButton(c, "pr-ctrl-ready", "checkmark", "Mark Ready for Review", false, func() {
									num := pr.Number
									var updated protocol.PullRequest
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
											RepoPath: repoPath,
											Number:   num,
											Action:   "ready",
										}, &updated)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Action failed", err.Error())
											return
										}
										if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
											if updated.ID != "" {
												mergePullUpdate(&st.Pulls[idx], updated)
											} else {
												st.Pulls[idx].Draft = false
												st.Pulls[idx].State = protocol.PullStateOpen
											}
										}
									})
								})
							} else {
								subtleActionButton(c, "pr-ctrl-draft", "doc.text", "Convert to Draft", false, func() {
									num := pr.Number
									var updated protocol.PullRequest
									runRPC(st, func(ctx context.Context) error {
										return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
											RepoPath: repoPath,
											Number:   num,
											Action:   "draft",
										}, &updated)
									}, func(err error) {
										if err != nil {
											st.PushToast(state.ToastError, "Action failed", err.Error())
											return
										}
										if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
											if updated.ID != "" {
												mergePullUpdate(&st.Pulls[idx], updated)
											} else {
												st.Pulls[idx].Draft = true
												st.Pulls[idx].State = protocol.PullStateDraft
											}
										}
									})
								})
							}
							subtleActionButton(c, "pr-ctrl-close", "xmark", "Close PR", true, func() {
								num := pr.Number
								var updated protocol.PullRequest
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
										RepoPath: repoPath,
										Number:   num,
										Action:   "close",
									}, &updated)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Close failed", err.Error())
										return
									}
									if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
										if updated.ID != "" {
											mergePullUpdate(&st.Pulls[idx], updated)
										} else {
											st.Pulls[idx].State = protocol.PullStateClosed
										}
									}
								})
							})
						} else if pr.State == protocol.PullStateClosed {
							primaryActionButton(c, "pr-ctrl-reopen", "arrow.clockwise", "Reopen PR", func() {
								num := pr.Number
								var updated protocol.PullRequest
								runRPC(st, func(ctx context.Context) error {
									return st.Backend.Call(ctx, protocol.MethodPRAction, protocol.PRActionParams{
										RepoPath: repoPath,
										Number:   num,
										Action:   "reopen",
									}, &updated)
								}, func(err error) {
									if err != nil {
										st.PushToast(state.ToastError, "Reopen failed", err.Error())
										return
									}
									if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
										if updated.ID != "" {
											mergePullUpdate(&st.Pulls[idx], updated)
										} else {
											st.Pulls[idx].State = protocol.PullStateOpen
										}
									}
								})
							})
						} else {
							theme.Chip(c, theme.ChipSpec{Kind: theme.ChipTonal, Hue: pal.Complete, Icon: "checkmark", Label: "Merged"})
						}
					})
				})

				// PR Comments card (wired to pr.comments & pr.comment with RepoPath)
				comments := ps.Comments[prID]
				detailSection(c, "pr-comments-card", "Comments", len(comments), nil, func() {
					if len(comments) == 0 {
						theme.Small.Apply(ui.Text(c, "No comments yet.")).TextColor(pal.TextFaint)
					} else {
						for _, cm := range comments {
							commentCard(c, "pr-cm-"+cm.ID, nonEmpty(cm.Author, "reviewer"), cm.CreatedAt, func() {
								markdown.View(c.Key("pr-cm-md-"+cm.ID), cm.Body, &p.MarkdownOpts).FillWidth()
							})
						}
					}
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
						theme.Field(c.Key("pr-cm-draft"), &ps.CommentDraft, theme.FieldSpec{}).Grow(1).Placeholder("Add a comment on #" + fmt.Sprintf("%d", pr.Number) + "...")
						subtleActionButton(c, "pr-cm-post", "checkmark", "Comment", false, func() {
							body := strings.TrimSpace(ps.CommentDraft)
							if body == "" {
								return
							}
							num := pr.Number
							var created protocol.PullComment
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRComment, protocol.PRCommentParams{
									RepoPath: repoPath,
									Number:   num,
									Body:     body,
								}, &created)
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Comment failed", err.Error())
									return
								}
								if created.ID == "" {
									created = protocol.PullComment{
										ID:        nextLocalID("prc"),
										Author:    nonEmpty(st.Preferences.UserName, "local"),
										Body:      body,
										CreatedAt: time.Now(),
										UpdatedAt: time.Now(),
									}
								}
								ps.Comments[prID] = append(ps.Comments[prID], created)
								ps.CommentDraft = ""
								st.PushToast(state.ToastSuccess, "Comment posted", fmt.Sprintf("#%d", num))
							})
						})
					})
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
				"3. Use **Chat with Nova** to ask for targeted edge-case or regression analysis.",
			pr.Number, pr.HeadBranch, pr.BaseBranch, pr.Additions, pr.Deletions, pr.ChangedFiles, len(pr.Checks),
		)
	}

	ui.Scroll(c.Key("pr-guide-scroll")).
		TrackScroll(&ps.DetailScroll).
		Grow(1).
		FillWidth().
		Padding(theme.Space20, theme.Space24, theme.Space32, theme.Space24).
		AlignItems(ui.Center).
		Children(func() {
			cardBox(c, "pr-guide-card").MaxWidth(theme.ReadingWidth).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
					theme.Icon(c, "sparkles", theme.IconRow, pal.TextMuted)
					theme.Title.Apply(ui.Text(c, "Structured PR Walkthrough")).TextColor(pal.Text)
				})
				markdown.View(c.Key("pr-guide-md-"+pr.ID), guide, &p.MarkdownOpts).FillWidth()
			})
		})
}

func (p *Pages) renderPullDiffTab(c *ui.Context, st *state.AppState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ps := &p.Pulls
	ensurePullsMaps(ps)

	if !ps.DiffFetched[pr.ID] && !ps.DiffLoading[pr.ID] {
		fetchPullDiff(st, ps, *pr, false)
	}

	files := ps.DiffFiles[pr.ID]
	repoPath := repoPathForPull(st, pr)

	if len(files) == 0 {
		ui.Column(c.Key("pr-diff-empty")).Grow(1).FillWidth().Padding(theme.Space12, theme.Space16).Gap(theme.Space8).Children(func() {
			theme.SectionLabel(c, theme.SectionLabelSpec{Title: "Changed Files", Trailing: func() {
				ghostActionButton(c, "pr-diff-refresh-empty", "arrow.clockwise", "Refresh Diff", func() {
					fetchPullDiff(st, ps, *pr, true)
				})
			}})
			switch {
			case ps.DiffLoading[pr.ID]:
				theme.EmptyState(c, "rectangle.split.2x1", "Loading pull request diff...", "Fetching real patch from gh CLI.", nil)
			case ps.DiffError[pr.ID] != "":
				theme.EmptyState(c, "exclamationmark.triangle", "Unable to load PR diff", ps.DiffError[pr.ID], func() {
					primaryActionButton(c, "pr-diff-retry", "arrow.clockwise", "Retry", func() {
						fetchPullDiff(st, ps, *pr, true)
					})
				})
			default:
				theme.EmptyState(c, "rectangle.split.2x1", "No changed files", "No diff files were returned for this pull request.", func() {
					primaryActionButton(c, "pr-diff-reload", "arrow.clockwise", "Refresh Diff", func() {
						fetchPullDiff(st, ps, *pr, true)
					})
				})
			}
		})
		return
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
			parsed, err := editor.ParsePatch(cur.Patch)
			if err != nil || len(parsed) == 0 {
				wrapped := fmt.Sprintf("--- a/%s\n+++ b/%s\n%s", cur.Path, cur.Path, cur.Patch)
				parsed, err = editor.ParsePatch(wrapped)
			}
			if err == nil && len(parsed) > 0 {
				if cur.OldContent != "" || cur.NewContent != "" {
					_ = ps.DiffState.SetPatchFiles(parsed[0], cur.OldContent, cur.NewContent)
				} else {
					ps.DiffState.SetPatch(parsed[0])
				}
			} else if cur.OldContent == "" && cur.NewContent == "" {
				ps.DiffState.New = editor.NewBuffer(cur.Patch)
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
			Width(272).
			FillHeight().
			Background(pal.Panel).
			Padding(theme.Space8).
			Gap(theme.Space6).
			Shrink(0).
			Children(func() {
				viewedCount := 0
				for _, f := range files {
					if f.Viewed {
						viewedCount++
					}
				}
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space6).Padding(0, 0, 0, theme.Space4).Children(func() {
					theme.Segmented(c.Key("pr-diff-mode"), &ps.DiffLayout, "Split", "Unified").Label("Diff view layout")
					theme.Button(c, "pr-diff-refresh", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "arrow.clockwise", Tooltip: "Refresh diff"}).OnClick(func() {
						fetchPullDiff(st, ps, *pr, true)
					})
				})

				theme.SectionLabel(c, theme.SectionLabelSpec{Title: "Changed Files", Count: fmt.Sprintf("%d/%d viewed", viewedCount, len(files))})
				ui.Scroll(c.Key("pr-diff-files-scroll")).Grow(1).FillWidth().Children(func() {
					for i := range files {
						idx := i
						f := files[idx]
						isSel := idx == ps.SelectedFileIdx
						row := theme.StyleListRow(
							ui.Row(c.Key(fmt.Sprintf("pr-df-%d", idx))).FillWidth().Padding(0, theme.Space8).AlignItems(ui.Center).Gap(theme.Space8),
							pal,
							theme.ListRowSpec{Selected: isSel},
						)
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
								FillHeight().
								AlignItems(ui.Center).
								Justify(ui.SpaceBetween).
								Gap(theme.Space6).
								Cursor(ui.CursorPointer).
								Label(f.Path)
							selBtn.OnClick(func() {
								ps.SelectedFileIdx = idx
							})
							selBtn.Children(func() {
								fg := pal.TextSecondary
								if isSel {
									fg = pal.Text
								}
								theme.Small.Apply(ui.Text(c, f.Path)).TextColor(fg).SingleLine().Shrink(1)
								diffStat(c, f.Additions, f.Deletions)
							})
						})
					}
				})
			})

		theme.VerticalDivider(c)

		// Right DiffView + Review Comment Composer
		ui.Column(c.Key("pr-diff-viewer-col")).Grow(1).FillHeight().Clip().Children(func() {
			ui.Row(c).FillWidth().Height(theme.RowHeightPage).Padding(0, theme.Space16).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Panel).Shrink(0).Children(func() {
				theme.Mono.Apply(ui.Text(c, cur.Path)).TextColor(pal.Text).SingleLine().Shrink(1)
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Children(func() {
					diffStat(c, cur.Additions, cur.Deletions)
					renderCheckToggle(c, "pr-cur-viewed", cur.Viewed, func() {
						cur.Viewed = !cur.Viewed
						viewed := cur.Viewed
						path := cur.Path
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodPRMarkViewed, protocol.PRMarkViewedParams{
								PullID: pr.ID,
								Path:   path,
								Viewed: viewed,
							}, nil)
						}, nil)
					})
					theme.Small.Apply(ui.Text(c, "Viewed")).TextColor(pal.TextMuted)
				})
			})
			theme.Divider(c)

			editor.DiffView(c.Key("pr-diff-view-"+pr.ID), &ps.DiffState).Grow(1).FillWidth()

			theme.Divider(c)
			// Review comment composer
			ui.Column(c.Key("pr-review-composer")).FillWidth().Padding(theme.Space12, theme.Space16).Gap(theme.Space8).Background(pal.Panel).Shrink(0).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
					theme.Caption.Apply(ui.Text(c, "Review & Comment")).TextColor(pal.TextMuted)
					theme.Segmented(c.Key("pr-rev-event"), &ps.ReviewEvent, "Comment", "Approve", "Request Changes").Label("Review action")
				})
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
					theme.Field(c.Key("pr-rev-draft"), &ps.ReviewDraft, theme.FieldSpec{}).Grow(1).Placeholder("Leave a review comment on " + cur.Path + "...")
					primaryActionButton(c, "pr-rev-submit", "checkmark", "Submit Review", func() {
						body := strings.TrimSpace(ps.ReviewDraft)
						events := []string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}
						ev := events[ps.ReviewEvent]
						if body == "" && ev == "COMMENT" {
							return
						}
						num := pr.Number
						prID := pr.ID
						filePath := cur.Path
						if ev == "COMMENT" {
							var created protocol.PullComment
							runRPC(st, func(ctx context.Context) error {
								return st.Backend.Call(ctx, protocol.MethodPRComment, protocol.PRCommentParams{
									RepoPath: repoPath,
									Number:   num,
									Body:     body,
									Path:     filePath,
								}, &created)
							}, func(err error) {
								if err != nil {
									st.PushToast(state.ToastError, "Comment failed", err.Error())
									return
								}
								if created.ID == "" {
									created = protocol.PullComment{
										ID:        nextLocalID("prc"),
										Author:    nonEmpty(st.Preferences.UserName, "local"),
										Body:      body,
										Path:      filePath,
										CreatedAt: time.Now(),
										UpdatedAt: time.Now(),
									}
								}
								ps.Comments[prID] = append(ps.Comments[prID], created)
								ps.ReviewDraft = ""
								st.PushToast(state.ToastSuccess, "Comment posted", fmt.Sprintf("%s on #%d", filePath, num))
							})
							return
						}
						var rev protocol.PullReview
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodPRReview, protocol.PRReviewParams{
								RepoPath: repoPath,
								Number:   num,
								Event:    ev,
								Body:     body,
							}, &rev)
						}, func(err error) {
							if err != nil {
								st.PushToast(state.ToastError, "Review failed", err.Error())
								return
							}
							if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 && rev.ID != "" {
								st.Pulls[idx].Reviews = append(st.Pulls[idx].Reviews, rev)
							}
							ps.ReviewDraft = ""
							st.PushToast(state.ToastSuccess, "Review submitted", fmt.Sprintf("%s on #%d", ev, num))
						})
					})
				})
			})
		})
	})
}

func renderPullChatWithNovaPanel(c *ui.Context, st *state.AppState, ps *pullsPageState, pr *protocol.PullRequest) {
	pal := theme.Current(c)
	ui.Column(c.Key("pr-nova-panel")).
		Width(340).
		FillHeight().
		Background(pal.Panel).
		Padding(theme.Space12, theme.Space16).
		Gap(theme.Space12).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
					theme.Icon(c, "sparkles", theme.IconRow, pal.TextMuted)
					theme.Title.Apply(ui.Text(c, "Chat with Nova")).TextColor(pal.Text)
				})
				theme.Button(c, "pr-nova-close", theme.ButtonSpec{Variant: theme.ButtonGhost, Icon: "xmark", Tooltip: "Close panel"}).OnClick(func() {
					ps.ChatPanelOpen = false
				})
			})
			ui.Textf(c, "Context attached: #%d %s (%s → %s)", pr.Number, pr.Title, pr.HeadBranch, pr.BaseBranch).
				FontSize(theme.Small.Spec().Size).TextColor(pal.TextMuted)

			if pr.LinkedThreadID != "" {
				subtleActionButton(c, "pr-open-linked-thread", "bubble.left.and.bubble.right", "Open Linked Thread", false, func() {
					st.OpenOrFocusThread(pr.LinkedThreadID)
				})
			}

			ui.TextArea(c.Key("pr-nova-prompt"), &ps.ChatPromptDraft).
				FillWidth().
				Height(110).
				Placeholder("Ask Nova to review diffs, explain changes, or fix failing checks...")

			primaryActionButton(c, "pr-nova-launch", "sparkles", "Open in Thread", func() {
				prompt := strings.TrimSpace(ps.ChatPromptDraft)
				if prompt == "" {
					prompt = fmt.Sprintf("Review PR #%d: %s", pr.Number, pr.Title)
				}
				prID := pr.ID
				projID := pr.ProjectID
				title := fmt.Sprintf("PR #%d: %s", pr.Number, pr.Title)
				baseBranch := pr.BaseBranch
				var created protocol.Thread
				runRPC(st, func(ctx context.Context) error {
					var err error
					created, err = st.Backend.CreateThread(ctx, protocol.ThreadCreateParams{
						ProjectID:     projID,
						Title:         title,
						BaseBranch:    baseBranch,
						InitialPrompt: prompt,
					})
					return err
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Failed to start thread", err.Error())
						return
					}
					if created.ID == "" {
						st.PushToast(state.ToastError, "Failed to start thread", "daemon returned empty thread ID")
						return
					}
					st.UpsertThread(created)
					if idx := slices.IndexFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == prID }); idx >= 0 {
						st.Pulls[idx].LinkedThreadID = created.ID
					}
					ps.ChatPromptDraft = ""
					st.OpenOrFocusThread(created.ID)
				})
			})
		})
}

func renderNewPRModal(c *ui.Context, st *state.AppState, ps *pullsPageState) {
	pal := theme.Current(c)
	open := true
	ui.DialogBase(c.Key("new-pr-modal"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, pal).
			Width(520).
			Padding(theme.Space20).
			Gap(theme.Space12).
			Transition(theme.Enter(c, theme.EnterPop))

		theme.Heading.Apply(ui.Text(c, "New Pull Request")).TextColor(pal.Text)
		theme.Field(c.Key("new-pr-title"), &ps.NewTitle, theme.FieldSpec{}).FillWidth().Placeholder("Pull request title...")
		ui.Row(c).FillWidth().Gap(theme.Space8).Children(func() {
			theme.Field(c.Key("new-pr-head"), &ps.NewHead, theme.FieldSpec{Mono: true}).Grow(1).Placeholder("Head branch (e.g. feat/ui)")
			theme.Field(c.Key("new-pr-base"), &ps.NewBase, theme.FieldSpec{Mono: true}).Grow(1).Placeholder("Base branch (e.g. main)")
		})
		ui.TextArea(c.Key("new-pr-body"), &ps.NewBody).FillWidth().Height(100).Placeholder("Summary & test plan...")
		ui.Checkbox(c.Key("new-pr-draft"), &ps.NewDraft, "Open as Draft PR")

		ui.Row(c).FillWidth().Justify(ui.End).Gap(theme.Space8).Children(func() {
			ghostActionButton(c, "new-pr-cancel", "", "Cancel", func() {
				ps.NewModalOpen = false
			})
			primaryActionButton(c, "new-pr-submit", "arrow.triangle.pull", "Create PR", func() {
				title := strings.TrimSpace(ps.NewTitle)
				if title == "" {
					return
				}
				repoPath := defaultRepoPath(st)
				params := protocol.PRCreateParams{
					RepoPath:   repoPath,
					Title:      title,
					Body:       ps.NewBody,
					HeadBranch: nonEmpty(ps.NewHead, "HEAD"),
					BaseBranch: nonEmpty(ps.NewBase, "main"),
					Draft:      ps.NewDraft,
				}
				var created protocol.PullRequest
				var refreshed protocol.PRListResult
				var refreshedOK bool
				runRPC(st, func(ctx context.Context) error {
					if err := st.Backend.Call(ctx, protocol.MethodPRCreate, params, &created); err != nil {
						return err
					}
					if res, err := st.Backend.ListPulls(ctx, protocol.PRListParams{RepoPath: repoPath, Refresh: true}); err == nil {
						refreshed = res
						refreshedOK = true
					}
					return nil
				}, func(err error) {
					if err != nil {
						st.PushToast(state.ToastError, "Create PR failed", err.Error())
						return
					}
					if refreshedOK && len(refreshed.Pulls) > 0 {
						st.ReplaceRepoPulls(projectIDForRepoPath(st, repoPath), refreshed.Pulls)
					}
					if created.ID != "" {
						if !slices.ContainsFunc(st.Pulls, func(x protocol.PullRequest) bool { return x.ID == created.ID }) {
							st.Pulls = append([]protocol.PullRequest{created}, st.Pulls...)
						}
						ps.SelectedPullID = created.ID
					}
					ps.NewTitle = ""
					ps.NewBody = ""
					ps.NewModalOpen = false
					st.PushToast(state.ToastSuccess, "Pull request created", nonEmpty(created.ID, title))
				})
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

// pullStateTone returns the tone of a pull request's state: success while
// open, the complete hue once merged, danger once closed, neutral as draft.
func pullStateTone(pal theme.Palette, pr protocol.PullRequest) theme.ToneColors {
	switch {
	case pr.State == protocol.PullStateMerged:
		return pal.Tint(pal.Complete)
	case pr.State == protocol.PullStateClosed:
		return pal.Tone(theme.ToneDanger)
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return pal.Tone(theme.ToneNeutral)
	}
	return pal.Tone(theme.ToneSuccess)
}

func pullStateLabel(pr protocol.PullRequest) string {
	switch {
	case pr.State == protocol.PullStateMerged:
		return "Merged"
	case pr.State == protocol.PullStateClosed:
		return "Closed"
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return "Draft"
	}
	return "Open"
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

// checkTone returns the tone and icon of a CI check.
func checkTone(chk protocol.PullCheck) (theme.Tone, string) {
	switch strings.ToLower(chk.Conclusion) {
	case "success":
		return theme.ToneSuccess, "checkmark"
	case "failure":
		return theme.ToneDanger, "xmark"
	}
	return theme.ToneWarning, "clock"
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}
