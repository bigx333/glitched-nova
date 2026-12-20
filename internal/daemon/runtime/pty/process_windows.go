package pty

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"unsafe"

	"glitched-nova/internal/daemon/winjob"
	"golang.org/x/sys/windows"
)

type terminal struct {
	pid           int
	input, output *os.File
	mu            sync.Mutex
	console, job  windows.Handle
	done          chan error
}

func (t *terminal) Read(p []byte) (int, error)  { return t.output.Read(p) }
func (t *terminal) Write(p []byte) (int, error) { return t.input.Write(p) }
func (t *terminal) Close() error                { return errors.Join(t.output.Close(), t.input.Close()) }
func (t *terminal) wait() error                 { return <-t.done }

func (t *terminal) kill() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return nil
	}
	return windows.TerminateJobObject(t.job, 1)
}

func (t *terminal) resize(cols, rows int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.console == 0 {
		return ErrSessionClosed
	}
	return windows.ResizePseudoConsole(t.console, windows.Coord{X: int16(cols), Y: int16(rows)})
}

func startTerminal(cmd *exec.Cmd, cols, rows int) (term *terminal, err error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	path, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(cmd.Args))
	if err != nil {
		return nil, err
	}
	dir, err := windows.UTF16PtrFromString(cmd.Dir)
	if err != nil {
		return nil, err
	}
	var env []uint16
	for _, kv := range cmd.Env {
		entry, e := windows.UTF16FromString(kv)
		if e != nil {
			return nil, e
		}
		env = append(env, entry...)
	}
	env = append(env, 0)
	in, input, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	defer func() {
		if err != nil {
			input.Close()
		}
	}()
	output, out, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer out.Close()
	defer func() {
		if err != nil {
			output.Close()
		}
	}()
	job, err := winjob.New()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			windows.CloseHandle(job)
		}
	}()
	if e := windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole").Find(); e != nil {
		return nil, errors.New("ConPTY requires Windows 10 version 1809 or later")
	}
	var console windows.Handle
	if err = windows.CreatePseudoConsole(windows.Coord{X: int16(cols), Y: int16(rows)}, windows.Handle(in.Fd()), windows.Handle(out.Fd()), 0, &console); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			windows.ClosePseudoConsole(console)
		}
	}()
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	// The pseudoconsole attribute takes the opaque HPCON value directly.
	if err = attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		return nil, err
	}
	const procThreadAttributeJobList = 0x0002000d
	if err = attrs.Update(procThreadAttributeJobList, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return nil, err
	}
	var si windows.StartupInfoEx
	// Leave standard handles empty for ConPTY to populate. Otherwise
	// redirected daemon handles can override terminal input and output.
	si.Flags = windows.STARTF_USESTDHANDLES
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()
	var pi windows.ProcessInformation
	if err = windows.CreateProcess(path, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], dir, &si.StartupInfo, &pi); err != nil {
		return nil, err
	}
	windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	proc, err := os.FindProcess(int(pi.ProcessId))
	if err != nil {
		return nil, err
	}
	term = &terminal{pid: proc.Pid, input: input, output: output, job: job, console: console, done: make(chan error, 1)}
	go term.reap(proc)
	return term, nil
}

// Close ConPTY while the output reader is still draining. Waiting for EOF
// before closing the console would deadlock on older Windows releases.
func (t *terminal) reap(proc *os.Process) {
	state, err := proc.Wait()
	if err == nil && !state.Success() {
		err = &exec.ExitError{ProcessState: state}
	}
	t.mu.Lock()
	console := t.console
	t.console = 0
	windows.CloseHandle(t.job)
	t.job = 0
	t.mu.Unlock()
	windows.ClosePseudoConsole(console)
	t.done <- err
}
