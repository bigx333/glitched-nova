package state

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type prefsHub struct {
	BaseBackend
	err error
}

func (h prefsHub) UpdateSettings(_ context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	return p, h.err
}

// What is typed or chosen meanwhile stays when the hub's preferences come
// (152).
func TestHubPreferencesKeepWhatIsNotSavedYet(t *testing.T) {
	st := NewAppState(prefsHub{})
	hub := protocol.AppPreferences{UserName: "Ada", IssuePrefix: "CAP", CompactAtOverrides: map[string]int64{"a": 1}}
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if st.Preferences.UserName != "Ada" {
		t.Fatalf("the hub's preferences aren't taken: %+v", st.Preferences)
	}
	st.Preferences.UserName = "Ada L" // still being typed
	st.Preferences.CompactAtOverrides["a"] = 2
	hub.IssuePrefix = "NEW" // changed on the phone
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if p := st.Preferences; p.UserName != "Ada L" || p.IssuePrefix != "NEW" || p.CompactAtOverrides["a"] != 2 {
		t.Fatalf("preferences %+v", p)
	}

	// An answer from before a save doesn't undo it.
	asked := st.PreferencesSeq()
	st.SavePreferences(st.Preferences)
	if st.ApplyHubPreferences(hub, asked) {
		t.Fatal("an answer that may be older than the save is taken")
	}
	hub.UserName = "Grace" // now somebody else's change counts again
	st.ApplyHubPreferences(hub, st.PreferencesSeq())
	if st.Preferences.UserName != "Grace" {
		t.Fatalf("name %q", st.Preferences.UserName)
	}
}

// A save that failed is said, and what was chosen stays for the next one
// (153).
func TestFailedSaveOfPreferencesIsSaid(t *testing.T) {
	st := NewAppState(prefsHub{err: errors.New("disk full")})
	st.ApplyHubPreferences(protocol.AppPreferences{}, 0)
	st.Preferences.UserName = "Ada"
	var got error
	st.SavePreferencesThen(st.Preferences, func(err error) { got = err })
	if got == nil || len(st.Toasts) != 1 || st.Toasts[0].Body != "disk full" {
		t.Fatalf("told %v, toasts %+v", got, st.Toasts)
	}
	st.ApplyHubPreferences(protocol.AppPreferences{}, st.PreferencesSeq())
	if st.Preferences.UserName != "Ada" {
		t.Fatal("what was chosen is gone")
	}
}

// heldPrefsHub answers a save when the test says so.
type heldPrefsHub struct {
	BaseBackend
	asked chan string
	free  chan struct{}
}

func (h heldPrefsHub) UpdateSettings(ctx context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	h.asked <- p.UserName
	select {
	case <-h.free:
		return p, nil
	case <-ctx.Done():
		return p, ctx.Err()
	}
}

// A save belongs to the hub it was made on: one that waits isn't sent to the
// next hub, and a late answer doesn't pass for what the next hub has.
func TestPreferencesAreSavedOnTheirHub(t *testing.T) {
	newHub := func() heldPrefsHub { return heldPrefsHub{asked: make(chan string, 4), free: make(chan struct{}, 4)} }
	a, b := newHub(), newHub()
	st := NewAppState(a)
	answers := make(chan func(), 4)
	st.asyncDispatch = func(fn func()) { answers <- fn }
	var told []string
	save := func(name string) {
		st.Preferences.UserName = name
		st.SavePreferencesThen(st.Preferences, func(error) { told = append(told, name) })
	}
	asked := func(h heldPrefsHub) string {
		select {
		case name := <-h.asked:
			return name
		case <-time.After(5 * time.Second):
			t.Fatalf("no save came: a got %d more, b %d", len(a.asked), len(b.asked))
			return ""
		}
	}
	answer := func() {
		select {
		case apply := <-answers:
			apply()
		case <-time.After(5 * time.Second):
			t.Fatalf("no answer came: a got %d saves, b %d", len(a.asked), len(b.asked))
		}
	}
	st.ApplyHubPreferences(protocol.AppPreferences{}, 0)
	save("first on a")
	asked(a)
	save("waits on a")

	st.ResetForHubSwitch()
	st.Backend = b
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "b's own"}, st.PreferencesSeq())
	a.free <- struct{}{}
	a.free <- struct{}{}
	answer()
	answer()
	if got := asked(a); got != "waits on a" || len(b.asked) != 0 {
		t.Fatalf("a was sent %q, b %d saves", got, len(b.asked))
	}
	if st.hubPrefs.UserName != "b's own" || len(told) != 0 {
		t.Fatalf("the hub is taken to have %q, told %q", st.hubPrefs.UserName, told)
	}

	save("on b")
	b.free <- struct{}{}
	answer()
	if got := asked(b); got != "on b" || st.hubPrefs.UserName != "on b" || len(told) != 1 {
		t.Fatalf("b was sent %q and is taken to have %q, told %q", got, st.hubPrefs.UserName, told)
	}
}

// Another window changes the same provider after the hub accepted our save,
// but before the answer reaches this window.
func TestLateSandboxSizeSaveKeepsNewerPreferences(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 1)}
	st, _, answers := slowAutomations(hub)
	const boat = protocol.SandboxProviderBoat
	read := func(size string) {
		t.Helper()
		prefs := protocol.AppPreferences{SandboxDefaultSizes: map[protocol.SandboxProviderID]string{boat: size}}
		if !st.ApplyHubPreferences(prefs, st.PreferencesSeq()) {
			t.Fatal("hub update was not applied")
		}
	}
	read("small")
	st.SaveSandboxDefaultSize(boat, "large", nil)
	hub.wantAsked(t, protocol.MethodSettingsUpdate)
	read("xlarge")
	hub.answer <- nil
	(<-answers)()
	if shown, known := st.Preferences.SandboxDefaultSizes[boat], st.hubPrefs.SandboxDefaultSizes[boat]; shown != "xlarge" || known != "xlarge" || hub.reads != 1 {
		t.Fatalf("late reply left size %q on screen, %q in cache and requested %d refreshes", shown, known, hub.reads)
	}
	read("small")
	if got := st.Preferences.SandboxDefaultSizes[boat]; got != "small" {
		t.Fatalf("size after refresh = %q", got)
	}
}

func TestPreferencesPatchAppliesOnlyAcceptedFields(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 1)}
	st, _, answers := slowAutomations(hub)
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Ada", IssuePrefix: "OLD"}, 0)
	st.Preferences.CaptainPrompt = "unsaved"
	check := func(name, prefix string) {
		t.Helper()
		if st.Preferences.UserName != name || st.hubPrefs.UserName != name || st.Preferences.IssuePrefix != prefix || st.hubPrefs.IssuePrefix != prefix {
			t.Fatalf("shown %q/%q, known %q/%q", st.Preferences.UserName, st.Preferences.IssuePrefix, st.hubPrefs.UserName, st.hubPrefs.IssuePrefix)
		}
		if st.Preferences.CaptainPrompt != "unsaved" || st.hubPrefs.CaptainPrompt != "" || hub.reads != 0 {
			t.Fatal("patch changed an unrelated preference or requested an unnecessary refresh")
		}
	}
	for _, reply := range []error{errors.New("refused"), nil} {
		st.SavePreferencesPatch(map[string]any{"userName": "Grace", "issuePrefix": "NEW"}, nil)
		hub.wantAsked(t, protocol.MethodSettingsUpdate)
		if got := <-hub.patches; got != `{"issuePrefix":"NEW","userName":"Grace"}` {
			t.Fatalf("sent %s", got)
		}
		check("Ada", "OLD")
		hub.answer <- reply
		(<-answers)()
		if reply != nil {
			check("Ada", "OLD")
		}
	}
	check("Grace", "NEW")
}

type sizeHub struct {
	heldPrefsHub
}

func (h sizeHub) Call(_ context.Context, method string, params, _ any) error {
	if method != protocol.MethodSettingsUpdate {
		return errors.New("unexpected call")
	}
	h.asked <- string(params.(protocol.SettingsUpdateParams).Patch)
	return nil
}

// While another preference is being saved, changes to two providers must
// both reach the hub, even if an ordinary save also follows them.
func TestSandboxDefaultSizeSaves(t *testing.T) {
	hub := sizeHub{heldPrefsHub{asked: make(chan string, 8), free: make(chan struct{}, 2)}}
	st := NewAppState(hub)
	answers := make(chan func(), 4)
	st.asyncDispatch = func(fn func()) { answers <- fn }
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "first"}, 0)
	st.SavePreferences(st.Preferences)
	select {
	case <-hub.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the first save did not start")
	}
	st.SaveSandboxDefaultSize(protocol.SandboxProviderBoat, "large", nil)
	st.SaveSandboxDefaultSize(protocol.SandboxProviderDocker, "small", nil)
	st.Preferences.UserName = "last"
	st.SavePreferences(st.Preferences)
	close(hub.free)
	for range 4 {
		select {
		case apply := <-answers:
			apply()
		case <-time.After(5 * time.Second):
			t.Fatal("a size change or ordinary save was lost")
		}
	}
	for _, want := range []string{`{"sandboxDefaultSizes":{"boat":"large"}}`, `{"sandboxDefaultSizes":{"docker":"small"}}`, "last"} {
		select {
		case got := <-hub.asked:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		default:
			t.Fatalf("missing %q", want)
		}
	}
	// The next refresh must still take sizes changed by another app.
	st.ApplyHubPreferences(protocol.AppPreferences{SandboxDefaultSizes: map[protocol.SandboxProviderID]string{"boat": "small"}}, st.PreferencesSeq())
	if sizes := st.Preferences.SandboxDefaultSizes; len(sizes) != 1 || sizes["boat"] != "small" {
		t.Fatalf("stale defaults after refresh: %v", sizes)
	}
}

// folderHub refuses the folder "/bad", and answers when the test says so.
type folderHub struct {
	BaseBackend
	asked chan string
	free  chan struct{}
}

func (h folderHub) UpdateSettings(_ context.Context, p protocol.AppPreferences) (protocol.AppPreferences, error) {
	h.asked <- "name " + p.UserName
	<-h.free
	return p, nil
}

func (h folderHub) SetWorktreeFolder(_ context.Context, folder string) error {
	h.asked <- "folder " + folder
	<-h.free
	if folder == "/bad" {
		return errors.New("not a folder")
	}
	return nil
}

// Settings changed while folders are on their way neither replace them nor
// bring the old one back, and each folder is told its own answer (CAP-172).
func TestWorktreeFolderIsSavedBesideOtherSettings(t *testing.T) {
	hub := folderHub{asked: make(chan string, 8), free: make(chan struct{}, 8)}
	st := NewAppState(hub)
	answers := make(chan func(), 8)
	st.asyncDispatch = func(fn func()) { answers <- fn }
	st.ApplyHubPreferences(protocol.AppPreferences{WorktreeFolder: "/old"}, 0)
	told := map[string]error{}
	folder := func(f string) { st.SaveWorktreeFolder(f, func(err error) { told[f] = err }) }
	name := func(n string) {
		st.Preferences.UserName = n
		st.SavePreferences(st.Preferences)
	}
	next := func(want string) {
		t.Helper()
		select {
		case got := <-hub.asked:
			if got != want {
				t.Fatalf("the hub got %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the hub never got %q", want)
		}
	}

	name("A")
	next("name A")
	folder("/new")
	name("B")
	folder("/bad")
	name("C") // instead of B
	for range 4 {
		hub.free <- struct{}{}
	}
	next("folder /new")
	next("name C")
	next("folder /bad")
	if st.Preferences.WorktreeFolder != "/old" || len(told) != 0 {
		t.Fatalf("before the hub's answer: folder %q, told %v", st.Preferences.WorktreeFolder, told)
	}
	for range 4 {
		select {
		case apply := <-answers:
			apply()
		case <-time.After(5 * time.Second):
			t.Fatal("an answer is missing")
		}
	}
	if got := st.Preferences; got.WorktreeFolder != "/new" || got.UserName != "C" || st.hubPrefs.WorktreeFolder != "/new" {
		t.Fatalf("folder %q, name %q, the hub is taken to have %q", got.WorktreeFolder, got.UserName, st.hubPrefs.WorktreeFolder)
	}
	if err, ok := told["/new"]; !ok || err != nil || told["/bad"] == nil || len(st.Toasts) != 1 {
		t.Fatalf("told %v, toasts %+v", told, st.Toasts)
	}
}

// A full save made before a patch is confirmed must not undo the patch, or
// make a subsequent edit on another device look like an unsaved local change.
type fieldHub struct{ *patchHub }

func (h fieldHub) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	return prefs, nil
}

func TestPreferenceFieldsWaitForTheirOwnAnswer(t *testing.T) {
	hub := fieldHub{&patchHub{slowHub: newSlowHub(), patches: make(chan string, 3)}}
	st, _, answers := slowAutomations(hub)
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Old", IssuePrefix: "OLD"}, 0)
	var results []error
	done := func(err error) { results = append(results, err) }
	st.SavePreferencesPatch(map[string]any{"userName": "Ada"}, done)
	hub.wantAsked(t, protocol.MethodSettingsUpdate)
	st.SavePreferencesPatch(map[string]any{"issuePrefix": "NEW"}, done)
	st.Preferences.GitSign = true
	st.SavePreferencesThen(st.Preferences, done)
	if st.Preferences.UserName != "Old" || st.Preferences.IssuePrefix != "OLD" || len(results) != 0 {
		t.Fatal("an unconfirmed edit reached shared preferences")
	}

	refused := errors.New("no")
	hub.answer <- nil
	hub.answer <- refused
	for range 3 {
		select {
		case apply := <-answers:
			apply()
		case <-time.After(5 * time.Second):
			t.Fatal("missing save result")
		}
	}
	if len(results) != 3 || results[0] != nil || results[1] != refused || results[2] != nil {
		t.Fatalf("save results %v", results)
	}
	if len(hub.patches) != 2 || <-hub.patches != `{"userName":"Ada"}` || <-hub.patches != `{"issuePrefix":"NEW"}` {
		t.Fatal("the hub did not get two independent patches")
	}
	if p := st.Preferences; p.UserName != "Ada" || p.IssuePrefix != "OLD" || !p.GitSign {
		t.Fatalf("after saves: name %q, prefix %q, signing %v", p.UserName, p.IssuePrefix, p.GitSign)
	}
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Grace", IssuePrefix: "HUB"}, st.PreferencesSeq())
	if st.Preferences.UserName != "Grace" || st.Preferences.IssuePrefix != "HUB" {
		t.Fatal("a confirmed or refused edit hid a later update from the hub")
	}
}

func TestLatePreferencePatchKeepsNewerHubValues(t *testing.T) {
	hub := &patchHub{slowHub: newSlowHub(), patches: make(chan string, 1)}
	st, _, answers := slowAutomations(hub)
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Old"}, 0)
	st.SavePreferencesPatch(map[string]any{"userName": "Sent"}, nil)
	hub.wantAsked(t, protocol.MethodSettingsUpdate)

	// The other window saved after ours, but its update arrived first.
	if !st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Newer"}, st.PreferencesSeq()) {
		t.Fatal("the other window's update was not applied")
	}
	hub.answer <- nil
	select {
	case apply := <-answers:
		apply()
	case <-time.After(5 * time.Second):
		t.Fatal("missing save result")
	}
	if st.Preferences.UserName != "Newer" || st.hubPrefs.UserName != "Newer" || hub.reads != 1 {
		t.Fatalf("after late success: showing %q, cached %q, refreshes %d", st.Preferences.UserName, st.hubPrefs.UserName, hub.reads)
	}
	st.ApplyHubPreferences(protocol.AppPreferences{UserName: "Current"}, st.PreferencesSeq())
	if st.Preferences.UserName != "Current" {
		t.Fatalf("after refresh: showing %q", st.Preferences.UserName)
	}
}
