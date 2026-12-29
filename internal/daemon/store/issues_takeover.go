package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// IssueExport is a page of the issues on a machine.
type IssueExport struct {
	protocol.IssueListResult
	Comments []protocol.IssueComment           `json:"comments"`
	Projects map[string]protocol.LaunchProject `json:"projects"` // by the ID there

	MaxNumber int `json:"maxNumber"`      // of all the issues there
	Next      int `json:"next,omitempty"` // how many to skip for the next page

	// Relations are those of all the issues there. Only the first page has them,
	// and each one is stored with the later of its two issues.
	Relations []protocol.IssueRelation `json:"relations,omitempty"`
}

// What one machine can hand over at once.
const (
	MaxIssuesTaken    = 500
	MaxRelationsTaken = 20_000
	MaxIssueRows      = 500 // comments, links, relations and labels of one issue, each, and all labels
	MaxIssueText      = 1 << 20
	MaxIssueName      = 1000
	maxIssueNumber    = 1_000_000
)

// TakeOverIssues stores a page of the issues of another machine that this one never took
// before, all in one transaction, and returns their IDs. The caller has checked
// their Captains, projects and links to threads. An issue whose code is in use
// here gets the next number, and says what it was called.
func (s *Store) TakeOverIssues(ctx context.Context, hostID, hostName string, there IssueExport) ([]string, error) {
	var taken []string
	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		known, codes, positions := map[string]bool{}, map[string]bool{}, map[string]int{}
		next, live, theirs := min(max(there.MaxNumber, 0), maxIssueNumber), map[string]bool{}, map[string]bool{}
		rows, err := writer.Query(ctx, `SELECT id, code, number, state_id, position FROM issues`)
		if err != nil {
			return err
		}
		for _, r := range rows.Values {
			known[asString(r[0])], live[asString(r[0])], codes[asString(r[1])] = true, true, true
			next = max(next, asInt(r[2]))
			positions[asString(r[3])] = max(positions[asString(r[3])], asInt(r[4])+1)
		}
		if rows, err = writer.Query(ctx, `SELECT issue_id, host_id FROM issue_takeovers`); err != nil {
			return err
		}
		for _, r := range rows.Values {
			id := asString(r[0])
			known[id], theirs[id] = true, live[id] && asString(r[1]) == hostID
		}
		var issues []protocol.Issue
		for _, iss := range there.Issues {
			if !strings.HasPrefix(iss.ID, "iss_") || len(iss.ID) > 64 || known[iss.ID] {
				continue
			}
			known[iss.ID] = true
			issues = append(issues, iss)
			if iss.Number <= maxIssueNumber {
				next = max(next, iss.Number)
			}
		}

		states, err := listIssueStatesConn(ctx, writer)
		if err != nil {
			return err
		}
		if len(states) == 0 {
			return fmt.Errorf("%w: no issue states configured", ErrConflict)
		}
		stateHere := func(id string) string {
			i := slices.IndexFunc(there.States, func(st protocol.IssueState) bool { return st.ID == id })
			for _, same := range []func(st protocol.IssueState) bool{
				func(st protocol.IssueState) bool { return st.ID == id },
				func(st protocol.IssueState) bool { return i >= 0 && strings.EqualFold(st.Name, there.States[i].Name) },
				func(st protocol.IssueState) bool { return i >= 0 && st.Category == there.States[i].Category },
				func(st protocol.IssueState) bool { return st.IsDefault },
			} {
				if j := slices.IndexFunc(states, same); j >= 0 {
					return states[j].ID
				}
			}
			return states[0].ID
		}
		labels, err := listIssueLabelsConn(ctx, writer)
		if err != nil {
			return err
		}

		var stmts []sqlite.Statement
		add := func(sql string, args ...any) { stmts = append(stmts, sqlite.Statement{SQL: sql, Args: args}) }
		labelHere := func(id string) string {
			i := slices.IndexFunc(there.Labels, func(l protocol.IssueLabel) bool { return l.ID == id })
			if i < 0 {
				return ""
			}
			name := Cut(strings.TrimSpace(there.Labels[i].Name), MaxIssueName)
			if j := slices.IndexFunc(labels, func(l protocol.IssueLabel) bool { return l.Name == name }); j >= 0 {
				return labels[j].ID
			}
			if name == "" || len(labels) >= MaxIssueRows {
				return ""
			}
			l := protocol.IssueLabel{ID: "lbl_" + uuid.NewString(), Name: name, Color: Cut(there.Labels[i].Color, 32)}
			labels = append(labels, l)
			add(`INSERT INTO issue_labels (id, name, color) VALUES (?, ?, ?)`, l.ID, l.Name, l.Color)
			return l.ID
		}
		now := timeToInt64(nowUTC())
		fresh := map[string]bool{}
		for _, iss := range issues {
			fresh[iss.ID] = true
			prefix := iss.Code[:max(strings.LastIndex(iss.Code, "-"), 0)]
			if !issuePrefix.MatchString(prefix) {
				prefix = "CAP"
			}
			code := fmt.Sprintf("%s-%d", prefix, iss.Number)
			text := Cut(iss.Description, MaxIssueText)
			if code != iss.Code || iss.Number < 1 || iss.Number > maxIssueNumber || codes[code] {
				next++
				iss.Number, code = next, fmt.Sprintf("%s-%d", prefix, next)
				text = strings.TrimSpace(text + fmt.Sprintf("\n\nWas %s on %s.", Cut(iss.Code, 64), hostName))
			}
			codes[code] = true
			state := stateHere(iss.StateID)
			add(`INSERT INTO issues (id, code, number, project_id, remote_captain_id, captain_id, from_host_id, title, description, state_id, priority, assignee, position, due_date, unread, archived_at, created_at, updated_at)
				VALUES (?, ?, ?, ?, COALESCE((SELECT captain_id FROM remote_captains WHERE captain_id = ?), ''), (SELECT id FROM threads WHERE id = ?), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				iss.ID, code, iss.Number, nullString(iss.ProjectID), iss.CaptainID, iss.CaptainID, hostID, Cut(iss.Title, MaxIssueName), text, state,
				min(max(int(iss.Priority), 0), 4), Cut(iss.Assignee, MaxIssueName), positions[state], nullTime(iss.DueDate), boolToInt(iss.Unread), nullTime(iss.ArchivedAt),
				timeToInt64(iss.CreatedAt), timeToInt64(iss.UpdatedAt))
			positions[state]++
			add(`INSERT INTO issue_takeovers (issue_id, host_id, taken_at) VALUES (?, ?, ?)`, iss.ID, hostID, now)
			for _, id := range firstOf(iss.LabelIDs) {
				if l := labelHere(id); l != "" {
					add(`INSERT OR IGNORE INTO issue_label_assignments (issue_id, label_id) VALUES (?, ?)`, iss.ID, l)
				}
			}
			for kind, targets := range map[string][]string{issueLinkKindThread: iss.LinkedThreadIDs, issueLinkKindPRURL: iss.LinkedPRURLs} {
				for i, target := range firstOf(targets) {
					add(`INSERT OR IGNORE INTO issue_links (id, issue_id, kind, target, created_at) VALUES (?, ?, ?, ?, ?)`, "lnk_"+uuid.NewString(), iss.ID, kind, Cut(target, MaxIssueName), timeToInt64(iss.CreatedAt)+int64(i))
				}
			}
			taken = append(taken, iss.ID)
		}
		for _, r := range there.Relations {
			a, b := r.IssueID, r.TargetIssueID
			if (fresh[a] || fresh[b]) && (fresh[a] || theirs[a]) && (fresh[b] || theirs[b]) && slices.Contains(relationKinds, r.Kind) {
				add(`INSERT OR IGNORE INTO issue_relations (id, issue_id, target_issue_id, kind, created_at) VALUES (?, ?, ?, ?, ?)`, "irel_"+uuid.NewString(), a, b, string(r.Kind), timeToInt64(r.CreatedAt))
			}
		}
		count := map[string]int{}
		for _, c := range there.Comments {
			if count[c.IssueID]++; fresh[c.IssueID] && count[c.IssueID] <= MaxIssueRows {
				add(`INSERT INTO issue_comments (id, issue_id, author, body, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`, "icm_"+uuid.NewString(), c.IssueID, Cut(c.Author, MaxIssueName), Cut(c.Body, MaxIssueText), timeToInt64(c.CreatedAt), timeToInt64(c.UpdatedAt))
			}
		}
		if len(stmts) == 0 {
			return nil
		}
		_, err = writer.Transaction(ctx, stmts)
		return err
	})
	if err != nil {
		return nil, err
	}
	return taken, nil
}

var issuePrefix = regexp.MustCompile(`^[\p{L}\p{N}_-]{1,32}$`)

var relationKinds = []protocol.IssueRelationKind{protocol.IssueRelationBlocks, protocol.IssueRelationBlockedBy, protocol.IssueRelationRelated, protocol.IssueRelationDuplicate}

func firstOf[T any](list []T) []T { return list[:min(len(list), MaxIssueRows)] }

// Cut shortens s to at most n bytes.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
