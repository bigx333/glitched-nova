// Package githubissues syncs the issues of a project with GitHub. Only the hub
// runs it.
package githubissues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
)

const (
	githubAPI      = "https://api.github.com"
	pageSize       = 100
	maxReply       = 32 << 20
	requestTimeout = 30 * time.Second
	// loginAge is how long a login is reused. gh may raise a keychain prompt, so
	// it isn't asked for every poll.
	loginAge = 5 * time.Minute
	// readAgain makes up for changes that GitHub lists late, and for clocks.
	readAgain = time.Minute
	// limitPause is the wait after a refusal for asking too much that names none.
	limitPause = time.Minute
)

// Problem says why GitHub didn't do something.
type Problem string

const (
	NoLogin     Problem = "no_login"
	NoAccess    Problem = "no_access"
	IssuesOff   Problem = "issues_off"
	Gone        Problem = "gone"  // deleted
	Moved       Problem = "moved" // the repository was renamed, or the issue is in another one
	RateLimited Problem = "rate_limited"
	Refused     Problem = "refused" // the text or a label
	Unreachable Problem = "unreachable"
)

// Error is a failure in words for the user. It never holds what GitHub or the
// network layer said.
type Error struct {
	Problem Problem
	Message string
	RetryAt time.Time // set when RateLimited
	// Unsure means that GitHub may have done it nevertheless.
	Unsure bool
}

func (e *Error) Error() string { return e.Message }

// Logins is the hub's own GitHub login, see git.PullsClient.
type Logins interface {
	GitHubLogin(context.Context) (git.GitHubLogin, error)
	GitHubLoginStamp() string
}

// Client asks GitHub's REST API.
type Client struct {
	*conn
	as string // the only account that may be used, if set
}

type conn struct {
	logins Logins
	base   string
	http   *http.Client
	now    func() time.Time

	mu      sync.Mutex
	login   git.GitHubLogin
	loginAt time.Time
	stamp   string
	pause   time.Time // no requests until then
}

// Option configures a Client.
type Option func(*Client)

// WithAPI has the client ask another server, for tests.
func WithAPI(base string) Option {
	return func(c *Client) {
		c.base = strings.TrimSuffix(base, "/")
		// A test server that closes also cuts the connections of the default one.
		c.http.Transport = http.DefaultTransport.(*http.Transport).Clone()
	}
}

// WithClock replaces the clock, for tests.
func WithClock(now func() time.Time) Option { return func(c *Client) { c.now = now } }

func NewClient(logins Logins, opts ...Option) *Client {
	c := &Client{conn: &conn{logins: logins, base: githubAPI, now: time.Now, http: &http.Client{
		Timeout: requestTimeout,
		// A POST would be repeated as a GET.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}}
	for _, o := range opts {
		o(c)
	}
	return c
}

// As returns a client that refuses to go on when the hub's login changes to
// another account.
func (c *Client) As(account string) *Client { return &Client{conn: c.conn, as: account} }

// Repo is a repository as the hub's login sees it.
type Repo struct {
	ID        int64  `json:"id"`
	Name      string `json:"full_name"`
	URL       string `json:"html_url"`
	Private   bool   `json:"private"`
	HasIssues bool   `json:"has_issues"`
	Archived  bool   `json:"archived"`
	Can       struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

// User is who wrote something. GitHub leaves it out for a deleted account.
type User struct {
	Login string `json:"login"`
}

type Label struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"` // like d73a4a
}

type Issue struct {
	Number      int             `json:"number"`
	URL         string          `json:"html_url"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	State       string          `json:"state"`        // open or closed
	Reason      string          `json:"state_reason"` // completed, not_planned, duplicate, reopened
	Labels      []Label         `json:"labels"`
	User        *User           `json:"user"`
	Comments    int             `json:"comments"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	PullRequest json.RawMessage `json:"pull_request"`
}

// IsPull reports whether it is a pull request, which GitHub lists as an issue.
func (i Issue) IsPull() bool { return len(i.PullRequest) > 0 && string(i.PullRequest) != "null" }

type Comment struct {
	ID        int64     `json:"id"`
	URL       string    `json:"html_url"`
	IssueURL  string    `json:"issue_url"`
	Body      string    `json:"body"`
	User      *User     `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Issue returns the number of the issue or pull request it is on.
func (c Comment) Issue() int {
	n, _ := strconv.Atoi(c.IssueURL[strings.LastIndexByte(c.IssueURL, '/')+1:])
	return n
}

// Edit is a new issue, or what to change of one. Nil fields stay as they are.
type Edit struct {
	Title  *string  `json:"title,omitempty"`
	Body   *string  `json:"body,omitempty"`
	State  *string  `json:"state,omitempty"`
	Reason *string  `json:"state_reason,omitempty"`
	Labels []string `json:"labels,omitzero"`
}

// Account returns the name of the hub's GitHub login.
func (c *Client) Account(ctx context.Context) (string, error) {
	l, err := c.useLogin(ctx)
	return l.Account, err
}

func (c *Client) useLogin(ctx context.Context) (git.GitHubLogin, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stamp := c.logins.GitHubLoginStamp()
	if c.login.Token != "" && stamp == c.stamp && c.now().Sub(c.loginAt) < loginAge {
		return c.login, nil
	}
	l, err := c.logins.GitHubLogin(ctx)
	if err != nil {
		c.login = git.GitHubLogin{}
		var known *git.GitHubLoginError
		if errors.As(err, &known) {
			return l, &Error{Problem: NoLogin, Message: known.Error()}
		}
		return l, &Error{Problem: NoLogin, Message: "The hub's GitHub login could not be read."}
	}
	if l.Account == "" {
		return l, unreachable(false)
	}
	c.login, c.loginAt, c.stamp = l, c.now(), stamp
	return l, nil
}

func unreachable(unsure bool) *Error {
	return &Error{Problem: Unreachable, Message: "GitHub couldn't be reached. Nova tries again by itself.", Unsure: unsure}
}

// Repo returns a repository by its name, also by an earlier one. With the ETag
// of an earlier answer, changed is false if nothing is new.
func (c *Client) Repo(ctx context.Context, name, etag string) (r Repo, newTag string, changed bool, err error) {
	path := "/repos/" + name
	res, err := c.do(ctx, http.MethodGet, path, etag, nil)
	if e := (*Error)(nil); errors.As(err, &e) && e.Problem == Moved && res.location != "" {
		res, err = c.do(ctx, http.MethodGet, res.location, "", nil)
	}
	if err != nil || res.same {
		return Repo{}, etag, false, err
	}
	if err := res.decode(&r); err != nil {
		return Repo{}, "", false, err
	}
	return r, res.etag, true, nil
}

// Issues returns a page of the issues and pull requests that changed since at,
// and where to go on. more means that there is another page.
func (c *Client) Issues(ctx context.Context, repo string, at store.GitHubCursor) (list []Issue, next store.GitHubCursor, more bool, err error) {
	// By creation, GitHub's next page goes on after the last entry. By change, an
	// entry that changes meanwhile would pull an unread one onto a read page.
	return changes[Issue](ctx, c, "/repos/"+repo+"/issues?state=all&sort=created&", at, nil)
}

// Comments is Issues for the comments on all issues and pull requests, except
// that a time goes on from the last entry: GitHub only counts pages here, so a
// deleted comment would pull an unread one onto a read page. That can still
// lose a comment if more than 100 changed in the same second.
func (c *Client) Comments(ctx context.Context, repo string, at store.GitHubCursor) (list []Comment, next store.GitHubCursor, more bool, err error) {
	return changes(ctx, c, "/repos/"+repo+"/issues/comments?sort=updated&", at, func(m Comment) time.Time { return m.UpdatedAt })
}

// changes reads a page. What joins a page that was read is found next time, as
// that goes on from when this list began.
func changes[T any](ctx context.Context, c *Client, path string, at store.GitHubCursor, changed func(T) time.Time) ([]T, store.GitHubCursor, bool, error) {
	tag := at.ETag
	if at.Next != "" {
		path, tag = at.Next, ""
	} else {
		q := url.Values{"direction": {"asc"}, "per_page": {strconv.Itoa(pageSize)}}
		if !at.Since.IsZero() {
			q.Set("since", at.Since.UTC().Format(time.RFC3339))
		}
		path += q.Encode()
	}
	res, err := c.do(ctx, http.MethodGet, path, tag, nil)
	if err != nil || res.same {
		return nil, at, false, err
	}
	var list []T
	if err := res.decode(&list); err != nil {
		return nil, at, false, err
	}
	if at.Began.IsZero() {
		at.Began = res.at
	}
	switch {
	case res.next != "" && changed != nil && len(list) > 0 && changed(list[len(list)-1]).After(at.Since):
		return list, store.GitHubCursor{Since: changed(list[len(list)-1]), Began: at.Began}, true, nil
	case res.next != "":
		return list, store.GitHubCursor{Since: at.Since, Next: res.next, Began: at.Began}, true, nil
	case at.Next == "" && len(list) == 0:
		return nil, store.GitHubCursor{Since: at.Since, ETag: res.etag}, false, nil
	}
	return list, store.GitHubCursor{Since: at.Began.Add(-readAgain)}, false, nil
}

// OpenIssues returns a page, from 1, of the open issues and pull requests.
func (c *Client) OpenIssues(ctx context.Context, repo string, page int) (list []Issue, more bool, err error) {
	list, err = ask[[]Issue](ctx, c, http.MethodGet, fmt.Sprintf("/repos/%s/issues?state=open&per_page=%d&page=%d", repo, pageSize, page), nil)
	return list, len(list) >= pageSize, err
}

// NewestIssuesBy returns a page, from 1, of what an account opened, newest first.
func (c *Client) NewestIssuesBy(ctx context.Context, repo, login string, page int) (list []Issue, more bool, err error) {
	list, err = ask[[]Issue](ctx, c, http.MethodGet, fmt.Sprintf("/repos/%s/issues?state=all&creator=%s&sort=created&direction=desc&per_page=%d&page=%d", repo, url.QueryEscape(login), pageSize, page), nil)
	return list, len(list) >= pageSize, err
}

// Issue returns one issue as it is now.
func (c *Client) Issue(ctx context.Context, repo string, number int) (Issue, error) {
	return ask[Issue](ctx, c, http.MethodGet, issuePath(repo, number), nil)
}

// CreateIssue makes an issue. GitHub adds labels that it doesn't have.
func (c *Client) CreateIssue(ctx context.Context, repo string, e Edit) (Issue, error) {
	return ask[Issue](ctx, c, http.MethodPost, "/repos/"+repo+"/issues", e)
}

func (c *Client) EditIssue(ctx context.Context, repo string, number int, e Edit) (Issue, error) {
	return ask[Issue](ctx, c, http.MethodPatch, issuePath(repo, number), e)
}

// IssueComments returns a page, from 1, of the comments on one issue.
func (c *Client) IssueComments(ctx context.Context, repo string, number, page int) (list []Comment, more bool, err error) {
	list, err = ask[[]Comment](ctx, c, http.MethodGet, fmt.Sprintf("%s/comments?per_page=%d&page=%d", issuePath(repo, number), pageSize, page), nil)
	return list, len(list) >= pageSize, err
}

func (c *Client) CreateComment(ctx context.Context, repo string, number int, body string) (Comment, error) {
	return ask[Comment](ctx, c, http.MethodPost, issuePath(repo, number)+"/comments", map[string]string{"body": body})
}

// CreateLabel adds a label to the repository, unless it has one of that name.
func (c *Client) CreateLabel(ctx context.Context, repo string, l Label) error {
	res, err := c.do(ctx, http.MethodPost, "/repos/"+repo+"/labels", "", l)
	if e := (*Error)(nil); errors.As(err, &e) && e.Problem == Refused && strings.Contains(string(res.body), `"already_exists"`) {
		return nil
	}
	return err
}

func issuePath(repo string, number int) string {
	return "/repos/" + repo + "/issues/" + strconv.Itoa(number)
}

func ask[T any](ctx context.Context, c *Client, method, path string, body any) (T, error) {
	var out T
	res, err := c.do(ctx, method, path, "", body)
	if err == nil {
		err = res.decode(&out)
	}
	return out, err
}

type reply struct {
	method   string
	body     []byte
	etag     string
	same     bool   // nothing is new since the ETag
	location string // a path of the API, when Moved
	next     string // the path of the next page
	at       time.Time
}

func (r reply) decode(to any) error {
	if json.Unmarshal(r.body, to) != nil {
		return unreachable(r.method != http.MethodGet)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path, etag string, body any) (reply, error) {
	c.mu.Lock()
	pause := c.pause
	c.mu.Unlock()
	if c.now().Before(pause) {
		return reply{}, limited(pause)
	}
	login, err := c.useLogin(ctx)
	if err != nil {
		return reply{}, err
	}
	if c.as != "" && !strings.EqualFold(login.Account, c.as) {
		return reply{}, &Error{Problem: NoLogin, Message: "The hub is signed in to GitHub with another account now."}
	}
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return reply{}, err
		}
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, sent)
	if err != nil {
		return reply{}, &Error{Problem: NoAccess, Message: "This isn't a repository on GitHub."}
	}
	req.Header.Set("Authorization", "Bearer "+login.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "glitched-nova")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	writes := method != http.MethodGet
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			slog.Info("GitHub didn't answer about issues", "method", method, "err", err)
		}
		return reply{}, unreachable(writes)
	}
	defer res.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(res.Body, maxReply))
	out := reply{method: method, body: raw, etag: res.Header.Get("ETag"), same: res.StatusCode == http.StatusNotModified}
	if out.at, err = http.ParseTime(res.Header.Get("Date")); err != nil {
		out.at = c.now()
	}
	if m := nextPage.FindStringSubmatch(res.Header.Get("Link")); m != nil {
		out.next = c.pathOf(m[1])
	}
	wait := c.noteLimit(res)
	if out.same || (readErr == nil && res.StatusCode/100 == 2) {
		return out, nil
	}
	if readErr != nil {
		return reply{}, unreachable(writes)
	}
	return c.failure(res, out, wait)
}

// noteLimit stops asking while less than a tenth of the hourly limit is left,
// which the user's own gh shares. It returns the end of a pause that res asks for.
func (c *Client) noteLimit(res *http.Response) time.Time {
	num := func(name string) (int64, bool) {
		n, err := strconv.ParseInt(res.Header.Get(name), 10, 64)
		return n, err == nil
	}
	var until, asked time.Time
	left, ok := num("X-RateLimit-Remaining")
	limit, _ := num("X-RateLimit-Limit")
	if reset, has := num("X-RateLimit-Reset"); ok && has && (left == 0 || left < limit/10) {
		until = time.Unix(reset, 0)
		if left == 0 {
			asked = until
		}
	}
	if s, ok := num("Retry-After"); ok {
		asked = c.now().Add(time.Duration(s) * time.Second)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range []time.Time{until, asked} {
		if t.After(c.pause) {
			c.pause = t
		}
	}
	return asked
}

var nextPage = regexp.MustCompile(`<([^>]*)>; *rel="next"`)

// pathOf returns the path of an address of the API, or "" for one elsewhere,
// which must not get the login.
func (c *Client) pathOf(address string) string {
	path, ok := strings.CutPrefix(address, c.base)
	if !ok || !strings.HasPrefix(path, "/") {
		return ""
	}
	return path
}

func limited(until time.Time) *Error {
	return &Error{Problem: RateLimited, RetryAt: until, Message: "GitHub's limit for requests is used up for now. Nova goes on by itself."}
}

func (c *Client) failure(res *http.Response, out reply, wait time.Time) (reply, error) {
	slog.Info("GitHub refused a request about issues", "method", out.method, "status", res.StatusCode)
	said := strings.ToLower(string(out.body))
	switch code := res.StatusCode; {
	case code == http.StatusTooManyRequests, code == http.StatusForbidden && (!wait.IsZero() || strings.Contains(said, "rate limit")):
		if !wait.After(c.now()) {
			wait = c.now().Add(limitPause)
			c.mu.Lock()
			if wait.After(c.pause) {
				c.pause = wait
			}
			c.mu.Unlock()
		}
		return out, limited(wait)
	case code == http.StatusUnauthorized:
		c.mu.Lock()
		c.login = git.GitHubLogin{} // Ask gh again next time.
		c.mu.Unlock()
		return out, &Error{Problem: NoLogin, Message: `GitHub refused the hub's login. Run "gh auth login" on the hub to sign in again.`}
	case code/100 == 3:
		out.location = c.pathOf(res.Header.Get("Location"))
		return out, &Error{Problem: Moved, Message: "This has moved to another place on GitHub."}
	case code == http.StatusGone && strings.Contains(said, "issues") && strings.Contains(said, "disabled"):
		return out, &Error{Problem: IssuesOff, Message: "Issues are turned off in the GitHub repository."}
	case code == http.StatusGone:
		return out, &Error{Problem: Gone, Message: "It was deleted on GitHub."}
	case code == http.StatusForbidden, code == http.StatusNotFound:
		return out, &Error{Problem: NoAccess, Message: "The hub's GitHub login can't see this or isn't allowed to change it."}
	case code == http.StatusBadRequest, code == http.StatusUnprocessableEntity:
		return out, &Error{Problem: Refused, Message: "GitHub didn't accept the text or the labels."}
	}
	return out, unreachable(out.method != http.MethodGet)
}
