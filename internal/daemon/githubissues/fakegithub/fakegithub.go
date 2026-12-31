// Package fakegithub is a GitHub for tests, with the parts of its REST API that
// the issue sync uses.
package fakegithub

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
)

// Token is the login that Server accepts.
const Token = "fake-token"

type user struct {
	Login string `json:"login"`
}

type Label struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type Issue struct {
	Number    int       `json:"number"`
	URL       string    `json:"html_url"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	Reason    string    `json:"state_reason,omitempty"`
	Labels    []Label   `json:"labels"`
	User      user      `json:"user"`
	Comments  int       `json:"comments"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Pull      any       `json:"pull_request,omitempty"`
}

type Comment struct {
	ID        int64     `json:"id"`
	URL       string    `json:"html_url"`
	IssueURL  string    `json:"issue_url"`
	Body      string    `json:"body"`
	User      user      `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Server has one repository. Change its fields only inside Do.
type Server struct {
	URL string

	mu        sync.Mutex
	RepoID    int64
	Name      string // o/r at first
	OldNames  []string
	Private   bool
	HasIssues bool
	ReadOnly  bool
	Account   string // who has Token
	Login     error  // why there is no login
	Issues    []*Issue
	Comments  []*Comment
	Labels    []Label
	Left      int // requests until the limit
	// Fail answers a request itself if it returns a status.
	Fail func(r *http.Request) (status int, header map[string]string, body string)
	// CutOff makes a change but breaks the connection instead of answering.
	CutOff func(r *http.Request) bool

	clock    time.Time
	lastID   int64
	requests []string // that weren't answered with 304
	same     int
}

func New(t testing.TB) *Server {
	s := &Server{RepoID: 77, Name: "o/r", Private: true, HasIssues: true, Account: "hub", Left: 5000, clock: time.Now().UTC().Truncate(time.Second)}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	s.Do(func() { s.URL = h.URL })
	return s
}

// Do runs f while no request is answered.
func (s *Server) Do(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// Now is the server's time. It goes on by a second with each change.
func (s *Server) Now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clock
}

// Pass moves the time on.
func (s *Server) Pass(d time.Duration) { s.Do(func() { s.clock = s.clock.Add(d) }) }

func (s *Server) tick() time.Time {
	s.clock = s.clock.Add(time.Second)
	// What is new now is never older than a sync that has started already.
	if now := time.Now().UTC(); s.clock.Before(now) {
		s.clock = now.Truncate(time.Second).Add(time.Second)
	}
	return s.clock
}

// Took returns the requests since the last call, without those that GitHub
// answered with "not modified", and how many of those there were.
func (s *Server) Took() (requests []string, same int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests, same = s.requests, s.same
	s.requests, s.same = nil, 0
	return requests, same
}

// Add makes an issue as somebody on GitHub.
func (s *Server) Add(login, title, body string, labels ...string) *Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(login, title, body, labels)
}

func (s *Server) add(login, title, body string, labels []string) *Issue {
	now := s.tick()
	i := &Issue{Number: len(s.Issues) + 1, Title: title, Body: body, State: "open", User: user{login}, CreatedAt: now, UpdatedAt: now}
	i.URL = fmt.Sprintf("https://github.com/%s/issues/%d", s.Name, i.Number)
	i.Labels = s.labels(labels)
	s.Issues = append(s.Issues, i)
	return i
}

func (s *Server) labels(names []string) []Label {
	out := []Label{}
	for _, n := range names {
		at := slices.IndexFunc(s.Labels, func(l Label) bool { return strings.EqualFold(l.Name, n) })
		if at < 0 {
			at = len(s.Labels)
			s.Labels = append(s.Labels, Label{n, "ededed"})
		}
		out = append(out, s.Labels[at])
	}
	return out
}

// Change edits an issue as somebody on GitHub.
func (s *Server) Change(number int, f func(*Issue)) {
	s.Do(func() {
		i := s.Issues[number-1]
		f(i)
		i.UpdatedAt = s.tick()
	})
}

// Comment adds a comment as somebody on GitHub.
func (s *Server) Comment(login string, number int, body string) *Comment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.comment(login, number, body)
}

func (s *Server) comment(login string, number int, body string) *Comment {
	now := s.tick()
	s.lastID++
	c := &Comment{ID: s.lastID, Body: body, User: user{login}, CreatedAt: now, UpdatedAt: now}
	c.IssueURL = fmt.Sprintf("%s/repos/%s/issues/%d", s.URL, s.Name, number)
	c.URL = fmt.Sprintf("https://github.com/%s/issues/%d#issuecomment-%d", s.Name, number, c.ID)
	s.Comments = append(s.Comments, c)
	s.Issues[number-1].Comments++
	s.Issues[number-1].UpdatedAt = now
	return c
}

// GitHubLogin and GitHubLoginStamp make it the login of the hub too.
func (s *Server) GitHubLogin(context.Context) (git.GitHubLogin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Login != nil {
		return git.GitHubLogin{}, s.Login
	}
	return git.GitHubLogin{Token: Token, Account: s.Account}, nil
}

func (s *Server) GitHubLoginStamp() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprint(s.Account, s.Login)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+Token {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Date", s.clock.Format(http.TimeFormat))
	if s.Fail != nil {
		if status, header, body := s.Fail(r); status != 0 {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
			return
		}
	}
	status, answer := s.answer(w, r)
	if r.Method != http.MethodGet && s.CutOff != nil && s.CutOff(r) {
		panic(http.ErrAbortHandler)
	}
	raw, _ := json.Marshal(answer)
	h := fnv.New64a()
	h.Write(raw)
	tag := fmt.Sprintf(`W/"%x"`, h.Sum64())
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && status == http.StatusOK {
		w.Header().Set("ETag", tag)
	}
	line := r.Method + " " + r.URL.RequestURI()
	if status == http.StatusOK && r.Header.Get("If-None-Match") == tag {
		s.same++
		status, raw = http.StatusNotModified, nil
	} else {
		s.requests = append(s.requests, line)
		s.Left--
	}
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(s.Left, 0)))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(s.clock.Add(time.Hour).Unix(), 10))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func said(message string) map[string]string { return map[string]string{"message": message} }

func (s *Server) answer(w http.ResponseWriter, r *http.Request) (int, any) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	byID := fmt.Sprintf("repositories/%d", s.RepoID)
	rest, ok := strings.CutPrefix(path, byID)
	if !ok {
		rest, ok = strings.CutPrefix(path, "repos/"+s.Name)
	}
	if !ok {
		for _, old := range s.OldNames {
			if after, was := strings.CutPrefix(path, "repos/"+old); was {
				w.Header().Set("Location", s.URL+"/"+byID+after)
				return http.StatusMovedPermanently, said("Moved Permanently")
			}
		}
		return http.StatusNotFound, said("Not Found")
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if parts[0] == "" {
		return http.StatusOK, map[string]any{
			"id": s.RepoID, "full_name": s.Name, "html_url": "https://github.com/" + s.Name, "private": s.Private,
			"has_issues": s.HasIssues, "permissions": map[string]bool{"push": !s.ReadOnly},
		}
	}
	write := r.Method != http.MethodGet
	if write && s.ReadOnly {
		return http.StatusForbidden, said("Resource not accessible")
	}
	if parts[0] == "labels" && write {
		var l Label
		_ = json.NewDecoder(r.Body).Decode(&l)
		if slices.ContainsFunc(s.Labels, func(have Label) bool { return strings.EqualFold(have.Name, l.Name) }) {
			return http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed", "errors": []any{map[string]string{"resource": "Label", "code": "already_exists", "field": "name"}}}
		}
		if len(l.Color) != 6 && l.Color != "" {
			return http.StatusUnprocessableEntity, said("Validation Failed")
		}
		s.Labels = append(s.Labels, l)
		return http.StatusCreated, l
	}
	if parts[0] != "issues" {
		return http.StatusNotFound, said("Not Found")
	}
	if !s.HasIssues {
		return http.StatusGone, said("Issues are disabled for this repo")
	}
	switch {
	case len(parts) == 1 && write:
		var e edit
		_ = json.NewDecoder(r.Body).Decode(&e)
		if e.Title == nil || *e.Title == "" || !e.fits() {
			return http.StatusUnprocessableEntity, said("Validation Failed")
		}
		return http.StatusCreated, s.add(s.Account, *e.Title, deref(e.Body), e.Labels)
	case len(parts) == 1 && r.URL.Query().Get("direction") == "desc": // By creation.
		list := slices.DeleteFunc(slices.Clone(s.Issues), func(i *Issue) bool { return i.User.Login != r.URL.Query().Get("creator") })
		slices.Reverse(list)
		return http.StatusOK, cut(s, w, r, list)
	case len(parts) == 1:
		return http.StatusOK, page(s, w, r, s.Issues, func(i *Issue) time.Time { return i.UpdatedAt })
	case parts[1] == "comments":
		return http.StatusOK, page(s, w, r, s.Comments, func(c *Comment) time.Time { return c.UpdatedAt })
	}
	n, _ := strconv.Atoi(parts[1])
	if n < 1 || n > len(s.Issues) {
		return http.StatusNotFound, said("Not Found")
	}
	i := s.Issues[n-1]
	if len(parts) == 3 && parts[2] == "comments" {
		if write {
			var c struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&c)
			if c.Body == "" || len(c.Body) > maxBody {
				return http.StatusUnprocessableEntity, said("Validation Failed")
			}
			return http.StatusCreated, s.comment(s.Account, n, c.Body)
		}
		var on []*Comment
		for _, c := range s.Comments {
			if strings.HasSuffix(c.IssueURL, "/"+parts[1]) {
				on = append(on, c)
			}
		}
		return http.StatusOK, cut(s, w, r, on)
	}
	if i.State == "deleted" {
		return http.StatusGone, said("This issue was deleted")
	}
	if write {
		var e edit
		_ = json.NewDecoder(r.Body).Decode(&e)
		if !e.fits() {
			return http.StatusUnprocessableEntity, said("Validation Failed")
		}
		i.Title, i.Body = cmp.Or(deref(e.Title), i.Title), derefOr(e.Body, i.Body)
		if e.State != nil {
			i.State, i.Reason = *e.State, deref(e.Reason)
		}
		if e.Labels != nil {
			i.Labels = s.labels(e.Labels)
		}
		i.UpdatedAt = s.tick()
	}
	return http.StatusOK, i
}

const maxBody = 65536

type edit struct {
	Title  *string  `json:"title"`
	Body   *string  `json:"body"`
	State  *string  `json:"state"`
	Reason *string  `json:"state_reason"`
	Labels []string `json:"labels"`
}

func (e edit) fits() bool { return len(deref(e.Title)) <= 256 && len(deref(e.Body)) <= maxBody }

func deref(s *string) string { return derefOr(s, "") }

func derefOr(s *string, or string) string {
	if s == nil {
		return or
	}
	return *s
}

func page[T any](s *Server, w http.ResponseWriter, r *http.Request, all []T, changed func(T) time.Time) []T {
	since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	list := slices.DeleteFunc(slices.Clone(all), func(x T) bool {
		i, isIssue := any(x).(*Issue)
		return changed(x).Before(since) || (isIssue && r.URL.Query().Get("state") == "open" && i.State != "open")
	})
	if r.URL.Query().Get("sort") == "updated" {
		slices.SortStableFunc(list, func(a, b T) int { return changed(a).Compare(changed(b)) })
	}
	return cut(s, w, r, list)
}

func cut[T any](s *Server, w http.ResponseWriter, r *http.Request, list []T) []T {
	q := r.URL.Query()
	per, _ := strconv.Atoi(q.Get("per_page"))
	at, _ := strconv.Atoi(q.Get("page"))
	at = max(at, 1)
	from := min((at-1)*per, len(list))
	to := min(from+per, len(list))
	if to < len(list) {
		q.Set("page", strconv.Itoa(at+1))
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?%s>; rel="next", <%s>; rel="last"`, s.URL, r.URL.Path, q.Encode(), s.URL))
	}
	return append([]T{}, list[from:to]...)
}
