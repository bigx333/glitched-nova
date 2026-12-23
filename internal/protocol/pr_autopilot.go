package protocol

import "time"

type PRReadiness string
type PRReadinessReason string
type PRReviewStatus string

const (
	PRDone         PRReadiness = "done"
	PRClosed       PRReadiness = "closed"
	PRReviewFailed PRReadiness = "review_failed"
	PRWaiting      PRReadiness = "waiting"
	PRNeedsFix     PRReadiness = "needs_fix"

	PRChecks       PRReadinessReason = "checks"
	PRReview       PRReadinessReason = "review"
	PRMergeability PRReadinessReason = "mergeability"
	PRConflict     PRReadinessReason = "conflict"
	PRCI           PRReadinessReason = "ci"

	ReviewRunning  PRReviewStatus = "running"
	ReviewClean    PRReviewStatus = "clean"
	ReviewBlocking PRReviewStatus = "blocking"
	ReviewFailed   PRReviewStatus = "failed"
)

type PRFinding struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Body string `json:"body"`
}

type PRReviewReport struct {
	Verdict  PRReviewStatus `json:"verdict"`
	Summary  string         `json:"summary"`
	Findings []PRFinding    `json:"findings"`
}

// PRAutopilot is the durable state of one thread's current pull request.
// Only configuration is client writable. Run ownership and budgets survive disabling.
type PRAutopilot struct {
	ThreadID             string            `json:"threadId"`
	ProjectID            string            `json:"projectId"`
	Enabled              bool              `json:"enabled"`
	RepoFullName         string            `json:"repoFullName"`
	PRNumber             int               `json:"prNumber"`
	PRURL                string            `json:"prUrl"`
	HeadSHA              string            `json:"headSha"`
	HeadBranch           string            `json:"headBranch"`
	ReadinessStatus      PRReadiness       `json:"readinessStatus"`
	ReadinessReason      PRReadinessReason `json:"readinessReason"`
	NeedsUser            bool              `json:"needsUser"`
	PendingWake          bool              `json:"pendingWake"`
	WakeGeneration       int64             `json:"wakeGeneration"`
	HandledWakeKeys      []string          `json:"handledWakeKeys"`
	FeedbackCursor       string            `json:"feedbackCursor"`
	TurnsOnHead          int               `json:"turnsOnHead"`
	TurnsHeadSHA         string            `json:"turnsHeadSha"`
	AutomaticTurns       int               `json:"automaticTurns"`
	AutomaticRunID       string            `json:"automaticRunId"`
	StoppedRunID         string            `json:"stoppedRunId"`
	ReviewHeadSHA        string            `json:"reviewHeadSha"`
	ReviewStatus         PRReviewStatus    `json:"reviewStatus"`
	ReviewAttempts       int               `json:"reviewAttempts"`
	ReviewFindings       []PRFinding       `json:"reviewFindings"`
	ReviewUpdatedAt      time.Time         `json:"reviewUpdatedAt"`
	AutoReviewEnabled    bool              `json:"autoReviewEnabled"`
	MergeabilityRechecks int               `json:"mergeabilityRechecks"`
	LastError            string            `json:"lastError,omitempty"`
	UpdatedAt            time.Time         `json:"updatedAt"`
}

type PRAutopilotParams struct {
	ThreadID string `json:"threadId"`
}

type PRAutopilotSetParams struct {
	ThreadID          string `json:"threadId"`
	RepoFullName      string `json:"repoFullName,omitempty"`
	PRNumber          int    `json:"prNumber,omitempty"`
	Enabled           *bool  `json:"enabled,omitempty"`
	AutoReviewEnabled *bool  `json:"autoReviewEnabled,omitempty"`
}

type PRAutopilotListParams struct {
	ProjectID   string `json:"projectId,omitempty"`
	EnabledOnly bool   `json:"enabledOnly,omitempty"`
}

type PRAutopilotListResult struct {
	Items []PRAutopilot `json:"items"`
}
