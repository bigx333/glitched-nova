package state

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"glitched-nova/internal/protocol"
)

// MaxThreadTitleLen caps a user-entered thread title, in runes.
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
}

// Editing reports whether the rename field for threadID is open on surface.
func (r ThreadRenameState) Editing(threadID, surface string) bool {
	return r.ThreadID != "" && r.ThreadID == threadID && r.Surface == surface
}

// NormalizeThreadTitle trims s, folds line breaks to spaces and caps it at
// MaxThreadTitleLen runes.
func NormalizeThreadTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxThreadTitleLen {
		s = strings.TrimSpace(string([]rune(s)[:MaxThreadTitleLen]))
	}
	return s
}

// BeginThreadRename opens the inline rename field for threadID on surface,
// prefilled with its current title.
func (s *AppState) BeginThreadRename(threadID, surface string) {
	th, ok := s.FindThread(threadID)
	if !ok || IsPendingLaunchID(threadID) {
		return
	}
	s.Rename = ThreadRenameState{ThreadID: threadID, Surface: surface, Draft: th.Title}
}

// CancelThreadRename closes the rename field without saving.
func (s *AppState) CancelThreadRename() {
	s.Rename = ThreadRenameState{}
}

// CommitThreadRename closes the rename field and saves its draft. An empty
// draft cancels.
func (s *AppState) CommitThreadRename() {
	r := s.Rename
	s.Rename = ThreadRenameState{}
	if r.ThreadID != "" {
		s.RenameThread(r.ThreadID, r.Draft)
	}
}

// RenameThread sets threadID's title optimistically and persists it with
// thread.update (titleCustom=true so auto-titling keeps it). A failure rolls
// the title back, unless it changed again meanwhile, and shows an error toast.
// It reports whether a rename was sent.
func (s *AppState) RenameThread(threadID, title string) bool {
	title = NormalizeThreadTitle(title)
	th, ok := s.FindThread(threadID)
	if !ok || title == "" || title == th.Title {
		return false
	}
	prevTitle, prevCustom := th.Title, th.TitleCustom
	isCaptain := th.Kind == protocol.ThreadKindCaptain
	s.setThreadTitle(threadID, title, true)

	custom := true
	params := protocol.ThreadUpdateParams{ID: threadID, Title: &title, TitleCustom: &custom}
	apply := func(err error) {
		if err == nil {
			return
		}
		if cur, ok := s.FindThread(threadID); ok && cur.Title == title {
			s.setThreadTitle(threadID, prevTitle, prevCustom)
		}
		what := "thread"
		if isCaptain {
			what = "Captain"
		}
		s.PushToast(ToastError, "Couldn't rename "+what, err.Error())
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
	if s.Window() == nil {
		apply(work())
		return true
	}
	go func() {
		err := work()
		s.Dispatch(func() { apply(err) })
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
}
