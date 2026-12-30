package git

import (
	"regexp"
	"strings"
)

var (
	gitHubAddress = regexp.MustCompile(`(?i)^(?:[a-z0-9+.:-]*://(?:[^/?#\s]*@)?(?:www\.|ssh\.)?github\.com(?::\d+)?/|(?:[^/?#\s]*@)?(?:www\.)?github\.com(?::\d+/|[:/]))/*([^/?#\s]+/[^/?#\s]+)(?:[/?#]\S*)?$`)
	notPlain      = regexp.MustCompile(`://|[@?]|#\S|:\S*/`)
)

// GitHubSearchText returns what to ask GitHub's search for when a person typed
// query. An address can hold a login or token, which GitHub must not get. So only
// what is plainly no address is searched as typed. An address of GitHub becomes
// "owner/repo", and for anything else it returns "" and false.
func GitHubSearchText(query string) (string, bool) {
	query = strings.TrimSpace(query)
	if m := gitHubAddress.FindStringSubmatch(query); m != nil {
		return parseOwnerRepoPair(m[1])
	}
	if notPlain.MatchString(query) {
		return "", false
	}
	return query, true
}
