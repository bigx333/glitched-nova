package artifacts

import (
	"fmt"
	"slices"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	// firstRows is how many artifacts a list shows before "Show more", which
	// adds moreRows at a time. Up to slackRows more are shown rather than paged
	// away.
	firstRows = 5
	moreRows  = 20
	slackRows = 2
)

// TypeCount is a choice of the filter.
type TypeCount struct {
	Type Type
	N    int
}

// View is what a List shows of its Items, the newest first as the hub sends them.
type View struct {
	Rows     []protocol.ThreadArtifact
	Left     int  // rows behind "Show more"
	Expanded bool // "Show less" has rows to take away
}

// Types counts the types there are, for the filter. With one there is nothing
// to filter, so it is empty.
func (l *List) Types() []TypeCount {
	var counts [Other + 1]int
	for _, a := range l.Items.Get() {
		counts[TypeOf(a)]++
	}
	var out []TypeCount
	for t := Media; t <= Other; t++ {
		if counts[t] > 0 {
			out = append(out, TypeCount{t, counts[t]})
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// Chosen is the index in types of the type that shows alone, or -1.
func (l *List) Chosen(types []TypeCount) int {
	only := l.only.Get()
	return slices.IndexFunc(types, func(c TypeCount) bool { return c.Type == only })
}

// Choose shows only the type at index i of types, or everything for -1.
func (l *List) Choose(types []TypeCount, i int) {
	var only Type
	if i >= 0 && i < len(types) {
		only = types[i].Type
	}
	if only != l.only.Peek() {
		l.only.Set(only)
		l.extra.Set(0)
	}
}

// View lays out the items of the type chosen.
func (l *List) View() View {
	types := l.Types()
	rows := l.Items.Get()
	if i := l.Chosen(types); i >= 0 {
		rows = slices.DeleteFunc(slices.Clone(rows), func(a protocol.ThreadArtifact) bool { return TypeOf(a) != types[i].Type })
	}
	extra := l.extra.Get()
	v := View{Rows: rows, Expanded: extra > 0 && len(rows) > firstRows+slackRows}
	if n := firstRows + extra; len(rows) > n+slackRows {
		v.Rows, v.Left = rows[:n], len(rows)-n
	}
	return v
}

// ShowMore shows another page, and ShowLess the first alone.
func (l *List) ShowMore() { l.extra.Set(l.extra.Peek() + moreRows) }
func (l *List) ShowLess() { l.extra.Set(0) }

// ConfirmDelete asks before it deletes a.
func (l *List) ConfirmDelete(st *state.AppState, a protocol.ThreadArtifact) {
	st.Confirm(fmt.Sprintf("Delete %q?", a.FileName), deleteNote(a), "Delete", func() { l.Delete(a.ID) })
}

// deleteNote says what goes: the hub deletes the copy it saved, never the file
// that it was made of, and a scan doesn't take the same content again. Links to
// a public copy, such as a pull request's, aren't Nova's to delete.
func deleteNote(a protocol.ThreadArtifact) string {
	note := "This deletes the copy that Nova saved, and can't be undone."
	if a.SourcePath != "" {
		note = fmt.Sprintf("This deletes the copy that Nova saved, not the original at %s in the thread's folder.", a.SourcePath)
	}
	if a.Kind != protocol.ArtifactFile { // which a scan takes none of
		note += " Scan won't add this version again."
	}
	if a.PublicURL != "" {
		note += " A copy uploaded for a pull request isn't deleted."
	}
	return note
}
