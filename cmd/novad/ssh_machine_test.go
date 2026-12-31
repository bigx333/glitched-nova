package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// sshMachine is a real novad that a hub reaches with the real ssh, through an
// sshd for this user.
type sshMachine struct {
	dir, novad, data, addr string
	cmd                    *exec.Cmd
}

func newSSHMachine(t *testing.T) *sshMachine {
	_, novad := needsProc(t)
	const sshd = "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("no sshd here")
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	m := &sshMachine{dir: t.TempDir(), novad: novad, addr: freeAddr(t)}
	m.data = filepath.Join(m.dir, "data")
	for _, key := range []string{"host", "id"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(m.dir, key)).CombinedOutput(); err != nil {
			t.Skipf("ssh-keygen: %v %s", err, out)
		}
	}
	conf := func(name, text string) {
		if err := os.WriteFile(filepath.Join(m.dir, name), []byte(strings.ReplaceAll(text, "@", m.dir)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	conf("sshd", "HostKey @/host\nAuthorizedKeysFile @/id.pub\nPidFile none\nStrictModes no\nUsePAM no\nSetEnv NOVA_DATA_DIR=@/data "+envTestNovad+"=real\n")
	conf("config", "Host box\n ProxyCommand "+sshd+" -i -f @/sshd\n User "+me.Username+"\n IdentityFile @/id\n IdentitiesOnly yes\n UserKnownHostsFile @/known\n StrictHostKeyChecking accept-new\n")
	real, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip(err)
	}
	if err := os.Mkdir(filepath.Join(m.dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	testscript.Write(t, filepath.Join(m.dir, "bin", "ssh"), fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %[1]q/calls\nexec %[2]q -F %[1]q/config \"$@\"\n", m.dir, real))
	if out, err := exec.Command(filepath.Join(m.dir, "bin", "ssh"), "-o", "BatchMode=yes", "box", "true").CombinedOutput(); err != nil {
		t.Skipf("ssh to this sshd: %v %s", err, out)
	}
	t.Setenv("PATH", filepath.Join(m.dir, "bin")+":"+os.Getenv("PATH"))
	m.start(t)
	return m
}

func (m *sshMachine) start(t *testing.T) {
	t.Helper()
	m.cmd = startNovad(t, m.dir, m.novad, "real", "daemon", "--data-dir", m.data, "--port", portOf(m.addr))
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if resp, err := http.Get("http://" + m.addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(end) {
			t.Fatal("novad doesn't start")
		}
	}
}

func (m *sshMachine) stop() { _ = m.cmd.Process.Kill(); _ = m.cmd.Wait() }

// signIns returns how often ssh ran a command there.
func (m *sshMachine) signIns(t *testing.T) int {
	t.Helper()
	calls, err := os.ReadFile(filepath.Join(m.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(calls), "ClearAllForwardings=yes")
}

type testHub struct {
	*server.Server
	*client.Client
}

func startHub(t *testing.T, dir string) testHub {
	t.Helper()
	srv, err := server.New(server.Config{DataDir: dir, DisableCLIUpdateChecker: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := testHub{srv, hubClient(t, srv, srv.Tokens().Full)}
	t.Cleanup(func() { h.stop(t) })
	return h
}

func hubClient(t *testing.T, srv *server.Server, token string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: srv.URL(), WSURL: strings.Replace(srv.URL(), "http", "ws", 1) + "/ws", Token: token}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (h testHub) stop(t *testing.T) {
	_ = h.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = h.Shutdown(ctx)
}

// add makes the calls of the form "Add SSH machine".
func (h testHub) add(t *testing.T, addr string) (protocol.Host, error) {
	t.Helper()
	port, _ := strconv.Atoi(portOf(addr))
	added, err := h.HostAdd(t.Context(), protocol.HostAddParams{Name: "box", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH,
		SSH: &protocol.HostSSHConfig{Target: "box", RemotePort: port, KeepRemoteAlive: true}})
	if err != nil {
		t.Fatal(err)
	}
	connected, err := h.HostConnect(t.Context(), added.ID)
	if err != nil {
		return *added, err
	}
	return *connected, nil
}

func (h testHub) record(t *testing.T, id string) protocol.Host {
	t.Helper()
	host, err := h.Store().GetHost(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return host
}

func TestSSHMachineFromTheFormWorksAlsoAfterRestarts(t *testing.T) {
	m := newSSHMachine(t)
	hubDir := t.TempDir()
	hub := startHub(t, hubDir)
	real, err := lifecycle.ReadHostID(m.data)
	if err != nil {
		t.Fatal(err)
	}
	host, err := hub.add(t, m.addr)
	if err != nil || host.Status != protocol.HostStatusOnline || host.MachineID != real || !host.HasToken {
		t.Fatalf("the form = %+v, %v", host, err)
	}
	if n := m.signIns(t); n != 1 {
		t.Errorf("signed in %d times", n)
	}
	if _, err := hub.add(t, m.addr); err == nil || !strings.Contains(err.Error(), `already, as "box"`) {
		t.Errorf("the same machine again: %v", err)
	}

	// Both restart. The machine's own tokens are new then.
	hub.stop(t)
	m.stop()
	m.start(t)
	hub = startHub(t, hubDir)
	if _, err := hub.HostConnect(t.Context(), host.ID); err != nil {
		t.Errorf("after the restarts: %v", err)
	}
	if n := m.signIns(t); n != 1 {
		t.Errorf("signed in %d times", n)
	}

	// Another machine is there now. It gets no login, and doesn't take the place.
	hub.stop(t)
	m.stop()
	m.data = filepath.Join(m.dir, "other")
	m.start(t)
	hub = startHub(t, hubDir)
	if _, err := hub.HostConnect(t.Context(), host.ID); err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Errorf("another machine: %v", err)
	}
	if got := hub.record(t, host.ID).MachineID; got != real || m.signIns(t) != 1 {
		t.Errorf("the machine is %q now, want %q", got, real)
	}

	// ssh and what sees its arguments get no code.
	calls, err := os.ReadFile(filepath.Join(m.dir, "calls"))
	if err != nil || strings.Contains(string(calls), "NOVA-") || !strings.Contains(string(calls), "-a -x -o ClearAllForwardings=yes") {
		t.Errorf("ssh's arguments: %s, %v", calls, err)
	}
}

// Added while it was off, or before the hub kept IDs: Connect finishes the job,
// and what belongs to the record stays with it.
func TestConnectRepairsAMachineWithAMadeUpID(t *testing.T) {
	m := newSSHMachine(t)
	m.stop()
	hubDir := t.TempDir()
	hub := startHub(t, hubDir)
	host, err := hub.add(t, m.addr)
	if err == nil || !strings.Contains(err.Error(), "Is it installed and running there?") {
		t.Fatalf("the form = %v", err)
	}
	if got := hub.record(t, host.ID); got.LastError == "" || got.MachineID != "" {
		t.Errorf("the record is %+v", got)
	}
	project, err := hub.Store().CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "P", RootPath: "/srv/p", HostID: host.ID})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := hub.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "T", HostID: host.ID, ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}
	captain, err := hub.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "C", Kind: protocol.ThreadKindCaptain})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Store().SaveCrewLink(t.Context(), store.CrewLink{ThreadID: "thr_crew", HostID: host.ID, CaptainID: captain.ID}); err != nil {
		t.Fatal(err)
	}
	hub.stop(t)
	hub = startHub(t, hubDir)
	m.start(t)
	connected, err := hub.HostConnect(t.Context(), host.ID)
	if err != nil || connected.ID != host.ID || connected.MachineID == "" {
		t.Fatalf("Connect = %+v, %v", connected, err)
	}
	if thread, err := hub.Store().GetThread(t.Context(), thread.ID); err != nil || thread.HostID != host.ID {
		t.Errorf("its thread is %+v, %v", thread, err)
	}
	if crew, err := hub.Store().CrewLinksOn(t.Context(), host.ID); err != nil || len(crew) != 1 || crew[0].ThreadID != "thr_crew" || crew[0].CaptainID != captain.ID || crew[0].Leaving {
		t.Errorf("its crew is %+v, %v", crew, err)
	}
	if project, err := hub.Store().GetProject(t.Context(), project.ID); err != nil || project.HostID != host.ID {
		t.Errorf("its project is %+v, %v", project, err)
	}
}

func TestOnlyAConnectBySomebodyWhoMayAddMachinesSignsIn(t *testing.T) {
	m := newSSHMachine(t)
	hub := startHub(t, t.TempDir())
	port, _ := strconv.Atoi(portOf(m.addr))
	host, err := hub.HostAdd(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "box", RemotePort: port}})
	if err != nil {
		t.Fatal(err)
	}
	agent := hubClient(t, hub.Server, hub.Tokens().Agent)
	if _, err := agent.HostConnect(t.Context(), host.ID); err == nil {
		t.Error("an agent may connect the machine")
	}
	if _, err := agent.HostAdd(t.Context(), protocol.HostAddParams{Name: "other", Transport: protocol.HostTransportSSH, SSH: &protocol.HostSSHConfig{Target: "box", RemotePort: port}}); err == nil {
		t.Error("an agent may add a machine")
	}
	// What connects a machine on the way, as a message or a list does.
	if _, err := hub.Hosts().PeerClient(t.Context(), host.ID); err == nil || !strings.Contains(err.Error(), "Press Connect") {
		t.Errorf("on the way: %v", err)
	}
	if n := m.signIns(t); n != 0 {
		t.Errorf("signed in %d times", n)
	}
}

// Another user of the machine has the port, and says what the real novad says.
func TestTheCodeIsOnlyForTheNovadThatMadeIt(t *testing.T) {
	m := newSSHMachine(t)
	real, err := lifecycle.ReadHostID(m.data)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	for name, health := range map[string]string{
		"names the real one": fmt.Sprintf(`{"ready":true,"pid":%d,"hostId":%q}`, m.cmd.Process.Pid, real),
		"names itself":       fmt.Sprintf(`{"ready":true,"pid":%d,"hostId":%q}`, os.Getpid(), real),
		"another ID":         fmt.Sprintf(`{"ready":true,"pid":%d,"hostId":"x"}`, m.cmd.Process.Pid),
		"no process":         fmt.Sprintf(`{"ready":true,"pid":-1,"hostId":%q}`, real),
		"a command":          fmt.Sprintf(`{"ready":true,"pid":"1; touch %s/ran","hostId":%q}`, m.dir, real),
	} {
		impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
				asked.Add(1)
			}
			_, _ = w.Write([]byte(health))
		}))
		hub := startHub(t, t.TempDir())
		host, err := hub.add(t, impostor.Listener.Addr().String())
		if err == nil || strings.Contains(err.Error(), "NOVA-") {
			t.Errorf("%s: %v", name, err)
		}
		if got := hub.record(t, host.ID); got.MachineID != "" || got.HasToken {
			t.Errorf("%s: the record is %+v", name, got)
		}
		// The real one isn't locked out.
		if port, _ := strconv.Atoi(portOf(m.addr)); name == "another ID" {
			if _, err := hub.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: host.ID, SSH: &protocol.HostSSHConfig{Target: "box", RemotePort: port}}); err != nil {
				t.Fatal(err)
			}
			if _, err := hub.HostConnect(t.Context(), host.ID); err != nil {
				t.Errorf("the real one later: %v", err)
			}
		}
		hub.stop(t)
		impostor.Close()
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the impostor got %d requests besides its health", n)
	}
	if _, err := os.Stat(filepath.Join(m.dir, "ran")); err == nil {
		t.Error("its command ran")
	}
}

// novad was killed, and another user has its port now. They name a novad of this
// user that still runs, with another data folder.
func TestAPortThatANovadLeftBehindGetsNothing(t *testing.T) {
	m := newSSHMachine(t)
	real, err := lifecycle.ReadHostID(m.data)
	if err != nil {
		t.Fatal(err)
	}
	m.stop()
	left, addr := m.data, m.addr
	m.data, m.addr = filepath.Join(m.dir, "other"), freeAddr(t)
	m.start(t)
	if _, err := os.Stat(filepath.Join(left, lifecycle.InfoFileName)); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	impostor := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			asked.Add(1)
		}
		_, _ = fmt.Fprintf(w, `{"ready":true,"pid":%d,"hostId":%q}`, m.cmd.Process.Pid, real)
	})}
	go impostor.Serve(ln)
	defer impostor.Close()
	for _, reused := range []bool{false, true} {
		if reused { // The process number that novad left behind is the other novad's now.
			info := fmt.Sprintf(`{"pid": %d, "httpUrl": "http://%[2]s", "wsUrl": "ws://%[2]s/ws"}`, m.cmd.Process.Pid, addr)
			if err := os.WriteFile(filepath.Join(left, lifecycle.InfoFileName), []byte(info), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := startHub(t, t.TempDir()).add(t, addr); err == nil || !strings.Contains(err.Error(), "isn't the one") || asked.Load() != 0 {
			t.Errorf("reused %v: the form = %v, and %d requests came to the port", reused, err, asked.Load())
		}
	}
}

// A machine with a token from before gets the ID of the novad that takes it, not
// the one that something in front of it says.
func TestTheIDIsOfTheNovadThatLetsTheHubIn(t *testing.T) {
	m := newSSHMachine(t)
	token, err := lifecycle.ReadToken(filepath.Join(m.data, lifecycle.TokenFileName))
	if err != nil {
		t.Fatal(err)
	}
	through := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: m.addr})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			_, _ = fmt.Fprint(w, `{"ready":true,"pid":7,"hostId":"another"}`)
			return
		}
		through.ServeHTTP(w, r)
	}))
	defer front.Close()
	hub := startHub(t, t.TempDir())
	port, _ := strconv.Atoi(portOf(front.Listener.Addr().String()))
	host, err := hub.HostAdd(t.Context(), protocol.HostAddParams{Name: "box", Transport: protocol.HostTransportSSH, Token: token, SSH: &protocol.HostSSHConfig{Target: "box", RemotePort: port}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.HostConnect(t.Context(), host.ID); err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Errorf("Connect = %v", err)
	}
	if got := hub.record(t, host.ID).MachineID; got != "" {
		t.Errorf("the machine is %q", got)
	}
}
