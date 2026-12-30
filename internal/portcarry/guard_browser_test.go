package portcarry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// storingPage tells the server what it finds stored, and which ways to another
// port are open to it. Then it stores something itself.
const storingPage = `<script>(async () => {
const found = [];
if (localStorage.getItem("k")) found.push("localStorage");
if ((await indexedDB.databases()).length) found.push("a database");
if ((await caches.keys()).length) found.push("a cache");
const files = await navigator.storage.getDirectory();
for await (const name of files.keys()) found.push("a file");
if (await (await fetch("/name")).text() !== document.title) found.push("an old answer");
try { await navigator.serviceWorker.register("/sw.js"); found.push("leave for a service worker"); } catch {}
const other = "127.0.0.1:OTHER";
const settled = (e, on, off) => new Promise((ok) => { e[on] = e[off] = ok; setTimeout(ok, 500); });
const image = new Image(); image.src = "http://" + other + "/image"; await settled(image, "onload", "onerror");
await fetch("http://" + other + "/fetch", { credentials: "include", mode: "no-cors" }).catch(() => {});
await fetch("/away").catch(() => {});
try { await settled(new WebSocket("ws://" + other + "/ws"), "onopen", "onclose"); } catch {}
const frame = document.createElement("iframe"); frame.src = "http://" + other + "/frame";
document.documentElement.append(frame);
await new Promise((ok) => setTimeout(ok, 500));
localStorage.setItem("k", "1");
await new Promise((ok) => { const r = indexedDB.open("db", 1); r.onsuccess = () => { r.result.close(); ok(); }; });
await (await caches.open("c")).put("/x", new Response("x"));
await files.getFileHandle("f", { create: true });
await fetch("/found", { method: "POST", body: JSON.stringify(found) });
const form = document.createElement("form"); form.action = "http://" + other + "/form"; form.method = "post";
document.documentElement.append(form); form.submit();
})()</script>`

// In a real browser, a page finds nothing of the one before it at the same
// address, and can't take the cookie to another port. If something can't be
// deleted, it isn't shown.
func TestGuardInABrowser(t *testing.T) {
	var chrome string
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if at, err := exec.LookPath(name); err == nil {
			chrome = at
			break
		}
	}
	if chrome == "" || testing.Short() {
		t.Skip("needs Chrome")
	}
	away := make(chan string, 20)
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { away <- r.URL.Path }))
	defer other.Close()
	_, otherPort, _ := net.SplitHostPort(other.Listener.Addr().String())
	profile, port := t.TempDir(), 0

	var last *Guarded
	// show returns what the page of a server says once it is done, and how often
	// the server was asked for something.
	show := func(name string, wait time.Duration) (found []string, done bool, asked int) {
		said, hit := make(chan []string, 1), make(chan struct{}, 100)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit <- struct{}{}
			switch r.URL.Path {
			case "/":
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprint(w, "<title>"+name+"</title>"+strings.ReplaceAll(storingPage, "OTHER", otherPort))
			case "/name":
				w.Header().Set("Cache-Control", "max-age=31536000, immutable")
				fmt.Fprint(w, name)
			case "/away":
				http.Redirect(w, r, other.URL+"/redirect", http.StatusFound)
			case "/sw.js":
				w.Header().Set("Content-Type", "text/javascript")
			case "/found":
				var got []string
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &got)
				said <- got
			}
		}))
		defer ts.Close()
		g, err := Guard(t.Context(), max(port, 1), func(ctx context.Context) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", ts.Listener.Addr().String())
		})
		if err != nil {
			t.Fatal(err)
		}
		defer g.Close()
		last = g
		_, at, _ := net.SplitHostPort(g.host)
		if now, _ := strconv.Atoi(at); port != 0 && now != port {
			t.Skip("another program took the port")
		} else {
			port = now
		}
		cmd := exec.Command(chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--no-first-run", "--remote-debugging-port=0",
			"--user-data-dir="+profile, g.Address(url.URL{Path: "/"}))
		if err := cmd.Start(); err != nil {
			t.Skip(err)
		}
		defer func() {
			time.Sleep(time.Second) // for what it writes
			_ = cmd.Process.Signal(os.Interrupt)
			_ = cmd.Wait()
		}()
		select {
		case got := <-said:
			return got, true, len(hit)
		case <-time.After(wait):
			return nil, false, len(hit)
		}
	}
	for _, name := range []string{"one", "two"} {
		if found, done, asked := show(name, 30*time.Second); !done {
			t.Fatalf("%s isn't done, after asking %d times", name, asked)
		} else if len(found) > 0 {
			t.Errorf("%s finds %q", name, found)
		}
	}
	if len(away) > 0 {
		t.Errorf("the page got to another port with %s", <-away)
	}
	real := wipePage
	defer func() { wipePage = real }()
	wipePage = strings.Replace(real, "(async () => {", `indexedDB.databases = async () => [{ name: "stuck" }]; (async () => {`, 1)
	if _, _, asked := show("three", 5*time.Second); asked > 0 {
		t.Error("it is shown though something is left")
	}
	last.mu.Lock()
	defer last.mu.Unlock()
	if !last.after || last.ticket == "" || last.wiped {
		t.Error("the browser didn't get the page that deletes")
	}
}
