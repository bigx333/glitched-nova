package pages_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type pushHub struct {
	*projectSettingsBackend
	status protocol.PushStatus
	refuse string
	away   bool // The app isn't connected to it.
	calls  []string
	keys   protocol.PushSetKeysParams
	apple  protocol.PushAppleKey
}

func (h *pushHub) Call(ctx context.Context, method string, params, result any) error {
	if !strings.HasPrefix(method, "push.") {
		return h.projectSettingsBackend.Call(ctx, method, params, result)
	}
	if h.away {
		return state.ErrBackendUnavailable
	}
	if p, ok := params.(protocol.PushPhoneParams); ok {
		h.calls = append(h.calls, method+" "+p.PhoneID)
	} else if p, ok := params.(protocol.PushSignOutParams); ok {
		h.calls = append(h.calls, method+" "+p.PhoneID+" "+p.SignInID)
	} else if method != protocol.MethodPushStatus {
		h.calls = append(h.calls, method)
	}
	if method != protocol.MethodPushStatus && h.refuse != "" {
		return protocol.NewRPCError(protocol.ErrCodePrecondition, h.refuse, false)
	}
	switch p, _ := params.(protocol.PushSetKeysParams); method {
	case protocol.MethodPushSetKeys:
		h.keys = p
		h.status.Firebase, h.status.KeyID = &protocol.PushFirebase{ProjectID: "my-nova"}, "key-1"
	case protocol.MethodPushSetAppleKey:
		h.apple = params.(protocol.PushAppleKey)
		h.status.Apple = &protocol.PushApple{KeyID: h.apple.KeyID, TeamID: h.apple.TeamID}
	case protocol.MethodPushRemoveAppleKey:
		h.status.Apple = nil
	case protocol.MethodPushSignOut:
		h.status.Phones = h.status.Phones[1:]
	}
	return decodeInto(h.status, result)
}

func TestPushSettings(t *testing.T) {
	bk, st, _, _ := newProjectSettingsTest(t, nil)
	hub := &pushHub{projectSettingsBackend: bk, status: protocol.PushStatus{Phones: []protocol.PushPhone{
		{ID: "p1", Name: "Pixel", SignInID: "token-1", SeenAt: time.Now().Add(-2 * time.Hour), Problem: "Google can't take notifications right now."},
		{ID: "p2", Name: "Fold", SeenAt: time.Now()},
	}}}
	st.Backend = hub
	pg := pages.NewPages()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "notifications")
	}, 1024, 1600)
	t.Cleanup(tt.Close)
	frames := func() { tt.Frame(); tt.Frame() }
	frames()
	shows := func(part string) bool {
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, part) })
	}
	click := func(what string) {
		t.Helper()
		if err := tt.Click(what); err != nil {
			t.Fatalf("click %q: %v; texts=%q", what, err, tt.Texts())
		}
		frames()
	}
	asked := func(want ...string) {
		t.Helper()
		if !slices.Equal(hub.calls, want) {
			t.Fatalf("the hub was asked %q, want %q", hub.calls, want)
		}
		hub.calls = nil
	}
	for _, want := range []string{"also while the app on the phone is closed", "Last connected: 2h ago. Google can't take notifications right now.", "Last connected: Just now."} {
		if !shows(want) {
			t.Errorf("it doesn't say %q: %q", want, tt.Texts())
		}
	}
	if tt.Click("Send a test to Pixel") == nil {
		t.Error("a test without a key")
	}

	click("Set up")
	click("Save key")
	asked() // Nothing is filled in.
	click("Key of the service account (JSON)")
	tt.Type("{secret}")
	frames()
	click("Save key")
	asked() // One of the two is missing.
	if !shows("contents of both files") {
		t.Errorf("with one file: %q", tt.Texts())
	}
	click("google-services.json")
	tt.Type("{app}")
	frames()
	hub.refuse = "The two files are from different projects."
	click("Save key")
	asked("push.setKeys")
	if !shows(hub.refuse) || !shows("Paste the contents") {
		t.Errorf("after a refusal: %q", tt.Texts())
	}
	hub.refuse = ""
	click("Save key")
	asked("push.setKeys")
	if hub.keys != (protocol.PushSetKeysParams{GoogleServices: "{app}", ServiceAccount: "{secret}"}) {
		t.Errorf("the hub got %+v", hub.keys)
	}
	if !shows("project my-nova, with the key key-1") || shows("Paste the contents") {
		t.Errorf("after it is saved: %q", tt.Texts())
	}
	click("Replace key")
	if shows("{secret}") {
		t.Error("the key is still in the form")
	}
	click("Cancel")

	click("Send a test to Pixel")
	asked("push.test p1")
	click("Remove Pixel")
	asked()
	if m := st.Modal; m == nil || !strings.Contains(m.Body, "signed out of the hub") {
		t.Fatalf("it asks %+v", st.Modal)
	}
	st.Modal.OnConfirm()
	frames()
	asked("push.signOut p1 token-1")
	if shows("Pixel") {
		t.Error("the phone is still in the list")
	}
	click("Remove Fold")
	if m := st.Modal; !strings.Contains(m.Body, "stays signed in") {
		t.Errorf("a phone with the hub's own token: %q", m.Body)
	}

	st.PhonePushProblem = "no Google services"
	st.Touch(state.DomainData)
	frames()
	if !shows("only the app itself can notify you: no Google services.") {
		t.Errorf("a phone that Google can't reach: %q", tt.Texts())
	}
	click("Show the thread's title")
	if !st.Preferences.PushHideTitles {
		t.Error("the title stays on")
	}
}

func TestAppleKeySettings(t *testing.T) {
	bk, st, _, _ := newProjectSettingsTest(t, nil)
	hub := &pushHub{projectSettingsBackend: bk, status: protocol.PushStatus{Phones: []protocol.PushPhone{
		{ID: "p1", Name: "iPhone", System: protocol.PushSystemIOS}, {ID: "p2", Name: "Pixel", System: protocol.PushSystemAndroid},
	}}}
	st.Backend = hub
	pg := pages.NewPages()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "notifications")
	}, 1024, 1600)
	t.Cleanup(tt.Close)
	frames := func() { tt.Frame(); tt.Frame() }
	frames()
	click := func(what string) {
		t.Helper()
		if err := tt.Click(what); err != nil {
			t.Fatalf("click %q: %v; texts=%q", what, err, tt.Texts())
		}
		frames()
	}
	shows := func(part string) bool {
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, part) })
	}
	click("Set up: Apple key")
	for _, field := range []struct{ label, text string }{{"Contents of the .p8 file", "{secret}"}, {"Key ID", " ABC123DEFG "}} {
		click(field.label)
		tt.Type(field.text)
		frames()
	}
	click("Save Apple key")
	if len(hub.calls) > 0 || !shows("Fill in the key, its ID and the team ID.") {
		t.Fatalf("without the team ID the hub was asked %q; texts=%q", hub.calls, tt.Texts())
	}
	click("Team ID")
	tt.Type("DEF123GHIJ")
	frames()
	click("Save Apple key")
	if want := (protocol.PushAppleKey{KeyID: "ABC123DEFG", TeamID: "DEF123GHIJ", PrivateKey: "{secret}"}); hub.apple != want {
		t.Fatalf("the hub got %+v", hub.apple)
	}
	if !shows("with the key ABC123DEFG of the team DEF123GHIJ") || shows("Contents of the .p8 file") {
		t.Errorf("after it is saved: %q", tt.Texts())
	}
	click("Replace key: Apple key")
	if shows("{secret}") || shows("DEF123GHIJ") && !shows("of the team DEF123GHIJ") {
		t.Error("the key is still in the form")
	}
	click("Cancel")

	// Only phones that the hub has a key for can be tested.
	if tt.Click("Send a test to Pixel") == nil {
		t.Error("a test for Android with only Apple's key")
	}
	hub.calls = nil
	click("Send a test to iPhone")
	if !slices.Equal(hub.calls, []string{"push.test p1"}) {
		t.Errorf("the hub was asked %q", hub.calls)
	}
	hub.status.Apple.Problem = "Enter it again."
	click("Refresh")
	if tt.Click("Send a test to iPhone") == nil || !shows("Enter it again.") || !shows("Set up") {
		t.Errorf("with a key that the hub can't use: %q", tt.Texts())
	}
	click("Remove the Apple key")
	if m := st.Modal; m == nil || !strings.Contains(m.Body, "to iPhones") {
		t.Fatalf("it asks %+v", m)
	}
	st.Modal.OnConfirm()
	frames()
	if shows("ABC123DEFG") {
		t.Error("the key is still there")
	}
}

// The card asks when the app has connected, not only when it opens.
func TestPushSettingsFollowTheConnection(t *testing.T) {
	bk, st, _, _ := newProjectSettingsTest(t, nil)
	hub := &pushHub{projectSettingsBackend: bk, away: true, status: protocol.PushStatus{Phones: []protocol.PushPhone{{ID: "p1", Name: "Pixel"}}}}
	st.Backend = hub
	pg := pages.NewPages()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, theme.AccentByName(theme.DefaultAccentName))
		pg.RenderSettings(st, "notifications")
	}, 1024, 1600)
	t.Cleanup(tt.Close)
	shows := func(part string) bool {
		tt.Frame()
		tt.Frame()
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, part) })
	}
	if !shows("connected to the hub") || shows("Pixel") {
		t.Fatalf("without a connection: %q", tt.Texts())
	}
	hub.away = false
	st.NoteEventStreamStarted()
	if shows("connected to the hub") || !shows("Pixel") {
		t.Errorf("once it is connected: %q", tt.Texts())
	}
	hub.status.Phones[0].Name = "Fold"
	st.NoteEventStreamStarted()
	if !shows("Fold") {
		t.Errorf("connected again: %q", tt.Texts())
	}
}
