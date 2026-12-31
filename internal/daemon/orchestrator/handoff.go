package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultHandoffCharBudget is the default maximum rune budget for a
	// synthesized mid-thread provider-switch context handoff preamble.
	DefaultHandoffCharBudget = 12000

	// DefaultHandoffRecentTurns is the default number of most-recent turns
	// kept intact in the handoff preamble when budget permits.
	DefaultHandoffRecentTurns = 3

	defaultHandoffMaxEarlierUserChars   = 180
	defaultHandoffMaxEarlierAssistChars = 240
	defaultHandoffMaxToolInlineChars    = 400
	maxHandoffHistoryMessages           = 1000
)

// HandoffConfig configures bounded context synthesis on mid-thread provider switches.
type HandoffConfig struct {
	CharBudget         int
	RecentTurns        int
	MaxToolInlineChars int
}

func (c HandoffConfig) normalized() HandoffConfig {
	if c.CharBudget <= 0 {
		c.CharBudget = DefaultHandoffCharBudget
	}
	if c.RecentTurns <= 0 {
		c.RecentTurns = DefaultHandoffRecentTurns
	}
	if c.MaxToolInlineChars <= 0 {
		c.MaxToolInlineChars = defaultHandoffMaxToolInlineChars
	}
	return c
}

// HandoffInput provides persisted thread history for context handoff synthesis.
type HandoffInput struct {
	Thread                protocol.Thread
	NewProviderID         string
	ExcludeRunID          string
	ExcludeUserMessageID  string
	ExcludeAssistantMsgID string
	Runs                  []protocol.Run
	Messages              []protocol.Message
	TurnItems             []protocol.TurnItem
	TurnDiffs             []protocol.TurnDiff
}

// OmittedItemRef describes a message or turn item shortened or omitted from the
// handoff preamble so the new provider can inspect it via thread_read_item.
type OmittedItemRef struct {
	ItemID    string
	Kind      string
	TurnIndex int
	Label     string
	Chars     int
}

// SetHandoffConfig overrides the Engine's provider-switch handoff configuration.
func (e *Engine) SetHandoffConfig(cfg HandoffConfig) {
	e.handoffCfgMu.Lock()
	e.handoffCfg = cfg
	e.handoffCfgMu.Unlock()
}

func (e *Engine) getHandoffConfig() HandoffConfig {
	e.handoffCfgMu.RLock()
	cfg := e.handoffCfg
	e.handoffCfgMu.RUnlock()
	return cfg.normalized()
}

// buildProviderHandoffPreamble loads prior persisted thread history and
// synthesizes a bounded Context handoff (full_thread_summary) preamble when a
// cold session (resumeID == "") starts on a thread with existing prior turns.
// Returns "" on fresh threads (0 prior completed messages/turns).
func (e *Engine) buildProviderHandoffPreamble(
	ctx context.Context,
	thread protocol.Thread,
	newProviderID, excludeRunID, excludeUserMsgID, excludeAssistantMsgID string,
) string {
	runs, err := e.store.ListRuns(ctx, thread.ID)
	if err != nil {
		runs = nil
	}
	msgs, err := e.loadAllThreadMessages(ctx, thread.ID, maxHandoffHistoryMessages)
	if err != nil {
		return ""
	}
	turnItems, _ := e.store.ListTurnItems(ctx, thread.ID, "")
	turnDiffs, _ := e.store.ListTurnDiffs(ctx, thread.ID)
	if e.git != nil {
		stores := map[string]string{}
		if cps, err := e.store.ListCheckpoints(ctx, thread.ID); err == nil {
			for _, cp := range cps {
				stores[cp.ID] = cp.StorePath
			}
		}
		for i, t := range turnDiffs {
			turnDiffs[i].ChangedPaths = e.git.ChangedPaths(ctx, thread.WorktreePath, stores[t.CheckpointID], t.ChangedPaths)
		}
	}

	return BuildContextHandoff(HandoffInput{
		Thread:                thread,
		NewProviderID:         newProviderID,
		ExcludeRunID:          excludeRunID,
		ExcludeUserMessageID:  excludeUserMsgID,
		ExcludeAssistantMsgID: excludeAssistantMsgID,
		Runs:                  runs,
		Messages:              msgs,
		TurnItems:             turnItems,
		TurnDiffs:             turnDiffs,
	}, e.getHandoffConfig())
}

func (e *Engine) loadAllThreadMessages(ctx context.Context, threadID string, maxMessages int) ([]protocol.Message, error) {
	if maxMessages <= 0 {
		maxMessages = maxHandoffHistoryMessages
	}
	var chunks [][]protocol.Message
	beforeID := ""
	total := 0
	for total < maxMessages {
		pageLimit := 250
		if rem := maxMessages - total; rem < pageLimit {
			pageLimit = rem
		}
		res, err := e.store.ListMessages(ctx, protocol.MessageListParams{
			ThreadID: threadID,
			BeforeID: beforeID,
			Limit:    pageLimit,
		})
		if err != nil {
			return nil, err
		}
		if len(res.Messages) == 0 {
			break
		}
		chunks = append(chunks, res.Messages)
		total += len(res.Messages)
		if !res.HasMore {
			break
		}
		beforeID = res.Messages[0].ID
		if beforeID == "" {
			break
		}
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	// chunks are newest-page-first; reverse pages to preserve chronological ASC order.
	out := make([]protocol.Message, 0, total)
	for i := len(chunks) - 1; i >= 0; i-- {
		out = append(out, chunks[i]...)
	}
	return out, nil
}

type handoffTurn struct {
	Index      int
	RunID      string
	ProviderID string
	ModelID    string
	Status     protocol.RunStatus
	Messages   []protocol.Message
	Items      []protocol.TurnItem
	Diffs      []protocol.TurnDiff
	Touched    []string
}

type omittedTracker struct {
	seen map[string]struct{}
	list []OmittedItemRef
}

func newOmittedTracker() *omittedTracker {
	return &omittedTracker{seen: make(map[string]struct{})}
}

func (t *omittedTracker) add(ref OmittedItemRef) {
	id := strings.TrimSpace(ref.ItemID)
	if id == "" {
		return
	}
	if _, ok := t.seen[id]; ok {
		return
	}
	ref.ItemID = id
	t.seen[id] = struct{}{}
	t.list = append(t.list, ref)
}

// BuildContextHandoff synthesizes a bounded "Context handoff (full_thread_summary)"
// preamble for a cold provider session on a thread with prior completed turns.
// Returns "" when there are no prior completed turns/messages.
func BuildContextHandoff(input HandoffInput, cfg HandoffConfig) string {
	cfg = cfg.normalized()
	turns, prevProviders := collectHandoffTurns(input)
	if len(turns) == 0 || !hasCompletedPriorTurn(turns, input.NewProviderID) {
		return ""
	}

	header := buildHandoffHeader(input.Thread, prevProviders, input.NewProviderID, len(turns))
	budget := cfg.CharBudget
	headerLen := utf8.RuneCountInString(header)
	if headerLen >= budget {
		return truncateRunes(header, budget)
	}

	recentCount := cfg.RecentTurns
	if recentCount > len(turns) {
		recentCount = len(turns)
	}
	split := len(turns) - recentCount
	earlierTurns := turns[:split]
	recentTurns := turns[split:]

	tracker := newOmittedTracker()

	remaining := budget - headerLen - 2 // account for "\n\n"
	if remaining <= 0 {
		return header
	}

	// Reserve room for omitted/truncated item index when needed.
	omittedReserve := remaining * 3 / 10
	if omittedReserve < 480 && remaining > 960 {
		omittedReserve = 480
	}
	if omittedReserve > 2800 {
		omittedReserve = 2800
	}
	bodyBudget := remaining - omittedReserve
	if bodyBudget < 200 {
		bodyBudget = remaining * 2 / 3
	}

	var earlierSection string
	earlierBudget := 0
	if len(earlierTurns) > 0 {
		earlierBudget = bodyBudget * 32 / 100
		if earlierBudget < 260 && bodyBudget > 520 {
			earlierBudget = 260
		}
		earlierSection = renderEarlierTurnsSection(earlierTurns, earlierBudget, tracker)
	}

	usedByEarlier := 0
	if earlierSection != "" {
		usedByEarlier = utf8.RuneCountInString(earlierSection) + 2
	}
	recentBudget := bodyBudget - usedByEarlier
	if recentBudget < 120 {
		recentBudget = maxInt(remaining-usedByEarlier-240, 120)
	}

	recentSection := renderRecentTurnsSection(recentTurns, recentBudget, cfg.MaxToolInlineChars, tracker)

	// Recompute exact remaining space for the omitted items index (so unused
	// body budget can also be used by the omitted index if needed).
	used := headerLen
	if earlierSection != "" {
		used += 2 + utf8.RuneCountInString(earlierSection)
	}
	if recentSection != "" {
		used += 2 + utf8.RuneCountInString(recentSection)
	}

	var omittedSection string
	if len(tracker.list) > 0 {
		omittedBudget := budget - used - 2
		if omittedBudget > 80 {
			omittedSection = renderOmittedItemsSection(tracker.list, omittedBudget)
		}
	}

	parts := []string{header}
	if earlierSection != "" {
		parts = append(parts, earlierSection)
	}
	if recentSection != "" {
		parts = append(parts, recentSection)
	}
	if omittedSection != "" {
		parts = append(parts, omittedSection)
	}

	out := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(out) > budget {
		out = truncateRunes(out, budget)
	}
	return out
}

func collectHandoffTurns(input HandoffInput) ([]handoffTurn, []string) {
	runByID := make(map[string]protocol.Run, len(input.Runs))
	var prevProviders []string
	seenProv := make(map[string]struct{})
	for _, r := range input.Runs {
		if r.ID == input.ExcludeRunID {
			continue
		}
		runByID[r.ID] = r
		if pid := strings.TrimSpace(r.ProviderID); pid != "" {
			if _, ok := seenProv[pid]; !ok {
				seenProv[pid] = struct{}{}
				prevProviders = append(prevProviders, pid)
			}
		}
	}
	if len(prevProviders) == 0 {
		if pid := strings.TrimSpace(input.Thread.ProviderID); pid != "" && pid != strings.TrimSpace(input.NewProviderID) {
			prevProviders = append(prevProviders, pid)
		}
	}

	var turns []handoffTurn
	turnByRun := make(map[string]int)
	turnByMsg := make(map[string]int)

	for _, m := range input.Messages {
		if m.ID == input.ExcludeUserMessageID || m.ID == input.ExcludeAssistantMsgID {
			continue
		}
		if input.ExcludeRunID != "" && m.RunID == input.ExcludeRunID {
			continue
		}
		if m.Status == "streaming" || protocol.IsCompactionNote(m) || protocol.IsNotice(m) {
			continue
		}
		if strings.TrimSpace(m.Text) == "" && len(m.Attachments) == 0 {
			continue
		}

		var idx int
		if m.RunID != "" {
			if existingIdx, ok := turnByRun[m.RunID]; ok {
				idx = existingIdx
			} else {
				t := handoffTurn{RunID: m.RunID}
				if r, ok := runByID[m.RunID]; ok {
					t.ProviderID = r.ProviderID
					t.ModelID = r.ModelID
					t.Status = r.Status
				}
				idx = len(turns)
				turns = append(turns, t)
				turnByRun[m.RunID] = idx
			}
		} else {
			// Group messages without a RunID (e.g. imported/moved history) into logical turns.
			needNew := len(turns) == 0 || m.Role == protocol.RoleUser
			if !needNew && m.Role == protocol.RoleAssistant {
				last := turns[len(turns)-1]
				for _, lm := range last.Messages {
					if lm.Role == protocol.RoleAssistant {
						needNew = true
						break
					}
				}
			}
			if needNew {
				turns = append(turns, handoffTurn{})
			}
			idx = len(turns) - 1
		}

		turns[idx].Messages = append(turns[idx].Messages, m)
		if m.ID != "" {
			turnByMsg[m.ID] = idx
		}
	}

	// Attach TurnItems to their respective turns.
	for _, it := range input.TurnItems {
		if it.Kind == protocol.TurnItemSubagentText || it.Kind == protocol.TurnItemSubagentThought {
			continue // The agent didn't read it either.
		}
		if input.ExcludeRunID != "" && it.RunID == input.ExcludeRunID {
			continue
		}
		idx := -1
		if it.RunID != "" {
			if found, ok := turnByRun[it.RunID]; ok {
				idx = found
			}
		}
		if idx < 0 && it.MessageID != "" {
			if found, ok := turnByMsg[it.MessageID]; ok {
				idx = found
			}
		}
		if idx < 0 && len(turns) > 0 {
			// Attach orphan notification/tool items to the latest prior turn.
			idx = len(turns) - 1
		}
		if idx >= 0 {
			turns[idx].Items = append(turns[idx].Items, it)
		}
	}

	// Attach TurnDiffs to their respective turns.
	for _, td := range input.TurnDiffs {
		if input.ExcludeRunID != "" && td.RunID == input.ExcludeRunID {
			continue
		}
		idx := -1
		if td.RunID != "" {
			if found, ok := turnByRun[td.RunID]; ok {
				idx = found
			}
		}
		if idx < 0 && td.TurnIndex > 0 && td.TurnIndex <= len(turns) {
			idx = td.TurnIndex - 1
		}
		if idx >= 0 {
			turns[idx].Diffs = append(turns[idx].Diffs, td)
		}
	}

	// Assign 1-based indices and deduplicated touched file lists.
	for i := range turns {
		turns[i].Index = i + 1
		var touched []string
		for _, td := range turns[i].Diffs {
			for _, p := range td.ChangedPaths {
				p = strings.TrimSpace(p)
				if p != "" && !slices.Contains(touched, p) {
					touched = append(touched, p)
				}
			}
		}
		for _, it := range turns[i].Items {
			for _, p := range it.TouchedPaths {
				p = strings.TrimSpace(p)
				if p != "" && !slices.Contains(touched, p) {
					touched = append(touched, p)
				}
			}
		}
		turns[i].Touched = touched
	}

	return turns, prevProviders
}

// hasCompletedPriorTurn reports whether turns contain at least one prior
// completed turn (a completed run, or a completed assistant/user turn without
// a failed/aborted run status). Failed/crashed-only runs with zero completed
// turns on the same provider do not trigger a provider-switch handoff.
func hasCompletedPriorTurn(turns []handoffTurn, newProviderID string) bool {
	newProv := strings.TrimSpace(newProviderID)
	for _, t := range turns {
		if t.Status == protocol.RunStatusCompleted {
			return true
		}
		// Seeded or imported messages without a Run row count when at least one
		// complete message exists.
		if t.RunID == "" {
			for _, m := range t.Messages {
				if m.Status == "" || m.Status == "complete" {
					return true
				}
			}
		}
		// Switching away from a different provider that produced a non-empty
		// assistant reply also merits handoff even if the prior run ended with
		// a non-completed status.
		if t.ProviderID != "" && newProv != "" && !strings.EqualFold(t.ProviderID, newProv) {
			for _, m := range t.Messages {
				if m.Role == protocol.RoleAssistant && strings.TrimSpace(m.Text) != "" {
					return true
				}
			}
		}
	}
	return false
}

func buildHandoffHeader(thread protocol.Thread, prevProviders []string, newProviderID string, priorTurns int) string {
	var b strings.Builder
	b.WriteString("# Context handoff (full_thread_summary)\n")
	prevLabel := "unknown"
	if len(prevProviders) > 0 {
		prevLabel = strings.Join(prevProviders, ", ")
	}
	fmt.Fprintf(&b, "- Previous provider(s): %s\n", prevLabel)
	fmt.Fprintf(&b, "- New provider: %s\n", firstNonEmpty(strings.TrimSpace(newProviderID), "unknown"))
	title := firstNonEmpty(strings.TrimSpace(thread.Title), strings.TrimSpace(thread.Code), thread.ID)
	if thread.ID != "" && title != thread.ID {
		fmt.Fprintf(&b, "- Thread: %s (%s)\n", title, thread.ID)
	} else if title != "" {
		fmt.Fprintf(&b, "- Thread: %s\n", title)
	}
	if branch := strings.TrimSpace(thread.Branch); branch != "" {
		fmt.Fprintf(&b, "- Branch: %s\n", branch)
	}
	if wt := strings.TrimSpace(thread.WorktreePath); wt != "" {
		fmt.Fprintf(&b, "- Worktree: %s\n", wt)
	}
	fmt.Fprintf(&b, "- Prior turns: %d", priorTurns)
	return b.String()
}

func renderEarlierTurnsSection(earlier []handoffTurn, budget int, tracker *omittedTracker) string {
	if len(earlier) == 0 || budget <= 0 {
		return ""
	}
	heading := "## Earlier turns summary"
	entries := make([]string, len(earlier))
	for i, t := range earlier {
		entries[i] = formatCompactEarlierTurn(t, tracker)
	}

	// Keep as many earlier turn summaries as fit in budget (prioritizing newer
	// earlier turns while recording omitted older turn messages/items).
	used := utf8.RuneCountInString(heading)
	kept := make([]string, 0, len(entries))
	omittedCount := 0
	for i := len(entries) - 1; i >= 0; i-- {
		line := entries[i]
		need := 1 + utf8.RuneCountInString(line)
		if used+need > budget {
			omittedCount += i + 1
			for j := 0; j <= i; j++ {
				recordWholeTurnOmitted(earlier[j], tracker)
			}
			break
		}
		kept = append(kept, line)
		used += need
	}
	slices.Reverse(kept)

	var b strings.Builder
	b.WriteString(heading)
	if omittedCount > 0 {
		fmt.Fprintf(&b, "\n- (%d oldest turn(s) omitted from summary; see omitted itemIds below)", omittedCount)
	}
	for _, line := range kept {
		b.WriteByte('\n')
		b.WriteString(line)
	}
	return b.String()
}

func formatCompactEarlierTurn(t handoffTurn, tracker *omittedTracker) string {
	var parts []string
	label := fmt.Sprintf("Turn %d", t.Index)
	if t.ProviderID != "" {
		label = fmt.Sprintf("Turn %d (%s)", t.Index, t.ProviderID)
	}

	var userText, assistText string
	var userID, assistID string
	var userChars, assistChars int
	for _, m := range t.Messages {
		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			continue
		}
		switch m.Role {
		case protocol.RoleUser:
			if userText == "" {
				userText = txt
				userID = m.ID
				userChars = utf8.RuneCountInString(txt)
			} else {
				tracker.add(OmittedItemRef{
					ItemID:    m.ID,
					Kind:      "user_message",
					TurnIndex: t.Index,
					Label:     truncateRunes(oneLine(txt), 60),
					Chars:     utf8.RuneCountInString(txt),
				})
			}
		case protocol.RoleAssistant:
			if assistText == "" {
				assistText = txt
				assistID = m.ID
				assistChars = utf8.RuneCountInString(txt)
			} else {
				tracker.add(OmittedItemRef{
					ItemID:    m.ID,
					Kind:      "assistant_message",
					TurnIndex: t.Index,
					Label:     truncateRunes(oneLine(txt), 60),
					Chars:     utf8.RuneCountInString(txt),
				})
			}
		}
	}

	if userText != "" {
		short := truncateRunes(oneLine(userText), defaultHandoffMaxEarlierUserChars)
		if userChars > defaultHandoffMaxEarlierUserChars {
			tracker.add(OmittedItemRef{
				ItemID:    userID,
				Kind:      "user_message",
				TurnIndex: t.Index,
				Label:     truncateRunes(oneLine(userText), 60),
				Chars:     userChars,
			})
		}
		parts = append(parts, "User: "+short)
	}
	if assistText != "" {
		short := truncateRunes(oneLine(assistText), defaultHandoffMaxEarlierAssistChars)
		if assistChars > defaultHandoffMaxEarlierAssistChars {
			tracker.add(OmittedItemRef{
				ItemID:    assistID,
				Kind:      "assistant_message",
				TurnIndex: t.Index,
				Label:     truncateRunes(oneLine(assistText), 60),
				Chars:     assistChars,
			})
		}
		parts = append(parts, "Assistant: "+short)
	}

	if diffDesc := formatTurnFilesAndDiff(t); diffDesc != "" {
		parts = append(parts, diffDesc)
	}

	// Record earlier turn tool items that have output so they remain inspectable.
	for _, it := range t.Items {
		origChars := turnItemOutputChars(it)
		if origChars > 0 {
			tracker.add(OmittedItemRef{
				ItemID:    it.ID,
				Kind:      string(it.Kind),
				TurnIndex: t.Index,
				Label:     firstNonEmpty(strings.TrimSpace(it.Title), strings.TrimSpace(it.ToolName), string(it.Kind)),
				Chars:     origChars,
			})
		}
	}

	if len(parts) == 0 {
		return fmt.Sprintf("- %s: (no text)", label)
	}
	return fmt.Sprintf("- %s: %s", label, strings.Join(parts, " | "))
}

func renderRecentTurnsSection(recent []handoffTurn, budget, maxToolInlineChars int, tracker *omittedTracker) string {
	if len(recent) == 0 || budget <= 0 {
		return ""
	}
	heading := "## Recent turns (intact)"
	rem := budget - utf8.RuneCountInString(heading)
	if rem <= 40 {
		for _, t := range recent {
			recordWholeTurnOmitted(t, tracker)
		}
		return ""
	}

	// Render from newest turn backwards so the most recent turns retain maximum
	// fidelity when the char budget is tight, while reserving fair headroom for
	// older recent turns so a single giant message doesn't starve short adjacent
	// recent turns.
	blocks := make([]string, len(recent))
	for i := len(recent) - 1; i >= 0; i-- {
		t := recent[i]
		turnBudget := rem - 2
		if i > 0 {
			// Estimate how much room the remaining older recent turns actually
			// need (capped at a fair share) so concise recent turns stay intact.
			olderNeed := 0
			for j := 0; j < i; j++ {
				olderNeed += estimateTurnChars(recent[j])
			}
			reserveOlder := minInt(olderNeed, rem*i/(i+1))
			if reserveOlder > rem-320 {
				reserveOlder = maxInt(rem-320, 0)
			}
			if turnBudget-reserveOlder >= 240 {
				turnBudget -= reserveOlder
			}
		}
		if turnBudget <= 60 {
			recordWholeTurnOmitted(t, tracker)
			continue
		}
		block := formatRecentTurn(t, turnBudget, maxToolInlineChars, tracker)
		if block == "" {
			continue
		}
		blocks[i] = block
		rem -= 2 + utf8.RuneCountInString(block)
	}

	var b strings.Builder
	b.WriteString(heading)
	wrote := false
	for _, blk := range blocks {
		if blk == "" {
			continue
		}
		b.WriteString("\n\n")
		b.WriteString(blk)
		wrote = true
	}
	if !wrote {
		return ""
	}
	return b.String()
}

func formatRecentTurn(t handoffTurn, budget, maxToolInlineChars int, tracker *omittedTracker) string {
	var b strings.Builder
	headerLine := fmt.Sprintf("### Turn %d", t.Index)
	if t.ProviderID != "" {
		headerLine = fmt.Sprintf("### Turn %d (%s)", t.Index, t.ProviderID)
	}
	b.WriteString(headerLine)
	bodyWritten := false

	// Track per-turn remaining rune budget, keeping modest headroom for tool
	// activity summaries when a single message is oversized.
	rem := budget - utf8.RuneCountInString(b.String())
	toolReserve := 0
	if len(t.Items) > 0 {
		toolReserve = len(t.Items) * 100
		if toolReserve > 300 {
			toolReserve = 300
		}
		if toolReserve > rem/4 {
			toolReserve = rem / 4
		}
	}

	// Allocate remaining budget fairly across messages in this turn when a
	// single message is huge, so both User and Assistant survive in the turn.
	msgCount := len(t.Messages)
	for idx, m := range t.Messages {
		roleLabel := "System"
		itemKind := "system_message"
		switch m.Role {
		case protocol.RoleUser:
			roleLabel = "User"
			itemKind = "user_message"
		case protocol.RoleAssistant:
			roleLabel = "Assistant"
			itemKind = "assistant_message"
		}

		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			continue
		}
		origChars := utf8.RuneCountInString(txt)
		prefix := fmt.Sprintf("\n**%s**: ", roleLabel)
		prefixLen := utf8.RuneCountInString(prefix)

		// Reserve a fair slice for any remaining messages in this same turn.
		remainingMsgs := msgCount - idx - 1
		avail := rem - toolReserve - prefixLen
		if avail < 60 {
			avail = rem - prefixLen
		}
		if remainingMsgs > 0 && avail > 400 {
			fairShare := avail / (remainingMsgs + 1)
			if fairShare < 300 {
				fairShare = 300
			}
			// Only cap at fairShare if this message is actually bigger than it
			// AND would starve later messages.
			if origChars > fairShare && origChars > avail-240 {
				avail = fairShare
			}
		}

		if avail < 60 {
			tracker.add(OmittedItemRef{
				ItemID:    m.ID,
				Kind:      itemKind,
				TurnIndex: t.Index,
				Label:     truncateRunes(oneLine(txt), 60),
				Chars:     origChars,
			})
			note := fmt.Sprintf("%s[omitted %d chars; itemId=%s]", prefix, origChars, m.ID)
			if utf8.RuneCountInString(note) <= rem {
				b.WriteString(note)
				rem -= utf8.RuneCountInString(note)
			}
			continue
		}

		if origChars <= avail {
			b.WriteString(prefix)
			b.WriteString(txt)
			rem -= prefixLen + origChars
			bodyWritten = true
			continue
		}

		// Truncate this oversized message cleanly and record its itemId.
		suffix := fmt.Sprintf("… [truncated %d->%d chars; itemId=%s]", origChars, avail, m.ID)
		keepChars := avail - utf8.RuneCountInString(suffix)
		if keepChars < 32 {
			keepChars = 32
		}
		clipped := truncateRunes(txt, keepChars)
		line := fmt.Sprintf("%s%s [truncated; total %d chars, itemId=%s]", prefix, clipped, origChars, m.ID)
		b.WriteString(line)
		rem -= utf8.RuneCountInString(line)
		bodyWritten = true
		tracker.add(OmittedItemRef{
			ItemID:    m.ID,
			Kind:      itemKind,
			TurnIndex: t.Index,
			Label:     truncateRunes(oneLine(txt), 60),
			Chars:     origChars,
		})
	}

	if diffDesc := formatTurnFilesAndDiff(t); diffDesc != "" {
		line := "\n- " + diffDesc
		if utf8.RuneCountInString(line) <= rem {
			b.WriteString(line)
			rem -= utf8.RuneCountInString(line)
		}
	}

	for _, it := range t.Items {
		title := firstNonEmpty(strings.TrimSpace(it.Title), strings.TrimSpace(it.ToolName), string(it.Kind))
		origChars := turnItemOutputChars(it)
		preview := strings.TrimSpace(it.OutputPreview)

		var lineBuilder strings.Builder
		fmt.Fprintf(&lineBuilder, "\n- Tool [%s] %s", it.Kind, title)
		if it.Error != "" {
			fmt.Fprintf(&lineBuilder, " (error: %s)", truncateRunes(oneLine(it.Error), 140))
		}
		if len(it.TouchedPaths) > 0 {
			fmt.Fprintf(&lineBuilder, " [files: %s]", strings.Join(it.TouchedPaths, ", "))
		}

		truncatedTool := false
		if preview != "" {
			inlineCap := maxToolInlineChars
			if rem-utf8.RuneCountInString(lineBuilder.String())-32 < inlineCap {
				inlineCap = rem - utf8.RuneCountInString(lineBuilder.String()) - 32
			}
			previewRunes := utf8.RuneCountInString(preview)
			if inlineCap >= 48 {
				if previewRunes > inlineCap || int64(len(preview)) < it.JournalLength {
					fmt.Fprintf(&lineBuilder, ": %s [itemId=%s, %d chars]", truncateRunes(oneLine(preview), inlineCap), it.ID, origChars)
					truncatedTool = true
				} else {
					fmt.Fprintf(&lineBuilder, ": %s", oneLine(preview))
				}
			} else {
				truncatedTool = true
			}
		} else if origChars > 0 {
			truncatedTool = true
		}

		if truncatedTool {
			tracker.add(OmittedItemRef{
				ItemID:    it.ID,
				Kind:      string(it.Kind),
				TurnIndex: t.Index,
				Label:     title,
				Chars:     origChars,
			})
		}

		line := lineBuilder.String()
		if utf8.RuneCountInString(line) <= rem {
			b.WriteString(line)
			rem -= utf8.RuneCountInString(line)
			bodyWritten = true
		} else if origChars > 0 {
			tracker.add(OmittedItemRef{
				ItemID:    it.ID,
				Kind:      string(it.Kind),
				TurnIndex: t.Index,
				Label:     title,
				Chars:     origChars,
			})
		}
	}

	if !bodyWritten {
		return ""
	}
	return b.String()
}

func renderOmittedItemsSection(items []OmittedItemRef, budget int) string {
	if len(items) == 0 || budget <= 0 {
		return ""
	}
	header := "## Omitted or truncated items\nSome earlier messages or large outputs were shortened to fit the handoff budget. Inspect any omitted item on demand via `thread_read_item(itemId, textOffset)`."
	headerLen := utf8.RuneCountInString(header)
	if headerLen > budget {
		return truncateRunes(header, budget)
	}

	// Prioritize newer turns and larger omitted items when budget is tight so
	// the highest-signal items are never dropped from the index.
	ordered := append([]OmittedItemRef(nil), items...)
	slices.SortStableFunc(ordered, func(a, b OmittedItemRef) int {
		if a.TurnIndex != b.TurnIndex {
			return b.TurnIndex - a.TurnIndex
		}
		if a.Chars != b.Chars {
			return b.Chars - a.Chars
		}
		return 0
	})

	var b strings.Builder
	b.WriteString(header)
	used := headerLen
	hidden := 0
	for i, ref := range ordered {
		label := truncateRunes(oneLine(ref.Label), 40)
		var line string
		if label != "" {
			line = fmt.Sprintf("\n- `itemId=%s` (%s, turn %d, %d chars): %s", ref.ItemID, ref.Kind, ref.TurnIndex, ref.Chars, label)
		} else {
			line = fmt.Sprintf("\n- `itemId=%s` (%s, turn %d, %d chars)", ref.ItemID, ref.Kind, ref.TurnIndex, ref.Chars)
		}
		lineLen := utf8.RuneCountInString(line)
		// Reserve a few chars for "+N more" if there are subsequent entries.
		reserveTail := 0
		if i < len(ordered)-1 {
			reserveTail = 36
		}
		if used+lineLen+reserveTail > budget {
			hidden = len(ordered) - i
			break
		}
		b.WriteString(line)
		used += lineLen
	}
	if hidden > 0 {
		tail := fmt.Sprintf("\n- ... and %d more omitted item(s)", hidden)
		if used+utf8.RuneCountInString(tail) <= budget {
			b.WriteString(tail)
		}
	}
	return b.String()
}

func recordWholeTurnOmitted(t handoffTurn, tracker *omittedTracker) {
	for _, m := range t.Messages {
		txt := strings.TrimSpace(m.Text)
		if txt == "" {
			continue
		}
		kind := string(m.Role) + "_message"
		tracker.add(OmittedItemRef{
			ItemID:    m.ID,
			Kind:      kind,
			TurnIndex: t.Index,
			Label:     truncateRunes(oneLine(txt), 60),
			Chars:     utf8.RuneCountInString(txt),
		})
	}
	for _, it := range t.Items {
		if origChars := turnItemOutputChars(it); origChars > 0 {
			tracker.add(OmittedItemRef{
				ItemID:    it.ID,
				Kind:      string(it.Kind),
				TurnIndex: t.Index,
				Label:     firstNonEmpty(strings.TrimSpace(it.Title), strings.TrimSpace(it.ToolName), string(it.Kind)),
				Chars:     origChars,
			})
		}
	}
}

func formatTurnFilesAndDiff(t handoffTurn) string {
	var add, del int
	for _, td := range t.Diffs {
		add += td.Stats.Additions
		del += td.Stats.Deletions
	}
	if len(t.Touched) == 0 && add == 0 && del == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Touched files: ")
	if len(t.Touched) > 0 {
		shown := t.Touched
		extra := 0
		if len(shown) > 8 {
			extra = len(shown) - 8
			shown = shown[:8]
		}
		b.WriteString(strings.Join(shown, ", "))
		if extra > 0 {
			fmt.Fprintf(&b, " (+%d more)", extra)
		}
	} else {
		b.WriteString("(diff)")
	}
	if add > 0 || del > 0 {
		fmt.Fprintf(&b, " (+%d/-%d)", add, del)
	}
	return b.String()
}

func turnItemOutputChars(it protocol.TurnItem) int {
	previewChars := utf8.RuneCountInString(it.OutputPreview)
	if int(it.JournalLength) > previewChars {
		return int(it.JournalLength)
	}
	return previewChars
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func estimateTurnChars(t handoffTurn) int {
	n := 40
	for _, m := range t.Messages {
		n += 20 + utf8.RuneCountInString(strings.TrimSpace(m.Text))
	}
	for _, it := range t.Items {
		n += 60 + minInt(utf8.RuneCountInString(strings.TrimSpace(it.OutputPreview)), 200)
	}
	return n
}
