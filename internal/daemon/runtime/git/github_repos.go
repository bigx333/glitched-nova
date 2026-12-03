package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	defaultGitHubRepoLimit = 25
	maxGitHubRepoLimit     = 50
	recentReposCacheTTL    = 30 * time.Second
	ghAccountCacheTTL      = 5 * time.Minute

	ghRepoViewFields    = "nameWithOwner,name,owner,description,url,sshUrl,defaultBranchRef,primaryLanguage,isPrivate,isArchived,isFork,stargazerCount,pushedAt,updatedAt"
	ghSearchReposFields = "fullName,name,owner,description,url,defaultBranch,language,isPrivate,isArchived,isFork,stargazersCount,updatedAt"
)

// NormalizeGitHubShorthand recognizes `owner/repo`, `https://github.com/owner/repo(.git)`,
// `http://github.com/owner/repo(.git)`, `ssh://git@github.com/owner/repo(.git)`, or
// `git@github.com:owner/repo(.git)` and returns the canonical `owner/repo` pair.
func NormalizeGitHubShorthand(input string) (string, bool) {
	s := strings.TrimSpace(input)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}

	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "git@github.com:") {
		rest := s[len("git@github.com:"):]
		return parseOwnerRepoPair(rest)
	}

	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "https" && scheme != "http" && scheme != "ssh" {
			return "", false
		}
		host := strings.ToLower(u.Hostname())
		if host != "github.com" && host != "www.github.com" {
			return "", false
		}
		return parseOwnerRepoPair(u.Path)
	}

	return parseBareGitHubShorthand(s)
}

// NormalizeCloneURL trims whitespace and converts bare `owner/repo` shorthand
// into `https://github.com/owner/repo.git` while preserving explicit URLs
// (`https://`, `http://`, `ssh://`, `git@`, `file://`, `git://`) and local paths.
func NormalizeCloneURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"https://", "http://", "ssh://", "file://", "git://", "git@"} {
		if strings.HasPrefix(lower, prefix) {
			return s
		}
	}
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, "\\") {
		return s
	}
	if strings.ContainsAny(s, ":\\ \t\r\n") {
		return s
	}
	if fullName, ok := parseBareGitHubShorthand(s); ok {
		return "https://github.com/" + fullName + ".git"
	}
	return s
}

func parseBareGitHubShorthand(s string) (string, bool) {
	if s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~") {
		return "", false
	}
	if strings.ContainsAny(s, ":\\ \t\r\n") {
		return "", false
	}
	return parseOwnerRepoPair(s)
}

func parseOwnerRepoPair(pathPart string) (string, bool) {
	trimmed := strings.Trim(pathPart, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 {
		return "", false
	}
	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")
	if !isValidGitHubOwner(owner) || !isValidGitHubRepo(repo) {
		return "", false
	}
	return owner + "/" + repo, true
}

func isValidGitHubOwner(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 39 {
		return false
	}
	if s[0] == '-' || s[0] == '.' || s[len(s)-1] == '-' || s[len(s)-1] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func isValidGitHubRepo(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

type ghOwnerRef struct {
	Login string
}

func (o *ghOwnerRef) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		o.Login = ""
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		o.Login = s
		return nil
	}
	var obj struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	o.Login = obj.Login
	return nil
}

type ghNamedRef struct {
	Name string `json:"name"`
}

type ghAPIRepo struct {
	FullName        string     `json:"full_name"`
	Name            string     `json:"name"`
	Owner           ghOwnerRef `json:"owner"`
	Description     string     `json:"description"`
	HTMLURL         string     `json:"html_url"`
	CloneURL        string     `json:"clone_url"`
	SSHURL          string     `json:"ssh_url"`
	DefaultBranch   string     `json:"default_branch"`
	Language        string     `json:"language"`
	Private         bool       `json:"private"`
	Archived        bool       `json:"archived"`
	Fork            bool       `json:"fork"`
	StargazersCount int        `json:"stargazers_count"`
	PushedAt        time.Time  `json:"pushed_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type ghRepoViewItem struct {
	NameWithOwner    string      `json:"nameWithOwner"`
	Name             string      `json:"name"`
	Owner            ghOwnerRef  `json:"owner"`
	Description      string      `json:"description"`
	URL              string      `json:"url"`
	SSHURL           string      `json:"sshUrl"`
	DefaultBranchRef *ghNamedRef `json:"defaultBranchRef"`
	PrimaryLanguage  *ghNamedRef `json:"primaryLanguage"`
	IsPrivate        bool        `json:"isPrivate"`
	IsArchived       bool        `json:"isArchived"`
	IsFork           bool        `json:"isFork"`
	StargazerCount   int         `json:"stargazerCount"`
	PushedAt         time.Time   `json:"pushedAt"`
	UpdatedAt        time.Time   `json:"updatedAt"`
}

type ghSearchRepoItem struct {
	FullName        string     `json:"fullName"`
	Name            string     `json:"name"`
	Owner           ghOwnerRef `json:"owner"`
	Description     string     `json:"description"`
	URL             string     `json:"url"`
	DefaultBranch   string     `json:"defaultBranch"`
	Language        string     `json:"language"`
	IsPrivate       bool       `json:"isPrivate"`
	IsArchived      bool       `json:"isArchived"`
	IsFork          bool       `json:"isFork"`
	StargazersCount int        `json:"stargazersCount"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

func normalizeGitHubRepo(r protocol.GitHubRepo) protocol.GitHubRepo {
	r.FullName = strings.TrimSpace(r.FullName)
	r.Name = strings.TrimSpace(r.Name)
	r.Owner = strings.TrimSpace(r.Owner)
	r.URL = strings.TrimSpace(r.URL)
	r.CloneURL = strings.TrimSpace(r.CloneURL)
	r.SSHURL = strings.TrimSpace(r.SSHURL)

	if r.FullName == "" && r.Owner != "" && r.Name != "" {
		r.FullName = r.Owner + "/" + r.Name
	}
	if r.FullName != "" {
		if owner, name, ok := strings.Cut(r.FullName, "/"); ok {
			if r.Owner == "" {
				r.Owner = owner
			}
			if r.Name == "" {
				r.Name = name
			}
		}
		if r.URL == "" {
			r.URL = "https://github.com/" + r.FullName
		}
		if r.CloneURL == "" {
			r.CloneURL = "https://github.com/" + r.FullName + ".git"
		}
		if r.SSHURL == "" {
			r.SSHURL = "git@github.com:" + r.FullName + ".git"
		}
	}
	return r
}

func convertGHAPIRepo(raw ghAPIRepo) protocol.GitHubRepo {
	updated := raw.PushedAt
	if updated.IsZero() {
		updated = raw.UpdatedAt
	}
	return normalizeGitHubRepo(protocol.GitHubRepo{
		FullName:      raw.FullName,
		Name:          raw.Name,
		Owner:         raw.Owner.Login,
		Description:   raw.Description,
		URL:           raw.HTMLURL,
		CloneURL:      raw.CloneURL,
		SSHURL:        raw.SSHURL,
		DefaultBranch: raw.DefaultBranch,
		Language:      raw.Language,
		Private:       raw.Private,
		Archived:      raw.Archived,
		Fork:          raw.Fork,
		Stars:         raw.StargazersCount,
		UpdatedAt:     updated,
	})
}

func convertGHRepoView(raw ghRepoViewItem) protocol.GitHubRepo {
	var defaultBranch, language string
	if raw.DefaultBranchRef != nil {
		defaultBranch = raw.DefaultBranchRef.Name
	}
	if raw.PrimaryLanguage != nil {
		language = raw.PrimaryLanguage.Name
	}
	updated := raw.PushedAt
	if updated.IsZero() {
		updated = raw.UpdatedAt
	}
	return normalizeGitHubRepo(protocol.GitHubRepo{
		FullName:      raw.NameWithOwner,
		Name:          raw.Name,
		Owner:         raw.Owner.Login,
		Description:   raw.Description,
		URL:           raw.URL,
		SSHURL:        raw.SSHURL,
		DefaultBranch: defaultBranch,
		Language:      language,
		Private:       raw.IsPrivate,
		Archived:      raw.IsArchived,
		Fork:          raw.IsFork,
		Stars:         raw.StargazerCount,
		UpdatedAt:     updated,
	})
}

func convertGHSearchRepo(raw ghSearchRepoItem) protocol.GitHubRepo {
	return normalizeGitHubRepo(protocol.GitHubRepo{
		FullName:      raw.FullName,
		Name:          raw.Name,
		Owner:         raw.Owner.Login,
		Description:   raw.Description,
		URL:           raw.URL,
		DefaultBranch: raw.DefaultBranch,
		Language:      raw.Language,
		Private:       raw.IsPrivate,
		Archived:      raw.IsArchived,
		Fork:          raw.IsFork,
		Stars:         raw.StargazersCount,
		UpdatedAt:     raw.UpdatedAt,
	})
}

func mapGHSearchAvailabilityError(err error) (protocol.ProjectSearchGitHubResult, bool) {
	if errors.Is(err, ErrGHNotFound) {
		return protocol.ProjectSearchGitHubResult{
			Repos:       []protocol.GitHubRepo{},
			GHAvailable: false,
			Error:       "GitHub CLI (gh) is not installed. Install gh or paste a Git URL.",
		}, true
	}
	if errors.Is(err, ErrGHNotAuthenticated) {
		return protocol.ProjectSearchGitHubResult{
			Repos:           []protocol.GitHubRepo{},
			GHAvailable:     true,
			GHAuthenticated: false,
			Error:           "GitHub CLI is not signed in. Run `gh auth login` in your terminal.",
		}, true
	}
	return protocol.ProjectSearchGitHubResult{}, false
}

func dedupeGitHubRepos(repos []protocol.GitHubRepo, limit int) []protocol.GitHubRepo {
	out := make([]protocol.GitHubRepo, 0, len(repos))
	seen := make(map[string]struct{}, len(repos))
	for _, repo := range repos {
		repo = normalizeGitHubRepo(repo)
		if repo.FullName == "" {
			continue
		}
		key := strings.ToLower(repo.FullName)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, repo)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func cloneSearchResult(in protocol.ProjectSearchGitHubResult) protocol.ProjectSearchGitHubResult {
	out := in
	out.Repos = make([]protocol.GitHubRepo, len(in.Repos))
	copy(out.Repos, in.Repos)
	return out
}

// SearchGitHubRepos queries recent or matching GitHub repositories via the local `gh` CLI.
// When `gh` is unavailable or unauthenticated, it returns a friendly result with a nil error.
func (c *PullsClient) SearchGitHubRepos(ctx context.Context, query string, limit int) (protocol.ProjectSearchGitHubResult, error) {
	if limit <= 0 {
		limit = defaultGitHubRepoLimit
	}
	if limit > maxGitHubRepoLimit {
		limit = maxGitHubRepoLimit
	}
	query = strings.TrimSpace(query)

	if query == "" {
		return c.listRecentGitHubRepos(ctx, limit)
	}
	return c.searchGitHubReposByQuery(ctx, query, limit)
}

func (c *PullsClient) authenticatedAccount(ctx context.Context) string {
	now := time.Now()
	c.recentMu.Lock()
	if c.account != "" && now.Sub(c.accountAt) < ghAccountCacheTTL {
		acct := c.account
		c.recentMu.Unlock()
		return acct
	}
	c.recentMu.Unlock()

	out, err := c.runGH(ctx, "", "api", "user", "--jq", ".login")
	if err != nil {
		return ""
	}
	login := strings.TrimSpace(string(out))
	if !isValidGitHubOwner(login) {
		return ""
	}
	c.recentMu.Lock()
	c.account = login
	c.accountAt = time.Now()
	c.recentMu.Unlock()
	return login
}

func (c *PullsClient) listRecentGitHubRepos(ctx context.Context, limit int) (protocol.ProjectSearchGitHubResult, error) {
	now := time.Now()
	c.recentMu.Lock()
	if entry, ok := c.recentCache[limit]; ok && now.Sub(entry.fetchedAt) < recentReposCacheTTL {
		cached := cloneSearchResult(entry.result)
		c.recentMu.Unlock()
		return cached, nil
	}
	c.recentMu.Unlock()

	endpoint := fmt.Sprintf("user/repos?sort=pushed&per_page=%d&affiliation=owner,collaborator,organization_member", limit)
	out, err := c.runGH(ctx, "", "api", endpoint)
	if err == nil {
		var raw []ghAPIRepo
		if jErr := json.Unmarshal(out, &raw); jErr == nil {
			repos := make([]protocol.GitHubRepo, 0, len(raw))
			for _, item := range raw {
				repos = append(repos, convertGHAPIRepo(item))
			}
			res := protocol.ProjectSearchGitHubResult{
				Repos:           dedupeGitHubRepos(repos, limit),
				GHAvailable:     true,
				GHAuthenticated: true,
				Account:         c.authenticatedAccount(ctx),
			}
			c.storeRecentCache(limit, res)
			return cloneSearchResult(res), nil
		}
	} else if mapped, ok := mapGHSearchAvailabilityError(err); ok {
		return mapped, nil
	}

	// Fall back to `gh repo list` if `gh api` failed for any other reason.
	listOut, listErr := c.runGH(ctx, "", "repo", "list", "--limit", strconv.Itoa(limit), "--json", ghRepoViewFields)
	if listErr != nil {
		if mapped, ok := mapGHSearchAvailabilityError(listErr); ok {
			return mapped, nil
		}
		return protocol.ProjectSearchGitHubResult{
			Repos:           []protocol.GitHubRepo{},
			GHAvailable:     true,
			GHAuthenticated: true,
			Error:           listErr.Error(),
		}, listErr
	}
	var rawList []ghRepoViewItem
	if jErr := json.Unmarshal(listOut, &rawList); jErr != nil {
		return protocol.ProjectSearchGitHubResult{
			Repos:           []protocol.GitHubRepo{},
			GHAvailable:     true,
			GHAuthenticated: true,
			Error:           jErr.Error(),
		}, fmt.Errorf("gh repo list: parse json: %w", jErr)
	}
	repos := make([]protocol.GitHubRepo, 0, len(rawList))
	for _, item := range rawList {
		repos = append(repos, convertGHRepoView(item))
	}
	res := protocol.ProjectSearchGitHubResult{
		Repos:           dedupeGitHubRepos(repos, limit),
		GHAvailable:     true,
		GHAuthenticated: true,
		Account:         c.authenticatedAccount(ctx),
	}
	c.storeRecentCache(limit, res)
	return cloneSearchResult(res), nil
}

func (c *PullsClient) storeRecentCache(limit int, res protocol.ProjectSearchGitHubResult) {
	c.recentMu.Lock()
	defer c.recentMu.Unlock()
	if c.recentCache == nil {
		c.recentCache = make(map[int]recentReposCacheEntry)
	}
	c.recentCache[limit] = recentReposCacheEntry{
		result:    cloneSearchResult(res),
		fetchedAt: time.Now(),
	}
}

func (c *PullsClient) searchGitHubReposByQuery(ctx context.Context, query string, limit int) (protocol.ProjectSearchGitHubResult, error) {
	combined := make([]protocol.GitHubRepo, 0, limit+1)
	exactFound := false

	if fullName, ok := NormalizeGitHubShorthand(query); ok {
		viewOut, viewErr := c.runGH(ctx, "", "repo", "view", fullName, "--json", ghRepoViewFields)
		if viewErr != nil {
			if mapped, isAvailErr := mapGHSearchAvailabilityError(viewErr); isAvailErr {
				return mapped, nil
			}
		} else {
			var item ghRepoViewItem
			if jErr := json.Unmarshal(viewOut, &item); jErr == nil {
				repo := convertGHRepoView(item)
				if repo.FullName != "" {
					combined = append(combined, repo)
					exactFound = true
				}
			}
		}
	}

	searchOut, searchErr := c.runGH(ctx, "", "search", "repos",
		"--limit", strconv.Itoa(limit),
		"--json", ghSearchReposFields,
		"--", query,
	)
	if searchErr != nil {
		if mapped, isAvailErr := mapGHSearchAvailabilityError(searchErr); isAvailErr {
			return mapped, nil
		}
		if exactFound {
			return protocol.ProjectSearchGitHubResult{
				Repos:           dedupeGitHubRepos(combined, limit),
				GHAvailable:     true,
				GHAuthenticated: true,
				Account:         c.authenticatedAccount(ctx),
			}, nil
		}
		return protocol.ProjectSearchGitHubResult{
			Repos:           []protocol.GitHubRepo{},
			GHAvailable:     true,
			GHAuthenticated: true,
			Error:           searchErr.Error(),
		}, searchErr
	}

	var rawSearch []ghSearchRepoItem
	if jErr := json.Unmarshal(searchOut, &rawSearch); jErr != nil {
		if exactFound {
			return protocol.ProjectSearchGitHubResult{
				Repos:           dedupeGitHubRepos(combined, limit),
				GHAvailable:     true,
				GHAuthenticated: true,
				Account:         c.authenticatedAccount(ctx),
			}, nil
		}
		return protocol.ProjectSearchGitHubResult{
			Repos:           []protocol.GitHubRepo{},
			GHAvailable:     true,
			GHAuthenticated: true,
			Error:           jErr.Error(),
		}, fmt.Errorf("gh search repos: parse json: %w", jErr)
	}

	for _, item := range rawSearch {
		combined = append(combined, convertGHSearchRepo(item))
	}

	return protocol.ProjectSearchGitHubResult{
		Repos:           dedupeGitHubRepos(combined, limit),
		GHAvailable:     true,
		GHAuthenticated: true,
		Account:         c.authenticatedAccount(ctx),
	}, nil
}
