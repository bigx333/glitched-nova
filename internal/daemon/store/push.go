package store

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// PushPhone is a phone that this hub sends notifications to.
type PushPhone struct {
	protocol.PushPhone
	Token  string
	HubRef string
}

// PushEvent is something that the user is notified of: a request, or the end of
// a run.
type PushEvent struct {
	Key       string
	ThreadID  string
	RequestID string
	RunStatus protocol.RunStatus
	At        time.Time
}

// Push is an event on its way to one phone.
type Push struct {
	PushEvent
	ID       int64
	Attempts int
	Phone    PushPhone
}

// RegisterPushPhone saves where a phone gets its notifications. auth is what it
// connected with: revoking that removes the phone too.
func (s *Store) RegisterPushPhone(ctx context.Context, p PushPhone, auth string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, revoked_at FROM remote_tokens WHERE token_hash = ?`, hashRemoteToken(auth))
		if err != nil {
			return err
		}
		var tokenID any // The daemon's own tokens have no row.
		if len(rows.Values) > 0 {
			if asTimePtr(rows.Values[0][1]) != nil {
				return fmt.Errorf("%w: this phone is no longer paired", ErrInvalidInput)
			}
			tokenID = asString(rows.Values[0][0])
		}
		now := timeToInt64(nowUTC())
		_, err = writer.Transaction(ctx, []sqlite.Statement{
			// The app was installed again, or its data deleted.
			{SQL: `DELETE FROM push_devices WHERE token = ? AND id != ?`, Args: []any{p.Token, p.ID}},
			{
				SQL: `INSERT INTO push_devices (id, name, system, token, hub_ref, remote_token_id, created_at, seen_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(id) DO UPDATE SET name = excluded.name, system = excluded.system, hub_ref = excluded.hub_ref,
						problem = CASE WHEN token = excluded.token THEN problem ELSE '' END, token = excluded.token,
						remote_token_id = excluded.remote_token_id, seen_at = excluded.seen_at`,
				Args: []any{p.ID, p.Name, p.System, p.Token, p.HubRef, tokenID, now, now},
			},
		})
		return err
	})
}

// RemovePushPhone forgets a phone, and what was on its way to it. With a token,
// it does so only if the phone still has that one.
func (s *Store) RemovePushPhone(ctx context.Context, id, token string) error {
	return s.pushWrite(ctx, `DELETE FROM push_devices WHERE id = ? AND ? IN ('', token)`, id, token)
}

// SeePushPhone notes that a phone was here now.
func (s *Store) SeePushPhone(ctx context.Context, id string) error {
	return s.pushWrite(ctx, `UPDATE push_devices SET seen_at = ? WHERE id = ?`, timeToInt64(nowUTC()), id)
}

// SetPushProblem says why the last notification didn't get to a phone, or "".
func (s *Store) SetPushProblem(ctx context.Context, id, problem string) error {
	return s.pushWrite(ctx, `UPDATE push_devices SET problem = ? WHERE id = ? AND problem != ?`, problem, id, problem)
}

const pushPhoneColumns = `d.id, d.name, d.system, d.seen_at, d.problem, d.token, d.hub_ref`

func scanPushPhone(r []any) PushPhone {
	return PushPhone{
		PushPhone: protocol.PushPhone{ID: asString(r[0]), Name: asString(r[1]), System: asString(r[2]), SeenAt: asTime(r[3]), Problem: asString(r[4])},
		Token:     asString(r[5]), HubRef: asString(r[6]),
	}
}

func (s *Store) PushPhones(ctx context.Context) ([]PushPhone, error) {
	rows, err := s.readQuery(ctx, `SELECT `+pushPhoneColumns+` FROM push_devices d ORDER BY d.created_at, d.id`)
	var out []PushPhone
	for _, r := range rows.Values {
		out = append(out, scanPushPhone(r))
	}
	return out, err
}

// AddPush puts an event on its way to each phone that was registered by then,
// once.
func (s *Store) AddPush(ctx context.Context, ev PushEvent) error {
	at := timeToInt64(ev.At)
	return s.pushWrite(ctx, `INSERT INTO push_outbox (phone_id, event_key, thread_id, request_id, run_status, happened_at, next_at)
		SELECT id, ?, ?, ?, ?, ?, ? FROM push_devices WHERE created_at <= ? ON CONFLICT DO NOTHING`,
		ev.Key, ev.ThreadID, ev.RequestID, string(ev.RunStatus), at, at, at)
}

// DropPush ends what is on its way for an event, as it is settled.
func (s *Store) DropPush(ctx context.Context, eventKey string) error {
	return s.pushWrite(ctx, `UPDATE push_outbox SET done_at = ? WHERE event_key = ? AND done_at IS NULL`, timeToInt64(nowUTC()), eventKey)
}

// NextPush returns the oldest notification that is due by now, or
// ErrNotFound. Otherwise, wait is when the next one is, if there is any.
func (s *Store) NextPush(ctx context.Context, now time.Time) (p Push, wait time.Time, err error) {
	rows, err := s.readQuery(ctx, `SELECT o.id, o.event_key, o.thread_id, o.request_id, o.run_status, o.happened_at, o.attempts, o.next_at, `+pushPhoneColumns+`
		FROM push_outbox o JOIN push_devices d ON d.id = o.phone_id WHERE o.done_at IS NULL ORDER BY o.next_at > ?, CASE WHEN o.next_at > ? THEN o.next_at ELSE o.id END LIMIT 1`,
		timeToInt64(now), timeToInt64(now))
	if err != nil {
		return p, wait, err
	}
	if len(rows.Values) == 0 {
		return p, wait, ErrNotFound
	}
	r := rows.Values[0]
	if next := asTime(r[7]); next.After(now) {
		return p, next, ErrNotFound
	}
	return Push{
		ID: asInt64(r[0]), Attempts: asInt(r[6]), Phone: scanPushPhone(r[8:]),
		PushEvent: PushEvent{Key: asString(r[1]), ThreadID: asString(r[2]), RequestID: asString(r[3]), RunStatus: protocol.RunStatus(asString(r[4])), At: asTime(r[5])},
	}, wait, nil
}

// RetryPush has a notification wait until next.
func (s *Store) RetryPush(ctx context.Context, id int64, next time.Time) error {
	return s.pushWrite(ctx, `UPDATE push_outbox SET attempts = attempts + 1, next_at = ? WHERE id = ?`, timeToInt64(next), id)
}

// EndPush is done with a notification. If it was sent, so are the older ones of
// that thread: the phone shows only the newest.
func (s *Store) EndPush(ctx context.Context, p Push, sent bool) error {
	return s.pushWrite(ctx, `UPDATE push_outbox SET done_at = ? WHERE done_at IS NULL AND
		(id = ? OR ? AND phone_id = ? AND thread_id = ? AND id < ?)`, timeToInt64(nowUTC()), p.ID, sent, p.Phone.ID, p.ThreadID, p.ID)
}

// SweepPushes forgets phones that weren't here since seen, and events before
// done. Those that are done stay until then, so that none is sent twice.
func (s *Store) SweepPushes(ctx context.Context, seen, done time.Time) error {
	if err := s.pushWrite(ctx, `DELETE FROM push_devices WHERE seen_at < ?`, timeToInt64(seen)); err != nil {
		return err
	}
	return s.pushWrite(ctx, `DELETE FROM push_outbox WHERE happened_at < ?`, timeToInt64(done))
}

func (s *Store) pushWrite(ctx context.Context, query string, args ...any) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: query, Args: args}})
	return err
}
