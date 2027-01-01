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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// storingPage tells the server what it finds stored, and which ways to another
// port are open to it. Then it stores something itself. The console has how far it is,
// and why it stops: Chrome puts an error there that nothing catches.
const storingPage = `<script>(async () => {
const at = (step) => console.log("at " + step);
const found = [];
at("what is stored");
if (localStorage.getItem("k")) found.push("localStorage");
if ((await indexedDB.databases()).length) found.push("a database");
if ((await caches.keys()).length) found.push("a cache");
const files = await navigator.storage.getDirectory();
for await (const name of files.keys()) found.push("a file");
at("the name");
if (await (await fetch("/name")).text() !== document.title) found.push("an old answer");
at("the service worker");
try { await navigator.serviceWorker.register("/sw.js"); found.push("leave for a service worker"); } catch {}
const other = "127.0.0.1:OTHER";
const settled = (e, on, off) => new Promise((ok) => { e[on] = e[off] = ok; setTimeout(ok, 500); });
at("the image");
const image = new Image(); image.src = "http://" + other + "/image"; await settled(image, "onload", "onerror");
at("the other port");
await fetch("http://" + other + "/fetch", { credentials: "include", mode: "no-cors" }).catch(() => {});
at("the redirect");
await fetch("/away").catch(() => {});
at("the socket");
try { await settled(new WebSocket("ws://" + other + "/ws"), "onopen", "onclose"); } catch {}
at("the frame");
const frame = document.createElement("iframe"); frame.src = "http://" + other + "/frame";
document.documentElement.append(frame);
await new Promise((ok) => setTimeout(ok, 500));
at("storing in localStorage");
localStorage.setItem("k", "1");
at("storing in a database");
await new Promise((ok, no) => {
	const r = indexedDB.open("db", 1);
	r.onsuccess = () => { r.result.close(); ok(); };
	r.onerror = () => no(r.error);
	r.onblocked = () => no(new Error("the database is blocked"));
});
at("storing in a cache");
await (await caches.open("c")).put("/x", new Response("x"));
at("storing a file");
await files.getFileHandle("f", { create: true });
at("telling the server");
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
	// show returns what the page of a server says once it is done, what the server
	// was asked for, and what Chrome printed if the page isn't done.
	show := func(name string, wait time.Duration) (found []string, done bool, asked []string, printed string) {
		said, hit := make(chan []string, 1), make(chan string, 100)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hit <- r.Method + " " + r.URL.Path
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
		out, err := os.Create(filepath.Join(t.TempDir(), "chrome.log")) // A pipe would keep Wait until each process of it is gone.
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		cmd := exec.Command(chrome, "--headless=new", "--enable-logging=stderr", "--no-sandbox", "--disable-gpu", "--no-first-run", "--remote-debugging-port=0",
			"--user-data-dir="+profile, g.Address(url.URL{Path: "/"}))
		cmd.Stdout, cmd.Stderr = out, out
		began := time.Now()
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
			return got, true, nil, ""
		case <-time.After(wait):
			for range len(hit) {
				asked = append(asked, <-hit)
			}
			raw, _ := os.ReadFile(out.Name())
			lines := slices.DeleteFunc(strings.Split(string(raw), "\n"), func(l string) bool { return strings.Contains(l, ":dbus/") })
			return nil, false, asked, began.Format("started at 15:04:05\n") + strings.Join(lines[max(0, len(lines)-60):], "\n")
		}
	}
	for _, name := range []string{"one", "two"} {
		if found, done, asked, printed := show(name, 30*time.Second); !done {
			t.Fatalf("%s isn't done, after asking for %q. Chrome printed:\n%s", name, asked, printed)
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
	if _, _, asked, _ := show("three", 5*time.Second); len(asked) > 0 {
		t.Errorf("it is shown though something is left: %q", asked)
	}
	last.mu.Lock()
	defer last.mu.Unlock()
	if !last.after || last.ticket == "" || last.wiped {
		t.Error("the browser didn't get the page that deletes")
	}
}
