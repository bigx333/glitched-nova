package server

import (
	"context"
	"log/slog"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// withThreadFacts corrects the threads in an answer, just before it goes out. All
// lists and single threads pass here, whichever of the hub's copies they are from.
func (s *Server) withThreadFacts(ctx context.Context, res any) any {
	switch r := res.(type) {
	case protocol.Thread:
		one := []protocol.Thread{r}
		s.threadFacts(ctx, one)
		return one[0]
	case protocol.ThreadListResult:
		s.threadFacts(ctx, r.Threads)
	case protocol.CaptainListResult:
		s.threadFacts(ctx, r.Captains)
	case protocol.ThreadChildrenResult:
		s.threadFacts(ctx, r.Children)
	}
	return res
}

// runsNothing reports whether h is a sandbox that is known to be asleep, or that
// Nova has not set up again since. One that only can't be reached may work on.
func runsNothing(h protocol.Host) bool {
	return h.Status != protocol.HostStatusOnline && hosts.NeedsWake(h)
}

// threadFacts says of each thread what its machine can't say, or not any more:
//   - The hub has copies of a thread from several answers, and hears nothing of a
//     machine that went to sleep. The newest copy counts, and nothing runs there.
//   - An older novad doesn't say how the last run ended. The chat shows it.
//   - Messages wait here for machines, and questions of crew for their Captain.
func (s *Server) threadFacts(ctx context.Context, threads []protocol.Thread) {
	if len(threads) == 0 || s.store == nil {
		return
	}
	var remote []string
	captains := map[string]string{}
	for i := range threads {
		if s.isRemoteHost(threads[i].HostID) {
			remote = append(remote, threads[i].ID)
		}
		if threads[i].CaptainID != "" {
			captains[threads[i].ID] = threads[i].CaptainID
		}
	}
	failed := func(what string, err error) {
		if err != nil && ctx.Err() == nil {
			slog.Error("thread facts", "what", what, "err", err)
		}
	}
	if len(remote) > 0 {
		s.remoteRunFacts(ctx, threads, failed)
		waiting, err := s.store.MessagesWaitingHere(ctx, remote)
		failed("messages that wait", err)
		for i := range threads {
			if w := waiting[threads[i].ID]; w != "" {
				threads[i].WaitingMessage = w
			}
		}
	}
	asking, err := s.store.AskingCrew(ctx, captains)
	failed("questions of crew", err)
	for i := range threads {
		threads[i].AsksCaptain = asking[threads[i].ID] || threads[i].AsksCaptain && s.isRemoteHost(threads[i].HostID)
	}
}

func (s *Server) remoteRunFacts(ctx context.Context, threads []protocol.Thread, failed func(string, error)) {
	asleep := map[string]bool{}
	if s.hosts != nil {
		all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{IncludeDisabled: true})
		failed("machines", err)
		for _, h := range all {
			if runsNothing(h) {
				asleep[h.ID] = true
			}
		}
	}
	var resting []string
	for i := range threads {
		if asleep[threads[i].HostID] {
			resting = append(resting, threads[i].ID)
		}
	}
	cut := map[string]protocol.Thread{} // as they were at work when their machine went to sleep
	if len(resting) > 0 {
		copies, err := s.store.RemoteThreadCopies(ctx, resting)
		failed("copies", err)
		for i := range threads {
			th := &threads[i]
			if !asleep[th.HostID] {
				continue
			}
			s.remoteIndexMu.RLock()
			seen := s.remoteThreadMeta[th.ID]
			s.remoteIndexMu.RUnlock()
			for _, c := range []protocol.Thread{copies[th.ID], seen} {
				if c.HostID == th.HostID && (c.UpdatedAt.After(th.UpdatedAt) || c.UpdatedAt.Equal(th.UpdatedAt) && !c.AtWork() && c.Status != "") {
					takeRunState(th, c)
				}
			}
			if th.AtWork() {
				cut[th.ID] = *th
			}
			stopRunState(th)
		}
		s.noteAnswers(ctx, threads)
	}

	var unknown []string
	ended := func(th *protocol.Thread) bool {
		switch th.LastRunStatus {
		case "", protocol.RunStatusStarting, protocol.RunStatusRunning, protocol.RunStatusWaiting:
			return false
		}
		return true
	}
	for i := range threads {
		if th := &threads[i]; s.isRemoteHost(th.HostID) && !th.AtWork() && !ended(th) {
			unknown = append(unknown, th.ID)
		}
	}
	if len(unknown) == 0 {
		return
	}
	last, err := s.store.LastRemoteMessages(ctx, unknown)
	failed("last messages", err)
	for i := range threads {
		th := &threads[i]
		if !s.isRemoteHost(th.HostID) || th.AtWork() || ended(th) {
			continue
		}
		m, has := last[th.ID]
		was, wasCut := cut[th.ID]
		if wasCut && m.RunID != was.ActiveRunID {
			m, has = store.LastMessage{}, false // It is from a run before.
		}
		switch {
		case has && m.Role == protocol.RoleAssistant && m.Status == "error":
			th.LastRunStatus = protocol.RunStatusFailed
		case wasCut:
			// A message can be complete while its run goes on, but then has no usage.
			th.LastRunStatus = protocol.RunStatusAborted
			if has && m.Role == protocol.RoleAssistant && m.Status == "complete" && m.HasUsage && was.Status != protocol.ThreadStatusBackground {
				th.LastRunStatus = protocol.RunStatusCompleted
			}
		case !has || m.Role != protocol.RoleAssistant || m.Status == "streaming":
			th.LastRunStatus = "" // The copy of the chat isn't there yet.
		case m.Status == "complete" && (th.LastTurnEndedAt == nil || !m.UpdatedAt.Before(*th.LastTurnEndedAt)):
			th.LastRunStatus = protocol.RunStatusCompleted
		default:
			th.LastRunStatus = protocol.RunStatusAborted
		}
	}
}

// takeRunState gives th what a newer copy says of its runs, and leaves where it
// is and whose crew, which the hub knows better.
func takeRunState(th *protocol.Thread, c protocol.Thread) {
	th.Status, th.ActiveRunID, th.LastRunStatus, th.LastRunCutOff, th.LastRunStartedAt, th.LastError = c.Status, c.ActiveRunID, c.LastRunStatus, c.LastRunCutOff, c.LastRunStartedAt, c.LastError
	th.NeedsAttention, th.AttentionReason, th.UnreadCount = c.NeedsAttention, c.AttentionReason, c.UnreadCount
	th.WaitingMessage, th.Todos = c.WaitingMessage, c.Todos
	th.LastTurnEndedAt, th.LastMessageAt, th.UpdatedAt = c.LastTurnEndedAt, c.LastMessageAt, c.UpdatedAt
	if c.Subagent != nil && th.Subagent != nil {
		sub := *th.Subagent
		sub.Status = c.Subagent.Status
		th.Subagent = &sub
	}
}

// stopRunState takes out of a thread what only a machine that is awake can go on
// with. A question stays: its answer wakes the machine.
func stopRunState(th *protocol.Thread) {
	if th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusBackground {
		th.Status = protocol.ThreadStatusIdle
	}
	th.ActiveRunID, th.LivePermissionMode = "", ""
	if th.WaitingMessage == protocol.MessageComing {
		th.WaitingMessage = protocol.MessageHeld
	}
	if th.Subagent != nil && (th.Subagent.Status == protocol.SubagentStatusWorking || th.Subagent.Status == protocol.SubagentStatusWaiting) {
		sub := *th.Subagent
		sub.Status = protocol.SubagentStatusIdle
		th.Subagent = &sub
	}
}
