package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// A crew thread can run on another machine than its Captain. The hub keeps the
// link between the two. The crew's machine keeps the name of its Captain, which
// has no row in its threads table, and what the crew has to tell it until the
// hub has stored that.

// CrewLink is the hub's record of a crew thread on another machine.
type CrewLink struct {
	ThreadID       string
	HostID         string
	CaptainID      string
	ParentThreadID string // who started it, when that isn't the Captain
	Title          string
	Starting       bool // the thread may not exist yet
	Archived       bool
	Leaving        bool // no longer crew, but its machine may not know yet
	// Replaces is empty once the thread's machine agrees that it is in this crew.
	// Until then the hub only wants it there. It has the Captains that the thread
	// may be taken from, as a JSON list in which "" is none, or anyCaptain.
	Replaces string
	// ByHub is set for a thread that the hub had made there. Of others, only
	// machines say where they are, so they don't act for their Captain on the hub.
	ByHub     bool
	CreatedAt time.Time
}

const anyCaptain = "*"

// Active reports whether the thread is in the crew, which gives it its rights.
func (l CrewLink) Active() bool { return !l.Leaving && l.Replaces == "" }

// From returns the Captains in Replaces, or nil for any.
func (l CrewLink) From() (from []string) {
	_ = json.Unmarshal([]byte(l.Replaces), &from)
	return from
}

// CrewCaptain is what a crew thread's machine knows about a Captain elsewhere.
type CrewCaptain struct {
	CaptainID      string `json:"captainId"`
	ParentThreadID string `json:"parentThreadId,omitempty"` // when that is elsewhere too
	Title          string `json:"title,omitempty"`
	Alias          string `json:"alias,omitempty"`
	Rules          string `json:"rules,omitempty"` // CREW.md of its Drive
}

// CrewReport is something for a Captain (or the crew thread that started this
// one) from crew on another machine: a finished run, or a message.
type CrewReport struct {
	ID        string          `json:"id"` // the same whenever the report is sent again
	ThreadID  string          `json:"threadId"`
	TargetID  string          `json:"targetId"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

// keepDeliveredCrewReports is how long the hub remembers reports, so that one
// sent again after a lost confirmation isn't delivered twice.
const keepDeliveredCrewReports = 30 * 24 * time.Hour

// --- On the hub ---

func (s *Store) SaveCrewLink(ctx context.Context, l CrewLink) error {
	if l.ThreadID == "" || l.HostID == "" || l.CaptainID == "" {
		return ErrInvalidInput
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO crew_links (thread_id, host_id, captain_id, parent_thread_id, title, starting, archived, leaving, by_hub, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(thread_id) DO UPDATE SET by_hub = by_hub AND host_id = excluded.host_id, host_id = excluded.host_id, captain_id = excluded.captain_id,
			parent_thread_id = excluded.parent_thread_id, title = excluded.title, starting = excluded.starting, archived = excluded.archived, leaving = excluded.leaving`,
		Args: []any{l.ThreadID, l.HostID, l.CaptainID, l.ParentThreadID, ThreadTitle(l.Title), boolToInt(l.Starting), boolToInt(l.Archived), boolToInt(l.Leaving), boolToInt(l.ByHub), nowUTC().UnixNano()},
	}})
	return err
}

// WantCrewLink notes that the hub wants the thread of l in that crew, whatever it
// wanted before. If only a free thread may be taken, it returns ErrConflict for
// one in the crew of another Captain.
func (s *Store) WantCrewLink(ctx context.Context, l CrewLink, free bool) error {
	l.Replaces = anyCaptain
	if free {
		from, _ := json.Marshal([]string{"", l.CaptainID})
		l.Replaces = string(from)
	}
	res, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO crew_links (thread_id, host_id, captain_id, title, archived, replaces, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)
			ON CONFLICT(thread_id) DO UPDATE SET by_hub = by_hub AND host_id = ?2, host_id = ?2, captain_id = ?3, title = ?4, archived = ?5, starting = 0, leaving = 0,
			parent_thread_id = CASE WHEN captain_id = ?3 THEN parent_thread_id ELSE '' END,
			replaces = CASE WHEN ?8 AND leaving THEN json_insert(?6, '$[#]', captain_id) WHEN ?8 AND host_id = ?2 THEN replaces ELSE ?6 END
			WHERE NOT ?8 OR leaving OR captain_id = ?3`,
		Args: []any{l.ThreadID, l.HostID, l.CaptainID, ThreadTitle(l.Title), boolToInt(l.Archived), l.Replaces, nowUTC().UnixNano(), boolToInt(free)},
	}})
	if err == nil && res[0].Changes == 0 {
		err = fmt.Errorf("%w: the thread is in another crew", ErrConflict)
	}
	return err
}

// AgreeCrewLink notes that the thread's machine has it in the crew of l. It returns
// ErrConflict if the hub no longer wants it there.
func (s *Store) AgreeCrewLink(ctx context.Context, l CrewLink) error {
	res, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE crew_links SET replaces = '' WHERE thread_id = ? AND host_id = ? AND captain_id = ? AND leaving = 0`,
		Args: []any{l.ThreadID, l.HostID, l.CaptainID},
	}})
	if err == nil && res[0].Changes == 0 {
		err = fmt.Errorf("%w: the thread was taken out of the crew meanwhile", ErrConflict)
	}
	return err
}

// PlaceCrewLink stores a link unless the thread has one, on whatever machine. It
// returns the link that stands, and whether it is this one.
func (s *Store) PlaceCrewLink(ctx context.Context, l CrewLink) (there CrewLink, placed bool, err error) {
	if l.ThreadID == "" || l.HostID == "" || l.CaptainID == "" {
		return CrewLink{}, false, ErrInvalidInput
	}
	err = s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, selectCrewLinks+`WHERE thread_id = ?`, l.ThreadID)
		if err != nil {
			return err
		}
		if links := scanCrewLinks(rows); len(links) > 0 {
			there = links[0]
			return nil
		}
		there, placed = l, true
		_, err = writer.Transaction(ctx, []sqlite.Statement{{
			SQL: `INSERT INTO crew_links (thread_id, host_id, captain_id, parent_thread_id, title, starting, archived, leaving, by_hub, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			Args: []any{l.ThreadID, l.HostID, l.CaptainID, l.ParentThreadID, ThreadTitle(l.Title), boolToInt(l.Starting), boolToInt(l.Archived), boolToInt(l.Leaving), boolToInt(l.ByHub), nowUTC().UnixNano()},
		}})
		return err
	})
	return there, placed && err == nil, err
}

// AddCrewLink is PlaceCrewLink for a thread that its machine told of.
func (s *Store) AddCrewLink(ctx context.Context, l CrewLink) error {
	l.Starting, l.Leaving, l.ByHub = false, false, false
	_, _, err := s.PlaceCrewLink(ctx, l)
	return err
}

const selectCrewLinks = `SELECT thread_id, host_id, captain_id, parent_thread_id, title, starting, archived, leaving, created_at, by_hub, replaces
		FROM crew_links `

func (s *Store) crewLinks(ctx context.Context, where string, args ...any) ([]CrewLink, error) {
	rows, err := s.readQuery(ctx, selectCrewLinks+where+` ORDER BY created_at, thread_id`, args...)
	if err != nil {
		return nil, err
	}
	return scanCrewLinks(rows), nil
}

func scanCrewLinks(rows sqlite.Rows) []CrewLink {
	out := make([]CrewLink, 0, len(rows.Values))
	for _, r := range rows.Values {
		l := CrewLink{ThreadID: asString(r[0]), HostID: asString(r[1]), CaptainID: asString(r[2]), ParentThreadID: asString(r[3]),
			Title: asString(r[4]), Starting: asBool(r[5]), Archived: asBool(r[6]), Leaving: asBool(r[7]), ByHub: asBool(r[9]), Replaces: asString(r[10])}
		if at := asTimePtr(r[8]); at != nil {
			l.CreatedAt = *at
		}
		out = append(out, l)
	}
	return out
}

// CrewLinks returns the links of all crew that run on other machines.
func (s *Store) CrewLinks(ctx context.Context) ([]CrewLink, error) {
	return s.crewLinks(ctx, "WHERE leaving = 0 AND replaces = ''")
}

func (s *Store) CrewLinksOf(ctx context.Context, captainID string) ([]CrewLink, error) {
	return s.crewLinks(ctx, "WHERE leaving = 0 AND replaces = '' AND captain_id = ?", captainID)
}

// CrewLinksOn also returns the links that the machine hasn't agreed to yet: it may
// have the crew by now.
func (s *Store) CrewLinksOn(ctx context.Context, hostID string) ([]CrewLink, error) {
	return s.crewLinks(ctx, "WHERE leaving = 0 AND host_id = ?", hostID)
}

func (s *Store) CrewLink(ctx context.Context, threadID string) (CrewLink, error) {
	links, err := s.crewLinks(ctx, "WHERE leaving = 0 AND replaces = '' AND thread_id = ?", threadID)
	if err == nil && len(links) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return CrewLink{}, err
	}
	return links[0], nil
}

// LastCrewLink is CrewLink that also returns a link that isn't active.
func (s *Store) LastCrewLink(ctx context.Context, threadID string) (CrewLink, error) {
	links, err := s.crewLinks(ctx, "WHERE thread_id = ?", threadID)
	if err != nil || len(links) == 0 {
		return CrewLink{}, cmp.Or(err, ErrNotFound)
	}
	return links[0], nil
}

// AllCrewLinks also returns the links of threads that are leaving.
func (s *Store) AllCrewLinks(ctx context.Context) ([]CrewLink, error) { return s.crewLinks(ctx, "") }

// LeaveCrewLink ends a link. It is kept until the thread's machine knows. A
// thread that has moved to another Captain meanwhile stays there.
func (s *Store) LeaveCrewLink(ctx context.Context, threadID, captainID string) error {
	res, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET leaving = 1, replaces = '' WHERE thread_id = ? AND captain_id = ?`, Args: []any{threadID, captainID}}})
	if err == nil && res[0].Changes == 0 {
		err = ErrNotFound
	}
	return err
}

func (s *Store) DeleteCrewLink(ctx context.Context, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM crew_links WHERE thread_id = ?`, Args: []any{threadID}}})
	return err
}

// CrewLinkStarted notes that a crew thread's start is over, one way or another.
func (s *Store) CrewLinkStarted(ctx context.Context, threadID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET starting = 0 WHERE thread_id = ?`, Args: []any{threadID}}})
	return err
}

// SettleCrewLinks notes that no start of crew is under way, as when the hub
// starts. What a start before that made, the next collection finds out.
func (s *Store) SettleCrewLinks(ctx context.Context) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET starting = 0 WHERE starting = 1`}})
	return err
}

// DropCrewLink deletes l, unless it has changed whose crew the thread is since
// l was read. If the hub wanted it instead of a removal, that still stands.
func (s *Store) DropCrewLink(ctx context.Context, l CrewLink) error {
	drop := `DELETE FROM crew_links`
	if len(l.From()) > 2 {
		drop = `UPDATE crew_links SET leaving = 1, replaces = ''`
	}
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  drop + ` WHERE thread_id = ? AND host_id = ? AND captain_id = ? AND leaving = ? AND replaces = ? AND starting = 0`,
		Args: []any{l.ThreadID, l.HostID, l.CaptainID, boolToInt(l.Leaving), l.Replaces},
	}})
	return err
}

// DescribeCrewLink stores the title of a crew thread and whether it is archived.
func (s *Store) DescribeCrewLink(ctx context.Context, threadID, title string, archived bool) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE crew_links SET title = ?, archived = ? WHERE thread_id = ?`, Args: []any{ThreadTitle(title), boolToInt(archived), threadID},
	}})
	return err
}

func (s *Store) DeleteCrewLinksOn(ctx context.Context, hostID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM crew_links WHERE host_id = ?`, Args: []any{hostID}}})
	return err
}

// ReceiveCrewReports stores reports for delivery. One that was received before
// is ignored, whether or not it has been delivered. They tell the end of runs.
func (s *Store) ReceiveCrewReports(ctx context.Context, reports []CrewReport, runs ...string) error {
	if len(reports) == 0 {
		return nil
	}
	stmts := append(runEndsTold(runs), sqlite.Statement{SQL: `DELETE FROM crew_inbox WHERE delivered_at < ? AND id NOT LIKE 'end:%'`, Args: []any{nowUTC().Add(-keepDeliveredCrewReports).UnixNano()}})
	for _, r := range reports {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `INSERT OR IGNORE INTO crew_inbox (id, thread_id, target_id, payload_json, created_at) VALUES (?, ?, ?, ?, ?)`,
			Args: []any{r.ID, r.ThreadID, r.TargetID, string(r.Payload), r.CreatedAt.UnixNano()},
		})
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}

// UndeliveredCrewReports returns what was received and not delivered, oldest first.
func (s *Store) UndeliveredCrewReports(ctx context.Context) ([]CrewReport, error) {
	return s.crewReports(ctx, `SELECT id, thread_id, target_id, payload_json, created_at FROM crew_inbox WHERE delivered_at IS NULL ORDER BY created_at, id`)
}

// UnreadCrewReports returns what a thread on this machine hasn't read yet, oldest first.
func (s *Store) UnreadCrewReports(ctx context.Context, targetID string) ([]CrewReport, error) {
	return s.crewReports(ctx, `SELECT id, thread_id, target_id, payload_json, created_at FROM crew_inbox WHERE target_id = ? AND delivered_at IS NULL ORDER BY created_at, id`, targetID)
}

// MarkCrewReportShown notes that the chat of its target has a card of it.
func (s *Store) MarkCrewReportShown(ctx context.Context, id string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET payload_json = json_set(payload_json, '$.shown', json('true')) WHERE id = ?`, Args: []any{id}}})
	return err
}

// RetargetCrewReport gives an undelivered report for fromID to another thread.
func (s *Store) RetargetCrewReport(ctx context.Context, id, fromID, targetID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET target_id = ?1, payload_json = json_remove(payload_json, '$.shown') WHERE id = ?2 AND target_id = ?3 AND delivered_at IS NULL`, Args: []any{targetID, id, fromID}}})
	return err
}

// ReturnCrewReport gives report id, which was for the thread fromID, to its
// Captain instead, since the machine of fromID sent it back. It returns false if
// there is no such report, or it was for another thread. If the Captain has it
// already, there is nothing to do.
func (s *Store) ReturnCrewReport(ctx context.Context, id, fromID, captainID string) (bool, error) {
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE crew_inbox SET target_id = ?1, delivered_at = NULL, payload_json = json_set(json_remove(payload_json, '$.shown'), '$.captainId', ?1)
			WHERE id = ?2 AND target_id = ?3`,
		Args: []any{captainID, id, fromID}}}); err != nil {
		return false, err
	}
	rows, err := s.readQuery(ctx, `SELECT 1 FROM crew_inbox WHERE id = ? AND target_id = ?`, id, captainID)
	return err == nil && len(rows.Values) > 0, err
}

// MarkCrewReportsDelivered notes that targetID has the reports, unless they are for another thread by now.
func (s *Store) MarkCrewReportsDelivered(ctx context.Context, targetID string, ids []string) error {
	stmts := make([]sqlite.Statement, 0, len(ids))
	for _, id := range ids {
		stmts = append(stmts, sqlite.Statement{SQL: `UPDATE crew_inbox SET delivered_at = ? WHERE id = ? AND target_id = ?`, Args: []any{nowUTC().UnixNano(), id, targetID}})
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}

// untoldRunEnd notes, with the end of a crew thread's run, that its news isn't
// stored yet. The note is in crew_inbox as if delivered, so nobody gets it.
func untoldRunEnd(threadID, runID string, now int64) sqlite.Statement {
	return sqlite.Statement{SQL: `INSERT OR IGNORE INTO crew_inbox (id, thread_id, target_id, payload_json, created_at, delivered_at)
		SELECT 'end:' || ?, id, '', '{}', ?, ? FROM threads WHERE id = ? AND (kind = 'subagent' OR captain_id IS NOT NULL
			OR id IN (SELECT thread_id FROM crew_captains) OR parent_thread_id IN (SELECT id FROM threads WHERE kind = 'captain'))`,
		Args: []any{runID, now, now, threadID}}
}

// UntoldRunEnds returns the completed and failed runs of crew whose news was
// never stored. It is for the start: notes of other runs go.
func (s *Store) UntoldRunEnds(ctx context.Context) ([]protocol.Run, error) {
	if _, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM crew_inbox WHERE id >= 'end:' AND id < 'end;'
		AND substr(id, 5) NOT IN (SELECT id FROM runs WHERE status IN ('completed', 'failed'))`}}); err != nil {
		return nil, err
	}
	rows, err := s.readQuery(ctx, `SELECT `+runColumns+`
		FROM runs WHERE id IN (SELECT substr(id, 5) FROM crew_inbox WHERE id >= 'end:' AND id < 'end;') ORDER BY completed_at, ordinal`)
	if err != nil {
		return nil, err
	}
	var out []protocol.Run
	for _, r := range rows.Values {
		out = append(out, scanRun(r))
	}
	return out, nil
}

// RunEndsTold notes that ended runs have no news to store.
func (s *Store) RunEndsTold(ctx context.Context, runIDs ...string) error {
	_, err := s.WriteTx(ctx, runEndsTold(runIDs))
	return err
}

func runEndsTold(runIDs []string) (stmts []sqlite.Statement) {
	for _, id := range runIDs {
		stmts = append(stmts, sqlite.Statement{SQL: `DELETE FROM crew_inbox WHERE id = 'end:' || ?`, Args: []any{id}})
	}
	return stmts
}

func (s *Store) crewReports(ctx context.Context, sql string, args ...any) ([]CrewReport, error) {
	rows, err := s.readQuery(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]CrewReport, 0, len(rows.Values))
	for _, r := range rows.Values {
		rep := CrewReport{ID: asString(r[0]), ThreadID: asString(r[1]), TargetID: asString(r[2]), Payload: json.RawMessage(asString(r[3]))}
		if at := asTimePtr(r[4]); at != nil {
			rep.CreatedAt = *at
		}
		out = append(out, rep)
	}
	return out, nil
}

// RemoteCaptain is what the hub knows of a Captain on one of its sandboxes. A
// crew thread can be started and steered with it while that sandbox sleeps.
type RemoteCaptain struct {
	HostID string
	// PermissionMode is what the user last chose through the hub, and empty before
	// that. The Captain's machine can't change it.
	PermissionMode protocol.PermissionMode
	// AskedAt is when its machine was asked to make it, and zero once it has.
	AskedAt time.Time
	CaptainCard
}

// CaptainCard is what a Captain's own machine says about it.
type CaptainCard struct {
	Thread protocol.Thread `json:"thread"`
	Rules  string          `json:"rules,omitempty"` // CREW.md of its Drive
}

func cardJSON(c CaptainCard) ([]byte, error) {
	c.Thread.Title = ThreadTitle(c.Thread.Title)
	return json.Marshal(c)
}

// SaveRemoteCaptain puts a Captain on record. One that is there stays as it is.
func (s *Store) SaveRemoteCaptain(ctx context.Context, c RemoteCaptain) error {
	if c.Thread.ID == "" || c.HostID == "" {
		return ErrInvalidInput
	}
	card, err := cardJSON(c.CaptainCard)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `INSERT INTO remote_captains (captain_id, host_id, permission_mode, card_json, asked_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(captain_id) DO NOTHING`,
		Args: []any{c.Thread.ID, c.HostID, string(c.PermissionMode), string(card), timeToInt64(c.AskedAt)},
	}})
	return err
}

// UpdateRemoteCaptain stores what a Captain's machine says about it. It returns
// ErrNotFound for one that isn't on record there, or not any more.
func (s *Store) UpdateRemoteCaptain(ctx context.Context, hostID string, c CaptainCard) error {
	card, err := cardJSON(c)
	if err != nil {
		return err
	}
	res, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE remote_captains SET card_json = ?, asked_at = 0 WHERE captain_id = ? AND host_id = ?`,
		Args: []any{string(card), c.Thread.ID, hostID},
	}})
	if err == nil && res[0].Changes == 0 {
		return ErrNotFound
	}
	return err
}

// SetRemoteCaptainMode stores the user's choice for a Captain that is known.
func (s *Store) SetRemoteCaptainMode(ctx context.Context, captainID string, mode protocol.PermissionMode) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE remote_captains SET permission_mode = ? WHERE captain_id = ?`, Args: []any{string(mode), captainID}}})
	return err
}

// ReplaceRemoteCaptainMode is SetRemoteCaptainMode if the Captain still has was.
func (s *Store) ReplaceRemoteCaptainMode(ctx context.Context, captainID string, was, mode protocol.PermissionMode) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE remote_captains SET permission_mode = ? WHERE captain_id = ? AND permission_mode = ?`, Args: []any{string(mode), captainID, string(was)}}})
	return err
}

// LowerRemoteCaptainMode lowers what a Captain that is known may do to mode. If
// it may do less already, that stays.
func (s *Store) LowerRemoteCaptainMode(ctx context.Context, captainID string, mode protocol.PermissionMode) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT permission_mode FROM remote_captains WHERE captain_id = ?`, captainID)
		if err != nil || len(rows.Values) == 0 {
			return err
		}
		now := cmp.Or(protocol.PermissionMode(asString(rows.Values[0][0])), protocol.PermissionFullAccess) // As before a choice.
		if !mode.AllowsLess(now) {
			return nil
		}
		_, err = writer.Transaction(ctx, []sqlite.Statement{{SQL: `UPDATE remote_captains SET permission_mode = ? WHERE captain_id = ?`, Args: []any{string(mode), captainID}}})
		return err
	})
}

// RemoteCaptainMade notes that a Captain's machine has made it.
func (s *Store) RemoteCaptainMade(ctx context.Context, captainID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE remote_captains SET asked_at = 0 WHERE captain_id = ?`, Args: []any{captainID}}})
	return err
}

func (s *Store) RemoteCaptain(ctx context.Context, captainID string) (RemoteCaptain, error) {
	var c RemoteCaptain
	rows, err := s.readQuery(ctx, `SELECT host_id, permission_mode, card_json, asked_at FROM remote_captains WHERE captain_id = ?`, captainID)
	if err != nil {
		return c, err
	}
	if len(rows.Values) == 0 {
		return c, ErrNotFound
	}
	r := rows.Values[0]
	if err := json.Unmarshal([]byte(asString(r[2])), &c.CaptainCard); err != nil {
		return c, err
	}
	c.HostID, c.PermissionMode, c.AskedAt = asString(r[0]), protocol.PermissionMode(asString(r[1])), int64ToTime(asInt64(r[3]))
	return c, nil
}

// RemoteCaptainsOn returns the IDs of the Captains that the hub knows on a machine.
func (s *Store) RemoteCaptainsOn(ctx context.Context, hostID string) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT captain_id FROM remote_captains WHERE host_id = ?`, hostID)
	var out []string
	for _, r := range rows.Values {
		out = append(out, asString(r[0]))
	}
	return out, err
}

func (s *Store) DeleteRemoteCaptain(ctx context.Context, captainID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM remote_captains WHERE captain_id = ?`, Args: []any{captainID}}})
	return err
}

// --- On the crew's machine ---

// CreateCrewThread creates the thread id for a Captain on another machine. A parent
// in p is on this one.
func (s *Store) CreateCrewThread(ctx context.Context, id string, p protocol.ThreadCreateParams, captain CrewCaptain) (protocol.Thread, error) {
	if id == "" || captain.CaptainID == "" {
		return protocol.Thread{}, ErrInvalidInput
	}
	p.ID, p.CaptainID = id, ""
	return s.createThread(ctx, p, nil, &newCrew{captain: captain})
}

type newCrew struct {
	captain CrewCaptain
}

// CrewCaptain returns the Captain of a crew thread if that is on another
// machine, and ErrNotFound otherwise.
func (s *Store) CrewCaptain(ctx context.Context, threadID string) (CrewCaptain, error) {
	var c CrewCaptain
	err := s.withReader(ctx, func(db *sqlite.DB) (err error) {
		c, err = findCrewCaptain(ctx, db, `thread_id = ?`, threadID)
		return err
	})
	return c, err
}

func findCrewCaptain(ctx context.Context, db *sqlite.DB, where string, arg any) (CrewCaptain, error) {
	rows, err := db.Query(ctx, `SELECT captain_id, parent_thread_id, title, alias, rules FROM crew_captains WHERE `+where+` LIMIT 1`, arg)
	if err != nil {
		return CrewCaptain{}, err
	}
	if len(rows.Values) == 0 {
		return CrewCaptain{}, ErrNotFound
	}
	r := rows.Values[0]
	return CrewCaptain{CaptainID: asString(r[0]), ParentThreadID: asString(r[1]), Title: asString(r[2]), Alias: asString(r[3]), Rules: asString(r[4])}, nil
}

// captainElsewhere returns the record of captainID if it is a Captain on
// another machine that has crew here, or nil. A thread that joins that crew has
// a parent on this machine.
func captainElsewhere(ctx context.Context, db *sqlite.DB, captainID string) (*CrewCaptain, error) {
	if captainID == "" {
		return nil, nil
	}
	rows, err := db.Query(ctx, `SELECT 1 FROM threads WHERE id = ?`, captainID)
	if err != nil || len(rows.Values) > 0 {
		return nil, err
	}
	c, err := findCrewCaptain(ctx, db, `captain_id = ?`, captainID)
	if err == ErrNotFound {
		return nil, nil
	}
	c.ParentThreadID = ""
	return &c, err
}

func setCrewCaptain(threadID string, c CrewCaptain) sqlite.Statement {
	return sqlite.Statement{
		SQL: `INSERT INTO crew_captains (thread_id, captain_id, parent_thread_id, title, alias, rules) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(thread_id) DO UPDATE SET captain_id = excluded.captain_id, parent_thread_id = excluded.parent_thread_id,
			title = excluded.title, alias = excluded.alias, rules = excluded.rules`,
		Args: []any{threadID, c.CaptainID, c.ParentThreadID, ThreadTitle(c.Title), c.Alias, c.Rules},
	}
}

func dropCrewCaptain(threadID string) sqlite.Statement {
	return sqlite.Statement{SQL: `DELETE FROM crew_captains WHERE thread_id = ?`, Args: []any{threadID}}
}

// JoinCrew gives a thread a Captain that can be on another machine, under the
// condition of setCaptain. Its reports that the hub doesn't have yet go to that one.
func (s *Store) JoinCrew(ctx context.Context, threadID string, c CrewCaptain, from ...string) error {
	if c.CaptainID == "" {
		return ErrInvalidInput
	}
	return s.setCaptain(ctx, threadID, c.CaptainID, &c, from)
}

// setCaptain is the only write that changes whose crew a thread is in: that of
// captainID, or nobody's if that is empty. With from, it returns ErrConflict
// unless the thread's Captain is one of these now. There "" stands for none, and
// a Captain is its own. elsewhere describes a Captain without a row here.
func (s *Store) setCaptain(ctx context.Context, threadID, captainID string, elsewhere *CrewCaptain, from []string) error {
	if threadID == "" || threadID == captainID {
		return fmt.Errorf("%w: a thread and another one as its Captain are required", ErrInvalidInput)
	}
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT CASE WHEN kind = 'captain' THEN id ELSE COALESCE(captain_id, (SELECT c.captain_id FROM crew_captains c WHERE c.thread_id = t.id), '') END,
			(SELECT COUNT(*) FROM threads WHERE id = ?) FROM threads t WHERE id = ?`, captainID, threadID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		if len(from) > 0 && !slices.Contains(from, asString(rows.Values[0][0])) {
			return fmt.Errorf("%w: the thread is a Captain or in another crew", ErrConflict)
		}
		if asBool(rows.Values[0][1]) {
			elsewhere = nil
		} else if elsewhere == nil {
			if elsewhere, err = captainElsewhere(ctx, writer, captainID); err != nil {
				return err
			}
		}
		here := captainID
		var stmts []sqlite.Statement
		if captainID == "" {
			stmts = append(stmts, freeCrew(`id = ?`, threadID))
		}
		if elsewhere != nil {
			here = ""
			stmts = append(stmts, sqlite.Statement{SQL: `UPDATE crew_outbox SET target_id = ? WHERE thread_id = ?`, Args: []any{captainID, threadID}}, setCrewCaptain(threadID, *elsewhere))
		} else {
			stmts = append(stmts, dropCrewCaptain(threadID))
		}
		_, err = writer.Transaction(ctx, append(stmts, sqlite.Statement{
			SQL: `UPDATE threads SET captain_id = ?, updated_at = ? WHERE id = ?`, Args: []any{nullString(here), nowUTC().UnixNano(), threadID},
		}))
		return err
	})
}

// UpdateCrewCaptain stores what the hub says now about a Captain with crew here.
func (s *Store) UpdateCrewCaptain(ctx context.Context, c CrewCaptain) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL:  `UPDATE crew_captains SET title = ?, alias = ?, rules = ? WHERE captain_id = ?`,
		Args: []any{ThreadTitle(c.Title), c.Alias, c.Rules, c.CaptainID},
	}})
	return err
}

// crewNewsSize is about how many bytes of reports a machine hands over at once.
// The hub has five seconds for each answer.
const crewNewsSize = 4 << 20

// CrewNews returns the threads here whose Captain is on another machine, and the
// reports that the hub doesn't have yet. If those are too many, waiting names the
// threads that have more. The first report of each thread to each recipient comes
// before any second one, so that those nobody takes don't hold up the others. It
// is one statement, so a thread that joins, moves or leaves meanwhile can't have
// its report in one and not fit the other.
func (s *Store) CrewNews(ctx context.Context) (threads []CrewLink, reports []CrewReport, waiting []string, err error) {
	rows, err := s.readQuery(ctx, `
		SELECT 0, t.id, c.captain_id, COALESCE(NULLIF(c.parent_thread_id, ''), t.parent_thread_id, ''), t.title, t.archived, t.created_at AS at
			FROM crew_captains c JOIN threads t ON t.id = c.thread_id
		UNION ALL
		SELECT 1, id, o.thread_id, o.target_id, CASE WHEN sum - size < ? THEN payload_json END, 0, o.created_at
			FROM (SELECT id, size, SUM(size) OVER (ORDER BY n, created_at, id) AS sum
				FROM (SELECT id, created_at, octet_length(payload_json) AS size, ROW_NUMBER() OVER (PARTITION BY thread_id, target_id ORDER BY created_at, id) AS n FROM crew_outbox)
				WHERE n <= 20) JOIN crew_outbox o USING (id)
		ORDER BY 1, at, 2`, crewNewsSize)
	if err != nil {
		return nil, nil, nil, err
	}
	threads, reports, waiting = []CrewLink{}, []CrewReport{}, []string{}
	for _, r := range rows.Values {
		if !asBool(r[0]) {
			threads = append(threads, CrewLink{ThreadID: asString(r[1]), CaptainID: asString(r[2]), ParentThreadID: asString(r[3]), Title: asString(r[4]), Archived: asBool(r[5])})
			continue
		}
		if r[4] == nil {
			waiting = append(waiting, asString(r[2]))
			continue
		}
		rep := CrewReport{ID: asString(r[1]), ThreadID: asString(r[2]), TargetID: asString(r[3]), Payload: json.RawMessage(asString(r[4]))}
		if at := asTimePtr(r[6]); at != nil {
			rep.CreatedAt = *at
		}
		reports = append(reports, rep)
	}
	return threads, reports, waiting, nil
}

// SendCrewReport keeps a report until the hub has stored it. If the thread got
// another Captain in the meantime, the report is for that one.
func (s *Store) SendCrewReport(ctx context.Context, r CrewReport, runs ...string) error {
	_, err := s.WriteTx(ctx, append(runEndsTold(runs), sqlite.Statement{
		SQL: `INSERT OR IGNORE INTO crew_outbox (id, thread_id, target_id, payload_json, created_at)
			VALUES (?1, ?2, COALESCE((SELECT captain_id FROM crew_captains WHERE thread_id = ?2 AND ?3 NOT IN (captain_id, parent_thread_id)), ?3), ?4, ?5)`,
		Args: []any{r.ID, r.ThreadID, r.TargetID, string(r.Payload), nowUTC().UnixNano()},
	}))
	return err
}

func (s *Store) UnsentCrewReports(ctx context.Context) ([]CrewReport, error) {
	return s.crewReports(ctx, `SELECT id, thread_id, target_id, payload_json, created_at FROM crew_outbox ORDER BY created_at, id LIMIT 100`)
}

// ConfirmCrewReports removes reports that the hub has stored.
func (s *Store) ConfirmCrewReports(ctx context.Context, ids []string) error {
	stmts := make([]sqlite.Statement, 0, len(ids))
	for _, id := range ids {
		stmts = append(stmts, sqlite.Statement{SQL: `DELETE FROM crew_outbox WHERE id = ?`, Args: []any{id}})
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err := s.WriteTx(ctx, stmts)
	return err
}
