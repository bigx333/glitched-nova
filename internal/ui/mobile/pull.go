package mobile

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/artifacts"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/prcontrols"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// pullPart is a row of a pull request's screen. Checks, reviews and comments
// are a row each, so that only those in view are built.
type pullPart struct {
	kind        string
	key         string
	i           int
	first, last bool
}

func pullParts(pr *protocol.PullRequest, comments int) []pullPart {
	out := []pullPart{{kind: "head", key: "head"}, {kind: "facts", key: "facts"}, {kind: "body", key: "body"}, {kind: "artifacts", key: "artifacts"}, {kind: "checks", key: "checks"}}
	several := func(kind string, n int) {
		for i := range n {
			out = append(out, pullPart{kind: kind, key: kind + strconv.Itoa(i), i: i, first: i == 0, last: i == n-1})
		}
	}
	several("check", len(pr.Checks))
	out = append(out, pullPart{kind: "actions", key: "actions"})
	if len(pr.Reviews) > 0 {
		out = append(out, pullPart{kind: "reviews", key: "reviews"})
		several("review", len(pr.Reviews))
	}
	out = append(out, pullPart{kind: "comments", key: "comments"})
	several("comment", comments)
	return out
}

// renderPull shows one pull request: what the desktop's Overview tab has.
func renderPull(st *state.AppState, s *Shell, ps *pullsUI, id string) {
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	pull := func() *protocol.PullRequest {
		_ = st.Track(state.DomainData)
		return pulls.Find(st, id)
	}
	ps.KeepFresh(st, func() string { return id })

	parts := ui.NewMemoFunc(func() []pullPart {
		_ = ps.CommentsRev.Get()
		if pr := pull(); pr != nil {
			return pullParts(pr, len(ps.Comments[id]))
		}
		return nil
	}, slices.Equal)
	ui.Show(func() bool { return pull() != nil }, func() {
		// Kept here, so that scrolling away from them doesn't drop them.
		files := ui.NewSignal[*artifacts.List](nil)
		c := ui.Current()
		ui.DynamicOn(func() protocol.ArtifactListParams {
			q, _ := artifacts.OfPull(pull())
			return q
		}, func(q protocol.ArtifactListParams) {
			var list *artifacts.List
			if q.PRNumber > 0 {
				list = artifacts.NewList(st, q)
			}
			c.Post(func() { files.Set(list) })
		})
		ui.Column().Key("mobile-pull").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.List(parts.Get, func(p pullPart) string { return p.key }, func(p pullPart, _ ui.ListRow) {
					ui.Dynamic(func() {
						_ = ps.CommentsRev.Get()
						if pr := pull(); pr != nil {
							renderPullPart(st, s, ps, pr, files.Get, p)
						}
					})
				}).Key("mobile-pull-scroll").TrackScroll(s.screenScroll(st)).
					Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, ScreenMargin, 24, ScreenMargin))
			})
			renderPullCommentBox(st, ps, id)
		})
		renderPullReviewSheet(st, ps, id)
		renderPullChatSheet(st, s, ps, id)
	}, func() {
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				renderPullMissing(st)
			})
		})
	})
}

func renderPullMissing(st *state.AppState) {
	if pulls.ListStateOf(st).Asking {
		phoneLoading("Loading pull requests…")
		return
	}
	EmptyState(theme.EmptyStateSpec{Icon: "arrow.triangle.pull", Title: "This pull request isn't here", Body: "The lists of this hub's projects don't have it."})
}

func renderPullPart(st *state.AppState, s *Shell, ps *pullsUI, pr *protocol.PullRequest, filesOf func() *artifacts.List, p pullPart) {
	section := func(title string, n int) {
		count := ""
		if n > 0 {
			count = strconv.Itoa(n)
		}
		ui.Row().Style(style.Width(style.Fill), style.Padding(GroupGap, 0, 0, 0)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: title, Count: count})
		})
	}
	switch p.kind {
	case "head":
		renderPullHead(pr)
	case "facts":
		ui.Column().Style(style.Width(style.Fill), style.Padding(16, 0, 0, 0), style.Gap(GroupGap)).Children(func() {
			renderPullFacts(st, s, pr)
			renderPullPlaces(s, ps, pr)
			renderPullAutopilot(st, pr)
		})
	case "body":
		// Its text has no card, so the heading starts where the text does.
		ui.Row().Style(style.Width(style.Fill), style.Padding(GroupGap, 0, 0, 0)).Children(func() {
			SectionLabel(theme.SectionLabelSpec{Title: "Description"}).Style(style.Padding(0, 0, LabelGap, 0))
		})
		if text := strings.TrimSpace(pr.Body); text != "" {
			s.markdownView(func(o *markdown.Options) {
				markdown.View(text, o).Key("mobile-pull-body").Style(style.Width(style.Fill))
			})
		} else {
			Label(Body, "No description.", theme.Current().TextMuted)
		}
	case "artifacts":
		files := filesOf()
		if files == nil {
			return
		}
		ui.Dynamic(func() {
			if why := files.Message.Get(); why != "" {
				section("Artifacts", 0)
				Notice(theme.ToneWarning, why)
			} else if n := len(files.Items.Get()); n > 0 {
				section("Artifacts", n)
			}
		})
		ui.Show(func() bool { return files.Message.Get() == "" && len(files.Items.Get()) > 0 }, func() { artifactRows(st, files, false) })
	case "checks":
		section("CI checks", len(pr.Checks))
		if len(pr.Checks) == 0 {
			Label(Meta, "No CI checks reported.", style.Color{}).Style(style.Padding(0, 4))
		}
	case "check":
		if p.i < len(pr.Checks) {
			renderPullCheck(pr.Checks[p.i], p)
		}
	case "actions":
		section("Review and merge", 0)
		renderPullActions(st, ps, pr)
	case "reviews":
		section("Reviews", len(pr.Reviews))
	case "review":
		if p.i < len(pr.Reviews) {
			rev := pr.Reviews[p.i]
			pullCardRow(p, func() {
				pullTextRow(nonEmpty(rev.Author, "reviewer"), func() {
					Label(Meta, pullWord(rev.State), style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
				})
				if strings.TrimSpace(rev.Body) != "" {
					ui.Box().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 12, ScreenMargin)).Children(func() {
						s.markdownView(func(o *markdown.Options) {
							markdown.View(rev.Body, o).Key("pull-review-md-" + rev.ID).Style(style.Width(style.Fill))
						})
					})
				}
			})
		}
	case "comments":
		section("Comments", len(ps.Comments[pr.ID]))
		if why := ps.DetailProblem[pr.ID]; why != "" {
			Notice(theme.ToneDanger, "Couldn't load everything about this pull request: "+why)
		} else if len(ps.Comments[pr.ID]) == 0 {
			text := "No comments yet."
			if !ps.DetailFetched[pr.ID] {
				text = "Loading comments…"
			}
			Label(Meta, text, style.Color{}).Style(style.Padding(0, 4))
		}
	case "comment":
		if all := ps.Comments[pr.ID]; p.i < len(all) {
			renderPullComment(s, all[p.i])
		}
	}
}

func renderPullHead(pr *protocol.PullRequest) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(16, 0, 0, 0), style.Gap(10)).Children(func() {
		Label(SheetTitle, pr.Title, style.Color{}).Role(ui.RoleHeading).Level(2)
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8), style.Align(style.Center)).Children(func() {
			Chip(theme.ChipSpec{Kind: theme.ChipTonal, Hue: pulls.StateTone(theme.Current(), *pr).Solid, Icon: "arrow.triangle.pull", Label: pulls.StateLabel(*pr)})
			theme.Tabular(Label(MetaStrong, fmt.Sprintf("+%d", pr.Additions), theme.Current().DiffAdd))
			theme.Tabular(Label(MetaStrong, fmt.Sprintf("−%d", pr.Deletions), theme.Current().DiffDel))
			theme.Tabular(Label(Meta, fmt.Sprintf("in %d files", pr.ChangedFiles), style.Color{}))
		})
	})
}

// pullWord makes one of GitHub's words, as CHANGES_REQUESTED, readable.
func pullWord(w string) string {
	w = strings.ToLower(strings.ReplaceAll(w, "_", " "))
	if w == "" {
		return ""
	}
	return strings.ToUpper(w[:1]) + w[1:]
}

func renderPullFacts(st *state.AppState, s *Shell, pr *protocol.PullRequest) {
	Group(func() {
		// What can be long goes under its name.
		fact := func(title, value string, long bool) {
			if value == "" {
				return
			}
			spec := GroupRowSpec{Title: title, Value: value, Static: true}
			if long {
				spec.Value, spec.Subtitle = "", value
			}
			GroupRow("pull-"+title, spec)
		}
		fact("Repository", pr.RepoFullName, true)
		fact("Branch", pr.HeadBranch+" → "+pr.BaseBranch, true)
		if pr.Author != "" {
			fact("Author", "@"+pr.Author, len(pr.Author) > 16)
		}
		if len(pr.Reviewers) > 0 {
			fact("Reviewers", "@"+strings.Join(pr.Reviewers, ", @"), true)
		}
		fact("Review", pullWord(pr.ReviewDecision), false)
		fact("Mergeable", pulls.Mergeable(pr), false)
		fact("Labels", strings.Join(pr.Labels, ", "), true)
		if id := pr.LinkedThreadID; id != "" {
			title := "Open its thread"
			_ = st.Track(state.DomainThreads)
			if th, ok := chatThread(st, id); ok {
				title = threadDisplayTitle(*th)
			}
			GroupRow("pull-thread", GroupRowSpec{Title: "Linked thread", Subtitle: title, Chevron: true}).OnClick(func() {
				mygo.Haptics.Selection()
				s.openThread(st, id)
			})
		}
		if link := pr.URL; state.IsWebLink(link) && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(link)), "mailto:") {
			c := ui.Current()
			GroupRow("pull-github", GroupRowSpec{Title: "Open on GitHub", Chevron: true}).OnClick(func() { c.OpenURL(link) })
		}
	})
}

func renderPullAutopilot(st *state.AppState, pr *protocol.PullRequest) {
	id, pull := pr.LinkedThreadID, *pr
	if !pulls.IsOpen(pr) || !prcontrols.Has(id, pull) {
		return
	}
	a, disabled := prcontrols.Of(st, id, pull)
	toggle := func(label, hint string, on, review bool) {
		GroupRow("pull-"+label, GroupRowSpec{Title: label, Subtitle: hint, Static: true, Trailing: func() {
			sig := ui.NewSignal(on)
			umobile.Switch(sig, label).Disabled(disabled)
			ui.Watch(sig.Get, func(now, _ bool) {
				if now != on {
					prcontrols.Set(st, id, pull, review, now)
				}
			})
		}})
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
		Group(func() {
			toggle(prcontrols.AutopilotLabel, prcontrols.AutopilotHint, a.Enabled, false)
			toggle(prcontrols.ReviewLabel, prcontrols.ReviewHint, a.AutoReviewEnabled, true)
			if a.Enabled || a.NeedsUser {
				label, tone := prcontrols.Status(a)
				GroupRow("pull-autopilot-status", GroupRowSpec{Title: "Status", Static: true, Trailing: func() {
					Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Label: label})
					Button("pull-recheck", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: "arrow.clockwise", AccessLabel: "Recheck pull request", Disabled: disabled || !a.Enabled}).
						OnClick(func() { st.RecheckPRAutopilot(id) })
				}})
			}
		})
		if (a.Enabled || a.NeedsUser) && a.LastError != "" {
			Notice(theme.ToneDanger, a.LastError)
		}
	})
}

// pullCardRow builds a row of the checks' or reviews' card.
func pullCardRow(p pullPart, content func()) {
	cardRow(ui.Column(), p.first, p.last).Children(func() {
		if !p.first {
			theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
		}
		content()
	})
}

// pullTextRow lays out a title that may take two lines and what stands at its
// end.
func pullTextRow(title string, trailing func()) {
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(RowHeight), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).Children(func() {
		Label(Body, title, theme.Current().Text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(2))
		trailing()
	})
}

func renderPullCheck(chk protocol.PullCheck, p pullPart) {
	pullCardRow(p, func() {
		tone, icon := pulls.CheckTone(chk)
		word := pullWord(cmp.Or(chk.Conclusion, chk.Status))
		pullTextRow(chk.Name, func() {
			if tone == theme.ToneDanger {
				Chip(theme.ChipSpec{Kind: theme.ChipTonal, Tone: tone, Icon: icon, Label: word})
				return
			}
			Label(Meta, word, style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
			theme.Icon(icon, 14, theme.Current().Tone(tone).Solid).Style(style.NoShrink(true))
		})
	})
}

func renderPullComment(s *Shell, cm protocol.PullComment) {
	c := ui.Current()
	ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, 8, 0)).Children(func() {
		CardFill(ui.Column(), theme.Palette{}).
			Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6), style.Radius(RadiusGroup)).
			Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					Label(MetaStrong, nonEmpty(cm.Author, "reviewer"), style.Color{}).Style(style.SingleLine(true), style.Shrink(1))
					Label(Meta, shortAgo(c.Now(), cm.CreatedAt), style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
				})
				if where := strings.TrimPrefix(pulls.CommentPlace(cm), " on "); where != "" {
					Label(Mono, where, style.Color{}).Style(style.MaxLines(2))
				}
				s.markdownView(func(o *markdown.Options) {
					markdown.View(cm.Body, o).Key("pull-comment-md-" + cm.ID).Style(style.Width(style.Fill))
				})
			})
	})
}

// askFirst asks before what a tap by mistake can't take back. The desktop,
// where a scroll presses nothing, doesn't.
// The yes counts for the hub it was asked on: another one can have the same
// pull request or thread.
func askFirst(st *state.AppState, title, body, yes string, danger bool, do func()) {
	epoch := st.HubEpoch()
	st.Modal = &state.ModalState{Kind: "confirm", Title: title, Body: body, ConfirmLabel: yes, Danger: danger, OnConfirm: func() {
		if st.HubEpoch() != epoch {
			st.PushToast(state.ToastWarning, "Nothing was done", "You switched to another hub since you were asked.")
			return
		}
		do()
	}}
	st.Touch(state.DomainModal)
}

func renderPullActions(st *state.AppState, ps *pullsUI, pr *protocol.PullRequest) {
	id, name := pr.ID, fmt.Sprintf("#%d %s", pr.Number, pr.Title)
	if pulls.RepoPath(st, pr) == "" && (pr.RepoFullName != "" || pr.ProjectID != "") {
		Notice(theme.ToneWarning, pulls.RepoMissing)
		return
	}
	busy, reviewing := ps.Busy(id)(), ps.Reviewing(id)()
	button := func(key, label, icon string, v ButtonVariant, off bool, do func()) {
		Button("mobile-pull-"+key, ButtonSpec{Variant: v, Icon: icon, Label: label, Disabled: off}).Style(style.Width(style.Fill)).OnClick(func() {
			mygo.Haptics.Light()
			do()
		})
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		switch {
		case pulls.IsOpen(pr):
			button("review", "Write a review", "square.and.pencil", ButtonSecondary, reviewing, func() { ps.review.Set(true) })
			button("merge", "Squash & Merge", "checkmark", ButtonPrimary, busy, func() {
				body := name + "\n\nIts commits become one on " + pr.BaseBranch + "."
				if failed := pulls.SummarizeChecks(pr.Checks).Failed; failed > 0 {
					body += fmt.Sprintf(" %d of its checks failed.", failed)
				}
				askFirst(st, "Squash and merge?", body, "Merge", false, func() { ps.Merge(st, id) })
			})
			if pr.Draft {
				button("ready", "Mark Ready for Review", "checkmark", ButtonSecondary, busy, func() { ps.Do(st, id, pulls.Ready) })
			} else {
				button("draft", "Convert to Draft", "doc.text", ButtonSecondary, busy, func() { ps.Do(st, id, pulls.Draft) })
			}
			button("close", "Close PR", "xmark", ButtonDanger, busy, func() {
				askFirst(st, "Close this pull request?", name+"\n\nIt isn't merged. You can reopen it later.", "Close PR", true, func() { ps.Do(st, id, pulls.Close) })
			})
		case pr.State == protocol.PullStateClosed:
			button("reopen", "Reopen PR", "arrow.clockwise", ButtonPrimary, busy, func() { ps.Do(st, id, pulls.Reopen) })
		default:
			Notice(theme.ToneSuccess, "This pull request is merged.")
		}
	})
}

func renderPullCommentBox(st *state.AppState, ps *pullsUI, id string) {
	draft := ps.Drafts(id).Comment
	commentBar("mobile-pull-comment", draft, ps.Commenting(id), func() { ps.PostComment(st, id) })
}

func renderPullReviewSheet(st *state.AppState, ps *pullsUI, id string) {
	ui.OnCleanup(func() { ps.review.Set(false) })
	Sheet(ps.review, SheetSpec{Detents: []float32{0.7}, Label: "Review"}, func() {
		d := ps.Drafts(id)
		// The button is up here, so that the keyboard doesn't cover it.
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, "Review", style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
			ui.Dynamic(func() {
				off := d.Event.Get() == 0 && strings.TrimSpace(d.Review.Get()) == "" || ps.Reviewing(id)()
				Button("mobile-review-submit", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Submit", AccessLabel: "Submit review", Disabled: off}).OnClick(func() {
					if !off {
						mygo.Haptics.Light()
						// What the hub refuses stays written, and a message says why.
						ps.review.Set(false)
						ps.SubmitReview(st, id, "")
					}
				})
			})
		})
		ui.ScrollView().Key("mobile-review-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Gap(16)).Children(func() {
				ui.DynamicOn(d.Event.Get, func(ev int) {
					SegmentedFit("mobile-review-event", ev, []Segment{{Label: "Comment"}, {Label: "Approve"}, {Label: "Request changes"}}, d.Event.Set)
				})
				textBox("mobile-review-text", d.Review, "What do you think of it?", "Review", 4, 10)
			})
		})
	})
}
