package protocol

import "strings"

// RepoName returns what a folder or project cloned from an address, or from
// "owner/repo", is called: the end of its path, or "" without one. A login, query
// or fragment, which can hold a token, is never part of it.
func RepoName(address string) string {
	s := strings.TrimSpace(address)
	// Elsewhere, as in an ssh address or "./app#1", "?" and "#" are part of the path.
	path, _, _ := strings.Cut(strings.ReplaceAll(s, "#", "?"), "?")
	web := !strings.Contains(path, ":") && strings.IndexAny(s, "/.~") != 0 // "owner/repo"
	if scheme, rest, isURL := strings.Cut(s, "://"); isURL && !strings.ContainsAny(scheme, "/?#") {
		web = strings.HasSuffix(strings.TrimSuffix(strings.ToLower(scheme), "s"), "http")
		s = ""
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			s = rest[end:]
		}
	}
	if web {
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "#", "?"), "?")
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s[strings.LastIndexAny(s, "/:")+1:], ".git")
	if s == "." || s == ".." {
		return ""
	}
	return s
}
