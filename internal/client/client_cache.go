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
			active_run_id TEXT NOT NULL DEFAULT '',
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
	if err := ensureClientThreadMetaActiveRunID(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("client: migrate sqlite cache schema: %w", err)
	}
	// Copies from before the hub counted the steps can lack some without a sign of
	// it. Without a sequence, each is read again as its chat is opened.
	if rows, err := db.Query(ctx, `PRAGMA user_version`); err == nil && len(rows.Values) > 0 && clientCacheInt64(rows.Values[0][0]) < 1 {
		for _, stmt := range []string{`UPDATE client_thread_meta SET high_seq = 0`, `PRAGMA user_version = 1`} {
			if _, err := db.Execute(ctx, stmt); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("client: migrate sqlite cache: %w", err)
			}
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

// Store prefixes with the messages they belong to. This keeps item payloads
// real and lets existing copies (plain messages) keep working.
type cachedMessage struct {
	protocol.Message
	Earlier []protocol.EarlierItems `json:"earlier,omitempty"`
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
	c.mu.Lock()
	defer c.mu.Unlock()
	db := c.getDB()
	if db == nil || p.BeforeItems != nil {
		return protocol.MessageListResult{}, false
	}
	return loadHistory(ctx, db, normalizeProviderCacheHubKey(hubKey), threadID, p)
}

func loadHistory(ctx context.Context, db *sqlite.DB, key, threadID string, p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}
	metaRows, err := db.Query(ctx, `SELECT high_seq, remote_has_more, requests_json, queue_json, reply_actions_json, COALESCE(active_run_id, '')
		FROM client_thread_meta WHERE hub_key = ? AND thread_id = ?`, key, threadID)
	if err != nil || len(metaRows.Values) == 0 || len(metaRows.Values[0]) < 6 {
		return protocol.MessageListResult{}, false
	}
	mr := metaRows.Values[0]
	highSeq := clientCacheInt64(mr[0])
	remoteHasMore := clientCacheInt64(mr[1]) != 0
	activeRunID := strings.TrimSpace(clientCacheString(mr[5]))

	var (
		beforeCreated int64
		beforeTime    time.Time
		hasBefore     bool
	)
	if p.BeforeID != "" {
		bRows, berr := db.Query(ctx, `SELECT created_at, payload_json FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?`,
			key, threadID, p.BeforeID)
		if berr != nil {
			return protocol.MessageListResult{}, false
		}
		if len(bRows.Values) > 0 {
			beforeCreated = clientCacheInt64(bRows.Values[0][0])
			beforeTime = time.UnixMilli(beforeCreated).UTC()
			var bm protocol.Message
			if json.Unmarshal([]byte(clientCacheString(bRows.Values[0][1])), &bm) == nil && !bm.CreatedAt.IsZero() {
				beforeTime = bm.CreatedAt
			}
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
	} else if g := p.ExtendSteps; g != nil && g.ThroughID != "" {
		msgRows, err = db.Query(ctx, `SELECT payload_json FROM client_messages
			WHERE hub_key = ? AND thread_id = ? AND (created_at, id) <=
				(SELECT created_at, id FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?)
			ORDER BY created_at DESC, id DESC LIMIT ?`, key, threadID, key, threadID, g.ThroughID, limit+1)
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
	var earlier []protocol.EarlierItems
	for i := len(rawMsgs) - 1; i >= 0; i-- {
		var m cachedMessage
		if jerr := json.Unmarshal([]byte(clientCacheString(rawMsgs[i][0])), &m); jerr == nil {
			messages = append(messages, m.Message)
			earlier = append(earlier, m.Earlier...)
		}
	}

	itemRows, err := db.Query(ctx, `SELECT payload_json FROM client_turn_items
		WHERE hub_key = ? AND thread_id = ? ORDER BY created_at ASC, id ASC`, key, threadID)
	if err != nil {
		return protocol.MessageListResult{}, false
	}
	allTurnItems := make([]protocol.TurnItem, 0, len(itemRows.Values))
	for _, ir := range itemRows.Values {
		var item protocol.TurnItem
		if jerr := json.Unmarshal([]byte(clientCacheString(ir[0])), &item); jerr == nil {
			allTurnItems = append(allTurnItems, item)
		}
	}
	var resActiveRunID string
	if !hasBefore {
		resActiveRunID = activeRunID
	}
	scope := resActiveRunID
	if p.PageTurnItems {
		// Explicit message links take priority even for an active run.
		scope = ""
	}
	turnItems := filterClientTurnItemsForPage(messages, allTurnItems, hasBefore, beforeTime, hasMore, scope)
	if len(earlier) != 0 {
		// A cache read can span several of the hub's message pages.
		page := protocol.MessageListResult{TurnItems: turnItems, Earlier: earlier, Cached: true}
		page.MergeSteps(nil, nil, messages...)
		turnItems, earlier = page.TurnItems, page.Earlier
	} else {
		slices.SortFunc(turnItems, protocol.CompareTurnItems)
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
		Earlier:      earlier,
		Requests:     requests,
		Queue:        queue,
		ReplyActions: replyActions,
		ActiveRunID:  resActiveRunID,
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

	if p.BeforeItems != nil {
		return saveEarlierSteps(ctx, db, key, threadID, *p.BeforeItems, res)
	}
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

	has := func(id string) (bool, error) {
		rows, err := db.Query(ctx, `SELECT 1 FROM client_messages WHERE hub_key = ? AND thread_id = ? AND id = ?`, key, threadID, id)
		return len(rows.Values) > 0, err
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

	partial := len(res.Earlier) != 0
	unsure := false
	if partial {
		window := p
		if p.ExtendSteps != nil {
			// An item-only read may have advanced the newer window since
			// the older messages were requested.
			window.BeforeID, window.Limit = p.ExtendSteps.BeforeID, p.ExtendSteps.Limit
		}
		if old, ok := loadHistory(ctx, db, key, threadID, window); ok {
			// Only store the rows sent. Earlier replies already have their
			// own rows on disk, even when a hidden call has changed.
			page := res
			if p.ExtendSteps != nil {
				old.Earlier = slices.DeleteFunc(old.Earlier, func(g protocol.EarlierItems) bool {
					return g.RunID != p.ExtendSteps.RunID
				})
			}
			if pastGap {
				old.Messages, old.Earlier = nil, nil
			}
			unsure = res.LacksUncounted(old.TurnItems)
			messages := slices.Concat(slices.DeleteFunc(old.Messages, func(m protocol.Message) bool {
				return slices.ContainsFunc(res.Messages, func(sent protocol.Message) bool { return sent.ID == m.ID })
			}), res.Messages)
			slices.SortStableFunc(messages, func(a, b protocol.Message) int { return a.CreatedAt.Compare(b.CreatedAt) })
			page.MergeSteps(old.TurnItems, old.Earlier, messages...)
			res.Earlier = page.Earlier
		}
		// Without a message to carry the cursor, ask for a fresh page next time.
		// Also if an older hub didn't count the steps and some seem to be missing.
		if len(res.Messages) == 0 || unsure {
			res.HighSeq = 0
		}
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
	if p.BeforeID != "" {
		// The hub's copy may miss messages after these, and a latest page may have
		// taken the place of what they go with.
		if joins, err := has(p.BeforeID); err != nil || !joins || res.Cached {
			return err
		}
	}

	if p.BeforeID == "" {
		stmts = append(stmts, sqlite.Statement{
			SQL: `INSERT INTO client_thread_meta
				(hub_key, thread_id, remote_has_more, high_seq, requests_json, queue_json, reply_actions_json, active_run_id, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(hub_key, thread_id) DO UPDATE SET
					remote_has_more = CASE WHEN excluded.remote_has_more = 0 OR ? THEN excluded.remote_has_more ELSE client_thread_meta.remote_has_more END,
					high_seq = excluded.high_seq,
					requests_json = excluded.requests_json,
					queue_json = excluded.queue_json,
					reply_actions_json = excluded.reply_actions_json,
					active_run_id = excluded.active_run_id,
					updated_at = excluded.updated_at`,
			Args: []any{key, threadID, hasMoreInt, res.HighSeq, string(reqsJSON), string(queueJSON), string(actionsJSON), strings.TrimSpace(res.ActiveRunID), now, pastGap},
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

	byMessage := map[string][]protocol.EarlierItems{}
	for _, gap := range res.Earlier {
		id := gap.MessageID
		if id == "" && len(res.Messages) > 0 {
			id = res.Messages[0].ID
		}
		byMessage[id] = append(byMessage[id], gap)
	}
	for _, m := range res.Messages {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		payload, merr := json.Marshal(cachedMessage{m, byMessage[m.ID]})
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

	// Turn items are page-scoped: merge items from every page (protecting newer
	// cached item versions and messages) and replace only items covered by a
	// latest-page refresh without dropping tools on retained older messages.
	if p.BeforeID == "" {
		if partial {
			// Absence from a short page is not a deletion. Only remove
			// linked rows whose message was itself removed above.
			stmts = append(stmts, sqlite.Statement{
				SQL: `DELETE FROM client_turn_items WHERE hub_key = ? AND thread_id = ?
					AND COALESCE(json_extract(payload_json, '$.messageId'), '') <> ''
					AND json_extract(payload_json, '$.messageId') NOT IN
						(SELECT id FROM client_messages WHERE hub_key = ? AND thread_id = ?)`,
				Args: []any{key, threadID, key, threadID},
			})
		} else if !res.HasMore || pastGap {
			stmts = append(stmts, sqlite.Statement{
				SQL:  `DELETE FROM client_turn_items WHERE hub_key = ? AND thread_id = ?`,
				Args: []any{key, threadID},
			})
		} else if len(res.Messages) > 0 {
			oldest := oldestClientMessageTime(res.Messages)
			deleteIDs, err := clientTurnItemIDsToReplace(ctx, db, key, threadID, res.Messages, oldest)
			if err != nil {
				return err
			}
			for _, id := range deleteIDs {
				stmts = append(stmts, sqlite.Statement{
					SQL:  `DELETE FROM client_turn_items WHERE hub_key = ? AND thread_id = ? AND id = ?`,
					Args: []any{key, threadID, id},
				})
			}
		}
	}

	return saveItems(ctx, db, key, threadID, stmts, res, partial || p.BeforeID != "")
}

// An item-only response advances only the matching cursor. It cannot change
// the message watermark or replace a newer snapshot of the thread.
func saveEarlierSteps(ctx context.Context, db *sqlite.DB, key, threadID string, cursor protocol.TurnItemCursor, res protocol.MessageListResult) error {
	rows, err := db.Query(ctx, `SELECT payload_json FROM client_messages WHERE hub_key=? AND thread_id=? AND json_extract(payload_json,'$.earlier') IS NOT NULL`, key, threadID)
	if err != nil {
		return err
	}
	for _, row := range rows.Values {
		var msg cachedMessage
		if err := json.Unmarshal([]byte(clientCacheString(row[0])), &msg); err != nil {
			return err
		}
		for i, gap := range msg.Earlier {
			if gap.TurnItemCursor != cursor || !gap.AdvancedBy(res) {
				continue
			}
			msg.Earlier = slices.Replace(msg.Earlier, i, i+1, res.Earlier...)
			payload, err := json.Marshal(msg)
			if err != nil {
				return err
			}
			update := sqlite.Statement{SQL: `UPDATE client_messages SET payload_json=? WHERE hub_key=? AND thread_id=? AND id=?`, Args: []any{string(payload), key, threadID, msg.ID}}
			return saveItems(ctx, db, key, threadID, []sqlite.Statement{update}, res, true)
		}
	}
	return nil
}

func saveItems(ctx context.Context, db *sqlite.DB, key, threadID string, stmts []sqlite.Statement, res protocol.MessageListResult, partial bool) error {
	var err error
	if len(res.TurnItems) > 0 {
		var (
			allMsgsStale  bool
			existingItems map[string]protocol.TurnItem
		)
		if partial {
			allMsgsStale, err = allClientMessagesStale(ctx, db, key, threadID, res.Messages)
			if err != nil {
				return err
			}
			existingItems, err = existingClientStepVersions(ctx, db, key, threadID, res.TurnItems)
			if err != nil {
				return err
			}
		}
		for _, item := range res.TurnItems {
			if strings.TrimSpace(item.ID) == "" {
				continue
			}
			if partial {
				prior, exists := existingItems[item.ID]
				order := protocol.CompareStepVersions(item, prior)
				if allMsgsStale {
					// Reject unseen or older/undated items from a stale older page,
					// while still letting a demonstrably newer item update win.
					if !exists || order <= 0 {
						continue
					}
				} else if exists && order < 0 {
					continue
				}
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

func ensureClientThreadMetaActiveRunID(ctx context.Context, db *sqlite.DB) error {
	rows, err := db.Query(ctx, `PRAGMA table_info(client_thread_meta)`)
	if err != nil {
		return err
	}
	for _, r := range rows.Values {
		if len(r) > 1 && clientCacheString(r[1]) == "active_run_id" {
			return nil
		}
	}
	_, err = db.Execute(ctx, `ALTER TABLE client_thread_meta ADD COLUMN active_run_id TEXT NOT NULL DEFAULT ''`)
	return err
}

func clientTurnItemIDsToReplace(ctx context.Context, db *sqlite.DB, key, threadID string, pageMsgs []protocol.Message, oldest time.Time) ([]string, error) {
	itemRows, err := db.Query(ctx, `SELECT id, created_at,
		COALESCE(json_extract(payload_json, '$.createdAt'), ''),
		COALESCE(json_extract(payload_json, '$.messageId'), ''),
		COALESCE(json_extract(payload_json, '$.runId'), ''),
		COALESCE(json_extract(payload_json, '$.phase'), '')
		FROM client_turn_items WHERE hub_key = ? AND thread_id = ?`, key, threadID)
	if err != nil || len(itemRows.Values) == 0 {
		return nil, err
	}
	oldestMs := oldest.UTC().UnixMilli()
	retRows, err := db.Query(ctx, `SELECT id, created_at,
		COALESCE(json_extract(payload_json, '$.createdAt'), ''),
		COALESCE(json_extract(payload_json, '$.runId'), '')
		FROM client_messages
		WHERE hub_key = ? AND thread_id = ? AND created_at <= ?`, key, threadID, oldestMs)
	if err != nil {
		return nil, err
	}
	retainedMsgs := make(map[string]bool, len(retRows.Values))
	retainedRuns := make(map[string]bool, len(retRows.Values))
	for _, r := range retRows.Values {
		created := time.UnixMilli(clientCacheInt64(r[1])).UTC()
		if raw := clientCacheString(r[2]); raw != "" {
			if parsed, perr := time.Parse(time.RFC3339Nano, raw); perr == nil && !parsed.IsZero() {
				created = parsed
			}
		}
		if !created.After(oldest) {
			retainedMsgs[clientCacheString(r[0])] = true
			if runID := clientCacheString(r[3]); runID != "" {
				retainedRuns[runID] = true
			}
		}
	}
	pageMsgIDs := make(map[string]bool, len(pageMsgs))
	pageRunIDs := make(map[string]bool, len(pageMsgs))
	for _, m := range pageMsgs {
		if m.ID != "" {
			pageMsgIDs[m.ID] = true
		}
		if m.RunID != "" {
			pageRunIDs[m.RunID] = true
		}
	}
	var drop []string
	for _, r := range itemRows.Values {
		id := clientCacheString(r[0])
		created := time.UnixMilli(clientCacheInt64(r[1])).UTC()
		if raw := clientCacheString(r[2]); raw != "" {
			if parsed, perr := time.Parse(time.RFC3339Nano, raw); perr == nil && !parsed.IsZero() {
				created = parsed
			}
		}
		msgID := clientCacheString(r[3])
		runID := clientCacheString(r[4])
		phase := protocol.TurnItemPhase(clientCacheString(r[5]))
		switch {
		case msgID != "":
			if pageMsgIDs[msgID] || !retainedMsgs[msgID] {
				drop = append(drop, id)
			}
		case phase == protocol.TurnPhaseForming || phase == protocol.TurnPhaseRunning:
			drop = append(drop, id)
		case runID != "":
			if pageRunIDs[runID] || (!retainedRuns[runID] && created.After(oldest)) {
				drop = append(drop, id)
			}
		default:
			if created.After(oldest) {
				drop = append(drop, id)
			}
		}
	}
	return drop, nil
}

func allClientMessagesStale(ctx context.Context, db *sqlite.DB, key, threadID string, msgs []protocol.Message) (bool, error) {
	if len(msgs) == 0 {
		return false, nil
	}
	var minCreated, maxCreated int64
	for i, m := range msgs {
		ts := m.CreatedAt.UTC().UnixMilli()
		if i == 0 || ts < minCreated {
			minCreated = ts
		}
		if i == 0 || ts > maxCreated {
			maxCreated = ts
		}
	}
	rows, err := db.Query(ctx, `SELECT id, updated_at FROM client_messages
		WHERE hub_key = ? AND thread_id = ? AND created_at >= ? AND created_at <= ?`,
		key, threadID, minCreated, maxCreated)
	if err != nil {
		return false, err
	}
	existing := make(map[string]int64, len(rows.Values))
	for _, r := range rows.Values {
		existing[clientCacheString(r[0])] = clientCacheInt64(r[1])
	}
	nonEmpty, stale := 0, 0
	for _, m := range msgs {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		nonEmpty++
		if prev, ok := existing[m.ID]; ok && prev > clientMessageUpdatedAt(m) {
			stale++
		}
	}
	return nonEmpty > 0 && stale == nonEmpty, nil
}

func existingClientStepVersions(ctx context.Context, db *sqlite.DB, key, threadID string, items []protocol.TurnItem) (map[string]protocol.TurnItem, error) {
	// Only compare the incoming IDs, even if thousands of steps are cached.
	ids := make([]string, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT id, COALESCE(json_extract(payload_json, '$.updatedAt'), ''), created_at,
		COALESCE(json_extract(payload_json, '$.phase'), '')
		FROM client_turn_items WHERE hub_key = ? AND thread_id = ? AND id IN (SELECT value FROM json_each(?))`, key, threadID, string(encoded))
	if err != nil {
		return nil, err
	}
	out := make(map[string]protocol.TurnItem, len(rows.Values))
	for _, r := range rows.Values {
		ts := time.UnixMilli(clientCacheInt64(r[2])).UTC()
		if raw := clientCacheString(r[1]); raw != "" {
			if parsed, perr := time.Parse(time.RFC3339Nano, raw); perr == nil && !parsed.IsZero() {
				ts = parsed
			}
		}
		out[clientCacheString(r[0])] = protocol.TurnItem{UpdatedAt: ts, Phase: protocol.TurnItemPhase(clientCacheString(r[3]))}
	}
	return out, nil
}

func filterClientTurnItemsForPage(messages []protocol.Message, items []protocol.TurnItem, hasBefore bool, beforeTime time.Time, hasMore bool, activeRunID string) []protocol.TurnItem {
	if len(messages) == 0 {
		if hasBefore {
			return []protocol.TurnItem{}
		}
		return items
	}
	msgIDs := make(map[string]bool, len(messages))
	runIDs := make(map[string]bool, len(messages))
	var oldest time.Time
	for i, m := range messages {
		if m.ID != "" {
			msgIDs[m.ID] = true
		}
		if m.RunID != "" {
			runIDs[m.RunID] = true
		}
		if i == 0 || m.CreatedAt.Before(oldest) {
			oldest = m.CreatedAt
		}
	}
	out := make([]protocol.TurnItem, 0, len(items))
	for _, it := range items {
		switch {
		case !hasBefore && (it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning || (activeRunID != "" && it.RunID == activeRunID)):
			out = append(out, it)
		case it.MessageID != "":
			if msgIDs[it.MessageID] {
				out = append(out, it)
			}
		case it.RunID != "" && runIDs[it.RunID]:
			out = append(out, it)
		case it.CreatedAt.IsZero():
			if !hasBefore {
				out = append(out, it)
			}
		case !hasBefore:
			if !hasMore || !it.CreatedAt.Before(oldest) {
				out = append(out, it)
			}
		default:
			if it.CreatedAt.Before(beforeTime) && (!hasMore || !it.CreatedAt.Before(oldest)) {
				out = append(out, it)
			}
		}
	}
	return out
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
