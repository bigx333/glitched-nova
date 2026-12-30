package mobile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// automationHub keeps automations and their runs, as the hub does.
type automationHub struct {
	*mockMobileBackend
	fail  error
	calls []string
	made  []protocol.AutomationCreateParams
	saved []protocol.AutomationUpdateParams
	runs  []protocol.AutomationRun
}

func (h *automationHub) Call(ctx context.Context, method string, params, result any) error {
	if !strings.HasPrefix(method, "automation.") {
		return h.mockMobileBackend.Call(ctx, method, params, result)
	}
	h.calls = append(h.calls, method)
	if h.fail != nil {
		return h.fail
	}
	switch p := params.(type) {
	case protocol.AutomationCreateParams:
		h.made = append(h.made, p)
		return copyJSON(protocol.Automation{ID: "made", Name: p.Name, Prompt: p.Prompt, CronExpr: p.CronExpr, Enabled: p.Enabled, ProjectID: p.ProjectID}, result)
	case protocol.AutomationUpdateParams:
		h.saved = append(h.saved, p)
	case protocol.AutomationRunsParams:
		return copyJSON(protocol.AutomationRunsResult{Runs: h.runs}, result)
	}
	if method == protocol.MethodAutomationTrigger {
		return copyJSON(protocol.AutomationRun{ID: "now", Status: protocol.AutomationRunRunning, Trigger: "manual", StartedAt: time.Unix(1_000_000, 0)}, result)
	}
	return nil
}

func phoneAutomations(now time.Time) []protocol.Automation {
	last, next := now.Add(-2*time.Hour-time.Minute), now.Add(3*time.Hour+time.Minute)
	return []protocol.Automation{
		{ID: "a1", Name: "Daily PR Digest", Description: "Summarize what is open.", Prompt: "Review all open pull requests.", CronExpr: "0 9 * * 1-5", ProjectID: "p1", Enabled: true, LastRunAt: &last, LastRunStatus: "failed", NextRunAt: &next},
		{ID: "a2", Name: "Dependency Audit", Prompt: "Look for old packages.", CronExpr: "0 10 * * 1", ProjectID: "p2"},
	}
}

// automationPhone is a narrow phone on the Automations page.
func automationPhone(t *testing.T) (*automationHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	now := time.Unix(1_000_000, 0) // the Tester's
	hub := &automationHub{mockMobileBackend: &mockMobileBackend{}, runs: []protocol.AutomationRun{
		{ID: "r2", AutomationID: "a1", ThreadID: "th-1", Trigger: "manual", Status: protocol.AutomationRunRunning, StartedAt: now.Add(-time.Minute)},
		{ID: "r1", AutomationID: "a1", Trigger: "schedule", Status: protocol.AutomationRunFailed, Error: "no such model", StartedAt: now.Add(-2 * time.Hour)},
	}}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	st.Projects = []protocol.Project{{ID: "p1", Name: "Nova"}, {ID: "p2", Name: "Site"}}
	st.Automations = phoneAutomations(now)
	sh := NewShell()
	sh.openPage(automationsPage, "")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 1500)
	advanceFrames(tt, 100*time.Millisecond)
	return hub, st, sh, tt
}

func TestPhoneAutomationsList(t *testing.T) {
	_, st, sh, tt := automationPhone(t)
	wantTexts(t, tt, "Daily PR Digest", "0 9 * * 1-5 · Nova", "Last run failed 2h ago · next in 3h", "Dependency Audit", "Never run · paused")
	perHub(sh, newAutomationsUI).StatusFilter.Set(2)
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "0 10 * * 1 · Site")
	wantNoTexts(t, tt, "0 9 * * 1-5 · Nova")
	perHub(sh, newAutomationsUI).Search.Set("zebra")
	advanceFrames(tt, 100*time.Millisecond)
	press(t, tt, "Show all automations")
	wantTexts(t, tt, "0 9 * * 1-5 · Nova")

	st.Automations = []protocol.Automation{}
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "No automations yet", "Starter templates")
	st.Automations = nil
	st.Touch(state.DomainData)
	tt.Frame()
	wantTexts(t, tt, "Loading automations…")
	wantNoTexts(t, tt, "No automations yet")
}

func TestPhoneAutomationAndItsRuns(t *testing.T) {
	hub, st, sh, tt := automationPhone(t)
	sh.openPage(automationsPage, "a1")
	advanceFrames(tt, 100*time.Millisecond)
	wantTexts(t, tt, "Review all open pull requests.", "Nova", "running", "failed", "no such model")

	press(t, tt, "Cancel run")
	press(t, tt, "Run now")
	if !slices.Contains(hub.calls, protocol.MethodAutomationCancelRun) || !slices.Contains(hub.calls, protocol.MethodAutomationTrigger) {
		t.Fatalf("calls %q", hub.calls)
	}

	press(t, tt, "Schedule enabled")
	if st.Automations[0].Enabled {
		t.Fatal("still on")
	}
	wantTexts(t, tt, "Paused")
	hub.fail = errors.New("the hub says no")
	press(t, tt, "Schedule enabled")
	if st.Automations[0].Enabled {
		t.Fatal("on, though the hub refused")
	}
	perHub(sh, newAutomationsUI).FetchRuns(st, "a1", true)
	tt.Frame()
	wantTexts(t, tt, "Couldn't load the runs. the hub says no")
	hub.fail = nil

	press(t, tt, "Delete automation")
	if len(st.Automations) != 2 {
		t.Fatal("deleted without a question")
	}
	press(t, tt, "Delete")
	if len(st.Automations) != 1 || sh.Page != (PageRef{Key: automationsPage}) {
		t.Fatalf("%d left, on %+v", len(st.Automations), sh.Page)
	}
}

func TestPhoneAutomationForm(t *testing.T) {
	hub, st, sh, tt := automationPhone(t)
	as := perHub(sh, newAutomationsUI)
	press(t, tt, "New automation")
	as.DraftName.Set("Nightly")
	tt.Frame()
	// Closed and opened again, it has what was written.
	as.form.Set(false)
	advanceFrames(tt, time.Second)
	press(t, tt, "New automation")
	if as.DraftName.Peek() != "Nightly" {
		t.Fatalf("the draft is %q", as.DraftName.Peek())
	}
	press(t, tt, "Presets Hourly")
	press(t, tt, "Project Site")
	hub.fail = errors.New("bad cron")
	press(t, tt, "Create automation")
	if !as.form.Peek() {
		t.Fatal("the form closed, though nothing was saved")
	}
	wantTexts(t, tt, "Not saved. bad cron")
	hub.fail = nil
	press(t, tt, "Create automation")
	if len(hub.made) != 1 || hub.made[0].CronExpr != "0 * * * *" || hub.made[0].ProjectID != "p2" {
		t.Fatalf("made %+v", hub.made)
	}
	if as.form.Peek() || sh.Page.ID != "made" {
		t.Fatalf("the form is open: %v, on %+v", as.form.Peek(), sh.Page)
	}

	// A refused change stays in the form and not in the list.
	sh.openPage(automationsPage, "a1")
	advanceFrames(tt, 100*time.Millisecond)
	press(t, tt, "Edit")
	as.DraftName.Set("Renamed")
	tt.Frame()
	hub.fail = errors.New("no")
	press(t, tt, "Save automation")
	if a := findAutomation(st, "a1"); a.Name != "Daily PR Digest" || !as.Modified() {
		t.Fatalf("the list says %q, unsaved %v", a.Name, as.Modified())
	}
	hub.fail = nil
	press(t, tt, "Save automation")
	if a := findAutomation(st, "a1"); a.Name != "Renamed" || as.form.Peek() || len(hub.saved) != 1 {
		t.Fatalf("the list says %q, saved %d", a.Name, len(hub.saved))
	}

	// Another one asks about what is half written.
	press(t, tt, "Edit")
	as.DraftPrompt.Set("half")
	as.openForm(st, "a2")
	if st.Modal == nil || as.EditingID.Peek() != "a1" {
		t.Fatalf("left without a question, for %q", as.EditingID.Peek())
	}
}

// What was half written for one hub is neither shown on nor sent to the next.
func TestPhoneAutomationsOnAnotherHub(t *testing.T) {
	hub, st, sh, tt := automationPhone(t)
	as := perHub(sh, newAutomationsUI)
	press(t, tt, "New automation")
	as.DraftName.Set("Nightly")
	as.DraftPrompt.Set("Only for the first hub")
	as.Search.Set("digest")
	st.ResetForHubSwitch()
	st.Projects = []protocol.Project{{ID: "other", Name: "Other"}}
	st.Automations = []protocol.Automation{}
	st.Touch(state.DomainData)
	advanceFrames(tt, time.Second)
	as = perHub(sh, newAutomationsUI)
	if as.form.Peek() || as.Search.Peek() != "" {
		t.Fatalf("the form is open: %v, the search is %q", as.form.Peek(), as.Search.Peek())
	}
	as.openForm(st, "new")
	tt.Frame()
	if st.Modal != nil || as.DraftName.Peek() != "" || as.DraftPrompt.Peek() != "" || as.DraftProjID.Peek() != "other" {
		t.Fatalf("the form has %q, %q for the project %q", as.DraftName.Peek(), as.DraftPrompt.Peek(), as.DraftProjID.Peek())
	}
	if len(hub.made) != 0 {
		t.Fatalf("made %+v", hub.made)
	}
}

func TestPhoneAutomationsFit(t *testing.T) {
	_, _, sh, tt := automationPhone(t)
	for _, w := range []float32{320, 390, 430} {
		tt.Resize(w, 844)
		for id, buttons := range map[string][]string{"": {"Clear search", "New automation", "Paused"}, "a1": {"Run now", "Edit", "Refresh runs", "Cancel run"}} {
			perHub(sh, newAutomationsUI).Search.Set("d")
			sh.openPage(automationsPage, id)
			advanceFrames(tt, 200*time.Millisecond)
			for _, text := range tt.Texts() {
				if r, ok := tt.Find(text); ok && (r.X < 0 || r.X+r.W > w+0.5) {
					t.Errorf("%v wide, on %q: %q at %+v", w, id, text, r)
				}
			}
			for _, name := range buttons {
				if r := findRect(t, tt, name); r.H < HitMin || r.W < HitMin {
					t.Errorf("%v wide, on %q: %q is %+v", w, id, name, r)
				}
			}
		}
	}
}
