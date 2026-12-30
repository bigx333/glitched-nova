package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	defaultJournalFlushInterval = 100 * time.Millisecond
	defaultJournalFlushBytes    = 64 * 1024 // 64 KiB
	defaultToolOutputReadLimit  = int64(64 * 1024)
	maxToolOutputChunkBytes     = 16 * 1024
)

// JournalEntry kinds recorded in per-thread JSONL run journals.
const (
	JournalKindEvent      = "event"
	JournalKindToolOutput = "tool_output"
	JournalKindDone       = "done"
)

// JournalEntry is one NDJSON line in {dataDir}/journals/{threadID}.jsonl.
type JournalEntry struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	RunID     string          `json:"runId,omitempty"`
	ItemID    string          `json:"itemId,omitempty"`
	Stream    string          `json:"stream,omitempty"` // "stdout" | "stderr" | "combined"
	Data      string          `json:"data,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Timestamp time.Time       `json:"timestamp"`
}

// JournalOptions configures RunJournal batching thresholds.
type JournalOptions struct {
	FlushInterval time.Duration
	FlushBytes    int
}

// JournalStatus summarizes a thread's journal state for startup crash recovery.
type JournalStatus struct {
	Exists           bool
	LastSeq          int64
	EndedWithDone    bool
	GracefulShutdown bool
	HadTornTail      bool
	FileSize         int64
}

type threadJournalBuffer struct {
	fileOffset  int64 // Committed file size on disk
	nextSeq     int64
	buf         bytes.Buffer
	oldestWrite time.Time
	initialized bool
}

// RunJournal manages batched append-only per-thread JSONL files under
// {dataDir}/journals/{threadID}.jsonl for raw tool outputs and full run traces.
type RunJournal struct {
	dir           string
	flushInterval time.Duration
	flushBytes    int

	mu      sync.Mutex
	threads map[string]*threadJournalBuffer
	deleted map[string]bool // Threads that take no more entries.
	closed  bool

	wakeCh chan struct{}
	stopCh chan struct{}
	doneCh chan struct{}
}

// NewRunJournal creates a RunJournal rooted at dir and starts its background
// timer flusher.
func NewRunJournal(dir string, opts JournalOptions) (*RunJournal, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: journal dir is required", ErrInvalidInput)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("journal: create dir: %w", err)
	}
	interval := opts.FlushInterval
	if interval <= 0 {
		interval = defaultJournalFlushInterval
	}
	flushBytes := opts.FlushBytes
	if flushBytes <= 0 {
		flushBytes = defaultJournalFlushBytes
	}

	j := &RunJournal{
		dir:           dir,
		flushInterval: interval,
		flushBytes:    flushBytes,
		threads:       make(map[string]*threadJournalBuffer),
		deleted:       make(map[string]bool),
		wakeCh:        make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
	go j.flushLoop()
	return j, nil
}

// Dir returns the journal directory path.
func (j *RunJournal) Dir() string { return j.dir }

// JournalPath returns the sanitized JSONL path for threadID.
func (j *RunJournal) JournalPath(threadID string) (string, error) {
	safe, err := sanitizeJournalThreadID(threadID)
	if err != nil {
		return "", err
	}
	return filepath.Join(j.dir, safe+".jsonl"), nil
}

// ShutdownMarkerPath returns the graceful shutdown marker path for threadID.
func (j *RunJournal) ShutdownMarkerPath(threadID string) (string, error) {
	safe, err := sanitizeJournalThreadID(threadID)
	if err != nil {
		return "", err
	}
	return filepath.Join(j.dir, safe+".shutdown"), nil
}

func sanitizeJournalThreadID(threadID string) (string, error) {
	id := strings.TrimSpace(threadID)
	if id == "" {
		return "", fmt.Errorf("%w: threadID is required", ErrInvalidInput)
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") || strings.ContainsRune(id, 0) {
		return "", fmt.Errorf("%w: invalid threadID %q", ErrInvalidInput, threadID)
	}
	return id, nil
}

// Append buffers one JSONL entry for threadID and returns its exact byte offset
// and encoded byte length in the journal file. It flushes immediately when
// entry.Kind == JournalKindDone, when the buffer reaches FlushBytes (64 KiB),
// or when the oldest buffered write exceeds FlushInterval (100ms).
func (j *RunJournal) Append(threadID string, entry JournalEntry) (int64, int64, error) {
	path, err := j.JournalPath(threadID)
	if err != nil {
		return 0, 0, err
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return 0, 0, ErrClosed
	}
	if j.deleted[threadID] {
		return 0, 0, ErrNotFound
	}

	tb, err := j.ensureThreadStateLocked(threadID, path)
	if err != nil {
		return 0, 0, err
	}

	if entry.Kind == "" {
		entry.Kind = JournalKindEvent
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = nowUTC()
	}
	if entry.Seq <= 0 {
		tb.nextSeq++
		entry.Seq = tb.nextSeq
	} else if entry.Seq > tb.nextSeq {
		tb.nextSeq = entry.Seq
	}

	raw, err := json.Marshal(entry)
	if err != nil {
		return 0, 0, fmt.Errorf("journal: marshal entry: %w", err)
	}
	raw = append(raw, '\n')

	offset := tb.fileOffset + int64(tb.buf.Len())
	length := int64(len(raw))

	if tb.buf.Len() == 0 {
		tb.oldestWrite = time.Now()
	}
	_, _ = tb.buf.Write(raw)

	mustFlush := entry.Kind == JournalKindDone ||
		tb.buf.Len() >= j.flushBytes ||
		time.Since(tb.oldestWrite) >= j.flushInterval

	if mustFlush {
		if err := j.flushThreadLocked(path, tb); err != nil {
			return 0, 0, err
		}
	} else {
		j.signalFlusher()
	}

	return offset, length, nil
}

// AppendToolOutput appends raw tool stdout/stderr for an item, splitting large
// payloads into bounded chunks so lazy paginated reads stay smooth. Returns the
// byte offset of the first written entry and total encoded bytes written.
func (j *RunJournal) AppendToolOutput(threadID, runID, itemID, stream, data string) (int64, int64, error) {
	if data == "" {
		return j.Append(threadID, JournalEntry{
			Kind:   JournalKindToolOutput,
			RunID:  runID,
			ItemID: itemID,
			Stream: stream,
			Data:   "",
		})
	}
	var firstOffset int64
	var totalLen int64
	for pos := 0; pos < len(data); {
		end := pos + maxToolOutputChunkBytes
		if end > len(data) {
			end = len(data)
		}
		off, n, err := j.Append(threadID, JournalEntry{
			Kind:   JournalKindToolOutput,
			RunID:  runID,
			ItemID: itemID,
			Stream: stream,
			Data:   data[pos:end],
		})
		if err != nil {
			return firstOffset, totalLen, err
		}
		if pos == 0 {
			firstOffset = off
		}
		totalLen += n
		pos = end
	}
	return firstOffset, totalLen, nil
}

// Delete removes threadID's journal and shutdown marker, and refuses further
// entries, which an agent that is still ending could send.
func (j *RunJournal) Delete(threadID string) error {
	path, err := j.JournalPath(threadID)
	if err != nil {
		return err
	}
	marker, err := j.ShutdownMarkerPath(threadID)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.threads, threadID)
	j.deleted[threadID] = true
	var errs []error
	for _, p := range []string{path, marker} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// restore takes entries again for a thread that was made anew under its old
// ID, such as one that came back from another host.
func (j *RunJournal) restore(threadID string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.deleted, threadID)
}

// Flush immediately flushes any buffered writes for threadID to disk.
func (j *RunJournal) Flush(threadID string) error {
	path, err := j.JournalPath(threadID)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	tb, ok := j.threads[threadID]
	if !ok || tb.buf.Len() == 0 {
		return nil
	}
	return j.flushThreadLocked(path, tb)
}

// FlushAll flushes all dirty thread buffers to disk.
func (j *RunJournal) FlushAll() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.flushAllLocked()
}

func (j *RunJournal) flushAllLocked() error {
	var errs []error
	for threadID, tb := range j.threads {
		if tb.buf.Len() == 0 {
			continue
		}
		path, err := j.JournalPath(threadID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := j.flushThreadLocked(path, tb); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (j *RunJournal) ensureThreadStateLocked(threadID, path string) (*threadJournalBuffer, error) {
	if tb, ok := j.threads[threadID]; ok && tb.initialized {
		// If file was modified externally (e.g., torn tail before recovery) or
		// we need to verify clean newline boundary on disk when buffer is empty,
		// check disk size against tracked offset.
		if tb.buf.Len() == 0 {
			if info, err := os.Stat(path); err == nil && info.Size() != tb.fileOffset {
				if err := repairTornTailOnDisk(path, tb); err != nil {
					return nil, err
				}
			}
		}
		return tb, nil
	}
	tb := &threadJournalBuffer{initialized: true}
	if _, err := os.Stat(path); err == nil {
		if err := repairTornTailOnDisk(path, tb); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("journal: stat %s: %w", path, err)
	}
	j.threads[threadID] = tb
	return tb, nil
}

// repairTornTailOnDisk updates tb.nextSeq and tb.fileOffset from the last entry
// in path, and truncates incomplete or corrupt bytes after it so future appends
// always start on a clean line boundary.
func repairTornTailOnDisk(path string, tb *threadJournalBuffer) error {
	last, end, size, err := lastJournalEntry(path, true)
	if err != nil {
		return err
	}
	if end < size {
		if err := os.Truncate(path, end); err != nil {
			return fmt.Errorf("journal: truncate torn tail %s: %w", path, err)
		}
	}
	tb.fileOffset = end
	tb.nextSeq = max(tb.nextSeq, last.Seq)
	return nil
}

// lastJournalEntry returns the last entry in path that can be read, where it
// ends, and the size of the file. With whole, an entry has to have its newline,
// so that another can follow. It reads backwards from the end: a journal can
// have gigabytes, and every start of the daemon looks at all of them.
func lastJournalEntry(path string, whole bool) (last JournalEntry, end, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return last, 0, 0, fmt.Errorf("journal: open %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return last, 0, 0, fmt.Errorf("journal: stat %s: %w", path, err)
	}
	size = info.Size()
	var buf []byte // What was read and not ruled out yet; it begins at start.
	for start := size; ; {
		for len(buf) > 0 {
			i := bytes.LastIndexByte(buf[:len(buf)-1], '\n')
			if i < 0 && start > 0 {
				break // The line begins before buf.
			}
			line := buf[i+1:]
			if (!whole || line[len(line)-1] == '\n') && json.Unmarshal(bytes.TrimSpace(line), &last) == nil {
				return last, start + int64(len(buf)), size, nil
			}
			last, buf = JournalEntry{}, buf[:i+1]
		}
		if start == 0 {
			return last, 0, size, nil
		}
		// As much again as there is, so that a long line isn't read many times.
		n := min(start, max(64*1024, int64(len(buf))))
		more := make([]byte, n, n+int64(len(buf)))
		if _, err := f.ReadAt(more, start-n); err != nil {
			return last, 0, 0, fmt.Errorf("journal: read %s: %w", path, err)
		}
		start, buf = start-n, append(more, buf...)
	}
}

func (j *RunJournal) flushThreadLocked(path string, tb *threadJournalBuffer) error {
	if tb.buf.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("journal: open %s: %w", path, err)
	}
	data := tb.buf.Bytes()
	n, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		if n > 0 {
			tb.fileOffset += int64(n)
			tb.buf.Next(n)
		}
		return fmt.Errorf("journal: write %s: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("journal: close %s: %w", path, closeErr)
	}
	tb.fileOffset += int64(n)
	tb.buf.Reset()
	tb.oldestWrite = time.Time{}
	return nil
}

func (j *RunJournal) signalFlusher() {
	select {
	case j.wakeCh <- struct{}{}:
	default:
	}
}

func (j *RunJournal) flushLoop() {
	defer close(j.doneCh)
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}
	defer stopTimer()

	for {
		select {
		case <-j.stopCh:
			return
		case <-j.wakeCh:
			nextDue := j.flushExpiredAndNextDue()
			if nextDue > 0 {
				stopTimer()
				timer = time.NewTimer(nextDue)
				timerC = timer.C
			}
		case <-timerC:
			timer = nil
			timerC = nil
			nextDue := j.flushExpiredAndNextDue()
			if nextDue > 0 {
				timer = time.NewTimer(nextDue)
				timerC = timer.C
			}
		}
	}
}

func (j *RunJournal) flushExpiredAndNextDue() time.Duration {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return 0
	}
	now := time.Now()
	var earliest time.Duration
	for threadID, tb := range j.threads {
		if tb.buf.Len() == 0 {
			continue
		}
		elapsed := now.Sub(tb.oldestWrite)
		if elapsed >= j.flushInterval {
			if path, err := j.JournalPath(threadID); err == nil {
				_ = j.flushThreadLocked(path, tb)
			}
			continue
		}
		rem := j.flushInterval - elapsed
		if earliest == 0 || rem < earliest {
			earliest = rem
		}
	}
	return earliest
}

// ReadEntries immediately flushes threadID and reads all valid journal entries
// with seq > afterSeq. A torn/partial trailing line from an unclean crash is
// tolerated and reported via hadTornTail=true.
func (j *RunJournal) ReadEntries(threadID string, afterSeq int64) ([]JournalEntry, bool, error) {
	if err := j.Flush(threadID); err != nil {
		return nil, false, err
	}
	path, err := j.JournalPath(threadID)
	if err != nil {
		return nil, false, err
	}
	return readEntriesFromFile(path, afterSeq)
}

func readEntriesFromFile(path string, afterSeq int64) ([]JournalEntry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("journal: open read %s: %w", path, err)
	}
	defer f.Close()

	var entries []JournalEntry
	var hadTornTail bool

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			endedWithNL := line[len(line)-1] == '\n'
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var entry JournalEntry
				if uErr := json.Unmarshal(trimmed, &entry); uErr != nil {
					// If we are at EOF or the line lacked a newline, treat as torn tail.
					if errors.Is(err, io.EOF) || !endedWithNL {
						hadTornTail = true
						break
					}
					// Peek whether anything follows; if EOF follows, tolerate torn last line.
					if _, peekErr := reader.Peek(1); errors.Is(peekErr, io.EOF) {
						hadTornTail = true
						break
					}
					continue // A crash left it; what comes after it is good.
				}
				if entry.Seq > afterSeq {
					entries = append(entries, entry)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, false, fmt.Errorf("journal: read %s: %w", path, err)
		}
	}
	return entries, hadTornTail, nil
}

// ReadToolOutput flushes threadID and lazily reads decoded tool output entries
// starting at byte offset in {threadID}.jsonl up to limit bytes. NextOffset is
// the exact byte offset of the next unread JSONL line so callers can paginate
// smoothly until EOF is true. Torn trailing lines are ignored cleanly.
func (j *RunJournal) ReadToolOutput(threadID string, offset int64, limit int64) (protocol.ThreadReadToolOutputResult, error) {
	return j.readToolOutputFiltered(threadID, "", offset, limit)
}

// ReadItemToolOutput behaves like ReadToolOutput but includes only entries
// matching itemID (useful when TurnItem.JournalOffset points to an item's first
// entry inside an interleaved thread journal).
func (j *RunJournal) ReadItemToolOutput(threadID, itemID string, offset int64, limit int64) (protocol.ThreadReadToolOutputResult, error) {
	return j.readToolOutputFiltered(threadID, itemID, offset, limit)
}

func (j *RunJournal) readToolOutputFiltered(threadID, itemID string, offset int64, limit int64) (protocol.ThreadReadToolOutputResult, error) {
	if offset < 0 {
		return protocol.ThreadReadToolOutputResult{}, fmt.Errorf("%w: offset must be >= 0", ErrInvalidInput)
	}
	if limit <= 0 {
		limit = defaultToolOutputReadLimit
	}
	if err := j.Flush(threadID); err != nil {
		return protocol.ThreadReadToolOutputResult{}, err
	}
	path, err := j.JournalPath(threadID)
	if err != nil {
		return protocol.ThreadReadToolOutputResult{}, err
	}

	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return protocol.ThreadReadToolOutputResult{NextOffset: offset, EOF: true}, nil
		}
		return protocol.ThreadReadToolOutputResult{}, fmt.Errorf("journal: open %s: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return protocol.ThreadReadToolOutputResult{}, fmt.Errorf("journal: stat %s: %w", path, err)
	}
	fileSize := info.Size()
	if offset >= fileSize {
		return protocol.ThreadReadToolOutputResult{NextOffset: fileSize, EOF: true}, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return protocol.ThreadReadToolOutputResult{}, fmt.Errorf("journal: seek %s: %w", path, err)
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var out strings.Builder
	curOffset := offset
	eof := false

	for {
		line, rErr := reader.ReadBytes('\n')
		if len(line) == 0 {
			if errors.Is(rErr, io.EOF) {
				eof = true
				break
			}
			if rErr != nil {
				return protocol.ThreadReadToolOutputResult{}, fmt.Errorf("journal: read %s: %w", path, rErr)
			}
			continue
		}

		lineLen := int64(len(line))
		endedWithNL := line[len(line)-1] == '\n'
		trimmed := bytes.TrimSpace(line)

		if len(trimmed) == 0 {
			curOffset += lineLen
			if errors.Is(rErr, io.EOF) {
				eof = true
				break
			}
			continue
		}

		var entry JournalEntry
		if uErr := json.Unmarshal(trimmed, &entry); uErr != nil {
			// Torn trailing line at EOF: stop cleanly and mark EOF.
			if errors.Is(rErr, io.EOF) || !endedWithNL {
				eof = true
				break
			}
			if _, peekErr := reader.Peek(1); errors.Is(peekErr, io.EOF) {
				eof = true
				break
			}
			curOffset += lineLen // A crash left it; what comes after it is good.
			continue
		}

		if itemID != "" && entry.ItemID != itemID {
			curOffset += lineLen
			if errors.Is(rErr, io.EOF) {
				eof = true
				break
			}
			continue
		}

		var chunk string
		if entry.Kind == JournalKindToolOutput || entry.Data != "" {
			chunk = entry.Data
		} else if itemID == "" && len(entry.Payload) > 0 {
			chunk = string(entry.Payload) + "\n"
		}

		if int64(out.Len()) > 0 && int64(out.Len()+len(chunk)) > limit {
			// Stop before consuming this line so curOffset points to it for the next page.
			eof = false
			break
		}

		out.WriteString(chunk)
		curOffset += lineLen

		if errors.Is(rErr, io.EOF) {
			eof = true
			break
		}
		if curOffset >= fileSize {
			eof = true
			break
		}
		if int64(out.Len()) >= limit {
			// Check if only empty space or a torn tail remains.
			if _, peekErr := reader.Peek(1); errors.Is(peekErr, io.EOF) {
				eof = true
			}
			break
		}
	}

	return protocol.ThreadReadToolOutputResult{
		Content:    out.String(),
		NextOffset: curOffset,
		EOF:        eof,
	}, nil
}

// WriteShutdownMarker atomically creates {dir}/{threadID}.shutdown to mark a
// graceful daemon shutdown for threadID (distinguishing clean shutdown from crash).
func (j *RunJournal) WriteShutdownMarker(threadID string) error {
	j.mu.Lock()
	deleted := j.deleted[threadID]
	j.mu.Unlock()
	if deleted {
		return nil
	}
	if err := j.Flush(threadID); err != nil {
		return err
	}
	markerPath, err := j.ShutdownMarkerPath(threadID)
	if err != nil {
		return err
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d", markerPath, time.Now().UnixNano())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("journal: create shutdown marker tmp: %w", err)
	}
	payload := fmt.Sprintf("{\"shutdownAt\":%q}\n", nowUTC().Format(time.RFC3339Nano))
	if _, err := f.WriteString(payload); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, markerPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// HasShutdownMarker reports whether {dir}/{threadID}.shutdown exists.
func (j *RunJournal) HasShutdownMarker(threadID string) bool {
	markerPath, err := j.ShutdownMarkerPath(threadID)
	if err != nil {
		return false
	}
	_, err = os.Stat(markerPath)
	return err == nil
}

// ClearShutdownMarker removes {dir}/{threadID}.shutdown if present.
func (j *RunJournal) ClearShutdownMarker(threadID string) error {
	markerPath, err := j.ShutdownMarkerPath(threadID)
	if err != nil {
		return err
	}
	err = os.Remove(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// InspectThread inspects a thread's journal and shutdown marker for startup recovery.
func (j *RunJournal) InspectThread(threadID string) (JournalStatus, error) {
	path, err := j.JournalPath(threadID)
	if err != nil {
		return JournalStatus{}, err
	}
	st := JournalStatus{GracefulShutdown: j.HasShutdownMarker(threadID)}
	if err := j.Flush(threadID); err != nil {
		return JournalStatus{}, err
	}
	last, end, size, err := lastJournalEntry(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return JournalStatus{}, err
	}
	st.Exists, st.FileSize, st.HadTornTail = true, size, end < size
	st.LastSeq, st.EndedWithDone = last.Seq, last.Kind == JournalKindDone
	return st, nil
}

// CloseUnfinished appends a synthetic "done" entry (flushed immediately) when a
// thread's journal has entries whose final entry is not "done". Returns true if
// a synthetic done entry was appended.
func (j *RunJournal) CloseUnfinished(threadID, reason string) (bool, error) {
	st, err := j.InspectThread(threadID)
	if err != nil {
		return false, err
	}
	if !st.Exists || st.LastSeq == 0 || st.EndedWithDone {
		return false, nil
	}
	payload, _ := json.Marshal(map[string]any{
		"status":           "aborted",
		"reason":           reason,
		"gracefulShutdown": st.GracefulShutdown,
		"hadTornTail":      st.HadTornTail,
	})
	_, _, err = j.Append(threadID, JournalEntry{
		Kind:    JournalKindDone,
		Payload: payload,
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// Close stops the background flusher and flushes all pending buffers to disk.
func (j *RunJournal) Close() error {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return nil
	}
	j.closed = true
	close(j.stopCh)
	j.mu.Unlock()

	<-j.doneCh

	j.mu.Lock()
	defer j.mu.Unlock()
	return j.flushAllLocked()
}
