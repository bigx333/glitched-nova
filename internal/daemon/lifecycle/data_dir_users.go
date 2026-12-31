package lifecycle

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// databaseName is the file that a daemon has open from its start to its end, see
// store.Open.
const databaseName = "nova.sqlite"

// procDir is where Linux describes each process.
var procDir = "/proc"

// endingTime is how long a daemon that can't be looked at may take to end. One that
// ends gives up its memory first, and with it its name and its arguments, while it
// still has its files.
const endingTime = time.Second

// DataDirUsers returns the other processes that use dataDir as its daemon: who
// has its lock, and on Linux also the daemons whose lock isn't seen, whatever
// port they have, also while they end. One that only waits for the lock is none.
// It is an error if a daemon of this user that may be one of them can't be looked
// at and doesn't end.
//
// A daemon whose lock isn't seen is found by its database, or by the lock that it
// was started for this directory with. That does for a sandbox, where files get
// replaced: the hub always starts novad there with the same absolute path.
func DataDirUsers(dataDir string) ([]int, error) {
	held, holder, err := IsLockHeld(dataDir)
	if err != nil {
		return nil, err
	}
	var pids []int
	if held && holder != os.Getpid() {
		pids = append(pids, holder) // 0 for a moment, until the holder wrote it
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	database, err := os.Stat(filepath.Join(dir, databaseName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	lock, err := os.Stat(filepath.Join(dir, LockFileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	procs, _ := filepath.Glob(procDir + "/[0-9]*") // none but on Linux
	parents := map[int]int{}
	deadline := time.Now().Add(endingTime)
	for _, proc := range procs {
		pid, _ := strconv.Atoi(filepath.Base(proc))
		if pid == os.Getpid() || slices.Contains(pids, pid) || !mayBeDaemon(proc) {
			continue
		}
		uses, err := usesDataDir(proc, dir, database, lock)
		for err != nil && !HasEnded(pid) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
			uses, err = usesDataDir(proc, dir, database, lock)
		}
		if err != nil && HasEnded(pid) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("process %d may be a Nova daemon that uses %s, and it can't be looked at: %w", pid, dir, err)
		}
		if uses {
			pids, parents[pid] = append(pids, pid), statusNumber(proc, "PPid:")
		}
	}
	// A program that a daemon starts is a copy of it for a moment.
	all := slices.Clone(pids)
	return slices.DeleteFunc(pids, func(pid int) bool { return slices.Contains(all, parents[pid]) }), nil
}

// mayBeDaemon reports whether a process of this user is called like a daemon.
// Everybody can read that much.
func mayBeDaemon(proc string) bool {
	return slices.Contains([]string{"novad", "nova"}, commandName(proc)) && statusNumber(proc, "Uid:") == os.Getuid()
}

func commandName(proc string) string {
	name, _ := os.ReadFile(proc + "/comm")
	return strings.TrimSpace(string(name))
}

// runsDaemon reports whether a program runs a daemon with these arguments, as its
// main function decides that: nova only when told to, otherwise it is the app or a
// command, and novad also with nothing but options.
func runsDaemon(program string, args []string) bool {
	if len(args) > 0 && args[0] == "daemon" {
		return program == "novad" || program == "nova"
	}
	return program == "novad" && (len(args) == 0 || strings.HasPrefix(args[0], "-") &&
		!slices.Contains([]string{"--version", "-v", "--help", "-h"}, args[0]))
}

// statusNumber reads the first number of a line in a process's status, or -1.
func statusNumber(proc, line string) int {
	status, _ := os.ReadFile(proc + "/status")
	for l := range strings.Lines(string(status)) {
		if f := strings.Fields(l); len(f) > 1 && f[0] == line {
			if n, err := strconv.Atoi(f[1]); err == nil {
				return n
			}
		}
	}
	return -1
}

func usesDataDir(proc, dir string, database, lock os.FileInfo) (bool, error) {
	args, err := os.ReadFile(proc + "/cmdline") // Everybody can read this too.
	if err != nil {
		return false, err
	}
	program := commandName(proc)
	exe, err := os.Readlink(proc + "/exe")
	if err == nil {
		program = programName(exe)
	}
	if len(args) == 0 && program == "novad" {
		return false, errors.New("it has no arguments") // It ends, see endingTime.
	}
	argv := strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00")
	if !runsDaemon(program, argv[1:]) {
		return false, nil
	}
	var fds []os.DirEntry
	if err == nil {
		fds, err = os.ReadDir(proc + "/fd")
	}
	if err != nil && startedForAnother(argv, dir) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return slices.ContainsFunc(fds, func(fd os.DirEntry) bool {
		name := filepath.Join(proc, "fd", fd.Name())
		file, err := os.Stat(name)
		if err != nil {
			return false
		}
		if database != nil && os.SameFile(file, database) {
			return true
		}
		// It gives up its lock last, after its database.
		target, _ := os.Readlink(name)
		target = strings.TrimSuffix(target, " (deleted)")
		return filepath.Base(target) == LockFileName && filepath.Base(filepath.Dir(target)) == filepath.Base(dir) &&
			(lock == nil || !os.SameFile(file, lock)) && startedFor(string(args), dir)
	}), nil
}

// HasEnded reports whether a process has closed all its files, on Linux. One that
// nobody collects stays in the list as a zombie. Its first thread can be one
// while others still have the files.
func HasEnded(pid int) bool {
	proc := fmt.Sprintf("%s/%d", procDir, pid)
	stat, err := os.ReadFile(proc + "/stat")
	if err != nil {
		return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
	}
	// The name before the state can have anything in it.
	_, state, _ := strings.Cut(string(stat[bytes.LastIndexByte(stat, ')')+1:]), " ")
	threads, err := os.ReadDir(proc + "/task")
	return (strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")) && err == nil && len(threads) <= 1
}

// ProgramName is the name of the file that pid runs, also after an update
// deleted that. It is empty if that isn't known.
func ProgramName(pid int) string {
	exe, err := os.Readlink(fmt.Sprintf("%s/%d/exe", procDir, pid))
	if err != nil {
		return ""
	}
	return programName(exe)
}

func programName(exe string) string { return filepath.Base(strings.TrimSuffix(exe, " (deleted)")) }

// startedForAnother reports whether the arguments of a daemon name another data
// directory than dir for sure. A path that isn't absolute could be any.
func startedForAnother(argv []string, dir string) bool {
	named := ""
	for i, arg := range argv {
		name, value, ok := strings.Cut(arg, "=")
		if name != "--data-dir" && name != "-data-dir" {
			continue
		}
		if !ok && i+1 < len(argv) {
			value = argv[i+1]
		}
		named = value // The last one counts.
	}
	if !filepath.IsAbs(named) || filepath.Clean(named) == dir {
		return false
	}
	its, err := os.Stat(named)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	mine, err := os.Stat(dir)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return !os.SameFile(its, mine)
}

func startedFor(args, dir string) bool {
	return slices.ContainsFunc(strings.Split(args, "\x00"), func(arg string) bool {
		_, value, ok := strings.Cut(arg, "=")
		return filepath.Clean(arg) == dir || ok && filepath.Clean(value) == dir
	})
}
