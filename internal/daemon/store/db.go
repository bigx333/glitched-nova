// Package store implements the pure-Go SQLite WAL persistence layer, single-tx
// EventSink + durable EffectOutbox, domain repositories, and batched per-thread
// JSONL RunJournal for novad.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
)

// Sentinel errors mapped by RPC handlers to protocol.ErrorCode values.
var (
	ErrNotFound      = errors.New("store: not found")
	ErrAlreadyExists = errors.New("store: already exists")
	ErrConflict      = errors.New("store: conflict")
	ErrInvalidInput  = errors.New("store: invalid input")
	ErrClosed        = errors.New("store: closed")
)

const (
	defaultReaderPoolSize    = 4
	defaultBusyTimeout       = 5 * time.Second
	defaultJournalSizeLimit  = int64(64 * 1024 * 1024) // 64 MiB
	defaultMinFreelistBytes  = int64(32 * 1024 * 1024) // 32 MiB
	defaultMinFreelistRatio  = 0.25
	maintenanceBusyTimeoutMs = 250
)

// Options configures opening a Store.
type Options struct {
	// DataDir is the daemon data root (used for nova.sqlite and journals/).
	// If empty and DBPath is set, defaults to filepath.Dir(DBPath).
	DataDir string
	// DBPath overrides the SQLite file path. Defaults to {DataDir}/nova.sqlite.
	DBPath string
	// ReaderPoolSize is the number of concurrent ReadOnly WAL connections.
	// Defaults to 4.
	ReaderPoolSize int
	// BusyTimeout is the SQLite busy_timeout duration. Defaults to 5s.
	BusyTimeout time.Duration
	// JournalFlushInterval sets RunJournal batch flush age. Defaults to 100ms.
	JournalFlushInterval time.Duration
	// JournalFlushBytes sets RunJournal batch flush byte threshold. Defaults to 64 KiB.
	JournalFlushBytes int
}

// VacuumOptions controls conditional maintenance PRAGMA incremental_vacuum.
type VacuumOptions struct {
	// MinFreelistBytes skips vacuum when freelist bytes are below this threshold
	// (defaults to 32 MiB when <= 0 unless Force is true).
	MinFreelistBytes int64
	// MinFreelistRatio skips vacuum when freelist_count/page_count is below this
	// threshold (defaults to 0.25 when <= 0 unless Force is true).
	MinFreelistRatio float64
	// MaxPages bounds PRAGMA incremental_vacuum(N); 0 reclaims all free pages.
	MaxPages int
	// Force bypasses thresholds and runs incremental_vacuum whenever freelist_count > 0.
	Force bool
}

// VacuumResult reports the outcome of IncrementalVacuum.
type VacuumResult struct {
	Ran            bool
	AutoVacuumMode int64
	PageSize       int64
	PageCount      int64
	FreelistBefore int64
	FreelistAfter  int64
}

// Store owns the single SQLite writer connection, a separate ReadOnly WAL reader
// pool, the EventSink, and the per-thread RunJournal.
type Store struct {
	dataDir     string
	dbPath      string
	localHost   string // SetLocalHost
	busyTimeout time.Duration

	heldMu sync.Mutex
	held   map[string]bool // queued messages, see HoldQueued

	// writeMu serializes all read-then-Transaction commits on writer so
	// check-then-act (e.g. command_receipts idempotence, outbox claiming,
	// version branching) is atomic without SELECT inside sqlite.DB.Transaction.
	writeMu      sync.Mutex
	hold         WriteHold
	revisionBase int64
	// deletedRemote are remote threads deleted since the start, with their host,
	// guarded by writeMu, so that a copy still being made doesn't come back.
	deletedRemote map[[2]string]bool
	// deletedThreads are the {host, thread} pairs whose row was deleted since the
	// start, guarded by writeMu, so that Commit records nothing more of them. Only
	// a new row takes one off. A copy of a thread on a restored sandbox doesn't: it
	// may be from before the deletion. Its events still go out live.
	deletedThreads map[[2]string]bool
	// closedReplicas holds {host, thread} pairs no longer copied; see CloseReplica.
	closedReplicas map[[2]string]bool
	// removedSandboxes has the value of sandboxRemovals after each {provider,
	// sandbox, host} was removed, guarded by writeMu; see AddSandbox.
	removedSandboxes map[[3]string]uint64
	sandboxRemovals  atomic.Uint64
	artifactMu       sync.Mutex
	writer           *sqlite.DB

	// readerMu guards reader lifecycle; readerPool holds idle ReadOnly connections.
	readerMu   sync.RWMutex
	readers    []*sqlite.DB
	readerPool chan *sqlite.DB

	closed atomic.Bool

	sink    *EventSink
	journal *RunJournal
	joined  joinedText
}

// Open initializes the SQLite database (WAL mode + mandatory pragmas), applies
// pending append-only migrations, opens the ReadOnly reader pool, and creates
// the per-thread RunJournal.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if opts.DataDir == "" && opts.DBPath == "" {
		return nil, fmt.Errorf("%w: either DataDir or DBPath must be provided", ErrInvalidInput)
	}
	dataDir := opts.DataDir
	dbPath := opts.DBPath
	if dbPath == "" {
		dbPath = filepath.Join(dataDir, "nova.sqlite")
	}
	if dataDir == "" {
		dataDir = filepath.Dir(dbPath)
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("store: create db dir: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create data dir: %w", err)
	}

	readerCount := opts.ReaderPoolSize
	if readerCount <= 0 {
		readerCount = defaultReaderPoolSize
	}
	busyTimeout := opts.BusyTimeout
	if busyTimeout <= 0 {
		busyTimeout = defaultBusyTimeout
	}

	writer, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{
		ReadOnly:    false,
		BusyTimeout: busyTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("store: open writer: %w", err)
	}

	cleanupWriter := true
	defer func() {
		if cleanupWriter {
			_ = writer.Close()
		}
	}()

	if err := configureWriterPragmas(ctx, writer, busyTimeout); err != nil {
		return nil, err
	}

	s := &Store{
		dataDir:     dataDir,
		dbPath:      dbPath,
		busyTimeout: busyTimeout,
		writer:      writer,
	}
	s.removedSandboxes = make(map[[3]string]uint64)

	if err := s.migrate(ctx); err != nil {
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	if err := s.loadJoinedText(ctx); err != nil {
		return nil, fmt.Errorf("store: joined text: %w", err)
	}

	readers := make([]*sqlite.DB, 0, readerCount)
	pool := make(chan *sqlite.DB, readerCount)
	for i := 0; i < readerCount; i++ {
		ro, err := sqlite.Open(ctx, dbPath, sqlite.OpenOptions{
			ReadOnly:    true,
			BusyTimeout: busyTimeout,
		})
		if err != nil {
			for _, existing := range readers {
				_ = existing.Close()
			}
			return nil, fmt.Errorf("store: open reader %d: %w", i, err)
		}
		if err := configureReaderPragmas(ctx, ro, busyTimeout); err != nil {
			_ = ro.Close()
			for _, existing := range readers {
				_ = existing.Close()
			}
			return nil, err
		}
		readers = append(readers, ro)
		pool <- ro
	}
	s.readers = readers
	s.readerPool = pool

	journalDir := filepath.Join(dataDir, "journals")
	j, err := NewRunJournal(journalDir, JournalOptions{
		FlushInterval: opts.JournalFlushInterval,
		FlushBytes:    opts.JournalFlushBytes,
	})
	if err != nil {
		for _, r := range readers {
			_ = r.Close()
		}
		return nil, fmt.Errorf("store: open run journal: %w", err)
	}
	s.journal = j
	s.sink = &EventSink{store: s}

	cleanupWriter = false
	return s, nil
}

func configureWriterPragmas(ctx context.Context, db *sqlite.DB, busyTimeout time.Duration) error {
	busyMs := busyTimeout.Milliseconds()
	if busyMs <= 0 {
		busyMs = 5000
	}

	if _, err := db.Query(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyMs)); err != nil {
		return fmt.Errorf("store: pragma busy_timeout: %w", err)
	}
	if _, err := db.Execute(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return fmt.Errorf("store: pragma foreign_keys: %w", err)
	}

	// auto_vacuum = INCREMENTAL must be enabled on an empty database before the
	// first table is created so SQLite tracks pointer-map pages from creation.
	countRows, err := db.Query(ctx, "SELECT count(*) FROM sqlite_master")
	if err != nil {
		return fmt.Errorf("store: inspect sqlite_master: %w", err)
	}
	if len(countRows.Values) > 0 && len(countRows.Values[0]) > 0 && asInt64(countRows.Values[0][0]) == 0 {
		if _, err := db.Execute(ctx, "PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
			return fmt.Errorf("store: pragma auto_vacuum: %w", err)
		}
	}

	jmRows, err := db.Query(ctx, "PRAGMA journal_mode = WAL")
	if err != nil {
		return fmt.Errorf("store: pragma journal_mode: %w", err)
	}
	if len(jmRows.Values) != 1 || len(jmRows.Values[0]) != 1 {
		return fmt.Errorf("store: unexpected journal_mode response: %+v", jmRows.Values)
	}
	mode := strings.ToLower(asString(jmRows.Values[0][0]))
	if mode != "wal" && mode != "memory" {
		return fmt.Errorf("store: expected WAL journal_mode, got %q", mode)
	}

	writerPragmas := []string{
		"PRAGMA synchronous = NORMAL",
		"PRAGMA checkpoint_fullfsync = ON",
		"PRAGMA temp_store = MEMORY",
		fmt.Sprintf("PRAGMA journal_size_limit = %d", defaultJournalSizeLimit),
	}
	for _, p := range writerPragmas {
		if _, err := db.Query(ctx, p); err != nil {
			return fmt.Errorf("store: %s: %w", p, err)
		}
	}
	return nil
}

func configureReaderPragmas(ctx context.Context, db *sqlite.DB, busyTimeout time.Duration) error {
	busyMs := busyTimeout.Milliseconds()
	if busyMs <= 0 {
		busyMs = 5000
	}
	pragmas := []string{
		fmt.Sprintf("PRAGMA busy_timeout = %d", busyMs),
		"PRAGMA foreign_keys = ON",
		"PRAGMA temp_store = MEMORY",
		"PRAGMA query_only = ON",
	}
	for _, p := range pragmas {
		if _, err := db.Query(ctx, p); err != nil {
			return fmt.Errorf("store: reader %s: %w", p, err)
		}
	}
	return nil
}

// DataDir returns the store's root data directory.
func (s *Store) DataDir() string { return s.dataDir }

// DBPath returns the SQLite database file path.
func (s *Store) DBPath() string { return s.dbPath }

// EventSink returns the store's single-transaction EventSink.
func (s *Store) EventSink() *EventSink { return s.sink }

// Journal returns the store's batched per-thread JSONL RunJournal.
func (s *Store) Journal() *RunJournal { return s.journal }

// Close flushes the run journal and closes all reader and writer SQLite connections.
// Repeated calls are safe and return nil.
func (s *Store) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	var errs []error
	if s.journal != nil {
		if err := s.journal.Close(); err != nil {
			errs = append(errs, fmt.Errorf("journal close: %w", err))
		}
	}

	s.readerMu.Lock()
	for _, r := range s.readers {
		if err := r.Close(); err != nil {
			errs = append(errs, fmt.Errorf("reader close: %w", err))
		}
	}
	s.readers = nil
	s.readerMu.Unlock()

	s.writeMu.Lock()
	if s.writer != nil {
		if err := s.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("writer close: %w", err))
		}
		s.writer = nil
	}
	s.writeMu.Unlock()

	return errors.Join(errs...)
}

// HealthCheck verifies both the writer connection and reader pool can query SQLite.
func (s *Store) HealthCheck(ctx context.Context) error {
	if s.closed.Load() {
		return ErrClosed
	}

	s.writeMu.Lock()
	if s.closed.Load() || s.writer == nil {
		s.writeMu.Unlock()
		return ErrClosed
	}
	wRows, err := s.writer.Query(ctx, "SELECT 1")
	s.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("store: writer health check: %w", err)
	}
	if len(wRows.Values) != 1 || asInt64(wRows.Values[0][0]) != 1 {
		return fmt.Errorf("store: writer health check returned unexpected result")
	}

	rRows, err := s.readQuery(ctx, "SELECT 1")
	if err != nil {
		return fmt.Errorf("store: reader health check: %w", err)
	}
	if len(rRows.Values) != 1 || asInt64(rRows.Values[0][0]) != 1 {
		return fmt.Errorf("store: reader health check returned unexpected result")
	}
	return nil
}

// IncrementalVacuum runs conditional PRAGMA incremental_vacuum when the database
// freelist exceeds configured byte and ratio thresholds (or unconditionally when
// opts.Force is true and free pages exist). Uses a short 250ms busy timeout so
// maintenance skips rather than blocking active daemon work.
func (s *Store) IncrementalVacuum(ctx context.Context, opts VacuumOptions) (VacuumResult, error) {
	if s.closed.Load() {
		return VacuumResult{}, ErrClosed
	}
	minBytes := opts.MinFreelistBytes
	if minBytes <= 0 && !opts.Force {
		minBytes = defaultMinFreelistBytes
	}
	minRatio := opts.MinFreelistRatio
	if minRatio <= 0 && !opts.Force {
		minRatio = defaultMinFreelistRatio
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() || s.writer == nil {
		return VacuumResult{}, ErrClosed
	}

	var res VacuumResult
	var err error
	if res.AutoVacuumMode, err = queryPragmaInt64(ctx, s.writer, "PRAGMA auto_vacuum"); err != nil {
		return res, err
	}
	if res.PageSize, err = queryPragmaInt64(ctx, s.writer, "PRAGMA page_size"); err != nil {
		return res, err
	}
	if res.PageCount, err = queryPragmaInt64(ctx, s.writer, "PRAGMA page_count"); err != nil {
		return res, err
	}
	if res.FreelistBefore, err = queryPragmaInt64(ctx, s.writer, "PRAGMA freelist_count"); err != nil {
		return res, err
	}
	res.FreelistAfter = res.FreelistBefore

	if res.FreelistBefore <= 0 || res.AutoVacuumMode != 2 {
		return res, nil
	}

	if !opts.Force {
		freelistBytes := res.FreelistBefore * res.PageSize
		ratio := 0.0
		if res.PageCount > 0 {
			ratio = float64(res.FreelistBefore) / float64(res.PageCount)
		}
		if freelistBytes < minBytes || ratio < minRatio {
			return res, nil
		}
	}

	// Temporarily drop busy_timeout so maintenance skips instead of stalling work.
	normalBusyMs := s.busyTimeout.Milliseconds()
	if normalBusyMs <= 0 {
		normalBusyMs = 5000
	}
	_, _ = s.writer.Query(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", maintenanceBusyTimeoutMs))
	defer func() {
		_, _ = s.writer.Query(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d", normalBusyMs))
	}()

	vacuumSQL := "PRAGMA incremental_vacuum"
	if opts.MaxPages > 0 {
		vacuumSQL = fmt.Sprintf("PRAGMA incremental_vacuum(%d)", opts.MaxPages)
	}
	if _, err := s.writer.Query(ctx, vacuumSQL); err != nil {
		return res, fmt.Errorf("store: %s: %w", vacuumSQL, err)
	}
	res.Ran = true
	if res.FreelistAfter, err = queryPragmaInt64(ctx, s.writer, "PRAGMA freelist_count"); err != nil {
		return res, err
	}
	return res, nil
}

func queryPragmaInt64(ctx context.Context, db *sqlite.DB, pragma string) (int64, error) {
	rows, err := db.Query(ctx, pragma)
	if err != nil {
		return 0, fmt.Errorf("store: %s: %w", pragma, err)
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return 0, fmt.Errorf("store: %s returned no rows", pragma)
	}
	return asInt64(rows.Values[0][0]), nil
}

// lockWriter takes writeMu for a write on s.writer, or returns ErrClosed, as
// Close takes the writer away. The caller unlocks writeMu.
func (s *Store) lockWriter() error {
	s.writeMu.Lock()
	if s.closed.Load() || s.writer == nil {
		s.writeMu.Unlock()
		return ErrClosed
	}
	return nil
}

// WriteTx executes a batch of write statements atomically under the writer mutex
// and SQLite BEGIN IMMEDIATE transaction.
func (s *Store) WriteTx(ctx context.Context, stmts []sqlite.Statement) ([]sqlite.Result, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	if err := s.lockForWrite(ctx); err != nil {
		return nil, err
	}
	defer s.writeMu.Unlock()
	results, err := s.writer.Transaction(ctx, stmts)
	if err != nil {
		return nil, mapSQLiteError(err)
	}
	return results, nil
}

// WithWriteLock runs fn while holding the exclusive writer mutex, enabling atomic
// read-then-Transaction operations on the writer connection.
func (s *Store) WithWriteLock(ctx context.Context, fn func(writer *sqlite.DB) error) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if err := s.lockForWrite(ctx); err != nil {
		return err
	}
	defer s.writeMu.Unlock()
	return mapSQLiteError(fn(s.writer))
}

// ReadQuery executes a read-only SELECT query on the WAL reader pool.
func (s *Store) ReadQuery(ctx context.Context, query string, args ...any) (sqlite.Rows, error) {
	return s.readQuery(ctx, query, args...)
}

func (s *Store) readQuery(ctx context.Context, query string, args ...any) (sqlite.Rows, error) {
	if s.closed.Load() {
		return sqlite.Rows{}, ErrClosed
	}
	s.readerMu.RLock()
	if s.closed.Load() || len(s.readers) == 0 {
		s.readerMu.RUnlock()
		return sqlite.Rows{}, ErrClosed
	}
	var conn *sqlite.DB
	select {
	case conn = <-s.readerPool:
	case <-ctx.Done():
		s.readerMu.RUnlock()
		return sqlite.Rows{}, ctx.Err()
	}
	defer func() {
		s.readerPool <- conn
		s.readerMu.RUnlock()
	}()

	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return sqlite.Rows{}, mapSQLiteError(err)
	}
	return rows, nil
}

func (s *Store) withReader(ctx context.Context, fn func(reader *sqlite.DB) error) error {
	if s.closed.Load() {
		return ErrClosed
	}
	s.readerMu.RLock()
	if s.closed.Load() || len(s.readers) == 0 {
		s.readerMu.RUnlock()
		return ErrClosed
	}
	var conn *sqlite.DB
	select {
	case conn = <-s.readerPool:
	case <-ctx.Done():
		s.readerMu.RUnlock()
		return ctx.Err()
	}
	defer func() {
		s.readerPool <- conn
		s.readerMu.RUnlock()
	}()

	return mapSQLiteError(fn(conn))
}

// mapSQLiteError normalizes SQLite constraint errors to store sentinel errors.
func mapSQLiteError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sqlite.ErrClosed) {
		return ErrClosed
	}
	var sqlErr *sqlite.Error
	if errors.As(err, &sqlErr) {
		// SQLITE_CONSTRAINT = 19; UNIQUE = 2067, PRIMARYKEY = 1555, FOREIGNKEY = 787
		switch sqlErr.ExtendedCode {
		case 2067, 1555:
			return fmt.Errorf("%w: %s", ErrAlreadyExists, sqlErr.Message)
		case 787:
			return fmt.Errorf("%w: %s", ErrNotFound, sqlErr.Message)
		}
		if sqlErr.Code == 19 {
			if strings.Contains(strings.ToUpper(sqlErr.Message), "UNIQUE") {
				return fmt.Errorf("%w: %s", ErrAlreadyExists, sqlErr.Message)
			}
			return fmt.Errorf("%w: %s", ErrConflict, sqlErr.Message)
		}
	}
	return err
}

// --- Value & JSON scanning helpers ---

func nowUTC() time.Time {
	return time.Now().UTC()
}

func timeToInt64(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixNano()
}

func int64ToTime(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().UnixNano()
}

func nullTimeText(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(v *int) any {
	if v == nil {
		return nil
	}
	return int64(*v)
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

func asInt64(v any) int64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func asInt(v any) int {
	return int(asInt64(v))
}

func asIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	n := asInt(v)
	return &n
}

func asFloat64(v any) float64 {
	if v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

func asBool(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	case float64:
		return x != 0
	default:
		return false
	}
}

func asTime(v any) time.Time {
	return int64ToTime(asInt64(v))
}

func asTimePtr(v any) *time.Time {
	if v == nil {
		return nil
	}
	ns := asInt64(v)
	if ns == 0 {
		return nil
	}
	t := int64ToTime(ns)
	return &t
}

func asTimeTextPtr(v any) *time.Time {
	if v == nil {
		return nil
	}
	if s := strings.TrimSpace(asString(v)); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			u := t.UTC()
			return &u
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return asTimePtr(v)
}

func asBytes(v any) []byte {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []byte:
		cp := make([]byte, len(x))
		copy(cp, x)
		return cp
	case string:
		return []byte(x)
	default:
		return nil
	}
}

func marshalJSONString(v any) (string, error) {
	if v == nil {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func marshalOptionalJSON(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, nil
	}
	return string(raw), nil
}

func unmarshalJSONString(s string, dst any) error {
	if s == "" || s == "null" {
		return nil
	}
	return json.Unmarshal([]byte(s), dst)
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}
