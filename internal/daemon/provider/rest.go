package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SessionRights is what the user allowed for the rest of a session, as far as
// Nova itself keeps it. The session that resumes this one gets it.
type SessionRights struct {
	Allowed []string `json:"allowed,omitempty"` // Tools that Nova allows without asking.
	// Mode is the agent's own name for the permission mode it went to, as
	// when a plan was approved; empty for the thread's.
	Mode string `json:"mode,omitempty"`
}

// Resting says whether a session with nothing to do can be ended, and
// resumed later without a loss.
type Resting struct {
	Why    string // What speaks against it; empty if it can end.
	Rights SessionRights
}

// Rester is a session that can say what ending it would lose.
type Rester interface {
	Rest() Resting
}

const (
	whyGranted = "the user allowed it something for the session" // Only the agent's process knows.
	whyTask    = "a task of it runs in the background"
	whyTimer   = "it has set itself a time to go on"

	// claudeWakeLimit is the most ScheduleWakeup waits, and a little more.
	claudeWakeLimit = 61 * time.Minute
	// toolStartSlack allows for a tool that began before Nova heard of it,
	// and for a process list that knows whole seconds only.
	toolStartSlack = 2 * time.Second
)

func (s *claudeSession) Rest() Resting {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	switch {
	case len(s.tasks) > 0:
		return Resting{Why: whyTask}
	case s.crons > 0 || time.Now().Before(s.wakesUntil):
		return Resting{Why: whyTimer}
	case s.granted:
		return Resting{Why: whyGranted}
	}
	return Resting{Rights: SessionRights{Allowed: slices.Sorted(maps.Keys(s.allowedTools)), Mode: s.grantedMode}}
}

func (s *codexSession) Rest() Resting {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.granted {
		return Resting{Why: whyGranted}
	}
	return Resting{}
}

func (s *acpSession) Rest() Resting {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.granted {
		return Resting{Why: whyGranted}
	}
	return Resting{}
}

// followTask keeps track of the background tasks Claude Code tells of. Newer
// versions tell the whole list with each change.
func (s *claudeSession) followTask(raw []byte) {
	var f struct {
		Subtype string `json:"subtype"`
		TaskID  string `json:"task_id"`
		Patch   struct {
			Status string `json:"status"`
		} `json:"patch"`
		Tasks []struct {
			TaskID string `json:"task_id"`
		} `json:"tasks"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.tasks == nil {
		s.tasks = make(map[string]bool)
	}
	switch f.Subtype {
	case "background_tasks_changed":
		clear(s.tasks)
		for _, t := range f.Tasks {
			s.tasks[t.TaskID] = true
		}
	case "task_started":
		if f.TaskID != "" {
			s.tasks[f.TaskID] = true
		}
	case "task_notification":
		delete(s.tasks, f.TaskID)
	case "task_updated":
		switch f.Patch.Status {
		case "completed", "failed", "stopped", "killed", "cancelled":
			delete(s.tasks, f.TaskID)
		}
	}
}

// followTimerLocked takes note of a tool by which Claude Code goes on by
// itself later. Its process keeps the time.
func (s *claudeSession) followTimerLocked(tool string) {
	switch tool {
	case "ScheduleWakeup":
		s.wakesUntil = time.Now().Add(claudeWakeLimit)
	case "CronCreate":
		s.crons++
	case "CronDelete":
		s.crons = max(0, s.crons-1)
	}
}

// noteRightsLocked takes note of what an answer allows the session from now
// on. What isn't for the session only is in the settings, where the next
// process finds it.
func (s *claudeSession) noteRightsLocked(updates any) {
	raw, _ := json.Marshal(updates)
	var all []struct {
		Type        string `json:"type"`
		Destination string `json:"destination"`
		Mode        string `json:"mode"`
		Rules       []struct {
			ToolName string `json:"toolName"`
		} `json:"rules"`
	}
	if json.Unmarshal(raw, &all) != nil {
		s.granted = true
		return
	}
	for _, u := range all {
		if u.Destination != "session" {
			continue
		}
		switch u.Type {
		case "setMode":
			s.grantedMode = u.Mode
		case "addRules":
			for _, r := range u.Rules {
				if !s.allowedTools[strings.TrimSpace(r.ToolName)] {
					s.granted = true
				}
			}
		default:
			s.granted = true
		}
	}
}

// LeftRunning reports whether something that the agent started with its tools
// still runs: a process below it or in its group that began after since, when
// the first tool did. The agent's own helpers, such as MCP servers, are older.
func (tc *TurnControl) LeftRunning(ctx context.Context, since time.Time) (bool, error) {
	pid, pgid := tc.PID(), tc.PGID()
	if pid <= 0 || since.IsZero() {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=,lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("list processes: %w", err)
	}
	return leftRunning(out, pid, pgid, since)
}

func leftRunning(list []byte, pid, pgid int, since time.Time) (bool, error) {
	type process struct {
		pid, pgid int
		began     time.Time
	}
	below := make(map[int][]process)
	var group []process
	found := false
	for lines := bufio.NewScanner(bytes.NewReader(list)); lines.Scan(); {
		f := strings.Fields(lines.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 9 {
			return false, fmt.Errorf("list processes: unknown line %q", lines.Text())
		}
		var n [3]int
		for i := range n {
			v, err := strconv.Atoi(f[i])
			if err != nil {
				return false, fmt.Errorf("list processes: %w", err)
			}
			n[i] = v
		}
		began, err := time.ParseInLocation("Jan 2 15:04:05 2006", strings.Join(f[5:], " "), time.Local)
		if err != nil {
			return false, fmt.Errorf("list processes: %w", err)
		}
		p := process{pid: n[0], pgid: n[2], began: began}
		found = found || p.pid == pid
		if strings.HasPrefix(f[3], "Z") {
			continue // It has ended. Linux lists it until its parent asks how.
		}
		below[n[1]] = append(below[n[1]], p)
		if p.pgid == pgid {
			group = append(group, p)
		}
	}
	if !found {
		return false, fmt.Errorf("list processes: the agent %d isn't there", pid)
	}
	seen := map[int]bool{pid: true}
	for todo := append(group, below[pid]...); len(todo) > 0; {
		p := todo[0]
		todo = todo[1:]
		if seen[p.pid] {
			continue
		}
		seen[p.pid] = true
		if !p.began.Before(since.Add(-toolStartSlack)) {
			return true, nil
		}
		todo = append(todo, below[p.pid]...)
	}
	return false, nil
}
