package panes_test

import (
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestSleepingDockerPanesWaitForWake(t *testing.T) {
	for _, kind := range []state.PaneKind{state.PaneFiles, state.PaneFile, state.PaneDiffs} {
		t.Run(string(kind), func(t *testing.T) {
			var reads, wakes atomic.Int32
			st := state.NewAppState(&answersBackend{answer: func(method string, params any) (any, error) {
				switch method {
				case protocol.MethodHostConnect:
					wakes.Add(1)
					return protocol.Host{ID: params.(protocol.IDParams).ID, Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline,
						Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "running"}}, nil
				case protocol.MethodFSRead, protocol.MethodFSList, protocol.MethodGitDiff:
					reads.Add(1)
				}
				return struct{}{}, nil
			}})
			// The sandbox list may report sleep before the host does.
			st.UpsertSandbox(protocol.SandboxInstance{ID: "box", HostID: "docker", ProviderID: protocol.SandboxProviderDocker, State: "stopped"})
			st.UpsertThread(protocol.Thread{ID: "chat", HostID: "docker", WorktreePath: "/w"})
			mgr := panes.NewManager()
			t.Cleanup(mgr.Close)
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, "chat", state.PaneTab{ID: "tab", Kind: kind, Path: "a.txt"}, "leaf", true)
			}, 900, 700)
			t.Cleanup(tt.Close)
			tt.Frame()
			if reads.Load() != 0 || wakes.Load() != 0 || !tt.HasText("Wake") || (!tt.HasText("Machine is sleeping") && !tt.HasText("Sleeping")) {
				t.Fatalf("sleeping: reads %d, wakes %d, texts %q", reads.Load(), wakes.Load(), tt.Texts())
			}
			if err := tt.Click("Wake"); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, tt, "read after wake", func() bool { return reads.Load() != 0 })
			if wakes.Load() != 1 || tt.HasText("Wake") {
				t.Fatalf("wakes %d, texts %q", wakes.Load(), tt.Texts())
			}
		})
	}
}
