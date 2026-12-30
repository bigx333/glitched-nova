package protocol

import "strings"

// RepoName returns what a folder or project cloned from an address, or from
// "owner/repo", is called: the end of its path, or "" without one. A login, query
// or fragment, which can hold a token, is never part of it.
func RepoName(address string) string {
	s := strings.TrimSpace(address)
	if scheme, rest, isURL := strings.Cut(s, "://"); isURL {
		s = ""
		if end := strings.IndexAny(rest, "/?#"); end >= 0 {
			s = rest[end:]
		}
		// In other addresses "?" and "#" are part of the path.
		if strings.HasSuffix(strings.TrimSuffix(strings.ToLower(scheme), "s"), "http") {
			s, _, _ = strings.Cut(strings.ReplaceAll(s, "#", "?"), "?")
		}
	} else if path, _, _ := strings.Cut(s, "?"); !strings.Contains(path, ":") && strings.IndexAny(s, "/.~") != 0 {
		s = path // "owner/repo"
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s[strings.LastIndexAny(s, "/:")+1:], ".git")
	if s == "." || s == ".." {
		return ""
	}
	return s
}
