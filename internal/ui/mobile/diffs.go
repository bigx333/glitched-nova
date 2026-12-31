package mobile

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// diffsPage shows what a thread changed, as the desktop's Diffs pane. Its item
// is the thread's id, or that and "?" and the path of a changed file. That is
// for Changes.File, or after diffsByAgent for Changes.AgentFile.
const (
	diffsPage    = "diffs"
	diffsByAgent = "/agent/" // The hub's paths don't begin with a slash.
)

func init() {
	registerPage(phonePage{
		Key: diffsPage, Title: "Diffs", InThread: true, Render: renderDiffsPage,
		ItemTitle: func(_ *state.AppState, id string) string {
			if _, file, ok := strings.Cut(id, "?"); ok {
				return path.Base(file)
			}
			return "Diffs"
		},
	})
}

const (
	diffsScope  = "scope"
	diffsCommit = "commit"
	diffsPR     = "pr"
	diffsNote   = "comment"
	diffsRead   = "read"
)

// diffsUI is what the page keeps of each thread.
type diffsUI struct {
	threads map[string]*panes.Changes
	reviews map[string]*panes.DiffReview
	sheets  map[string]*ui.Signal[bool]
}

func newDiffsUI() *diffsUI {
	return &diffsUI{threads: make(map[string]*panes.Changes), reviews: make(map[string]*panes.DiffReview), sheets: map[string]*ui.Signal[bool]{
		diffsScope: ui.NewSignal(false), diffsCommit: ui.NewSignal(false), diffsPR: ui.NewSignal(false), diffsNote: ui.NewSignal(false), diffsRead: ui.NewSignal(false),
	}}
}

func (d *diffsUI) of(threadID string) *panes.Changes {
	ch := d.threads[threadID]
	if ch == nil {
		ch = panes.NewChanges()
		d.threads[threadID] = ch
	}
	return ch
}

func (d *diffsUI) review(threadID string) *panes.DiffReview {
	r := d.reviews[threadID]
	if r == nil {
		r = panes.NewDiffReview()
		d.reviews[threadID] = r
	}
	return r
}

func (d *diffsUI) sheetOpen() bool {
	for _, open := range d.sheets {
		if open.Peek() {
			return true
		}
	}
	return false
}

func (d *diffsUI) onlyDrafts() any {
	next := newDiffsUI()
	for id, ch := range d.threads {
		next.threads[id] = ch.OnlyDrafts()
	}
	next.reviews = d.reviews // all of it is the user's own
	return next
}

// diffsWait reports whether the changes of a thread can't be read now.
func diffsWait(st *state.AppState, threadID string) bool {
	_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
	return issuesOffline(st) || st.ThreadBoatStatus(threadID).DeferReads
}

// openDiffs opens the changes of a thread, at the file that its agent calls name
// if that isn't "", as they are now:
// its agent may have changed more since the page was open.
func (s *Shell) openDiffs(st *state.AppState, threadID, name string) {
	if ui.Untrack(func() bool { return !diffsWait(st, threadID) }) {
		perHub(s, newDiffsUI).of(threadID).Outdate()
	}
	if name != "" {
		threadID += "?" + diffsByAgent + name
	}
	s.openPage(diffsPage, threadID)
}

func renderDiffsPage(st *state.AppState, s *Shell, id string) {
	d := perHub(s, newDiffsUI)
	threadID, file, one := strings.Cut(id, "?")
	file, byAgent := strings.CutPrefix(file, diffsByAgent)
	ch := d.of(threadID)
	asleep := func() bool { return diffsWait(st, threadID) }
	load := func() {
		if !ui.Untrack(asleep) {
			ch.Load(st, phoneRunCall(st), threadID)
		}
	}
	// An agent changes files while the list is away.
	if !one || !ch.Loaded.Peek() {
		load()
	}
	ch.FollowUncommitted(st, phoneRunCall(st), threadID)
	ui.Watch(asleep, func(now, was bool) {
		if was && !now {
			load() // It may have changed meanwhile, or not have loaded.
		}
	})
	if one {
		renderDiffsFile(st, s, d, ch, threadID, file, byAgent, asleep, load)
		return
	}
	review := d.review(threadID)
	files := ui.NewMemoFunc(func() []diffsRow { _, _ = ch.Rev.Get(), review.CommentsRev(); return diffsRows(ch.Files, review) }, slices.Equal)
	pulling := ui.NewSignal(false)
	ui.Watch(ch.Loading.Get, func(now, _ bool) {
		if !now {
			pulling.Set(false)
		}
	})
	refresh := func() { load(); pulling.Set(ch.Loading.Peek()) }

	ui.Column().Key("mobile-diffs").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		renderDiffsHead(st, ch, d, threadID, asleep)
		ui.Show(func() bool { return len(files.Get()) > 0 }, func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.List(files.Get, func(r diffsRow) string { return r.path }, func(r diffsRow, _ ui.ListRow) {
					ui.Dynamic(func() { // of the colors
						changedFileRow(r.path, r.add, r.del, r.note, r.first, r.last, nil, func() { s.openPage(diffsPage, threadID+"?"+r.path) })
					})
				}).Key("mobile-diffs-files").TrackScroll(s.screenScroll(st)).PullToRefresh(pulling, refresh).
					Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(4, ScreenMargin, 24, ScreenMargin))
			})
		}, func() {
			ui.ScrollView().Key("mobile-diffs-empty").PullToRefresh(pulling, refresh).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() { renderDiffsEmpty(st, ch, threadID, asleep(), refresh) })
			})
		})
		renderDiffsBar(st, d, ch, threadID, asleep)
	})
	ui.OnCleanup(ch.ShowsErrors())
	ui.OnCleanup(func() {
		for _, open := range d.sheets {
			open.Set(false)
		}
	})
	renderDiffsScopeSheet(s, d.sheets[diffsScope], ch, load)
	renderDiffsCommitSheet(st, s, d.sheets[diffsCommit], ch, threadID, asleep)
	renderDiffsPRSheet(st, s, d.sheets[diffsPR], ch, threadID, asleep)
	renderDiffsCommentSheet(st, s, d.sheets[diffsNote], review, threadID, func() {})
}

type diffsRow struct {
	path        string
	add, del    int
	note        string
	first, last bool
}

func diffsRows(files []protocol.DiffFile, review *panes.DiffReview) []diffsRow {
	out := make([]diffsRow, len(files))
	for i, f := range files {
		note := ""
		if n := review.QueuedIn(f.Path); n == 1 {
			note = "1 queued comment"
		} else if n > 1 {
			note = fmt.Sprintf("%d queued comments", n)
		}
		out[i] = diffsRow{f.Path, f.Additions, f.Deletions, note, i == 0, i == len(files)-1}
	}
	return out
}

// renderDiffsHead says which changes these are and how many, and what went
// wrong.
func renderDiffsHead(st *state.AppState, ch *panes.Changes, d *diffsUI, threadID string, asleep func() bool) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.Gap(8), style.NoShrink(true)).Children(func() {
		ui.Dynamic(func() {
			_, loading := ch.Rev.Get(), ch.Loading.Get()
			add, del := 0, 0
			for _, f := range ch.Files {
				add, del = add+f.Additions, del+f.Deletions
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				Button("mobile-diffs-scope", ButtonSpec{Variant: ButtonSecondary, Compact: true, Icon: "chevron.down", Label: ch.ScopeLabel(), AccessLabel: "Changes shown: " + ch.ScopeLabel()}).OnClick(func() {
					mygo.Haptics.Selection()
					d.sheets[diffsScope].Set(true)
				})
				switch {
				case len(ch.Files) == 0:
				case loading:
					theme.Spinner(IconRow, theme.Current().TextMuted)
				case add != 0 || del != 0:
					changeStat(add, del)
				}
			})
		})
		ui.DynamicOn(ch.Unsent.Get, func(unsent string) {
			if unsent != "" {
				Label(Meta, unsent, style.Color{}).Key("mobile-diffs-unsent").Style(style.Width(style.Fill))
			}
		})
		ui.DynamicOn(ch.ActionErr.Get, func(why string) {
			if why == "" {
				return
			}
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() { Notice(theme.ToneDanger, why) })
				Button("mobile-diffs-dismiss", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Dismiss", AccessLabel: "Dismiss error"}).Style(style.NoShrink(true)).OnClick(func() { ch.ActionErr.Set("") })
			})
		})
		renderDiffsOld(st, ch, threadID, asleep)
	})
}

// renderDiffsOld says why the changes shown may not be those of now.
func renderDiffsOld(st *state.AppState, ch *panes.Changes, threadID string, asleep func() bool) {
	ui.DynamicOn(func() string {
		_ = ch.Rev.Get()
		switch why := ch.Err.Get(); {
		case len(ch.Files) == 0: // The empty state says it.
		case issuesOffline(st):
			return "Not connected to the hub. These are the changes as last seen."
		case asleep():
			return "The thread's machine: " + st.ThreadBoatStatus(threadID).Label + ". These are the changes as last seen."
		case why != "":
			return "The changes were not refreshed. " + why
		}
		return ""
	}, func(why string) {
		if why != "" {
			Notice(theme.ToneWarning, why)
		}
	})
}

func renderDiffsEmpty(st *state.AppState, ch *panes.Changes, threadID string, asleep bool, refresh func()) {
	_ = ch.Rev.Get()
	again := func() {
		Button("mobile-diffs-refresh", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Refresh"}).OnClick(refresh)
	}
	why := ch.Err.Get()
	switch {
	case issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The changes appear once the app reaches the hub again."})
	case asleep:
		boat := st.ThreadBoatStatus(threadID)
		EmptyState(theme.EmptyStateSpec{Icon: boat.Icon(), Title: "The thread's machine: " + boat.Label, Body: "The changes appear once it runs."})
	case ch.Loading.Get() || !ch.Loaded.Get() && why == "":
		phoneLoading("Loading the changes…")
	case why != "":
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Couldn't load the changes", Body: why, Action: again})
	default:
		EmptyState(theme.EmptyStateSpec{Icon: "doc.on.doc", Title: "No changes", Body: "Nothing changed in what is shown here.", Action: again})
	}
}

// renderDiffsBar has what can be done with the changes.
func renderDiffsBar(st *state.AppState, d *diffsUI, ch *panes.Changes, threadID string, asleep func() bool) {
	ui.Column().Style(style.Width(style.Fill), style.NoShrink(true), style.Background(func() style.Color { return theme.Current().Panel })).Children(func() {
		theme.Divider()
		renderQueuedReview(st, d, threadID)
		ui.Dynamic(func() {
			busy, label := ch.Busy.Get(), ch.BusyLabel.Get()
			off := busy || asleep()
			ui.Row().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.Gap(8)).Children(func() {
				button := func(key, title string, v ButtonVariant, loading bool, do func()) {
					Button("mobile-diffs-"+key, ButtonSpec{Variant: v, Compact: true, Label: title, Loading: loading, Disabled: off}).Style(style.Grow(1)).OnClick(func() {
						mygo.Haptics.Light()
						do()
					})
				}
				button("commit", "Commit", ButtonPrimary, label == panes.GitCommitting || label == panes.GitCommitPushing, func() {
					ch.LoadCommitFiles(st, phoneRunCall(st), threadID)
					d.sheets[diffsCommit].Set(true)
				})
				button("push", "Push", ButtonSecondary, label == panes.GitPushing, func() { ch.Push(st, phoneRunCall(st), threadID) })
				button("pr", "Open PR", ButtonSecondary, label == panes.GitCreatingPR, func() {
					ch.SuggestPR(st, phoneRunCall(st), threadID)
					d.sheets[diffsPR].Set(true)
				})
			})
		})
	})
}

// diffsChoice is something the page can show.
type diffsChoice struct {
	title, value    string
	scope           protocol.DiffScope
	turn            int
	on, first, last bool
}

func diffsChoices(ch *panes.Changes) []diffsChoice {
	out := []diffsChoice{
		{title: "Uncommitted changes", scope: protocol.DiffScopeUncommitted, turn: -1, first: true},
		{title: "PR Preview", scope: protocol.DiffScopePRPreview, turn: -1},
	}
	for i, t := range slices.Backward(ch.Turns) {
		out = append(out, diffsChoice{
			title: panes.TurnName(i), value: fmt.Sprintf("+%d −%d", t.Stats.Additions, t.Stats.Deletions),
			scope: protocol.DiffScopeTurn, turn: i,
		})
	}
	for i := range out {
		out[i].on = out[i].scope == ch.Scope && out[i].turn == ch.TurnIdx
	}
	out[len(out)-1].last = true
	return out
}

func renderDiffsScopeSheet(s *Shell, open *ui.Signal[bool], ch *panes.Changes, load func()) {
	Sheet(s, open, SheetSpec{Detents: []float32{0.6}, Label: "Changes shown"}, func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, 8, ScreenMargin)).Children(func() {
			Label(SheetTitle, "Changes shown", style.Color{}).Role(ui.RoleHeading).Level(1)
		})
		choices := ui.NewMemoFunc(func() []diffsChoice { _ = ch.Rev.Get(); return diffsChoices(ch) }, slices.Equal)
		ui.List(choices.Get, func(c diffsChoice) string { return fmt.Sprint(c.scope, c.turn) }, func(c diffsChoice, _ ui.ListRow) {
			ui.Dynamic(func() { // of the colors
				cardRow(ui.Column(), c.first, c.last).Children(func() {
					if !c.first {
						theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
					}
					GroupRow(fmt.Sprint("diffs-scope-", c.scope, c.turn), GroupRowSpec{Title: c.title, Value: c.value, Checked: c.on}).OnClick(func() {
						mygo.Haptics.Selection()
						open.Set(false)
						ch.Show(c.scope, c.turn)
						load()
					})
				})
			})
		}).Key("mobile-diffs-scope-list").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin))
	})
}

// diffsSheetHead is a sheet's title and buttons. They are up here, so that the
// keyboard doesn't cover them.
func diffsSheetHead(title string, buttons func()) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		Label(SheetTitle, title, style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
		ui.Dynamic(buttons)
	})
}

func renderDiffsCommitSheet(st *state.AppState, s *Shell, open *ui.Signal[bool], ch *panes.Changes, threadID string, asleep func() bool) {
	Sheet(s, open, SheetSpec{Detents: []float32{0.7}, Label: "Commit"}, func() {
		diffsSheetHead("Commit", func() {
			off := asleep() || ch.Busy.Get() || strings.TrimSpace(ch.CommitMsg.Get()) == "" || ch.NothingToCommit()
			button := func(key, title, access string, v ButtonVariant, push bool) {
				Button("mobile-diffs-commit-"+key, ButtonSpec{Variant: v, Compact: true, Label: title, AccessLabel: access, Disabled: off}).OnClick(func() {
					mygo.Haptics.Light()
					// What git refuses stays written, and the page says why.
					open.Set(false)
					ch.Commit(st, phoneRunCall(st), threadID, push, func() {})
				})
			}
			button("push", "Commit & Push", "", ButtonSecondary, true)
			button("only", "Commit", "Submit commit", ButtonPrimary, false)
		})
		ui.ScrollView().Key("mobile-diffs-commit-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Gap(12)).Children(func() {
				textBox("mobile-diffs-commit-msg", ch.CommitMsg, "Commit message", "Commit message", 3, 8)
				renderCommitFiles(ch)
			})
		})
	})
}

// renderCommitFiles lists the files to choose from for a commit.
func renderCommitFiles(ch *panes.Changes) {
	ui.Show(func() bool { return len(ch.CommitFiles()) == 0 }, func() {
		Label(Meta, "All changes in the thread's folder are committed.", style.Color{})
	})
	ui.Show(func() bool { return len(ch.CommitFiles()) > 0 }, func() {
		row := func(key, title, subtitle, name string, on func() bool) {
			sig := ui.NewSignal(ui.Untrack(on))
			ui.Watch(on, func(now, _ bool) { sig.Set(now) })
			ui.Watch(sig.Get, func(now, _ bool) { // A tap only sets the switch.
				if now != ui.Untrack(on) {
					ch.SetCommits(name, now)
				}
			})
			GroupRow(key, GroupRowSpec{Title: title, Subtitle: subtitle, Wrap: true, Static: true, Trailing: func() {
				umobile.Switch(sig, "Commit "+title).Disabled(ch.Busy)
			}})
		}
		Group(func() {
			row("mobile-diffs-commit-all", "All files", "", "", func() bool {
				return !slices.ContainsFunc(ch.CommitFiles(), func(f protocol.DiffFile) bool { return !ch.Commits(f.Path) })
			})
			ui.For(ch.CommitFiles, func(f protocol.DiffFile) string { return f.Path + "\x00" + f.OldPath + "\x00" + f.Status }, func(f protocol.DiffFile) {
				row("mobile-diffs-commit-file-"+f.Path, f.Path, panes.CommitFileNote(f), f.Path, func() bool { return ch.Commits(f.Path) })
			})
		})
		LabelBind(Meta, func() string { return ch.CommitCount() + " in this commit." }, style.Palette.TextMuted)
	})
}

func renderDiffsPRSheet(st *state.AppState, s *Shell, open *ui.Signal[bool], ch *panes.Changes, threadID string, asleep func() bool) {
	Sheet(s, open, SheetSpec{Detents: []float32{0.8}, Label: "Open PR"}, func() {
		diffsSheetHead("Open PR", func() {
			Button("mobile-diffs-pr-create", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Create PR", Disabled: asleep() || ch.Busy.Get() || strings.TrimSpace(ch.PRTitle.Get()) == ""}).OnClick(func() {
				mygo.Haptics.Light()
				open.Set(false)
				ch.CreatePR(st, phoneRunCall(st), threadID, func() {})
			})
		})
		ui.ScrollView().Key("mobile-diffs-pr-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Gap(16), style.Padding(0, ScreenMargin, 16, ScreenMargin)).Children(func() {
				Field("mobile-diffs-pr-title", ch.PRTitle, FieldSpec{Label: "Title"}).Placeholder("What does it change?")
				textBox("mobile-diffs-pr-body", ch.PRBody, "Description (optional)", "PR description", 3, 8)
				ui.DynamicOn(ch.PRNote.Get, func(note string) {
					if note != "" {
						Label(Meta, note, style.Color{}).Style(style.Width(style.Fill))
					}
				})
				Group(func() {
					GroupRow("mobile-diffs-pr-draft", GroupRowSpec{Title: "Draft", Static: true, Trailing: func() { umobile.Switch(ch.PRDraft, "Draft") }})
				})
			})
		})
	})
}
