package pulls

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// listsAtOnce is how many projects are listed at once: each is a run of gh.
const listsAtOnce = 3

// listedProjects are the projects whose pull requests the hub can list: those
// with a folder on its own machine.
func listedProjects(st *state.AppState) []string {
	var ids []string
	for _, pr := range st.Projects {
		if pr.RootPath != "" && !st.IsRemoteHost(pr.HostID) {
			ids = append(ids, pr.ID)
		}
	}
	return ids
}

// list lists the pull requests of projects, a few at a time, and calls
// done with those that failed.
func list(st *state.AppState, projects []string, now time.Time, refresh bool, done func(failed map[string]error)) {
	started, hub := time.Now(), st.PinHub() // the projects are of this hub
	failed := make(map[string]error)
	left, queue := len(projects), projects
	for _, id := range projects { // also those that wait their turn, so that nothing else asks for them
		st.ProjectPullsSync(id).Loading = true
	}
	st.Touch(state.DomainData) // the pages say that they load
	var next func()
	next = func() {
		if len(queue) == 0 {
			return
		}
		id := queue[0]
		queue = queue[1:]
		finish := st.StartPullsSync(id)
		var res protocol.PRListResult
		st.RunAsync(30*time.Second, func(ctx context.Context) error {
			var err error
			res, err = hub.ListPulls(ctx, protocol.PRListParams{ProjectID: id, Refresh: refresh})
			return err
		}, func(err error) {
			if !finish(now.Add(time.Since(started)), res, err) {
				return
			}
			if err != nil {
				failed[id] = err
			}
			if left--; left == 0 && done != nil {
				done(failed)
			}
			next()
		})
	}
	for range min(listsAtOnce, len(projects)) {
		next()
	}
}

// LoadMissing lists the projects that have no list yet, or whose list
// the hub has told of a change in.
func LoadMissing(st *state.AppState, now time.Time) { loadOlder(st, now, 0) }

// loadOlder is LoadMissing that also lists the projects whose list is older
// than age, if age isn't 0.
func loadOlder(st *state.AppState, now time.Time, age time.Duration) {
	var due []string
	for _, id := range listedProjects(st) {
		sync := st.ProjectPullsSync(id)
		if sync.Loading || now.Before(sync.RetryAt) || (!sync.FetchedAt.IsZero() && !sync.Stale && (age == 0 || now.Sub(sync.FetchedAt) < age)) {
			continue
		}
		due = append(due, id)
	}
	if len(due) > 0 {
		list(st, due, now, false, nil)
	}
}

// Refresh lists every project again, with one message at the end.
func Refresh(st *state.AppState, now time.Time) {
	projects := listedProjects(st)
	projects = slices.DeleteFunc(projects, func(id string) bool { return st.ProjectPullsSync(id).Loading })
	if len(projects) == 0 {
		return
	}
	list(st, projects, now, true, func(failed map[string]error) {
		if why := listProblem(st, failed); why != "" {
			st.PushToast(state.ToastError, "Some pull requests were not refreshed", why)
			return
		}
		if gone := foldersMissing(st, failed); len(gone) == len(projects) {
			return // The page says why there is nothing.
		}
		st.PushToast(state.ToastSuccess, "Pull requests synced", "Updated from gh CLI")
	})
}

// listProblem says which projects' lists failed and why. A project that
// isn't on GitHub has none, which is no failure, and foldersMissing has those
// whose folder is gone.
func listProblem(st *state.AppState, failed map[string]error) string {
	var out []string
	for _, pr := range st.Projects {
		if err := failed[pr.ID]; err != nil && !strings.Contains(err.Error(), "no GitHub repository") && !folderMissing(err) {
			out = append(out, pr.Name+": "+err.Error())
		}
	}
	return strings.Join(out, "\n")
}

func folderMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), protocol.RepoFolderMissing)
}

// foldersMissing names the projects whose folder is gone. Asking again doesn't
// bring it back, so the page says it and a refresh doesn't.
func foldersMissing(st *state.AppState, failed map[string]error) []string {
	var names []string
	for _, pr := range st.Projects {
		if folderMissing(failed[pr.ID]) {
			names = append(names, pr.Name)
		}
	}
	return names
}

func missingText(names []string) string {
	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return "The folder of " + names[0] + " is missing on the hub's machine."
	default:
		return "The folders of " + strings.Join(names[:n-1], ", ") + " and " + names[n-1] + " are missing on the hub's machine."
	}
}

// ListState is how the lists behind the page stand.
type ListState struct {
	Loading bool // a project has no list yet
	Asking  bool // a list is on its way
	Problem string
	Missing string // which projects' folders are gone
}

// ListStateOf sums up the lists of all projects.
func ListStateOf(st *state.AppState) ListState {
	var ls ListState
	failed := make(map[string]error)
	for _, id := range listedProjects(st) {
		sync := st.ProjectPullsSync(id)
		ls.Loading = ls.Loading || (sync.Loading && sync.FetchedAt.IsZero())
		ls.Asking = ls.Asking || sync.Loading
		failed[id] = sync.Err
	}
	ls.Problem = listProblem(st, failed)
	ls.Missing = missingText(foldersMissing(st, failed))
	return ls
}

// Counts has how many pull requests each filter shows.
type Counts struct {
	Open, Draft, Merged, All int
}

// Count counts pulls by filter.
func Count(pulls []protocol.PullRequest) Counts {
	var c Counts
	c.All = len(pulls)
	for _, pr := range pulls {
		switch {
		case pr.State == protocol.PullStateMerged:
			c.Merged++
		case pr.Draft || pr.State == protocol.PullStateDraft:
			c.Draft++
		case pr.State == protocol.PullStateOpen:
			c.Open++
		}
	}
	return c
}

// Filtered returns the pulls that pass the filter and the search.
func (m *State) Filtered(pulls []protocol.PullRequest) []protocol.PullRequest {
	filterTab := m.Filter.Get()
	search := m.Search.Get()
	out := make([]protocol.PullRequest, 0, len(pulls))
	for _, pr := range pulls {
		switch filterTab {
		case FilterOpen:
			if pr.State != protocol.PullStateOpen || pr.Draft {
				continue
			}
		case FilterDraft:
			if !pr.Draft && pr.State != protocol.PullStateDraft {
				continue
			}
		case FilterMerged:
			if pr.State != protocol.PullStateMerged {
				continue
			}
		}
		if !state.MatchesQuery(search, pr.Title, pr.RepoFullName, pr.HeadBranch, pr.BaseBranch, pr.Author) {
			continue
		}
		out = append(out, pr)
	}
	return out
}

// StateTone returns the tone of a pull request's state: success while
// open, the complete hue once merged, danger once closed, neutral as draft.
func StateTone(pal theme.Palette, pr protocol.PullRequest) theme.ToneColors {
	switch {
	case pr.State == protocol.PullStateMerged:
		return pal.Tint(pal.Complete)
	case pr.State == protocol.PullStateClosed:
		return pal.Tone(theme.ToneDanger)
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return pal.Tone(theme.ToneNeutral)
	}
	return pal.Tone(theme.ToneSuccess)
}

// StateLabel names the state of a pull request.
func StateLabel(pr protocol.PullRequest) string {
	switch {
	case pr.State == protocol.PullStateMerged:
		return "Merged"
	case pr.State == protocol.PullStateClosed:
		return "Closed"
	case pr.Draft || pr.State == protocol.PullStateDraft:
		return "Draft"
	}
	return "Open"
}

type checkState int

const (
	checkPending checkState = iota
	checkPassed
	checkSkipped // which holds nothing up
	checkFailed
)

// stateOfCheck reads a check as the hub's autopilot does: what has no known
// end isn't over yet.
func stateOfCheck(chk protocol.PullCheck) checkState {
	switch strings.ToLower(chk.Conclusion) {
	case "success":
		return checkPassed
	case "neutral", "skipped":
		return checkSkipped
	case "failure", "cancel", "cancelled", "timed_out", "action_required", "startup_failure", "stale":
		return checkFailed
	}
	return checkPending
}

// ChecksSummary is what a row of the list says about the checks.
type ChecksSummary struct {
	Tone   theme.Tone
	Icon   string
	Label  string // "" without checks
	Spoken string // the label for a screen reader
	Failed int
	// Pending aren't over yet.
	Pending int
}

// SummarizeChecks sums up checks: failed as soon as one did, passed only once
// all are over.
func SummarizeChecks(checks []protocol.PullCheck) ChecksSummary {
	if len(checks) == 0 {
		return ChecksSummary{}
	}
	var n [checkFailed + 1]int
	for _, chk := range checks {
		n[stateOfCheck(chk)]++
	}
	if failed := n[checkFailed]; failed > 0 {
		text := fmt.Sprintf("%d failed", failed)
		return ChecksSummary{Tone: theme.ToneDanger, Icon: "xmark", Label: text, Spoken: "checks " + text, Failed: failed, Pending: n[checkPending]}
	}
	label := fmt.Sprintf("%d/%d", n[checkPassed]+n[checkSkipped], len(checks))
	if n[checkPending] > 0 {
		return ChecksSummary{Tone: theme.ToneWarning, Icon: "clock", Label: label, Spoken: "checks " + label + ", not finished", Pending: n[checkPending]}
	}
	return ChecksSummary{Tone: theme.ToneSuccess, Icon: "checkmark", Label: label, Spoken: "checks " + label}
}

// CheckTone returns the tone and icon of a CI check.
func CheckTone(chk protocol.PullCheck) (theme.Tone, string) {
	switch stateOfCheck(chk) {
	case checkPassed:
		return theme.ToneSuccess, "checkmark"
	case checkSkipped:
		return theme.ToneNeutral, "minus"
	case checkFailed:
		return theme.ToneDanger, "xmark"
	}
	return theme.ToneWarning, "clock"
}

// Mergeable says in words whether GitHub can merge pr, "" if it didn't say.
func Mergeable(pr *protocol.PullRequest) string {
	switch pr.Mergeable {
	case "":
		return ""
	case "MERGEABLE":
		return "Yes"
	case "CONFLICTING":
		return "No, conflicts"
	}
	return "Not known yet"
}

// Conflicts is "Conflicts with main" for an open pull request that can't be
// merged as it is, and "" for others.
func Conflicts(pr *protocol.PullRequest) string {
	if IsOpen(pr) && pr.Mergeable == "CONFLICTING" {
		return "Conflicts with " + pr.BaseBranch
	}
	return ""
}

// FailedChecks is such as "2 checks failed" for an open pull request, or "".
func FailedChecks(pr *protocol.PullRequest) string {
	if n := SummarizeChecks(pr.Checks).Failed; n > 0 && IsOpen(pr) {
		return protocol.CountOf(n, "check") + " failed"
	}
	return ""
}

// Group is the pull requests of one state.
type Group struct {
	Key, Title string
	Dot        style.Color
	Items      []protocol.PullRequest
}

// Groups splits list by state, in the order they are shown in.
func Groups(p theme.Palette, list []protocol.PullRequest) []Group {
	groups := []Group{
		{Key: "open", Title: "Open", Dot: p.Tone(theme.ToneSuccess).Solid},
		{Key: "draft", Title: "Draft", Dot: p.TextFaint},
		{Key: "merged", Title: "Merged", Dot: p.Complete},
		{Key: "closed", Title: "Closed", Dot: p.Tone(theme.ToneDanger).Solid},
	}
	for _, pr := range list {
		i := slices.IndexFunc(groups, func(g Group) bool { return g.Title == StateLabel(pr) })
		groups[i].Items = append(groups[i].Items, pr)
	}
	return slices.DeleteFunc(groups, func(g Group) bool { return len(g.Items) == 0 })
}

// KeepListed lists the projects that have no list yet, now and when the hub
// tells of a change. Without a connection it waits for one.
func KeepListed(st *state.AppState) { keepListed(st, 0) }

// KeepCurrent is KeepListed for a page that says how pull requests stand: what
// was merged on GitHub reaches the hub without a hint. The first look
// lists again what is older than the desktop's Overview lets it get.
func KeepCurrent(st *state.AppState) { keepListed(st, state.PullsRefreshInterval) }

func keepListed(st *state.AppState, age time.Duration) {
	c := ui.Current()
	load := func() {
		if !st.HubSwitching && st.Connection != state.ConnReconnecting && st.Connection != state.ConnDisconnected {
			first := age
			age = 0
			loadOlder(st, c.Now(), first)
		}
	}
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainConnection)
	}, func(_, _ uint64) { load() })
	c.Post(load)
}
