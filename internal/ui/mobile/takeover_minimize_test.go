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
	sh.MessagesLoaded[th.ID] = true
	tt := newPhoneTester(st, sh)
	sh.openThread(st, th.ID)
	tt.Frame()

	tapByLabel(t, tt, "50% traffic")
	tapByLabel(t, tt, "Minimize")
	tt.Frame()
	if tt.HasText("50% traffic") || !tt.HasText("1/1") || !tt.HasText("Approve canary rollout") {
		t.Fatalf("expected minimized bar; texts=%q", tt.Texts())
	}

	st.ActiveRequests[th.ID] = append(st.ActiveRequests[th.ID], clarify("req-m2", "Confirm alert channel"))
	tt.Frame()
	if tt.HasText("50% traffic") || !tt.HasText("1/2") {
		t.Fatalf("expected bar to show 1/2 and stay minimized; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Expand")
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
	tt.Frame()
	st.ActiveRequests[th.ID] = append(st.ActiveRequests[th.ID], clarify("req-m3", "Third ask"))
	tt.Frame()
	if !tt.HasText("10% traffic") || !tt.HasText("Third ask") {
		t.Fatalf("expected next request expanded after reset; texts=%q", tt.Texts())
	}
}
