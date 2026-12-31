package mobile

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The desktop's settings fit a phone: nothing is cut at its sides, and what
// one taps is large enough.
func TestSharedSettingsFitThePhone(t *testing.T) {
	for _, slug := range []string{"general", "appearance", "notifications", "models", "accounts", "usage", "instructions", "profile", "threads", "git", "issue-states", "projects", "import", "shortcuts"} {
		t.Run(slug, func(t *testing.T) {
			st, sh, tt := navPhone(t)
			fillSettings(st)
			if slug == "projects" {
				st.Projects = append(st.Projects, protocol.Project{ID: "proj-2", Name: "a-project-with-quite-a-long-name-for-a-phone"})
			}
			st.Preferences.BackgroundMode = theme.BgEffectImage
			fillProjects(st, perHub(sh, pages.NewPages))
			sh.openPage(settingsPage(slug), "")
			tt.Frame()
			if slug == "appearance" {
				tapByLabel(t, tt, "Custom")
			}
			switch ss := perHub(sh, pages.NewPages).Settings; slug {
			case "instructions":
				ss.CaptainPromptMode.Set(1)
				ss.CrewPromptMode.Set(1)
			case "shortcuts":
				ss.RebindingAction.Set("tab.new")
			case "issue-states":
				ss.EditingStateID.Set(st.IssueStates[1].ID)
			}
			if slug == "notifications" {
				advanceFrames(tt, 300*time.Millisecond)
				tt.Resize(390, 6000)
				tt.Frame()
				for _, l := range []string{"Send a test to Fold", "Remove Fold", "Replace key"} {
					if _, ok := tt.Find(l); !ok {
						t.Errorf("%q isn't there", l)
					}
				}
				tapByLabel(t, tt, "Replace key")
				tt.Frame()
				for _, l := range []string{"google-services.json", "Key of the service account (JSON)", "Save key"} {
					if _, ok := tt.Find(l); !ok {
						t.Errorf("%q isn't in the form", l)
					}
				}
				tapByLabel(t, tt, "Replace key: Apple key")
				tt.Frame()
				for _, l := range []string{"Send a test to iPhone", "Contents of the .p8 file", "Key ID", "Team ID", "Save Apple key"} {
					if _, ok := tt.Find(l); !ok {
						t.Errorf("%q isn't there for the Apple key", l)
					}
				}
			}
			if slug == "accounts" {
				open := []string{"Show advanced pool settings", "Add API key", "Remove Work"}
				tt.Resize(390, 6000)
				tt.Frame()
				for _, l := range open {
					tapByLabel(t, tt, l)
					tt.Frame()
				}
			}
			seen := wantFits(t, tt, slug)
			if few := slug == "usage" || slug == "threads" || slug == "projects" || slug == "import"; seen < 5 && !few || seen == 0 {
				t.Fatalf("%s: only %d controls found", slug, seen)
			}
		})
	}
}

// wantFits checks the screen at the widths of phones, and returns the fewest
// controls that one of them has.
func wantFits(t *testing.T, tt *ui.Tester, name string) int {
	t.Helper()
	least := -1
	for _, w := range []float32{320, 390, 430} {
		tt.Resize(w, 6000) // all of it at once
		advanceFrames(tt, 300*time.Millisecond)
		seen := 0
		for _, a := range tt.AccessAll() {
			b := a.UnclippedBounds
			if b.W == 0 || b.H == 0 {
				continue
			}
			if b.X < 0 || b.X+b.W > w+0.5 {
				t.Errorf("%s, %v wide: %q (%v) is cut: %+v", name, w, a.Name, a.Role, b)
			}
			switch a.Role {
			case ui.AccessRole(ui.RoleSwitch): // has the system's size
				seen++
			case ui.AccessRole(ui.RoleButton), ui.AccessRole(ui.RoleTextField), ui.AccessRole(ui.RoleColorWell):
				if seen++; b.W < HitMin || b.H < HitMin {
					t.Errorf("%s, %v wide: %q is %v by %v", name, w, a.Name, b.W, b.H)
				}
			}
		}
		if least < 0 || seen < least {
			least = seen
		}
	}
	return least
}

// The screen keyboard doesn't cover the text one types. MyGo scrolls the
// caret's line above it, not all of the field's box.
func TestKeyboardLeavesTheSettingsField(t *testing.T) {
	_, sh, tt := navPhone(t)
	sh.openPage(settingsPage("appearance"), "")
	tt.Frame()
	tapByLabel(t, tt, "Custom")
	tt.Resize(390, 844)
	tt.Frame()
	const field = "Surface hex"
	if err := tt.Focus(field); err != nil {
		t.Fatal(err)
	}
	advanceFrames(tt, 300*time.Millisecond)
	const keyboard = 340
	tt.SetInsets(47, 0, keyboard, 0)
	advanceFrames(tt, 300*time.Millisecond)
	b, ok := tt.Find(field)
	const halfLine = 8
	if !ok || b.Y < 47 || b.Y+b.H/2+halfLine > 844-keyboard {
		t.Fatalf("the field is at %+v, the keyboard from %v", b, 844-keyboard)
	}
}

// What one typed in a setting for one hub is gone on the next, where Save
// would write it.
func TestSettingsFormsAreOfOneHub(t *testing.T) {
	for _, tc := range []struct{ page, field, tap, starts string }{
		{machinesPage, "/var/lib/nova/worktrees", "", ""},
		{settingsPage("appearance"), "Custom theme name", "Custom", "Sea"},
	} {
		st, sh, tt := navPhone(t)
		st.CustomThemes = []protocol.CustomTheme{{ID: "custom-sea", Name: "Sea", Appearance: "dark", Tokens: map[string]string{"accent": "#112233"}}}
		sh.openPage(tc.page, "")
		tt.Resize(390, 6000)
		show := func() string {
			tt.Frame()
			if tc.tap != "" {
				tapByLabel(t, tt, tc.tap)
				tt.Frame()
			}
			return fieldValue(t, tt, tc.field)
		}
		if v := show(); v != tc.starts {
			t.Fatalf("%s starts with %q", tc.field, v)
		}
		if err := tt.Focus(tc.field); err != nil {
			t.Fatal(err)
		}
		tt.Type("typed-for-A")
		if v := fieldValue(t, tt, tc.field); !strings.Contains(v, "typed-for-A") {
			t.Fatalf("%s has %q after typing", tc.field, v)
		}
		st.ResetForHubSwitch()
		st.Touch(state.DomainConnection, state.DomainData)
		if v := show(); strings.Contains(v, "typed-for-A") || strings.Contains(v, "Sea") {
			t.Errorf("%s still has %q of the hub before", tc.field, v)
		}
	}
}

// The prompts of a hub are not offered to the next while its own load.
func TestPromptsWaitForTheHub(t *testing.T) {
	st, sh, tt := navPhone(t)
	st.Preferences.CaptainPrompt, st.Preferences.CrewPrompt = "captain of A", "crew of A"
	st.ResetForHubSwitch()
	st.Touch(state.DomainConnection, state.DomainData)
	sh.openPage(settingsPage("instructions"), "")
	tt.Frame()
	st.ApplyHubPreferences(protocol.AppPreferences{CaptainPrompt: "captain of B", CrewPrompt: "crew of B"}, st.PreferencesSeq())
	st.Touch(state.DomainData)
	tt.Frame()
	ss := perHub(sh, pages.NewPages).Settings
	if a, b := ss.CaptainPromptDraft.Peek(), ss.CrewPromptDraft.Peek(); a != "captain of B" || b != "crew of B" {
		t.Fatalf("the drafts are %q and %q", a, b)
	}
}

func TestInstructionsLinkOpensTheChat(t *testing.T) {
	st, sh, tt := navPhone(t)
	sh.openPage(settingsPage("instructions"), "")
	tt.Frame()
	perHub(sh, pages.NewPages).MarkdownOpts.OnLink("thread:n1")
	tt.Frame()
	if got := sh.OnScreenThreadID(st); got != "n1" {
		t.Fatalf("on the screen: %q, page %+v", got, sh.Page)
	}
}

func TestPhoneDefaultModel(t *testing.T) {
	st, sh, tt := navPhone(t)
	fillSettings(st)
	sh.openPage(settingsPage("models"), "")
	tt.Resize(390, 4000)
	tt.Frame()
	models := perHub(sh, newSettingsUI).models
	tapByLabel(t, tt, "Default model: "+st.ModelControlLabel(st.ModelSelection("", "")))
	advanceFrames(tt, 500*time.Millisecond)
	if !models.Peek() || !sh.anySheetOpen() {
		t.Fatal("the list of models is not open")
	}
	g := st.ModelGroups()[1]
	m := g.Models[len(g.Models)-1]
	tapByLabel(t, tt, m.Name)
	advanceFrames(tt, 500*time.Millisecond)
	if p := st.Preferences; p.DefaultProviderID != g.ProviderID || p.DefaultModelID != m.ID || models.Peek() {
		t.Fatalf("chose %s %s, got %s %s; list open: %v", g.ProviderID, m.ID, p.DefaultProviderID, p.DefaultModelID, models.Peek())
	}
}

func TestPhoneHidesAPIKey(t *testing.T) {
	st, sh, tt := navPhone(t)
	fillSettings(st)
	sh.openPage(settingsPage("accounts"), "")
	tt.Resize(390, 6000)
	tt.Frame()
	tapByLabel(t, tt, "Add API key")
	tt.Frame()
	if err := tt.Focus("Anthropic API key"); err != nil {
		t.Fatal(err)
	}
	tt.Type("sk-ant-typed")
	tt.Frame()
	if got := perHub(sh, pages.NewPages).Settings.Pool.APIKey.Peek(); got != "sk-ant-typed" {
		t.Fatalf("typed %q", got)
	}
	if v := fieldValue(t, tt, "Anthropic API key"); strings.Contains(v, "sk-ant") || tt.HasText("sk-ant-typed") {
		t.Fatalf("the field shows %q", v)
	}

	sh.goBack(st)
	tt.Frame()
	if got := perHub(sh, pages.NewPages).Settings.Pool.APIKey.Peek(); got != "" {
		t.Fatal("the key outlived its form")
	}
}

// The chart alone forgets the day as the finger leaves it.
func TestPhoneChartKeepsTheChosenDay(t *testing.T) {
	st, sh, tt := navPhone(t)
	fillSettings(st)
	sh.openPage(settingsPage("usage"), "")
	tt.Resize(390, 6000)
	tt.Frame()
	day := perHub(sh, pages.NewPages).Settings.SelectedDayIdx
	title, _ := tt.Find("Daily Token Consumption")
	bar := ui.Point{X: 230, Y: title.Y + 100}
	tt.FingerDown(bar)
	tt.FingerUp(bar)
	tt.Frame()
	if i := day.Peek(); i < 0 || !tt.HasText(st.Usage.ByDay[i].Label+": ") {
		t.Fatalf("day %d after the tap; texts %q", i, tt.Texts())
	}
	tt.Key(0, ui.KeyEscape) // Android's back
	tt.Frame()
	if tt.HasText("Daily Token Consumption") {
		t.Fatal("the chart took Back")
	}
}

func fieldValue(t *testing.T, tt *ui.Tester, name string) string {
	t.Helper()
	for _, a := range tt.AccessAll() {
		if a.Name == name && a.Role == ui.AccessRole(ui.RoleTextField) {
			return a.Value
		}
	}
	t.Fatalf("no field %q", name)
	return ""
}

// phoneSyncHub offers to sync issues with a public repository.
type phoneSyncHub struct{ *mockMobileBackend }

func (h *phoneSyncHub) Call(ctx context.Context, method string, params, result any) error {
	if out, ok := result.(*protocol.GitHubSyncOffer); ok {
		*out = protocol.GitHubSyncOffer{Repo: "acme/glitched-nova", RepoID: 5, Account: "maya", IssuesHere: 12, CommentsHere: 31, IssuesThere: 100, CommentsThere: 64, MoreThere: true}
		return nil
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func TestPhoneSettingsTextWaitsForItsOwnSave(t *testing.T) {
	for _, tc := range []struct {
		section, field, draft, saved, patch string
		value                               func(protocol.AppPreferences) string
	}{
		{"instructions", "Global instructions", "My instructions", "My instructions", `{"globalInstructions":"My instructions"}`, func(p protocol.AppPreferences) string { return p.GlobalInstructions }},
		{"profile", "Local Developer", "Ada", "Ada", `{"userName":"Ada"}`, func(p protocol.AppPreferences) string { return p.UserName }},
		{"profile", "dev@localhost", "ada@example.org", "ada@example.org", `{"userEmail":"ada@example.org"}`, func(p protocol.AppPreferences) string { return p.UserEmail }},
		{"issue-states", "CAP", " dev ", "DEV", `{"issuePrefix":"DEV"}`, func(p protocol.AppPreferences) string { return p.IssuePrefix }},
		{"appearance", "Background image path", "/sky.png", "/sky.png", `{"backgroundImage":"/sky.png"}`, func(p protocol.AppPreferences) string { return p.BackgroundImage }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			st, sh, tt := navPhone(t)
			hub := st.Backend.(*mockMobileBackend)
			st.ApplyHubPreferences(protocol.AppPreferences{BackgroundMode: theme.BgEffectImage}, 0)
			if tc.section == "appearance" {
				tt.Resize(390, 3000) // the picture is below the themes
			}
			open := func(section string) {
				sh.openPage(settingsPage(section), "")
				tt.Frame()
			}
			submit := func() {
				if tc.section == "appearance" {
					if err := tt.Focus(tc.field); err != nil {
						t.Fatal(err)
					}
					tt.Key(0, ui.KeyEnter)
					tt.Frame()
				} else {
					tapByLabel(t, tt, "Save")
				}
			}
			open(tc.section)
			typeIn(t, tt, tc.field, tc.draft)
			if got := tc.value(st.Preferences); got != "" {
				t.Errorf("typing changed the preference to %q", got)
			}
			hub.refuse = &refusal{protocol.MethodSettingsUpdate, errors.New("refused")}
			submit()
			if tc.value(st.Preferences) != "" || !tt.HasText("Unsaved changes") {
				t.Error("the refused text did not stay in the draft")
			}
			hub.refuse = nil
			open("git")
			sign, ok := tt.AccessByRole(ui.RoleSwitch, "Sign commits (GPG / SSH)")
			if !ok {
				t.Fatal("no signing switch")
			}
			tapRect(tt, sign.Bounds)
			if len(hub.prefsUpdated) != 1 || tc.value(hub.prefsUpdated[0]) != "" {
				t.Fatalf("expected a single signing save without the draft, got %d saves", len(hub.prefsUpdated))
			}
			remote := protocol.AppPreferences{
				GlobalInstructions: "Remote", UserName: "Grace", UserEmail: "grace@example.org", IssuePrefix: "HUB",
				BackgroundMode: theme.BgEffectImage, BackgroundImage: "/remote.png",
			}
			st.ApplyHubPreferences(remote, st.PreferencesSeq())
			open(tc.section)
			if got := fieldValue(t, tt, tc.field); got != tc.draft || !tt.HasText("Unsaved changes") {
				t.Fatalf("after returning, %s shows %q, want unsaved %q", tc.field, got, tc.draft)
			}
			submit()
			tt.Frame()
			var patches []string
			for _, c := range hub.rpcCalls {
				if c.Method == protocol.MethodSettingsUpdate {
					patches = append(patches, string(c.Params.(protocol.SettingsUpdateParams).Patch))
				}
			}
			if len(patches) != 2 || patches[0] != tc.patch || patches[1] != tc.patch || len(hub.prefsUpdated) != 1 {
				t.Fatalf("patches %q, full saves %d", patches, len(hub.prefsUpdated))
			}
			if got := tc.value(st.Preferences); got != tc.saved || tt.HasText("Unsaved changes") {
				t.Fatalf("after retry got %q, want saved %q", got, tc.saved)
			}
			if tc.field == "Local Developer" && st.Preferences.UserEmail != remote.UserEmail {
				t.Error("Save overwrote the unedited email from the hub")
			}
		})
	}
}
