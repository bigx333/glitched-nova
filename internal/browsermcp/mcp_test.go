package browsermcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/lifecycle"
)

// session runs Serve with call, and returns a func that sends a message
// and, for one with an id, the answer to it.
func session(t *testing.T, call Call) func(msg string) map[string]any {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), inR, outW, call); outW.Close() }()
	t.Cleanup(func() {
		inW.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	lines := bufio.NewScanner(outR)
	return func(msg string) map[string]any {
		t.Helper()
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg, `"id"`) {
			return nil
		}
		if !lines.Scan() {
			t.Fatalf("no answer to %s", msg)
		}
		var r map[string]any
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
}

// socketDir is a directory for a socket: t.TempDir is too long a path
// for one on macOS, whose socket paths end at 104 bytes.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "nova")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, lifecycle.TokenFileName), []byte("full-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestServeSpeaksMCP(t *testing.T) {
	var got []string
	send := session(t, func(_ context.Context, tool string, args json.RawMessage) (Reply, error) {
		got = append(got, tool+" "+string(args))
		if tool == "browser_click" {
			return Reply{}, errors.New("s1e1 is disabled")
		}
		return Text("snapshot"), nil
	})
	init := send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"claude-code","version":"2"}}}`)
	res := init["result"].(map[string]any)
	if res["protocolVersion"] != "2025-03-26" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Errorf("initialize answered %v", init)
	}
	if info := res["serverInfo"].(map[string]any); info["name"] != ServerName {
		t.Errorf("serverInfo name = %v, want %s", info["name"], ServerName)
	}
	// A version it doesn't speak gets its latest, for the client to judge.
	if v := send(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)["result"].(map[string]any)["protocolVersion"]; v != Versions[0] {
		t.Errorf("an unknown version got %v", v)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	list := send(`{"jsonrpc":"2.0","id":"l","method":"tools/list"}`)
	var names []string
	for _, tool := range list["result"].(map[string]any)["tools"].([]any) {
		m := tool.(map[string]any)
		names = append(names, m["name"].(string))
		if m["inputSchema"].(map[string]any)["type"] != "object" {
			t.Errorf("%s's schema is %v", m["name"], m["inputSchema"])
		}
		// Every tool changes something: a snapshot loads a tab's page
		// and replaces its refs, so none may run unasked or at once.
		if m["annotations"].(map[string]any)["readOnlyHint"] != false {
			t.Errorf("%s is said to be read-only", m["name"])
		}
	}
	if want := "browser_tabs browser_navigate browser_snapshot browser_screenshot browser_click browser_type browser_select browser_scroll browser_wait_for"; strings.Join(names, " ") != want {
		t.Errorf("tools %v, want %s", names, want)
	}
	if list["id"] != "l" {
		t.Errorf("answered id %v, want l", list["id"])
	}
	ok := send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser_snapshot","arguments":{"tab":2}}}`)
	if r := ok["result"].(map[string]any); r["isError"] != nil || r["content"].([]any)[0].(map[string]any)["text"] != "snapshot" {
		t.Errorf("a call answered %v", ok)
	}
	failed := send(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"browser_click","arguments":{"ref":"s1e1"}}}`)
	if r := failed["result"].(map[string]any); r["isError"] != true || r["content"].([]any)[0].(map[string]any)["text"] != "s1e1 is disabled" {
		t.Errorf("a failed call answered %v", failed)
	}
	if e := send(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"rm_rf"}}`)["error"]; e == nil {
		t.Error("an unknown tool was called")
	}
	if e := send(`{"jsonrpc":"2.0","id":6,"method":"resources/list"}`)["error"].(map[string]any); e["code"] != float64(-32601) {
		t.Errorf("an unknown method: %v", e)
	}
	if want := []string{`browser_snapshot {"tab":2}`, `browser_click {"ref":"s1e1"}`}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// A call that takes its time doesn't hold up the next.
func TestServeAnswersCallsAsTheyEnd(t *testing.T) {
	slow := make(chan struct{})
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go Serve(context.Background(), inR, outW, func(_ context.Context, tool string, _ json.RawMessage) (Reply, error) {
		if tool == "browser_navigate" {
			<-slow
		}
		return Text(tool), nil
	})
	defer inW.Close()
	go io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"go.dev"}}}`+"\n"+
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
	lines := bufio.NewScanner(outR)
	var ids []string
	for range 2 {
		if !lines.Scan() {
			t.Fatal("no answer")
		}
		var r struct{ ID json.RawMessage }
		json.Unmarshal(lines.Bytes(), &r)
		ids = append(ids, string(r.ID))
		if len(ids) == 1 {
			close(slow)
		}
	}
	if strings.Join(ids, " ") != "2 1" {
		t.Errorf("answered %v, want the ping before the call", ids)
	}
}

func TestTheBridgeReachesTheApp(t *testing.T) {
	dir := socketDir(t)
	call := DialWithThread(dir, "t")
	if _, err := call(context.Background(), "browser_tabs", json.RawMessage(`{}`)); !errors.Is(err, ErrNoApp) {
		t.Fatalf("with no app: %v", err)
	}
	// A socket an app left as it died is no app either, and the next
	// app's listen takes its place.
	dead, err := net.Listen("unix", Socket(dir))
	if err != nil {
		t.Fatal(err)
	}
	dead.(*net.UnixListener).SetUnlinkOnClose(false)
	dead.Close()
	if _, err := os.Stat(Socket(dir)); err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	hungUp := make(chan struct{})
	go Accept(ln, func(ctx context.Context, tool string, args json.RawMessage) (Reply, error) {
		switch tool {
		case "browser_click":
			return Reply{}, errors.New("s1e1 is gone")
		case "browser_navigate":
			<-ctx.Done()
			close(hungUp)
			return Reply{}, ctx.Err()
		}
		return Text(tool + " " + string(args)), nil
	})
	defer ln.Close()
	if _, err := Listen(dir); err == nil || !strings.Contains(err.Error(), "another Nova app") {
		t.Errorf("a second app listening: %v", err)
	}
	if got, err := call(context.Background(), "browser_tabs", json.RawMessage(`{"action":"list"}`)); err != nil || got.Text != `browser_tabs {"action":"list"}` {
		t.Errorf("a call answered %+v, %v", got, err)
	}
	if _, err := call(context.Background(), "browser_click", json.RawMessage(`{}`)); err == nil || err.Error() != "s1e1 is gone" {
		t.Errorf("a failed call: %v", err)
	}
	// A call the agent gives up on ends in the app too.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := call(ctx, "browser_navigate", json.RawMessage(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a call given up on: %v", err)
	}
	select {
	case <-hungUp:
	case <-time.After(5 * time.Second):
		t.Error("the app's call went on after the agent gave up")
	}
	if filepath.Base(Socket(dir)) != "browser.sock" {
		t.Error(Socket(dir))
	}
	if srv, ok := Server(dir); !ok || srv.Name != ServerName || srv.Command == "" || len(srv.Args) != 3 {
		t.Errorf("Server(%q) = %+v, %v", dir, srv, ok)
	}
}

// A call the client cancels, as the user stops the turn, ends in the app,
// and so do the calls still running as the client goes.
func TestServeEndsCallsTheClientLeaves(t *testing.T) {
	started := make(chan string, 2)
	ended := make(chan string, 2)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	answers := make(chan string, 4)
	go func() {
		lines := bufio.NewScanner(outR)
		for lines.Scan() {
			answers <- lines.Text()
		}
	}()
	done := make(chan error, 1)
	go func() {
		defer outW.Close()
		done <- Serve(context.Background(), inR, outW, func(ctx context.Context, tool string, args json.RawMessage) (Reply, error) {
			started <- string(args)
			<-ctx.Done()
			ended <- string(args)
			return Reply{}, ctx.Err()
		})
	}()
	io.WriteString(inW, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"a"}}}`+"\n"+
		`{"jsonrpc":"2.0","id":"8","method":"tools/call","params":{"name":"browser_navigate","arguments":{"url":"b"}}}`+"\n")
	<-started
	<-started
	io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7,"reason":"the user stopped"}}`+"\n")
	select {
	case got := <-ended:
		if got != `{"url":"a"}` {
			t.Errorf("cancelling call 7 ended %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled call went on")
	}
	// A cancelled call gets no answer.
	select {
	case a := <-answers:
		t.Errorf("a cancelled call was answered: %s", a)
	case <-time.After(100 * time.Millisecond):
	}
	inW.Close()
	select {
	case got := <-ended:
		if got != `{"url":"b"}` {
			t.Errorf("the client going ended %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a call went on after the client went")
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A caller that sends no request is hung up on.
func TestTheBridgeHangsUpOnASilentCaller(t *testing.T) {
	old := requestTime.Swap(int64(50 * time.Millisecond))
	t.Cleanup(func() { requestTime.Store(old) })
	ln, err := Listen(socketDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Accept(ln, func(context.Context, string, json.RawMessage) (Reply, error) { return Reply{}, nil })
	conn, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("a silent caller's read: %v, want the app to hang up", err)
	}
}

// A call the agent gave up on says so, and a socket the server may not
// use says why, rather than that the app isn't open.
func TestTheBridgeSaysWhyItCantReachTheApp(t *testing.T) {
	dir := socketDir(t)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Accept(ln, func(context.Context, string, json.RawMessage) (Reply, error) { return Text("ok"), nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DialWithThread(dir, "t")(ctx, "browser_tabs", json.RawMessage(`{}`)); !errors.Is(err, context.Canceled) {
		t.Errorf("a call given up on: %v", err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reaches a socket whatever its mode")
	}
	os.Chmod(Socket(dir), 0)
	if _, err := DialWithThread(dir, "t")(context.Background(), "browser_tabs", json.RawMessage(`{}`)); err == nil || errors.Is(err, ErrNoApp) || !strings.Contains(err.Error(), "can't be reached") {
		t.Errorf("a socket the server may not use: %v", err)
	}
}

// The socket is the user's alone.
func TestTheBridgeSocketIsTheUsers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no modes")
	}
	ln, err := Listen(socketDir(t))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if fi, err := os.Stat(ln.Addr().String()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the socket: %v %v, want 0600", fi.Mode().Perm(), err)
	}
}

// flaky is a listener whose first accepts fail as too many files open
// would.
type flaky struct {
	net.Listener
	fails int
}

type tempErr struct{}

func (tempErr) Error() string   { return "too many open files" }
func (tempErr) Temporary() bool { return true }
func (tempErr) Timeout() bool   { return false }

func (l *flaky) Accept() (net.Conn, error) {
	if l.fails > 0 {
		l.fails--
		return nil, tempErr{}
	}
	return l.Listener.Accept()
}

// An accept failing for a while doesn't stop the socket answering.
func TestTheBridgeOutlastsAFailingAccept(t *testing.T) {
	dir := socketDir(t)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Accept(&flaky{Listener: ln, fails: 3}, func(context.Context, string, json.RawMessage) (Reply, error) { return Text("ok"), nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got, err := DialWithThread(dir, "t")(ctx, "browser_tabs", json.RawMessage(`{}`)); err != nil || got.Text != "ok" {
		t.Errorf("after accepts failed: %+v, %v", got, err)
	}
}

// A caller sending more after its request is still there: only its
// connection ending is it hanging up.
func TestTheBridgeHearsOnlyAHangUp(t *testing.T) {
	dir := socketDir(t)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Accept(ln, func(ctx context.Context, _ string, _ json.RawMessage) (Reply, error) {
		select {
		case <-ctx.Done():
			return Reply{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
			return Text("ok"), nil
		}
	})
	tok, err := os.ReadFile(TokenPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", Socket(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	req, _ := json.Marshal(bridgeRequest{Token: strings.TrimSpace(string(tok)), Thread: "t", Proof: lifecycle.AgentThreadProof("t", "full-token"), Tool: "browser_tabs", Args: json.RawMessage(`{}`)})
	conn.Write(append(req, '\n', '\n'))
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, `"text":"ok"`) {
		t.Errorf("a caller that sent a blank line after: %q, %v", line, err)
	}
}

// Serve ends as ctx does, though the client's input hasn't: the CLI's
// ends on a signal.
func TestServeEndsWithItsContext(t *testing.T) {
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, inR, io.Discard, DialWithThread(socketDir(t), "t")) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve went on after its context ended")
	}
}

func TestTheBridgeAuthenticatesToken(t *testing.T) {
	dir := socketDir(t)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	tokPath := TokenPath(dir)
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(tokPath); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("token file %v: err=%v mode=%v, want 0600", tokPath, err, fi.Mode().Perm())
		}
	}
	called := 0
	go Accept(ln, func(ctx context.Context, tool string, _ json.RawMessage) (Reply, error) {
		called++
		return Text("ok:" + tool), nil
	})
	rawCall := func(token string) string {
		conn, err := net.Dial("unix", Socket(dir))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		req, _ := json.Marshal(bridgeRequest{Token: token, Tool: "browser_tabs", Args: json.RawMessage(`{"action":"list"}`)})
		conn.Write(append(req, '\n'))
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	if line := rawCall(""); !strings.Contains(line, `"error":"browser: unauthorized"`) {
		t.Errorf("missing token got %s", line)
	}
	if line := rawCall("wrong-token"); !strings.Contains(line, `"error":"browser: unauthorized"`) {
		t.Errorf("wrong token got %s", line)
	}
	if called != 0 {
		t.Errorf("handler ran %d times on unauthenticated callers", called)
	}
	if r, err := DialWithThread(dir, "t")(context.Background(), "browser_tabs", json.RawMessage(`{"action":"list"}`)); err != nil || r.Text != "ok:browser_tabs" {
		t.Errorf("valid token dial: %+v, %v", r, err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tokPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file still exists after Close: %v", err)
	}
}

func TestServeEncodesImageReply(t *testing.T) {
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	send := session(t, func(_ context.Context, tool string, _ json.RawMessage) (Reply, error) {
		if tool != "browser_screenshot" {
			return Reply{}, errors.New("unexpected")
		}
		return Reply{Text: "Screenshot of tab 1", Image: pngBytes, MimeType: "image/png"}, nil
	})
	res := send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"browser_screenshot","arguments":{}}}`)
	items := res["result"].(map[string]any)["content"].([]any)
	if len(items) != 2 {
		t.Fatalf("got %d content blocks, want 2: %v", len(items), items)
	}
	img := items[0].(map[string]any)
	txt := items[1].(map[string]any)
	if img["type"] != "image" || img["mimeType"] != "image/png" || img["data"] == "" {
		t.Errorf("unexpected image block: %v", img)
	}
	if txt["type"] != "text" || txt["text"] != "Screenshot of tab 1" {
		t.Errorf("unexpected text block: %v", txt)
	}
}

func TestBridgeBelievesOnlyProvenThreads(t *testing.T) {
	dir := socketDir(t)
	const full = "full-token"
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Accept(ln, func(ctx context.Context, _ string, _ json.RawMessage) (Reply, error) {
		return Text("thread=" + ThreadFromContext(ctx)), nil
	})
	list := json.RawMessage(`{"action":"list"}`)
	r, err := DialWithThread(dir, "01THREADXYZ")(context.Background(), "browser_tabs", list)
	if err != nil || r.Text != "thread=01THREADXYZ" {
		t.Errorf("DialWithThread: %+v, %v", r, err)
	}
	if r, err := Dial(dir)(context.Background(), "browser_tabs", list); err == nil {
		t.Errorf("a caller without a thread got %+v", r)
	}
	for _, proof := range []string{"", "other", lifecycle.AgentThreadProof("other", full), lifecycle.AgentThreadProof("01THREADXYZ", "agent-token")} {
		if thread, err := provenThread(dir, bridgeRequest{Thread: "01THREADXYZ", Proof: proof, Tool: "browser_tabs"}); err == nil {
			t.Errorf("proof %q counts for %q", proof, thread)
		}
	}
	if err := os.Remove(filepath.Join(dir, lifecycle.TokenFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := DialWithThread(dir, "01THREADXYZ")(context.Background(), "browser_tabs", list); err == nil {
		t.Error("a thread counts though nothing can prove it")
	}
}

func validateBrowserGeminiSchema(t *testing.T, path string, node any, isRoot bool) {
	t.Helper()
	m, ok := node.(map[string]any)
	if !ok || len(m) == 0 {
		t.Errorf("%s: schema must be a non-empty JSON object, got %T", path, node)
		return
	}

	rawType, hasType := m["type"]
	if !hasType {
		t.Errorf("%s: missing required 'type' field", path)
		return
	}
	typ, ok := rawType.(string)
	if !ok || typ == "" {
		t.Errorf("%s: 'type' must be a non-empty string, got %T (%v)", path, rawType, rawType)
		return
	}
	if isRoot && typ != "object" {
		t.Errorf("%s: root inputSchema type = %q, want \"object\"", path, typ)
	}
	switch typ {
	case "string", "number", "integer", "boolean", "array", "object":
	default:
		t.Errorf("%s: unsupported Gemini schema type %q", path, typ)
		return
	}

	if rawEnum, hasEnum := m["enum"]; hasEnum {
		if typ != "string" {
			t.Errorf("%s: 'enum' is only valid for string schemas in Gemini, got type=%q", path, typ)
		}
		vals, ok := rawEnum.([]any)
		if !ok || len(vals) == 0 {
			t.Errorf("%s: 'enum' must be a non-empty array, got %T", path, rawEnum)
		} else {
			for i, v := range vals {
				if _, ok := v.(string); !ok {
					t.Errorf("%s.enum[%d]: enum value must be a string, got %T", path, i, v)
				}
			}
		}
	}

	switch typ {
	case "array":
		items, hasItems := m["items"]
		if !hasItems || items == nil {
			t.Errorf("%s: array schema is missing required 'items' field", path)
			return
		}
		validateBrowserGeminiSchema(t, path+".items", items, false)

	case "object":
		propsRaw, hasProps := m["properties"]
		var props map[string]any
		if hasProps {
			props, ok = propsRaw.(map[string]any)
			if !ok {
				t.Errorf("%s.properties: must be a JSON object, got %T", path, propsRaw)
				return
			}
			for propName, propSchema := range props {
				validateBrowserGeminiSchema(t, path+".properties["+propName+"]", propSchema, false)
			}
		} else if isRoot {
			t.Errorf("%s: root object schema must declare 'properties'", path)
		}

		if reqRaw, hasReq := m["required"]; hasReq {
			reqList, ok := reqRaw.([]any)
			if !ok {
				t.Errorf("%s.required: must be an array of strings, got %T", path, reqRaw)
				return
			}
			seen := make(map[string]bool, len(reqList))
			for i, entry := range reqList {
				name, ok := entry.(string)
				if !ok || name == "" {
					t.Errorf("%s.required[%d]: must be a non-empty string, got %T", path, i, entry)
					continue
				}
				if seen[name] {
					t.Errorf("%s.required[%d]: duplicate required property %q", path, i, name)
				}
				seen[name] = true
				if _, exists := props[name]; !exists {
					t.Errorf("%s.required[%d]: required property %q is not defined in properties", path, i, name)
				}
			}
		}
	}
}

func TestBrowserMCP_AllToolSchemasGeminiCompliant(t *testing.T) {
	send := session(t, func(context.Context, string, json.RawMessage) (Reply, error) {
		return Text("ok"), nil
	})
	list := send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	res, ok := list["result"].(map[string]any)
	if !ok {
		t.Fatalf("tools/list returned unexpected result: %v", list)
	}
	tools, ok := res["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools/list returned no tools: %v", res)
	}
	if len(tools) != len(Tools) {
		t.Fatalf("tools/list returned %d tools, want %d", len(tools), len(Tools))
	}
	for _, rawTool := range tools {
		tool, ok := rawTool.(map[string]any)
		if !ok {
			t.Fatalf("tool entry is not an object: %T", rawTool)
		}
		name, _ := tool["name"].(string)
		if strings.TrimSpace(name) == "" {
			t.Errorf("browser tool has empty name")
			continue
		}
		validateBrowserGeminiSchema(t, name+".parameters", tool["inputSchema"], true)
	}
}

// TestToolDocsTellTabScoping: the tools tell agents the rule the desktop
// app applies (panes.AgentBrowser.callerTab and tab): a call reaches only
// its own thread's tabs, and one naming none never falls back to another
// thread's tab.
func TestToolDocsTellTabScoping(t *testing.T) {
	var all strings.Builder
	for _, tool := range Tools {
		all.WriteString(tool.Description)
		all.Write(tool.InputSchema)
	}
	docs := all.String()
	for _, stale := range []string{"the tab the user is shown", "Shows the browser pane and the tab"} {
		if strings.Contains(docs, stale) {
			t.Errorf("tool docs still say %q", stale)
		}
	}
	for _, rule := range []string{"the tab this thread leases and used last", "only this thread's tabs", "otherwise it fails"} {
		if !strings.Contains(docs, rule) {
			t.Errorf("tool docs don't say %q", rule)
		}
	}
}
