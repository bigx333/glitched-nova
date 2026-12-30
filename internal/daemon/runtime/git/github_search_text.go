package git

import (
	"regexp"
	"strings"
)

var (
	gitHubAddress = regexp.MustCompile(`(?i)^(?:[a-z0-9+.:-]*://)?(?:[^/?#\s]*@)?(?:www\.|ssh\.)?github\.com(?::\d+/|[:/])/*([^/\s?#]+/[^/\s?#]+)`)
	// With a scheme, as user@host:path or user:password@host, as host.name/owner/repo,
	// or with a query.
	otherAddress = regexp.MustCompile(`://|^\S+@\S*[:/]|^\S*:\S*@|^[\w-]+(?:\.[\w-]+)+[:/][^/\s]+/\S|^\S*/\S*[?#]`)
)

// GitHubSearchText returns what to ask GitHub's search for when a person typed
// query. An address can hold a login or token, also in its query, which GitHub
// must not get: one of GitHub becomes "owner/repo", and for any other it returns
// "" and false, as there is nothing to search for.
func GitHubSearchText(query string) (string, bool) {
	query = strings.TrimSpace(query)
	if m := gitHubAddress.FindStringSubmatch(query); m != nil {
		return parseOwnerRepoPair(m[1])
	}
	if !otherAddress.MatchString(query) {
		return query, true
	}
	return parseBareGitHubShorthand(query[:max(0, strings.IndexAny(query, "?#"))])
}
