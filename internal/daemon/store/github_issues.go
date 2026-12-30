package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// GitHubSync is the sync of a project's issues with a GitHub repository, as the
// user agreed to it.
type GitHubSync struct {
	ProjectID string
	Enabled   bool
	RepoID    int64 // stays the same when the repository is renamed
	RepoName  string
	// AgreedPrivate is what the user was shown. A private repository that is
	// public now needs a new answer.
	AgreedPrivate bool
	Account       string // the GitHub login that writes; another one needs a new answer
	Existing      bool   // also the issues from before StartedAt that are open
	StartedAt     time.Time
	Progress      GitHubProgress
}

// GitHubProgress is how far a sync got.
type GitHubProgress struct {
	RepoETag string       `json:"repoEtag,omitempty"`
	Issues   GitHubCursor `json:"issues"`
	Comments GitHubCursor `json:"comments"`
	SyncedAt time.Time    `json:"syncedAt,omitzero"`
	Problem  string       `json:"problem,omitempty"` // in plain words, for the user
	RetryAt  time.Time    `json:"retryAt,omitzero"`
}

// GitHubCursor is a place in the list of what changed on GitHub.
type GitHubCursor struct {
	Since time.Time `json:"since,omitzero"`
	ETag  string    `json:"etag,omitempty"` // of an empty list
	// Next is the next page of a list that Began to be read then.
	Next  string    `json:"next,omitempty"`
	Began time.Time `json:"began,omitzero"`
}

// GitHubAgreed is what both sides had when they were last the same, as the app
// shows it. A side that differs from it has changed since.
type GitHubAgreed struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	State  string   `json:"state"` // open, completed or not_planned
	Labels []string `json:"labels,omitempty"`
	// Trying is what a change that wasn't answered would have made of it.
	Trying *GitHubAgreed `json:"trying,omitempty"`
}

// GitHubIssueLink ties an issue to the one in a repository on GitHub.
type GitHubIssueLink struct {
	IssueID string
	RepoID  int64
	Number  int // 0 until GitHub has answered
	URL     string
	Author  string // the GitHub login that made it, or tried to
	Marker  string // in the text of an issue that was made here
	TriedAt time.Time
	Agreed  GitHubAgreed
	Gone    bool // deleted or moved away on GitHub, so it is left alone
	// CommentsDue means that the comments from before the link aren't read yet.
	CommentsDue bool
	Problem     string
}

// GitHubCommentLink ties a comment to the one on GitHub.
type GitHubCommentLink struct {
	CommentID string
	IssueID   string
	RepoID    int64
	GitHubID  int64 // 0 until GitHub has answered
	URL       string
	Author    string // the GitHub login that wrote it, or tried to
	Marker    string
	TriedAt   time.Time
	Agreed    string // the text on GitHub
	OnlyHere  bool   // never goes to GitHub
	Problem   string
}

const githubSyncCols = `project_id, enabled, repo_id, repo_name, agreed_private, account, existing, started_at, progress_json`

func scanGitHubSync(r []any) (GitHubSync, error) {
	g := GitHubSync{
		ProjectID: asString(r[0]), Enabled: asBool(r[1]), RepoID: asInt64(r[2]), RepoName: asString(r[3]),
		AgreedPrivate: asBool(r[4]), Account: asString(r[5]), Existing: asBool(r[6]), StartedAt: asTime(r[7]),
	}
	return g, json.Unmarshal([]byte(asString(r[8])), &g.Progress)
}

// GitHubSync returns the sync of a project, or ErrNotFound if it never had one.
func (s *Store) GitHubSync(ctx context.Context, projectID string) (GitHubSync, error) {
	rows, err := s.readQuery(ctx, `SELECT `+githubSyncCols+` FROM github_issue_sync WHERE project_id = ?`, projectID)
	if err != nil {
		return GitHubSync{}, err
	}
	if len(rows.Values) == 0 {
		return GitHubSync{}, ErrNotFound
	}
	return scanGitHubSync(rows.Values[0])
}

// EnabledGitHubSyncs returns the syncs that are on.
func (s *Store) EnabledGitHubSyncs(ctx context.Context) ([]GitHubSync, error) {
	rows, err := s.readQuery(ctx, `SELECT `+githubSyncCols+` FROM github_issue_sync WHERE enabled = 1 ORDER BY project_id`)
	if err != nil {
		return nil, err
	}
	out := make([]GitHubSync, 0, len(rows.Values))
	for _, r := range rows.Values {
		g, err := scanGitHubSync(r)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// StartGitHubSync turns the sync of a project on, as the user agreed to it now.
// It is ErrConflict if another project syncs with the same repository, and
// ErrNotFound if this one was archived.
func (s *Store) StartGitHubSync(ctx context.Context, g GitHubSync) error {
	progress, err := json.Marshal(g.Progress)
	if err != nil {
		return err
	}
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT 1 FROM projects WHERE id = ? AND archived_at IS NULL`, g.ProjectID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		rows, err = w.Query(ctx, `SELECT 1 FROM github_issue_sync WHERE repo_id = ? AND enabled = 1 AND project_id <> ?`, g.RepoID, g.ProjectID)
		if err != nil {
			return err
		}
		if len(rows.Values) > 0 {
			return ErrConflict
		}
		_, err = w.Transaction(ctx, []sqlite.Statement{{
			SQL: `INSERT INTO github_issue_sync (` + githubSyncCols + `) VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(project_id) DO UPDATE SET enabled = 1, repo_id = excluded.repo_id, repo_name = excluded.repo_name,
					agreed_private = excluded.agreed_private, account = excluded.account, existing = excluded.existing, started_at = excluded.started_at, progress_json = excluded.progress_json`,
			Args: []any{g.ProjectID, g.RepoID, g.RepoName, boolToInt(g.AgreedPrivate), g.Account, boolToInt(g.Existing), timeToInt64(g.StartedAt), string(progress)},
		}})
		return err
	})
}

// StopGitHubSync turns the sync of a project off, as the user asked. Links stay,
// so that turning it on again makes no duplicates.
func (s *Store) StopGitHubSync(ctx context.Context, projectID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{stopGitHubSync(projectID, "")})
	return err
}

// EndGitHubSync turns g off by itself and tells the user why. It does nothing if
// they have turned the sync off or started it anew.
func (s *Store) EndGitHubSync(ctx context.Context, g GitHubSync, why string) error {
	stmt := stopGitHubSync(g.ProjectID, why)
	stmt.SQL += ` AND started_at = ?`
	stmt.Args = append(stmt.Args, timeToInt64(g.StartedAt))
	_, err := s.WriteTx(ctx, []sqlite.Statement{stmt})
	return err
}

func stopGitHubSync(projectID, why string) sqlite.Statement {
	return sqlite.Statement{
		SQL:  `UPDATE github_issue_sync SET enabled = 0, progress_json = json_set(progress_json, '$.problem', ?) WHERE project_id = ? AND enabled = 1`,
		Args: []any{why, projectID},
	}
}

// SaveGitHubProgress stores the progress and the repository's present name. It
// does nothing if the user has turned that sync off or started it anew.
func (s *Store) SaveGitHubProgress(ctx context.Context, g GitHubSync) error {
	progress, err := json.Marshal(g.Progress)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE github_issue_sync SET repo_name = ?, progress_json = ? WHERE project_id = ? AND enabled = 1 AND repo_id = ? AND started_at = ?`,
		Args: []any{g.RepoName, string(progress), g.ProjectID, g.RepoID, timeToInt64(g.StartedAt)},
	}})
	return err
}

const githubIssueLinkCols = `issue_id, repo_id, number, url, author, marker, tried_at, agreed_json, gone, comments_due, problem`

func scanGitHubIssueLink(r []any) (GitHubIssueLink, error) {
	l := GitHubIssueLink{
		IssueID: asString(r[0]), RepoID: asInt64(r[1]), Number: asInt(r[2]), URL: asString(r[3]), Author: asString(r[4]),
		Marker: asString(r[5]), TriedAt: asTime(r[6]), Gone: asBool(r[8]), CommentsDue: asBool(r[9]), Problem: asString(r[10]),
	}
	return l, json.Unmarshal([]byte(asString(r[7])), &l.Agreed)
}

// GitHubIssueLinks returns the links to a repository's issues, also those of
// issues that were deleted here.
func (s *Store) GitHubIssueLinks(ctx context.Context, repoID int64) ([]GitHubIssueLink, error) {
	rows, err := s.readQuery(ctx, `SELECT `+githubIssueLinkCols+` FROM github_issue_links WHERE repo_id = ? ORDER BY number, issue_id`, repoID)
	if err != nil {
		return nil, err
	}
	out := make([]GitHubIssueLink, 0, len(rows.Values))
	for _, r := range rows.Values {
		l, err := scanGitHubIssueLink(r)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

func saveGitHubIssueLink(l GitHubIssueLink) (sqlite.Statement, error) {
	if l.IssueID == "" || l.RepoID == 0 {
		return sqlite.Statement{}, errors.New("a GitHub issue link needs an issue and a repository")
	}
	agreed, err := json.Marshal(l.Agreed)
	return sqlite.Statement{
		SQL: `INSERT INTO github_issue_links (` + githubIssueLinkCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(issue_id, repo_id) DO UPDATE SET number = excluded.number, url = excluded.url, author = excluded.author,
				marker = excluded.marker, tried_at = excluded.tried_at, agreed_json = excluded.agreed_json, gone = excluded.gone, comments_due = excluded.comments_due, problem = excluded.problem`,
		Args: []any{l.IssueID, l.RepoID, l.Number, l.URL, l.Author, l.Marker, timeToInt64(l.TriedAt), string(agreed), boolToInt(l.Gone), boolToInt(l.CommentsDue), l.Problem},
	}, err
}

// SaveGitHubIssueLink adds or updates the link of an issue. It is
// ErrAlreadyExists if the issue on GitHub has another one here.
func (s *Store) SaveGitHubIssueLink(ctx context.Context, l GitHubIssueLink) error {
	stmt, err := saveGitHubIssueLink(l)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{stmt})
	return err
}

const githubCommentLinkCols = `comment_id, issue_id, repo_id, github_id, url, author, marker, tried_at, agreed_body, only_here, problem`

// GitHubCommentLinks returns the links of an issue's comments to those in a
// repository, and those of comments that never go out.
func (s *Store) GitHubCommentLinks(ctx context.Context, repoID int64, issueID string) ([]GitHubCommentLink, error) {
	rows, err := s.readQuery(ctx, `SELECT `+githubCommentLinkCols+` FROM github_comment_links WHERE issue_id = ? AND (repo_id = ? OR only_here = 1) ORDER BY github_id, comment_id`, issueID, repoID)
	if err != nil {
		return nil, err
	}
	out := make([]GitHubCommentLink, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, GitHubCommentLink{
			CommentID: asString(r[0]), IssueID: asString(r[1]), RepoID: asInt64(r[2]), GitHubID: asInt64(r[3]), URL: asString(r[4]),
			Author: asString(r[5]), Marker: asString(r[6]), TriedAt: asTime(r[7]), Agreed: asString(r[8]), OnlyHere: asBool(r[9]), Problem: asString(r[10]),
		})
	}
	return out, nil
}

func saveGitHubCommentLink(l GitHubCommentLink) (sqlite.Statement, error) {
	if l.CommentID == "" || l.IssueID == "" || l.RepoID == 0 {
		return sqlite.Statement{}, errors.New("a GitHub comment link needs a comment, an issue and a repository")
	}
	return sqlite.Statement{
		SQL: `INSERT INTO github_comment_links (` + githubCommentLinkCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(comment_id, repo_id) DO UPDATE SET github_id = excluded.github_id, url = excluded.url, author = excluded.author,
				marker = excluded.marker, tried_at = excluded.tried_at, agreed_body = excluded.agreed_body, only_here = excluded.only_here, problem = excluded.problem`,
		Args: []any{l.CommentID, l.IssueID, l.RepoID, l.GitHubID, l.URL, l.Author, l.Marker, timeToInt64(l.TriedAt), l.Agreed, boolToInt(l.OnlyHere), l.Problem},
	}, nil
}

// SaveGitHubCommentLink adds or updates the link of a comment. It is
// ErrAlreadyExists if the comment on GitHub has another one here.
func (s *Store) SaveGitHubCommentLink(ctx context.Context, l GitHubCommentLink) error {
	stmt, err := saveGitHubCommentLink(l)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{stmt})
	return err
}

// hydrateIssueGitHub sets what iss is on GitHub. The repository that its project
// syncs with now comes first, if it had others.
func hydrateIssueGitHub(ctx context.Context, db *sqlite.DB, iss *protocol.Issue) error {
	rows, err := db.Query(ctx, `SELECT l.number, l.url, CASE l.marker WHEN '' THEN l.author ELSE '' END, COALESCE(NULLIF(l.problem, ''),
			(SELECT c.problem FROM github_comment_links c WHERE c.issue_id = l.issue_id AND c.repo_id = l.repo_id AND c.problem <> '' LIMIT 1), '')
		FROM github_issue_links l LEFT JOIN github_issue_sync s ON s.repo_id = l.repo_id AND s.project_id = ?
		WHERE l.issue_id = ? ORDER BY s.project_id IS NULL, l.rowid DESC LIMIT 1`, iss.ProjectID, iss.ID)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	r := rows.Values[0]
	g := protocol.IssueGitHub{Number: asInt(r[0]), URL: asString(r[1]), Author: asString(r[2]), Problem: asString(r[3])}
	if g != (protocol.IssueGitHub{}) {
		iss.GitHub = &g
	}
	return nil
}

// hydrateProjectGitHub sets the sync of a project that has or had one.
func hydrateProjectGitHub(ctx context.Context, db *sqlite.DB, p *protocol.Project) error {
	rows, err := db.Query(ctx, `SELECT `+githubSyncCols+` FROM github_issue_sync WHERE project_id = ?`, p.ID)
	if err != nil || len(rows.Values) == 0 {
		return err
	}
	g, err := scanGitHubSync(rows.Values[0])
	p.GitHubIssues = &protocol.GitHubIssueSync{Enabled: g.Enabled, Repo: g.RepoName, Account: g.Account, Problem: g.Progress.Problem}
	return err
}
