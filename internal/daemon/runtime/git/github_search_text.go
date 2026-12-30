package git

import (
	"regexp"
	"strings"
)

var (
	gitHubAddress = regexp.MustCompile(`(?i)^(?:[a-z0-9+.:-]*://(?:[^/?#]*@)?(?:www\.|ssh\.)?github\.com(?::\d+)?/|(?:[^/?#]*@)?(?:www\.)?github\.com[:/])/*([^/?#]+/[^/?#]+)`)
	// With a scheme, a login, a path on a host, or a query.
	otherAddress = regexp.MustCompile(`://|[^\s"'(]@.*[:/]|:.*@|^[\w-]+(?:\.[\w-]+)+(?:[:?#].|/[^/]+/.)|/.*[?#]`)
	// In a longer text, only an address that can hold a login or token matters.
	secretAddress = regexp.MustCompile(`://\S*(?:[@?#]|:\d*[^\d\s/"])|\S:\S*@|[^\s"'(]@\S*[:/]|\S\?\S*=|\S/\S*[?#]\S`)
)

// GitHubSearchText returns what to ask GitHub's search for when a person typed
// query. An address can hold a login or token, also in its query, which GitHub
// must not get: one of GitHub becomes "owner/repo", and for any other it returns
// "" and false, as there is nothing to search for.
func GitHubSearchText(query string) (string, bool) {
	query = strings.TrimSpace(query)
	if strings.ContainsAny(query, " \t\r\n") {
		if secretAddress.MatchString(query) {
			return "", false
		}
		return query, true
	}
	if m := gitHubAddress.FindStringSubmatch(query); m != nil {
		return parseOwnerRepoPair(m[1])
	}
	if !otherAddress.MatchString(query) {
		return query, true
	}
	return parseBareGitHubShorthand(query[:max(0, strings.IndexAny(query, "?#"))])
}
