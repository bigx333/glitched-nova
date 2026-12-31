package git

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"glitched-nova/internal/protocol"
)

var (
	// ErrGHNotFound is returned when the `gh` CLI binary is not installed on PATH.
	ErrGHNotFound = errors.New("gh: GitHub CLI (gh) is not installed")
	// ErrGHNotAuthenticated is returned when `gh` is present but the user is not logged in.
	ErrGHNotAuthenticated = errors.New("gh: GitHub CLI is not authenticated (run `gh auth login`)")
	// ErrGHNoGitHubRepo is returned when the directory is not a git repository
	// or has no git remote for gh to use.
	ErrGHNoGitHubRepo = errors.New("gh: no GitHub repository here")
	// ErrRepoFolderMissing is returned when the repository's folder is gone.
	ErrRepoFolderMissing = errors.New(protocol.RepoFolderMissing)
)

// GHError captures a failed `gh` CLI invocation with normalized error kind.
type GHError struct {
	Args     []string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *GHError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("gh %s (exit %d): %s", strings.Join(e.Args, " "), e.ExitCode, msg)
}

func (e *GHError) Unwrap() error {
	return e.Err
}

type recentReposCacheEntry struct {
	result    protocol.ProjectSearchGitHubResult
	fetchedAt time.Time
}

// PullsClient wraps local `gh` CLI + `git` for GitHub pull request operations.
type PullsClient struct {
	ghBin  string
	runner *Runner

	recentMu    sync.Mutex
	recentCache map[int]recentReposCacheEntry
	account     string
	accountAt   time.Time

	resolveTool func(name string) (string, error) // WithToolLookup
	toolPath    func() string

	githubUserMu sync.Mutex
	lastUser     githubUser
}

// PullsOption configures a PullsClient.
type PullsOption func(*PullsClient)

// WithGHBinary overrides the `gh` CLI executable path (defaults to "gh").
func WithGHBinary(bin string) PullsOption {
	return func(c *PullsClient) {
		if strings.TrimSpace(bin) != "" {
			c.ghBin = bin
		}
	}
}

// NewPullsClient creates a PullsClient backed by local `gh` and `git`.
func NewPullsClient(runner *Runner, opts ...PullsOption) *PullsClient {
	if runner == nil {
		runner = NewRunner()
	}
	c := &PullsClient{
		ghBin:       "gh",
		runner:      runner,
		recentCache: make(map[int]recentReposCacheEntry),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *PullsClient) runGH(ctx context.Context, repoPath string, args ...string) ([]byte, error) {
	return c.runGHWithEnv(ctx, repoPath, nil, args...)
}

func (c *PullsClient) runGHWithEnv(ctx context.Context, repoPath string, extraEnv map[string]string, args ...string) ([]byte, error) {
	return c.runGHInput(ctx, repoPath, extraEnv, nil, args...)
}

func (c *PullsClient) runGHInput(ctx context.Context, repoPath string, extraEnv map[string]string, input []byte, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if repoPath != "" {
		if fi, err := os.Stat(repoPath); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && !fi.IsDir() {
			return nil, ErrRepoFolderMissing
		}
	}
	binPath, toolPath, err := c.findGH()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binPath, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	if repoPath != "" {
		cmd.Dir = repoPath
	}
	mergedExtra := map[string]string{
		"GH_PROMPT_DISABLED": "1",
		"NO_COLOR":           "1",
	}
	if toolPath != "" {
		mergedExtra["PATH"] = toolPath
	}
	for k, v := range extraEnv {
		mergedExtra[k] = v
	}
	cmd.Env = nonInteractiveGitEnv(os.Environ(), mergedExtra)
	if repoPath != "" {
		// gh runs git itself.
		g, err := readGuard(ctx, c.runner.gitBin, []string{repoPath}, cmd.Env, true)
		if err != nil {
			return nil, err
		}
		cmd.Env = g.environ(cmd.Env)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		stderrStr := stderr.String()
		if isGHAuthError(stderrStr) {
			return nil, fmt.Errorf("%w: %s", ErrGHNotAuthenticated, strings.TrimSpace(stderrStr))
		}
		if isGHNoRepoError(stderrStr) {
			return nil, fmt.Errorf("%w: %s", ErrGHNoGitHubRepo, strings.TrimSpace(stderrStr))
		}
		exitCode := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
		return nil, &GHError{
			Args:     append([]string(nil), args...),
			ExitCode: exitCode,
			Stderr:   stderrStr,
			Err:      err,
		}
	}
	return stdout.Bytes(), nil
}

func isGHAuthError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "gh auth login") ||
		strings.Contains(lower, "not logged into any github") ||
		strings.Contains(lower, "authentication failed") ||
		strings.Contains(lower, "to get started with github cli")
}

// isGHNoRepoError reports gh failing because the directory is not a git
// repository or has no remote. A remote on no known GitHub host tells the
// user to run `gh auth login`, so isGHAuthError takes that one.
func isGHNoRepoError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "no git remotes found") ||
		saysNotRepo(lower)
}

// CheckAuth verifies that `gh` is installed and logged in.
func (c *PullsClient) CheckAuth(ctx context.Context, repoPath string) error {
	_, err := c.runGH(ctx, repoPath, "auth", "status")
	return err
}

// --- JSON projections returned by `gh pr list/view/checks` ---

type ghAuthor struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatarUrl,omitempty"`
}

type ghLabel struct {
	Name string `json:"name"`
}

type ghReviewRequest struct {
	Login string `json:"login,omitempty"`
	Name  string `json:"name,omitempty"`
}

type ghReview struct {
	ID          string    `json:"id"`
	Author      ghAuthor  `json:"author"`
	State       string    `json:"state"`
	Body        string    `json:"body"`
	SubmittedAt time.Time `json:"submittedAt"`
}

type ghCheckRollup struct {
	Name        string     `json:"name"`
	Context     string     `json:"context"`
	Status      string     `json:"status"`
	State       string     `json:"state"`
	Conclusion  string     `json:"conclusion"`
	DetailsURL  string     `json:"detailsUrl"`
	TargetURL   string     `json:"targetUrl"`
	StartedAt   *time.Time `json:"startedAt,omitempty"`
	CompletedAt *time.Time `json:"completedAt,omitempty"`
}

type ghPR struct {
	Number            int               `json:"number"`
	Title             string            `json:"title"`
	Body              string            `json:"body"`
	State             string            `json:"state"`
	IsDraft           bool              `json:"isDraft"`
	URL               string            `json:"url"`
	Author            ghAuthor          `json:"author"`
	HeadRefName       string            `json:"headRefName"`
	IsCrossRepository bool              `json:"isCrossRepository"`
	BaseRefName       string            `json:"baseRefName"`
	HeadRefOid        string            `json:"headRefOid"`
	Mergeable         string            `json:"mergeable"`
	ReviewDecision    string            `json:"reviewDecision"`
	Labels            []ghLabel         `json:"labels"`
	ReviewRequests    []ghReviewRequest `json:"reviewRequests"`
	Additions         int               `json:"additions"`
	Deletions         int               `json:"deletions"`
	ChangedFiles      int               `json:"changedFiles"`
	StatusCheckRollup []ghCheckRollup   `json:"statusCheckRollup"`
	Reviews           []ghReview        `json:"reviews"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
}

// prListLimit caps `gh pr list`; high enough for every open PR plus recent history.
const prListLimit = 200

const ghPRFields = "number,title,body,state,isDraft,url,author,isCrossRepository,headRefName,baseRefName,headRefOid,mergeable,reviewDecision,labels,reviewRequests,additions,deletions,changedFiles,statusCheckRollup,reviews,createdAt,updatedAt"

func (c *PullsClient) resolveRepoFullName(ctx context.Context, repoPath string) string {
	if repoPath == "" {
		return ""
	}
	if ident, err := c.runner.CheckoutIdentity(ctx, repoPath); err == nil && ident.RepoFullName != "" {
		return ident.RepoFullName
	}
	return ""
}

// currentName returns the name that a repository on GitHub has now. GitHub
// forwards requests for its former ones.
func (c *PullsClient) currentName(ctx context.Context, repo string) (string, error) {
	if !ValidPRRepo(repo) {
		return "", fmt.Errorf("%w: repository %q", ErrInvalidGitArg, repo)
	}
	out, err := c.runGHWithEnv(ctx, "", noEnterpriseEnv, "api", "--hostname", "github.com", "repos/"+repo, "--jq", ".full_name")
	return strings.TrimSpace(string(out)), err
}

func repoFromPRURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	for _, prefix := range []string{"https://github.com/", "http://github.com/"} {
		rest, ok := strings.CutPrefix(trimmed, prefix)
		if !ok {
			continue
		}
		parts := strings.Split(rest, "/")
		if len(parts) >= 4 && parts[2] == "pull" {
			repo := parts[0] + "/" + parts[1]
			if ValidPRRepo(repo) {
				return repo
			}
		}
	}
	return ""
}

func convertGHPR(repoFull string, projectID string, raw ghPR) protocol.PullRequest {
	if fromURL := repoFromPRURL(raw.URL); fromURL != "" {
		repoFull = fromURL
	}
	state := mapPullState(raw.State, raw.IsDraft)
	id := fmt.Sprintf("#%d", raw.Number)
	if repoFull != "" {
		id = fmt.Sprintf("%s#%d", repoFull, raw.Number)
	}
	labels := make([]string, 0, len(raw.Labels))
	for _, l := range raw.Labels {
		if l.Name != "" {
			labels = append(labels, l.Name)
		}
	}
	reviewers := make([]string, 0, len(raw.ReviewRequests))
	for _, rr := range raw.ReviewRequests {
		if rr.Login != "" {
			reviewers = append(reviewers, rr.Login)
		} else if rr.Name != "" {
			reviewers = append(reviewers, rr.Name)
		}
	}
	checks := make([]protocol.PullCheck, 0, len(raw.StatusCheckRollup))
	for _, ch := range raw.StatusCheckRollup {
		checks = append(checks, convertGHCheck(ch))
	}
	reviews := make([]protocol.PullReview, 0, len(raw.Reviews))
	for _, rv := range raw.Reviews {
		reviews = append(reviews, protocol.PullReview{
			ID:          rv.ID,
			Author:      rv.Author.Login,
			AvatarURL:   rv.Author.AvatarURL,
			State:       rv.State,
			Body:        rv.Body,
			SubmittedAt: rv.SubmittedAt,
		})
	}
	return protocol.PullRequest{
		ID:             id,
		ProjectID:      projectID,
		RepoFullName:   repoFull,
		Number:         raw.Number,
		Title:          raw.Title,
		Body:           raw.Body,
		State:          state,
		Draft:          raw.IsDraft,
		URL:            raw.URL,
		Author:         raw.Author.Login,
		AuthorAvatar:   raw.Author.AvatarURL,
		HeadBranch:     raw.HeadRefName,
		Fork:           raw.IsCrossRepository,
		BaseBranch:     raw.BaseRefName,
		HeadSHA:        raw.HeadRefOid,
		Mergeable:      raw.Mergeable,
		ReviewDecision: raw.ReviewDecision,
		Labels:         labels,
		Reviewers:      reviewers,
		Additions:      raw.Additions,
		Deletions:      raw.Deletions,
		ChangedFiles:   raw.ChangedFiles,
		Checks:         checks,
		Reviews:        reviews,
		CreatedAt:      raw.CreatedAt,
		UpdatedAt:      raw.UpdatedAt,
	}
}

func mapPullState(state string, draft bool) protocol.PullState {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "MERGED":
		return protocol.PullStateMerged
	case "CLOSED":
		return protocol.PullStateClosed
	default:
		if draft {
			return protocol.PullStateDraft
		}
		return protocol.PullStateOpen
	}
}

func convertGHCheck(ch ghCheckRollup) protocol.PullCheck {
	name := ch.Name
	if name == "" {
		name = ch.Context
	}
	status := strings.ToLower(ch.Status)
	if status == "" {
		status = strings.ToLower(ch.State)
	}
	conclusion := strings.ToLower(ch.Conclusion)
	if conclusion == "" {
		switch strings.ToUpper(ch.State) {
		case "SUCCESS":
			conclusion = "success"
		case "FAILURE", "ERROR":
			conclusion = "failure"
		case "PENDING":
			conclusion = "pending"
		}
	}
	u := ch.DetailsURL
	if u == "" {
		u = ch.TargetURL
	}
	return protocol.PullCheck{
		Name:       name,
		Status:     status,
		Conclusion: conclusion,
		URL:        u,
		StartedAt:  ch.StartedAt,
		FinishedAt: ch.CompletedAt,
	}
}

// List returns pull requests for the repository via `gh pr list`.
func (c *PullsClient) List(ctx context.Context, params protocol.PRListParams) ([]protocol.PullRequest, error) {
	// gh defaults to 30 PRs, which hides older open PRs once --state all
	// fills up with merged ones.
	args := []string{"pr", "list", "--json", ghPRFields, "--limit", strconv.Itoa(prListLimit)}
	switch params.State {
	case protocol.PullStateOpen:
		args = append(args, "--state", "open")
	case protocol.PullStateDraft:
		args = append(args, "--state", "open", "--draft")
	case protocol.PullStateClosed:
		args = append(args, "--state", "closed")
	case protocol.PullStateMerged:
		args = append(args, "--state", "merged")
	default:
		args = append(args, "--state", "all")
	}
	if strings.TrimSpace(params.Author) != "" {
		args = append(args, "--author", strings.TrimSpace(params.Author))
	}

	out, err := c.runGH(ctx, params.RepoPath, args...)
	if err != nil {
		return nil, err
	}
	var rawList []ghPR
	if err := json.Unmarshal(out, &rawList); err != nil {
		return nil, fmt.Errorf("gh pr list: parse json: %w", err)
	}
	repoFull := c.resolveRepoFullName(ctx, params.RepoPath)
	pulls := make([]protocol.PullRequest, 0, len(rawList))
	for _, raw := range rawList {
		pulls = append(pulls, convertGHPR(repoFull, params.ProjectID, raw))
	}
	return pulls, nil
}

// Detail returns full metadata for a single pull request via `gh pr view`.
func (c *PullsClient) Detail(ctx context.Context, repoPath string, number int) (protocol.PullRequest, error) {
	return c.detailForRepo(ctx, repoPath, number, "")
}

// DetailForRepo returns full metadata for a single pull request pinned to a
// specific owner/repo (avoiding gh's default upstream selection in fork checkouts).
func (c *PullsClient) DetailForRepo(ctx context.Context, repoPath string, number int, repo string) (protocol.PullRequest, error) {
	return c.detailForRepo(ctx, repoPath, number, repo)
}

func (c *PullsClient) detailForRepo(ctx context.Context, repoPath string, number int, repo string) (protocol.PullRequest, error) {
	if number <= 0 {
		return protocol.PullRequest{}, errors.New("gh: pull request number must be > 0")
	}
	args := []string{"pr", "view", strconv.Itoa(number), "--json", ghPRFields}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	out, err := c.runGH(ctx, repoPath, args...)
	if err != nil {
		return protocol.PullRequest{}, err
	}
	var raw ghPR
	if err := json.Unmarshal(out, &raw); err != nil {
		return protocol.PullRequest{}, fmt.Errorf("gh pr view: parse json: %w", err)
	}
	if repo == "" {
		repo = c.resolveRepoFullName(ctx, repoPath)
	}
	return convertGHPR(repo, "", raw), nil
}

// Diff returns per-file diffs for a pull request via `gh pr diff`.
func (c *PullsClient) Diff(ctx context.Context, repoPath string, number int) ([]protocol.PullDiffFile, error) {
	if number <= 0 {
		return nil, errors.New("gh: pull request number must be > 0")
	}
	out, err := c.runGH(ctx, repoPath, "pr", "diff", strconv.Itoa(number), "--color=never")
	if err != nil {
		return nil, err
	}
	files, _ := parseUnifiedDiff(string(out), MaxDiffTotalBytes, MaxDiffFileBytes)
	res := make([]protocol.PullDiffFile, 0, len(files))
	for _, f := range files {
		res = append(res, protocol.PullDiffFile{DiffFile: f})
	}
	return res, nil
}

// Checks returns CI status checks for a pull request via `gh pr checks`.
func (c *PullsClient) Checks(ctx context.Context, repoPath string, number int) ([]protocol.PullCheck, error) {
	if number <= 0 {
		return nil, errors.New("gh: pull request number must be > 0")
	}
	out, err := c.runGH(ctx, repoPath, "pr", "checks", strconv.Itoa(number),
		"--json", "name,state,bucket,link,startedAt,completedAt",
	)
	if err != nil {
		// Fall back to `gh pr view --json statusCheckRollup` if checks json flags differ.
		if viewOut, viewErr := c.runGH(ctx, repoPath, "pr", "view", strconv.Itoa(number), "--json", "statusCheckRollup"); viewErr == nil {
			var wrap struct {
				StatusCheckRollup []ghCheckRollup `json:"statusCheckRollup"`
			}
			if jErr := json.Unmarshal(viewOut, &wrap); jErr == nil {
				checks := make([]protocol.PullCheck, 0, len(wrap.StatusCheckRollup))
				for _, ch := range wrap.StatusCheckRollup {
					checks = append(checks, convertGHCheck(ch))
				}
				return checks, nil
			}
		}
		return nil, err
	}
	var rawChecks []struct {
		Name        string     `json:"name"`
		State       string     `json:"state"`
		Bucket      string     `json:"bucket"`
		Link        string     `json:"link"`
		StartedAt   *time.Time `json:"startedAt,omitempty"`
		CompletedAt *time.Time `json:"completedAt,omitempty"`
	}
	if err := json.Unmarshal(out, &rawChecks); err != nil {
		return nil, fmt.Errorf("gh pr checks: parse json: %w", err)
	}
	checks := make([]protocol.PullCheck, 0, len(rawChecks))
	for _, rc := range rawChecks {
		conclusion := strings.ToLower(rc.Bucket)
		status := "completed"
		switch conclusion {
		case "pass":
			conclusion = "success"
		case "fail":
			conclusion = "failure"
		case "pending":
			status = "in_progress"
		case "skipping":
			conclusion = "skipped"
		}
		checks = append(checks, protocol.PullCheck{
			Name:       rc.Name,
			Status:     status,
			Conclusion: conclusion,
			URL:        rc.Link,
			StartedAt:  rc.StartedAt,
			FinishedAt: rc.CompletedAt,
		})
	}
	return checks, nil
}

// Comments returns issue comments and inline review comments on a pull request.
func (c *PullsClient) Comments(ctx context.Context, repoPath string, number int) ([]protocol.PullComment, error) {
	if number <= 0 {
		return nil, errors.New("gh: pull request number must be > 0")
	}
	out, err := c.runGH(ctx, repoPath, "pr", "view", strconv.Itoa(number), "--json", "comments,url")
	if err != nil {
		return nil, err
	}
	var wrap struct {
		URL      string `json:"url"`
		Comments []struct {
			ID        string    `json:"id"`
			Author    ghAuthor  `json:"author"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"createdAt"`
			UpdatedAt time.Time `json:"updatedAt"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(out, &wrap); err != nil {
		return nil, fmt.Errorf("gh pr comments: parse json: %w", err)
	}
	comments := make([]protocol.PullComment, 0, len(wrap.Comments))
	for _, cm := range wrap.Comments {
		updated := cm.UpdatedAt
		if updated.IsZero() {
			updated = cm.CreatedAt
		}
		comments = append(comments, protocol.PullComment{
			ID:        cm.ID,
			Author:    cm.Author.Login,
			AvatarURL: cm.Author.AvatarURL,
			Body:      cm.Body,
			CreatedAt: cm.CreatedAt,
			UpdatedAt: updated,
		})
	}
	if wrap.URL != "" {
		inline, err := c.inlineComments(ctx, repoPath, wrap.URL)
		if err != nil {
			return nil, err
		}
		comments = append(comments, inline...)
		slices.SortStableFunc(comments, func(a, b protocol.PullComment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	}
	return comments, nil
}

// pullAPI returns the arguments of gh api for the pull request at prURL. gh
// takes a fork's own repository from its folder, so the address decides.
func pullAPI(prURL, path string) ([]string, error) {
	u, err := url.Parse(strings.TrimSpace(prURL))
	if err != nil {
		return nil, fmt.Errorf("gh: pull request address: %w", err)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if u.Host == "" || len(parts) < 4 || parts[2] != "pull" || !ValidPRRepo(parts[0]+"/"+parts[1]) {
		return nil, fmt.Errorf("gh: unexpected pull request address %q", prURL)
	}
	if _, err := strconv.Atoi(parts[3]); err != nil {
		return nil, fmt.Errorf("gh: unexpected pull request address %q", prURL)
	}
	return []string{"api", "--hostname", u.Host, "repos/" + parts[0] + "/" + parts[1] + "/pulls/" + parts[3] + path}, nil
}

// inlineComments reads the comments on files and lines of a pull request.
func (c *PullsClient) inlineComments(ctx context.Context, repoPath, prURL string) ([]protocol.PullComment, error) {
	args, err := pullAPI(prURL, "/comments?per_page=100")
	if err != nil {
		return nil, err
	}
	out, err := c.runGH(ctx, repoPath, append(args, "--paginate")...)
	if err != nil {
		return nil, err
	}
	var comments []protocol.PullComment
	// Older versions of gh print one array for each page.
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var page []struct {
			ID   int64 `json:"id"`
			User struct {
				Login     string `json:"login"`
				AvatarURL string `json:"avatar_url"`
			} `json:"user"`
			Body         string    `json:"body"`
			Path         string    `json:"path"`
			Line         int       `json:"line"`
			OriginalLine int       `json:"original_line"`
			Side         string    `json:"side"`
			InReplyTo    int64     `json:"in_reply_to_id"`
			CreatedAt    time.Time `json:"created_at"`
			UpdatedAt    time.Time `json:"updated_at"`
		}
		if err := dec.Decode(&page); err != nil {
			return nil, fmt.Errorf("gh pr comments: parse json: %w", err)
		}
		for _, cm := range page {
			pc := protocol.PullComment{
				ID: strconv.FormatInt(cm.ID, 10), Author: cm.User.Login, AvatarURL: cm.User.AvatarURL, Body: cm.Body,
				Path: cm.Path, Line: cmp.Or(cm.Line, cm.OriginalLine), Side: cm.Side, CreatedAt: cm.CreatedAt, UpdatedAt: cm.UpdatedAt,
			}
			if cm.InReplyTo != 0 {
				pc.InReplyTo = strconv.FormatInt(cm.InReplyTo, 10)
			}
			comments = append(comments, pc)
		}
	}
	return comments, nil
}

// Create opens a new pull request via `gh pr create` and fetches its Detail.
func (c *PullsClient) Create(ctx context.Context, params protocol.PRCreateParams) (protocol.PullRequest, error) {
	if strings.TrimSpace(params.Title) == "" {
		return protocol.PullRequest{}, errors.New("gh: pull request title is required")
	}
	args := []string{"pr", "create", "--title", params.Title, "--body", params.Body}
	if params.VerifiedRepo != "" {
		args = append(args, "--repo", params.VerifiedRepo)
	}
	if strings.TrimSpace(params.BaseBranch) != "" {
		args = append(args, "--base", params.BaseBranch)
	}
	if strings.TrimSpace(params.HeadBranch) != "" {
		args = append(args, "--head", params.HeadBranch)
	}
	if params.Draft {
		args = append(args, "--draft")
	}
	out, err := c.runGH(ctx, params.RepoPath, args...)
	if err != nil {
		return protocol.PullRequest{}, err
	}
	prURL := strings.TrimSpace(string(out))
	if i := strings.LastIndexByte(prURL, '\n'); i >= 0 {
		prURL = strings.TrimSpace(prURL[i+1:])
	}
	// Try to extract PR number from returned URL (e.g. https://github.com/owner/repo/pull/42).
	num := parsePRNumberFromURL(prURL)
	if num > 0 {
		if detail, dErr := c.detailForRepo(ctx, params.RepoPath, num, params.VerifiedRepo); dErr == nil && detail.Number == num {
			if detail.URL == "" {
				detail.URL = prURL
			}
			return detail, nil
		}
	}
	state := protocol.PullStateOpen
	if params.Draft {
		state = protocol.PullStateDraft
	}
	repo := repoFromPRURL(prURL)
	if repo == "" {
		repo = c.resolveRepoFullName(ctx, params.RepoPath)
	}
	return protocol.PullRequest{
		ID:           fmt.Sprintf("%s#%d", repo, num),
		Number:       num,
		RepoFullName: repo,
		Title:        params.Title,
		Body:         params.Body,
		State:        state,
		Draft:        params.Draft,
		URL:          prURL,
		HeadBranch:   params.HeadBranch,
		BaseBranch:   params.BaseBranch,
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}, nil
}

// Comment adds a comment to a pull request: a general one, or with a path one
// on that file, or on the line given of it. One that GitHub refuses there is
// posted nowhere else.
func (c *PullsClient) Comment(ctx context.Context, params protocol.PRCommentParams) error {
	if params.Number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	if strings.TrimSpace(params.Body) == "" {
		return errors.New("gh: comment body is required")
	}
	if params.Path != "" {
		return c.commentOnFile(ctx, params)
	}
	if params.Line != 0 {
		return errors.New("gh: a comment on a line needs the path of its file")
	}
	_, err := c.runGH(ctx, params.RepoPath, "pr", "comment", strconv.Itoa(params.Number), "--body", params.Body)
	return err
}

func (c *PullsClient) commentOnFile(ctx context.Context, params protocol.PRCommentParams) error {
	out, err := c.runGH(ctx, params.RepoPath, "pr", "view", strconv.Itoa(params.Number), "--json", "url,headRefOid")
	if err != nil {
		return err
	}
	var pr struct {
		URL        string `json:"url"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return fmt.Errorf("gh pr view: parse json: %w", err)
	}
	args, err := pullAPI(pr.URL, "/comments")
	if err != nil {
		return err
	}
	comment := map[string]any{"body": params.Body, "commit_id": pr.HeadRefOid, "path": params.Path}
	if params.Line > 0 {
		comment["line"], comment["side"] = params.Line, cmp.Or(params.Side, "RIGHT")
	} else {
		comment["subject_type"] = "file"
	}
	body, err := json.Marshal(comment)
	if err != nil {
		return err
	}
	_, err = c.runGHInput(ctx, params.RepoPath, nil, body, append(args, "--method", "POST", "--input", "-")...)
	return err
}

// Review submits a PR review (APPROVE, REQUEST_CHANGES, COMMENT) via `gh pr review`.
func (c *PullsClient) Review(ctx context.Context, params protocol.PRReviewParams) error {
	if params.Number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	args := []string{"pr", "review", strconv.Itoa(params.Number)}
	switch strings.ToUpper(strings.TrimSpace(params.Event)) {
	case "APPROVE":
		args = append(args, "--approve")
	case "REQUEST_CHANGES":
		args = append(args, "--request-changes")
	case "COMMENT", "":
		args = append(args, "--comment")
	default:
		return fmt.Errorf("gh: unsupported review event %q", params.Event)
	}
	if strings.TrimSpace(params.Body) != "" {
		args = append(args, "--body", params.Body)
	}
	_, err := c.runGH(ctx, params.RepoPath, args...)
	return err
}

// Merge merges a pull request via `gh pr merge`, at params.HeadSHA alone and
// not if it has conflicts.
func (c *PullsClient) Merge(ctx context.Context, params protocol.PRMergeParams) error {
	if params.Number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	seen := strings.TrimSpace(params.HeadSHA)
	if seen == "" {
		return protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "Nothing was merged: the app didn't say which commit you saw. Update it.", false)
	}
	out, err := c.runGH(ctx, params.RepoPath, "pr", "view", strconv.Itoa(params.Number), "--json", "url,headRefOid,mergeable,baseRefName")
	if err != nil {
		return err
	}
	var now struct{ URL, HeadRefOid, Mergeable, BaseRefName string }
	if err := json.Unmarshal(out, &now); err != nil {
		return fmt.Errorf("gh pr view: parse json: %w", err)
	}
	pr := strconv.Itoa(params.Number)
	if params.Repo != "" {
		// gh picks a repository of the folder by itself.
		is := func(repo string) bool {
			return strings.Contains(strings.ToLower(now.URL), "/"+strings.ToLower(repo)+"/pull/")
		}
		if !is(params.Repo) {
			if name, err := c.currentName(ctx, params.Repo); err != nil || !is(name) {
				return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("Nothing was merged: in this folder, #%d is %s, and you saw the one of %s.", params.Number, now.URL, params.Repo), false)
			}
		}
		pr = now.URL
	}
	if params.BaseBranch != "" && now.BaseRefName != params.BaseBranch {
		return protocol.NewRPCError(protocol.ErrCodeConflict, fmt.Sprintf("Nothing was merged: the pull request goes into %s now, not %s. Look at it again.", now.BaseRefName, params.BaseBranch), false)
	}
	if now.HeadRefOid != seen {
		return protocol.NewRPCError(protocol.ErrCodeConflict, "Nothing was merged: the pull request has other commits than you saw. Look at it again.", false)
	}
	if now.Mergeable == "CONFLICTING" {
		return protocol.NewRPCError(protocol.ErrCodeConflict, "Nothing was merged: it conflicts with "+now.BaseRefName+".", false)
	}
	args := []string{"pr", "merge", pr, "--match-head-commit", seen}
	switch strings.ToLower(strings.TrimSpace(params.Method)) {
	case "squash":
		args = append(args, "--squash")
	case "rebase":
		args = append(args, "--rebase")
	default:
		args = append(args, "--merge")
	}
	if params.DeleteBranch {
		args = append(args, "--delete-branch")
	}
	if params.Auto {
		args = append(args, "--auto")
	}
	_, err = c.runGH(ctx, params.RepoPath, args...)
	return err
}

// Close closes a pull request via `gh pr close`.
func (c *PullsClient) Close(ctx context.Context, repoPath string, number int) error {
	if number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	_, err := c.runGH(ctx, repoPath, "pr", "close", strconv.Itoa(number))
	return err
}

// Reopen reopens a closed pull request via `gh pr reopen`.
func (c *PullsClient) Reopen(ctx context.Context, repoPath string, number int) error {
	if number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	_, err := c.runGH(ctx, repoPath, "pr", "reopen", strconv.Itoa(number))
	return err
}

// SetDraft marks a pull request as draft (`draft=true`) or ready for review (`draft=false`).
func (c *PullsClient) SetDraft(ctx context.Context, repoPath string, number int, draft bool) error {
	if number <= 0 {
		return errors.New("gh: pull request number must be > 0")
	}
	args := []string{"pr", "ready", strconv.Itoa(number)}
	if draft {
		args = append(args, "--undo")
	}
	_, err := c.runGH(ctx, repoPath, args...)
	return err
}

func parsePRNumberFromURL(raw string) int {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) == 0 {
		return 0
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	idx := strings.LastIndex(last, "/pull/")
	if idx < 0 {
		return 0
	}
	numStr := strings.Trim(last[idx+len("/pull/"):], "/")
	n, _ := strconv.Atoi(numStr)
	return n
}
