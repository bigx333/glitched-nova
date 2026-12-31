package provider

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"
)

func (s *codexSession) refreshTerminals() {
	select {
	case s.checkTerminals <- struct{}{}:
	default:
	}
}

// Codex reports the live set on request. Check after a turn and a stop,
// and only poll while there is something left to watch. Keep the last
// complete list across errors. The read loop must stay free to answer call.
func (s *codexSession) watchTerminals() {
	var next <-chan time.Time
	retries := 0
	for {
		select {
		case <-s.done:
			return
		case <-s.checkTerminals:
			retries = 0
		case <-next:
		}
		ctx, cancel := context.WithTimeout(s.ctrl.Context(), 5*time.Second)
		tasks, err := s.listTerminals(ctx)
		cancel()
		if rpc, ok := errors.AsType[*codexRPCError](err); ok && rpc.Code == -32601 {
			return // This app-server doesn't implement background terminals.
		}
		if err != nil && retries < 3 {
			// Even the first list after a turn can fail transiently.
			next = time.After((250 * time.Millisecond) << retries)
			retries++
			continue
		}
		if err == nil {
			retries = 0
		}
		s.stateMu.Lock()
		changed := err == nil && !maps.Equal(s.terminals, tasks)
		if changed {
			s.terminals = tasks
		}
		next = nil
		if len(s.terminals) != 0 {
			next = time.After(2 * time.Second)
		}
		s.stateMu.Unlock()
		if changed {
			s.emit(AgentEvent{Kind: EventBackgroundWork, BackgroundWork: backgroundList(tasks)})
		}
	}
}

func (s *codexSession) listTerminals(ctx context.Context) (map[string]BackgroundWork, error) {
	s.stateMu.Lock()
	before, threadID := s.terminals, s.providerSessionID
	s.stateMu.Unlock()
	params := map[string]string{"threadId": threadID}
	tasks := make(map[string]BackgroundWork)
	for {
		raw, err := s.call(ctx, "thread/backgroundTerminals/list", params)
		if err != nil {
			return nil, err // Older app-servers lack both list and terminate.
		}
		var page struct {
			Data []struct {
				ItemID    string `json:"itemId"`
				ProcessID string `json:"processId"`
				Command   string `json:"command"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Data == nil {
			return nil, errors.New("invalid Codex terminal list")
		}
		for _, t := range page.Data {
			if t.ProcessID == "" || t.ItemID == "" {
				continue
			}
			w, known := before[t.ProcessID]
			if !known || w.itemID != t.ItemID {
				w = newBackgroundWork(t.Command)
				w.itemID = t.ItemID
				w.Endless = true // A terminal exit doesn't start another Codex turn.
			}
			tasks[t.ProcessID] = w
		}
		if page.Next == "" {
			return tasks, nil
		}
		params["cursor"] = page.Next
	}
}

func (s *codexSession) StopAllBackground(ctx context.Context) error {
	_, err := s.call(ctx, "thread/backgroundTerminals/clean", map[string]string{
		"threadId": s.ProviderSessionID(),
	})
	// Only the next list tells us which terminals actually ended.
	s.refreshTerminals()
	return err
}

func (s *codexSession) StopBackground(ctx context.Context, stopID string) error {
	s.stateMu.Lock()
	processID := taskID(s.terminals, stopID)
	s.stateMu.Unlock()
	if processID == "" {
		return nil
	}
	// A process ID may have been reused between polls. listTerminals
	// preserves the handle only when both processId and itemId match.
	current, err := s.listTerminals(ctx)
	if err != nil {
		return err
	}
	if current[processID].StopID != stopID {
		s.refreshTerminals()
		return nil
	}
	// Codex accepts only the processId, so the final check and termination
	// cannot be atomic.
	raw, err := s.call(ctx, "thread/backgroundTerminals/terminate", map[string]string{
		"threadId": s.ProviderSessionID(), "processId": processID,
	})
	s.refreshTerminals()
	if err != nil {
		return err
	}
	var result struct {
		Terminated bool `json:"terminated"`
	}
	if json.Unmarshal(raw, &result) != nil || !result.Terminated {
		// It may have exited between the last list and the click.
		if tasks, err := s.listTerminals(ctx); err != nil || taskID(tasks, stopID) != "" {
			return errors.New("Codex did not stop the terminal")
		}
	}
	return nil
}
