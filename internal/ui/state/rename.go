package state

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/go-text/typesetting/segmenter"

	"glitched-nova/internal/protocol"
)

// MaxThreadTitleLen caps a user-entered thread title in UTF-16 code units,
// as a text input's MaxLength counts them.
const MaxThreadTitleLen = 80

// Surfaces that host the inline rename field. Only one field is open at a time.
const (
	RenameSurfaceSidebar = "sidebar"
	RenameSurfaceHeader  = "header"
)

// ThreadRenameState is the inline rename field in progress, if ThreadID is set.
type ThreadRenameState struct {
	ThreadID string
	Surface  string
	Draft    string
	// Original is the title the field opened with; committing it unchanged
	// cancels.
	Original string
}

// Editing reports whether the rename field for threadID is open on surface.
func (r ThreadRenameState) Editing(threadID, surface string) bool {
	return r.ThreadID != "" && r.ThreadID == threadID && r.Surface == surface
}

// renameFlight is the in-flight renames of one thread. The hub answers them
// in any order.
type renameFlight struct {
	pending int
	// titles are the title before the renames and then the one of each.
	titles []string
	custom bool // whether titles[0] was custom
	// confirmed is the index of the last title the hub took.
	confirmed int
}

// trimTitle trims spaces and invisible format characters (zero-width space,
// joiners, BOM) from both ends of a title.
func trimTitle(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
}

// NormalizeThreadTitle trims s, folds line breaks to spaces and caps it at
// MaxThreadTitleLen UTF-16 units without splitting a grapheme cluster. A
// title of only spaces and format characters normalizes to "".
func NormalizeThreadTitle(s string) string {
	s = trimTitle(strings.Join(strings.Fields(s), " "))
	runes := []rune(s)
	if len(utf16.Encode(runes)) <= MaxThreadTitleLen {
		return s
	}
	var seg segmenter.Segmenter
	seg.Init(runes)
	it := seg.GraphemeIterator()
	// segmenter breaks after a zero-width joiner (it lacks UAX #29's GB11),
	// so a cluster following one is held with it.
	var ends []int
	for it.Next() {
		g := it.Grapheme()
		if len(ends) > 0 && runes[g.Offset-1] == '\u200d' {
			ends = ends[:len(ends)-1]
		}
		ends = append(ends, g.Offset+len(g.Text))
	}
	end := 0
	for _, e := range ends {
		if len(utf16.Encode(runes[:e])) > MaxThreadTitleLen {
			break
		}
		end = e
	}
	return trimTitle(string(runes[:end]))
}

// BeginThreadRename opens the inline rename field for threadID on surface,
// prefilled with its current title.
func (s *AppState) BeginThreadRename(threadID, surface string) {
	th, ok := s.FindThread(threadID)
	if !ok || IsPendingLaunchID(threadID) {
		return
	}
	s.Rename = ThreadRenameState{ThreadID: threadID, Surface: surface, Draft: th.Title, Original: th.Title}
	s.Touch(DomainThreads)
}

// CancelThreadRename closes the rename field without saving.
func (s *AppState) CancelThreadRename() {
	s.Rename = ThreadRenameState{}
	s.Touch(DomainThreads)
}

// CancelThreadRenameFor closes the rename field without saving if it is the
// one for threadID on surface, as that field leaves the view.
func (s *AppState) CancelThreadRenameFor(threadID, surface string) {
	if s.Rename.Editing(threadID, surface) {
		s.CancelThreadRename()
	}
}

// CommitThreadRename closes the rename field and saves its draft. An empty
// or untouched draft cancels.
func (s *AppState) CommitThreadRename() {
	r := s.Rename
	s.Rename = ThreadRenameState{}
	s.Touch(DomainThreads)
	if r.ThreadID != "" && strings.TrimSpace(r.Draft) != strings.TrimSpace(r.Original) {
		s.RenameThread(r.ThreadID, r.Draft)
	}
}

// RenameThread sets threadID's title optimistically and persists it with
// thread.update (titleCustom=true so auto-titling keeps it). A failure shows
// an error toast. If the latest rename fails, the last title the hub took
// shows once every rename of the thread is answered, unless the title was
// changed elsewhere meanwhile. It reports whether a rename was sent.
func (s *AppState) RenameThread(threadID, title string) bool {
	title = NormalizeThreadTitle(title)
	th, ok := s.FindThread(threadID)
	if !ok || title == "" || title == th.Title {
		return false
	}
	if s.renames == nil {
		s.renames = make(map[string]*renameFlight)
	}
	flight := s.renames[threadID]
	if flight == nil {
		flight = &renameFlight{titles: []string{th.Title}, custom: th.TitleCustom}
		s.renames[threadID] = flight
	}
	flight.pending++
	nr := len(flight.titles)
	flight.titles = append(flight.titles, title)
	isCaptain := th.Kind == protocol.ThreadKindCaptain
	s.setThreadTitle(threadID, title, true)

	gen := s.renameGen
	custom := true
	params := protocol.ThreadUpdateParams{ID: threadID, Title: &title, TitleCustom: &custom}
	apply := func(err error) {
		if gen != s.renameGen {
			return
		}
		flight.pending--
		if err == nil {
			flight.confirmed = max(flight.confirmed, nr)
		} else {
			what := "thread"
			if isCaptain {
				what = "Captain"
			}
			s.PushToast(ToastError, "Couldn't rename "+what, err.Error())
		}
		if flight.pending > 0 {
			return
		}
		delete(s.renames, threadID)
		if flight.confirmed == len(flight.titles)-1 {
			return // nothing to undo
		}
		last, custom := flight.titles[flight.confirmed], flight.confirmed > 0 || flight.custom
		if cur, ok := s.FindThread(threadID); ok && slices.Contains(flight.titles, cur.Title) {
			s.setThreadTitle(threadID, last, custom)
		}
	}
	work := func() error {
		if s.Backend == nil {
			return ErrBackendUnavailable
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := s.Backend.UpdateThread(ctx, params)
		return err
	}
	dispatch := s.asyncDispatch
	if dispatch == nil {
		if s.Window() == nil {
			apply(work())
			return true
		}
		dispatch = s.Dispatch
	}
	go func() {
		err := work()
		dispatch(func() { apply(err) })
	}()
	return true
}

// setThreadTitle writes title into every cached copy of threadID and the
// window tabs showing it.
func (s *AppState) setThreadTitle(threadID, title string, custom bool) {
	for i := range s.Threads {
		if s.Threads[i].ID == threadID {
			s.Threads[i].Title, s.Threads[i].TitleCustom = title, custom
		}
	}
	for i := range s.Captains {
		if s.Captains[i].ID == threadID {
			s.Captains[i].Title, s.Captains[i].TitleCustom = title, custom
		}
	}
	for i := range s.Tabs {
		if s.Tabs[i].Route.Kind == RouteThread && s.Tabs[i].Route.ID == threadID {
			s.Tabs[i].Title = title
		}
	}
	s.Touch(DomainThreads, DomainNav)
}

func (s *AppState) resetRenames() {
	s.renameGen++
	s.Rename = ThreadRenameState{}
	s.renames = nil
}
