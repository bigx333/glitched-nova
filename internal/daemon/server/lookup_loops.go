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
// function is called when the request is done.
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
	route := client.Route{Passed: append(slices.Clone(via), s.hostID), Search: protocol.SearchesHosts(req.Method)}
	return client.WithRoute(ctx, route), done
}

// knownRoute returns the host that has id, or that knows the way to it. Hubs
// that search at the same time can each remember the other one, so for a host
// that the request passed the search is left to find a better way. It doesn't
// connect to hosts, so one that isn't connected is used as it is.
func (s *Server) knownRoute(ctx context.Context, routes map[string]string, id string) string {
	if s.searchedBefore(ctx) {
		return ""
	}
	s.remoteIndexMu.RLock()
	hostID := routes[id]
	s.remoteIndexMu.RUnlock()
	r := client.RouteOf(ctx)
	if slices.Contains(r.Passed, hostID) && (r.Search || s.hosts.ConnectedPeerClient(hostID) != nil) {
		return ""
	}
	return hostID
}

// searchedBefore says whether a search was at this hub before, which is still
// asking the others then.
func (s *Server) searchedBefore(ctx context.Context) bool {
	r := client.RouteOf(ctx)
	return r.Search && slices.Contains(r.Passed[:len(r.Passed)-1], s.hostID)
}

// notAskedYet returns the hosts to ask. A search doesn't go back to one that it
// passed. Other requests may need something of it, but it comes last.
func (s *Server) notAskedYet(ctx context.Context, all []protocol.Host) []protocol.Host {
	if s.searchedBefore(ctx) {
		return nil
	}
	r := client.RouteOf(ctx)
	var first, passed []protocol.Host
	for _, h := range all {
		if slices.Contains(r.Passed, h.ID) {
			passed = append(passed, h)
		} else {
			first = append(first, h)
		}
	}
	if r.Search {
		return first
	}
	return append(first, passed...)
}
