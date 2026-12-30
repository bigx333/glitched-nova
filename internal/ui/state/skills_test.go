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
	skillLister
	fail  error
	asked []string
}

func (r *skillRemover) Call(_ context.Context, method string, params, result any) error {
	r.asked = append(r.asked, method+" "+params.(protocol.IDParams).ID)
	if r.fail == nil {
		*result.(*protocol.SkillDeleteResult) = protocol.SkillDeleteResult{OK: true, MovedTo: "/data/removed-skills/1/tidy"}
	}
	return r.fail
}

// Removing a skill asks first and names the folder. It takes the skill, its
// update and its place in the directory, and shows one of the same name that it
// hid. Older hubs call none removable (CAP-186).
func TestRemoveSkill(t *testing.T) {
	hub := &skillRemover{}
	s := NewAppState(hub)
	ours := protocol.Skill{ID: "a", Name: "Tidy up", Scope: "global", Removable: true, Folder: "/home/me/.agents/skills/tidy"}
	s.Skills = []protocol.Skill{ours, {ID: "b", Name: "mine", Scope: "global", Enabled: true}}
	s.SkillUpdates = []protocol.SkillUpdateInfo{{Name: "tidy", Scope: "global", UpdateAvailable: true}, {Name: "tidy", Scope: "drive", UpdateAvailable: true}}
	s.SkillRegistryResults = []protocol.SkillRegistryItem{{ID: "r", SkillID: "tidy", Installed: true, InstalledScope: "global"}}

	s.ConfirmRemoveSkill("b", nil)
	if s.Modal != nil {
		t.Fatal("asked about a skill that isn't Nova's")
	}
	gone := 0
	ask := func() {
		t.Helper()
		s.Modal = nil
		s.ConfirmRemoveSkill("a", func() { gone++ })
		if s.Modal == nil || !strings.Contains(s.Modal.Title, "Tidy up") || !strings.Contains(s.Modal.Body, ours.Folder) {
			t.Fatalf("the question is %+v", s.Modal)
		}
	}
	ask()
	if len(hub.asked) != 0 {
		t.Fatal("removed before the answer")
	}
	hub.fail = errors.New("on another disk")
	s.Modal.OnConfirm()
	if len(s.Skills) != 2 || len(s.SkillUpdates) != 2 || gone != 0 || s.SkillsBusy() || len(s.Toasts) != 1 || s.Toasts[0].Kind != ToastError {
		t.Fatalf("after a refusal: %+v, toasts %+v", s.Skills, s.Toasts)
	}

	hub.fail = nil
	hub.skills = []protocol.Skill{{ID: "a", Name: "Tidy up", Scope: "drive"}, {ID: "b", Name: "mine"}}
	ask()
	s.Modal.OnConfirm()
	if len(s.Skills) != 2 || s.Skills[0].ID != "b" || !s.Skills[0].Enabled || s.Skills[1].Scope != "drive" {
		t.Errorf("skills %+v", s.Skills)
	}
	if len(s.SkillUpdates) != 1 || s.SkillUpdates[0].Scope != "drive" || s.SkillRegistryResults[0].Installed {
		t.Errorf("updates %+v, directory %+v", s.SkillUpdates, s.SkillRegistryResults)
	}
	last := s.Toasts[len(s.Toasts)-1]
	if gone != 1 || s.SkillsBusy() || last.Kind != ToastSuccess || !strings.Contains(last.Body, "/data/removed-skills/1/tidy") {
		t.Errorf("gone %d, toast %+v", gone, last)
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
