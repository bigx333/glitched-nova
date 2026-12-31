package state

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestMergeOlderPageAndRefreshPreserveScopedTurnItems(t *testing.T) {
	st := NewAppState(nil)
	const tid = "thr-paged"
	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	m1 := protocol.Message{ID: "m1", ThreadID: tid, RunID: "r1", Role: protocol.RoleUser, Text: "u1", CreatedAt: at(1)}
	m2 := protocol.Message{ID: "m2", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", Text: "a1", CreatedAt: at(2)}
	m3 := protocol.Message{ID: "m3", ThreadID: tid, RunID: "r2", Role: protocol.RoleUser, Text: "u2", CreatedAt: at(10)}
	m4 := protocol.Message{ID: "m4", ThreadID: tid, RunID: "r2", Role: protocol.RoleAssistant, Status: "complete", Text: "a2", CreatedAt: at(11)}

	ti0 := protocol.TurnItem{ID: "ti0", ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "before first", CreatedAt: at(0)}
	ti1 := protocol.TurnItem{ID: "ti1", ThreadID: tid, RunID: "r1", MessageID: "m2", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd1", CreatedAt: at(1)}
	ti2 := protocol.TurnItem{ID: "ti2", ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone, Title: "ntf1", CreatedAt: at(5)}
	ti3 := protocol.TurnItem{ID: "ti3", ThreadID: tid, RunID: "r2", MessageID: "m4", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd2", CreatedAt: at(10)}
	ti4 := protocol.TurnItem{ID: "ti4", ThreadID: tid, RunID: "r2", MessageID: "m4", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "cmd3", CreatedAt: at(12)}

	// Initial latest page carries only the latest page's turn items.
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{ti3},
		HasMore:   true,
	})

	// Loading an older page merges its page-scoped turn items without duplicates.
	st.MergeOlderPage(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m1, m2},
		TurnItems: []protocol.TurnItem{ti0, ti1, ti2, ti3},
		HasMore:   false,
	})

	idsOf := func(items []protocol.TurnItem) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.ID
		}
		return out
	}

	if got := idsOf(st.TurnItemsFor(tid)); !slices.Equal(got, []string{"ti0", "ti1", "ti2", "ti3"}) {
		t.Fatalf("after MergeOlderPage TurnItems = %v, want [ti0 ti1 ti2 ti3]", got)
	}

	// A subsequent partial latest-page refresh preserves older paged-in turn items,
	// including unlinked notifications before the very first message.
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages:  []protocol.Message{m3, m4},
		TurnItems: []protocol.TurnItem{ti3, ti4},
		HasMore:   true,
	})

	if got := idsOf(st.TurnItemsFor(tid)); !slices.Equal(got, []string{"ti0", "ti1", "ti2", "ti3", "ti4"}) {
		t.Fatalf("after partial refresh TurnItems = %v, want [ti0 ti1 ti2 ti3 ti4]", got)
	}
}

func TestRefreshKeepsOpenedSteps(t *testing.T) {
	st := NewAppState(nil)
	m := protocol.Message{ID: "m", ThreadID: "t", Role: protocol.RoleAssistant, RunID: "r", Text: "Done"}
	call := func(id string) protocol.TurnItem {
		return protocol.TurnItem{ID: id, ThreadID: "t", RunID: "r", MessageID: "m", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone}
	}
	first, second, third := call("a"), call("b"), call("c")
	summary := first
	summary.Earlier = &protocol.EarlierItems{}
	summary.Earlier.Add(first)
	summary.Earlier.Add(second)
	st.ActiveTurnItems["t"] = []protocol.TurnItem{first, second, third}
	page := protocol.MessageListResult{Messages: []protocol.Message{m}, TurnItems: []protocol.TurnItem{summary, third}}
	st.ApplyMessageList("t", page)
	if items := st.TurnItemsFor("t"); len(items) != 3 || items[0].Earlier != nil || items[1].ID != "b" {
		t.Fatalf("lost loaded steps: %+v", items)
	}
	summary.Earlier.Failed++
	st.ApplyMessageList("t", page)
	if items := st.TurnItemsFor("t"); len(items) != 2 || items[0].Earlier == nil || items[0].Earlier.Failed != 1 {
		t.Fatalf("lost changed status: %+v", items)
	}
}
