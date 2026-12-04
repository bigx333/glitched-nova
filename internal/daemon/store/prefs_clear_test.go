package store

import (
	"context"
	"encoding/json"
	"testing"

	"glitched-nova/internal/protocol"
)

// The GUI sends its whole AppPreferences as a merge patch. Settings the UI can
// switch off or reset must reach the hub as zero values and clear the stored
// value.
func TestUpdatePreferencesClearsZeroValues(t *testing.T) {
	cases := []struct {
		name string
		set  protocol.AppPreferences
		get  func(protocol.AppPreferences) any
	}{
		{"userName", protocol.AppPreferences{UserName: "Ada"}, func(p protocol.AppPreferences) any { return p.UserName }},
		{"userEmail", protocol.AppPreferences{UserEmail: "ada@example.com"}, func(p protocol.AppPreferences) any { return p.UserEmail }},
		{"gitSign", protocol.AppPreferences{GitSign: true}, func(p protocol.AppPreferences) any { return p.GitSign }},
		{"branchPrefix", protocol.AppPreferences{BranchPref: "ada/"}, func(p protocol.AppPreferences) any { return p.BranchPref }},
		{"activeThemeId", protocol.AppPreferences{ActiveThemeID: "nord"}, func(p protocol.AppPreferences) any { return p.ActiveThemeID }},
		{"windBackground", protocol.AppPreferences{WindBackground: true}, func(p protocol.AppPreferences) any { return p.WindBackground }},
		{"backgroundImage", protocol.AppPreferences{BackgroundImage: "/tmp/bg.png"}, func(p protocol.AppPreferences) any { return p.BackgroundImage }},
		{"autoUpdateSkills", protocol.AppPreferences{AutoUpdateSkills: true}, func(p protocol.AppPreferences) any { return p.AutoUpdateSkills }},
		{"cloneFolder", protocol.AppPreferences{CloneFolder: "~/src"}, func(p protocol.AppPreferences) any { return p.CloneFolder }},
		{"worktreeFolder", protocol.AppPreferences{WorktreeFolder: "~/wt"}, func(p protocol.AppPreferences) any { return p.WorktreeFolder }},
		{"globalInstructions", protocol.AppPreferences{GlobalInstructions: "be brief"}, func(p protocol.AppPreferences) any { return p.GlobalInstructions }},
		{"captainPrompt", protocol.AppPreferences{CaptainPrompt: "custom captain"}, func(p protocol.AppPreferences) any { return p.CaptainPrompt }},
		{"crewPrompt", protocol.AppPreferences{CrewPrompt: "custom crew"}, func(p protocol.AppPreferences) any { return p.CrewPrompt }},
		{"titlePrompt", protocol.AppPreferences{TitlePrompt: "custom title"}, func(p protocol.AppPreferences) any { return p.TitlePrompt }},
		{"completionSound", protocol.AppPreferences{CompletionSound: "chime"}, func(p protocol.AppPreferences) any { return p.CompletionSound }},
		{"issuePrefix", protocol.AppPreferences{IssuePrefix: "CAP"}, func(p protocol.AppPreferences) any { return p.IssuePrefix }},
		{"externalEditor", protocol.AppPreferences{ExternalEditor: "Zed"}, func(p protocol.AppPreferences) any { return p.ExternalEditor }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openTestStore(t)
			update := func(p protocol.AppPreferences) {
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdatePreferences(ctx, raw); err != nil {
					t.Fatal(err)
				}
			}
			update(tc.set)
			got, err := s.GetPreferences(ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.get(tc.set)
			if v := tc.get(got); v != want {
				t.Fatalf("after set: %s=%v, want %v", tc.name, v, want)
			}
			update(protocol.AppPreferences{})
			got, err = s.GetPreferences(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v, zero := tc.get(got), tc.get(protocol.AppPreferences{}); v != zero {
				t.Fatalf("after clear: %s=%v, want %v", tc.name, v, zero)
			}
		})
	}
}
