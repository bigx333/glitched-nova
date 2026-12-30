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
	HostID    string // the machine that it happened on, or "" for this one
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

// RegisterPushPhone saves where a phone gets its notifications. tokenID is the
// remote token that it signed in with, if any: revoking that removes the phone.
func (s *Store) RegisterPushPhone(ctx context.Context, p PushPhone, tokenID string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		var signedIn any
		if tokenID != "" {
			rows, err := writer.Query(ctx, `SELECT 1 FROM remote_tokens WHERE id = ? AND revoked_at IS NULL`, tokenID)
			if err != nil {
				return err
			}
			if len(rows.Values) == 0 {
				return fmt.Errorf("%w: this phone is no longer paired", ErrInvalidInput)
			}
			signedIn = tokenID
		}
		now := timeToInt64(nowUTC())
		_, err := writer.Transaction(ctx, []sqlite.Statement{
			// The app was installed again, or its data deleted.
			{SQL: `DELETE FROM push_devices WHERE token = ? AND id != ?`, Args: []any{p.Token, p.ID}},
			{
				SQL: `INSERT INTO push_devices (id, name, system, token, hub_ref, remote_token_id, created_at, seen_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(id) DO UPDATE SET name = excluded.name, system = excluded.system, hub_ref = excluded.hub_ref,
						problem = CASE WHEN token = excluded.token THEN problem ELSE '' END, token = excluded.token,
						remote_token_id = excluded.remote_token_id, seen_at = excluded.seen_at`,
				Args: []any{p.ID, p.Name, p.System, p.Token, p.HubRef, signedIn, now, now},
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

// SignOutPushPhone forgets a phone and revokes the remote token that it signed
// in with, or "" for none. It returns ErrNotFound, and does nothing, if the phone
// isn't there or signed in another way since.
func (s *Store) SignOutPushPhone(ctx context.Context, id, tokenID string) error {
	return s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT 1 FROM push_devices WHERE id = ? AND COALESCE(remote_token_id, '') = ?`, id, tokenID)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		_, err = writer.Transaction(ctx, append(revokeRemoteToken(tokenID), sqlite.Statement{SQL: `DELETE FROM push_devices WHERE id = ?`, Args: []any{id}}))
		return err
	})
}

// SeePushPhone notes that a phone is here now. It returns the last notification
// that the phone got of each thread, after a time, and the time of the latest.
func (s *Store) SeePushPhone(ctx context.Context, id string, after int64) (told []protocol.PushTold, to int64, err error) {
	if err := s.pushWrite(ctx, `UPDATE push_devices SET seen_at = ? WHERE id = ?`, timeToInt64(nowUTC()), id); err != nil {
		return nil, after, err
	}
	rows, err := s.readQuery(ctx, `SELECT o.thread_id, o.request_id, o.done_at FROM push_outbox o WHERE o.phone_id = ? AND o.done_at > ?
		AND NOT EXISTS (SELECT 1 FROM push_outbox n WHERE n.phone_id = o.phone_id AND n.thread_id = o.thread_id AND n.done_at > o.done_at)
		ORDER BY o.done_at`, id, max(after, 0))
	to = after
	for _, r := range rows.Values {
		told, to = append(told, protocol.PushTold{ThreadID: asString(r[0]), RequestID: asString(r[1])}), asInt64(r[2])
	}
	return told, to, err
}

// SetPushProblem says why the last notification didn't get to a phone, or "".
func (s *Store) SetPushProblem(ctx context.Context, p PushPhone, problem string) error {
	return s.pushWrite(ctx, `UPDATE push_devices SET problem = ? WHERE id = ? AND token = ? AND problem != ?`, problem, p.ID, p.Token, problem)
}

const pushPhoneColumns = `d.id, d.name, d.system, d.seen_at, d.problem, d.token, d.hub_ref, COALESCE(d.remote_token_id, '')`

func scanPushPhone(r []any) PushPhone {
	return PushPhone{
		PushPhone: protocol.PushPhone{ID: asString(r[0]), Name: asString(r[1]), System: asString(r[2]), SeenAt: asTime(r[3]), Problem: asString(r[4]), SignInID: asString(r[7])},
		Token:     asString(r[5]), HubRef: asString(r[6]),
	}
}

// PushPhone returns one phone, or ErrNotFound.
func (s *Store) PushPhone(ctx context.Context, id string) (PushPhone, error) {
	rows, err := s.readQuery(ctx, `SELECT `+pushPhoneColumns+` FROM push_devices d WHERE d.id = ?`, id)
	if err != nil {
		return PushPhone{}, err
	}
	if len(rows.Values) == 0 {
		return PushPhone{}, ErrNotFound
	}
	return scanPushPhone(rows.Values[0]), nil
}

func (s *Store) PushPhones(ctx context.Context) ([]PushPhone, error) {
	rows, err := s.readQuery(ctx, `SELECT `+pushPhoneColumns+` FROM push_devices d ORDER BY d.created_at, d.id`)
	var out []PushPhone
	for _, r := range rows.Values {
		out = append(out, scanPushPhone(r))
	}
	return out, err
}

// AddPush puts an event on its way to each phone that was registered by since,
// once.
func (s *Store) AddPush(ctx context.Context, ev PushEvent, since time.Time) error {
	at := timeToInt64(ev.At)
	return s.pushWrite(ctx, `INSERT INTO push_outbox (phone_id, event_key, host_id, thread_id, request_id, run_status, happened_at, next_at)
		SELECT id, ?, ?, ?, ?, ?, ?, ? FROM push_devices WHERE created_at <= ? ON CONFLICT DO NOTHING`,
		ev.Key, ev.HostID, ev.ThreadID, ev.RequestID, string(ev.RunStatus), at, at, timeToInt64(since))
}

// DropPush ends what is on its way for a request, as it is settled.
func (s *Store) DropPush(ctx context.Context, threadID, requestID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{dropPush(threadID, requestID)})
	return err
}

func dropPush(threadID, requestID string) sqlite.Statement {
	return sqlite.Statement{
		SQL:  `UPDATE push_outbox SET done_at = 0 WHERE thread_id = ? AND request_id = ? AND request_id != '' AND done_at IS NULL`, // '' is the end of a run
		Args: []any{threadID, requestID},
	}
}

// NextPush returns the oldest notification that is due by now, or
// ErrNotFound. Otherwise, wait is when the next one is, if there is any.
func (s *Store) NextPush(ctx context.Context, now time.Time) (p Push, wait time.Time, err error) {
	rows, err := s.readQuery(ctx, `SELECT o.id, o.event_key, o.thread_id, o.request_id, o.run_status, o.happened_at, o.attempts, o.next_at, o.host_id, `+pushPhoneColumns+`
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
		ID: asInt64(r[0]), Attempts: asInt(r[6]), Phone: scanPushPhone(r[9:]),
		PushEvent: PushEvent{Key: asString(r[1]), HostID: asString(r[8]), ThreadID: asString(r[2]), RequestID: asString(r[3]), RunStatus: protocol.RunStatus(asString(r[4])), At: asTime(r[5])},
	}, wait, nil
}

// PushStands reports whether a notification is still to go out, to the same
// address. The hub asks right before it sends.
func (s *Store) PushStands(ctx context.Context, p Push) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM push_outbox o JOIN push_devices d ON d.id = o.phone_id WHERE o.id = ? AND o.done_at IS NULL AND d.token = ?`, p.ID, p.Phone.Token)
	return len(rows.Values) > 0, err
}

// sameAddress is for changes to push_outbox after a try. If the phone has given
// up the address that it went to, the try doesn't count, and it goes again.
const sameAddress = ` AND EXISTS (SELECT 1 FROM push_devices WHERE id = ? AND token = ?)`

// RetryPush has a notification wait until next.
func (s *Store) RetryPush(ctx context.Context, p Push, next time.Time) error {
	return s.pushWrite(ctx, `UPDATE push_outbox SET attempts = attempts + 1, next_at = ? WHERE id = ?`+sameAddress,
		timeToInt64(next), p.ID, p.Phone.ID, p.Phone.Token)
}

// EndPush is done with a notification: done_at is when it was sent, or 0 if it
// wasn't. One that was sent counts so also if DropPush ended it meanwhile: the
// phone has it. The older ones of that thread end too: the phone shows only the
// newest, and an older one would replace it.
func (s *Store) EndPush(ctx context.Context, p Push, sent bool) error {
	at := int64(0)
	if sent {
		at = timeToInt64(nowUTC())
	}
	return s.pushWrite(ctx, `UPDATE push_outbox SET done_at = CASE WHEN id = ? THEN ? ELSE 0 END WHERE
		(id = ? AND (? OR done_at IS NULL) OR ? AND done_at IS NULL AND phone_id = ? AND thread_id = ? AND id < ?)`+sameAddress,
		p.ID, at, p.ID, sent, sent, p.Phone.ID, p.ThreadID, p.ID, p.Phone.ID, p.Phone.Token)
}

// SweepPushes forgets the phones that weren't here since then, and older
// events. Those that are done stay so long, so that none is sent twice.
func (s *Store) SweepPushes(ctx context.Context, since time.Time) error {
	at := timeToInt64(since)
	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM push_devices WHERE seen_at < ?`, Args: []any{at}},
		{SQL: `DELETE FROM push_outbox WHERE happened_at < ?`, Args: []any{at}},
	})
	return err
}

func (s *Store) pushWrite(ctx context.Context, query string, args ...any) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{SQL: query, Args: args}})
	return err
}
