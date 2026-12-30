package pulls

import (
	"cmp"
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
	started := time.Now()
	failed := make(map[string]error)
	left, queue := len(projects), projects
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
			res, err = st.Backend.ListPulls(ctx, protocol.PRListParams{ProjectID: id, Refresh: refresh})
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
func LoadMissing(st *state.AppState, now time.Time) {
	var due []string
	for _, id := range listedProjects(st) {
		sync := st.ProjectPullsSync(id)
		if sync.Loading || now.Before(sync.RetryAt) || (!sync.FetchedAt.IsZero() && !sync.Stale) {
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
		st.PushToast(state.ToastSuccess, "Pull requests synced", "Updated from gh CLI")
	})
}

// folderMissing reports whether a project's list failed because its folder is
// gone. Asking again doesn't help then, so it is told apart from a failure.
func folderMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), protocol.ProjectFolderMissing)
}

// listProblem says which projects' lists failed and why. A project that
// isn't on GitHub, or whose folder is gone, has none, which is no failure.
func listProblem(st *state.AppState, failed map[string]error) string {
	var out []string
	for _, pr := range st.Projects {
		if err := failed[pr.ID]; err != nil && !strings.Contains(err.Error(), "no GitHub repository") && !folderMissing(err) {
			out = append(out, pr.Name+": "+err.Error())
		}
	}
	return strings.Join(out, "\n")
}

// ListState is how the lists behind the page stand.
type ListState struct {
	Loading bool // a project has no list yet
	Asking  bool // a list is on its way
	Problem string
	Missing string // names the projects whose folder is gone, or ""
}

// ListStateOf sums up the lists of all projects.
func ListStateOf(st *state.AppState) ListState {
	var ls ListState
	failed := make(map[string]error)
	var missing []string
	for _, id := range listedProjects(st) {
		sync := st.ProjectPullsSync(id)
		ls.Loading = ls.Loading || (sync.Loading && sync.FetchedAt.IsZero())
		ls.Asking = ls.Asking || sync.Loading
		failed[id] = sync.Err
	}
	for _, pr := range st.Projects {
		if folderMissing(failed[pr.ID]) {
			missing = append(missing, pr.Name)
		}
	}
	if len(missing) > 0 {
		ls.Missing = "Not listed, as the project's folder is missing: " + strings.Join(missing, ", ")
	}
	ls.Problem = listProblem(st, failed)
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

// checkState says how a CI check stands: passed, failed, still to come or,
// for one that was skipped or called off, neither.
func checkState(chk protocol.PullCheck) theme.Tone {
	switch strings.ToLower(chk.Conclusion) {
	case "success":
		return theme.ToneSuccess
	case "failure", "timed_out", "action_required", "startup_failure":
		return theme.ToneDanger
	case "", "pending":
		return theme.ToneWarning
	}
	return theme.ToneNeutral
}

// SummarizeChecks counts the checks that are fine and those that failed.
func SummarizeChecks(checks []protocol.PullCheck) (passed, failed int) {
	for _, chk := range checks {
		switch checkState(chk) {
		case theme.ToneSuccess, theme.ToneNeutral:
			passed++
		case theme.ToneDanger:
			failed++
		}
	}
	return passed, failed
}

// ChecksBadge sums up a pull request's checks: failed ones first, then whether
// some still run. The label is "" without checks.
func ChecksBadge(checks []protocol.PullCheck) (label string, tone theme.Tone, icon string) {
	passed, failed := SummarizeChecks(checks)
	switch {
	case len(checks) == 0:
		return "", theme.ToneNeutral, ""
	case failed > 0:
		return fmt.Sprintf("%d failed", failed), theme.ToneDanger, ""
	case passed < len(checks):
		return fmt.Sprintf("%d/%d", passed, len(checks)), theme.ToneWarning, "clock"
	}
	return fmt.Sprintf("%d/%d", passed, len(checks)), theme.ToneSuccess, "checkmark"
}

// CheckTone returns the tone and icon of a CI check.
func CheckTone(chk protocol.PullCheck) (theme.Tone, string) {
	tone := checkState(chk)
	switch tone {
	case theme.ToneSuccess:
		return tone, "checkmark"
	case theme.ToneDanger:
		return tone, "xmark"
	case theme.ToneWarning:
		return tone, "clock"
	}
	return tone, "minus"
}

// Conflicts says whether a pull request can be merged as far as its content
// goes, or "" if GitHub doesn't say.
func Conflicts(pr *protocol.PullRequest) string {
	switch strings.ToUpper(pr.Mergeable) {
	case "MERGEABLE":
		return "None"
	case "CONFLICTING":
		return "With " + cmp.Or(pr.BaseBranch, "the base branch")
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
// tells of a change.
func KeepListed(st *state.AppState) {
	c := ui.Current()
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData)
	}, func(_, _ uint64) {
		LoadMissing(st, c.Now())
	})
	c.Post(func() { LoadMissing(st, c.Now()) })
}
