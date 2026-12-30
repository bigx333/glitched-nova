package state

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestRetryCaptainWithoutAHub(t *testing.T) {
	for _, asked := range []bool{false, true} { // with a message to retry, and without
		s := NewAppState(BaseBackend{})
		captain := protocol.Thread{ID: "cap", Kind: protocol.ThreadKindCaptain, Status: protocol.ThreadStatusError, LastError: "out of credit"}
		s.UpsertThread(captain)
		s.ThreadErrors = map[string]string{"cap": "out of credit"}
		if asked {
			s.ActiveMessages = map[string][]protocol.Message{"cap": {{ID: "m", ThreadID: "cap", Role: protocol.RoleUser, Text: "Go"}}}
		}
		s.RetryCaptain(runNow, captain)
		th, _ := s.FindThread("cap")
		if last := s.Toasts[len(s.Toasts)-1]; th.Status != protocol.ThreadStatusError || last.Title != "Retry failed" || last.Body != ErrBackendUnavailable.Error() {
			t.Errorf("asked before: %v: the Captain is %q, the last notice %+v", asked, th.Status, last)
		}
		if th.LastError != "out of credit" || s.ThreadErrors["cap"] != "out of credit" {
			t.Errorf("asked before: %v: what had failed is forgotten: %q, %q", asked, th.LastError, s.ThreadErrors["cap"])
		}
	}
}
