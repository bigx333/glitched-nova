package state

import (
	"net/url"
	"strings"
)

// ParseThreadLink parses an explicit Nova/agent thread link destination and
// returns the referenced thread ID or code.
//
// Recognized forms (case-insensitive scheme and host):
//   - nova://thread/<id>
//   - glitched-nova://thread/<id>
//   - nova://captain/<id>
//   - glitched-nova://captain/<id>
//   - thread:<id>
//   - thread://<id>
//   - conversation://<id>
//
// Query parameters, fragments, and trailing slashes are stripped cleanly.
// Empty or whitespace-containing IDs are rejected.
func ParseThreadLink(dest string) (threadRef string, ok bool) {
	raw := strings.TrimSpace(dest)
	if raw == "" {
		return "", false
	}
	lower := strings.ToLower(raw)

	switch {
	case strings.HasPrefix(lower, "nova://"):
		return parseNovaHostThreadRef(raw[len("nova://"):])
	case strings.HasPrefix(lower, "glitched-nova://"):
		return parseNovaHostThreadRef(raw[len("glitched-nova://"):])
	case strings.HasPrefix(lower, "thread://"):
		return parseDirectThreadRef(raw[len("thread://"):])
	case strings.HasPrefix(lower, "thread:"):
		return parseDirectThreadRef(raw[len("thread:"):])
	case strings.HasPrefix(lower, "conversation://"):
		return parseDirectThreadRef(raw[len("conversation://"):])
	default:
		return "", false
	}
}

func parseNovaHostThreadRef(rest string) (string, bool) {
	rest = stripQueryAndFragment(rest)
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(rest[:slash]))
	if host != "thread" && host != "captain" {
		return "", false
	}
	return parseDirectThreadRef(rest[slash+1:])
}

func parseDirectThreadRef(rest string) (string, bool) {
	rest = stripQueryAndFragment(rest)
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return "", false
	}
	// Take the first path segment if trailing segments exist (e.g. thread/th-1/messages).
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		rest = rest[:slash]
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.ContainsAny(rest, " \t\r\n") {
		return "", false
	}
	return rest, true
}

func stripQueryAndFragment(s string) string {
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		return s[:idx]
	}
	return s
}

// ResolveKnownThreadRef looks up ref in st.Threads and st.Captains by exact ID
// match or case-insensitive Code match (e.g. "CAP-12" or "THR-4"), returning
// the canonical thread ID. Used for bare inline-code references so ordinary
// code identifiers never turn into false-positive thread links.
func ResolveKnownThreadRef(st *AppState, ref string) (threadID string, ok bool) {
	if st == nil {
		return "", false
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}

	// Exact ID match first across Threads and Captains.
	for i := range st.Threads {
		if st.Threads[i].ID == ref {
			return st.Threads[i].ID, true
		}
	}
	for i := range st.Captains {
		if st.Captains[i].ID == ref {
			return st.Captains[i].ID, true
		}
	}

	// Case-insensitive Code match fallback (e.g. CAP-12, THR-4).
	for i := range st.Threads {
		if st.Threads[i].Code != "" && strings.EqualFold(st.Threads[i].Code, ref) {
			return st.Threads[i].ID, true
		}
	}
	for i := range st.Captains {
		if st.Captains[i].Code != "" && strings.EqualFold(st.Captains[i].Code, ref) {
			return st.Captains[i].ID, true
		}
	}
	return "", false
}

// ResolveKnownThreadRef resolves a bare thread ID or code against cached
// Threads and Captains in s.
func (s *AppState) ResolveKnownThreadRef(ref string) (threadID string, ok bool) {
	return ResolveKnownThreadRef(s, ref)
}

// ResolveThreadRef resolves a thread reference or explicit thread link against
// st.Threads and st.Captains.
//
// If ref is an explicit thread link (as recognized by ParseThreadLink), it
// resolves against cached Threads/Captains when possible and otherwise returns
// the parsed thread ID so OpenOrFocusThread can still open/load remote or
// older threads.
//
// If ref is a bare string (not an explicit thread link), it only resolves when
// it matches a known cached thread by exact ID or case-insensitive Code.
func ResolveThreadRef(st *AppState, ref string) (threadID string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	if parsed, isLink := ParseThreadLink(ref); isLink {
		if resolved, found := ResolveKnownThreadRef(st, parsed); found {
			return resolved, true
		}
		return parsed, true
	}
	return ResolveKnownThreadRef(st, ref)
}

// ResolveThreadRef resolves a thread reference or explicit thread link against s.
func (s *AppState) ResolveThreadRef(ref string) (threadID string, ok bool) {
	return ResolveThreadRef(s, ref)
}

// ParseFileLink parses a Markdown file link destination in either `file:path`
// or `file:///abs/path` form (case-insensitive scheme), stripping URL
// query/fragment suffixes (e.g. `#L10-L20`) and trailing `:line` / `:line:col`
// suffixes.
func ParseFileLink(dest string) (cleanPath string, ok bool) {
	raw := strings.TrimSpace(dest)
	if raw == "" {
		return "", false
	}
	lower := strings.ToLower(raw)

	var p string
	switch {
	case strings.HasPrefix(lower, "file://"):
		rest := stripQueryAndFragment(raw[len("file://"):])
		restLower := strings.ToLower(rest)
		if strings.HasPrefix(restLower, "localhost/") {
			rest = rest[len("localhost"):]
		}
		if unescaped, err := url.PathUnescape(rest); err == nil {
			rest = unescaped
		}
		p = strings.TrimSpace(rest)
		if p == "" || p == "/" {
			return "", false
		}
	case strings.HasPrefix(lower, "file:"):
		rest := stripQueryAndFragment(raw[len("file:"):])
		p = strings.TrimSpace(rest)
	default:
		return "", false
	}

	p = stripLineColSuffix(p)
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "", false
	}
	return p, true
}

func stripLineColSuffix(p string) string {
	// Strip up to two trailing numeric location segments (:line or :line:col or :10-20).
	for range 2 {
		idx := strings.LastIndexByte(p, ':')
		if idx <= 0 || idx+1 >= len(p) {
			break
		}
		seg := p[idx+1:]
		if !isLineOrRangeToken(seg) {
			break
		}
		p = p[:idx]
	}
	return p
}

func isLineOrRangeToken(s string) bool {
	if s == "" {
		return false
	}
	seenDigit := false
	seenDash := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= '0' && ch <= '9':
			seenDigit = true
		case ch == '-' && seenDigit && !seenDash && i+1 < len(s):
			seenDash = true
		default:
			return false
		}
	}
	return seenDigit
}

// ParseNovaEntityRoute parses non-thread nova:// and glitched-nova:// entity
// links (issues, pulls, drive, automations, memory, skills, mcp, settings,
// threads) into a desktop navigation Route.
func ParseNovaEntityRoute(dest string) (Route, bool) {
	raw := strings.TrimSpace(dest)
	if raw == "" {
		return Route{}, false
	}
	lower := strings.ToLower(raw)
	var rest string
	switch {
	case strings.HasPrefix(lower, "nova://"):
		rest = raw[len("nova://"):]
	case strings.HasPrefix(lower, "glitched-nova://"):
		rest = raw[len("glitched-nova://"):]
	default:
		return Route{}, false
	}

	rest = stripQueryAndFragment(rest)
	var host, tail string
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		host = strings.ToLower(strings.TrimSpace(rest[:slash]))
		tail = strings.Trim(rest[slash+1:], "/")
	} else {
		host = strings.ToLower(strings.TrimSpace(rest))
	}

	var id, subPath string
	if tail != "" {
		if slash := strings.IndexByte(tail, '/'); slash >= 0 {
			id = tail[:slash]
			subPath = tail[slash+1:]
		} else {
			id = tail
		}
	}

	switch host {
	case "issue", "issues":
		if id != "" {
			return Route{Kind: RouteIssueDetail, ID: id}, true
		}
		return Route{Kind: RouteIssues}, true
	case "pr", "pull", "pulls":
		if id != "" {
			return Route{Kind: RoutePullDetail, ID: id}, true
		}
		return Route{Kind: RoutePulls}, true
	case "drive":
		return Route{Kind: RouteDrive, ID: id, SubPath: subPath}, true
	case "automation", "automations":
		if id != "" {
			return Route{Kind: RouteAutomationDetail, ID: id}, true
		}
		return Route{Kind: RouteAutomations}, true
	case "memory":
		return Route{Kind: RouteMemory}, true
	case "skills":
		return Route{Kind: RouteDrive, Section: "skills"}, true
	case "mcp":
		return Route{Kind: RouteDrive, Section: "mcp"}, true
	case "threads":
		return Route{Kind: RouteThreads}, true
	case "settings":
		section := id
		if section == "" {
			section = "general"
		}
		return Route{Kind: RouteSettings, Section: section, SubPath: subPath}, true
	default:
		return Route{}, false
	}
}
