package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

const (
	// ClientCacheFileName is the filename for the client-side SQLite cache
	// stored under the client data directory (mobile and remote desktop hubs).
	// It caches per-hub workspace snapshots and normalized thread histories
	// locally for instant Frame-1 startup, incremental sync, and offline reading.
	ClientCacheFileName = "client-cache.sqlite"

	clientWorkspaceCacheVersion = 1
	maxClientCachedMessages     = 2000
)

// ShouldUseClientCache reports whether hubKey should use the client-side SQLite
// cache. Mobile hubs and remote VPS hubs return true; the local Mac hub ("local"
// or empty) returns false because local novad already reads directly from local
// nova.sqlite on 127.0.0.1.
func ShouldUseClientCache(hubKey string) bool {
	k := strings.TrimSpace(hubKey)
	return k != "" && !strings.EqualFold(k, LocalHubID)
}

// IsTransportOrUnavailableError reports whether err is a transport, timeout, or
// peer-unavailability error eligible for serving cached/replicated history.
// Canceled requests, malformed JSON decode errors, and semantic RPC errors
// (not_found, forbidden, unsupported, etc.) return false so they propagate.
func IsTransportOrUnavailableError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == protocol.ErrCodeUnavailable || rpcErr.Code == protocol.ErrCodeTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrNotConnected) ||
		errors.Is(err, ErrClientClosed) ||
		errors.Is(err, ErrConnectionLost) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// ClientWorkspaceCache holds the lightweight per-hub workspace snapshot cached
// on the client device (mobile or desktop connected to a remote hub) so Frame 1
// renders projects, threads, hosts, and sandboxes immediately before network
// hydration completes.
type ClientWorkspaceCache struct {
	Version          int                            `json:"version"`
	UpdatedAt        time.Time                      `json:"updatedAt"`
	Projects         []protocol.Project             `json:"projects,omitempty"`
	Worktrees        []protocol.Worktree            `json:"worktrees,omitempty"`
	Threads          []protocol.Thread              `json:"threads,omitempty"`
	Subagents        []protocol.Thread              `json:"subagents,omitempty"`
	Folders          []protocol.Folder              `json:"folders,omitempty"`
	Tags             []protocol.Tag                 `json:"tags,omitempty"`
	Captains         []protocol.Thread              `json:"captains,omitempty"`
	Hosts            []protocol.Host                `json:"hosts,omitempty"`
	DeletedMachines  []protocol.DeletedMachine      `json:"deletedMachines,omitempty"`
	Sandboxes        []protocol.SandboxInstance     `json:"sandboxes,omitempty"`
	SandboxProviders []protocol.SandboxProviderInfo `json:"sandboxProviders,omitempty"`
}

// ClientCache is a lightweight, concurrency-safe normalized SQLite cache local
// to a desktop or mobile client device (macOS, iOS, Android, Linux, Windows).
type ClientCache struct {
	path string

	mu     sync.Mutex
	db     *sqlite.DB
	closed bool
}

// OpenClientCache opens (or creates) the client-side SQLite cache database at path.
func OpenClientCache(ctx context.Context, path string) (*ClientCache, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("client: cache path is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("client: create cache dir: %w", err)
	}
	db, err := sqlite.Open(ctx, path, sqlite.OpenOptions{BusyTimeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("client: open sqlite cache %s: %w", path, err)
	}
	for _, stmt := range []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
		`PRAGMA temp_store = MEMORY`,
		// Drop any legacy blob table from earlier dev builds.
		`DROP TABLE IF EXISTS client_thread_history_cache`,
		`CREATE TABLE IF NOT EXISTS client_workspace_cache (
			hub_key TEXT PRIMARY KEY,
			workspace_json TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS client_thread_meta (
			hub_key TEXT NOT NULL,
			thread_id TEXT NOT NULL,
			remote_has_more INTEGER NOT NULL DEFAULT 0,
			high_seq INTEGER NOT NULL DEFAULT 0,
			requests_json TEXT NOT NULL DEFAULT '[]',
			queue_json TEXT NOT NULL DEFAULT '[]',
			reply_actions_json TEXT NOT NULL DEFAULT '[]',
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (hub_key, thread_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_client_thread_meta_hub ON client_thread_meta(hub_key, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS client_messages (
			hub_key TEXT NOT NULL,
			thread_id TEXT NOT NULL,
			id TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (hub_key, thread_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_client_messages_order ON client_messages(hub_key, thread_id, created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS client_turn_items (
			hub_key TEXT NOT NULL,
			thread_id TEXT NOT NULL,
			id TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (hub_key, thread_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_client_turn_items_order ON client_turn_items(hub_key, thread_id, created_at ASC, id ASC)`,
	} {
		if _, err := db.Execute(ctx, stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("client: init sqlite cache schema: %w", err)
		}
	}
	_ = os.Chmod(path, 0o600)
	return &ClientCache{path: path, db: db}, nil
}

// Path returns the filesystem path of the client SQLite cache database.
func (c *ClientCache) Path() string {
	if c == nil {
		return ""
	}
	return c.path
}

// Close closes the underlying SQLite connection.
func (c *ClientCache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.db == nil {
		c.closed = true
		return nil
	}
	c.closed = true
	err := c.db.Close()
	c.db = nil
	return err
}

func (c *ClientCache) getDB() *sqlite.DB {
	if c == nil || c.closed {
		return nil
	}
	return c.db
}

// LoadWorkspace reads the cached workspace snapshot for hubKey.
func (c *ClientCache) LoadWorkspace(ctx context.Context, hubKey string) (ClientWorkspaceCache, bool) {
	if c == nil || !ShouldUseClientCache(hubKey) {
		return ClientWorkspaceCache{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return ClientWorkspaceCache{}, false
	}

	key := normalizeProviderCacheHubKey(hubKey)
	rows, err := db.Query(ctx, `SELECT workspace_json FROM client_workspace_cache WHERE hub_key = ?`, key)
	if err != nil || len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return ClientWorkspaceCache{}, false
	}
	raw := clientCacheString(rows.Values[0][0])
	if strings.TrimSpace(raw) == "" {
		return ClientWorkspaceCache{}, false
	}
	var snap ClientWorkspaceCache
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return ClientWorkspaceCache{}, false
	}
	if snap.Version != clientWorkspaceCacheVersion {
		return ClientWorkspaceCache{}, false
	}
	return snap, true
}

// SaveWorkspace upserts the cached workspace snapshot for hubKey.
func (c *ClientCache) SaveWorkspace(ctx context.Context, hubKey string, snap ClientWorkspaceCache) error {
	return c.UpdateWorkspace(ctx, hubKey, func(cur *ClientWorkspaceCache) {
		*cur = snap
	})
}

// UpdateWorkspace atomically loads, mutates, and saves the cached workspace
// snapshot for hubKey under the cache mutex so concurrent Hydrate and CDC
// refreshes cannot clobber each other's domains.
func (c *ClientCache) UpdateWorkspace(ctx context.Context, hubKey string, mutate func(*ClientWorkspaceCache)) error {
	if c == nil || mutate == nil || !ShouldUseClientCache(hubKey) {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return nil
	}

	key := normalizeProviderCacheHubKey(hubKey)
	var snap ClientWorkspaceCache
	rows, err := db.Query(ctx, `SELECT workspace_json FROM client_workspace_cache WHERE hub_key = ?`, key)
	if err == nil && len(rows.Values) > 0 && len(rows.Values[0]) > 0 {
		raw := clientCacheString(rows.Values[0][0])
		var existing ClientWorkspaceCache
		if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &existing) == nil && existing.Version == clientWorkspaceCacheVersion {
			snap = existing
		}
	}

	mutate(&snap)

	now := time.Now().UTC()
	snap.Version = clientWorkspaceCacheVersion
	snap.UpdatedAt = now
	out, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("client: marshal workspace cache: %w", err)
	}
	_, err = db.Execute(ctx, `INSERT INTO client_workspace_cache (hub_key, workspace_json, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(hub_key) DO UPDATE SET
			workspace_json = excluded.workspace_json,
			updated_at = excluded.updated_at`,
		key, string(out), now.UnixMilli(),
	)
	return err
}

// ThreadHighSeq returns the last synced HighSeq stored for (hubKey, threadID),
// or 0 if no cached history exists.
func (c *ClientCache) ThreadHighSeq(ctx context.Context, hubKey, threadID string) int64 {
	if c == nil || !ShouldUseClientCache(hubKey) {
		return 0
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return 0
	}
	rows, err := db.Query(ctx, `SELECT high_seq FROM client_thread_meta WHERE hub_key = ? AND thread_id = ?`,
		normalizeProviderCacheHubKey(hubKey), threadID)
	if err != nil || len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return 0
	}
	return clientCacheInt64(rows.Values[0][0])
}

// LoadThreadHistory reads a cached thread's history for hubKey using indexed
// SQLite pagination (BeforeID / Limit). Returns (zero, false) on cache miss.
func (c *ClientCache) LoadThreadHistory(ctx context.Context, hubKey string, p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	if c == nil || !ShouldUseClientCache(hubKey) {
		return protocol.MessageListResult{}, false
	}
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return protocol.MessageListResult{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return protocol.MessageListResult{}, false
	}

	key := normalizeProviderCacheHubKey(hubKey)
	metaRows, err := db.Query(ctx, `SELECT high_seq, remote_has_more, requests_json, queue_json, reply_actions_json
		FROM client_thread_meta WHERE hub_key = ? AND thread_id = ?`, key, threadID)
	if err != nil || len(metaRows.Values) == 0 || len(metaRows.Values[0]) < 5 {
		return protocol.MessageListResult{}, false
	}
	mr := metaRows.Values[0]
	highSeq := clientCacheInt64(mr[0])
	remoteHasMore := clientCacheInt64(mr[1]) != 0

	var (
		beforeCreated int64
		hasBefore     bool
	)
	if p.BeforeID != "" {
		bRows, berr := db.Query(ctx, `SELECT created_at FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?`,
			key, threadID, p.BeforeID)
		if berr != nil {
			return protocol.MessageListResult{}, false
		}
		if len(bRows.Values) > 0 {
			beforeCreated = clientCacheInt64(bRows.Values[0][0])
			hasBefore = true
		} else {
			return protocol.MessageListResult{Messages: []protocol.Message{}, HighSeq: highSeq, Cached: true, OwnCopy: true}, true
		}
	}

	var msgRows sqlite.Rows
	if hasBefore {
		msgRows, err = db.Query(ctx, `SELECT payload_json FROM client_messages
			WHERE hub_key = ? AND thread_id = ? AND (created_at < ? OR (created_at = ? AND id < ?))
			ORDER BY created_at DESC, id DESC LIMIT ?`, key, threadID, beforeCreated, beforeCreated, p.BeforeID, limit+1)
	} else {
		msgRows, err = db.Query(ctx, `SELECT payload_json FROM client_messages
			WHERE hub_key = ? AND thread_id = ?
			ORDER BY created_at DESC, id DESC LIMIT ?`, key, threadID, limit+1)
	}
	if err != nil {
		return protocol.MessageListResult{}, false
	}

	hasMore := len(msgRows.Values) > limit || remoteHasMore
	rawMsgs := msgRows.Values
	if len(rawMsgs) > limit {
		rawMsgs = rawMsgs[:limit]
	}
	messages := make([]protocol.Message, 0, len(rawMsgs))
	for i := len(rawMsgs) - 1; i >= 0; i-- {
		var m protocol.Message
		if jerr := json.Unmarshal([]byte(clientCacheString(rawMsgs[i][0])), &m); jerr == nil {
			messages = append(messages, m)
		}
	}

	itemRows, err := db.Query(ctx, `SELECT payload_json FROM client_turn_items
		WHERE hub_key = ? AND thread_id = ? ORDER BY created_at ASC, id ASC`, key, threadID)
	if err != nil {
		return protocol.MessageListResult{}, false
	}
	turnItems := make([]protocol.TurnItem, 0, len(itemRows.Values))
	for _, ir := range itemRows.Values {
		var item protocol.TurnItem
		if jerr := json.Unmarshal([]byte(clientCacheString(ir[0])), &item); jerr == nil {
			turnItems = append(turnItems, item)
		}
	}

	var (
		requests     []protocol.RuntimeRequest
		queue        []protocol.QueuedMessage
		replyActions []protocol.ReplyAction
	)
	_ = json.Unmarshal([]byte(clientCacheString(mr[2])), &requests)
	_ = json.Unmarshal([]byte(clientCacheString(mr[3])), &queue)
	_ = json.Unmarshal([]byte(clientCacheString(mr[4])), &replyActions)

	return protocol.MessageListResult{
		Messages:     messages,
		TurnItems:    turnItems,
		Requests:     requests,
		Queue:        queue,
		ReplyActions: replyActions,
		HasMore:      hasMore,
		HighSeq:      highSeq,
		Cached:       true,
		OwnCopy:      true,
	}, true
}

// SaveThreadHistory upserts a thread's messages and turn items into the client's
// normalized SQLite tables in a single atomic transaction. When res.Unchanged is
// true, only high_seq and updated_at are touched. A result older than what is
// cached is left out.
func (c *ClientCache) SaveThreadHistory(ctx context.Context, hubKey string, p protocol.MessageListParams, res protocol.MessageListResult) error {
	if c == nil || !ShouldUseClientCache(hubKey) {
		return nil
	}
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return nil
	}

	key := normalizeProviderCacheHubKey(hubKey)
	now := time.Now().UTC().UnixMilli()

	if res.Unchanged {
		if p.SinceSeq <= 0 {
			return nil
		}
		_, err := db.Execute(ctx, `UPDATE client_thread_meta
			SET high_seq = CASE WHEN ? > high_seq THEN ? ELSE high_seq END,
			    updated_at = ?
			WHERE hub_key = ? AND thread_id = ? AND high_seq = ?`,
			res.HighSeq, res.HighSeq, now, key, threadID, p.SinceSeq,
		)
		return err
	}

	if res.Cached && res.HighSeq == 0 && len(res.Messages) == 0 {
		return nil // the hub has no copy, which says nothing about the chat
	}

	// Two reads can end in the wrong order, and the older one must not win. Text
	// can change without an event, so on a tie the last change counts. An older
	// page has only older messages, which tells nothing.
	latest := int64(math.MaxInt64)
	if p.BeforeID == "" {
		latest = 0
		for _, m := range res.Messages {
			latest = max(latest, clientMessageUpdatedAt(m))
		}
	}
	// A hub that started over has less than it was asked from. That is not older,
	// unless the cache has what came after the start already.
	startedOver := int64(math.MaxInt64)
	if !res.Cached && p.SinceSeq > res.HighSeq {
		startedOver = p.SinceSeq
	}
	rows, err := db.Query(ctx, `SELECT 1 FROM client_thread_meta
		WHERE hub_key = ? AND thread_id = ? AND high_seq < ? AND (high_seq > ? OR (high_seq = ? AND
			(SELECT MAX(updated_at) FROM client_messages WHERE hub_key = ? AND thread_id = ?) > ?))`,
		key, threadID, startedOver, res.HighSeq, res.HighSeq, key, threadID, latest)
	if err != nil {
		return err
	}
	if len(rows.Values) > 0 {
		return nil
	}

	requests := res.Requests
	if requests == nil {
		requests = []protocol.RuntimeRequest{}
	}
	// What waits on the hub comes with every list, and goes without an event.
	queue := slices.DeleteFunc(slices.Clone(res.Queue), func(q protocol.QueuedMessage) bool {
		return q.Mode == protocol.QueuedMessageModeWaiting
	})
	if queue == nil {
		queue = []protocol.QueuedMessage{}
	}
	replyActions := res.ReplyActions
	if replyActions == nil {
		replyActions = []protocol.ReplyAction{}
	}
	reqsJSON, err := json.Marshal(requests)
	if err != nil {
		return fmt.Errorf("client: marshal cached requests: %w", err)
	}
	queueJSON, err := json.Marshal(queue)
	if err != nil {
		return fmt.Errorf("client: marshal cached queue: %w", err)
	}
	actionsJSON, err := json.Marshal(replyActions)
	if err != nil {
		return fmt.Errorf("client: marshal cached reply actions: %w", err)
	}

	hasMoreInt := 0
	if res.HasMore {
		hasMoreInt = 1
	}

	stmts := make([]sqlite.Statement, 0, len(res.Messages)+len(res.TurnItems)+7)
	has := func(id string) (bool, error) {
		rows, err := db.Query(ctx, `SELECT 1 FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?`, key, threadID, id)
		return len(rows.Values) > 0, err
	}
	if p.BeforeID != "" {
		// The hub's copy may miss messages after these, and a latest page may have
		// taken the place of what they go with.
		if joins, err := has(p.BeforeID); err != nil || !joins || res.Cached {
			return err
		}
	}

	// Messages from before a latest page that doesn't reach back to them go, as
	// nothing would tell that some are missing in between.
	pastGap := false
	if p.BeforeID == "" && res.HasMore && len(res.Messages) > 0 {
		first := slices.MinFunc(res.Messages, func(a, b protocol.Message) int { return a.CreatedAt.Compare(b.CreatedAt) })
		joins, err := has(first.ID)
		if err != nil {
			return err
		}
		pastGap = !joins
	}

	if p.BeforeID == "" {
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO client_thread_meta
				(hub_key, thread_id, remote_has_more, high_seq, requests_json, queue_json, reply_actions_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(hub_key, thread_id) DO UPDATE SET
					remote_has_more = CASE WHEN excluded.remote_has_more = 0 OR ? THEN excluded.remote_has_more ELSE client_thread_meta.remote_has_more END,
					high_seq = excluded.high_seq,
					requests_json = excluded.requests_json,
					queue_json = excluded.queue_json,
					reply_actions_json = excluded.reply_actions_json,
					updated_at = excluded.updated_at`,
			Args: []any{key, threadID, hasMoreInt, res.HighSeq, string(reqsJSON), string(queueJSON), string(actionsJSON), now, pastGap},
		})
	} else {
		// Older-page load: NEVER advance the latest-page high_seq, because newer
		// replies may have arrived since the latest page was cached.
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO client_thread_meta
				(hub_key, thread_id, remote_has_more, high_seq, updated_at)
				VALUES (?, ?, ?, 0, ?)
				ON CONFLICT(hub_key, thread_id) DO UPDATE SET
					remote_has_more = excluded.remote_has_more,
					updated_at = excluded.updated_at`,
			Args: []any{key, threadID, hasMoreInt, now},
		})
	}

	if p.BeforeID == "" && !res.HasMore || pastGap {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `DELETE FROM client_messages WHERE hub_key = ? AND thread_id = ?`,
			Args: []any{key, threadID},
		})
	} else if p.BeforeID == "" && res.HasMore && len(res.Messages) > 0 {
		oldest := oldestClientMessageTime(res.Messages)
		stmts = append(stmts, sqlite.Statement{
			SQL:  `DELETE FROM client_messages WHERE hub_key = ? AND thread_id = ? AND created_at > ?`,
			Args: []any{key, threadID, oldest.UTC().UnixMilli()},
		})
		// A message of the same millisecond may come before the page.
		same, err := db.Query(ctx, `SELECT id, payload_json FROM client_messages WHERE hub_key = ? AND thread_id = ? AND created_at = ?`,
			key, threadID, oldest.UTC().UnixMilli())
		if err != nil {
			return err
		}
		for _, row := range same.Values {
			var m protocol.Message
			if json.Unmarshal([]byte(clientCacheString(row[1])), &m) != nil || m.CreatedAt.After(oldest) {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `DELETE FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?`,
					Args: []any{key, threadID, clientCacheString(row[0])},
				})
			}
		}
	}

	for _, m := range res.Messages {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		payload, merr := json.Marshal(m)
		if merr != nil {
			return fmt.Errorf("client: marshal cached message %s: %w", m.ID, merr)
		}
		createdAt := m.CreatedAt.UTC().UnixMilli()
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO client_messages (hub_key, thread_id, id, created_at, updated_at, payload_json)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(hub_key, thread_id, id) DO UPDATE SET
					created_at = excluded.created_at,
					updated_at = excluded.updated_at,
					payload_json = excluded.payload_json
				WHERE ? = '' OR excluded.updated_at >= client_messages.updated_at`,
			Args: []any{key, threadID, m.ID, createdAt, clientMessageUpdatedAt(m), string(payload), p.BeforeID},
		})
	}

	stmts = append(stmts, sqlite.Statement{
		SQL: `DELETE FROM client_messages
			WHERE hub_key = ? AND thread_id = ? AND id NOT IN (
				SELECT id FROM client_messages
				WHERE hub_key = ? AND thread_id = ?
				ORDER BY created_at DESC, id DESC
				LIMIT ?
			)`,
		Args: []any{key, threadID, key, threadID, maxClientCachedMessages},
	})

	// Every page has all turn items. Only the latest page, whose age is known,
	// may replace them.
	if p.BeforeID == "" {
		stmts = append(stmts, sqlite.Statement{
			SQL:  `DELETE FROM client_turn_items WHERE hub_key = ? AND thread_id = ?`,
			Args: []any{key, threadID},
		})
		for _, item := range res.TurnItems {
			if strings.TrimSpace(item.ID) == "" {
				continue
			}
			payload, ierr := json.Marshal(item)
			if ierr != nil {
				return fmt.Errorf("client: marshal cached turn item %s: %w", item.ID, ierr)
			}
			stmts = append(stmts, sqlite.Statement{
				SQL: `INSERT INTO client_turn_items (hub_key, thread_id, id, created_at, payload_json)
					VALUES (?, ?, ?, ?, ?)
					ON CONFLICT(hub_key, thread_id, id) DO UPDATE SET
						created_at = excluded.created_at,
						payload_json = excluded.payload_json`,
				Args: []any{key, threadID, item.ID, item.CreatedAt.UTC().UnixMilli(), string(payload)},
			})
		}
	}

	_, err = db.Transaction(ctx, stmts)
	return err
}

// DeleteThreadHistory removes a single thread's cached rows for hubKey.
func (c *ClientCache) DeleteThreadHistory(ctx context.Context, hubKey, threadID string) error {
	if c == nil || !ShouldUseClientCache(hubKey) {
		return nil
	}
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return nil
	}
	key := normalizeProviderCacheHubKey(hubKey)
	_, err := db.Transaction(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM client_messages WHERE hub_key = ? AND thread_id = ?`, Args: []any{key, threadID}},
		{SQL: `DELETE FROM client_turn_items WHERE hub_key = ? AND thread_id = ?`, Args: []any{key, threadID}},
		{SQL: `DELETE FROM client_thread_meta WHERE hub_key = ? AND thread_id = ?`, Args: []any{key, threadID}},
	})
	return err
}

// RemoveHub deletes all cached workspace and thread history rows for hubKey.
func (c *ClientCache) RemoveHub(ctx context.Context, hubKey string) error {
	if c == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil {
		return nil
	}
	key := normalizeProviderCacheHubKey(hubKey)
	_, err := db.Transaction(ctx, []sqlite.Statement{
		{SQL: `DELETE FROM client_workspace_cache WHERE hub_key = ?`, Args: []any{key}},
		{SQL: `DELETE FROM client_messages WHERE hub_key = ?`, Args: []any{key}},
		{SQL: `DELETE FROM client_turn_items WHERE hub_key = ?`, Args: []any{key}},
		{SQL: `DELETE FROM client_thread_meta WHERE hub_key = ?`, Args: []any{key}},
	})
	return err
}

// RemoveClientCacheForHub is a one-shot helper (e.g. for CLI `nova hub remove`)
// that opens the client SQLite cache at path (if it exists), deletes hubKey's
// cached rows, and closes the database.
func RemoveClientCacheForHub(path, hubKey string) error {
	path = strings.TrimSpace(path)
	if path == "" || !ShouldUseClientCache(hubKey) {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := OpenClientCache(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return c.RemoveHub(ctx, hubKey)
}

func clientCacheString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []byte:
		return string(t)
	default:
		return ""
	}
}

func clientCacheInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	default:
		return 0
	}
}

func clientMessageUpdatedAt(m protocol.Message) int64 {
	if m.UpdatedAt.IsZero() {
		return m.CreatedAt.UTC().UnixMilli()
	}
	return m.UpdatedAt.UTC().UnixMilli()
}

func oldestClientMessageTime(msgs []protocol.Message) time.Time {
	oldest := msgs[0].CreatedAt
	for _, m := range msgs[1:] {
		if m.CreatedAt.Before(oldest) {
			oldest = m.CreatedAt
		}
	}
	return oldest
}
