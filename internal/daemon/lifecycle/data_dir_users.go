package lifecycle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// databaseName is the file that a daemon has open from its start to its end, see
// store.Open.
const databaseName = "nova.sqlite"

// DataDirUsers returns the other processes that use dataDir as its daemon: who
// has its lock, and on Linux also the daemons whose lock isn't seen, whatever
// port they have, also while they end. One that only waits for the lock is none.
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
	procs, _ := filepath.Glob("/proc/[0-9]*") // none but on Linux
	for _, proc := range procs {
		pid, _ := strconv.Atoi(filepath.Base(proc))
		if pid == os.Getpid() || slices.Contains(pids, pid) || !slices.Contains([]string{"novad", "nova"}, ProgramName(pid)) {
			continue
		}
		fds, err := os.ReadDir(proc + "/fd")
		if errors.Is(err, os.ErrNotExist) {
			continue // It has ended.
		} else if err != nil {
			return nil, fmt.Errorf("it isn't clear what process %d uses: %w", pid, err)
		}
		if slices.ContainsFunc(fds, func(fd os.DirEntry) bool {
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
				(lock == nil || !os.SameFile(file, lock)) && startedFor(proc, dir)
		}) {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// ProgramName is the name of the file that pid runs, also after an update
// deleted that. It is empty if that isn't known.
func ProgramName(pid int) string {
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return ""
	}
	return filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
}

func startedFor(proc, dir string) bool {
	args, _ := os.ReadFile(proc + "/cmdline")
	return slices.ContainsFunc(strings.Split(string(args), "\x00"), func(arg string) bool {
		_, value, ok := strings.Cut(arg, "=")
		return filepath.Clean(arg) == dir || ok && filepath.Clean(value) == dir
	})
}
