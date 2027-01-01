package state

import (
	"errors"
	"log"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

type gitRead struct {
	hostID string // empty for a read waiting for the hub
	read   func()
}

// A machine coming back only helps reads for that machine. When the hub
// comes back, check them all. A failed read can put itself back on the list.
func (s *AppState) retryGitReads(hostID string) {
	if s.hubAway() {
		return
	}
	pending := s.gitReads
	s.gitReads = nil
	for _, r := range pending {
		if hostID == "" || r.hostID == hostID {
			r.read()
		} else {
			s.gitReads = append(s.gitReads, r)
		}
	}
}

// answerLost reports whether the connection broke, on either side of the hub.
func answerLost(err error) bool {
	rpc, remote := errors.AsType[*protocol.RPCError](err)
	return client.ConnectionLost(err) || remote && rpc.Code == protocol.ErrCodeOutcomeUnknown
}

// GitProblem tells the user what is known about a failed write. If the
// answer was lost, read the result on this hub once it can answer again.
// Only the read waits for the connection, never the write.
func (s *AppState) GitProblem(err error, action, failed string, read func()) (ToastKind, string, string) {
	// The lost reply can be on either side of the hub. If it was the
	// machine's reply, the app can still ask the hub to check the result.
	if !answerLost(err) {
		return ToastError, failed, err.Error()
	}
	log.Printf("nova: %s: %v", action, err)
	if errors.Is(err, client.ErrNotSent) {
		return ToastError, failed, "The connection was lost before the request was sent."
	}
	// A call can fail before the UI hears that the socket is down.
	link, ok := s.Backend.(interface{ CanSend() bool })
	if s.hubAway() || ok && !link.CanSend() {
		s.gitReads = append(s.gitReads, gitRead{read: read})
	} else {
		read()
	}
	return ToastWarning, "Connection lost", "The connection was lost. The " + action + " may have gone through."
}
