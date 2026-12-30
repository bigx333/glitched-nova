package pages_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const syncSwitch = "Sync issues with GitHub: Alpha"

type syncHub struct {
	*projectSettingsBackend
	offer protocol.GitHubSyncOffer
	err   error
	took  []protocol.GitHubSyncStartParams
	off   int
}

func (h *syncHub) Call(ctx context.Context, method string, params, result any) error {
	switch method {
	case protocol.MethodProjectGitHubSyncOffer:
		if h.err != nil {
			return h.err
		}
		return decodeInto(h.offer, result)
	case protocol.MethodProjectGitHubSyncStart:
		if h.err != nil {
			return h.err
		}
		h.took = append(h.took, params.(protocol.GitHubSyncStartParams))
		return decodeInto(protocol.Project{ID: "p1", GitHubIssues: &protocol.GitHubIssueSync{Enabled: true, Repo: h.offer.Repo, Account: h.offer.Account}}, result)
	case protocol.MethodProjectGitHubSyncStop:
		if h.err != nil {
			return h.err
		}
		h.off++
		return decodeInto(protocol.Project{ID: "p1"}, result)
	}
	return h.projectSettingsBackend.Call(ctx, method, params, result)
}

// openSyncSettings opens a project's settings, and returns a click that waits.
func openSyncSettings(t *testing.T, offer protocol.GitHubSyncOffer) (*syncHub, *state.AppState, func(string), func(string) bool) {
	bk, st, _, tt := newProjectSettingsTest(t, []protocol.Project{{ID: "p1", Name: "Alpha", RootPath: "/Users/dev/alpha"}})
	hub := &syncHub{projectSettingsBackend: bk, offer: offer}
	st.Backend = hub
	click := func(what string) {
		t.Helper()
		if err := tt.Click(what); err != nil {
			t.Fatalf("click %q: %v; texts=%q", what, err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	click("/Users/dev/alpha")
	return hub, st, click, func(part string) bool {
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, part) })
	}
}

func TestIssueSyncAsksBeforeItPublishes(t *testing.T) {
	offer := protocol.GitHubSyncOffer{Repo: "o/r", RepoID: 5, Account: "ann", IssuesHere: 3, CommentsHere: 1, IssuesThere: 100, CommentsThere: 7, MoreThere: true}
	hub, st, click, shows := openSyncSettings(t, offer)
	if !shows("While it is off, nothing is read") {
		t.Fatal("it isn't off at first")
	}
	click(syncSwitch)
	if len(hub.took) != 0 || st.Projects[0].GitHubIssues != nil {
		t.Fatal("the switch alone turned it on")
	}
	for _, want := range []string{"o/r is public on GitHub", "as ann", "Issues from before stay where they are", "That includes what agents write", "Everybody can read this repository"} {
		if !shows(want) {
			t.Errorf("it doesn't say %q", want)
		}
	}
	click("Existing ones too")
	if !shows("3 issues and 1 comment go from Nova to GitHub, and at least 100 issues and 7 comments come") {
		t.Error("the counts are missing")
	}
	click("Turn on and publish")
	if len(hub.took) != 1 || hub.took[0] != (protocol.GitHubSyncStartParams{ProjectID: "p1", RepoID: 5, Account: "ann", Existing: true}) {
		t.Fatalf("asked for %+v", hub.took)
	}
	if !shows("On with o/r, as ann") || shows("Turn on and publish") {
		t.Fatal("it doesn't show that it is on")
	}
	click(syncSwitch)
	if hub.off != 1 || !shows("While it is off, nothing is read") {
		t.Fatalf("turned off %d times", hub.off)
	}
}

func TestIssueSyncStartsWithNewOnes(t *testing.T) {
	hub, _, click, shows := openSyncSettings(t, protocol.GitHubSyncOffer{Repo: "o/r", RepoID: 5, Private: true, Account: "ann", Linked: 2})
	click(syncSwitch)
	if shows("Everybody can read") || !shows("2 issues that synced before will sync again") {
		t.Error("wrong terms for a private repository that synced before")
	}
	click("Existing ones too")
	click("Cancel")
	if shows("Turn on") || len(hub.took) != 0 {
		t.Fatal("Cancel didn't close it")
	}
	click(syncSwitch)
	click("Turn on")
	if len(hub.took) != 1 || hub.took[0].Existing {
		t.Fatalf("asked for %+v", hub.took)
	}
}

func TestIssueSyncSaysWhatIsWrong(t *testing.T) {
	hub, st, click, shows := openSyncSettings(t, protocol.GitHubSyncOffer{Repo: "o/r", Private: true, Account: "ann"})
	hub.err = errors.New("unknown RPC method: project.gitHubSyncOffer")
	click(syncSwitch)
	if !shows("The hub runs an older version of Nova") || shows("RPC") || shows("Turn on") {
		t.Fatal("wrong words for an older hub")
	}
	hub.err = nil
	click("Check again")
	hub.err = errors.New("The repository has changed since you looked.")
	click("Turn on")
	if !shows("has changed since you looked") || shows("Turn on") || st.Projects[0].GitHubIssues != nil {
		t.Fatal("one could go on with an old offer")
	}
	// The hub's words come without the code that it sends with them.
	const why = "The project's folder /alpha isn't on studio any more."
	hub.err = fmt.Errorf("asking: %w", protocol.NewRPCError(protocol.ErrCodePrecondition, why, false))
	click("Check again")
	if !shows(why) || shows("precondition_failed") || shows("asking") {
		t.Fatal("the hub's words aren't shown as they are")
	}
	hub.err = nil
	click("Check again")
	hub.err = protocol.NewRPCError(protocol.ErrCodeUnsupported, "This is the copy on vm.", false)
	click("Turn on")
	if !shows("This is the copy on vm.") || shows("unsupported") {
		t.Fatal("the hub's words after a start aren't shown as they are")
	}
	// A problem that comes later.
	st.Projects[0].GitHubIssues = &protocol.GitHubIssueSync{Repo: "o/r", Problem: "The repository became public."}
	st.Touch(state.DomainData)
	click("Cancel")
	if !shows("The repository became public.") {
		t.Fatal("the reason isn't shown")
	}
}

// The switch shows what the hub says, also if turning it off failed.
func TestIssueSyncStaysOnUntilTheHubSaysOff(t *testing.T) {
	hub, st, click, shows := openSyncSettings(t, protocol.GitHubSyncOffer{Repo: "o/r", Private: true, Account: "ann"})
	click(syncSwitch)
	click("Turn on")
	hub.err = protocol.NewRPCError(protocol.ErrCodeInternal, "The hub didn't answer.", false)
	click(syncSwitch)
	if n := len(st.Toasts); n == 0 || st.Toasts[n-1].Body != "The hub didn't answer." {
		t.Fatalf("toasts: %+v", st.Toasts)
	}
	if !shows("On with o/r") || !hasToast(st, state.ToastError, "The sync with GitHub may still be on") {
		t.Fatalf("toasts: %+v", st.Toasts)
	}
	hub.err = nil
	click(syncSwitch)
	if hub.off != 1 || shows("On with o/r") {
		t.Fatalf("turned off %d times", hub.off)
	}
}
