package server

import (
	"context"

	"glitched-nova/internal/protocol"
)

// mayStartCaptain keeps new Captains inside sandboxes that this hub manages. An
// empty hostID is this machine. except is a thread there that becomes the
// Captain. Captains that already run elsewhere are left alone.
func (s *Server) mayStartCaptain(ctx context.Context, hostID, except string) error {
	if !s.isRemoteHost(hostID) {
		if s.onManagedSandbox() {
			return nil // The hub that manages this sandbox has decided.
		}
	} else if s.managesSandbox(ctx, hostID) {
		return s.noCrewOn(ctx, hostID, except)
	}
	return refuse(protocol.ErrCodeForbidden, "A Captain can't run on %s. New Captains only run in a cloud or Docker sandbox that Nova manages. Choose a new or an existing sandbox instead.", s.machineName(ctx, hostID))
}
