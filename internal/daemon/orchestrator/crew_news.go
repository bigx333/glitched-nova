package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// Crew news is what crew threads have to tell their Captain, or the crew thread
// that started them. It stays in the crew inbox of the receiver's machine until
// the receiver has read it. News only gives a signal: the text is made from all
// that is unread as the receiver's turn starts.

// maxNewsBytes is how much news one turn gets. The rest is for the next one.
const maxNewsBytes = 32_000

// newsEntry is a piece of news, with the older ones that it replaces.
type newsEntry struct {
	ids         []string
	from, state string
	text        string
	run         *CrewCompletionSummary
	steered     bool // on its way into the turn that runs
}

func (n newsEntry) urgent() bool { return n.state == "needs_you" || n.state == "failed" }

// finalReport is the run in which a thread last reported as final, and to whom.
type finalReport struct{ runID, targetID string }

func (e *Engine) noteFinalReport(from protocol.Thread, targetID, state string) {
	if state == "final" && from.ActiveRunID != "" {
		e.finalReports.Store(from.ID, finalReport{from.ActiveRunID, targetID})
	}
}

// reportedBy reports whether p is news, and the crew thread that has it.
func (e *Engine) reportedBy(ctx context.Context, p AgentNotificationParams) (protocol.Thread, bool) {
	if p.FromThreadID == "" || p.SkipWake {
		return protocol.Thread{}, false
	}
	from, err := e.store.GetThread(ctx, p.FromThreadID)
	return from, err == nil && from.Subagent == nil && p.TargetThreadID != "" &&
		(from.CaptainID == p.TargetThreadID || from.Kind == protocol.ThreadKindSubagent && from.ParentThreadID == p.TargetThreadID)
}

// reportNews takes in what the crew thread from says with message_agent.
func (e *Engine) reportNews(ctx context.Context, from protocol.Thread, p AgentNotificationParams) (AgentNotificationResult, error) {
	card := p
	card.SkipWake = true
	res, err := e.DeliverAgentNotification(ctx, card)
	if err != nil {
		return res, err
	}
	err = e.keepNews(ctx, "msg:"+uuid.NewString(), from.ID, p.TargetThreadID, CrewReportPayload{CaptainID: from.CaptainID, Shown: true, Message: &protocol.ThreadNotifyParams{
		FromTitle: p.FromTitle, State: p.State, Status: p.Status, Summary: p.Summary, Delivery: p.Delivery}})
	if err != nil {
		return res, err
	}
	e.noteFinalReport(from, p.TargetThreadID, p.State)
	return res, e.TellCrewNews(ctx, p.TargetThreadID)
}

func (e *Engine) keepNews(ctx context.Context, id, threadID, targetID string, p CrewReportPayload) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return e.store.ReceiveCrewReports(ctx, []store.CrewReport{{ID: id, ThreadID: threadID, TargetID: targetID, Payload: raw, CreatedAt: e.nowFn()}})
}

// TellCrewNews signals news that this process hasn't signalled yet. A receiver
// that is busy gets it when its turn ends, and what is urgent within the turn.
// One that is gone, or crew that was stopped, leaves it to the Captain.
func (e *Engine) TellCrewNews(ctx context.Context, targetID string) error {
	untold := func() ([]store.CrewReport, error) {
		rows, err := e.store.UnreadCrewReports(ctx, targetID)
		return slices.DeleteFunc(rows, func(r store.CrewReport) bool { _, told := e.toldNews.Load(r.ID); return told }), err
	}
	if rows, err := untold(); err != nil || len(rows) == 0 || e.closed.Load() {
		return err // Without waiting for the lock.
	}
	defer e.threadLocks.Lock(targetID)()
	rows, err := untold()
	if err != nil || len(rows) == 0 {
		return err
	}
	if err := e.showNewsLocked(ctx, targetID, rows); errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) {
		e.passUpNews(ctx, targetID, rows)
		return nil
	} else if err != nil {
		return err
	}
	delivery := map[string]string{}
	for _, r := range rows {
		var p CrewReportPayload
		_ = json.Unmarshal(r.Payload, &p)
		if delivery[r.ID] = "queue"; p.Message != nil {
			delivery[r.ID] = strings.ToLower(strings.TrimSpace(p.Message.Delivery))
		} else if p.Run != nil && p.Run.Status == string(protocol.RunStatusFailed) {
			delivery[r.ID] = "auto"
		}
	}

	target, err := e.store.GetThread(ctx, targetID)
	if err != nil {
		return err
	}
	busy := e.threadBusy(target)
	if n, ok := e.turnEnds.Load(targetID); ok && !busy && n.(*atomic.Int32).Load() > 0 {
		e.EnableCaptainReactor().schedule(targetID, false) // What the user has in the queue goes first.
		return nil
	}
	for _, r := range rows {
		e.toldNews.Store(r.ID, true)
	}
	interrupt := false
	if busy {
		var now []newsEntry
		for _, n := range e.unreadNewsLocked(ctx, target) {
			how, isNew := delivery[n.ids[len(n.ids)-1]]
			interrupt = interrupt || how == "interrupt"
			if isNew && !n.steered && (how == "steer" || how != "queue" && n.urgent()) {
				now = append(now, n)
			}
		}
		if !interrupt {
			if len(now) == 0 || !e.canSteer(targetID, nil) {
				return nil
			}
			text, ids := newsText(target, now)
			return e.steerNotificationLocked(ctx, target, text, nil, true, ids...)
		}
		e.stopActiveSessionLocked(ctx, targetID, false)
	}
	e.startNewsTurnLocked(ctx, targetID, interrupt)
	return nil
}

// endTurn notes that a turn of the thread is over and its queue still untouched,
// until the returned function is called.
func (e *Engine) endTurn(threadID string) func() {
	n, _ := e.turnEnds.LoadOrStore(threadID, new(atomic.Int32))
	n.(*atomic.Int32).Add(1)
	return func() { n.(*atomic.Int32).Add(-1) }
}

// showNewsLocked makes the cards of rows that have none.
func (e *Engine) showNewsLocked(ctx context.Context, targetID string, rows []store.CrewReport) error {
	target, err := e.store.GetThread(ctx, targetID)
	if err != nil {
		return err
	}
	var cards []AgentNotificationParams
	var runs []CrewCompletionSummary
	var ids []string
	for _, r := range rows {
		var p CrewReportPayload
		if json.Unmarshal(r.Payload, &p) != nil || p.Shown {
			continue
		}
		ids = append(ids, r.ID)
		if p.Run != nil {
			p.Run.CrewThreadID = r.ThreadID
			runs = append(runs, *p.Run)
		} else if p.Message != nil {
			cards = append(cards, messageParams(targetID, r.ThreadID, p))
		}
	}
	if len(runs) > 0 {
		card := buildCrewBatchNotificationParams(target, hearsOfCrew(target), runs)
		card.unlessStopped = startedCrew(target)
		cards = slices.Insert(cards, 0, card)
	}
	for _, card := range cards {
		card.SkipWake = true
		if _, err := e.deliverAgentNotificationLocked(ctx, targetID, "queue", card); err != nil {
			return err
		}
	}
	return e.store.MarkCrewReportsShown(ctx, ids)
}

func messageParams(targetID, from string, p CrewReportPayload) AgentNotificationParams {
	return AgentNotificationParams{TargetThreadID: targetID, FromThreadID: from, FromTitle: p.Message.FromTitle,
		State: p.Message.State, Status: p.Message.Status, Summary: p.Message.Summary, WakePrompt: p.WakePrompt}
}

// unreadNewsLocked returns what target hasn't read, oldest first. A completed run
// replaces the one before of the same thread, and a report one with the same text.
func (e *Engine) unreadNewsLocked(ctx context.Context, target protocol.Thread) []newsEntry {
	rows, err := e.store.UnreadCrewReports(ctx, target.ID)
	if err == nil { // News that the thread reads before its signal has cards too.
		err = e.showNewsLocked(ctx, target.ID, rows)
	}
	if err != nil {
		log.Printf("orchestrator: read crew news of thread %s: %v", target.ID, err)
	}
	steered := map[string]bool{}
	e.steeredNews.Range(func(_, ids any) bool {
		for _, id := range ids.([]string) {
			steered[id] = true
		}
		return true
	})
	var out []newsEntry
	last := map[string]int{}
	for _, r := range rows {
		n := newsEntry{ids: []string{r.ID}, from: r.ThreadID, steered: steered[r.ID]}
		var p CrewReportPayload
		_ = json.Unmarshal(r.Payload, &p)
		key := ""
		switch {
		case p.Run != nil:
			p.Run.CrewThreadID = r.ThreadID
			n.run, n.state = p.Run, "final"
			if n.text = formatRuns(target, []CrewCompletionSummary{*p.Run}); p.Run.Status == string(protocol.RunStatusFailed) {
				n.state, key = "failed", n.text
			}
		case p.Message != nil:
			n.state = strings.TrimSpace(p.Message.State)
			if n.text = strings.TrimSpace(p.WakePrompt); n.text == "" {
				m := messageParams(target.ID, r.ThreadID, p)
				title := notificationTitle(m)
				n.text = formatAgentNotificationWakePrompt(m, title, truncateRunes(firstNonEmpty(strings.TrimSpace(m.Summary), title), maxToolPreviewBytes))
			}
			key = n.text
		default:
			continue
		}
		key = r.ThreadID + "\n" + key
		if i, ok := last[key]; ok && !out[i].steered {
			n.ids = append(out[i].ids, n.ids...)
			out[i].ids = nil
		}
		last[key] = len(out)
		out = append(out, n)
	}
	return slices.DeleteFunc(out, func(n newsEntry) bool { return n.ids == nil })
}

// newsText is what the agent gets to read, and the IDs of the news in it.
func newsText(target protocol.Thread, news []newsEntry) (string, []string) {
	var texts, ids []string
	var runs []CrewCompletionSummary
	size := 0
	for i, n := range news {
		if size += len(n.text); i > 0 && size > maxNewsBytes {
			break
		}
		ids = append(ids, n.ids...)
		if n.run == nil {
			texts, runs = append(texts, n.text), nil
			continue
		}
		if runs = append(runs, *n.run); len(runs) > 1 {
			texts = texts[:len(texts)-1]
		}
		texts = append(texts, formatRuns(target, runs))
	}
	return strings.Join(texts, "\n\n---\n\n"), ids
}

// startNewsTurnLocked starts a turn for what is unread, if anything is and the
// thread is free, or its turn was interrupted for this.
func (e *Engine) startNewsTurnLocked(ctx context.Context, threadID string, interrupted bool) bool {
	target, err := e.store.GetThread(ctx, threadID)
	if err != nil || target.Archived || target.ArchivedAt != nil || !interrupted && e.threadBusy(target) {
		return false
	}
	text, ids := newsText(target, e.waitingNewsLocked(ctx, target))
	if len(ids) == 0 {
		return false
	}
	e.preemptIdleCompaction(threadID)
	e.NotifyThreadChanged(threadID)
	providerID, modelID, effort, speed, permMode, target := e.resolveThreadExecutionConfigLocked(ctx, target)
	runID := uuid.NewString()
	e.newsRuns.Store(runID, ids)
	if _, err := e.startNotificationTurnLocked(ctx, target, runID, text, nil, providerID, modelID, effort, speed, permMode, true); err != nil {
		e.newsRuns.Delete(runID)
		log.Printf("orchestrator: tell thread %s its crew news: %v", threadID, err)
		return false
	}
	return true
}

func (e *Engine) waitingNewsLocked(ctx context.Context, target protocol.Thread) []newsEntry {
	return slices.DeleteFunc(e.unreadNewsLocked(ctx, target), func(n newsEntry) bool { return n.steered })
}

// carryNews gives a turn for news what is unread by now, with its agent ready.
func (e *Engine) carryNews(ctx context.Context, thread protocol.Thread, p *turnStartEffectPayload) {
	if _, ok := e.newsRuns.Load(p.RunID); !ok {
		return
	}
	defer e.threadLocks.Lock(thread.ID)()
	if text, ids := newsText(thread, e.waitingNewsLocked(ctx, thread)); len(ids) > 0 {
		p.Text = text
		e.newsRuns.Store(p.RunID, ids)
	}
}

// newsRead marks the news that went out with a run or steer as read, once the
// provider has it.
func (e *Engine) newsRead(ctx context.Context, sent interface{ LoadAndDelete(any) (any, bool) }, id string) {
	if ids, ok := sent.LoadAndDelete(id); ok {
		e.markNewsRead(ctx, ids.([]string))
	}
}

func (e *Engine) markNewsRead(ctx context.Context, ids []string) {
	if err := e.store.MarkCrewReportsDelivered(context.WithoutCancel(ctx), ids); err != nil {
		log.Printf("orchestrator: note crew news as read: %v", err)
		return
	}
	for _, id := range ids {
		e.toldNews.Delete(id)
	}
}

// newsNotSteered has news that the provider didn't take wait for the end of the
// turn, or start one if that is over. After a stop it waits for the next turn.
func (e *Engine) newsNotSteered(threadID, steerID string, stopEpoch uint64) {
	defer e.threadLocks.Lock(threadID)()
	if e.steeredNews.Delete(steerID); !e.closed.Load() && !e.stillStopped(threadID, stopEpoch) {
		e.startNewsTurnLocked(context.Background(), threadID, false)
	}
}

// CrewNews returns the unread news that threadID has from the threads in from,
// and first marks what it has read. A thread reads only its own.
func (e *Engine) CrewNews(ctx context.Context, threadID string, from, read []string) ([]protocol.CrewNews, error) {
	defer e.threadLocks.Lock(threadID)()
	target, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	var out []protocol.CrewNews
	for _, n := range e.unreadNewsLocked(ctx, target) {
		id := strings.Join(n.ids, " ")
		switch {
		case slices.Contains(read, id):
			e.markNewsRead(ctx, n.ids)
		case slices.Contains(from, n.from) && n.steered:
			out = append(out, protocol.CrewNews{ThreadID: n.from, State: n.state, Text: "It follows as a message of its own."})
		case slices.Contains(from, n.from):
			out = append(out, protocol.CrewNews{ThreadID: n.from, State: n.state, Text: n.text, ID: id})
		}
	}
	return out, nil
}

// passUpNews gives the news of a thread that can't take it to its Captain.
// What was for the Captain itself is done with.
func (e *Engine) passUpNews(ctx context.Context, threadID string, rows []store.CrewReport) {
	_, err := e.store.CrewCaptain(ctx, threadID)
	elsewhere := err == nil
	captains := map[string]bool{}
	for _, r := range rows {
		var p CrewReportPayload
		_ = json.Unmarshal(r.Payload, &p)
		var err error
		switch {
		case p.CaptainID == "" || p.CaptainID == threadID:
			log.Printf("crew news from %s to %s dropped: it can't take any", r.ThreadID, threadID)
			err = e.store.MarkCrewReportsDelivered(ctx, []string{r.ID})
		case elsewhere:
			p.Shown = false
			if _, err = e.ReportToCaptainElsewhere(ctx, r.ID, r.ThreadID, p.CaptainID, p); err == nil {
				err = e.store.MarkCrewReportsDelivered(ctx, []string{r.ID})
			}
		default:
			err = e.store.RetargetCrewReport(ctx, r.ID, p.CaptainID)
			captains[p.CaptainID] = true
		}
		if err != nil {
			log.Printf("crew news from %s to %s: %v", r.ThreadID, threadID, err)
		}
		e.toldNews.Delete(r.ID)
	}
	for id := range captains {
		e.EnableCaptainReactor().schedule(id, false)
	}
}

// passUpNewsOfEnded does so for a crew thread that was stopped or failed.
func (e *Engine) passUpNewsOfEnded(threadID string) {
	ctx := context.Background()
	defer e.threadLocks.Lock(threadID)() // A message that interrupts starts the next run under it.
	th, err := e.store.GetThread(ctx, threadID)
	if err != nil || e.closed.Load() || !startedCrew(th) || th.ActiveRunID != "" {
		return
	}
	if rows, err := e.store.UnreadCrewReports(ctx, threadID); err == nil {
		e.passUpNews(ctx, threadID, rows)
	}
}

// hearsOfCrew tells threads with crew from those with subagents.
func hearsOfCrew(t protocol.Thread) bool {
	return t.Kind == protocol.ThreadKindCaptain || t.CaptainID != ""
}

func formatRuns(target protocol.Thread, runs []CrewCompletionSummary) string {
	if hearsOfCrew(target) {
		return formatCrewWakePrompt(runs, startedCrew(target))
	}
	return formatSubagentWakePrompt(runs)
}
