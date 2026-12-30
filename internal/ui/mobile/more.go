package mobile

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// phonePage is a screen that the More tab lists, or that a thread opens. A page adds itself with
// registerPage from the init of its own file; the list, the header and the way
// back need nothing else.
type phonePage struct {
	// Key names the page: its state.RouteKind, or settingsPage(slug) for a
	// section of the settings, whose title, icon and order are the desktop's.
	Key   string
	Title string
	Icon  string // SF Symbol name
	Order int    // pages with a lower one come first
	// InThread says that the page is about the thread named by its id, which
	// may go on after a "?" or a ":". The menu of the thread opens it, and the
	// More tab doesn't list it.
	InThread bool
	// Render builds the screen under the header. id is what openPage was
	// given: "" for the page itself, or the item of it that is open.
	// Give the scroll view s.screenScroll(st) to come back to its place.
	Render func(st *state.AppState, s *Shell, id string)
	// HasItem reports whether an item is still there. Back skips one that
	// isn't. The default is that all are.
	HasItem func(st *state.AppState, s *Shell, id string) bool
	// ItemTitle is the header while an item is open. The default is Title.
	ItemTitle func(st *state.AppState, id string) string
}

// PageRef is a page of the More tab, and the item that is open on it.
type PageRef struct{ Key, ID string }

// thread is the thread that the page is about, or "".
func (r PageRef) thread() string {
	if p := findPage(r.Key); p == nil || !p.InThread {
		return ""
	}
	if i := strings.IndexAny(r.ID, "?:"); i >= 0 {
		return r.ID[:i]
	}
	return r.ID
}

var phonePages []phonePage

func registerPage(p phonePage) {
	if findPage(p.Key) != nil {
		panic("mobile: two pages with the key " + p.Key)
	}
	phonePages = append(phonePages, p)
	slices.SortStableFunc(phonePages, func(a, b phonePage) int { return cmp.Compare(a.Order, b.Order) })
}

func findPage(key string) *phonePage {
	i := slices.IndexFunc(phonePages, func(p phonePage) bool { return p.Key == key })
	if i < 0 {
		return nil
	}
	return &phonePages[i]
}

const settingsPrefix = "settings/"

func settingsPage(slug string) string { return settingsPrefix + slug }

// openPage shows a page over what is on the screen, with its item id open if
// that isn't "".
func (s *Shell) openPage(key, id string) {
	s.Page = PageRef{key, id}
	s.ActiveTab, s.ActiveThreadID, s.ComposingNew = TabMore, "", false
	s.issues.open.Set("")
	s.activeTabSig.Set(TabMore)
	s.pageSig.Set(s.Page)
	s.touch()
}

// OpenMachines shows the machines, where a hub is paired or chosen.
func (s *Shell) OpenMachines() { s.openPage(machinesPage, "") }

// shownPage is the page on the More tab, or none for its list.
func (s *Shell) shownPage() PageRef {
	if ref := s.pageSig.Get(); s.activeTabSig.Get() == TabMore && findPage(ref.Key) != nil {
		return ref
	}
	return PageRef{}
}

func (s *Shell) pageTitle(st *state.AppState, ref PageRef) string {
	p := findPage(ref.Key)
	if ref.ID != "" && p.ItemTitle != nil {
		return p.ItemTitle(st, ref.ID)
	}
	return p.Title
}

func renderMoreTab(st *state.AppState, s *Shell) {
	ui.DynamicOn(s.shownPage, func(ref PageRef) {
		if p := findPage(ref.Key); p != nil {
			p.Render(st, s, ref.ID)
			return
		}
		ui.ScrollView().Key("mobile-more-scroll").TrackScroll(s.MoreScroll).
			Style(style.Width(style.Fill), style.Height(style.Fill)).
			Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(12, ScreenMargin, 36, ScreenMargin), style.Gap(GroupGap)).Children(func() {
					renderMoreList(st, s)
				})
			})
	})
}

func renderMoreList(st *state.AppState, s *Shell) {
	row := func(key, title, icon string) {
		spec := GroupRowSpec{Leading: func() { IconTile(icon, nil) }, Title: title, Chevron: true}
		open := func() string {
			_ = st.Track(state.DomainData)
			if n := st.OpenPullsCount(); key == pullsPage && n > 0 {
				return strconv.Itoa(n)
			}
			return ""
		}
		spec.Trailing = func() { theme.Tabular(LabelBind(Meta, open, style.Color{})) }
		GroupRow("more-"+key, spec).Label(func() string {
			if n := open(); n != "" {
				return title + ", " + n + " open"
			}
			return title
		}).OnClick(func() {
			mygo.Haptics.Selection()
			s.openPage(key, "")
		})
	}
	main := slices.DeleteFunc(slices.Clone(phonePages), func(p phonePage) bool { return p.InThread || p.Key == searchPage || strings.HasPrefix(p.Key, settingsPrefix) })
	if len(main) > 0 {
		Group(func() {
			for _, p := range main {
				row(p.Key, p.Title, p.Icon)
			}
		})
	}
	groupSection("more-settings", "Settings", "", func() {
		for _, sec := range settingsSections() {
			row(settingsPage(sec.Slug), sec.Title, sec.Icon)
		}
	})
}

// settingsSections are the desktop's sections that the phone has, in the
// desktop's order after the machines: a phone needs its hub before the rest.
func settingsSections() []shell.SettingsSectionDef {
	secs := slices.DeleteFunc(shell.SettingsCatalog(), func(d shell.SettingsSectionDef) bool {
		return findPage(settingsPage(d.Slug)) == nil
	})
	slices.SortStableFunc(secs, func(a, b shell.SettingsSectionDef) int {
		return cmp.Compare(rank(a.Slug), rank(b.Slug))
	})
	return secs
}

func rank(slug string) int {
	if settingsPage(slug) == machinesPage {
		return 0
	}
	return 1
}
