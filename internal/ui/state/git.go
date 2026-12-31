package state

import (
	"errors"
	"log"

	"glitched-nova/internal/client"
)

// GitProblem tells the user what is known about a failed write. If the
// answer was lost, read the result on this hub once it can answer again.
// Only the read waits for the connection, never the write.
func (s *AppState) GitProblem(err error, action, failed string, read func()) (ToastKind, string, string) {
	if !errors.Is(err, client.ErrConnectionLost) && !errors.Is(err, client.ErrClientClosed) {
		return ToastError, failed, err.Error()
	}
	log.Printf("nova: %s: %v", action, err)
	if errors.Is(err, client.ErrNotSent) {
		return ToastError, failed, "The connection was lost before the request was sent."
	}
	// A call can fail before the UI hears that the socket is down.
	link, ok := s.Backend.(interface{ CanSend() bool })
	if s.hubAway() || ok && !link.CanSend() {
		s.gitReads = append(s.gitReads, read)
	} else {
		read()
	}
	return ToastWarning, "Connection lost", "The connection was lost. The " + action + " may have gone through."
}
