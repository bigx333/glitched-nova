package store

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// The hub remembers what a thread had before plan mode, for every app, until
// something else is chosen.
func TestPlanModeRemembersTheAccessBefore(t *testing.T) {
	const none, plan, ask, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for name, c := range map[string]struct {
		created  protocol.PermissionMode
		changes  []protocol.PermissionMode
		guarded  bool
		defaults protocol.PermissionMode // now
		back     protocol.PermissionMode
	}{
		"asked for approval":   {created: ask, changes: []protocol.PermissionMode{plan}, defaults: full, back: ask},
		"had full access":      {created: full, changes: []protocol.PermissionMode{plan}, defaults: ask, back: full},
		"twice to plan":        {created: full, changes: []protocol.PermissionMode{plan, plan}, back: full},
		"lowered by a turn":    {created: full, changes: []protocol.PermissionMode{plan}, guarded: true, back: full},
		"followed the default": {created: none, changes: []protocol.PermissionMode{plan}, defaults: full, back: none},
		"which is plan now":    {created: none, changes: []protocol.PermissionMode{plan}, defaults: plan, back: ask},
		"was always in plan":   {created: plan, defaults: full, back: ask},
		"another in between":   {created: full, changes: []protocol.PermissionMode{plan, ask, plan}, back: ask},
	} {
		st := openTestStore(t)
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", PermissionMode: c.created})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range c.changes {
			if _, err := st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode, KeepLowerAccess: c.guarded}); err != nil {
				t.Fatal(err)
			}
		}
		if th, err = st.GetThread(t.Context(), th.ID); err != nil || th.PermissionMode != plan {
			t.Fatalf("%s: it has %q, %v", name, th.PermissionMode, err)
		}
		back := th.AccessAfterPlan(c.defaults)
		if back != c.back {
			t.Errorf("%s: it gets %q back, want %q", name, back, c.back)
		}
		if th, err = st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &back}); err != nil || th.PermissionMode != back || th.AccessBeforePlan != "" {
			t.Errorf("%s: after plan mode it has %q and remembers %q, %v", name, th.PermissionMode, th.AccessBeforePlan, err)
		}
	}
}
