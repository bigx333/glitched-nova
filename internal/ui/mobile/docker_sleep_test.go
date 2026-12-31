package mobile

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestPhoneSleepingDocker(t *testing.T) {
	for _, page := range []string{"Chat", "Files", "Diffs"} {
		t.Run(page, func(t *testing.T) {
			hub, st, sh, tt := diffsPhone(t)
			st.UpsertHost(protocol.Host{ID: "h-1", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped, Enabled: true,
				Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "stopped"}})
			st.ActiveMessages["th-1"] = []protocol.Message{{ID: "m", ThreadID: "th-1", Role: user, Status: "complete", Text: "Saved report", CreatedAt: time.Now()}}
			sh.openThread(st, "th-1")
			advanceFrames(tt, 200*time.Millisecond)
			label := "Wake"
			switch page {
			case "Chat":
				label = "Wake machine"
				wantTexts(t, tt, "Saved report", "Asleep, showing saved messages")
			case "Files":
				sh.openFiles("th-1")
				advanceFrames(tt, 200*time.Millisecond)
				wantTexts(t, tt, "Machine is sleeping")
			case "Diffs":
				sh.openDiffs(st, "th-1", "")
				advanceFrames(tt, 200*time.Millisecond)
				wantTexts(t, tt, "The thread's machine: Sleeping")
			}
			press(t, tt, label)
			hub.mu.Lock()
			defer hub.mu.Unlock()
			var wakes int
			for _, c := range hub.rpcCalls {
				switch c.Method {
				case protocol.MethodHostConnect:
					wakes++
				case protocol.MethodFSList, protocol.MethodGitBranches, protocol.MethodThreadChildren:
					t.Errorf("unexpected live read %s", c.Method)
				}
			}
			if wakes != 1 || hub.listMessagesCalls != 0 || len(hub.asked) != 0 {
				t.Fatalf("wakes %d, history %d, diffs %v", wakes, hub.listMessagesCalls, hub.asked)
			}
		})
	}
}
