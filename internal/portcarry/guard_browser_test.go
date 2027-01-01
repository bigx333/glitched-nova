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

// A browser is a Chrome that has shown that it works.
type browser struct {
	cmd      *exec.Cmd
	out      string // the file with what it prints
	began    time.Time
	devtools string
}

// startBrowser starts Chrome with a profile and waits until it has loaded a page that
// clears stored data. Chrome does that only about 3 s after its start, which no flag
// changes, and on a busy machine it has hung. One that hangs is ended, and another gets
// a go, with a profile of its own unless it has to be the one of a Chrome before.
func startBrowser(t *testing.T, chrome, profile string) (b *browser, with string) {
	t.Helper()
	const tries, limit = 3, 20 * time.Second
	var printed []string
	for range tries {
		with = profile
		if with == "" {
			own, err := os.MkdirTemp("", "nova-chrome-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(own) }) // What is left of one that was killed may still write.
			with = own
		}
		b = launch(t, chrome, with, limit)
		if b.devtools != "" {
			return b, with
		}
		_ = b.cmd.Process.Kill()
		_ = b.cmd.Wait()
		printed = append(printed, b.printed())
		t.Logf("Chrome loads no page after %s", limit)
	}
	t.Fatalf("Chrome didn't come up in %d tries. It printed:\n%s", tries, strings.Join(printed, "\n---\n"))
	return nil, ""
}

// launch starts Chrome. It has no devtools if it isn't up within the limit.
func launch(t *testing.T, chrome, profile string, limit time.Duration) *browser {
	t.Helper()
	up := make(chan struct{}, 10)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Clear-Site-Data", `"storage"`) // Only of this server.
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<script>fetch("/up")</script>`)
		case "/up":
			up <- struct{}{}
		}
	}))
	defer ts.Close()
	out, err := os.Create(filepath.Join(t.TempDir(), "chrome.log")) // A pipe would keep Wait until each process of it is gone.
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	b := &browser{out: out.Name(), began: time.Now(), cmd: exec.Command(chrome, "--headless=new", "--enable-logging=stderr", "--no-sandbox", "--disable-gpu", "--no-first-run",
		"--remote-debugging-port=0", "--user-data-dir="+profile, ts.URL)}
	b.cmd.Stdout, b.cmd.Stderr = out, out
	if err := b.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-up:
		if _, at, ok := strings.Cut(b.log(), "DevTools listening on ws://"); ok {
			b.devtools, _, _ = strings.Cut(at, "/")
		}
	case <-time.After(limit):
	}
	return b
}

// open goes to an address in a new tab, as if the user had typed it.
func (b *browser) open(ctx context.Context, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+b.devtools+"/json/new?"+address, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Chrome opens no tab: %s", res.Status)
	}
	return nil
}

func (b *browser) log() string {
	raw, _ := os.ReadFile(b.out)
	return string(raw)
}

// printed is the end of the log, for whoever reads why the test failed.
func (b *browser) printed() string {
	lines := slices.DeleteFunc(strings.Split(b.log(), "\n"), func(l string) bool { return strings.Contains(l, ":dbus/") })
	return b.began.Format("started at 15:04:05\n") + strings.Join(lines[max(0, len(lines)-60):], "\n")
}

func (b *browser) close() {
	time.Sleep(time.Second) // for what it writes
	_ = b.cmd.Process.Signal(os.Interrupt)
	defer time.AfterFunc(10*time.Second, func() { _ = b.cmd.Process.Kill() }).Stop() // One that hangs.
	_ = b.cmd.Wait()
}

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
	profile, port := "", 0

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
		var b *browser
		b, profile = startBrowser(t, chrome, profile)
		defer b.close()
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()
		opened := b.open(ctx, g.Address(url.URL{Path: "/"}))
		select {
		case got := <-said:
			return got, true, nil, ""
		case <-ctx.Done():
			for range len(hit) {
				asked = append(asked, <-hit)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			return nil, false, asked, fmt.Sprintf("%s\nopened at %s (%v), got the page that deletes: %v, is past it: %v",
				b.printed(), time.Now().Add(-wait).Format("15:04:05"), opened, g.after || g.wiped, g.wiped)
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
	_, _, asked, printed := show("three", 5*time.Second)
	if len(asked) > 0 {
		t.Errorf("it is shown though something is left: %q", asked)
	}
	last.mu.Lock()
	defer last.mu.Unlock()
	if !last.after || last.ticket == "" || last.wiped {
		t.Errorf("the browser didn't get the page that deletes. Chrome printed:\n%s", printed)
	}
}
