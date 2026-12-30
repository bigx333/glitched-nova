package protocol

// GitHubIssueSync is the sync of a project's issues with GitHub.
type GitHubIssueSync struct {
	Enabled bool   `json:"enabled"`
	Repo    string `json:"repo"`              // owner/name
	Account string `json:"account"`           // that writes on GitHub
	Problem string `json:"problem,omitempty"` // why it waits or was turned off, for the user
}

// GitHubSyncOffer is what the user is shown before they turn the sync on. The
// counts are of what goes over at once if they choose the issues from before too.
type GitHubSyncOffer struct {
	Repo          string `json:"repo"`
	RepoID        int64  `json:"repoId"`
	Private       bool   `json:"private"`
	Account       string `json:"account"`
	IssuesHere    int    `json:"issuesHere"`
	CommentsHere  int    `json:"commentsHere"`
	IssuesThere   int    `json:"issuesThere"`
	CommentsThere int    `json:"commentsThere"`
	// MoreThere means that GitHub has more than were counted.
	MoreThere bool `json:"moreThere,omitempty"`
	// Linked issues were synced before. They go on whatever the user chooses.
	Linked int `json:"linked,omitempty"`
}

type GitHubSyncParams struct {
	ProjectID string `json:"projectId"`
}

// GitHubSyncStartParams turns the sync on. It repeats what the user was shown,
// and is refused if that has changed.
type GitHubSyncStartParams struct {
	ProjectID string `json:"projectId"`
	RepoID    int64  `json:"repoId"`
	Private   bool   `json:"private"`
	Account   string `json:"account"`
	Existing  bool   `json:"existing"` // also the open issues from before
}
