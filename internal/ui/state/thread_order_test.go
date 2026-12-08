package state

import (
	"encoding/json"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func threadsWithIDs(ids ...string) []protocol.Thread {
	out := make([]protocol.Thread, len(ids))
	for i, id := range ids {
		out[i] = protocol.Thread{ID: id}
	}
	return out
}

func idsOf(threads []protocol.Thread) []string {
	out := make([]string, len(threads))
	for i, th := range threads {
		out[i] = th.ID
	}
	return out
}

func TestApplySidebarThreadOrder(t *testing.T) {
	cases := []struct {
		name    string
		threads []string
		order   []string
		want    []string
	}{
		{"no order keeps input", []string{"a", "b", "c"}, nil, []string{"a", "b", "c"}},
		{"full order", []string{"a", "b", "c"}, []string{"c", "a", "b"}, []string{"c", "a", "b"}},
		{"unranked first in input order", []string{"new2", "a", "new1", "b"}, []string{"b", "a"}, []string{"new2", "new1", "b", "a"}},
		{"unknown and duplicate ids ignored", []string{"a", "b"}, []string{"gone", "b", "", "a", "b"}, []string{"b", "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := threadsWithIDs(tc.threads...)
			got := idsOf(ApplySidebarThreadOrder(in, tc.order))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			if !slices.Equal(idsOf(in), tc.threads) {
				t.Fatalf("input mutated to %v", idsOf(in))
			}
		})
	}
}

func TestReorderSidebarThread(t *testing.T) {
	base := []string{"a", "b", "c", "d"}
	cases := []struct {
		name        string
		base        []string
		current     []string
		archived    map[string]bool
		dragged     string
		target      string
		edge        ThreadDropEdge
		force       bool
		want        []string
		wantChanged bool
	}{
		{name: "down after", base: base, dragged: "a", target: "c", edge: DropAfter, want: []string{"b", "c", "a", "d"}, wantChanged: true},
		{name: "down before", base: base, dragged: "a", target: "c", edge: DropBefore, want: []string{"b", "a", "c", "d"}, wantChanged: true},
		{name: "up before", base: base, dragged: "d", target: "b", edge: DropBefore, want: []string{"a", "d", "b", "c"}, wantChanged: true},
		{name: "up after", base: base, dragged: "d", target: "a", edge: DropAfter, want: []string{"a", "d", "b", "c"}, wantChanged: true},
		{name: "adjacent swap", base: base, dragged: "b", target: "c", edge: DropAfter, want: []string{"a", "c", "b", "d"}, wantChanged: true},
		{name: "same slot after previous", base: base, current: []string{"keep"}, dragged: "b", target: "a", edge: DropAfter, want: []string{"keep"}},
		{name: "same slot before next", base: base, current: []string{"keep"}, dragged: "b", target: "c", edge: DropBefore, want: []string{"keep"}},
		{name: "same slot forced", base: base, dragged: "b", target: "c", edge: DropBefore, force: true, want: base, wantChanged: true},
		{name: "self", base: base, dragged: "a", target: "a", edge: DropAfter},
		{name: "no edge", base: base, dragged: "a", target: "c", edge: DropNone},
		{name: "unknown dragged", base: base, dragged: "x", target: "c", edge: DropAfter},
		{name: "unknown target", base: base, dragged: "a", target: "x", edge: DropAfter},
		{name: "empty ids", base: base, edge: DropAfter},
		{
			name:    "keeps other ids, prunes archived",
			base:    base,
			current: []string{"cap-1", "a", "offline", "b", "old", "c", "d", "cap-1"},
			archived: map[string]bool{
				"old": true,
			},
			dragged: "d", target: "a", edge: DropBefore,
			want:        []string{"d", "a", "b", "c", "cap-1", "offline"},
			wantChanged: true,
		},
		{name: "duplicate base ids", base: []string{"a", "b", "a", "c"}, dragged: "c", target: "a", edge: DropBefore, want: []string{"c", "a", "b"}, wantChanged: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := ReorderSidebarThread(tc.base, tc.current, tc.archived, tc.dragged, tc.target, tc.edge, tc.force)
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tc.wantChanged)
			}
			if !changed {
				tc.want = tc.current
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAppStateReorderSidebarThread(t *testing.T) {
	newState := func() *AppState {
		st := &AppState{}
		st.Threads = []protocol.Thread{
			{ID: "t1"}, {ID: "t2"}, {ID: "t3"},
			{ID: "t-arch", Archived: true},
			{ID: "pending-1"},
			{ID: "cap-1", Kind: protocol.ThreadKindCaptain},
		}
		st.Captains = []protocol.Thread{{ID: "cap-1", Kind: protocol.ThreadKindCaptain}, {ID: "cap-2", Kind: protocol.ThreadKindCaptain}}
		return st
	}

	t.Run("threads order covers live threads only", func(t *testing.T) {
		st := newState()
		if !st.ReorderSidebarThread("t3", "t1", DropBefore, false, false) {
			t.Fatal("reorder reported no change")
		}
		want := []string{"t3", "t1", "t2"}
		if got := st.Preferences.SidebarThreadOrder; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
		if st.ReorderSidebarThread("t3", "t1", DropBefore, false, false) {
			t.Fatal("repeating the same drop changed the order")
		}
	})

	t.Run("captains and threads keep independent ranks", func(t *testing.T) {
		st := newState()
		st.ReorderSidebarThread("t3", "t1", DropBefore, false, false)
		if !st.ReorderSidebarThread("cap-2", "cap-1", DropBefore, true, false) {
			t.Fatal("captain reorder reported no change")
		}
		order := st.Preferences.SidebarThreadOrder
		if got := idsOf(ApplySidebarThreadOrder(threadsWithIDs("t1", "t2", "t3"), order)); !slices.Equal(got, []string{"t3", "t1", "t2"}) {
			t.Fatalf("threads after captain drag = %v", got)
		}
		if got := idsOf(ApplySidebarThreadOrder(st.Captains, order)); !slices.Equal(got, []string{"cap-2", "cap-1"}) {
			t.Fatalf("captains = %v", got)
		}
		if st.ReorderSidebarThread("cap-1", "t1", DropBefore, true, false) || st.ReorderSidebarThread("t1", "cap-1", DropBefore, false, false) {
			t.Fatal("a drag across captains and threads changed the order")
		}
	})

	t.Run("archived and pending are never ranked", func(t *testing.T) {
		st := newState()
		st.Preferences.SidebarThreadOrder = []string{"t-arch", "t2"}
		if st.ReorderSidebarThread("pending-1", "t1", DropBefore, false, false) {
			t.Fatal("a pending launch was reordered")
		}
		// Live order is t1, t3 (unranked) then t2.
		st.ReorderSidebarThread("t1", "t3", DropAfter, false, false)
		want := []string{"t3", "t1", "t2"}
		if got := st.Preferences.SidebarThreadOrder; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	})

	t.Run("forceRank ranks an unmoved drop", func(t *testing.T) {
		st := newState()
		if st.ReorderSidebarThread("t1", "t2", DropBefore, false, false) {
			t.Fatal("unforced no-op changed the order")
		}
		if !st.ReorderSidebarThread("t1", "t2", DropBefore, false, true) {
			t.Fatal("forced drop reported no change")
		}
		if got := st.Preferences.SidebarThreadOrder; !slices.Equal(got, []string{"t1", "t2", "t3"}) {
			t.Fatalf("order = %v", got)
		}
	})
}

func TestSidebarThreadOrderJSON(t *testing.T) {
	raw, err := json.Marshal(protocol.AppPreferences{SidebarThreadOrder: []string{"b", "a"}})
	if err != nil {
		t.Fatal(err)
	}
	var got protocol.AppPreferences
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.SidebarThreadOrder, []string{"b", "a"}) {
		t.Fatalf("roundtrip = %v", got.SidebarThreadOrder)
	}
}
