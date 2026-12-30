package state

import "cmp"

// ThreadHost returns the machine of threadID and what to call it.
func (s *AppState) ThreadHost(threadID string) (id, name string) {
	id = s.threadHostID(threadID)
	return id, cmp.Or(s.HostDisplayName(id), "The machine")
}
