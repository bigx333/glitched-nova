package state

import (
	"context"
	"errors"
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
