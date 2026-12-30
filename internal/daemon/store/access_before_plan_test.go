package store

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// Plan mode ends with what the thread had before it, which only its machine
// knows, whatever an app shows at that moment.
func TestLeavingPlanGivesBackTheAccessBefore(t *testing.T) {
	const none, plan, ask, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	type modes = []protocol.PermissionMode
	for name, c := range map[string]struct {
		created  protocol.PermissionMode
		changes  modes
		guarded  bool
		defaults protocol.PermissionMode // now
		back     protocol.PermissionMode
	}{
		"asked for approval":         {created: ask, changes: modes{plan}, defaults: full, back: ask},
		"had full access":            {created: full, changes: modes{plan}, defaults: ask, back: full},
		"twice to plan":              {created: full, changes: modes{plan, plan}, back: full},
		"lowered by a turn":          {created: full, changes: modes{plan}, guarded: true, back: full},
		"followed the default":       {created: none, changes: modes{plan}, defaults: full, back: none},
		"which is plan now":          {created: none, changes: modes{plan}, defaults: plan, back: ask},
		"in plan by default":         {created: none, defaults: plan, back: ask},
		"was always in plan":         {created: plan, defaults: full, back: ask},
		"another app in between":     {created: full, changes: modes{plan, ask, plan}, back: ask},
		"another app ended it":       {created: full, changes: modes{plan, ask}, back: ask},
		"another app gave it access": {created: ask, changes: modes{plan, full}, back: full},
	} {
		st := openTestStore(t)
		if _, err := st.UpdatePreferences(t.Context(), []byte(`{"defaultPermissions":"`+string(c.defaults)+`"}`)); err != nil {
			t.Fatal(err)
		}
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", PermissionMode: c.created})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range c.changes {
			if _, err := st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode, KeepLowerAccess: c.guarded}); err != nil {
				t.Fatal(err)
			}
		}
		older := ask  // what an older machine would take
		for range 2 { // The second time, plan mode is over.
			if th, err = st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &older, LeavePlan: true}); err != nil || th.PermissionMode != c.back {
				t.Errorf("%s: it has %q, %v, want %q", name, th.PermissionMode, err, c.back)
			}
		}
	}
}
