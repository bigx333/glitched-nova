package store

import (
	"context"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// ApplyGitHubComment adds a comment from GitHub, or changes the text of the one
// that the link names, together with the link.
func (s *Store) ApplyGitHubComment(ctx context.Context, l GitHubCommentLink, author string, at time.Time) error {
	link, err := saveGitHubCommentLink(l)
	if err != nil {
		return err
	}
	now := timeToInt64(nowUTC())
	change := sqlite.Statement{SQL: `UPDATE issue_comments SET body = ?, updated_at = ? WHERE id = ?`, Args: []any{l.Agreed, now, l.CommentID}}
	if author != "" {
		change = sqlite.Statement{
			SQL:  `INSERT INTO issue_comments (id, issue_id, author, body, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			Args: []any{l.CommentID, l.IssueID, author, l.Agreed, timeToInt64(at), now},
		}
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{link, change})
	return err
}

// GitHubCommentToSend is a comment that GitHub doesn't have, with its link if it
// was tried before.
type GitHubCommentToSend struct {
	Comment protocol.IssueComment
	Link    *GitHubCommentLink
}

// GitHubCommentsToSend returns the comments that a repository doesn't have on
// issues that it has, oldest first. Those that are in another repository,
// or may be, stay there, as others can have written in them.
func (s *Store) GitHubCommentsToSend(ctx context.Context, repoID int64) ([]GitHubCommentToSend, error) {
	rows, err := s.readQuery(ctx, `SELECT c.id, c.issue_id, c.author, c.body, c.created_at, l.marker, l.tried_at, l.agreed_body, l.problem, l.author
		FROM issue_comments c
		JOIN github_issue_links i ON i.issue_id = c.issue_id AND i.repo_id = ? AND i.number > 0 AND i.gone = 0
		LEFT JOIN github_comment_links l ON l.comment_id = c.id AND l.repo_id = i.repo_id
		WHERE COALESCE(l.github_id, 0) = 0 AND NOT EXISTS (SELECT 1 FROM github_comment_links o WHERE o.comment_id = c.id AND (o.only_here = 1 OR o.github_id > 0 OR (o.tried_at > 0 AND o.problem = '' AND o.repo_id <> i.repo_id)))
		ORDER BY c.created_at, c.id`, repoID)
	if err != nil {
		return nil, err
	}
	out := make([]GitHubCommentToSend, 0, len(rows.Values))
	for _, r := range rows.Values {
		c := GitHubCommentToSend{Comment: protocol.IssueComment{ID: asString(r[0]), IssueID: asString(r[1]), Author: asString(r[2]), Body: asString(r[3]), CreatedAt: asTime(r[4])}}
		if marker := asString(r[5]); marker != "" {
			c.Link = &GitHubCommentLink{CommentID: c.Comment.ID, IssueID: c.Comment.IssueID, RepoID: repoID, Marker: marker, TriedAt: asTime(r[6]), Agreed: asString(r[7]), Problem: asString(r[8]), Author: asString(r[9])}
		}
		out = append(out, c)
	}
	return out, nil
}
