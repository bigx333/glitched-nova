package mobile

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// diffsCommentHeight is the room of a comment among the lines: two lines of
// text and the one under them.
const diffsCommentHeight = 88

// diffsLines are the lines chosen in a file's diff, by their numbers.
type diffsLines struct {
	r  editor.DiffLineRange
	ok bool
}

// renderDiffsFile shows one changed file. A tap or a drag on the numbers of its
// lines chooses what the buttons below are about.
func renderDiffsFile(st *state.AppState, s *Shell, d *diffsUI, ch *panes.Changes, threadID, name string, asleep func() bool, load func()) {
	review := d.review(threadID)
	chosen, reading := ui.NewSignal(diffsLines{}), ui.NewSignal(panes.DiffComment{})
	var view *editor.DiffState
	file := func() (protocol.DiffFile, bool) {
		_ = ch.Rev.Get()
		name := ch.Path(name)
		if i := slices.IndexFunc(ch.Files, func(f protocol.DiffFile) bool { return f.Path == name }); i >= 0 {
			return ch.Files[i], true
		}
		return protocol.DiffFile{Path: name}, false
	}
	// shown reports whether to show the file, and not why it can't be.
	shown := func() bool {
		_, ok := file()
		if failed := asleep() || ch.Err.Get() != ""; failed {
			return ok
		}
		return ch.Loaded.Get()
	}
	ui.Column().Key("mobile-diffs-file").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Dynamic(func() {
			f, ok := file()
			changedFileHead(f, ok, nil)
		})
		ui.Show(shown, func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin), style.NoShrink(true)).Children(func() { renderDiffsOld(st, ch, threadID, asleep) })
		})
		theme.Divider()
		ui.Show(shown, func() {
			changedFileDiff(st, file, func() (string, string) {
				if strings.HasPrefix(ch.Path(name), "../") {
					return "No changes to show", "This file isn’t among this thread’s changes."
				}
				return changedNoMore, "It was committed or undone since."
			}, func(f protocol.DiffFile) *editor.DiffState {
				v := review.OneColumn(f, diffsCommentHeight)
				v.LineSelection = true
				v.OnLineSelection = func(editor.DiffLineRange) {
					r, ok := v.SelectedLines()
					chosen.Set(diffsLines{r, ok})
				}
				v.RenderAnnotation = func(a editor.DiffAnnotation) {
					renderDiffsComment(review, a, func(cm panes.DiffComment) {
						reading.Set(cm)
						d.sheets[diffsRead].Set(true)
					})
				}
				view = v
				ui.Current().Post(func() { chosen.Set(diffsLines{}) }) // They were of the view before.
				return v
			})
		}, func() {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.Dynamic(func() { renderDiffsEmpty(st, ch, threadID, asleep(), load) })
			})
		})
		renderDiffsFileBar(st, s, d, ch, threadID, file, chosen, func() *editor.DiffState { return view })
	})
	ui.OnCleanup(func() { d.sheets[diffsNote].Set(false); d.sheets[diffsRead].Set(false) })
	renderDiffsCommentSheet(st, d.sheets[diffsNote], review, threadID, func() {
		if view != nil {
			view.SetSelectedLines(editor.DiffLineRange{}, false)
		}
		chosen.Set(diffsLines{})
	})
	Sheet(d.sheets[diffsRead], SheetSpec{Detents: []float32{0.6}, Label: "Review comment"}, func() {
		diffsSheetHead("Review comment", func() {})
		ui.ScrollView().Key("mobile-diffs-read").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				cm := reading.Get()
				sheetInset().Style(style.Gap(12)).Children(func() {
					Label(Mono, cm.Place, style.Color{})
					Label(Body, cm.Body, theme.Current().Text)
				})
			})
		})
	})
}

// changeAt is the one change of v that has the lines l, or -1.
func changeAt(v *editor.DiffState, l diffsLines) int {
	found := -1
	if v == nil || !l.ok {
		return found
	}
	for i, h := range v.Hunks() {
		start, end := h.NewStart, h.NewEnd
		if l.r.Side == editor.DiffOld {
			start, end = h.OldStart, h.OldEnd
		}
		// A change that only takes lines out has none on the new side: those
		// around it aren't it.
		if start < end && l.r.Start < end && l.r.End >= start {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}

// renderDiffsFileBar has what can be done with the lines that are chosen.
func renderDiffsFileBar(st *state.AppState, s *Shell, d *diffsUI, ch *panes.Changes, threadID string, file func() (protocol.DiffFile, bool), chosen *ui.Signal[diffsLines], view func() *editor.DiffState) {
	review := d.review(threadID)
	ui.Column().Style(style.Width(style.Fill), style.NoShrink(true), style.Background(func() style.Color { return theme.Current().Panel })).Children(func() {
		theme.Divider()
		renderQueuedReview(st, d, threadID)
		ui.Dynamic(func() {
			f, ok := file()
			if !ok || f.Binary {
				return
			}
			l := chosen.Get()
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.Gap(8)).Children(func() {
				what := "Tap the number of a line to choose it, or drag over more."
				if l.ok {
					what = "Chosen: " + strings.TrimPrefix(f.Path[strings.LastIndex(f.Path, "/")+1:], "/") + ":" + review.Lines(f.Path, l.r)
				}
				Label(Meta, what, style.Color{}).Style(style.MaxLines(2))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					// wide shares the row so that each label fits at 320 points.
					button := func(key, title, access string, wide float32, off bool, do func()) {
						Button("mobile-diffs-line-"+key, ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: title, AccessLabel: access, Disabled: off}).Style(style.Grow(wide), style.Basis(0)).OnClick(func() {
							mygo.Haptics.Light()
							do()
						})
					}
					button("comment", "Comment", "", 1.08, false, func() {
						switch {
						case ui.Untrack(review.Unfinished): // It goes on where it was begun.
						case l.ok:
							review.Start(f.Path, l.r)
						default:
							review.StartAtTop(f.Path)
						}
						d.sheets[diffsNote].Set(true)
					})
					button("quote", "Add to chat", "", 1.2, !l.ok || review.Quote(f.Path, l.r) == "", func() {
						s.addToChat(st, threadID, review.Quote(f.Path, l.r))
					})
					if ch.CanRevert(f) {
						n := changeAt(view(), l)
						button("revert", "Revert", "Revert this change", 0.82, n < 0 || issuesOffline(st), func() {
							h := view().Hunks()[n]
							ch.AskToRevert(st, phoneRunCall(st), threadID, f, n, h.NewEnd-h.NewStart, h.OldEnd-h.OldStart)
						})
					}
				})
			})
		})
	})
}

// addToChat quotes text in the draft of a thread's chat, and shows that.
func (s *Shell) addToChat(st *state.AppState, threadID, text string) {
	s.openThread(st, threadID)
	s.syncDraft(st)
	s.DraftText = state.AppendQuoteToDraft(s.DraftText, text)
	s.draftTextSig.Set(s.DraftText)
}

// renderDiffsComment builds a comment among the lines, as much as fits. A tap
// shows it whole.
func renderDiffsComment(review *panes.DiffReview, a editor.DiffAnnotation, read func(panes.DiffComment)) {
	cm, ok := review.CommentAt(a)
	if !ok {
		return
	}
	about := "Sent · " + cm.Lines
	if cm.Queued {
		about = "Queued · " + cm.Lines
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(4, 8)).Children(func() {
		theme.CardSurface(ui.Row().Key("mobile-diffs-note-"+cm.ID), ui.Untrack(theme.Current)).
			Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, 0, 0, 12), style.Align(style.Center)).
			Children(func() {
				ui.Column().Key("mobile-diffs-note-read-"+cm.ID).Role(ui.RoleButton).Label("Show comment "+cm.Lines).OnClick(func() {
					mygo.Haptics.Selection()
					read(cm)
				}).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill), style.Justify(style.Center), style.Gap(2)).Children(func() {
					Label(Body, cm.Body, style.Palette.Text).Style(style.MaxLines(2))
					Label(Meta, about, style.Color{}).Style(style.SingleLine(true))
				})
				if cm.Queued {
					Button("mobile-diffs-note-remove-"+cm.ID, ButtonSpec{Variant: ButtonGhost, Icon: "xmark", AccessLabel: "Remove queued comment " + cm.Lines}).OnClick(func() {
						mygo.Haptics.Selection()
						review.Remove(cm.ID)
					})
				}
			})
	})
}

// diffsSender sends what is written about a thread's changes to the thread.
func diffsSender(st *state.AppState, threadID string) panes.Sender {
	return func(msg state.UnsentMessage, sent, failed func()) {
		panes.SendToThread(st, phoneRunCall(st), threadID, msg, sent, failed)
	}
}

// renderQueuedReview shows the comment that isn't finished, while it isn't
// being written, and those that wait to be sent as one review.
func renderQueuedReview(st *state.AppState, d *diffsUI, threadID string) {
	review, writing := d.review(threadID), d.sheets[diffsNote]
	ui.Show(func() bool { return !writing.Get() && review.Unfinished() }, func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 0, ScreenMargin), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Dynamic(func() {
				Label(Meta, "Unfinished comment on "+path.Base(review.DraftPlace()), theme.Current().Text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
			})
			Button("mobile-diffs-unfinished", ButtonSpec{Variant: ButtonSecondary, Compact: true, Label: "Continue", AccessLabel: "Continue comment"}).Style(style.NoShrink(true)).OnClick(func() {
				mygo.Haptics.Light()
				writing.Set(true)
			})
		})
	})
	ui.Dynamic(func() {
		_ = review.CommentsRev()
		n, summary := review.Queued()
		if n == 0 {
			return
		}
		ui.Row().Key("mobile-diffs-review").Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 0, ScreenMargin), style.Gap(8), style.Align(style.Center)).Children(func() {
			Label(Meta, summary, theme.Current().Text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(4))
			Button("mobile-diffs-review-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear queued comments"}).Style(style.NoShrink(true)).OnClick(func() {
				mygo.Haptics.Selection()
				review.Clear()
			})
			Button("mobile-diffs-review-send", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: fmt.Sprintf("Send Review (%d)", n), Disabled: issuesOffline(st)}).Style(style.NoShrink(true)).OnClick(func() {
				mygo.Haptics.Light()
				review.SendAll(st, diffsSender(st, threadID))
			})
		})
	})
}

// renderDiffsCommentSheet is where a comment on lines is written. done runs
// once it is queued or sent.
func renderDiffsCommentSheet(st *state.AppState, open *ui.Signal[bool], review *panes.DiffReview, threadID string, done func()) {
	Sheet(open, SheetSpec{Detents: []float32{0.6}, Label: "Comment"}, func() {
		diffsSheetHead("Comment", func() {
			empty := strings.TrimSpace(review.Draft().Get()) == ""
			button := func(key, title, access string, v ButtonVariant, off bool, do func()) {
				Button("mobile-diffs-note-"+key, ButtonSpec{Variant: v, Compact: true, Label: title, AccessLabel: access, Disabled: off}).OnClick(func() {
					mygo.Haptics.Light()
					open.Set(false)
					do()
					done()
				})
			}
			button("queue", "Queue", "Queue comment", ButtonSecondary, empty, review.Queue)
			button("send", "Send", "Send comment", ButtonPrimary, empty || issuesOffline(st), func() { review.SendDraft(diffsSender(st, threadID)) })
		})
		ui.ScrollView().Key("mobile-diffs-note-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Gap(12)).Children(func() {
				ui.Dynamic(func() { Label(Mono, review.DraftPlace(), style.Color{}) })
				textBox("mobile-diffs-note-text", review.Draft(), "Write a review comment for the agent…", "Review comment", 3, 8)
				Label(Meta, "Send posts it in the thread now. Queue keeps it for one review with others.", style.Color{})
				ui.Show(review.Unfinished, func() {
					Button("mobile-diffs-note-discard", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Discard", AccessLabel: "Discard comment"}).OnClick(func() {
						mygo.Haptics.Selection()
						open.Set(false)
						review.Cancel()
					})
				})
			})
		})
	})
}
