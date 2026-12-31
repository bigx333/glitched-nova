package workspace

import (
	"os"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestPortsLeaveOutNova(t *testing.T) {
	got := markWorkspacePorts([]protocol.ListeningPort{
		{Port: 1, PID: 10, Command: "novad"}, {Port: 2, PID: 11, Command: "nova"},
		{Port: 3, PID: os.Getpid(), Command: "x"}, {Port: 4, PID: 12, Command: "node"}, {Port: 5},
	}, nil, nil, "", nil)
	if len(got) != 2 || got[0].Port != 4 || got[1].Port != 5 {
		t.Errorf("listed %+v", got)
	}
}
