package store

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// A thread that names no access has the default, also for a change that keeps a
// lower one: the user may have switched it to the default just before.
func TestAChangeKeepsALowerDefaultAccess(t *testing.T) {
	const plan, edits, full = protocol.PermissionPlan, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for _, c := range []struct{ byDefault, asked, want protocol.PermissionMode }{
		{plan, edits, ""}, {plan, plan, plan}, {"", edits, ""}, {full, edits, edits},
	} {
		st := openTestStore(t)
		if _, err := st.UpdatePreferences(t.Context(), []byte(`{"defaultPermissions":"`+string(c.byDefault)+`"}`)); err != nil {
			t.Fatal(err)
		}
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", PermissionMode: full})
		if err != nil {
			t.Fatal(err)
		}
		inherit := protocol.PermissionMode("")
		if _, err := st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &inherit}); err != nil {
			t.Fatal(err)
		}
		got, err := st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &c.asked, KeepLowerAccess: true})
		if err != nil || got.PermissionMode != c.want {
			t.Errorf("default %q, changed to %q: it has %q, %v", c.byDefault, c.asked, got.PermissionMode, err)
		}

		d, err := st.CreateSubagentDraft(t.Context(), protocol.ThreadCreateParams{Title: "D", ParentThreadID: th.ID, InitialPrompt: "ship"})
		if err != nil {
			t.Fatal(err)
		}
		d.PermissionMode = c.asked
		if d, err = st.ReviseSubagentDraft(t.Context(), d, "ship"); err != nil || d.PermissionMode != c.want {
			t.Errorf("default %q, draft revised to %q: it has %q, %v", c.byDefault, c.asked, d.PermissionMode, err)
		}
	}
}
