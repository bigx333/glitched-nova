package portcarry

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Guarded carries the port of a web server over as Carrier does, for one web
// view alone. Any app of a phone can connect to its loopback interface, so a
// request is only passed on with a cookie, which the web view gets for the
// secret in the address that it is sent to. Pages of all machines have the
// same address here, so before the first page, the web view has to delete what
// another machine's page has stored at it.
//
// Cookies don't belong to a port. So the pages may not ask for anything at
// another port here, where an app could wait for the cookie. The owner of the
// web view has to keep it from going there, and has to clear the cookies when
// it goes on to another machine.
//
// The server is one without TLS: the phone doesn't know the certificate
// authority that a developer has made for theirs.
type Guarded struct {
	ln     net.Listener
	srv    *http.Server
	server *http.Transport
	cancel context.CancelFunc
	host   string // as a request has to name it
	name   string // of the cookie
	pass   string // its value

	mu     sync.Mutex
	ticket string // The secret that is good for one request, or "".
	after  bool   // Only the page that deletes has it, and gives it when done.
	wiped  bool   // Nothing of another machine is left in the web view.
	page   string // What the ticket leads to.
}

const (
	cookiePrefix = "nova_preview_"
	enterPath    = "/.nova-preview/"
)

//go:embed wipe.html
var wipePage string

// Guard carries port over: dial connects to it.
func Guard(ctx context.Context, port int, dial func(context.Context) (net.Conn, error)) (*Guarded, error) {
	ln, err := listenFor(ctx, port, dial)
	if err != nil {
		return nil, err
	}
	run, cancel := context.WithCancel(context.Background())
	g := &Guarded{ln: ln, cancel: cancel, name: cookiePrefix + rand.Text(), pass: rand.Text(),
		host: net.JoinHostPort("127.0.0.1", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))}
	g.server = &http.Transport{
		// A connection outlives the request that it was made for.
		DialContext:        func(context.Context, string, string) (net.Conn, error) { return dial(run) },
		DisableCompression: true,
		IdleConnTimeout:    time.Minute,
	}
	quiet := log.New(io.Discard, "", 0)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", g.host
			withoutPass(r.Out.Header)
		},
		Transport:      g.server,
		FlushInterval:  -1,
		ModifyResponse: g.private,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The server doesn't answer.", http.StatusBadGateway)
		},
		ErrorLog: quiet,
	}
	g.srv = &http.Server{Handler: g.handler(proxy), ReadHeaderTimeout: 10 * time.Second, ErrorLog: quiet,
		BaseContext: func(net.Listener) context.Context { return run }}
	go func() { _ = g.srv.Serve(ln) }()
	return g, nil
}

// Address is where the web view has to go for page, of which only the path,
// query and fragment count. It is good for one request, and until the next
// call.
func (g *Guarded) Address(page url.URL) string {
	to := url.URL{Scheme: "http", Host: g.host, Path: page.Path, RawPath: page.RawPath, RawQuery: page.RawQuery, Fragment: page.Fragment, RawFragment: page.RawFragment}
	if !strings.HasPrefix(to.Path, "/") {
		to.Path, to.RawPath = "/"+to.Path, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.page = to.String()
	return "http://" + g.host + g.newTicket(false)
}

// newTicket is the path that is let in next. It needs mu.
func (g *Guarded) newTicket(after bool) string {
	g.ticket, g.after = rand.Text(), after
	return enterPath + g.ticket
}

// Close ends it with all its connections.
func (g *Guarded) Close() {
	g.cancel()
	_ = g.srv.Close()
	g.server.CloseIdleConnections()
}

func (g *Guarded) handler(server http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != g.host {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if ticket, ok := strings.CutPrefix(r.URL.Path, enterPath); ok {
			g.enter(w, r, ticket)
			return
		}
		c, err := r.Cookie(g.name)
		// A service worker would stay and answer for the next machine.
		if err != nil || !same(c.Value, g.pass) || r.Header.Get("Service-Worker") != "" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		server.ServeHTTP(w, r)
	})
}

// enter lets the web view in: the first time through a page that deletes what
// is stored, and only goes on when nothing is left.
func (g *Guarded) enter(w http.ResponseWriter, r *http.Request, ticket string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet || g.ticket == "" || !same(ticket, g.ticket) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	g.ticket = ""
	g.wiped = g.wiped || g.after
	if !g.wiped {
		nonce := rand.Text()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'")
		h.Set("Clear-Site-Data", `"cache", "storage"`)
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, strings.NewReplacer("{{nonce}}", nonce, "{{next}}", g.newTicket(true)).Replace(wipePage))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: g.name, Value: g.pass, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, g.page, http.StatusSeeOther)
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// withoutPass takes the guards' cookies out of what the server gets.
func withoutPass(h http.Header) {
	var keep []string
	for _, line := range h["Cookie"] {
		for part := range strings.SplitSeq(line, ";") {
			if part = strings.TrimSpace(part); part != "" && !strings.HasPrefix(part, cookiePrefix) {
				keep = append(keep, part)
			}
		}
	}
	h.Del("Cookie")
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
}

// private keeps the web view from storing the answer, which it would show for
// another machine's page of that name, the server from setting the guards'
// cookies, and its pages from sending them to another port here. What else
// they may do is up to the server.
func (g *Guarded) private(r *http.Response) error {
	from := "'self' ws://" + g.host + " https: wss:"
	r.Header.Add("Content-Security-Policy", "default-src "+from+" data: blob: 'unsafe-inline' 'unsafe-eval'; form-action "+from)
	r.Header.Set("Cache-Control", "no-store")
	r.Header.Del("Expires")
	r.Header.Del("WWW-Authenticate") // The web view would give the name and password to the next machine too.
	set := r.Header["Set-Cookie"]
	r.Header.Del("Set-Cookie")
	for _, c := range set {
		if !strings.HasPrefix(strings.TrimSpace(c), cookiePrefix) {
			r.Header.Add("Set-Cookie", c)
		}
	}
	return nil
}
