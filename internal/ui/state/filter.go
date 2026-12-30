package state

import "github.com/egoist/mygo/ui"

// FilterGoesWith clears a filter once what it filters by is gone.
func FilterGoesWith(st *AppState, filter *ui.Signal[string], there func(string) bool) {
	ui.Watch(func() bool {
		st.Track(DomainData)
		cur := filter.Get()
		return cur != "" && !there(cur)
	}, func(gone, _ bool) {
		if gone {
			filter.Set("")
		}
	})
}
