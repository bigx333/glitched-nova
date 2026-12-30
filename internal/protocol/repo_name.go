package protocol

import "strings"

// RepoName returns what a folder or project cloned from an address, or from
// "owner/repo", is called: the end of its path, or "" without one. A login, query
// or fragment, which can hold a token, is never part of it.
func RepoName(address string) string {
	s := strings.TrimSpace(address)
	scheme, rest, isURL := strings.Cut(s, "://")
	if isURL {
		host, _, _ := strings.Cut(rest, "/")
		s = rest[strings.LastIndex(host, "@")+1:]
	}
	web := isURL && strings.HasSuffix(strings.TrimSuffix(strings.ToLower(scheme), "s"), "http")
	if shorthand := !strings.Contains(s, ":") && strings.IndexAny(s, "/.~") != 0; web || !isURL && shorthand {
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "#", "?"), "?") // In other addresses these are part of the path.
	}
	if isURL {
		_, s, _ = strings.Cut(s, "/")
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s[strings.LastIndexAny(s, "/:")+1:], ".git")
	if s == "." || s == ".." {
		return ""
	}
	return s
}
