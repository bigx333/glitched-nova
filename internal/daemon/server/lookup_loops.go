package server

import (
	"context"
	"slices"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

// maxSameLookups is how many equal lookups may run at once if they don't say
// which hubs they passed. More are taken for one that goes in circles through
// a hub of an older version.
const maxSameLookups = 16

// withRequestVia adds this hub to those that the request passed. The returned
// function is called once the request is answered.
func (s *Server) withRequestVia(ctx context.Context, req protocol.Request) (context.Context, func()) {
	via, done := req.Via, func() {}
	switch req.Method {
	case protocol.MethodThreadGet, protocol.MethodProjectGet, protocol.MethodRequestGet, protocol.MethodArtifactGet:
		if len(via) > 0 {
			break
		}
		key := req.Method + string(req.Params)
		s.lookupsMu.Lock()
		s.lookups[key]++
		if s.lookups[key] > maxSameLookups {
			via = []string{s.hostID}
		}
		s.lookupsMu.Unlock()
		done = func() {
			s.lookupsMu.Lock()
			defer s.lookupsMu.Unlock()
			if s.lookups[key]--; s.lookups[key] == 0 {
				delete(s.lookups, key)
			}
		}
	}
	return client.WithVia(ctx, append(slices.Clone(via), s.hostID)), done
}

// notAskedYet returns the hosts that the request didn't pass yet, and none if
// it was here before: then this hub is asking the others already.
func (s *Server) notAskedYet(ctx context.Context, all []protocol.Host) []protocol.Host {
	via := client.Via(ctx)
	if len(via) > 0 && slices.Contains(via[:len(via)-1], s.hostID) {
		return nil
	}
	return slices.DeleteFunc(all, func(h protocol.Host) bool { return slices.Contains(via, h.ID) })
}
