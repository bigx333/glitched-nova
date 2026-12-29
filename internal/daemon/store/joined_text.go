package store

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// Until migration joinedTextMigration, the blocks of an agent's text were
// stored with nothing between them: "…put it up again.You'd already…". The run
// journal has each piece as the agent sent it, with the block it belongs to, so
// the breaks can be put back where they were. That happens when messages are
// read; the rows stay as they are. A message whose stored text isn't what the
// journal's pieces add up to is shown as stored: nothing here guesses.

const joinedTextMigration = 17

// joinedText finds the breaks of the messages stored before the migration,
// once per thread.
type joinedText struct {
	until   time.Time // When the migration ran. Later messages have their breaks.
	seq     int64     // The last event before it.
	seed    maphash.Seed
	mu      sync.Mutex
	threads map[string]*joinedThread
}

type joinedThread struct {
	mu     sync.Mutex
	read   bool
	breaks map[string]messageBreaks // By message ID, only those that miss some.
}

type messageBreaks struct{ text, reasoning textGaps }

// textGaps are the gaps missing in the text with the given hash.
type textGaps struct {
	hash uint64
	gaps []textGap
}

type textGap struct {
	at  int
	gap string
}

func (s *Store) loadJoinedText(ctx context.Context) error {
	s.joined = joinedText{seed: maphash.MakeSeed(), threads: make(map[string]*joinedThread)}
	rows, err := s.writer.Query(ctx, `SELECT applied_at FROM schema_migrations WHERE version = ?`, joinedTextMigration)
	if err != nil {
		return err
	}
	if len(rows.Values) == 0 {
		return nil
	}
	s.joined.until = asTime(rows.Values[0][0])
	rows, err = s.writer.Query(ctx, `SELECT COALESCE((SELECT MIN(seq) - 1 FROM events WHERE occurred_at > ?), (SELECT MAX(seq) FROM events), 0)`, timeToInt64(s.joined.until))
	if err != nil {
		return err
	}
	if len(rows.Values) > 0 {
		s.joined.seq = asInt64(rows.Values[0][0])
	}
	return nil
}

// separateBlocks puts the missing breaks into messages of threadID.
func (s *Store) separateBlocks(ctx context.Context, threadID string, messages []protocol.Message) {
	old := false
	for _, m := range messages {
		old = old || (m.Role == protocol.RoleAssistant && !m.CreatedAt.After(s.joined.until))
	}
	if !old {
		return
	}
	breaks := s.missingBreaks(ctx, threadID)
	if len(breaks) == 0 {
		return
	}
	for i := range messages {
		m := &messages[i]
		b := breaks[m.ID]
		m.Text, m.Reasoning = s.joined.apart(m.Text, b.text), s.joined.apart(m.Reasoning, b.reasoning)
		for v := range m.Versions {
			m.Versions[v].Text = s.joined.apart(m.Versions[v].Text, breaks[m.Versions[v].VersionID].text)
		}
	}
}

func (j *joinedText) apart(text string, g textGaps) string {
	if len(g.gaps) == 0 || maphash.String(j.seed, text) != g.hash {
		return text
	}
	var b strings.Builder
	from := 0
	for _, gap := range g.gaps {
		b.WriteString(text[from:gap.at])
		b.WriteString(gap.gap)
		from = gap.at
	}
	b.WriteString(text[from:])
	return b.String()
}

// missingBreaks reads the thread's journal the first time.
func (s *Store) missingBreaks(ctx context.Context, threadID string) map[string]messageBreaks {
	s.joined.mu.Lock()
	t := s.joined.threads[threadID]
	if t == nil {
		t = &joinedThread{}
		s.joined.threads[threadID] = t
	}
	s.joined.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.read {
		breaks, err := s.findBreaks(ctx, threadID)
		if err != nil {
			return nil // Shown as stored; the next read tries again.
		}
		t.breaks, t.read = breaks, true
	}
	return t.breaks
}

func (s *Store) findBreaks(ctx context.Context, threadID string) (map[string]messageBreaks, error) {
	rows, err := s.readQuery(ctx, `SELECT id, run_id, text, reasoning FROM messages
		WHERE thread_id = ? AND role = ? AND status <> 'streaming' AND run_id <> '' AND created_at <= ?
		ORDER BY created_at, rowid`, threadID, string(protocol.RoleAssistant), timeToInt64(s.joined.until))
	if err != nil || len(rows.Values) == 0 {
		return nil, err
	}
	path, err := s.journal.JournalPath(threadID)
	if err != nil {
		return nil, err
	}
	runs, err := readRunBlocks(ctx, path, s.joined.until)
	if err != nil {
		return nil, err
	}
	breaks := make(map[string]messageBreaks)
	for _, r := range rows.Values {
		run := runs[asString(r[1])]
		if run == nil {
			continue
		}
		b := messageBreaks{text: s.joined.gaps(&run.text, asString(r[2])), reasoning: s.joined.gaps(&run.reasoning, asString(r[3]))}
		if len(b.text.gaps)+len(b.reasoning.gaps) > 0 {
			breaks[asString(r[0])] = b
		}
	}
	return breaks, nil
}

// gaps takes text, the next message of a run, off the run's blocks and returns
// the gaps it misses.
func (j *joinedText) gaps(run *blockText, text string) textGaps {
	if text == "" || run.lost {
		return textGaps{}
	}
	all := run.text.String()
	if !strings.HasPrefix(all[run.taken:], text) {
		run.lost = true // From here on the messages can't be placed.
		return textGaps{}
	}
	from := run.taken
	run.taken += len(text)
	g := textGaps{hash: maphash.String(j.seed, text)}
	for _, start := range run.starts {
		if start <= from || start >= run.taken {
			continue
		}
		at := start - from
		gap := protocol.ParagraphGap(text[:at], text[at:])
		at += len(text[at:]) - len(strings.TrimLeft(text[at:], "\r\n"))
		if gap != "" && (len(g.gaps) == 0 || g.gaps[len(g.gaps)-1].at != at) {
			g.gaps = append(g.gaps, textGap{at, gap})
		}
	}
	return g
}

// blockText is what an agent sent of one kind of text in a run.
type blockText struct {
	text   strings.Builder
	starts []int // Where its blocks start.
	taken  int   // How much of it has been found in messages.
	lost   bool
}

type runBlocks struct{ text, reasoning blockText }

// journalPiece is the part of a journaled event that tells of text.
type journalPiece struct {
	RunID     string    `json:"runId"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Kind           string        `json:"kind"`
		TextDelta      *journalDelta `json:"textDelta"`
		ReasoningDelta *journalDelta `json:"reasoningDelta"`
		Raw            struct {
			// Claude Code
			Type         string `json:"type"`
			APIMessageID string `json:"api_message_id"`
			Event        struct {
				Index int `json:"index"`
			} `json:"event"`
			Params struct {
				// Codex
				ItemID       string `json:"itemId"`
				SummaryIndex int    `json:"summaryIndex"`
				ContentIndex int    `json:"contentIndex"`
				// ACP
				Update struct {
					Kind       string `json:"sessionUpdate"`
					MessageID  string `json:"messageId"`
					ToolCallID string `json:"toolCallId"`
				} `json:"update"`
			} `json:"params"`
		} `json:"raw"`
	} `json:"payload"`
}

type journalDelta struct {
	Delta string `json:"delta"`
	Done  bool   `json:"done"`
}

// block names the block of a piece as the agent did, where it did. Pieces of
// an ACP agent may have no name; there chunks tells that this is one.
func (p *journalPiece) block() (id string, chunk bool) {
	raw := &p.Payload.Raw
	switch {
	case raw.Type == "stream_event" && raw.APIMessageID != "":
		return fmt.Sprintf("%s#%d", raw.APIMessageID, raw.Event.Index), false
	case raw.Params.ItemID != "":
		return fmt.Sprintf("%s/%d/%d", raw.Params.ItemID, raw.Params.SummaryIndex, raw.Params.ContentIndex), false
	}
	return raw.Params.Update.MessageID, raw.Params.Update.Kind != ""
}

// lastPiece is the piece before the next one of its kind.
type lastPiece struct {
	id    string
	whole bool // It was a block of its own.
	ended bool // Something came that ends a block.
}

func (l *lastPiece) starts(id string, whole bool) bool {
	return l.whole || whole || l.ended || (l.id != "" && id != "" && l.id != id)
}

var (
	journalPayload = []byte(`"payload":{"kind":"`)
	// Claude Code streams the input of a call only after the text before it.
	journalForming = []byte(`"phase":"forming"`)
	journalACPCall = []byte(`"sessionUpdate":"tool_call"`)
)

// journalEventKind returns the kind of the event in a journal line without
// reading all of it: most of a journal is tool output and calls.
func journalEventKind(line []byte) string {
	_, rest, ok := bytes.Cut(line[:min(len(line), 512)], journalPayload)
	if !ok {
		return ""
	}
	kind, _, _ := bytes.Cut(rest, []byte{'"'})
	return string(kind)
}

// readRunBlocks collects the text of each run in a journal up to until.
func readRunBlocks(ctx context.Context, path string, until time.Time) (map[string]*runBlocks, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	type piece struct {
		reasoning, starts bool
		text              string
	}
	var (
		runs            = make(map[string]*runBlocks)
		text, reasoning lastPiece
		early           []piece // Output that opened its run was journaled before the run was known.
		acpCalls        = make(map[string]bool)
		long            []byte
	)
	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, line...)
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return runs, nil // A line without its end is a torn one.
			}
			return nil, err
		}
		if len(long) > 0 {
			line = append(long, line...)
			long = long[:0]
		}
		switch journalEventKind(line) {
		case "text_delta", "reasoning_delta":
		case "tool_call_update":
			// The agent's own quotes are escaped, so it can't write these keys.
			if bytes.Contains(line, journalForming) {
				text.ended, reasoning.ended = true, true
				continue
			}
			if !bytes.Contains(line, journalACPCall) {
				continue
			}
		default:
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var p journalPiece
		if json.Unmarshal(line, &p) != nil {
			continue
		}
		if p.Timestamp.After(until) {
			return runs, nil
		}
		if p.Payload.Kind == "tool_call_update" {
			// A call told of again goes on beside the text.
			if call := p.Payload.Raw.Params.Update.ToolCallID; !acpCalls[call] {
				acpCalls[call] = true
				text.ended, reasoning.ended = true, true
			}
			continue
		}
		delta, last, other := p.Payload.TextDelta, &text, &reasoning
		if p.Payload.Kind == "reasoning_delta" {
			delta, last, other = p.Payload.ReasoningDelta, &reasoning, &text
		}
		if delta == nil || delta.Delta == "" {
			continue
		}
		id, chunk := p.block()
		plan := p.Payload.Raw.Params.Update.Kind == "plan"
		whole := delta.Done || plan
		pc := piece{reasoning: last == &reasoning, starts: last.starts(id, whole), text: delta.Delta}
		*last = lastPiece{id: cmp.Or(id, last.id), whole: whole}
		if chunk && !plan {
			other.ended = true
		}
		early = append(early, pc)
		if p.RunID == "" {
			continue
		}
		run := runs[p.RunID]
		if run == nil {
			run = &runBlocks{}
			runs[p.RunID] = run
		}
		for _, pc := range early {
			b := &run.text
			if pc.reasoning {
				b = &run.reasoning
			}
			if pc.starts {
				b.starts = append(b.starts, b.text.Len())
			}
			b.text.WriteString(pc.text)
		}
		early = early[:0]
	}
}
