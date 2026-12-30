package server

import (
	"context"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// methodProjectCloneAddress asks a machine for the cloneAddress of its project.
// Agents may not call it.
const methodProjectCloneAddress = "project.cloneAddress"

// cloneAddress returns what git clones p from, with the login that the address
// may have. It is only for git: a project's own fields never have one.
func (s *Server) cloneAddress(ctx context.Context, p protocol.Project) string {
	if hostID := s.resolveProjectHost(ctx, p.ID); hostID != "" {
		there := protocol.ProjectCloneURL(p) // For an older novad, which has no such method.
		_ = s.proxyTypedRPC(ctx, hostID, methodProjectCloneAddress, protocol.IDParams{ID: p.ID}, &there)
		return there
	}
	saved, _ := s.store.ProjectCloneAddress(ctx, p.ID)
	if p.RootPath != "" && s.git != nil && !s.isRemoteHost(p.HostID) {
		// Its folder has the login, if there is one, for the same repository.
		origin, _ := s.git.RunText(ctx, p.RootPath, git.PriorityInteractive, nil, "config", "--get", "remote.origin.url")
		if bare := protocol.WithoutLogin(origin); bare != origin && bare == protocol.WithoutLogin(saved) {
			return origin
		}
	}
	return saved
}
