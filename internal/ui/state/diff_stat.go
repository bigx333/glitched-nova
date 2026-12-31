package state

import "glitched-nova/internal/protocol"

// ShownDiff is how much th changed, for the rows and buttons that show it. It
// is empty when no line changed, and for a Captain, whose crew changes the code.
func ShownDiff(th *protocol.Thread) protocol.DiffStat {
	if th == nil || th.Kind == protocol.ThreadKindCaptain || th.DiffStat == nil || th.DiffStat.Additions == 0 && th.DiffStat.Deletions == 0 {
		return protocol.DiffStat{}
	}
	return *th.DiffStat
}
