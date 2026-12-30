package state

import "glitched-nova/internal/protocol"

// KnownThread is FindThread that also finds the crew of a Captain that the app
// has only from the Captain's roster.
func (s *AppState) KnownThread(id string) (*protocol.Thread, bool) {
	if th, ok := s.FindThread(id); ok {
		return th, true
	}
	for _, roster := range s.CaptainRosters {
		for i := range roster {
			if roster[i].ID == id {
				return &roster[i], true
			}
		}
	}
	return nil, false
}
