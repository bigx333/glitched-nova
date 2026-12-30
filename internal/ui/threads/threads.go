// Package threads has what the Threads pages of the desktop and the phone
// share: the views, the filters, the groups, and what is done to the selected
// threads. How that looks is up to each app.
package threads

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// View is a saved view of the list.
type View string

const (
	ViewAll      View = "all"
	ViewActive   View = "active"
	ViewNeedsYou View = "needs_you"
	ViewPinned   View = "pinned"
	ViewArchived View = "archived"
)

// Grouping is how the list is divided.
const (
	Flat = iota
	ByProject
	ByFolder
)

// State is what a page of threads shows and has selected, of one hub.
type State struct {
	ViewTab       *ui.Signal[View]
	Search        *ui.Signal[string]
	ProjectFilter *ui.Signal[string] // "" or projectID
	Provider      *ui.Signal[string] // "" or providerID
	TagFilter     *ui.Signal[string] // "" or tag name/id
	FolderFilter  *ui.Signal[string] // "" or folderID
	Grouping      *ui.Signal[int]    // Flat, ByProject or ByFolder
	Selected      *ui.Set[string]
}

func New() *State {
	return &State{
		ViewTab:       ui.NewSignal(ViewAll),
		Search:        ui.NewSignal(""),
		ProjectFilter: ui.NewSignal(""),
		Provider:      ui.NewSignal(""),
		TagFilter:     ui.NewSignal(""),
		FolderFilter:  ui.NewSignal(""),
		Grouping:      ui.NewSignal(Flat),
		Selected:      ui.NewSet[string](),
	}
}

// Filtering reports whether a filter or the search leaves threads out.
func (m *State) Filtering() bool {
	return m.Search.Get() != "" || m.ProjectFilter.Get() != "" || m.Provider.Get() != "" || m.TagFilter.Get() != "" || m.FolderFilter.Get() != ""
}

// ClearFilters clears the search and the filters, not the view.
func (m *State) ClearFilters() {
	for _, f := range []*ui.Signal[string]{m.Search, m.ProjectFilter, m.Provider, m.TagFilter, m.FolderFilter} {
		f.Set("")
	}
}

// KeepFilters clears a filter once what it filters by is gone, for as long as
// the page is built.
func (m *State) KeepFilters(st *state.AppState) {
	state.FilterGoesWith(st, m.ProjectFilter, func(id string) bool {
		return slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id })
	})
	state.FilterGoesWith(st, m.FolderFilter, func(id string) bool {
		return slices.ContainsFunc(st.Folders, func(f protocol.Folder) bool { return f.ID == id })
	})
	state.FilterGoesWith(st, m.TagFilter, func(name string) bool {
		return slices.ContainsFunc(st.Tags, func(tg protocol.Tag) bool { return tg.Name == name })
	})
}

// Counts has how many threads each view has, before the filters.
type Counts struct {
	All, Active, NeedsYou, Pinned, Archived int
}

// Count counts the threads of each view.
func Count(st *state.AppState) Counts {
	var c Counts
	c.Archived = len(archived(st))
	for _, th := range st.Threads {
		if th.Archived {
			continue
		}
		c.All++
		if !th.Settled {
			c.Active++
		}
		if th.Pinned {
			c.Pinned++
		}
	}
	c.NeedsYou = len(st.AttentionThreads())
	return c
}

// Shown returns the threads of the view that pass the filters and the search.
func (m *State) Shown(st *state.AppState) []protocol.Thread {
	viewTab := m.ViewTab.Get()
	projectFilter := m.ProjectFilter.Get()
	provider := m.Provider.Get()
	folderFilter := m.FolderFilter.Get()
	tagFilter := m.TagFilter.Get()
	search := m.Search.Get()

	threads := st.Threads
	switch viewTab {
	case ViewNeedsYou:
		threads = st.AttentionThreads()
	case ViewArchived:
		threads = archived(st)
	}
	out := make([]protocol.Thread, 0, len(threads))
	for _, th := range threads {
		switch viewTab {
		case ViewActive:
			if th.Archived || th.Settled {
				continue
			}
		case ViewArchived, ViewNeedsYou: // already just those
		case ViewPinned:
			if th.Archived || !th.Pinned {
				continue
			}
		default:
			if th.Archived {
				continue
			}
		}

		if projectFilter != "" && th.ProjectID != projectFilter {
			continue
		}
		if provider != "" && th.ProviderID != provider {
			continue
		}
		if folderFilter != "" && th.FolderID != folderFilter {
			continue
		}
		if tagFilter != "" && !slices.Contains(th.Tags, tagFilter) {
			continue
		}
		if !state.MatchesQuery(search, th.Title, th.Code, th.Branch, th.ModelID, strings.Join(th.Tags, " ")) {
			continue
		}
		out = append(out, th)
	}
	return out
}

// archived returns the archived threads: those the hub listed as such, and
// those archived since that are still in the main list.
func archived(st *state.AppState) []protocol.Thread {
	inMain := make(map[string]bool, len(st.Threads))
	var out []protocol.Thread
	for _, th := range st.Threads {
		inMain[th.ID] = true
		if th.Archived {
			out = append(out, th)
		}
	}
	for _, th := range st.Archived.List {
		if th.Archived && !inMain[th.ID] {
			out = append(out, th)
		}
	}
	return out
}

// FollowArchived loads the archived threads, and again once a thread has left
// the main list, for as long as the page is built.
func FollowArchived(st *state.AppState) {
	had := st.Threads
	ui.Watch(func() uint64 {
		st.Track(state.DomainThreads)
		return st.ThreadsSeq
	}, func(_, _ uint64) {
		have := make(map[string]bool, len(st.Threads))
		for _, th := range st.Threads {
			have[th.ID] = true
		}
		left := slices.DeleteFunc(slices.Clone(had), func(th protocol.Thread) bool { return have[th.ID] })
		had = st.Threads
		// One archived here stays in sight during the load.
		for _, th := range left {
			if th.Archived && !slices.ContainsFunc(st.Archived.List, func(a protocol.Thread) bool { return a.ID == th.ID }) {
				st.Archived.List = append(st.Archived.List, th)
			}
		}
		if len(left) > 0 || !st.Archived.Loaded {
			st.LoadArchivedThreads()
		}
	})
	ui.Current().Post(st.LoadArchivedThreads)
}

// SelectedOf returns the IDs of the selected threads among visible.
func (m *State) SelectedOf(visible []protocol.Thread) []string {
	_ = m.Selected.Len()
	out := make([]string, 0)
	for _, th := range visible {
		if m.Selected.PeekHas(th.ID) {
			out = append(out, th.ID)
		}
	}
	return out
}

// Group is a part of the list under one title.
type Group struct {
	ID      string // of the project or folder; "" for the threads without one
	Title   string
	Threads []protocol.Thread
}

// Groups divides list by the project or the folder, in the order of those.
// The threads whose project or folder is gone come last, with those that never
// had one.
func (m *State) Groups(st *state.AppState, list []protocol.Thread) []Group {
	var groups []Group
	rest := Group{Title: "Threads"}
	of := func(protocol.Thread) string { return "" }
	switch m.Grouping.Get() {
	case ByProject:
		rest.Title = "Scratch"
		of = func(th protocol.Thread) string { return th.ProjectID }
		for _, pr := range st.Projects {
			groups = append(groups, Group{ID: pr.ID, Title: pr.Name})
		}
	case ByFolder:
		rest.Title = "Unfiled"
		of = func(th protocol.Thread) string { return th.FolderID }
		for _, f := range st.Folders {
			groups = append(groups, Group{ID: f.ID, Title: f.Name})
		}
	}
	at := make(map[string]int, len(groups))
	for i, g := range groups {
		at[g.ID] = i
	}
	groups = append(groups, rest)
	for _, th := range list {
		i, ok := at[of(th)]
		if !ok {
			i = len(groups) - 1
		}
		groups[i].Threads = append(groups[i].Threads, th)
	}
	return slices.DeleteFunc(groups, func(g Group) bool { return len(g.Threads) == 0 })
}
