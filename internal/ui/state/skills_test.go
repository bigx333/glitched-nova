package state

import (
	"context"
	"errors"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

// A second change of a skill waits for the answer to the first, and a refusal
// of the hub one has left changes nothing on the next.
func TestSkillChangesOneAtATimeAndPerHub(t *testing.T) {
	hub := newSlowHub()
	s, _, answers := slowAutomations(hub)
	s.Skills = []protocol.Skill{{ID: "s", Scope: "global"}}
	s.ToggleSkill("s")
	hub.wantAsked(t, protocol.MethodSkillToggle)
	s.ToggleSkill("s")
	s.SetSkillScope("s", "drive")
	s.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "x", UpdateAvailable: true}}
	s.UpdateAllSkills()
	if !s.Skills[0].Enabled || s.Skills[0].Scope != "global" || s.SkillsUpdating() {
		t.Fatalf("a second change did not wait: %+v", s.Skills[0])
	}

	s.ResetForHubSwitch()
	s.Skills = []protocol.Skill{{ID: "s", Enabled: true}}
	hub.answer <- errors.New("no")
	(<-answers)()
	if !s.Skills[0].Enabled || len(s.Toasts) != 0 {
		t.Fatalf("the last hub's refusal: %+v, toasts %+v", s.Skills[0], s.Toasts)
	}
}

// A list that the hub made before a skill was changed doesn't undo the change.
func TestOldSkillListKeepsNewerChanges(t *testing.T) {
	s := NewAppState(&BaseBackend{})
	s.Skills = []protocol.Skill{{ID: "a", Content: "old"}, {ID: "b", Enabled: true}}
	list := []protocol.Skill{{ID: "a", Content: "new"}, {ID: "b"}, {ID: "c"}}
	s.takeSkills(list, func(sk protocol.Skill) bool { return sk.ID == "a" })
	if len(s.Skills) != 3 || s.Skills[0].Content != "new" || !s.Skills[1].Enabled {
		t.Fatalf("%+v", s.Skills)
	}
	// The list knows more of an installed skill than the answer, such as that it is off.
	s.installed(&protocol.SkillInstallResult{Skill: protocol.Skill{ID: "d", Enabled: true}}, []protocol.Skill{{ID: "b"}, {ID: "d"}})
	if len(s.Skills) != 4 || s.Skills[3].Enabled || !s.Skills[1].Enabled {
		t.Fatalf("%+v", s.Skills)
	}
}

type skillLister struct {
	BaseBackend
	skills   []protocol.Skill
	updating func()
}

func (l *skillLister) SkillUpdate(context.Context, protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	l.updating()
	return nil, nil
}

func (l *skillLister) ListSkills(context.Context, protocol.SkillListParams) (protocol.SkillListResult, error) {
	return protocol.SkillListResult{Skills: l.skills}, nil
}

// Updating all skills replaces those that had an update, and no others, also if
// a check finds other updates meanwhile.
func TestUpdateAllLeavesOtherSkills(t *testing.T) {
	hub := &skillLister{skills: []protocol.Skill{{ID: "a", Name: "a", Content: "new"}, {ID: "b", Name: "b", Content: "old"}}}
	s := NewAppState(hub)
	hub.updating = func() { s.SkillUpdates[0] = protocol.SkillUpdateInfo{Name: "b", UpdateAvailable: true} }
	s.Skills = []protocol.Skill{{ID: "a", Name: "a", Content: "old"}, {ID: "b", Name: "b", Content: "installed again meanwhile"}}
	s.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "a", UpdateAvailable: true}}
	s.UpdateAllSkills()
	if s.Skills[0].Content != "new" || s.Skills[1].Content == "old" || s.SkillsBusy() {
		t.Fatalf("%+v", s.Skills)
	}
}

type skillRemover struct {
	BaseBackend
	fail     error
	asked    []string
	searched []string
	during   func() // runs while the next search is under way
}

func (r *skillRemover) Call(_ context.Context, method string, params, result any) error {
	r.asked = append(r.asked, method+" "+params.(protocol.IDParams).ID)
	if r.fail == nil {
		*result.(*protocol.SkillDeleteResult) = protocol.SkillDeleteResult{OK: true, MovedTo: "/data/removed-skills/1/tidy"}
	}
	return r.fail
}

func (r *skillRemover) SkillSearch(_ context.Context, p protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	r.searched = append(r.searched, p.Query)
	if during := r.during; during != nil {
		r.during = nil
		during()
		return &protocol.SkillSearchResult{Skills: []protocol.SkillRegistryItem{{ID: "r", SkillID: "tidy", Installed: true}}}, nil
	}
	return &protocol.SkillSearchResult{Skills: []protocol.SkillRegistryItem{{ID: "r", SkillID: "tidy"}}}, nil
}

// Removing a skill asks first and names the folder. Nothing is removed if the
// skill isn't the one of the question any more. What is installed comes from
// the hub again (CAP-186).
func TestRemoveSkill(t *testing.T) {
	hub := &skillRemover{}
	s := NewAppState(hub)
	ours := protocol.Skill{ID: "a", Name: "Tidy up", Scope: "global", Removable: true, Folder: "/home/me/.agents/skills/tidy"}
	list := func(sk protocol.Skill) {
		s.Skills = []protocol.Skill{sk, {ID: "b", Name: "mine", Scope: "global"}}
	}
	list(ours)
	s.ConfirmRemoveSkill("b", nil)
	if s.Modal != nil {
		t.Fatal("asked about a skill that isn't Nova's")
	}
	gone := 0
	ask := func() func() {
		t.Helper()
		s.Modal, s.Toasts = nil, nil
		s.ConfirmRemoveSkill("a", func() { gone++ })
		if s.Modal == nil || !strings.Contains(s.Modal.Title, "Tidy up") || !strings.Contains(s.Modal.Body, ours.Folder) {
			t.Fatalf("the question is %+v", s.Modal)
		}
		return s.Modal.OnConfirm
	}

	for name, change := range map[string]func(){
		"another name":    func() { sk := ours; sk.Name = "Clean up"; list(sk) },
		"another scope":   func() { sk := ours; sk.Scope = "drive"; list(sk) },
		"another project": func() { sk := ours; sk.ProjectID = "p"; list(sk) },
		"another folder":  func() { sk := ours; sk.Folder = "/data/skills/tidy"; list(sk) },
		"not removable":   func() { sk := ours; sk.Removable = false; list(sk) },
		"gone":            func() { s.Skills = nil },
		"being changed":   func() { s.changeSkill("a") },
		"another hub":     func() { s.ResetForHubSwitch(); list(ours) },
	} {
		list(ours)
		yes := ask()
		change()
		yes()
		if len(hub.asked) != 0 || gone != 0 || len(s.Toasts) != 1 || s.Toasts[0].Kind != ToastWarning {
			t.Errorf("%s: asked for %v, toasts %+v", name, hub.asked, s.Toasts)
		}
		delete(s.SkillUpdateBusy, "a")
	}

	list(ours)
	hub.fail = errors.New("on another disk")
	ask()()
	if len(hub.asked) != 1 || gone != 0 || s.SkillsBusy() || len(s.Toasts) != 1 || s.Toasts[0].Kind != ToastError {
		t.Fatalf("after a refusal: asked for %v, toasts %+v", hub.asked, s.Toasts)
	}

	hub.fail = nil
	s.SkillRegistryQuery, s.SkillRegistryResults = "ti", []protocol.SkillRegistryItem{{ID: "r", SkillID: "tidy", Installed: true}}
	ask()()
	if len(hub.asked) != 2 || hub.asked[1] != protocol.MethodSkillDelete+" a" || gone != 1 || s.SkillsBusy() {
		t.Fatalf("asked for %v, gone %d", hub.asked, gone)
	}
	if len(hub.searched) != 1 || hub.searched[0] != "ti" || s.SkillRegistryResults[0].Installed {
		t.Errorf("searched for %v, directory %+v", hub.searched, s.SkillRegistryResults)
	}
	if len(s.Toasts) != 1 || s.Toasts[0].Kind != ToastSuccess || !strings.Contains(s.Toasts[0].Body, "/data/removed-skills/1/tidy") {
		t.Errorf("toasts %+v", s.Toasts)
	}

	// A search that began before the removal still calls the skill installed,
	// so it runs once more.
	list(ours)
	hub.searched, s.SkillRegistryResults = nil, nil
	yes := ask()
	hub.during = yes
	s.SearchSkills("ti")
	if len(hub.searched) != 2 || s.SkillSearchLoading || len(s.SkillRegistryResults) != 1 || s.SkillRegistryResults[0].Installed {
		t.Errorf("searched for %v, directory %+v", hub.searched, s.SkillRegistryResults)
	}
}

// A server is switched once at a time, back if the hub refuses, and an answer
// of the hub one has left changes nothing on the next.
func TestMCPServerSwitch(t *testing.T) {
	hub := newSlowHub()
	s, _, answers := slowAutomations(hub)
	var sending InFlight
	s.MCPServers = []protocol.MCPServer{{ID: "s", Enabled: true}}
	s.ToggleMCPServer(&sending, "s")
	hub.wantAsked(t, protocol.MethodMCPToggle)
	s.ToggleMCPServer(&sending, "s")
	if s.MCPServers[0].Enabled {
		t.Fatal("switched again before the answer")
	}
	hub.answer <- errors.New("no")
	(<-answers)()
	if !s.MCPServers[0].Enabled || len(s.Toasts) != 1 || sending.Has(MCPToggling("s"))() {
		t.Fatalf("after a refusal: %+v, toasts %+v", s.MCPServers[0], s.Toasts)
	}

	s.ToggleMCPServer(&sending, "s")
	hub.wantAsked(t, protocol.MethodMCPToggle)
	s.ResetForHubSwitch()
	s.Toasts, s.MCPServers = nil, []protocol.MCPServer{{ID: "s"}}
	hub.answer <- errors.New("no")
	(<-answers)()
	if s.MCPServers[0].Enabled || len(s.Toasts) != 0 {
		t.Fatalf("the last hub's refusal: %+v, toasts %+v", s.MCPServers[0], s.Toasts)
	}
}
