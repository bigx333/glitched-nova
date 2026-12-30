package state

import (
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"glitched-nova/internal/protocol"
)

// DragSidebarThread is the typed drag payload for a sidebar thread or
// captain row. Sidebar folders take it to move the thread, sidebar rows to
// reorder it, and chat and Home composers to link it to the next message.
// GroupKey and FolderID name the sidebar group the drag started in.
type DragSidebarThread struct {
	ThreadID  string
	GroupKey  string
	FolderID  string
	IsCaptain bool
}

// ParseThreadLink parses an explicit Nova/agent thread link destination and
// returns the referenced thread ID or code. See protocol.ParseThreadLink.
func ParseThreadLink(dest string) (threadRef string, ok bool) {
	return protocol.ParseThreadLink(dest)
}

// ParseThreadLinkTarget parses an explicit thread link destination and returns
// the referenced thread ID or code plus any `#<messageId>` fragment.
func ParseThreadLinkTarget(dest string) (threadRef, messageID string, ok bool) {
	return protocol.ParseThreadLinkTarget(dest)
}

// ThreadCodeLink returns the link that code within a chat's text is, if it names
// a thread, or a message of one.
func (s *AppState) ThreadCodeLink(code string) (dest string, ok bool) {
	if ref, message, ok := ParseThreadLinkTarget(code); ok {
		if message != "" {
			ref += "#" + message
		}
		return "thread:" + ref, true
	}
	if id, ok := s.ResolveKnownThreadRef(code); ok {
		return "thread:" + id, true
	}
	return "", false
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

// IsWebLink reports whether dest opens outside the app: a page or an address
// of mail, with its scheme written in any case.
func IsWebLink(dest string) bool {
	dest = strings.ToLower(strings.TrimSpace(dest))
	return strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "mailto:")
}

// ParseFileTarget reads the destination of a link as a file and a line of it,
// or 0: file: links, and paths as agents write them, src/app.go#L12. What may
// be a site without its scheme, such as example.com/docs, is none.
func ParseFileTarget(dest string) (path string, line int, ok bool) {
	dest = strings.TrimSpace(dest)
	raw, fragment, _ := strings.Cut(dest, "#")
	if path, ok = ParseFileLink(dest); !ok {
		plain, err := url.PathUnescape(raw)
		if err != nil {
			return "", 0, false
		}
		path = strings.TrimSpace(stripLineColSuffix(plain))
		if !isPathAlone(path) {
			return "", 0, false
		}
		raw = plain
	}
	if l, found := strings.CutPrefix(strings.ToLower(fragment), "l"); found {
		line = leadingNumber(l)
	} else if at := strings.LastIndex(raw, path); at >= 0 {
		line = leadingNumber(strings.TrimPrefix(raw[at+len(path):], ":"))
	}
	return path, line, true
}

func leadingNumber(s string) int {
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}

// isPathAlone reports whether an address without a scheme reads as a path.
func isPathAlone(p string) bool {
	if p == "" || strings.HasPrefix(p, "//") || strings.HasSuffix(p, "/") || strings.ContainsAny(p, "\\:?\n") {
		return false
	}
	for _, start := range []string{"/", "./", "../"} {
		if strings.HasPrefix(p, start) {
			return true
		}
	}
	first, _, deep := strings.Cut(p, "/")
	if !deep {
		return LooksLikeFilePath(p)
	}
	return strings.HasPrefix(first, ".") || !strings.Contains(first, ".")
}

// LooksLikeFilePath reports whether s reads as a source file's path.
func LooksLikeFilePath(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 3 || len(s) > 160 || strings.ContainsAny(s, " \t\n") {
		return false
	}
	pathPart := strings.SplitN(s, ":", 2)[0]
	switch strings.ToLower(filepath.Ext(pathPart)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".rs", ".py", ".md", ".json", ".yaml", ".yml", ".sql", ".sh", ".swift", ".css", ".html":
		return true
	}
	return false
}
