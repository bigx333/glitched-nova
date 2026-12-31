package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

// envTestNovad makes the test binary a novad: "real", or one that answers
// /healthz as it says: "ready", "busy" (not ready), "silent" (no answer), "nobody"
// (without its PID), or "leaves" (ready, but it gives up its lock first) and
// "passes" (and waits until another process has it). After that, "?" is for one
// without the data directory's lock, "!" for one that doesn't stop, and "+" for
// one that is still starting. "~" is for one whose lock and database are open, but
// whose lock isn't seen, and "^" for one that has closed the database already. "%"
// is for one that gives up its lock and its port, but doesn't stop, and "&" for one
// that gives up only its port.
const envTestNovad = "NOVAD_TEST_RUN_AS"

func TestMain(m *testing.M) {
	switch as := os.Getenv(envTestNovad); as {
	case "":
		os.Exit(m.Run())
	case "real":
		main()
	default:
		actAsNovad(as)
	}
}

func actAsNovad(as string) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	df, _ := parseDaemonFlags(os.Args[2:], os.Stderr, os.Stderr)
	answer := strings.TrimRight(as, "?!+~^%&")
	locked := df.dataDir
	if strings.HasSuffix(as, "+") {
		locked = filepath.Join(df.dataDir, "novad-starts")
	}
	var lock *lifecycle.InstanceLock
	if !strings.HasSuffix(as, "?") { // hasn't locked anything yet
		var err error
		if lock, err = lifecycle.AcquireLock(locked); err != nil {
			panic(err)
		}
	}
	if strings.HasSuffix(as, "~") || strings.HasSuffix(as, "^") {
		file := filepath.Join(locked, lifecycle.LockFileName)
		err := os.Remove(file)
		if err == nil && strings.HasSuffix(as, "~") {
			_, err = syscall.Open(filepath.Join(locked, "nova.sqlite"), syscall.O_CREAT|syscall.O_RDWR, 0o600)
		}
		if err = errors.Join(err, os.WriteFile(file, nil, 0o600)); err != nil {
			panic(err)
		}
	}
	if df.remoteTokenEnv == "NO_LISTENER" {
		df.listen = ""
	}
	ln, err := net.Listen("tcp", cmp.Or(df.listen, "127.0.0.1:0"))
	if err != nil {
		panic(err)
	}
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
			panic("asked for more than its health")
		}
		pid := os.Getpid()
		switch answer {
		case "silent":
			<-r.Context().Done()
			return
		case "nobody":
			pid = 0
		case "leaves", "passes":
			_ = lock.Unlock()
			for held := answer == "leaves"; !held; time.Sleep(time.Millisecond) {
				_, holder, _ := lifecycle.IsLockHeld(df.dataDir)
				held = holder != 0 && holder != pid
			}
		}
		_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: answer != "busy", PID: pid})
	}))
	fmt.Println("up")
	<-stop
	if strings.HasSuffix(as, "%") {
		_, _ = lock.Unlock(), ln.Close()
	} else if strings.HasSuffix(as, "&") {
		_ = ln.Close()
	}
	if strings.ContainsAny(as, "!%&") { // doesn't stop
		select {}
	}
}

func startNovad(t *testing.T, cwd, exe, as string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(exe, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), envTestNovad+"="+as, "GORACE=atexit_sleep_ms=0")
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := out.Read(make([]byte, 3)); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// take is takeOver, without what the caller has to give up.
func take(t *testing.T, dir, addr, staged, active string) (kept bool, err error) {
	t.Helper()
	return takeOr(t, dir, addr, staged, active, false)
}

func takeOr(t *testing.T, dir, addr, staged, active string, endHung bool) (kept bool, err error) {
	t.Helper()
	claim, lock, err := takeOver(t.Context(), dir, addr, staged, active, endHung)
	claim.Release()
	_ = lock.Unlock()
	return claim == nil && err == nil, err
}

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// freeAddr is an address for a process that is about to start. Until then,
// another test could get its port by asking for any, or by connecting to
// something. The system takes the ports for that from a range, so this one is
// from below it, if possible. It is free on every address of this machine.
func freeAddr(t *testing.T) string {
	t.Helper()
	first := 0
	if ports, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		_, _ = fmt.Sscan(string(ports), &first)
	}
	const tries = 100
	for try := range tries + 1 {
		port := 0
		if first > 12000 && try < tries {
			port = first - 1 - rand.IntN(10000)
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
			defer ln.Close()
			return net.JoinHostPort("127.0.0.1", portOf(ln.Addr().String()))
		}
	}
	t.Fatal("no free port")
	return ""
}

// needsProc also returns a copy of this test binary that is called novad, and one
// that differs in a byte without a meaning, for a novad of another version. Every
// data directory here is a new one, so that no real novad of this machine is ever
// found.
func needsProc(t *testing.T) (exe, otherVersion string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("sandboxes run Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	write := func() string {
		file := filepath.Join(t.TempDir(), "novad")
		if err := os.WriteFile(file, data, 0o755); err != nil {
			t.Fatal(err)
		}
		return file
	}
	exe = write()
	data[15] ^= 1 // the last one of the ELF header's padding
	return exe, write()
}

func TestTakeOver(t *testing.T) {
	exe, otherVersion := needsProc(t)
	origStop, origStart, origAsk := oldNovadStopTimeout, otherStartTimeout, askNovadTimeout
	oldNovadStopTimeout, otherStartTimeout, askNovadTimeout = time.Second, 100*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { oldNovadStopTimeout, otherStartTimeout, askNovadTimeout = origStop, origStart, origAsk })
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1") // is never asked
	const (
		token   = "the-hubs-token"
		unclear = "running but doesn't answer. Stop and start the sandbox"
	)
	copyOf := func(t *testing.T, exe string) string {
		data, err := os.ReadFile(exe)
		file := filepath.Join(t.TempDir(), "novad")
		if err = errors.Join(err, os.WriteFile(file, data, 0o755)); err != nil {
			t.Fatal(err)
		}
		return file
	}
	helper := copyOf(t, otherVersion) + "-helper"
	if err := os.Rename(strings.TrimSuffix(helper, "-helper"), helper); err != nil {
		t.Fatal(err)
	}
	usual := []string{"daemon", "--data-dir", "{dir}", "--listen", "{addr}", "--remote-token-file", "{dir}/remote-token"}
	takingOver := append(slices.Clone(usual), "--take-over", "x")

	for _, tc := range []struct {
		name, exe, as string
		active        string   // the token in the file; "old" if empty
		args          []string // {dir}, {addr} and {port} are replaced
		kept          bool
		fails         string // the error
		leave         bool   // the process goes on, and isn't kept as the novad
		reinstalled   bool   // its program's file was replaced since it started
		tokenIs       string // what became of the token's file since then: "gone", "a directory" or "a loop"
	}{
		{name: "uses the token", as: "ready", active: token, kept: true},
		{name: "written differently", as: "ready", active: token, args: []string{"daemon", "--listen={addr}", "--data-dir=data/", "--remote-token-file= data/../data/remote-token "}, kept: true},
		{name: "without the subcommand", as: "ready", active: token, args: append([]string{"--dev=false"}, usual[1:]...), kept: true},
		{name: "itself took over", as: "ready", active: token, args: takingOver, kept: true},
		{name: "on every address", as: "ready", active: token, args: []string{"daemon", "--data-dir", "{dir}", "--listen", ":{port}", "--remote-token-file", "{dir}/remote-token"}, kept: true},
		{name: "has another token", as: "ready"},
		{name: "itself took over and has another token", as: "ready", args: takingOver},
		{name: "reads its token elsewhere", as: "ready", active: token, args: []string{"daemon", "--data-dir", "{dir}", "--listen", "{addr}", "--remote-token-file", "{dir}/another"}},
		{name: "reads no token", as: "ready", active: token, args: []string{"daemon", "--data-dir", "{dir}", "--listen", "{addr}"}},
		{name: "another version", exe: otherVersion, as: "silent", active: token},
		{name: "installed again", as: "ready", active: token, reinstalled: true, kept: true},
		{name: "installed again and has another token", as: "ready", reinstalled: true},
		{name: "another version installed since", exe: otherVersion, as: "silent", active: token, reinstalled: true},
		{name: "its token's file is gone", as: "ready", active: token, tokenIs: "gone"},
		{name: "its token can't be read", as: "ready", active: token, tokenIs: "a directory", fails: "isn't clear which token", leave: true},
		{name: "its token's file can't be looked at", as: "ready", active: token, tokenIs: "a loop", fails: "isn't clear which token", leave: true},
		{name: "has no lock", as: "ready?", active: token, fails: "address already in use", leave: true},
		{name: "has no lock and another token", as: "ready?", fails: "address already in use", leave: true},
		{name: "has a lock that isn't seen", as: "ready~", active: token, kept: true},
		{name: "has a lock that isn't seen, and another token", as: "ready~"},
		{name: "another version has a lock that isn't seen", exe: otherVersion, as: "silent~", active: token},
		{name: "has a lock that isn't seen, and doesn't answer", as: "silent~", fails: unclear, leave: true},
		{name: "another program with its arguments", exe: helper, as: "ready", fails: "it isn't clear what it is", leave: true},
		{name: "isn't ready", as: "busy", active: token, fails: unclear, leave: true},
		{name: "isn't ready and has another token", as: "busy", fails: unclear, leave: true},
		{name: "is too slow", as: "silent", fails: unclear, leave: true},
		{name: "doesn't say who it is", as: "nobody", active: token, fails: unclear, leave: true},
		{name: "gives up its lock", as: "leaves", active: token, fails: "by something else meanwhile. Try again", leave: true},
		{name: "gives up its lock and has another token", as: "leaves", fails: "by something else meanwhile. Try again", leave: true},
		{name: "another data directory", as: "ready", active: token, args: []string{"daemon", "--data-dir", "{dir}2", "--listen", "{addr}", "--remote-token-file", "{dir}/remote-token"}, fails: "address already in use", leave: true},
		{name: "doesn't stop", as: "ready!", fails: "did not stop within 1s, so no new one was started: process {pid} still runs", leave: true},
		{name: "gives up everything, but doesn't stop", as: "ready%", fails: "did not stop within 1s, so no new one was started: process {pid} still runs", leave: true},
		{name: "is starting", as: "busy+", args: takingOver, fails: "still starting. Try again later, or stop and start the sandbox if that doesn't help: daemon lock already held (pid {pid})", leave: true},
		{name: "under another program", as: "ready", active: token, args: []string{"serve", "--listen", "{addr}", "--data-dir", "{dir}", "--remote-token-file", "{dir}/remote-token"}, fails: "process {pid} uses", leave: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
			active, starts := filepath.Join(dir, "remote-token"), filepath.Join(dir, "novad-starts")
			staged, before := filepath.Join(starts, "1"), cmp.Or(tc.active, "old")
			for file, tok := range map[string]string{active: before, staged: token, filepath.Join(dir, "another"): token} {
				if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
					t.Fatal(err)
				}
			}
			if tc.exe == "" {
				tc.exe = exe
			}
			if tc.args == nil {
				tc.args = usual
			}
			var args []string
			for _, arg := range tc.args {
				args = append(args, strings.NewReplacer("{dir}", dir, "{addr}", addr, "{port}", portOf(addr)).Replace(arg))
			}
			if tc.reinstalled {
				tc.exe = copyOf(t, tc.exe)
			}
			old := startNovad(t, filepath.Dir(dir), tc.exe, tc.as, args...)
			if tc.reinstalled {
				if err := os.Rename(copyOf(t, exe), tc.exe); err != nil {
					t.Fatal(err)
				}
			}
			if tc.tokenIs != "" {
				err := os.Remove(active)
				switch tc.tokenIs {
				case "a directory":
					err = errors.Join(err, os.Mkdir(active, 0o700))
				case "a loop":
					err = errors.Join(err, os.Symlink(active, active))
				}
				if err != nil {
					t.Fatal(err)
				}
			}

			claim, lock, err := takeOver(t.Context(), dir, addr, staged, " "+active, false)
			kept := claim == nil && err == nil
			fails := strings.ReplaceAll(tc.fails, "{pid}", fmt.Sprint(old.Process.Pid))
			if kept != tc.kept || (err != nil) != (fails != "") || err != nil && !strings.Contains(err.Error(), fails) {
				t.Errorf("kept %v, error %v", kept, err)
			}
			if held, _, _ := lifecycle.IsLockHeld(starts); !held {
				t.Error("other starts don't have to wait")
			}
			if held, holder, _ := lifecycle.IsLockHeld(dir); claim != nil && (!held || holder != os.Getpid()) {
				t.Error("it doesn't have the lock that it claims")
			}
			claim.Release()
			_ = lock.Unlock()
			want := token
			if tc.fails != "" {
				want = before
				if tc.tokenIs != "" {
					want = "" // it stays as it is
				}
			}
			if got, _ := lifecycle.ReadToken(active); got != want {
				t.Errorf("the active token is %q, want %q", got, want)
			}
			exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", old.Process.Pid))
			if alive := err == nil && exe != ""; alive != (tc.leave || tc.kept) {
				t.Errorf("the old one runs: %v", alive)
			}
		})
	}
}

// The lock can go to another process between the look at its holder and the
// decision. Neither is stopped then.
func TestTakeOverLeavesANewHolderAlone(t *testing.T) {
	exe, _ := needsProc(t)
	for _, before := range []string{"old", "new"} {
		dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
		active, staged := filepath.Join(dir, "remote-token"), filepath.Join(dir, "novad-starts", "1")
		for file, tok := range map[string]string{active: before, staged: "new"} {
			if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active}
		old := startNovad(t, dir, exe, "passes", args...)
		next := exec.Command(exe, "daemon", "--data-dir", dir, "--remote-token-file", active)
		next.Env = append(os.Environ(), envTestNovad+"=ready", "GORACE=atexit_sleep_ms=0")
		if err := next.Start(); err != nil { // it waits for the lock
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = next.Process.Kill(); _ = next.Wait() })
		kept, err := take(t, dir, addr, staged, active)
		if kept || err == nil || !strings.Contains(err.Error(), "by something else meanwhile") {
			t.Errorf("%s: kept %v, error %v", before, kept, err)
		}
		if held, pid, _ := lifecycle.IsLockHeld(dir); !held || pid != next.Process.Pid {
			t.Errorf("%s: the lock is held %v by %d, want by %d", before, held, pid, next.Process.Pid)
		}
		if exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", old.Process.Pid)); exe == "" {
			t.Errorf("%s: the first one was stopped", before)
		}
		if got, _ := lifecycle.ReadToken(active); got != before {
			t.Errorf("the active token is %q, want %q", got, before)
		}
	}
}

// Another program can have the port, also one that says it is novad. It learns
// nothing, and the novad that has the lock is left alone.
func TestTakeOverDoesNotTrustAnotherProgram(t *testing.T) {
	exe, _ := needsProc(t)
	for _, reply := range []string{`401 `, `200 {"ready":true}`, `200 {"ready":true,"pid":1}`, `200 {"ticket":"t"}`} {
		for _, before := range []string{"old", "new"} {
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, fmt.Sprint(r.Method, " ", r.URL, " ", r.Header["Authorization"]))
				status, body, _ := strings.Cut(reply, " ")
				n, _ := strconv.Atoi(status)
				w.WriteHeader(n)
				_, _ = w.Write([]byte(body))
			}))
			dir, addr := filepath.Join(t.TempDir(), "data"), srv.Listener.Addr().String()
			staged, active := filepath.Join(dir, "novad-starts", "1"), filepath.Join(dir, "remote-token")
			for file, tok := range map[string]string{active: before, staged: "new"} {
				if err := lifecycle.WriteRemoteToken(file, tok); err != nil {
					t.Fatal(err)
				}
			}
			// It is told to listen there, but doesn't yet.
			old := startNovad(t, dir, exe, "ready", "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active, "--remote-token-env", "NO_LISTENER")
			kept, err := take(t, dir, addr, staged, active)
			srv.Close()
			if kept || err == nil || !strings.Contains(err.Error(), "running but doesn't answer") {
				t.Errorf("%s, %s: kept %v, error %v", reply, before, kept, err)
			}
			if !slices.Equal(asked, []string{"GET /healthz []"}) {
				t.Errorf("%s, %s: the other program was asked %q", reply, before, asked)
			}
			if held, pid, _ := lifecycle.IsLockHeld(dir); !held || pid != old.Process.Pid {
				t.Errorf("%s, %s: the novad was stopped", reply, before)
			}
			if got, _ := lifecycle.ReadToken(active); got != before {
				t.Errorf("%s: the active token is %q, want %q", reply, got, before)
			}
		}
	}
}

// ticketStatus asks the novad at addr for a ticket.
func ticketStatus(t *testing.T, addr, token string) int {
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/api/ws-ticket", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// novadsOf returns the novads that were started for dataDir.
func novadsOf(dataDir string) (pids []int) {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if df, ok := daemonFlagsOf(pid); ok && df.dataDir == dataDir {
			pids = append(pids, pid)
		}
	}
	return pids
}

// An ordinary start can wait for the lock while a take-over writes the token,
// also the first one.
func TestDaemonReadsItsTokenOnceItHasTheLock(t *testing.T) {
	exe, _ := needsProc(t)
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	active := filepath.Join(dir, "remote-token")
	lock, err := lifecycle.AcquireLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active+" ")
	cmd.Env = append(os.Environ(), envTestNovad+"=real")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	until("it never waited for the lock", func() bool {
		fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", cmd.Process.Pid))
		return slices.ContainsFunc(fds, func(fd string) bool {
			file, _ := os.Readlink(fd)
			return filepath.Base(file) == lifecycle.LockFileName
		})
	})
	if err := lifecycle.WriteRemoteToken(active, "new"); err != nil {
		t.Fatal(err)
	}
	_ = lock.Unlock()
	until("it doesn't listen", func() bool { return ticketStatus(t, addr, "any") == http.StatusUnauthorized })
	if status := ticketStatus(t, addr, "new"); status != http.StatusOK {
		t.Errorf("the token in the file gets status %d", status)
	}
}

// Real daemons, started as the sandbox bootstrap does it.
func TestStartsOfASandboxLeaveOneNovad(t *testing.T) {
	exe, _ := needsProc(t)
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	active := filepath.Join(dir, "remote-token")
	t.Cleanup(func() {
		for _, pid := range novadsOf(dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	n := 0
	start := func(token string) (wait func()) {
		t.Helper()
		n++
		staged := filepath.Join(dir, "novad-starts", fmt.Sprint(n))
		if err := lifecycle.WriteRemoteToken(staged, token); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active, "--take-over", staged)
		cmd.Env = append(os.Environ(), envTestNovad+"=real")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-done
			if t.Failed() {
				t.Logf("start with %s: %s", token, out.String())
			}
		})
		return func() {
			t.Helper()
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(staged + ".result"); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no result of the start with %s", token)
				}
			}
			if status := ticketStatus(t, addr, token); status != http.StatusOK {
				t.Errorf("after the result, %s gets status %d", token, status)
			}
		}
	}
	one := func() int {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			pids := novadsOf(dir)
			if _, holder, _ := lifecycle.IsLockHeld(dir); len(pids) == 1 && pids[0] == holder {
				return holder
			}
			if time.Now().After(deadline) {
				t.Fatalf("novads %v", pids)
			}
		}
	}

	start("first")()
	first := one()
	start("first")()
	if got := one(); got != first {
		t.Errorf("a second start with the same token replaced %d with %d", first, got)
	}
	start("second")()
	second := one()
	if second == first {
		t.Error("a start with another token kept the old novad")
	}
	if ticketStatus(t, addr, "first") != http.StatusUnauthorized {
		t.Error("the old token still works")
	}
	// Two starts at the same time, with a token that the running one doesn't take.
	waits := []func(){start("third"), start("third")}
	for _, wait := range waits {
		wait()
	}
	if got := one(); slices.Contains([]int{first, second}, got) {
		t.Errorf("%d still runs", got)
	}
	// Each start left its result, and no token.
	files, _ := filepath.Glob(filepath.Join(dir, "novad-starts", "*"))
	var names []string
	for _, f := range files {
		result, _ := os.ReadFile(f)
		names = append(names, filepath.Base(f)+" "+strings.TrimSpace(string(result)))
	}
	slices.Sort(names)
	want := []string{"1.result replaced", "2.result kept", "3.result replaced", "4.result replaced", "5.result kept"}
	other := []string{want[0], want[1], want[2], "4.result kept", "5.result replaced"}
	if names = slices.DeleteFunc(names, func(n string) bool { return strings.HasPrefix(n, lifecycle.LockFileName) }); !slices.Equal(names, want) && !slices.Equal(names, other) {
		t.Errorf("got %q", names)
	}
}

// A novad that hangs may be busy with the user's work, whatever its token is.
func TestTakeOverLeavesAFrozenNovadAlone(t *testing.T) {
	exe, _ := needsProc(t)
	origAsk := askNovadTimeout
	askNovadTimeout = 500 * time.Millisecond
	t.Cleanup(func() { askNovadTimeout = origAsk })
	dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
	active, staged := filepath.Join(dir, "remote-token"), filepath.Join(dir, "novad-starts", "1")
	if err := lifecycle.WriteRemoteToken(active, "its-token"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", addr, "--remote-token-file", active)
	cmd.Env = append(os.Environ(), envTestNovad+"=real")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(30 * time.Second); ticketStatus(t, addr, "its-token") != http.StatusOK; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it doesn't listen")
		}
	}
	takeWith := func(token string) (bool, error) {
		t.Helper()
		if err := lifecycle.WriteRemoteToken(staged, token); err != nil {
			t.Fatal(err)
		}
		return take(t, dir, addr, staged, active)
	}
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"its-token", "another"} {
		if kept, err := takeWith(token); kept || err == nil || !strings.Contains(err.Error(), "running but doesn't answer") {
			t.Errorf("%s: kept %v, error %v", token, kept, err)
		}
	}
	// The user stopped the sandbox before this start, and the novad recovers meanwhile.
	time.AfterFunc(time.Second, func() { _ = cmd.Process.Signal(syscall.SIGCONT) })
	if err := lifecycle.WriteRemoteToken(staged, "its-token"); err != nil {
		t.Fatal(err)
	}
	if kept, err := takeOr(t, dir, addr, staged, active, true); !kept || err != nil {
		t.Errorf("it recovers in time: kept %v, error %v", kept, err)
	}
	askNovadTimeout = origAsk
	if kept, err := takeWith("its-token"); !kept || err != nil {
		t.Errorf("once it goes on: kept %v, error %v", kept, err)
	}
	if status := ticketStatus(t, addr, "its-token"); status != http.StatusOK {
		t.Errorf("its token gets status %d", status)
	}
}

// The hub mustn't take a start for good that ends before novad listens.
func TestStartThatFailsAfterTheOldNovadStoppedIsReported(t *testing.T) {
	exe, _ := needsProc(t)
	dir := filepath.Join(t.TempDir(), "data")
	staged := filepath.Join(dir, "novad-starts", "1")
	if err := lifecycle.WriteRemoteToken(staged, "token"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmd := exec.Command(exe, "daemon", "--data-dir", dir, "--listen", ln.Addr().String(), "--remote-token-file", filepath.Join(dir, "remote-token"), "--take-over", staged)
	cmd.Env = append(os.Environ(), envTestNovad+"=real")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("it started: %s", out)
	}
	if got, _ := os.ReadFile(staged + ".result"); !strings.HasPrefix(string(got), "failed: ") || !strings.Contains(string(got), "address already in use") {
		t.Errorf("the hub reads %q", got)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Errorf("the token of this attempt is still there: %v", err)
	}
}

// Once the user has stopped the sandbox, a start ends a novad that doesn't answer, or
// doesn't end, and nothing else. Boat keeps the processes across a stop.
func TestTakeOverEndsAHungNovadAfterAStop(t *testing.T) {
	exe, otherVersion := needsProc(t)
	origStop, origAsk, origPatience := oldNovadStopTimeout, askNovadTimeout, hungNovadPatience
	oldNovadStopTimeout, askNovadTimeout, hungNovadPatience = 500*time.Millisecond, 200*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { oldNovadStopTimeout, askNovadTimeout, hungNovadPatience = origStop, origAsk, origPatience })
	for _, tc := range []struct {
		name, exe, as, command string
		frozen                 bool
		fails                  string
	}{
		{name: "frozen", as: "ready", frozen: true},
		{name: "frozen, of another version", exe: otherVersion, as: "ready", frozen: true},
		{name: "frozen, with a lock that isn't seen", as: "ready~", frozen: true},
		{name: "never answers", as: "silent"},
		{name: "never gets ready", as: "busy"},
		{name: "never answers or ends", as: "silent!"},
		{name: "gave up its port, but hangs", as: "ready&"},
		{name: "another program", as: "silent", command: "serve", fails: "sudo reboot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, addr := filepath.Join(t.TempDir(), "data"), freeAddr(t)
			active, staged := filepath.Join(dir, "remote-token"), filepath.Join(dir, "novad-starts", "1")
			for file, token := range map[string]string{active: "token", staged: "token"} {
				if err := lifecycle.WriteRemoteToken(file, token); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{cmp.Or(tc.command, "daemon"), "--data-dir", dir, "--listen", addr, "--remote-token-file", active}
			// Another novad of the same machine, with a data folder of its own.
			other := startNovad(t, dir, exe, "silent", "daemon", "--data-dir", t.TempDir(), "--listen", freeAddr(t))
			old := startNovad(t, dir, cmp.Or(tc.exe, exe), tc.as, args...)
			switch {
			case tc.frozen:
				if err := old.Process.Signal(syscall.SIGSTOP); err != nil {
					t.Fatal(err)
				}
			case strings.HasSuffix(tc.as, "&"):
				if err := old.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				for listensOn(old.Process.Pid, addr) {
					time.Sleep(time.Millisecond)
				}
			}
			kept, err := takeOr(t, dir, addr, staged, active, true)
			if kept || (err == nil) != (tc.fails == "") || err != nil && (!strings.Contains(err.Error(), tc.fails) || strings.Contains(strings.ToLower(err.Error()), "stop and start")) {
				t.Errorf("kept %v, error %v", kept, err)
			}
			if ended := lifecycle.HasEnded(old.Process.Pid); ended != (tc.fails == "") {
				t.Errorf("it has ended: %v", ended)
			}
			if lifecycle.HasEnded(other.Process.Pid) {
				t.Error("the other novad has ended")
			}
		})
	}
}
