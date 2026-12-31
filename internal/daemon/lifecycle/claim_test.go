package lifecycle

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClaimDataDir(t *testing.T) {
	for _, tc := range []struct {
		name     string
		taken    bool // the port
		locked   bool
		fallback bool
		held     bool // the error says that a daemon already runs
		inUse    bool
	}{
		{name: "free"},
		{name: "free, but the lock isn't", locked: true, held: true},
		{name: "a daemon has both", taken: true, locked: true, held: true, inUse: true},
		{name: "a daemon has both, with fallback", taken: true, locked: true, fallback: true, held: true, inUse: true},
		{name: "another program has the port", taken: true, inUse: true},
		{name: "another program has the port, with fallback", taken: true, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := t.TempDir(), "127.0.0.1:0"
			if tc.taken {
				ln, err := net.Listen("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				addr = ln.Addr().String()
			}
			if tc.locked { // by another process
				if err := os.WriteFile(filepath.Join(dir, LockFileName), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				defer holdLock(t, dir)()
			}
			claim, err := ClaimDataDir(t.Context(), dir, addr, tc.fallback, 50*time.Millisecond)
			defer claim.Release()
			if errors.Is(err, ErrLockAlreadyHeld) != tc.held || errors.Is(err, syscall.EADDRINUSE) != tc.inUse || (err == nil) != (claim != nil) {
				t.Fatalf("claim %v, error %v", claim, err)
			}
			if entries, _ := os.ReadDir(dir); claim == nil && !tc.locked && len(entries) != 0 {
				t.Errorf("it left %v", entries)
			}
			if claim == nil {
				return
			}
			if held, pid, _ := IsLockHeld(dir); !held || pid != os.Getpid() {
				t.Error("it doesn't have the lock")
			}
			at := claim.Listener.Addr().String()
			if ln, err := net.Listen("tcp", at); err == nil {
				_ = ln.Close()
				t.Error("it doesn't have the port")
			}
			claim.Release()
			if ln, err := net.Listen("tcp", at); err != nil {
				t.Errorf("the port isn't free after the release: %v", err)
			} else {
				_ = ln.Close()
			}
			if held, _, _ := IsLockHeld(dir); held {
				t.Error("the lock isn't free after the release")
			}
		})
	}
}

// A daemon without its port must not even make the data directory.
func TestClaimWithoutThePortMakesNoDataDir(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := filepath.Join(t.TempDir(), "data")
	if _, err := ClaimDataDir(t.Context(), dir, ln.Addr().String(), false, 0); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("error %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the data directory: %v", err)
	}
}

// holdLock has a process of its own hold the lock of dir until release is called.
func holdLock(t *testing.T, dir string) (release func()) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHoldLock$")
	cmd.Env = append(os.Environ(), "NOVA_TEST_HOLD_LOCK="+dir)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err == nil {
		_, err = out.Read(make([]byte, 1))
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
}

// TestHoldLock isn't a test: it is the process of holdLock.
func TestHoldLock(t *testing.T) {
	dir := os.Getenv("NOVA_TEST_HOLD_LOCK")
	if dir == "" {
		t.Skip("only runs for holdLock")
	}
	if _, err := AcquireLock(dir); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("held")
	time.Sleep(5 * time.Minute) // Without cgo, Go ends a process that waits for nothing.
}

// A daemon of this user that can't be looked at could be one that uses the
// directory. A start says so, and changes nothing.
func TestStartFailsIfADaemonCanNotBeLookedAt(t *testing.T) {
	orig := procDir
	t.Cleanup(func() { procDir = orig })
	own, other := os.Getuid(), os.Getuid()+1
	for _, tc := range []struct {
		name, comm string
		uid        int
		exe, args  string // no exe: it can't be read
		noFds      bool   // they can't be read
		wantErr    bool
	}{
		{name: "its program can't be read", comm: "novad", uid: own, args: "novad\x00daemon", wantErr: true},
		{name: "of this directory", comm: "novad", uid: own, args: "novad\x00daemon\x00--data-dir\x00{dir}\x00", wantErr: true},
		{name: "of this directory, named differently", comm: "novad", uid: own, args: "novad\x00daemon\x00--data-dir={link}/data\x00", wantErr: true},
		{name: "of a relative directory", comm: "novad", uid: own, args: "novad\x00daemon\x00--data-dir\x00data\x00", wantErr: true},
		{name: "of another directory", comm: "novad", uid: own, args: "novad\x00daemon\x00--data-dir\x00{link}\x00"},
		{name: "of one that is gone", comm: "novad", uid: own, args: "novad\x00--data-dir=/x/gone\x00"},
		{name: "not a daemon, and its program can't be read", comm: "novad", uid: own, args: "novad\x00mcp\x00"},
		{name: "without arguments", comm: "novad", uid: own, args: "novad\x00", wantErr: true},
		{name: "asked for its version", comm: "novad", uid: own, args: "novad\x00--version\x00"},
		{name: "the app", comm: "nova", uid: own, args: "nova\x00"},
		{name: "the app with an option", comm: "nova", uid: own, args: "nova\x00--dev\x00"},
		{name: "the app, and its files can't be read", comm: "nova", uid: own, exe: "/x/nova", args: "nova\x00--dev\x00", noFds: true},
		{name: "the app without its memory", comm: "nova", uid: own},
		{name: "a command of the app", comm: "nova", uid: own, args: "nova\x00status\x00--dev\x00"},
		{name: "a daemon of the app", comm: "nova", uid: own, args: "nova\x00daemon\x00--dev\x00", wantErr: true},
		{name: "without its memory", comm: "novad", uid: own, exe: "/x/novad", wantErr: true},
		{name: "its files can't be read", comm: "novad", uid: own, exe: "/x/novad", args: "novad\x00daemon", noFds: true, wantErr: true},
		{name: "of another user", comm: "novad", uid: other},
		{name: "another program", comm: "python3", uid: own},
		{name: "not a daemon", comm: "novad", uid: own, exe: "/x/novad", args: "novad\x00mcp", noFds: true},
		{name: "called like one", comm: "novad", uid: own, exe: "/x/novad-helper", args: "novad\x00daemon", noFds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procDir = t.TempDir()
			proc := filepath.Join(procDir, "7")
			dir, link := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "link")
			if err := errors.Join(os.Mkdir(dir, 0o700), os.Symlink(filepath.Dir(dir), link)); err != nil {
				t.Fatal(err)
			}
			tc.args = strings.NewReplacer("{dir}", dir, "{link}", link).Replace(tc.args)
			files := map[string]string{"comm": tc.comm + "\n", "status": fmt.Sprintf("Name:\t%s\nPPid:\t1\nUid:\t%d\t%d\n", tc.comm, tc.uid, tc.uid), "cmdline": tc.args, "stat": "7 (" + tc.comm + ") S 1"}
			if err := os.Mkdir(proc, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.exe == "" {
				files["exe"] = "" // Not a link, so reading it as one fails.
			} else if err := os.Symlink(tc.exe, filepath.Join(proc, "exe")); err != nil {
				t.Fatal(err)
			}
			if tc.noFds {
				files["fd"] = "" // the same
			}
			for name, text := range files {
				if err := os.WriteFile(filepath.Join(proc, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			claim, err := ClaimDataDir(t.Context(), dir, "127.0.0.1:0", false, 0)
			claim.Release()
			if (err != nil) != tc.wantErr || err != nil && !strings.Contains(err.Error(), "can't be looked at") {
				t.Errorf("error %v", err)
			}
			if files, err := os.ReadDir(dir); err != nil || tc.wantErr && len(files) > 0 {
				t.Errorf("the data directory has %v, error %v", files, err)
			}
		})
	}
}

// One waits for the lock while its file is replaced. Once the old one is free, it
// has to get the lock that everybody else sees.
func TestLockIsOfTheFileThatOthersSee(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, LockFileName)
	first, err := AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		lock *InstanceLock
		err  error
	}
	got := make(chan result, 1)
	go func() {
		lock, err := AcquireLockWithRetry(dir, 10000, time.Millisecond)
		got <- result{lock, err}
	}()
	for deadline := time.Now().Add(10 * time.Second); opened(t, path) < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it doesn't wait")
		}
	}
	if err := os.WriteFile(path+".new", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	_ = first.Unlock()
	second := <-got
	if second.err != nil {
		t.Fatal(second.err)
	}
	defer second.lock.Unlock()
	if held, pid, err := IsLockHeld(dir); !held || pid != os.Getpid() || err != nil {
		t.Errorf("others see it held %v by %d, %v", held, pid, err)
	}
}

// opened counts how often this process has the file at path open.
func opened(t *testing.T, path string) (n int) {
	t.Helper()
	want, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for fd := range 1024 {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Ino == want.Sys().(*syscall.Stat_t).Ino && st.Dev == want.Sys().(*syscall.Stat_t).Dev {
			n++
		}
	}
	return n
}
