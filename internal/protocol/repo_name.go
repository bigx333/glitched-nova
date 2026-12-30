package protocol

import "strings"

// RepoName returns what a folder or project cloned from an address, or from
// "owner/repo", is called: the end of its path, or "" without one. A login, query
// or fragment, which can hold a token, is never part of it.
func RepoName(address string) string {
	s := strings.TrimSpace(address)
	localPath := strings.IndexAny(s, "/.~") == 0 // where "?" and "#" are part of the name
	if scheme, rest, isURL := strings.Cut(s, "://"); isURL && !strings.ContainsAny(scheme, "/?#") {
		s = ""
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			s = rest[end:]
		}
	}
	if !localPath {
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "#", "?"), "?")
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s[strings.LastIndexAny(s, "/:")+1:], ".git")
	if s == "." || s == ".." {
		return ""
	}
	return s
}
