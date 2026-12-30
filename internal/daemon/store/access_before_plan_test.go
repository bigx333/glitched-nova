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
	now := func(st *Store, id string) protocol.Thread {
		th, err := st.GetThread(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	for name, c := range map[string]struct {
		kind     protocol.ThreadKind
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
		"a Captain":                  {kind: protocol.ThreadKindCaptain, created: full, changes: modes{plan}, defaults: full, back: ask},
		"a Captain by default":       {kind: protocol.ThreadKindCaptain, created: none, changes: modes{plan}, defaults: full, back: ask},
		"was always in plan":         {created: plan, defaults: full, back: ask},
		"another app in between":     {created: full, changes: modes{plan, ask, plan}, back: ask},
		"another app ended it":       {created: full, changes: modes{plan, ask}, back: ask},
		"another app gave it access": {created: ask, changes: modes{plan, full}, back: full},
	} {
		st := openTestStore(t)
		if _, err := st.UpdatePreferences(t.Context(), []byte(`{"defaultPermissions":"`+string(c.defaults)+`"}`)); err != nil {
			t.Fatal(err)
		}
		project, err := st.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", Kind: c.kind, ProjectID: project.ID, PermissionMode: c.created})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range c.changes {
			if _, err := st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode, KeepLowerAccess: c.guarded}); err != nil {
				t.Fatal(err)
			}
		}
		older := ask // what an older machine would take
		entry := now(st, th.ID).PlanEntry
		for range 2 { // The second time, plan mode is over.
			if th, err = st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &older, LeavePlan: &entry}); err != nil || th.PermissionMode != c.back {
				t.Errorf("%s: it has %q, %v, want %q", name, th.PermissionMode, err, c.back)
			}
		}
	}
}

// A request that was under way while another app ended plan mode and began it
// again is not about that.
func TestLeavingAnEarlierPlanChangesNothing(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	for _, created := range []protocol.PermissionMode{full, plan} {
		st := openTestStore(t)
		th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", PermissionMode: created})
		if err != nil {
			t.Fatal(err)
		}
		set := func(p protocol.ThreadUpdateParams) {
			t.Helper()
			p.ID = th.ID
			if th, err = st.UpdateThread(t.Context(), p); err != nil {
				t.Fatal(err)
			}
		}
		to := func(mode protocol.PermissionMode) {
			t.Helper()
			set(protocol.ThreadUpdateParams{PermissionMode: &mode})
		}
		to(plan)
		earlier := th.PlanEntry
		to(full)
		to(plan)
		latest := th.PlanEntry
		if set(protocol.ThreadUpdateParams{LeavePlan: &earlier}); th.PermissionMode != plan || th.PlanEntry != latest {
			t.Errorf("created in %q: a late request left %q, %q", created, th.PermissionMode, th.PlanEntry)
		}
		if set(protocol.ThreadUpdateParams{LeavePlan: &latest}); th.PermissionMode != full || th.PlanEntry != "" {
			t.Errorf("created in %q: it has %q, %q", created, th.PermissionMode, th.PlanEntry)
		}
	}
}

// A thread says what its machine takes a blank access for, today.
func TestThreadsSayTheDefaultAccess(t *testing.T) {
	st := openTestStore(t)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		patch string
		want  protocol.PermissionMode
	}{{"", protocol.PermissionSupervised}, {`{"defaultPermissions":"full_access"}`, protocol.PermissionFullAccess}, {`{"defaultPermissions":""}`, protocol.PermissionSupervised}} {
		if _, err := st.UpdatePreferences(t.Context(), []byte(c.patch)); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetThread(t.Context(), th.ID)
		list, lerr := st.ListThreads(t.Context(), protocol.ThreadListParams{})
		if err != nil || lerr != nil || got.DefaultAccess != c.want || got.PermissionMode != "" || len(list.Threads) != 1 || list.Threads[0].DefaultAccess != c.want {
			t.Errorf("%s: %q, %v; listed %+v, %v", c.patch, got.DefaultAccess, err, list.Threads, lerr)
		}
	}
}

// The app names the plan mode that it begins. A second one that comes too late
// to begin it can't end it either, and nothing more than Supervised comes back
// without the right name.
func TestOnlyWhoBeganPlanNamesIt(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	st := openTestStore(t)
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", PermissionMode: full})
	if err != nil {
		t.Fatal(err)
	}
	mode, theirs, mine, blank, whole := plan, "theirs", "mine", "", "full_access theirs"
	for _, c := range []struct {
		p     protocol.ThreadUpdateParams
		mode  protocol.PermissionMode
		entry string
	}{
		{protocol.ThreadUpdateParams{PermissionMode: &mode, PlanEntry: &theirs}, plan, theirs},
		{protocol.ThreadUpdateParams{PermissionMode: &mode, PlanEntry: &mine}, plan, theirs},
		{protocol.ThreadUpdateParams{LeavePlan: &mine}, plan, theirs},
		{protocol.ThreadUpdateParams{LeavePlan: &blank}, plan, theirs},
		{protocol.ThreadUpdateParams{LeavePlan: &whole}, plan, theirs},
		{protocol.ThreadUpdateParams{LeavePlan: &theirs}, full, ""},
	} {
		c.p.ID = th.ID
		if th, err = st.UpdateThread(t.Context(), c.p); err != nil || th.PermissionMode != c.mode || th.PlanEntry != c.entry {
			t.Errorf("%+v: %q, entry %q, %v", c.p, th.PermissionMode, th.PlanEntry, err)
		}
	}
	// A blank name still gets an ID, so that a blank request can't match it.
	if th, err = st.UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode, PlanEntry: &blank}); err != nil || th.PlanEntry == "" {
		t.Errorf("entry %q, %v", th.PlanEntry, err)
	}
}
