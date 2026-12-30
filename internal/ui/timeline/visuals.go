package timeline

import (
	"fmt"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/visual"
)

// analyzeVisualTurnItems parses each TurnItem in allItems once, returning the
// parsed visual payloads (keyed by turnItemSuppressKey) and the set of failed
// display visual calls superseded by a later successful call to the same
// canonical display tool within the same RunID.
func analyzeVisualTurnItems(st *state.AppState, allItems []protocol.TurnItem) (map[string]state.VisualTurnData, map[string]bool) {
	type parsedInfo struct {
		key     string
		vis     state.VisualTurnData
		isVis   bool
		running bool
		success bool
	}
	parsed := make([]parsedInfo, len(allItems))
	var parsedByKey map[string]state.VisualTurnData
	for i, it := range allItems {
		liveOut := ""
		if st != nil {
			liveOut = st.CommandOutputs[state.ItemKey{ThreadID: it.ThreadID, ItemID: it.ID}].Text
		}
		vis, ok := state.ParseVisualTurnItem(it, liveOut)
		if !ok {
			continue
		}
		key := turnItemSuppressKey(it)
		if parsedByKey == nil {
			parsedByKey = make(map[string]state.VisualTurnData)
		}
		parsedByKey[key] = vis
		running := it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning
		parsed[i] = parsedInfo{
			key:     key,
			vis:     vis,
			isVis:   true,
			running: running,
			success: !running && !vis.Failed,
		}
	}

	var suppressed map[string]bool
	if len(parsedByKey) > 0 {
		for i, it := range allItems {
			info := parsed[i]
			if !info.isVis || !info.vis.Failed || it.RunID == "" || info.vis.ToolKey == "" {
				continue
			}
			for j := i + 1; j < len(allItems); j++ {
				later := parsed[j]
				if later.isVis && later.success && allItems[j].RunID == it.RunID && later.vis.ToolKey == info.vis.ToolKey {
					if suppressed == nil {
						suppressed = make(map[string]bool)
					}
					suppressed[info.key] = true
					break
				}
			}
		}
	}
	return parsedByKey, suppressed
}

func turnItemSuppressKey(it protocol.TurnItem) string {
	if it.ID != "" {
		return "id:" + it.ID
	}
	return fmt.Sprintf("noid:%s|%s|%d|%s|%s", it.RunID, it.ToolName, it.CreatedAt.UnixNano(), it.Error, it.Title)
}

// isGroupRetrySuppressed checks adjacent retry suppression for items whose RunID
// is empty: a failed display tool call is suppressed if a later adjacent call
// (allowing only retries of the same tool or html_preview in between) succeeds.
func isGroupRetrySuppressed(parsedByKey map[string]state.VisualTurnData, group []protocol.TurnItem, idx int, vis state.VisualTurnData) bool {
	if !vis.Failed || vis.ToolKey == "" {
		return false
	}
	if group[idx].RunID != "" {
		return false
	}
	for j := idx + 1; j < len(group); j++ {
		next := group[j]
		if next.RunID != "" {
			break
		}
		if state.IsVisualPreviewTool(next.ToolName) {
			continue
		}
		nextVis, ok := parsedByKey[turnItemSuppressKey(next)]
		if !ok || nextVis.ToolKey != vis.ToolKey {
			break
		}
		running := next.Phase == protocol.TurnPhaseForming || next.Phase == protocol.TurnPhaseRunning
		if !running && !nextVis.Failed {
			return true
		}
	}
	return false
}

// dedupeVisualEntries keeps only the latest rendered version for any show_visual
// or html_render visual with a non-empty ID so in-place refinements (v1 -> v2)
// never leave duplicate timeline entries behind.
func dedupeVisualEntries(entries []Entry) []Entry {
	lastIdx := make(map[string]int)
	for i, e := range entries {
		if e.Kind != KindVisual || e.Visual.ID == "" {
			continue
		}
		if e.Visual.VisualKind != visual.KindWidget && e.Visual.VisualKind != visual.KindHTML {
			continue
		}
		dedupeKey := string(e.Visual.VisualKind) + ":" + e.Visual.ID
		lastIdx[dedupeKey] = i
	}
	if len(lastIdx) == 0 {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for i, e := range entries {
		if e.Kind == KindVisual && e.Visual.ID != "" && (e.Visual.VisualKind == visual.KindWidget || e.Visual.VisualKind == visual.KindHTML) {
			dedupeKey := string(e.Visual.VisualKind) + ":" + e.Visual.ID
			if lastIdx[dedupeKey] != i {
				continue
			}
			e.Key = "visual-id-" + e.Visual.ID
		}
		out = append(out, e)
	}
	return out
}
