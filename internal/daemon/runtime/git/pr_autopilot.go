package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const ReviewMarker = "<!-- nova-review-agent -->"

var fullNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+$`)

func ValidPRRepo(repo string) bool {
	return fullNamePattern.MatchString(repo) && !strings.HasSuffix(repo, "/.") && !strings.HasSuffix(repo, "/..")
}

type PRFeedback struct {
	ID, Body, State, Path, AuthorAssociation string
	Line                                     int
	CreatedAt                                time.Time
	Author                                   struct {
		Login string
		Type  string `json:"__typename"`
	}
}

type PRObservation struct {
	State, URL, Author                  string
	HeadSHA, HeadBranch, HeadRepo       string
	BaseBranch, BaseSHA, ReviewDecision string
	Mergeable                           *bool
	CrossRepository                     bool
	Failed, Pending                     int
	ChecksTruncated                     bool
	FailedChecks                        []string
	Reviews                             []PRFeedback
	Unresolved                          [][]PRFeedback
}

// Query the rollup and review authors with the head in a single snapshot.
// Unlike gh pr view, GraphQL distinguishes automation accounts from users.
const prObservationQuery = `query($owner:String!, $repo:String!, $number:Int!) {
 repository(owner:$owner,name:$repo) {
  pullRequest(number:$number) {
   state url author { login } headRefOid headRefName baseRefName baseRefOid
   isCrossRepository headRepository { nameWithOwner } mergeable reviewDecision
   latestOpinionatedReviews(last:100) { nodes { id state body createdAt authorAssociation author { login __typename } } }
   reviewThreads(last:100) { nodes { isResolved comments(last:100) { nodes {
    id body createdAt path line authorAssociation author { login __typename }
   } } } }
   commits(last:1) { nodes { commit { statusCheckRollup { contexts(first:100) {
    pageInfo { hasNextPage }
    nodes { ... on CheckRun { name status conclusion } ... on StatusContext { context state } }
   } } } } }
  }
 }
}`

func (c *PullsClient) Observe(ctx context.Context, repo string, number int) (PRObservation, error) {
	var obs PRObservation
	if !ValidPRRepo(repo) || number <= 0 {
		return obs, errors.New("invalid pull request")
	}
	owner, name, _ := strings.Cut(repo, "/")
	out, err := c.runGH(ctx, "", "api", "graphql", "-f", "query="+prObservationQuery, "-f", "owner="+owner, "-f", "repo="+name, "-F", "number="+strconv.Itoa(number))
	if err != nil {
		return obs, err
	}
	var result struct {
		Errors []struct{ Message string }
		Data   struct {
			Repository struct {
				PullRequest struct {
					State, URL, HeadRefOid, HeadRefName                string
					BaseRefName, BaseRefOid, Mergeable, ReviewDecision string
					HeadRepository                                     struct{ NameWithOwner string }
					IsCrossRepository                                  bool
					Author                                             struct{ Login string }
					LatestOpinionatedReviews                           struct{ Nodes []PRFeedback }
					ReviewThreads                                      struct {
						Nodes []struct {
							IsResolved bool
							Comments   struct{ Nodes []PRFeedback }
						}
					}
					Commits struct {
						Nodes []struct {
							Commit struct {
								StatusCheckRollup struct {
									Contexts struct {
										PageInfo struct{ HasNextPage bool }
										Nodes    []ghCheckRollup
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return obs, err
	}
	pr := result.Data.Repository.PullRequest
	if len(result.Errors) > 0 || pr.HeadRefOid == "" || pr.State == "" {
		return obs, errors.New("GitHub returned an incomplete pull request")
	}
	obs = PRObservation{State: pr.State, URL: pr.URL, Author: pr.Author.Login, HeadSHA: pr.HeadRefOid, HeadBranch: pr.HeadRefName, HeadRepo: pr.HeadRepository.NameWithOwner,
		BaseBranch: pr.BaseRefName, BaseSHA: pr.BaseRefOid, ReviewDecision: pr.ReviewDecision, CrossRepository: pr.IsCrossRepository, Reviews: pr.LatestOpinionatedReviews.Nodes}
	if pr.Mergeable == "MERGEABLE" || pr.Mergeable == "CONFLICTING" {
		v := pr.Mergeable == "MERGEABLE"
		obs.Mergeable = &v
	}
	for _, thread := range pr.ReviewThreads.Nodes {
		if !thread.IsResolved {
			obs.Unresolved = append(obs.Unresolved, thread.Comments.Nodes)
		}
	}
	for _, node := range pr.Commits.Nodes {
		contexts := node.Commit.StatusCheckRollup.Contexts
		obs.ChecksTruncated = contexts.PageInfo.HasNextPage
		for _, raw := range contexts.Nodes {
			check := convertGHCheck(raw)
			switch check.Conclusion {
			case "success", "skipped", "neutral":
			case "failure", "cancelled", "timed_out", "action_required", "startup_failure", "stale":
				obs.Failed++
				obs.FailedChecks = append(obs.FailedChecks, check.Name)
			default:
				obs.Pending++
			}
		}
	}
	return obs, nil
}

// PostReview never takes an event from the provider. Include the marker on
// inline comments as well, since GitHub returns those as separate feedback.
func (c *PullsClient) PostReview(ctx context.Context, a protocol.PRAutopilot, report protocol.PRReviewReport) error {
	if !ValidPRRepo(a.RepoFullName) || a.PRNumber <= 0 || a.HeadSHA == "" {
		return errors.New("invalid review target")
	}
	endpoint := fmt.Sprintf("repos/%s/pulls/%d/reviews", a.RepoFullName, a.PRNumber)
	body := ReviewMarker + "\n**Nova review · " + string(report.Verdict) + "**\n\n" + report.Summary
	var comments []map[string]any
	for _, f := range report.Findings {
		comments = append(comments, map[string]any{"path": f.Path, "line": f.Line, "side": "RIGHT", "body": ReviewMarker + "\n" + f.Body})
	}
	post := func() error {
		payload := map[string]any{"event": "COMMENT", "commit_id": a.HeadSHA, "body": body}
		if len(comments) > 0 {
			payload["comments"] = comments
		}
		input, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = c.runGHInput(ctx, "", nil, input, "api", "--method", "POST", endpoint, "--input", "-")
		return err
	}
	err := post()
	var gh *GHError
	if len(comments) == 0 || !errors.As(err, &gh) || !strings.Contains(gh.Stderr, "422") {
		return err
	}
	for _, f := range report.Findings {
		body += fmt.Sprintf("\n\n- `%s:%d` %s", f.Path, f.Line, f.Body)
	}
	comments = nil
	return post()
}
