package state

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
)

// AutomationTemplate is an automation to start from.
type AutomationTemplate struct {
	Name        string
	Description string
	CronExpr    string
	Prompt      string
	Icon        string
}

var AutomationTemplates = []AutomationTemplate{
	{
		Name:        "Daily PR Digest",
		Description: "Summarize open pull requests, CI failures, and review bottlenecks every weekday morning.",
		CronExpr:    "0 9 * * 1-5",
		Prompt:      "Review all open pull requests in this project, highlight failing CI checks and review comments awaiting response, and produce a concise morning digest.",
		Icon:        "arrow.triangle.pull",
	},
	{
		Name:        "Test Failure Triage",
		Description: "Run the test suite, bisect flaky or broken tests, and open an actionable issue report.",
		CronExpr:    "0 */6 * * *",
		Prompt:      "Run the repository's test suite, diagnose any failing or flaky tests with root-cause stack traces, and summarize concrete fixes.",
		Icon:        "exclamationmark.triangle",
	},
	{
		Name:        "Dependency Audit",
		Description: "Weekly check for outdated or vulnerable dependencies with upgrade notes.",
		CronExpr:    "0 10 * * 1",
		Prompt:      "Inspect go.mod / package manifests for outdated or vulnerable dependencies and draft safe upgrade recommendations.",
		Icon:        "shield",
	},
}

// Automations is the state of the Automations page: its filters, the editor,
// and which runs were read.
type Automations struct {
	StatusFilter  *ui.Signal[int] // 0=All, 1=Enabled, 2=Paused
	ProjectFilter *ui.Signal[string]
	Search        *ui.Signal[string]

	// Editor state
	loaded      protocol.Automation // What the editor began with. See Modified.
	EditingID   *ui.Signal[string]  // "" = list view, "new" = creating, else automation ID
	DraftName   *ui.Signal[string]
	DraftDesc   *ui.Signal[string]
	DraftPrompt *ui.Signal[string]
	DraftCron   *ui.Signal[string]
	DraftProjID *ui.Signal[string]
	DraftProvID *ui.Signal[string]
	DraftModel  *ui.Signal[string]
	DraftPerm   *ui.Signal[protocol.PermissionMode]
	DraftEnable *ui.Signal[bool]

	RunsFetched map[string]bool
	RunsLoading map[string]bool
	RunsProblem map[string]string // why they couldn't be read

	runsAgain string // changed while its runs were read
	Sending   InFlight
}

// CronPresets are schedules to pick from.
var CronPresets = []struct{ Label, Expr string }{
	{"Hourly", "0 * * * *"},
	{"Daily 9am", "0 9 * * *"},
	{"Weekdays 9am", "0 9 * * 1-5"},
	{"Weekly Mon", "0 10 * * 1"},
}

var AutomationPermissions = []struct {
	Mode  protocol.PermissionMode
	Label string
}{
	{"", "Default (inherit)"},
	{protocol.PermissionSupervised, "Ask for approval"},
	{protocol.PermissionAutoEdit, "Approve for me"},
	{protocol.PermissionFullAccess, "Full access"},
	{protocol.PermissionPlan, "Plan"},
}

func NewAutomations() Automations {
	return Automations{
		StatusFilter: ui.NewSignal(0), ProjectFilter: ui.NewSignal(""), Search: ui.NewSignal(""), EditingID: ui.NewSignal(""),
		DraftName: ui.NewSignal(""), DraftDesc: ui.NewSignal(""), DraftPrompt: ui.NewSignal(""), DraftCron: ui.NewSignal("0 9 * * 1-5"),
		DraftProjID: ui.NewSignal(""), DraftProvID: ui.NewSignal(""), DraftModel: ui.NewSignal(""),
		DraftPerm: ui.NewSignal(protocol.PermissionMode("")), DraftEnable: ui.NewSignal(true),
		RunsFetched: make(map[string]bool), RunsLoading: make(map[string]bool), RunsProblem: make(map[string]string),
	}
}

// Reset empties it, as on another hub: nothing written, read or sent for one
// hub may show on or go to the next.
func (as *Automations) Reset() {
	as.StatusFilter.Set(0)
	as.ProjectFilter.Set("")
	as.Search.Set("")
	as.EditingID.Set("")
	as.RunsFetched, as.RunsLoading, as.RunsProblem, as.runsAgain = make(map[string]bool), make(map[string]bool), make(map[string]string), ""
	as.Sending.forget()
}

// hubNow binds what is asked for now to the hub on screen. here says whether
// that is still the one shown.
func (s *AppState) hubNow() (hub Backend, here func() bool) {
	epoch := s.HubEpoch()
	return s.PinHub(), func() bool { return s.HubEpoch() == epoch }
}

// askHub asks the hub on screen. What it answers once another one is shown
// counts for nothing: apply doesn't run.
func (s *AppState) askHub(ask func(ctx context.Context, hub Backend) error, apply func(err error)) {
	hub, here := s.hubNow()
	s.runAsync(issueTimeout, func(ctx context.Context) error { return ask(ctx, hub) }, func(err error) {
		if here() {
			apply(err)
		}
	})
}

// ask is askHub for the call named key: it does nothing while that is under way.
func (f *InFlight) ask(s *AppState, key string, ask func(ctx context.Context, hub Backend) error, apply func(err error)) {
	hub, here := s.hubNow()
	f.Run(s, key, func(ctx context.Context) error { return ask(ctx, hub) }, func(err error) {
		if here() {
			apply(err)
		}
	})
}

// FetchRuns reads the last runs of an automation. While they are being read it
// does nothing, unless refresh is set: then they are read once more.
func (as *Automations) FetchRuns(s *AppState, autoID string, refresh bool) {
	if autoID == "" || autoID == "new" {
		return
	}
	if as.RunsLoading[autoID] {
		if refresh {
			as.runsAgain = autoID
		}
		return
	}
	loading := as.RunsLoading
	loading[autoID] = true
	var res protocol.AutomationRunsResult
	hub, here := s.hubNow()
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodAutomationRuns, protocol.AutomationRunsParams{
			AutomationID: autoID,
			Limit:        50,
		}, &res)
	}, func(err error) {
		loading[autoID] = false
		if !here() {
			return
		}
		as.RunsFetched[autoID] = err == nil
		if as.runsAgain == autoID {
			as.runsAgain = ""
			defer as.FetchRuns(s, autoID, false)
		}
		delete(as.RunsProblem, autoID)
		if err != nil {
			as.RunsProblem[autoID] = err.Error()
			s.Touch(DomainData)
			return
		}
		if s.AutomationRuns == nil {
			s.AutomationRuns = make(map[string][]protocol.AutomationRun)
		}
		s.AutomationRuns[autoID] = res.Runs
		s.Touch(DomainData)
	})
}

// Filter returns those that pass the search and filters. It is reactive.
func (as *Automations) Filter(all []protocol.Automation) []protocol.Automation {
	statusFilter := as.StatusFilter.Get()
	projectFilter := as.ProjectFilter.Get()
	search := as.Search.Get()
	filtered := make([]protocol.Automation, 0, len(all))
	for _, a := range all {
		if statusFilter == 1 && !a.Enabled {
			continue
		}
		if statusFilter == 2 && a.Enabled {
			continue
		}
		if projectFilter != "" && a.ProjectID != projectFilter {
			continue
		}
		if !MatchesQuery(search, a.Name, a.Description, a.Prompt, a.CronExpr) {
			continue
		}
		filtered = append(filtered, a)
	}
	return filtered
}

// draft is what the editor holds, to tell whether it was changed.
func (as *Automations) draft() protocol.Automation {
	return protocol.Automation{
		ID: as.EditingID.Peek(), Name: as.DraftName.Peek(), Description: as.DraftDesc.Peek(), Prompt: as.DraftPrompt.Peek(), CronExpr: as.DraftCron.Peek(),
		ProjectID: as.DraftProjID.Peek(), ProviderID: as.DraftProvID.Peek(), ModelID: as.DraftModel.Peek(), PermissionMode: as.DraftPerm.Peek(), Enabled: as.DraftEnable.Peek(),
	}
}

func (as *Automations) Modified() bool {
	return as.EditingID.Peek() != "" && !reflect.DeepEqual(as.draft(), as.loaded)
}

// Leave puts something else in the editor, after a question if
// what is in it was changed.
func (as *Automations) Leave(s *AppState, next func()) {
	if !as.Modified() {
		next()
		return
	}
	s.Confirm(fmt.Sprintf("Discard the changes to %q?", nonEmpty(as.DraftName.Peek(), "this automation")), "They aren't saved yet.", "Discard", next)
}

// StartNew puts a new automation made from t in the editor.
func (as *Automations) StartNew(s *AppState, t AutomationTemplate) {
	as.EditingID.Set("new")
	as.DraftName.Set(t.Name)
	as.DraftDesc.Set(t.Description)
	as.DraftPrompt.Set(t.Prompt)
	as.DraftCron.Set(nonEmpty(t.CronExpr, "0 9 * * 1-5"))
	as.DraftEnable.Set(true)
	as.DraftPerm.Set("")
	provID, modelID := s.ModelSelection(s.Preferences.DefaultProviderID, s.Preferences.DefaultModelID)
	as.DraftProvID.Set(provID)
	as.DraftModel.Set(modelID)
	as.DraftProjID.Set("")
	if len(s.Projects) > 0 {
		as.DraftProjID.Set(s.Projects[0].ID)
	}
	as.loaded = as.draft()
}

// Load puts an automation in the editor.
func (as *Automations) Load(a protocol.Automation) {
	as.EditingID.Set(a.ID)
	as.DraftName.Set(a.Name)
	as.DraftDesc.Set(a.Description)
	as.DraftPrompt.Set(a.Prompt)
	as.DraftCron.Set(a.CronExpr)
	as.DraftProjID.Set(a.ProjectID)
	as.DraftProvID.Set(a.ProviderID)
	as.DraftModel.Set(a.ModelID)
	as.DraftPerm.Set(a.PermissionMode)
	as.DraftEnable.Set(a.Enabled)
	as.loaded = as.draft()
}

func AutomationPermissionLabel(mode protocol.PermissionMode) string {
	for _, opt := range AutomationPermissions {
		if opt.Mode == mode {
			return opt.Label
		}
	}
	return string(mode)
}

// Save sends what is in the editor. done, if set, is told the ID of what was
// saved or why it wasn't, and nothing if another hub is shown by then.
func (as *Automations) Save(s *AppState, done func(id string, err error)) {
	if done == nil {
		done = func(string, error) {}
	}
	name := strings.TrimSpace(as.DraftName.Peek())
	if name == "" {
		s.PushToast(ToastWarning, "Name required", "Enter a name for this automation.")
		done("", errors.New("Enter a name for this automation."))
		return
	}
	now := time.Now()
	edID := as.EditingID.Peek()
	// Another provider's model is replaced by the one the editor shows.
	if prov, model := as.DraftProvID.Peek(), as.DraftModel.Peek(); s.OwnModel(prov, model) != model {
		_, model = s.ModelSelection(prov, model)
		as.DraftModel.Set(model)
	}
	sent := as.draft()
	hub, here := s.hubNow()
	if edID == "new" {
		if s.Backend == nil {
			done("", errors.New("Not connected to the hub."))
			return
		}
		params := protocol.AutomationCreateParams{
			Name:           name,
			Description:    as.DraftDesc.Peek(),
			ProjectID:      as.DraftProjID.Peek(),
			Prompt:         as.DraftPrompt.Peek(),
			CronExpr:       as.DraftCron.Peek(),
			Enabled:        as.DraftEnable.Peek(),
			ProviderID:     as.DraftProvID.Peek(),
			ModelID:        as.DraftModel.Peek(),
			PermissionMode: as.DraftPerm.Peek(),
		}
		var created protocol.Automation
		as.Sending.Run(s, "create", func(ctx context.Context) error {
			return hub.Call(ctx, protocol.MethodAutomationCreate, params, &created)
		}, func(err error) {
			if !here() {
				return
			}
			if err == nil && created.ID == "" {
				err = errors.New("daemon returned empty automation ID")
			}
			if err != nil {
				s.PushToast(ToastError, "Create automation failed", err.Error())
				done("", err)
				return
			}
			s.Automations = WithNewest(s.Automations, created, func(a protocol.Automation) string { return a.ID })
			// Something else may be in the editor by now, or more was typed.
			if as.EditingID.Peek() == "new" && reflect.DeepEqual(as.draft(), sent) {
				as.Load(created)
			}
			s.Touch(DomainData)
			s.PushToast(ToastSuccess, "Automation created", created.Name)
			done(created.ID, nil)
		})
		return
	}

	for i := range s.Automations {
		if s.Automations[i].ID == edID {
			was := s.Automations[i]
			s.Automations[i].Name = name
			s.Automations[i].Description = as.DraftDesc.Peek()
			s.Automations[i].ProjectID = as.DraftProjID.Peek()
			s.Automations[i].Prompt = as.DraftPrompt.Peek()
			s.Automations[i].CronExpr = as.DraftCron.Peek()
			s.Automations[i].Enabled = as.DraftEnable.Peek()
			s.Automations[i].ProviderID = as.DraftProvID.Peek()
			s.Automations[i].ModelID = as.DraftModel.Peek()
			s.Automations[i].PermissionMode = as.DraftPerm.Peek()
			s.Automations[i].UpdatedAt = now
			a := s.Automations[i]
			as.loaded = sent
			s.runAsync(issueTimeout, func(ctx context.Context) error {
				return hub.Call(ctx, protocol.MethodAutomationUpdate, protocol.AutomationUpdateParams{
					ID:             a.ID,
					Name:           &a.Name,
					Description:    &a.Description,
					ProjectID:      &a.ProjectID,
					Prompt:         &a.Prompt,
					CronExpr:       &a.CronExpr,
					Enabled:        &a.Enabled,
					ProviderID:     &a.ProviderID,
					ModelID:        &a.ModelID,
					PermissionMode: &a.PermissionMode,
				}, nil)
			}, func(err error) {
				if !here() {
					return
				}
				if err != nil {
					if as.EditingID.Peek() == a.ID {
						as.loaded = protocol.Automation{} // Still to be saved.
					}
					if i := slices.IndexFunc(s.Automations, func(cur protocol.Automation) bool { return reflect.DeepEqual(cur, a) }); i >= 0 {
						s.Automations[i] = was
						s.Touch(DomainData)
					}
					s.PushToast(ToastError, "Automation not saved", err.Error())
					done("", err)
					return
				}
				s.PushToast(ToastSuccess, "Automation saved", a.Name)
				done(a.ID, nil)
			})
			s.Touch(DomainData)
			return
		}
	}
	// It was deleted meanwhile. What is written can still be saved as a new one.
	as.EditingID.Set("new")
	s.PushToast(ToastWarning, "This automation is gone", "Save again to make a new one of what is written.")
	done("", errors.New("This automation is gone. Save again to make a new one of what is written."))
}

// Toggle switches the schedule on or off, and back if the hub refuses. It
// does nothing while the hub has yet to answer to the last switch.
func (as *Automations) Toggle(s *AppState, id string, enabled bool) {
	set := func(on bool) {
		if i := slices.IndexFunc(s.Automations, func(a protocol.Automation) bool { return a.ID == id }); i >= 0 {
			s.Automations[i].Enabled = on
			s.Touch(DomainData)
		}
		if as.EditingID.Peek() == id {
			// The next Save must not undo it.
			as.DraftEnable.Set(on)
			as.loaded.Enabled = on
		}
	}
	i := slices.IndexFunc(s.Automations, func(a protocol.Automation) bool { return a.ID == id })
	key := "toggle-" + id
	if i < 0 || as.Sending.Has(key)() {
		return
	}
	was := s.Automations[i].Enabled
	set(enabled)
	hub, here := s.hubNow()
	as.Sending.Run(s, key, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodAutomationToggle, protocol.AutomationToggleParams{ID: id, Enabled: enabled}, nil)
	}, func(err error) {
		if err == nil || !here() {
			return
		}
		if i := slices.IndexFunc(s.Automations, func(a protocol.Automation) bool { return a.ID == id }); i >= 0 && s.Automations[i].Enabled == enabled {
			set(was)
		}
		s.PushToast(ToastError, "Automation not changed", err.Error())
	})
}

// Delete removes an automation, and brings it back if the hub
// refuses.
func (as *Automations) Delete(s *AppState, id string) {
	isIt := func(a protocol.Automation) bool { return a.ID == id }
	at := slices.IndexFunc(s.Automations, isIt)
	if at < 0 {
		return
	}
	removed := s.Automations[at]
	s.Automations = slices.DeleteFunc(slices.Clone(s.Automations), isIt)
	if as.EditingID.Peek() == id {
		as.EditingID.Set("")
	}
	hub, here := s.hubNow()
	s.Touch(DomainData)
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodAutomationDelete, protocol.IDParams{ID: id}, nil)
	}, func(err error) {
		if err == nil || !here() {
			return
		}
		if !slices.ContainsFunc(s.Automations, isIt) {
			s.Automations = slices.Insert(slices.Clone(s.Automations), min(at, len(s.Automations)), removed)
			s.Touch(DomainData)
		}
		s.PushToast(ToastError, "Delete failed", err.Error())
	})
}

// RunNow starts a run and shows it.
func (as *Automations) RunNow(s *AppState, a protocol.Automation) {
	hub, here := s.hubNow()
	var run protocol.AutomationRun
	var spawnedThread protocol.Thread
	var hasThread bool
	as.Sending.Run(s, "run-"+a.ID, func(ctx context.Context) error {
		if err := hub.Call(ctx, protocol.MethodAutomationTrigger, protocol.IDParams{ID: a.ID}, &run); err != nil {
			return err
		}
		if run.ThreadID != "" {
			if th, err := hub.GetThread(ctx, run.ThreadID); err == nil && th.ID != "" {
				spawnedThread = th
				hasThread = true
			}
		}
		return nil
	}, func(err error) {
		if !here() {
			return
		}
		if err != nil {
			s.PushToast(ToastError, "Trigger failed", err.Error())
			return
		}
		if run.ID == "" {
			s.PushToast(ToastError, "Trigger failed", "daemon returned empty automation run")
			return
		}
		if run.AutomationID == "" {
			run.AutomationID = a.ID
		}
		if hasThread {
			s.UpsertThread(spawnedThread)
		}
		if s.AutomationRuns == nil {
			s.AutomationRuns = make(map[string][]protocol.AutomationRun)
		}
		runs := s.AutomationRuns[a.ID]
		if idx := slices.IndexFunc(runs, func(r protocol.AutomationRun) bool { return r.ID == run.ID }); idx >= 0 {
			runs[idx] = run
		} else {
			runs = append([]protocol.AutomationRun{run}, runs...)
		}
		s.AutomationRuns[a.ID] = runs
		for i := range s.Automations {
			if s.Automations[i].ID == a.ID {
				t := run.StartedAt
				if t.IsZero() {
					t = time.Now()
				}
				s.Automations[i].LastRunAt = &t
				s.Automations[i].LastRunStatus = string(run.Status)
			}
		}
		s.Touch(DomainData)
		s.PushToast(ToastInfo, "Automation triggered", a.Name)
	})
}

// CancelRun stops a run and its thread.
func (as *Automations) CancelRun(s *AppState, autoID, runID string) {
	hub, here := s.hubNow()
	s.runAsync(issueTimeout, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodAutomationCancelRun, protocol.IDParams{ID: runID}, nil)
	}, func(err error) {
		if !here() {
			return
		}
		if err != nil {
			s.PushToast(ToastError, "Cancel failed", err.Error())
			return
		}
		runs := s.AutomationRuns[autoID]
		for i := range runs {
			if runs[i].ID == runID {
				runs[i].Status = protocol.AutomationRunCanceled
				now := time.Now()
				runs[i].FinishedAt = &now
				break
			}
		}
		s.AutomationRuns[autoID] = runs
		s.Touch(DomainData)
		s.PushToast(ToastInfo, "Automation run canceled", runID)
		as.FetchRuns(s, autoID, true)
	})
}

func AutomationRunTone(s protocol.AutomationRunStatus) theme.Tone {
	switch s {
	case protocol.AutomationRunSucceeded:
		return theme.ToneSuccess
	case protocol.AutomationRunFailed:
		return theme.ToneDanger
	case protocol.AutomationRunRunning:
		return theme.ToneAccent
	default:
		return theme.ToneWarning
	}
}
