package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	delivery    string
	steered     bool // on its way to the agent
}

func (n newsEntry) urgent() bool { return n.state == "needs_you" || n.state == "failed" }

func (e *Engine) noteFinalReport(from protocol.Thread, targetID, state string) {
	if state == "final" && from.ActiveRunID != "" {
		e.finalReports.Store(from.ID, from.ActiveRunID+" "+targetID)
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
	if err = e.keepNews(ctx, "msg:"+uuid.NewString(), from.ID, p.TargetThreadID, CrewReportPayload{CaptainID: from.CaptainID, Shown: true, Message: &protocol.ThreadNotifyParams{
		FromTitle: p.FromTitle, State: p.State, Status: p.Status, Summary: p.Summary, Delivery: p.Delivery, ReportID: p.ReportID, Settles: p.Settles}}); err != nil {
		return res, err
	}
	e.noteFinalReport(from, p.TargetThreadID, p.State)
	return res, e.TellCrewNews(ctx, p.TargetThreadID)
}

func (e *Engine) keepNews(ctx context.Context, id, threadID, targetID string, p CrewReportPayload, runs ...string) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return e.store.ReceiveCrewReports(ctx, []store.CrewReport{{ID: id, ThreadID: threadID, TargetID: targetID, Payload: raw, CreatedAt: e.nowFn()}}, runs...)
}

// TellCrewNews signals news that this process hasn't signalled yet. A receiver
// that is busy gets it when its turn ends, and what is urgent within the turn.
// One that is gone, or crew that was stopped, leaves it to the Captain.
func (e *Engine) TellCrewNews(ctx context.Context, targetID string) error {
	rows, err := e.store.UnreadCrewReports(ctx, targetID)
	if err != nil || e.closed.Load() || len(rows) == 0 {
		return err
	}
	// It may be archived after the signal, and never get to read it.
	gone := func(th protocol.Thread) bool { return startedCrew(th) && (th.Archived || th.ArchivedAt != nil) }
	if !slices.ContainsFunc(rows, func(r store.CrewReport) bool { told, _ := e.toldNews.Load(r.ID); return told != targetID }) {
		if th, err := e.store.GetThread(ctx, targetID); err != nil || !gone(th) {
			return err // Without waiting for the lock.
		}
	}
	defer e.threadLocks.Lock(targetID)()
	target, err := e.store.GetThread(ctx, targetID)
	if err == nil {
		err = e.refuseStopped(ctx, target)
	}
	var news []newsEntry
	if err == nil && !gone(target) {
		if news, err = e.unreadNewsLocked(ctx, target); errors.Is(err, store.ErrInvalidInput) {
			target, _ = e.store.GetThread(ctx, targetID) // Archived just now.
		}
	}
	if gone(target) {
		// Also of a run that has ended, until it is settled whether its agent had it.
		e.passUpNews(ctx, targetID, e.newsOnItsWay(func(string) bool { return true }))
		return nil
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalidInput) {
		e.passUpNews(ctx, targetID, nil)
		return nil
	} else if err != nil {
		return err
	}
	busy := e.threadBusy(target)
	if !busy && e.turnEnding(targetID) {
		e.EnableCaptainReactor().schedule(targetID) // What the user has in the queue goes first.
		return nil
	}
	w, _ := e.newsWaits.Load(targetID)
	wait, _ := w.(protocol.CrewNewsParams)
	interrupt, size, canSteer := false, 0, busy && e.canSteer(targetID, nil)
	var now []newsEntry
	for _, n := range news {
		awaited := time.Now().Before(wait.Until) && slices.Contains(wait.ThreadIDs, n.from)
		steer := !n.steered && (n.delivery == "steer" || n.urgent() && n.delivery != "queue" && n.delivery != "interrupt")
		if busy && (awaited || steer && (!canSteer || size > 0 && size+len(n.text) > maxNewsBytes)) {
			continue // crew_wait returns it, or a later tick has it.
		}
		isNew, first := false, false
		for _, id := range n.ids {
			told, again := e.toldNews.Swap(id, targetID)
			isNew, first = isNew || told != targetID, first || !again
		}
		interrupt = interrupt || first && !n.steered && n.delivery == "interrupt"
		if isNew && steer {
			now, size = append(now, n), size+len(n.text)
		}
	}
	if busy && !interrupt {
		if len(now) == 0 {
			return nil
		}
		text, ids := newsText(now)
		if err = e.steerNotificationLocked(ctx, target, text, nil, true, ids...); err != nil {
			e.tellAgain(targetID)
		}
		return err
	} else if busy {
		e.stopActiveSessionLocked(ctx, targetID, false)
	}
	e.startNewsTurnLocked(ctx, targetID, busy)
	return nil
}

// tellAgain has the next tick signal the thread's news once more, since the turn
// or steer that was to have it isn't stored. It interrupts no turn a second time.
func (e *Engine) tellAgain(threadID string) {
	e.toldNews.Range(func(id, target any) bool {
		if target == threadID {
			e.toldNews.CompareAndSwap(id, target, "") // It may have been read just now.
		}
		return true
	})
}

// refuseStopped returns an error for crew whose last run was stopped. No news
// starts it again, whether or not its chat has the card.
func (e *Engine) refuseStopped(ctx context.Context, target protocol.Thread) error {
	if !startedCrew(target) || target.ActiveRunID != "" {
		return nil
	}
	runs, err := e.store.ListRuns(ctx, target.ID)
	if err == nil && len(runs) > 0 && runs[len(runs)-1].Status == protocol.RunStatusInterrupted {
		return fmt.Errorf("%w: thread %s was stopped", store.ErrInvalidInput, target.ID)
	}
	return err
}

func (e *Engine) turnEnding(threadID string) bool {
	n, ok := e.turnEnds.Load(threadID)
	return ok && n.(*atomic.Int32).Load() > 0
}

// endTurn notes that a turn of the thread is over and its queue still untouched,
// until the returned function is called.
func (e *Engine) endTurn(threadID string) func() {
	n, _ := e.turnEnds.LoadOrStore(threadID, new(atomic.Int32))
	n.(*atomic.Int32).Add(1)
	return func() { n.(*atomic.Int32).Add(-1) }
}

// showNewsLocked makes the cards of rows that have none.
func (e *Engine) showNewsLocked(ctx context.Context, target protocol.Thread, rows []store.CrewReport) error {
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
			cards = append(cards, messageParams(target.ID, r.ThreadID, p))
		}
	}
	if len(runs) > 0 {
		cards = slices.Insert(cards, 0, buildCrewBatchNotificationParams(target, hearsOfCrew(target), runs))
	}
	for _, card := range cards {
		card.SkipWake = true
		if _, err := e.deliverAgentNotificationLocked(ctx, target.ID, "queue", card); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if err := e.store.MarkCrewReportShown(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func messageParams(targetID, from string, p CrewReportPayload) AgentNotificationParams {
	return AgentNotificationParams{TargetThreadID: targetID, FromThreadID: from, FromTitle: p.Message.FromTitle,
		State: p.Message.State, Status: p.Message.Status, Summary: p.Message.Summary, WakePrompt: p.WakePrompt}
}

// newsOnItsWay returns the IDs of news that agents are being given, with a
// steer or in one of the runs that inRun picks.
func (e *Engine) newsOnItsWay(inRun func(runID string) bool) map[string]bool {
	out := map[string]bool{}
	add := func(_, ids any) bool {
		for _, id := range ids.([]string) {
			out[id] = true
		}
		return true
	}
	e.steeredNews.Range(add)
	e.newsRuns.Range(func(run, ids any) bool { return !inRun(run.(string)) || add(run, ids) })
	return out
}

// unreadNewsLocked returns what target hasn't read, oldest first. A completed run
// replaces the one before of the same thread, and a report one with the same text.
func (e *Engine) unreadNewsLocked(ctx context.Context, target protocol.Thread) ([]newsEntry, error) {
	// Before the rows: what the agent has by now leaves both, the rows first.
	steered := e.newsOnItsWay(func(runID string) bool { return runID == target.ActiveRunID })
	rows, err := e.store.UnreadCrewReports(ctx, target.ID)
	if err == nil {
		err = e.showNewsLocked(ctx, target, rows)
	}
	if err != nil {
		return nil, err
	}
	payloads := make([]CrewReportPayload, len(rows))
	settled := map[string]bool{} // questions, by the thread that has them
	for i, r := range rows {
		_ = json.Unmarshal(r.Payload, &payloads[i])
		if m := payloads[i].Message; m != nil {
			for _, id := range m.Settles {
				settled[r.ThreadID+"\n"+id] = true
			}
		}
	}
	var out []newsEntry
	last := map[string]int{}
	for i, r := range rows {
		n := newsEntry{ids: []string{r.ID}, from: r.ThreadID, steered: steered[r.ID]}
		p, key := payloads[i], r.ID
		if m := p.Message; m != nil && m.State == "needs_you" && settled[r.ThreadID+"\n"+m.ReportID] && !n.steered {
			e.markNewsRead(ctx, target.ID, n.ids) // The report that settles it is news of its own.
			continue
		}
		switch {
		case p.Run != nil:
			p.Run.CrewThreadID = r.ThreadID
			n.state = "final"
			if n.text = formatRun(target, *p.Run); p.Run.Status == string(protocol.RunStatusFailed) {
				n.state = "failed"
			} else {
				key = ""
			}
		case p.Message != nil:
			n.state, n.delivery = strings.TrimSpace(p.Message.State), strings.ToLower(strings.TrimSpace(p.Message.Delivery))
			if n.text = strings.TrimSpace(p.WakePrompt); n.text == "" {
				m := messageParams(target.ID, r.ThreadID, p)
				title := "Agent update (" + n.state + "): " + firstNonEmpty(strings.TrimSpace(m.FromTitle), r.ThreadID)
				n.text = formatAgentNotificationWakePrompt(m, title, truncateRunes(firstNonEmpty(strings.TrimSpace(m.Summary), title), maxToolPreviewBytes))
			}
			if !n.urgent() {
				key = n.state + "\n" + p.Message.Summary + p.WakePrompt
			}
		default:
			e.markNewsRead(ctx, target.ID, n.ids)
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
	return slices.DeleteFunc(out, func(n newsEntry) bool { return n.ids == nil }), nil
}

// newsText is what the agent gets to read, and the IDs of the news in it.
func newsText(news []newsEntry) (string, []string) {
	var texts, ids []string
	size := 0
	for i, n := range news {
		if size += len(n.text); i > 0 && size > maxNewsBytes {
			break
		}
		texts, ids = append(texts, n.text), append(ids, n.ids...)
	}
	return strings.Join(texts, "\n\n---\n\n"), ids
}

// startNewsTurnLocked starts a turn for what is unread, if anything is and the
// thread is free, or its turn was interrupted for this. If it can't, the next
// tick tries again.
func (e *Engine) startNewsTurnLocked(ctx context.Context, threadID string, interrupted bool) bool {
	target, err := e.store.GetThread(ctx, threadID)
	defer func() {
		if err != nil {
			e.tellAgain(threadID)
			log.Printf("orchestrator: tell thread %s its crew news: %v", threadID, err)
		}
	}()
	if err != nil || target.Archived || target.ArchivedAt != nil || !interrupted && e.threadBusy(target) {
		return false
	}
	news, err := e.waitingNewsLocked(ctx, target)
	text, ids := newsText(news)
	if err != nil || len(ids) == 0 {
		return false
	}
	e.preemptIdleCompaction(threadID)
	e.NotifyThreadChanged(threadID)
	providerID, modelID, effort, speed, permMode, target := e.resolveThreadExecutionConfigLocked(ctx, target)
	runID := uuid.NewString()
	e.newsRuns.Store(runID, ids)
	if _, err = e.startNotificationTurnLocked(ctx, target, runID, text, nil, providerID, modelID, effort, speed, permMode, true); err != nil {
		e.newsRuns.Delete(runID)
	}
	return err == nil
}

func (e *Engine) waitingNewsLocked(ctx context.Context, target protocol.Thread) ([]newsEntry, error) {
	target.ActiveRunID = "" // The run that is to have it, or was interrupted for it.
	news, err := e.unreadNewsLocked(ctx, target)
	return slices.DeleteFunc(news, func(n newsEntry) bool { return n.steered }), err
}

// carryNews gives a turn for news what is unread by now, with its agent ready.
func (e *Engine) carryNews(ctx context.Context, thread protocol.Thread, p *turnStartEffectPayload) {
	if _, ok := e.newsRuns.Load(p.RunID); !ok {
		return
	}
	defer e.threadLocks.Lock(thread.ID)()
	news, err := e.waitingNewsLocked(ctx, thread)
	if err != nil {
		log.Printf("orchestrator: read crew news of thread %s: %v", thread.ID, err)
	}
	if text, ids := newsText(news); len(ids) > 0 {
		p.Text = text
		e.newsRuns.Store(p.RunID, ids)
	}
}

// newsRead marks the news that went out with a run or steer as read, once the
// provider has it.
func (e *Engine) newsRead(ctx context.Context, threadID string, sent *sync.Map, id string) {
	if ids, ok := sent.Load(id); ok {
		e.markNewsRead(ctx, threadID, ids.([]string))
		sent.Delete(id)
	}
}

func (e *Engine) markNewsRead(ctx context.Context, threadID string, ids []string) {
	if err := e.store.MarkCrewReportsDelivered(context.WithoutCancel(ctx), threadID, ids); err != nil {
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
	ids, ok := e.steeredNews.LoadAndDelete(steerID)
	if !ok || e.closed.Load() || e.stillStopped(threadID, stopEpoch) {
		return
	}
	if !e.turnEnding(threadID) {
		e.startNewsTurnLocked(context.Background(), threadID, false)
		return
	}
	for _, id := range ids.([]string) {
		e.toldNews.Delete(id)
	}
	e.EnableCaptainReactor().schedule(threadID) // After the queue.
}

// CrewNews returns the unread news that threadID has from the threads that it
// names, and first marks what it has read. A thread reads only its own.
func (e *Engine) CrewNews(ctx context.Context, threadID string, p protocol.CrewNewsParams) ([]protocol.CrewNews, error) {
	defer e.threadLocks.Lock(threadID)()
	target, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	for _, ids := range p.Read {
		e.markNewsRead(ctx, threadID, strings.Fields(ids))
	}
	if e.newsWaits.Delete(threadID); !p.Until.IsZero() {
		e.newsWaits.Store(threadID, p)
	}
	news, err := e.unreadNewsLocked(ctx, target)
	var out []protocol.CrewNews
	for _, n := range news {
		if !slices.Contains(p.ThreadIDs, n.from) {
			continue
		}
		c := protocol.CrewNews{ThreadID: n.from, State: n.state, Text: n.text, ID: strings.Join(n.ids, " ")}
		if n.steered {
			c.Text, c.ID = "You get it as a message of its own.", ""
		}
		out = append(out, c)
	}
	return out, err
}

// passUpNews gives the news of a thread that can't take it to its Captain, but
// for what is in keep. What was for the Captain itself is done with.
func (e *Engine) passUpNews(ctx context.Context, threadID string, keep map[string]bool) {
	rows, err := e.store.UnreadCrewReports(ctx, threadID)
	_, notElsewhere := e.store.CrewCaptain(ctx, threadID)
	for _, r := range rows {
		if keep[r.ID] {
			continue
		}
		var p CrewReportPayload
		_ = json.Unmarshal(r.Payload, &p)
		switch {
		case p.CaptainID == "" || p.CaptainID == threadID:
			log.Printf("crew news from %s to %s dropped: it can't take any", r.ThreadID, threadID)
			err = e.store.MarkCrewReportsDelivered(ctx, threadID, []string{r.ID})
		case notElsewhere == nil:
			p.Shown = false
			from := r.ThreadID
			if _, err := e.store.CrewCaptain(ctx, from); err != nil { // From yet another machine, for which this one can't speak.
				from = threadID
				if p.Run != nil {
					m := buildCrewBatchNotificationParams(protocol.Thread{}, true, []CrewCompletionSummary{*p.Run})
					p = CrewReportPayload{CaptainID: p.CaptainID, WakePrompt: m.WakePrompt,
						Message: &protocol.ThreadNotifyParams{FromTitle: m.FromTitle, State: m.State, Summary: m.Summary}}
				}
			}
			if _, err = e.ReportToCaptainElsewhere(ctx, r.ID, from, p.CaptainID, p); err == nil {
				err = e.store.MarkCrewReportsDelivered(ctx, threadID, []string{r.ID})
			}
		default:
			err = e.store.RetargetCrewReport(ctx, r.ID, threadID, p.CaptainID)
			e.EnableCaptainReactor().schedule(p.CaptainID)
		}
		if err != nil {
			log.Printf("crew news from %s to %s: %v", r.ThreadID, threadID, err)
		}
		e.toldNews.Delete(r.ID)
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
	e.passUpNews(ctx, threadID, nil)
}

// hearsOfCrew tells threads with crew from those with subagents.
func hearsOfCrew(t protocol.Thread) bool {
	return t.Kind == protocol.ThreadKindCaptain || t.CaptainID != ""
}

func formatRun(target protocol.Thread, run CrewCompletionSummary) string {
	if hearsOfCrew(target) {
		return formatCrewWakePrompt([]CrewCompletionSummary{run}, startedCrew(target))
	}
	return formatSubagentWakePrompt([]CrewCompletionSummary{run})
}
