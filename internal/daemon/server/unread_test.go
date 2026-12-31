package server_test

import (
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// unread is the mark of a thread in the hub's list and on its own.
func (f *crewFixture) unread(t *testing.T, id string) int {
	t.Helper()
	th, err := f.app.ThreadGet(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	all, err := f.app.ThreadList(t.Context(), protocol.ThreadListParams{IncludeSubagent: true})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all.Threads, func(th protocol.Thread) bool { return th.ID == id })
	if i < 0 && th.Kind == protocol.ThreadKindThread && th.CaptainID == "" {
		t.Errorf("the list doesn't have %s", th.Title)
	}
	if i >= 0 && all.Threads[i].UnreadCount != th.UnreadCount {
		t.Errorf("the list says %d unread, the thread %d", all.Threads[i].UnreadCount, th.UnreadCount)
	}
	return th.UnreadCount
}

func (f *crewFixture) ask(t *testing.T, id string) {
	t.Helper()
	was, err := f.app.ThreadGet(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: id, Text: "And?", StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, func() bool {
		th, err := f.app.ThreadGet(t.Context(), id)
		return err == nil && !th.AtWork() && th.LastRunStartedAt != nil && (was.LastRunStartedAt == nil || th.LastRunStartedAt.After(*was.LastRunStartedAt)) &&
			(th.LastRunStatus == protocol.RunStatusCompleted || th.LastRunStatus == protocol.RunStatusFailed)
	}, "no answer")
}

func (f *crewFixture) markRead(t *testing.T, id string, unread bool) {
	t.Helper()
	if _, err := f.app.ThreadMarkRead(t.Context(), protocol.ThreadMarkReadParams{ID: id, Unread: unread}); err != nil {
		t.Fatal(err)
	}
}

// An answer is unread until the user opens the thread, also if its machine went
// to sleep meanwhile, and opening it doesn't wake that.
func TestAnAnswerIsUnreadUntilTheThreadIsOpened(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	host := f.spawn(t, crewParams("Painter")).HostID
	f.waitTold(t, "Painter")
	for name, th := range map[string]*protocol.Thread{"on the hub": f.plain(t, "", f.project.ID), "in a sandbox": f.plain(t, host, "")} {
		if n := f.unread(t, th.ID); n != 0 {
			t.Errorf("%s: %d unread before it ran", name, n)
		}
		f.ask(t, th.ID)
		if n := f.unread(t, th.ID); n != 1 {
			t.Errorf("%s: %d unread after the answer", name, n)
		}
		f.markRead(t, th.ID, false)
		if n := f.unread(t, th.ID); n != 0 {
			t.Errorf("%s: %d unread after it was opened", name, n)
		}
		f.ask(t, th.ID)
		if n := f.unread(t, th.ID); n != 1 {
			t.Errorf("%s: %d unread after a second answer", name, n)
		}
		if th.HostID != host {
			continue
		}
		f.sleepsByItself(t, host)
		starts := f.adapter.startCalls.Load()
		if n := f.unread(t, th.ID); n != 1 {
			t.Errorf("%s: %d unread once its machine sleeps", name, n)
		}
		f.markRead(t, th.ID, false)
		if n := f.unread(t, th.ID); n != 0 {
			t.Errorf("%s: %d unread after it was opened asleep", name, n)
		}
		f.markRead(t, th.ID, true)
		if n := f.unread(t, th.ID); n != 1 {
			t.Errorf("%s: %d unread after the user marked it", name, n)
		}
		f.markRead(t, th.ID, false)
		if n := f.adapter.startCalls.Load(); n != starts {
			t.Errorf("reading woke the machine %d times", n-starts)
		}
	}
}

// newHubWith is a hub without sandboxes, whose agent goes by script.
func newHubWith(t *testing.T, script provider.MockTurnScript) *crewFixture {
	t.Helper()
	hub := startTestServer(t, provider.NewMockAdapter(script))
	return &crewFixture{launchFixture: &launchFixture{hub: hub}, app: newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)}
}

func TestAFailureIsUnread(t *testing.T) {
	f := newHubWith(t, provider.MockTurnScript{Outcome: "failed", Error: "no fuel"})
	th := f.plain(t, "", "")
	f.ask(t, th.ID)
	if got, err := f.app.ThreadGet(t.Context(), th.ID); err != nil || got.LastRunStatus != protocol.RunStatusFailed || got.UnreadCount != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// Neither crew nor the turn that its report starts answer the user.
func TestCrewLeavesNoUnreadMark(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	eventually(t, 20*time.Second, func() bool {
		th, err := f.app.ThreadGet(t.Context(), f.captain.ID)
		return err == nil && !th.AtWork() && th.LastRunStatus == protocol.RunStatusCompleted
	}, "the report never started a turn of the Captain that ended")
	for name, id := range map[string]string{"the painter": painter.ID, "the Captain": f.captain.ID} {
		if n := f.unread(t, id); n != 0 {
			t.Errorf("%s has %d unread", name, n)
		}
	}
	f.ask(t, painter.ID)
	f.ask(t, f.captain.ID)
	if n := f.unread(t, painter.ID); n != 0 {
		t.Errorf("the painter has %d unread", n)
	}
	if n := f.unread(t, f.captain.ID); n != 1 {
		t.Errorf("the Captain has %d unread after an answer", n)
	}
}

// The app was closed while a sandbox worked and went to sleep: nobody has asked
// the hub for the thread since.
func TestAnAnswerWhileNoAppAsksIsUnread(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	host := f.spawn(t, crewParams("Painter")).HostID
	f.waitTold(t, "Painter")
	th := f.plain(t, host, "")
	if _, err := f.app.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: th.ID, Text: "Go", StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, func() bool {
		has, err := f.hub.Store().RemoteThreadCopies(t.Context(), []string{th.ID})
		return err == nil && has[th.ID].AnsweredAt != nil
	}, "the hub never heard of the answer")
	f.sleepsByItself(t, host)
	if n := f.unread(t, th.ID); n != 1 {
		t.Errorf("%d unread", n)
	}
}

// The user saw an answer and left, and another came before the hub heard so.
func TestALaterAnswerStaysUnread(t *testing.T) {
	f := newCrewFixture(t, 0)
	th := f.plain(t, "", f.project.ID)
	f.ask(t, th.ID)
	saw, err := f.app.ThreadGet(t.Context(), th.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.ask(t, th.ID)
	none := time.Unix(0, 0)
	for _, c := range []struct {
		at   *time.Time
		want int
	}{{&none, 1}, {saw.AnsweredAt, 1}, {nil, 0}} {
		if _, err := f.app.ThreadMarkRead(t.Context(), protocol.ThreadMarkReadParams{ID: th.ID, AnsweredAt: c.at}); err != nil {
			t.Fatal(err)
		}
		if n := f.unread(t, th.ID); n != c.want {
			t.Errorf("seen up to %v: %d unread, want %d", c.at, n, c.want)
		}
	}
}

// What a schedule starts leaves no mark, however it ends.
func TestAScheduledRunLeavesNoMark(t *testing.T) {
	for want, script := range map[protocol.RunStatus]provider.MockTurnScript{
		protocol.RunStatusCompleted: {TextChunks: []string{"Swept."}},
		protocol.RunStatusFailed:    {Outcome: "failed", Error: "no fuel"},
	} {
		f := newHubWith(t, script)
		th := f.plain(t, "", "")
		if _, err := f.hub.Engine().SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Sweep", StartedBy: protocol.RunByItself}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, func() bool {
			got, err := f.app.ThreadGet(t.Context(), th.ID)
			return err == nil && got.LastRunStatus == want
		}, "it never "+string(want))
		if n := f.unread(t, th.ID); n != 0 {
			t.Errorf("%s: %d unread", want, n)
		}
	}
}
