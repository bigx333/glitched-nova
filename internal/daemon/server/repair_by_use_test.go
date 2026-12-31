package server_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// novad on a machine has ended, and the hub hasn't noticed yet. Connect starts it.
func TestConnectRepairsADeadNovad(t *testing.T) {
	d := newDeadBox(t, false)
	before := d.box.bootstraps()
	d.disconnect()
	d.revive()
	if _, err := d.cli.HostConnect(t.Context(), d.hostID); err != nil || d.box.bootstraps() != before+1 {
		t.Errorf("%v, set up %d times", err, d.box.bootstraps()-before)
	}
	if h := d.row(); h.Status != protocol.HostStatusOnline || h.LastError != "" || d.box.startCalls.Load() != d.starts {
		t.Errorf("%s, %q, woken %d times", h.Status, h.LastError, d.box.startCalls.Load()-d.starts)
	}
}

// Opening a chat there, or a new one, starts the repair, and says so meanwhile. What
// the apps read by themselves doesn't.
func TestReadingRepairsADeadNovad(t *testing.T) {
	for name, tc := range map[string]struct {
		use     func(d *deadBox, thread string) error
		repairs bool
	}{
		"its chat": {func(d *deadBox, thread string) error {
			_, err := d.cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: thread, Limit: 50})
			return err
		}, true},
		"a new thread": {func(d *deadBox, _ string) error {
			_, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "new", ProviderID: "mock", ModelID: "mock-sonnet"})
			return err
		}, true},
		"its files": {func(d *deadBox, thread string) error {
			_, err := d.cli.GitStatus(t.Context(), protocol.GitStatusParams{ThreadID: thread})
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := &deadBox{tokenHub: newTokenHub(t)}
			th, err := d.cli.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: d.hostID, WorktreeMode: "scratch", Title: "old", ProviderID: "mock", ModelID: "mock-sonnet"})
			if err != nil {
				t.Fatal(err)
			}
			d.disconnect()
			d.die()
			d.revive()
			before := d.box.bootstraps()
			for range 3 { // An open chat asks again and again.
				err = tc.use(d, th.ID)
				if tc.repairs && err != nil && !strings.Contains(err.Error(), "isn't answering") {
					t.Errorf("it says %v", err)
				}
			}
			if !tc.repairs {
				if err == nil || d.box.bootstraps() != before {
					t.Errorf("%v, set up %d times", err, d.box.bootstraps()-before)
				}
				return
			}
			waitUntil(t, "the repair", func() bool { return d.row().Status == protocol.HostStatusOnline })
			if err := tc.use(d, th.ID); err != nil || d.box.bootstraps() != before+1 {
				t.Errorf("after the repair: %v, set up %d times", err, d.box.bootstraps()-before)
			}
		})
	}
}

// revive has the next novad that is launched take the port.
func (d *deadBox) revive() {
	d.box.onLaunch(func(run func()) { d.box.answers.Delete(askPort); run() })
}
