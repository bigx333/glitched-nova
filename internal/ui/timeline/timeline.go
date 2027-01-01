// Package timeline arranges the messages and the work of a thread into the rows
// of its chat. The desktop and the phone draw the rows their own way.
package timeline

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/toolview"
	"glitched-nova/internal/visual"
)

// SummaryTitle names the KindSummaryCard of m, which shows its SummaryDetail once
// opened.
func SummaryTitle(m protocol.Message) string {
	if protocol.IsCompactionNote(m) || protocol.IsNotice(m) {
		title, _, _ := strings.Cut(m.Text, "\n")
		return title
	}
	// The hub writes this one as a thread moves to another machine.
	if strings.HasPrefix(m.Text, "## Thread Handoff Context") {
		return "Moved from another machine"
	}
	return protocol.Compacted
}

// BootstrapText is what the KindCaptainBootstrap of m has to open, or "".
func BootstrapText(m protocol.Message) string {
	if text := strings.TrimSpace(m.Text); text != "" {
		return text
	}
	for _, pt := range m.Parts {
		if text := strings.TrimSpace(pt.Text); text != "" {
			return text
		}
	}
	return ""
}

// SummaryDetail is what the KindSummaryCard of m has to open, or "".
func SummaryDetail(m protocol.Message) string {
	if protocol.IsCompactionNote(m) || protocol.IsNotice(m) {
		_, detail, _ := strings.Cut(m.Text, "\n")
		return strings.TrimSpace(detail)
	}
	return m.Text
}

// compacts reports whether the agent of th compacts its conversation right now.
func compacts(msgs []protocol.Message, th *protocol.Thread) bool {
	return slices.ContainsFunc(msgs, func(m protocol.Message) bool {
		return m.Status == "streaming" && protocol.IsCompactionNote(m) && (th.ActiveRunID == "" || m.RunID == th.ActiveRunID)
	})
}

// Kind says what an Entry shows.
type Kind uint8

const (
	KindUserMessage Kind = iota
	KindCaptainBootstrap
	KindAgentMessage
	KindActivityCluster
	KindNotificationCard
	KindVisual
	KindEarlier // the button that loads the messages before the first one here
	KindImageGallery
	KindVisualError
	KindDiffCard
	KindWaitingMarker
	KindBackgroundMarker // the agent waits for its work in the background
	KindNeedsYouMarker   // the agent waits for the user
	KindSummaryCard
	KindErrorRow
	KindSetupProgress
	KindReplyActions
	KindPlan    // Items has the ID of the call that handed it in
	KindAnswers // of the user to questions of the agent
	KindThinking
	KindTurn  // a finished turn: Title says how long it took, Items are its calls
	KindCount // how many there are
)

// Entry is one row of a chat.
type Entry struct {
	Key        string
	Kind       Kind
	MessageIdx int // index into st.ActiveMessages[threadID], or -1
	Earlier    []protocol.EarlierItems
	Items      []protocol.TurnItem // for KindActivityCluster / KindDiffCard / KindWaitingMarker / visuals
	Visual     state.VisualTurnData
	Visuals    []state.VisualTurnData
	DiffPaths  []string
	Title      string
	Detail     string
	Part       Part   // of a KindAgentMessage or a KindThinking
	Turn       string // Key of the KindTurn that it shows with, or ""; see Rows
	closed     bool   // It shows while that is closed, not while it is open.
}

// Build merges messages, turn items (clustered + diff cards + waiting
// subagents), compaction summaries, and error rows into a deterministic virtual list.
func Build(st *state.AppState, threadID string, th *protocol.Thread) []Entry {
	msgs := st.MessagesFor(threadID)
	items := st.TurnItemsFor(threadID)
	parsedVisuals, suppressedRetries := analyzeVisualTurnItems(st, items)
	items = ownItems(st, threadID, items, func(it protocol.TurnItem) bool {
		vis, ok := parsedVisuals[turnItemSuppressKey(it)]
		return ok && !vis.Failed
	})

	// Index turn items by MessageID and RunID so tool clusters attach next to their turn.
	byMsg := make(map[string][]protocol.TurnItem)
	byRun := make(map[string][]protocol.TurnItem)
	// unlinkedItems have no message here to go with, and go to their place in
	// time (e.g. a crew notification queued while the thread was busy, or a
	// call whose message isn't loaded). liveItems belong at the end: they run,
	// or their run has no message here yet.
	var unlinkedItems, liveItems []protocol.TurnItem

	msgIDSet := make(map[string]bool, len(msgs))
	runLastMsg := make(map[string]string)
	var oldestMsg time.Time
	for _, m := range msgs {
		msgIDSet[m.ID] = true
		if oldestMsg.IsZero() || m.CreatedAt.Before(oldestMsg) {
			oldestMsg = m.CreatedAt
		}
		if m.Role == protocol.RoleAssistant && m.RunID != "" {
			runLastMsg[m.RunID] = m.ID
		}
	}

	for _, it := range items {
		_, answers := it.AskedCall()
		if msgIDSet[protocol.AnswerMessageOf(it.ID)] {
			continue
		}
		switch {
		case it.MessageID != "" && msgIDSet[it.MessageID]:
			byMsg[it.MessageID] = append(byMsg[it.MessageID], it)
		case (answers || it.Kind == protocol.TurnItemKindNotification) && it.MessageID == "" && it.RunID != "" && runLastMsg[it.RunID] != "":
			// A card steered into a run sits where it arrived; the hub starts
			// a new assistant message for any output after it.
			unlinkedItems = append(unlinkedItems, it)
		case it.RunID != "" && runLastMsg[it.RunID] != "" && (it.MessageID == "" || it.CreatedAt.IsZero()):
			byRun[runLastMsg[it.RunID]] = append(byRun[runLastMsg[it.RunID]], it)
		case it.MessageID == "" && it.RunID == "":
			unlinkedItems = append(unlinkedItems, it)
		case it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning,
			th != nil && th.ActiveRunID != "" && it.RunID == th.ActiveRunID && runLastMsg[it.RunID] == "":
			liveItems = append(liveItems, it)
		case !it.CreatedAt.Before(oldestMsg):
			unlinkedItems = append(unlinkedItems, it)
		}
		// Others are from before the messages here, and show once those are loaded.
	}

	entries := make([]Entry, 0, len(msgs)+len(items)+2)

	appendItemsEntries := func(keySuffix string, group []protocol.TurnItem) {
		if len(group) == 0 {
			return
		}
		var clusterBuf []protocol.TurnItem
		var imageBuf []protocol.TurnItem
		var imageVisBuf []state.VisualTurnData
		clusterSeq := 0
		gallerySeq := 0
		flushCluster := func() {
			if len(clusterBuf) == 0 {
				return
			}
			key := "cluster-" + keySuffix
			if clusterSeq > 0 {
				key = fmt.Sprintf("cluster-%s-%d", keySuffix, clusterSeq)
			}
			if clusterBuf[0].ID != "" {
				key = "cluster-" + clusterBuf[0].ID
			}
			clusterSeq++
			entries = append(entries, Entry{
				Key:        key,
				Kind:       KindActivityCluster,
				MessageIdx: -1,
				Items:      clusterBuf,
			})
			clusterBuf = nil
		}
		flushImages := func() {
			if len(imageBuf) == 0 {
				return
			}
			key := "gallery-" + keySuffix
			if gallerySeq > 0 {
				key = fmt.Sprintf("gallery-%s-%d", keySuffix, gallerySeq)
			}
			if imageBuf[0].ID != "" {
				key = "gallery-" + imageBuf[0].ID
			}
			gallerySeq++
			entries = append(entries, Entry{
				Key:        key,
				Kind:       KindImageGallery,
				MessageIdx: -1,
				Items:      imageBuf,
				Visuals:    imageVisBuf,
			})
			imageBuf = nil
			imageVisBuf = nil
		}

		for idx, it := range group {
			if it.Kind == protocol.TurnItemKindNotification {
				flushCluster()
				flushImages()
				itemKey := it.ID
				if itemKey == "" {
					itemKey = fmt.Sprintf("%s-%d", keySuffix, idx)
				}
				entries = append(entries, Entry{
					Key:        "notif-" + itemKey,
					Kind:       KindNotificationCard,
					MessageIdx: -1,
					Items:      []protocol.TurnItem{it},
				})
				continue
			}
			if _, ok := it.PlanCall(); ok {
				flushCluster()
				flushImages()
				entries = append(entries, Entry{Key: "plan-" + it.ID, Kind: KindPlan, MessageIdx: -1, Items: []protocol.TurnItem{{ID: it.ID}}})
				continue
			}
			if _, ok := it.AskedCall(); ok {
				flushCluster()
				flushImages()
				entries = append(entries, Entry{Key: "answers-" + it.ID, Kind: KindAnswers, MessageIdx: -1, Items: []protocol.TurnItem{it}})
				continue
			}
			if len(parsedVisuals) > 0 {
				itemSuppressKey := turnItemSuppressKey(it)
				if vis, isVisual := parsedVisuals[itemSuppressKey]; isVisual {
					if suppressedRetries[itemSuppressKey] || isGroupRetrySuppressed(parsedVisuals, group, idx, vis) {
						continue
					}
					if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
						flushImages()
						clusterBuf = append(clusterBuf, it)
						continue
					}
					itemKey := it.ID
					if itemKey == "" {
						itemKey = fmt.Sprintf("%s-%d", keySuffix, idx)
					}
					if vis.Failed {
						flushCluster()
						flushImages()
						entries = append(entries, Entry{
							Key:        "viserr-" + itemKey,
							Kind:       KindVisualError,
							MessageIdx: -1,
							Items:      []protocol.TurnItem{it},
							Visual:     vis,
						})
						continue
					}
					if vis.VisualKind == visual.KindImage {
						flushCluster()
						imageBuf = append(imageBuf, it)
						imageVisBuf = append(imageVisBuf, vis)
						continue
					}
					flushCluster()
					flushImages()
					entries = append(entries, Entry{
						Key:        "visual-" + itemKey,
						Kind:       KindVisual,
						MessageIdx: -1,
						Items:      []protocol.TurnItem{it},
						Visual:     vis,
					})
					continue
				}
			}
			flushImages()
			clusterBuf = append(clusterBuf, it)
		}
		flushCluster()
		flushImages()

		// Emit WaitingMarker for active subagents.
		for _, it := range group {
			if it.Kind == protocol.TurnItemSubagent && (it.Phase == protocol.TurnPhaseRunning || it.Phase == protocol.TurnPhaseForming) {
				title := it.Title
				if title == "" {
					title = "Subagent running"
				}
				entries = append(entries, Entry{
					Key:        "wait-" + it.ID,
					Kind:       KindWaitingMarker,
					MessageIdx: -1,
					Items:      []protocol.TurnItem{it},
					Title:      title,
					Detail:     it.InputSummary,
				})
			}
		}
	}

	// A DiffCard lists the files that calls edited.
	appendDiffCard := func(keySuffix string, group []protocol.TurnItem) {
		var diffPaths []string
		for _, it := range group {
			if it.Kind == protocol.TurnItemFileEdit {
				for _, tp := range it.TouchedPaths {
					if tp != "" && !slices.Contains(diffPaths, tp) {
						diffPaths = append(diffPaths, tp)
					}
				}
				if len(it.TouchedPaths) == 0 && it.Title != "" {
					diffPaths = append(diffPaths, it.Title)
				}
			}
		}
		if len(diffPaths) > 0 {
			entries = append(entries, Entry{
				Key:        "diffcard-" + keySuffix,
				Kind:       KindDiffCard,
				MessageIdx: -1,
				DiffPaths:  diffPaths,
			})
		}
	}
	appendGroup := func(keySuffix string, group []protocol.TurnItem) {
		appendItemsEntries(keySuffix, group)
		appendDiffCard(keySuffix, group)
	}

	// Unlinked items go where they happened in time, not after every message,
	// so they don't pin themselves to the bottom of the chat. Items without a
	// timestamp keep the old place at the end.
	slices.SortStableFunc(unlinkedItems, func(a, b protocol.TurnItem) int { return compareTime(a.CreatedAt, b.CreatedAt) })
	nextOrphan := 0
	placeOrphansBefore := func(m protocol.Message) {
		start := nextOrphan
		for nextOrphan < len(unlinkedItems) && !unlinkedItems[nextOrphan].CreatedAt.IsZero() && unlinkedItems[nextOrphan].CreatedAt.Before(m.CreatedAt) {
			nextOrphan++
		}
		if nextOrphan > start {
			appendGroup("orphan-"+m.ID, unlinkedItems[start:nextOrphan])
		}
	}

	for i, m := range msgs {
		placeOrphansBefore(m)

		attached := append(slices.Clone(byMsg[m.ID]), byRun[m.ID]...)
		kind := MessageKind(m)
		if kind != KindAgentMessage {
			appendGroup(m.ID, attached)
		}

		switch kind {
		case KindErrorRow:
			entries = append(entries, Entry{
				Key:        "err-" + m.ID,
				Kind:       KindErrorRow,
				MessageIdx: i,
				Detail:     ErrorDetail(m),
			})
		case KindSummaryCard:
			if protocol.IsCompactionNote(m) && m.Status != "complete" {
				continue // The last row says so while it runs.
			}
			entries = append(entries, Entry{
				Key:        "summary-" + m.ID,
				Kind:       KindSummaryCard,
				MessageIdx: i,
				Title:      SummaryTitle(m),
				Detail:     SummaryDetail(m),
			})
		case KindCaptainBootstrap:
			entries = append(entries, Entry{
				Key:        "bootstrap-" + m.ID,
				Kind:       KindCaptainBootstrap,
				MessageIdx: i,
			})
		case KindUserMessage:
			entries = append(entries, Entry{
				Key:        "user-" + m.ID,
				Kind:       KindUserMessage,
				MessageIdx: i,
			})
		default:
			steps := stepsOf(m, attached)
			lastEdit := -1 // One card has all files, below the last edit.
			for n, step := range steps {
				if slices.ContainsFunc(step.calls, func(it protocol.TurnItem) bool { return it.Kind == protocol.TurnItemFileEdit }) {
					lastEdit = n
				}
			}
			first, ends := true, false
			for n, step := range steps {
				if step.calls != nil {
					appendItemsEntries(fmt.Sprintf("%s-%d", m.ID, n), step.calls)
					if n == lastEdit {
						appendDiffCard(m.ID, attached)
					}
					continue
				}
				e := Entry{Key: "agent-" + m.ID, Kind: KindAgentMessage, MessageIdx: i, Part: step.part}
				if step.thinking {
					e.Key, e.Kind = "thinking-"+m.ID, KindThinking
				}
				if step.part.From > 0 {
					e.Key += "-" + strconv.Itoa(step.part.From)
				}
				e.Part.First = first
				first = false
				if n == len(steps)-1 && !step.thinking {
					e.Part.End, ends = true, true
				}
				entries = append(entries, e)
			}
			if !ends && hasFoot(st, threadID, m) {
				entries = append(entries, Entry{Key: "end-" + m.ID, Kind: KindAgentMessage, MessageIdx: i, Part: Part{From: len(m.Text), First: first, End: true}})
			}
			// Inline DiffCard for explicit diff_ref content parts on assistant messages.
			var partDiffs []string
			for _, pt := range m.Parts {
				if pt.Type == "diff_ref" && pt.Path != "" {
					partDiffs = append(partDiffs, pt.Path)
				}
			}
			if len(partDiffs) > 0 {
				entries = append(entries, Entry{
					Key:        "partdiff-" + m.ID,
					Kind:       KindDiffCard,
					MessageIdx: i,
					DiffPaths:  partDiffs,
				})
			}
		}
	}

	if tail := slices.Concat(unlinkedItems[nextOrphan:], liveItems); len(tail) > 0 {
		// A call keeps its place when it finishes.
		slices.SortStableFunc(tail, func(a, b protocol.TurnItem) int {
			return cmp.Or(compareTime(a.CreatedAt, b.CreatedAt), cmp.Compare(a.Ordinal, b.Ordinal), cmp.Compare(a.ID, b.ID))
		})
		appendGroup("orphan", tail)
	}
	entries = dedupeVisualEntries(entries)
	for _, gap := range st.EarlierSteps[threadID] {
		entries = placeEarlier(entries, msgs, gap)
	}

	// Reply actions whose reply isn't loaded still show, at the end.
	if st != nil && len(st.UnattachedReplyActionsFor(threadID)) > 0 {
		entries = append(entries, Entry{
			Key:        "reply-actions-" + threadID,
			Kind:       KindReplyActions,
			MessageIdx: -1,
		})
	}

	// Render the live Setup Progress Card right below the initial prompt while
	// this thread or Captain is still provisioning its environment.
	if st != nil && st.PendingLaunch(threadID) != nil {
		entries = append(entries, Entry{
			Key:        "setup-progress-" + threadID,
			Kind:       KindSetupProgress,
			MessageIdx: -1,
		})
		return entries
	}

	// The last row says what the agent does, also while its reply streams in.
	if th == nil {
		return entries
	}
	switch {
	case st.WaitsForUser(th): // NeedsAttention alone doesn't stop an agent
		entries = append(entries, Entry{Key: "needs-you-" + threadID, Kind: KindNeedsYouMarker, MessageIdx: -1})
	case th.Status == protocol.ThreadStatusWorking, th.ActiveRunID != "":
		key, title := "wait-active-", state.WorkingTitle
		if compacts(msgs, th) {
			key, title = "wait-compact-", state.CompactingTitle
		} else if th.Retry != nil {
			key, title = "wait-retry-", RetryTitle(*th.Retry)
		} else if th.WaitsForUpdate {
			key, title = "wait-update-", "Waiting for the update of "+st.ProviderName(th.ProviderID)
		}
		entries = append(entries, Entry{
			Key:        key + threadID,
			Kind:       KindWaitingMarker,
			MessageIdx: -1,
			Title:      title,
		})
	case th.Status == protocol.ThreadStatusBackground || th.Status == protocol.ThreadStatusIdle && len(th.Background) > 0:
		entries = append(entries, Entry{Key: "background-" + threadID, Kind: KindBackgroundMarker, MessageIdx: -1})
	}

	return entries
}

// compareTime sorts a missing time last.
// Combine a prefix with its own cluster only when all the omitted calls
// were at that place. Otherwise give the run a separate disclosure, leaving
// the visible clusters, plans and child transcripts at their actual places.
func placeEarlier(entries []Entry, msgs []protocol.Message, gap protocol.EarlierItems) []Entry {
	at, lastAt := len(entries), -1
	has := func(e Entry, id string) bool {
		return slices.ContainsFunc(e.Items, func(it protocol.TurnItem) bool { return it.ID == id })
	}
	for i, e := range entries {
		if e.MessageIdx >= 0 && e.MessageIdx < len(msgs) && msgs[e.MessageIdx].ID == gap.MessageID {
			at = min(at, i)
		}
		if e.Kind != KindActivityCluster {
			continue
		}
		for _, it := range e.Items {
			if it.RunID != gap.RunID {
				continue
			}
			if it.MessageID == gap.MessageID {
				at = min(at, i)
			}
			if it.ID == gap.FirstID { // Only later ones are missing.
				lastAt = i
			}
			if it.ID != gap.BeforeItemID {
				continue
			}
			if inside := has(e, gap.FirstID); inside || !gap.Mixed && gap.SamePlace(it) {
				entries[i].Earlier = append(e.Earlier, gap)
				// If the first is here, the row that has it is named after it.
				if len(e.Earlier) == 0 && !slices.ContainsFunc(entries, func(e Entry) bool { return has(e, gap.FirstID) }) {
					entries[i].Key = "cluster-" + gap.FirstID
				}
				return entries
			}
			if lastAt >= 0 {
				at = i
			}
		}
	}
	return slices.Insert(entries, at, Entry{Key: "earlier-" + gap.FirstID, Kind: KindActivityCluster, MessageIdx: -1, Earlier: []protocol.EarlierItems{gap}})
}

func compareTime(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return 1
	case b.IsZero():
		return -1
	}
	return a.Compare(b)
}

// HasAnswer reports whether a message of the agent has something to read or
// open, and so gets the line that says which model wrote it and when. The hub
// saves the message, with its model, before the agent has written any of it.
// Reasoning alone, or tool calls, which have rows of their own, don't count.
func HasAnswer(st *state.AppState, threadID string, m protocol.Message) bool {
	return strings.TrimSpace(m.Text) != "" ||
		slices.ContainsFunc(m.Parts, NamesFile) ||
		len(st.ReplyActionsForMessage(threadID, m.ID)) > 0
}

// NamesFile reports whether a part of a message is a file, which shows as one
// to open.
func NamesFile(pt protocol.ContentPart) bool {
	switch pt.Type {
	case "drive_ref", "diff_ref", "mention":
		return true
	}
	return pt.Path != ""
}

// hasFoot reports whether something shows below the texts and calls of a message
// of the agent: files, buttons, or once it is written, by whom and when.
func hasFoot(st *state.AppState, threadID string, m protocol.Message) bool {
	return slices.ContainsFunc(m.Parts, NamesFile) || len(st.ReplyActionsForMessage(threadID, m.ID)) > 0 ||
		!Writes(st, threadID, m) && (m.Status == "aborted" || HasAnswer(st, threadID, m))
}

// MessageKind returns the kind of row that shows m.
func MessageKind(m protocol.Message) Kind {
	switch {
	case IsError(m):
		return KindErrorRow
	case isCompactionMessage(m):
		return KindSummaryCard
	case state.IsCaptainBootstrapMessage(m):
		return KindCaptainBootstrap
	case m.Role == protocol.RoleUser:
		return KindUserMessage
	}
	return KindAgentMessage
}

func isCompactionMessage(m protocol.Message) bool {
	if m.Role == protocol.RoleSystem {
		return true
	}
	for _, pt := range m.Parts {
		if pt.Type == protocol.PartCompact {
			return true
		}
	}
	return false
}

// IsError reports whether m says that its run failed.
func IsError(m protocol.Message) bool {
	if m.Status == "error" {
		return true
	}
	for _, pt := range m.Parts {
		if pt.Type == "error" {
			return true
		}
	}
	return false
}

// ErrorDetail returns what an error message says.
func ErrorDetail(m protocol.Message) string {
	if text := strings.TrimSpace(m.Text); text != "" {
		return text
	}
	for _, pt := range m.Parts {
		if pt.Type == "error" && strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	for _, pt := range m.Parts {
		if strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	return ""
}

// ClusterStats sums up the tool calls of an activity cluster.
type ClusterStats struct {
	Total, Running, Failed int
	Denied, Stopped        int // by the user
	Ms                     int64
	What                   string // "Read 3 files, ran 2 commands"
	Short                  string // What for a narrow line
}

// Stats sums up items.
func Stats(items []protocol.TurnItem, earlier ...protocol.EarlierItems) ClusterStats {
	var s ClusterStats
	for _, it := range items {
		s.Ms += it.DurationMs
	}
	for _, gap := range earlier {
		s.Total += gap.Calls
		s.Failed += gap.Failed
		s.Denied += gap.Denied
		s.Stopped += gap.Stopped
		s.Ms += gap.Ms
		if gap.LastTodo && slices.ContainsFunc(items, func(it protocol.TurnItem) bool {
			return it.ID == gap.BeforeItemID && it.Phase != protocol.TurnPhaseFailed && it.IsTodos() && gap.SamePlace(it)
		}) {
			s.Total--
		}
	}
	items = toolview.MergeTodos(items)
	s.Total += len(items)
	for _, it := range items {
		switch it.Phase {
		case protocol.TurnPhaseForming, protocol.TurnPhaseRunning:
			s.Running++
		case protocol.TurnPhaseFailed:
			switch Halted(it) {
			case "":
				s.Failed++
			case halted:
				s.Stopped++
			default:
				s.Denied++
			}
		}
	}
	if len(earlier) > 0 {
		s.What = fmt.Sprintf("%d tool calls", s.Total)
		if s.Total == 1 {
			s.What = "1 tool call"
		} else if s.Total == 0 {
			s.What = "Earlier steps"
		}
		s.Short = s.What
	} else {
		counts := countDeeds(items)
		s.What, s.Short = sentence(counts, len(mainDeeds)), sentence(counts, 3)
	}
	return s
}

// deed is what calls of a kind did: % stands for how many, or for "a" one.
type deed struct{ one, more string }

var (
	usedTools = deed{"used a tool", "used % tools"}
	deeds     = map[protocol.TurnItemKind]deed{
		protocol.TurnItemCommand:   {"ran a command", "ran % commands"},
		protocol.TurnItemFileRead:  {"read a file", "read % files"},
		protocol.TurnItemFileEdit:  {"edited a file", "edited % files"},
		protocol.TurnItemSearch:    {"searched once", "searched % times"},
		protocol.TurnItemWebSearch: {"searched the web", "searched the web % times"},
		protocol.TurnItemSubagent:  {"asked a helper", "asked % helpers"},
	}
	updatedTodos = deed{"updated to-dos", "updated to-dos"}
)

// mainDeeds are named first where not all are.
var mainDeeds = []deed{
	deeds[protocol.TurnItemFileEdit], deeds[protocol.TurnItemCommand], deeds[protocol.TurnItemFileRead], deeds[protocol.TurnItemSearch],
}

// deedCount is how many calls did something.
type deedCount struct {
	deed deed
	n    int
}

// countDeeds counts calls by kind, in the order they first came. Files count
// once.
func countDeeds(items []protocol.TurnItem) []deedCount {
	var counts []deedCount
	files := map[deed]map[string]bool{}
	for _, it := range items {
		d, ok := deeds[it.Kind]
		if !ok {
			d = usedTools
		}
		if toolview.IsTodos(it) {
			d = updatedTodos
		}
		i := slices.IndexFunc(counts, func(c deedCount) bool { return c.deed == d })
		if i < 0 {
			i = len(counts)
			counts = append(counts, deedCount{deed: d})
			files[d] = map[string]bool{}
		}
		if isFile := it.Kind == protocol.TurnItemFileRead || it.Kind == protocol.TurnItemFileEdit; !isFile || len(it.TouchedPaths) == 0 {
			counts[i].n++
			continue
		}
		for _, path := range it.TouchedPaths {
			if !files[d][path] {
				files[d][path] = true
				counts[i].n++
			}
		}
	}
	return counts
}

// sentence names at most limit kinds of calls, and how many others there were.
func sentence(counts []deedCount, limit int) string {
	others := 0
	if len(counts) > limit {
		rank := func(c deedCount) int {
			if i := slices.Index(mainDeeds, c.deed); i >= 0 {
				return i
			}
			return len(mainDeeds)
		}
		named := slices.Clone(counts)
		slices.SortStableFunc(named, func(a, b deedCount) int { return cmp.Compare(rank(a), rank(b)) })
		named = named[:limit]
		counts = slices.DeleteFunc(slices.Clone(counts), func(c deedCount) bool {
			if slices.Contains(named, c) {
				return false
			}
			others += c.n
			return true
		})
		if limit < len(mainDeeds) {
			counts = named // The line may be cut at its end.
		}
	}
	var parts []string
	for _, c := range counts {
		if c.n == 1 {
			parts = append(parts, c.deed.one)
		} else {
			parts = append(parts, strings.Replace(c.deed.more, "%", strconv.Itoa(c.n), 1))
		}
	}
	switch {
	case others == 1:
		parts = append(parts, "1 other action")
	case others > 1:
		parts = append(parts, fmt.Sprintf("%d other actions", others))
	}
	what := strings.Join(parts, ", ")
	if what == "" {
		return ""
	}
	return strings.ToUpper(what[:1]) + what[1:]
}

// Label is the line that stands for a collapsed cluster.
func (s ClusterStats) Label() string {
	if how := s.How(); how != "" {
		return s.What + " · " + how
	}
	return s.What
}

// How says how the calls went and how long they took.
func (s ClusterStats) How() string {
	var parts []string
	if s.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", s.Failed))
	}
	if s.Denied > 0 {
		parts = append(parts, fmt.Sprintf("%d denied", s.Denied))
	}
	if s.Stopped > 0 {
		parts = append(parts, fmt.Sprintf("%d stopped", s.Stopped))
	}
	if s.Running > 0 {
		parts = append(parts, fmt.Sprintf("%d running", s.Running))
	}
	if TookLong(s.Ms) {
		parts = append(parts, FormatDuration(s.Ms))
	}
	return strings.Join(parts, " · ")
}

// Denied reports whether the user didn't let a tool call run.
func Denied(it protocol.TurnItem) bool {
	msg := strings.TrimSpace(it.Error)
	return it.Phase == protocol.TurnPhaseFailed && (msg == protocol.DeniedByUser || strings.HasPrefix(msg, protocol.DeniedWithReason))
}

const halted = "stopped"

// Halted says how the user kept a tool call from its end: "denied", "stopped",
// or "". It hasn't failed then.
func Halted(it protocol.TurnItem) string {
	switch {
	case Denied(it):
		return "denied"
	case it.Phase == protocol.TurnPhaseFailed && it.Error == protocol.ToolStopped:
		return halted
	}
	return ""
}

// ToolFailure says how a tool call failed: "exit 1", "failed", or "".
func ToolFailure(it protocol.TurnItem) string {
	if Halted(it) != "" {
		return ""
	}
	if it.ExitCode != nil && *it.ExitCode != 0 {
		return fmt.Sprintf("exit %d", *it.ExitCode)
	}
	if it.ExitCode == nil && it.Phase == protocol.TurnPhaseFailed {
		return string(it.Phase)
	}
	return ""
}

// TookLong reports whether a time is worth a place in a line of the chat. An
// opened call tells every one.
func TookLong(ms int64) bool { return ms >= 1000 }

// FormatDuration writes ms as a chat shows how long a step took.
func FormatDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}
