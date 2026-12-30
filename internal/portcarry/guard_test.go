package portcarry

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// guarded is a dev server behind a guard, and what the server was asked.
func guarded(t *testing.T) (g *Guarded, asked chan *http.Request) {
	t.Helper()
	asked = make(chan *http.Request, 100)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r
		if r.URL.Path == "/ws" {
			if ws, err := websocket.Accept(w, r, nil); err == nil {
				_, msg, _ := ws.Read(r.Context())
				_ = ws.Write(r.Context(), websocket.MessageText, append([]byte("echo "), msg...))
				_, _, _ = ws.Read(r.Context())
			}
			return
		}
		w.Header().Set("Cache-Control", "max-age=31536000, immutable")
		w.Header().Set("WWW-Authenticate", "Basic")
		w.Header().Add("Set-Cookie", "app=1")
		w.Header().Add("Set-Cookie", cookiePrefix+"x=1")
		fmt.Fprint(w, "page "+r.URL.RequestURI())
	}))
	t.Cleanup(ts.Close)
	g, err := Guard(t.Context(), 1, func(ctx context.Context) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", ts.Listener.Addr().String())
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g, asked
}

func webView() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
}

func get(t *testing.T, c *http.Client, address string, header ...string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
		if header[i] == "Host" {
			req.Host = header[i+1]
		}
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body), res.Header
}

var nextTicket = regexp.MustCompile(`location\.replace\("([^"]+)"\)`)

// enter goes to page as the web view does, and says what it got.
func enter(t *testing.T, g *Guarded, c *http.Client, page url.URL) (int, string, http.Header) {
	t.Helper()
	_, body, _ := get(t, c, g.Address(page))
	next := nextTicket.FindStringSubmatch(body)
	if next == nil {
		t.Fatalf("no page that deletes: %q", body)
	}
	return get(t, c, "http://"+g.host+next[1])
}

func TestGuardLetsOnlyItsWebViewIn(t *testing.T) {
	g, asked := guarded(t)
	if host, _, _ := net.SplitHostPort(g.ln.Addr().String()); host != "127.0.0.1" {
		t.Fatalf("it listens on %s", host)
	}
	own, other := webView(), webView()
	first := g.Address(url.URL{Path: "/old"})
	page := url.URL{Path: "/app", RawQuery: "x=1"}
	code, body, header := enter(t, g, own, page)
	if code != 200 || body != "page /app?x=1" {
		t.Fatalf("its web view gets %d %q", code, body)
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("WWW-Authenticate") != "" || strings.Join(header["Set-Cookie"], ";") != "app=1" {
		t.Errorf("the answer has %v", header)
	}
	<-asked
	root := "http://" + g.host + "/"
	if code, _, _ := get(t, own, root); code != 200 {
		t.Errorf("a second page gets %d", code)
	}
	if got := (<-asked).Header.Get("Cookie"); got != "app=1" {
		t.Errorf("the server is given the cookies %q", got)
	}
	used := g.Address(page)
	get(t, own, used)
	<-asked
	for name, code := range map[string]func() (int, string, http.Header){
		"another app":         func() (int, string, http.Header) { return get(t, other, root) },
		"a wrong cookie":      func() (int, string, http.Header) { return get(t, other, root, "Cookie", g.name+"=x") },
		"a used address":      func() (int, string, http.Header) { return get(t, other, used) },
		"an address replaced": func() (int, string, http.Header) { return get(t, other, first) },
		"an address made up":  func() (int, string, http.Header) { return get(t, other, root+enterPath[1:]) },
		"another name of the host": func() (int, string, http.Header) {
			return get(t, other, root, "Host", "evil.example", "Cookie", g.name+"="+g.pass)
		},
		"a service worker": func() (int, string, http.Header) { return get(t, own, root, "Service-Worker", "script") },
	} {
		if got, body, _ := code(); got != http.StatusForbidden {
			t.Errorf("%s gets %d %q", name, got, body)
		}
	}
	if len(asked) != 0 {
		t.Errorf("the server was asked for %s", (<-asked).URL)
	}
}

// The page shown first deletes what is stored. Only its own address leads on:
// asking for the page again, as after a failure, deletes again.
func TestGuardShowsNothingBeforeTheOldDataIsDeleted(t *testing.T) {
	g, asked := guarded(t)
	c := webView()
	for range 2 {
		code, body, header := get(t, c, g.Address(url.URL{Path: "/"}))
		if code != 200 || nextTicket.FindString(body) == "" || header.Get("Clear-Site-Data") != `"cache", "storage"` {
			t.Fatalf("it shows %d %q", code, body)
		}
	}
	if len(asked) != 0 || len(c.Jar.Cookies(&url.URL{Scheme: "http", Host: g.host})) != 0 {
		t.Error("it is let in before")
	}
	enter(t, g, c, url.URL{Path: "/"})
	if code, body, _ := get(t, c, g.Address(url.URL{Path: "/two"})); code != 200 || body != "page /two" {
		t.Errorf("once deleted, it shows %d %q", code, body)
	}
}

// The address of a page is the hub's word: it can't lead to another server.
func TestGuardLeadsOnlyToItsServer(t *testing.T) {
	g, _ := guarded(t)
	c := webView()
	enter(t, g, c, url.URL{Path: "/"})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, page := range []url.URL{{Path: "//evil.example/x"}, {Path: "evil.example"}, {Host: "evil.example", Path: "/x"}, {Scheme: "javascript", Opaque: "alert(1)"}} {
		_, _, header := get(t, c, g.Address(page))
		if to, err := url.Parse(header.Get("Location")); err != nil || to.Scheme != "http" || to.Host != g.host {
			t.Errorf("%+v leads to %q", page, header.Get("Location"))
		}
	}
}

func TestGuardLeavesNoConnectionToTheServer(t *testing.T) {
	open := make(chan net.Conn, 10)
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ended := make(chan net.Conn, 10)
	ts.Config.ConnState = func(c net.Conn, state http.ConnState) {
		switch state {
		case http.StateIdle:
			open <- c
		case http.StateClosed:
			ended <- c
		}
	}
	ts.Start()
	defer ts.Close()
	g, err := Guard(t.Context(), 1, func(context.Context) (net.Conn, error) { return net.Dial("tcp", ts.Listener.Addr().String()) })
	if err != nil {
		t.Fatal(err)
	}
	enter(t, g, webView(), url.URL{Path: "/"})
	kept := <-open
	g.Close()
	for {
		select {
		case c := <-ended:
			if c == kept {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a connection to the server stays")
		}
	}
}

func TestGuardCarriesWebSocketsUntilItEnds(t *testing.T) {
	g, _ := guarded(t)
	c := webView()
	enter(t, g, c, url.URL{Path: "/"})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, _, err := websocket.Dial(ctx, "ws://"+g.host+"/ws", nil); err == nil {
		t.Error("another app gets a WebSocket")
	}
	c.Timeout = 0
	ws, _, err := websocket.Dial(ctx, "ws://"+g.host+"/ws", &websocket.DialOptions{HTTPClient: c})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	_ = ws.Write(ctx, websocket.MessageText, []byte("hi"))
	if _, msg, err := ws.Read(ctx); err != nil || string(msg) != "echo hi" {
		t.Fatalf("got %q %v", msg, err)
	}
	g.Close()
	if _, _, err := ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Errorf("it stays open: %v", err)
	}
	if _, err := net.DialTimeout("tcp", g.host, time.Second); err == nil {
		t.Error("it still listens")
	}
}

func TestGuardLeadsToTheVeryPage(t *testing.T) {
	g, _ := guarded(t)
	page, err := url.Parse("http://localhost:3000/a%2Fb?q=%20#/c%2Fd")
	if err != nil {
		t.Fatal(err)
	}
	c := webView()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	_, _, header := enter(t, g, c, *page)
	if got, want := header.Get("Location"), "http://"+g.host+"/a%2Fb?q=%20#/c%2Fd"; got != want {
		t.Errorf("it leads to %q, want %q", got, want)
	}
}
