package browsermcp

import (
	"bufio"
	"context"
	cryptorand "crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/cliflags"
	"glitched-nova/internal/daemon/lifecycle"
)

// The bridge is how the server reaches the app: a unix socket in the
// state directory both share, one call a connection, a line of JSON each
// way. Each app launch writes a 0600 per-launch token to browser.token
// and Accept checks both OS peer credentials and the token.

// Socket is the path of the app's browser socket in the state directory
// dir.
func Socket(dir string) string { return filepath.Join(dir, "browser.sock") }

// TokenPath is the path of the per-launch token file authenticating
// callers on the app's browser socket in the state directory dir.
func TokenPath(dir string) string { return filepath.Join(dir, "browser.token") }

// Command is the command line, of the program running, that serves the
// browser of the app on the state directory dir to an agent: both the
// nova CLI and the app answer browser-mcp (Main). Nil where the
// program can't be found.
func Command(dir string) []string {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil
	}
	return []string{self, "browser-mcp", "-dir", dir}
}

// Main is browser-mcp: it serves the browser of the app on the state
// directory -dir to the agent on in and out.
func Main(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("browser-mcp", flag.ContinueOnError)
	dir := fs.String("dir", "", "the app's state directory")
	thread := fs.String("thread", os.Getenv("NOVA_THREAD"), "the calling thread id")
	if err := cliflags.Parse(fs, args, out, os.Stderr, 0); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("usage: browser-mcp [-thread ID] -dir DIR")
	}
	return Serve(ctx, in, out, DialWithThread(*dir, *thread))
}

// ServerConfig describes the stdio MCP server launch command for the
// browser bridge.
type ServerConfig struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// Server is the browser of the app on the state directory dir as a run's
// MCP server, ServerName, run as Command says; false where it can't be.
// It is not trusted: its tools ask as the agent's own do.
func Server(dir string) (ServerConfig, bool) {
	cmd := Command(dir)
	if cmd == nil {
		return ServerConfig{}, false
	}
	return ServerConfig{Name: ServerName, Command: cmd[0], Args: cmd[1:]}, true
}

// ServerName is the browser's server among a run's MCP servers. It is not
// nova mcp's "nova", whose tools a run allows without asking: the
// browser's go through the agent's permissions, as Claude Code's
// mcp__nova-browser__browser_*.
const ServerName = "nova-browser"

// ErrNoApp is why a tool fails while the app isn't open.
var ErrNoApp = errors.New("The Nova app isn't open on this machine, so its browser can't be reached. Ask the user to open Nova, then try again.")

type bridgeRequest struct {
	Token  string `json:"token,omitempty"`
	Thread string `json:"thread,omitempty"`
	// Proof is lifecycle.AgentThreadProof of Thread.
	Proof string          `json:"proof,omitempty"`
	Tool  string          `json:"tool"`
	Args  json.RawMessage `json:"args"`
}

type bridgeReply struct {
	Text     string `json:"text,omitempty"`
	Image    []byte `json:"image,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Error    string `json:"error,omitempty"`
}

var (
	tokensMu     sync.RWMutex
	bridgeTokens = map[string]string{}
)

type tokenListener struct {
	net.Listener
	sockPath  string
	tokenPath string
}

func (l *tokenListener) Close() error {
	tokensMu.Lock()
	delete(bridgeTokens, l.sockPath)
	tokensMu.Unlock()
	_ = os.Remove(l.tokenPath)
	return l.Listener.Close()
}

// Dial is a Call through the socket of the app on the state directory dir.
func Dial(dir string) Call { return DialWithThread(dir, "") }

// DialWithThread is a Call through the socket of the app on the state
// directory dir, identifying calls as belonging to thread.
func DialWithThread(dir, thread string) Call {
	return func(ctx context.Context, tool string, args json.RawMessage) (Reply, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", Socket(dir))
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return Reply{}, ctx.Err()
		case denied(err):
			return Reply{}, fmt.Errorf("The Nova app's browser can't be reached: %w", err)
		case err != nil:
			return Reply{}, ErrNoApp
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Now()) })
		defer stop()
		var token string
		if raw, err := os.ReadFile(TokenPath(dir)); err == nil {
			token = strings.TrimSpace(string(raw))
		}
		req := bridgeRequest{Token: token, Thread: strings.TrimSpace(thread), Tool: tool, Args: args}
		if full, err := lifecycle.ReadToken(filepath.Join(dir, lifecycle.TokenFileName)); err == nil && req.Thread != "" {
			req.Proof = lifecycle.AgentThreadProof(req.Thread, full)
		}
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			if ctx.Err() != nil {
				return Reply{}, ctx.Err()
			}
			return Reply{}, fmt.Errorf("browser: %w", err)
		}
		var r bridgeReply
		dec := json.NewDecoder(bufio.NewReaderSize(conn, 64<<10))
		if err := dec.Decode(&r); err != nil {
			if ctx.Err() != nil {
				return Reply{}, ctx.Err()
			}
			return Reply{}, errors.New("The Nova app closed before it answered.")
		}
		if r.Error != "" {
			return Reply{}, errors.New(r.Error)
		}
		return Reply{Text: r.Text, Image: r.Image, MimeType: r.MimeType}, nil
	}
}

// Listen listens on the browser socket of the state directory dir and
// writes a per-launch authentication token to browser.token. A socket
// file an app left as it died is removed; one another app still answers
// on is an error.
func Listen(dir string) (net.Listener, error) {
	path := Socket(dir)
	if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
		conn.Close()
		return nil, fmt.Errorf("browser: another Nova app serves its browser at %s", path)
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Only this user reaches it, as the engine's socket. Windows has no
	// modes: the directory's ACL is the gate there.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o600); err != nil {
			ln.Close()
			return nil, err
		}
	}
	token := cryptorand.Text()
	tokenPath := TokenPath(dir)
	if err := writeTokenFile(tokenPath, token); err != nil {
		ln.Close()
		return nil, err
	}
	tokensMu.Lock()
	bridgeTokens[ln.Addr().String()] = token
	tokensMu.Unlock()
	return &tokenListener{Listener: ln, sockPath: ln.Addr().String(), tokenPath: tokenPath}, nil
}

func writeTokenFile(path, token string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".browser.token.*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			tmp.Close()
			return err
		}
	}
	if _, err := io.WriteString(tmp, token+"\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Accept answers calls on ln with call until ln closes, each connection
// on its own. A call's ctx ends as the connection's caller hangs up.
func Accept(ln net.Listener, call Call) error {
	tokensMu.RLock()
	expectedToken := bridgeTokens[ln.Addr().String()]
	tokensMu.RUnlock()
	var delay time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			// An error that passes, as too many files open, waits and
			// tries again, as net/http does: the socket stops answering
			// only as the app closes it, or calls would wait on it.
			if ne, ok := err.(interface{ Temporary() bool }); ok && ne.Temporary() {
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				time.Sleep(delay)
				continue
			}
			ln.Close()
			return err
		}
		delay = 0
		go answer(conn, filepath.Dir(ln.Addr().String()), expectedToken, call)
	}
}

// requestTime is how long a caller has to send its request.
var requestTime atomic.Int64

func init() { requestTime.Store(int64(10 * time.Second)) }

// provenThread is the thread a caller works for. Whoever starts browser-mcp by
// hand can name any thread, so it counts only with the daemon's proof.
func provenThread(dir string, req bridgeRequest) (string, error) {
	if req.Tool == InternalVisualPreviewTool {
		return req.Thread, nil // It reaches no tab.
	}
	if req.Thread == "" {
		return "", errors.New("The browser's tools need to know the agent's thread: start browser-mcp with -thread.")
	}
	full, err := lifecycle.ReadToken(filepath.Join(dir, lifecycle.TokenFileName))
	if err != nil || lifecycle.VerifyAgentThreadProof(req.Proof, full) != req.Thread {
		return "", errors.New("The browser can't tell that this agent works in the thread it names. If Nova was updated, restart it.")
	}
	return req.Thread, nil
}

func answer(conn net.Conn, dir, expectedToken string, call Call) {
	defer conn.Close()
	if err := verifyPeer(conn); err != nil {
		_ = json.NewEncoder(conn).Encode(bridgeReply{Error: err.Error()})
		return
	}
	var req bridgeRequest
	rd := bufio.NewReaderSize(conn, 64<<10)
	conn.SetReadDeadline(time.Now().Add(time.Duration(requestTime.Load())))
	line, err := readLine(rd, maxMessage)
	if err != nil || json.Unmarshal(line, &req) != nil {
		return
	}
	conn.SetReadDeadline(time.Time{})
	if expectedToken != "" && subtle.ConstantTimeCompare([]byte(req.Token), []byte(expectedToken)) != 1 {
		_ = json.NewEncoder(conn).Encode(bridgeReply{Error: "browser: unauthorized"})
		return
	}
	thread, err := provenThread(dir, req)
	if err != nil {
		_ = json.NewEncoder(conn).Encode(bridgeReply{Error: err.Error()})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if thread != "" {
		ctx = WithThread(ctx, thread)
	}
	// The caller sends nothing more that matters: its connection
	// ending is it hanging up.
	go func() {
		io.Copy(io.Discard, rd)
		cancel()
	}()
	reply, err := call(ctx, req.Tool, req.Args)
	r := bridgeReply{Text: reply.Text, Image: reply.Image, MimeType: reply.MimeType}
	if err != nil {
		r = bridgeReply{Error: err.Error()}
	}
	json.NewEncoder(conn).Encode(r)
}

// readLine reads a line of at most n bytes from r.
func readLine(r *bufio.Reader, n int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > n {
			return nil, errors.New("browser: request too long")
		}
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}
