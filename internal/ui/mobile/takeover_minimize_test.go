package mobile

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestMobileNeedsYouMinimizeRestoreAndReset(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	th := protocol.Thread{
		ID:        "thr-mob-min",
		Kind:      protocol.ThreadKindThread,
		Title:     "Minimize thread",
		Status:    protocol.ThreadStatusWaiting,
		CreatedAt: now,
		UpdatedAt: now,
	}
	st.Threads = append(st.Threads, th)
	clarify := func(id, title string) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{
			ID: id, ThreadID: th.ID, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
			Title: title, CreatedAt: now,
			Questions: []protocol.ClarifyQuestion{{
				ID: "q", AllowOther: true,
				Options: []protocol.ClarifyOption{{ID: "p10", Label: "10% traffic"}, {ID: "p50", Label: "50% traffic"}},
			}},
		}
	}
	st.ActiveRequests[th.ID] = []protocol.RuntimeRequest{clarify("req-m1", "Approve canary rollout")}

	sh := NewShell()
	messagesLoaded(st, sh, th.ID)
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, th.ID)
	tt.Frame()

	tapByLabel(t, tt, "50% traffic")
	tapByLabel(t, tt, "Minimize")
	tt.Frame()
	if tt.HasText("50% traffic") || !tt.HasText("1/1") || !tt.HasText("Approve canary rollout") {
		t.Fatalf("expected minimized bar; texts=%q", tt.Texts())
	}

	st.ActiveRequests[th.ID] = append(st.ActiveRequests[th.ID], clarify("req-m2", "Confirm alert channel"))
	st.Notify()
	tt.Frame()
	if tt.HasText("50% traffic") || !tt.HasText("1/2") {
		t.Fatalf("expected bar to show 1/2 and stay minimized; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Expand")
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Confirm")
	be.mu.Lock()
	resolved := append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 1 || resolved[0].ID != "req-m1" || len(resolved[0].Resolution.Answers["q"]) != 1 ||
		resolved[0].Resolution.Answers["q"][0] != "p50" {
		t.Fatalf("expected req-m1 confirmed with preserved p50, got %+v", resolved)
	}

	// Resolve everything while minimized: the next request opens expanded.
	tapByLabel(t, tt, "Minimize")
	for i := range st.ActiveRequests[th.ID] {
		st.ActiveRequests[th.ID][i].Status = protocol.RequestStatusResolved
	}
	st.Notify()
	tt.Frame()
	st.ActiveRequests[th.ID] = append(st.ActiveRequests[th.ID], clarify("req-m3", "Third ask"))
	st.Notify()
	tt.Frame()
	if !tt.HasText("10% traffic") || !tt.HasText("Third ask") {
		t.Fatalf("expected next request expanded after reset; texts=%q", tt.Texts())
	}
}

func TestMobileNeedsYouMinimizeResetsWhileViewingAnotherThread(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	th1 := protocol.Thread{
		ID: "thr-mob-1", Kind: protocol.ThreadKindThread, Title: "Thread one",
		Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now,
	}
	th2 := protocol.Thread{
		ID: "thr-mob-2", Kind: protocol.ThreadKindThread, Title: "Thread two",
		Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now,
	}
	st.Threads = append(st.Threads, th1, th2)
	clarify := func(id, title string) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{
			ID: id, ThreadID: th1.ID, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending,
			Title: title, CreatedAt: now,
			Questions: []protocol.ClarifyQuestion{{
				ID: "q", Options: []protocol.ClarifyOption{{ID: "opt1", Label: "Option A"}},
			}},
		}
	}
	st.ActiveRequests[th1.ID] = []protocol.RuntimeRequest{clarify("req-1", "First ask")}

	sh := NewShell()
	messagesLoaded(st, sh, th1.ID)
	messagesLoaded(st, sh, th2.ID)
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, th1.ID)
	tt.Frame()
	tapByLabel(t, tt, "Minimize")
	tt.Frame()
	if !sh.TakeoverMinimized[th1.ID] {
		t.Fatal("expected th1 takeover to be minimized")
	}

	// Switch to another thread, resolve th1's request off-screen, then add a new request.
	sh.openThread(st, th2.ID)
	st.ActiveRequests[th1.ID][0].Status = protocol.RequestStatusResolved
	st.Notify()
	tt.Frame()
	if sh.TakeoverMinimized[th1.ID] {
		t.Fatal("expected stale minimized state for th1 to be pruned when no pending requests remain")
	}

	st.ActiveRequests[th1.ID] = append(st.ActiveRequests[th1.ID], clarify("req-2", "Second ask"))
	st.Notify()
	sh.openThread(st, th1.ID)
	tt.Frame()
	if !tt.HasText("Option A") || !tt.HasText("Second ask") {
		t.Fatalf("expected subsequent request on th1 to open expanded; texts=%q", tt.Texts())
	}
}
