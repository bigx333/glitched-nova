package state

import (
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
