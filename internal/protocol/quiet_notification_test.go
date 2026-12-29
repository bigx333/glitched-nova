package protocol

import "testing"

func TestIsQuietNotification(t *testing.T) {
	threads := map[string]*Thread{
		"cap":   {ID: "cap", Kind: ThreadKindCaptain},
		"crew":  {ID: "crew", CaptainID: "cap"},
		"crew2": {ID: "crew2", CaptainID: "cap"},
		"child": {ID: "child", ParentThreadID: "crew"},
	}
	find := func(id string) (*Thread, bool) { th, ok := threads[id]; return th, ok }
	for _, tc := range []struct {
		title, from, to string
		want            bool
	}{
		{"Crew completed: Docs", "crew", "cap", true},
		{"3 crew runs completed", "crew", "cap", true},
		{"Crew failed: Docs", "crew", "cap", false},
		{"3 crew runs finished (2 completed, 1 failed)", "crew", "cap", false},
		{"Subagent completed: Count crew runs completed", "child", "crew", false},
		{"Agent update (working): Docs", "crew", "cap", true},
		{"Agent update (final): Docs", "crew", "cap", true},
		{"Agent update (final): Child", "child", "crew", true},
		{"Agent update (final): Archived crew", "gone", "cap", true},
		{"Agent update (needs_you): Docs", "crew", "cap", false},
		{"Agent update (working): Captain", "cap", "crew", false},
		{"Agent update (working): Parent", "crew", "child", false},
		{"Agent update (working): Sibling", "crew2", "crew", false},
	} {
		it := TurnItem{Kind: TurnItemKindNotification, Phase: TurnPhaseDone, Title: tc.title, SubThreadID: tc.from}
		if got := IsQuietNotification(it, tc.to, find); got != tc.want {
			t.Errorf("%q from %s to %s = %v, want %v", tc.title, tc.from, tc.to, got, tc.want)
		}
		it.Phase = TurnPhaseFailed
		if IsQuietNotification(it, tc.to, find) {
			t.Errorf("%q marked failed must stay visible", tc.title)
		}
	}
}
