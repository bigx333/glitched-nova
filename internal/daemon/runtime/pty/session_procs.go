package pty

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"glitched-nova/internal/protocol"
)

type proc struct {
	pid, pgid int
	name      string
	front     bool // of the group that has the terminal
}

// sessionProcs lists the processes of each session, by the process that leads
// it: a shell leads one, and whatever it starts stays in it, also with "&".
func sessionProcs() map[int][]proc {
	out, err := exec.Command("ps", "-axo", "pid=,pgid=,stat=,comm=").Output()
	if err != nil {
		return nil
	}
	bySession := make(map[int][]proc)
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || strings.HasPrefix(f[2], "Z") {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		pgid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		sid, err := unix.Getsid(pid)
		if err != nil {
			continue
		}
		name := strings.TrimPrefix(filepath.Base(strings.Join(f[3:], " ")), "-")
		bySession[sid] = append(bySession[sid], proc{pid: pid, pgid: pgid, name: name, front: strings.Contains(f[2], "+")})
	}
	return bySession
}

// nameForeground tells of each shell what runs in it: the program in front, or
// else one that it started in the background.
func nameForeground(sessions []protocol.TerminalSession) {
	var procs map[int][]proc
	for i := range sessions {
		s := &sessions[i]
		if !s.Running || s.PID <= 1 {
			continue
		}
		if procs == nil {
			procs = sessionProcs()
		}
		for _, p := range procs[s.PID] {
			if p.pid != s.PID && (s.Foreground == "" || p.front) {
				s.Foreground = p.name
				if p.front {
					break
				}
			}
		}
	}
}

// terminateSession ends the shell pid and all that it started, also what runs
// in a process group of its own, as a server started with "&" does.
func terminateSession(pid int) error {
	// kill(-1) would signal every process of the user.
	if pid <= 1 {
		return nil
	}
	// creack/pty starts the shell with Setsid, so it leads a session and a group.
	groups := map[int]bool{pid: true}
	for _, p := range sessionProcs()[pid] {
		if p.pgid > 1 {
			groups[p.pgid] = true
		}
	}
	signal := func(sig syscall.Signal) (left bool) {
		for g := range groups {
			if err := syscall.Kill(-g, sig); err != nil {
				delete(groups, g)
			}
		}
		return len(groups) > 0
	}
	signal(syscall.SIGTERM)
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if !signal(0) {
			return nil
		}
	}
	signal(syscall.SIGKILL)
	return nil
}
