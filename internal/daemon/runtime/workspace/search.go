package workspace

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

const (
	// MaxLiveIndexes bounds the LRU file index cache to 7 workspaces.
	MaxLiveIndexes = 7
	// IndexIdleTTL evicts unused file indexes after 15 minutes.
	IndexIdleTTL = 15 * time.Minute
	// MaxIndexedFiles caps paths indexed per workspace.
	MaxIndexedFiles = 30_000

	// MinContentBudget is the lower bound of interactive content search budgets.
	MinContentBudget = 250 * time.Millisecond
	// MaxContentBudget is the upper bound of interactive content search budgets.
	MaxContentBudget = 2 * time.Second
	// MaxLinePreviewBytes truncates matched line previews cleanly.
	MaxLinePreviewBytes = 512

	defaultFileSearchLimit    = 50
	defaultContentSearchLimit = 100
)

// SearchOption configures a SearchService.
type SearchOption func(*SearchService)

// WithMaxLiveIndexes overrides MaxLiveIndexes (defaults to 7).
func WithMaxLiveIndexes(n int) SearchOption {
	return func(s *SearchService) {
		if n > 0 {
			s.maxLive = n
		}
	}
}

// WithContentBudget overrides the default interactive content search budget
// (clamped within 250ms–2s).
func WithContentBudget(d time.Duration) SearchOption {
	return func(s *SearchService) {
		if d < MinContentBudget {
			d = MinContentBudget
		}
		if d > MaxContentBudget {
			d = MaxContentBudget
		}
		s.contentBudget = d
	}
}

// WithRipgrepBinary overrides the ripgrep binary path (set to "" to force pure-Go fallback).
func WithRipgrepBinary(bin string) SearchOption {
	return func(s *SearchService) {
		s.rgBin = bin
		s.rgExplicit = true
	}
}

// WithSearchDataDir configures the daemon data directory so search operations
// refuse roots inside daemon internals and exclude dataDir when searching a parent directory.
func WithSearchDataDir(dir string) SearchOption {
	return func(s *SearchService) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
		if resolved, err := evalSymlinksAllowMissing(dir, true); err == nil {
			s.dataDir = filepath.Clean(resolved)
		} else {
			s.dataDir = filepath.Clean(dir)
		}
	}
}

type indexEntry struct {
	rootPath  string
	files     []string
	updatedAt time.Time
	lastUsed  time.Time
}

// SearchService provides bounded LRU fuzzy file search and budgeted content
// search via `rg --json` with an automatic pure-Go fallback.
type SearchService struct {
	mu            sync.Mutex
	maxLive       int
	idleTTL       time.Duration
	contentBudget time.Duration
	rgBin         string
	rgExplicit    bool
	dataDir       string

	lru   *list.List
	byKey map[string]*list.Element
}

// NewSearchService creates a SearchService with MAX_LIVE = 7 LRU file indexes.
func NewSearchService(opts ...SearchOption) *SearchService {
	s := &SearchService{
		maxLive:       MaxLiveIndexes,
		idleTTL:       IndexIdleTTL,
		contentBudget: MaxContentBudget,
		rgBin:         "rg",
		lru:           list.New(),
		byKey:         make(map[string]*list.Element),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Invalidate removes rootPath from the LRU file index cache so the next search
// rebuilds its file list.
func (s *SearchService) Invalidate(rootPath string) {
	key := canonicalEval(rootPath)
	s.mu.Lock()
	defer s.mu.Unlock()
	if elem, ok := s.byKey[key]; ok {
		s.lru.Remove(elem)
		delete(s.byKey, key)
	}
}

// LiveIndexCount returns how many workspace indexes are currently cached in the LRU.
func (s *SearchService) LiveIndexCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lru.Len()
}

func (s *SearchService) resolveAllowedRoot(rootPath string) (string, error) {
	rootPath = strings.TrimSpace(rootPath)
	if rootPath == "" || isUNCOrInvalid(rootPath) {
		return "", ErrForbiddenPath
	}
	absRoot, err := filepath.Abs(rootPath)
	if err != nil {
		return "", err
	}
	canon, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	canon = filepath.Clean(canon)
	if isBlockedDataDir(s.dataDir, canon) {
		return "", ErrForbiddenPath
	}
	return canon, nil
}

func (s *SearchService) isAllowedSearchMatch(canonRoot, rel string) bool {
	excludeAllDataDir := s.dataDir != "" && isContained(canonRoot, s.dataDir) && !isContained(s.dataDir, canonRoot)
	abs := filepath.Join(canonRoot, filepath.FromSlash(rel))
	if !isContained(canonRoot, abs) || isBlockedDataDir(s.dataDir, abs) || (excludeAllDataDir && isContained(s.dataDir, abs)) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || !isContained(canonRoot, resolved) || isBlockedDataDir(s.dataDir, resolved) || (excludeAllDataDir && isContained(s.dataDir, resolved)) {
		return false
	}
	return true
}

func (s *SearchService) getOrBuildIndex(ctx context.Context, rootPath string) ([]string, error) {
	canon, err := s.resolveAllowedRoot(rootPath)
	if err != nil {
		return nil, err
	}
	now := time.Now()

	s.mu.Lock()
	s.evictExpiredLocked(now)
	if elem, ok := s.byKey[canon]; ok {
		ent := elem.Value.(*indexEntry)
		ent.lastUsed = now
		s.lru.MoveToFront(elem)
		files := ent.files
		s.mu.Unlock()
		return files, nil
	}
	s.mu.Unlock()

	files, err := indexWorkspaceFiles(ctx, canon, s.dataDir, MaxIndexedFiles)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if elem, ok := s.byKey[canon]; ok {
		ent := elem.Value.(*indexEntry)
		ent.files = files
		ent.updatedAt = now
		ent.lastUsed = now
		s.lru.MoveToFront(elem)
		return files, nil
	}
	ent := &indexEntry{
		rootPath:  canon,
		files:     files,
		updatedAt: now,
		lastUsed:  now,
	}
	elem := s.lru.PushFront(ent)
	s.byKey[canon] = elem
	for s.lru.Len() > s.maxLive {
		back := s.lru.Back()
		if back == nil {
			break
		}
		old := back.Value.(*indexEntry)
		delete(s.byKey, old.rootPath)
		s.lru.Remove(back)
	}
	return files, nil
}

func (s *SearchService) evictExpiredLocked(now time.Time) {
	for elem := s.lru.Back(); elem != nil; {
		prev := elem.Prev()
		ent := elem.Value.(*indexEntry)
		if now.Sub(ent.lastUsed) >= s.idleTTL {
			delete(s.byKey, ent.rootPath)
			s.lru.Remove(elem)
		}
		elem = prev
	}
}

// SearchFiles performs instant fuzzy path search over the LRU workspace index.
func (s *SearchService) SearchFiles(ctx context.Context, params protocol.SearchFilesParams) (protocol.SearchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	limit := params.Limit
	if limit <= 0 {
		limit = defaultFileSearchLimit
	}
	files, err := s.getOrBuildIndex(ctx, params.RootPath)
	if err != nil {
		return protocol.SearchResult{}, err
	}

	q := strings.TrimSpace(params.Query)
	if q == "" {
		truncated := len(files) > limit
		out := files
		if truncated {
			out = files[:limit]
		}
		cp := make([]string, len(out))
		copy(cp, out)
		return protocol.SearchResult{
			Query:     params.Query,
			Files:     cp,
			Truncated: truncated,
			ElapsedMs: time.Since(start).Milliseconds(),
		}, nil
	}

	type scored struct {
		path  string
		score int
	}
	qLower := strings.ToLower(q)
	matches := make([]scored, 0, min(limit*2, len(files)))
	for _, p := range files {
		if sc, ok := fuzzyScore(qLower, p); ok {
			matches = append(matches, scored{path: p, score: sc})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})

	truncated := len(matches) > limit
	if truncated {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.path
	}
	return protocol.SearchResult{
		Query:     params.Query,
		Files:     out,
		Truncated: truncated,
		ElapsedMs: time.Since(start).Milliseconds(),
	}, nil
}

// SearchContent searches workspace file contents via `rg --json` when available,
// falling back to a pure-Go scanner, enforcing interactive 250ms–2s budgets.
func (s *SearchService) SearchContent(ctx context.Context, params protocol.SearchContentParams) (protocol.SearchResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	canon, err := s.resolveAllowedRoot(params.RootPath)
	if err != nil {
		return protocol.SearchResult{}, err
	}
	if strings.TrimSpace(params.Query) == "" {
		return protocol.SearchResult{Query: params.Query}, nil
	}

	budget := s.contentBudget
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		if rem > 0 && rem < budget {
			budget = rem
		}
	}
	searchCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	limit := params.Limit
	if limit <= 0 {
		limit = defaultContentSearchLimit
	}
	start := time.Now()

	if rgPath, ok := s.resolveRipgrep(); ok {
		res, rgErr := s.searchContentRipgrep(searchCtx, rgPath, canon, params, limit, start)
		if rgErr == nil {
			return res, nil
		}
		// If regex syntax error, return immediately rather than masking it.
		if errors.Is(rgErr, errInvalidPattern) {
			return protocol.SearchResult{}, rgErr
		}
	}

	return s.searchContentPureGo(searchCtx, canon, params, limit, start)
}

var errInvalidPattern = errors.New("workspace search: invalid search pattern")

func (s *SearchService) resolveRipgrep() (string, bool) {
	if s.rgExplicit && s.rgBin == "" {
		return "", false
	}
	bin := s.rgBin
	if bin == "" {
		bin = "rg"
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", false
	}
	return p, true
}

func (s *SearchService) searchContentRipgrep(ctx context.Context, rgPath, canonRoot string, params protocol.SearchContentParams, limit int, start time.Time) (protocol.SearchResult, error) {
	args := []string{
		"--json",
		"--no-heading",
		"--color=never",
		"--max-filesize", "1M",
		"--glob", "!.git/**",
	}
	if !params.CaseSensitive {
		args = append(args, "--ignore-case")
	}
	if !params.Regex {
		args = append(args, "--fixed-strings")
	}
	for _, g := range params.Globs {
		g = strings.TrimSpace(g)
		if g != "" {
			args = append(args, "--glob", g)
		}
	}
	if s.dataDir != "" && isContained(canonRoot, s.dataDir) && !isContained(s.dataDir, canonRoot) {
		if rel, err := filepath.Rel(normalizeForCompare(canonRoot), normalizeForCompare(s.dataDir)); err == nil {
			escaped := ripgrepGlobEscaper.Replace(filepath.ToSlash(rel))
			globFlag := "--glob"
			if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
				globFlag = "--iglob"
			}
			args = append(args, globFlag, "!/"+escaped, globFlag, "!/"+escaped+"/**")
		}
	}
	args = append(args, "--", params.Query, ".")

	cmd := exec.CommandContext(ctx, rgPath, args...)
	cmd.Dir = canonRoot
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return protocol.SearchResult{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return protocol.SearchResult{}, err
	}

	type rgSubmatch struct {
		Start int `json:"start"`
		End   int `json:"end"`
	}
	type rgMessage struct {
		Type string `json:"type"`
		Data struct {
			Path struct {
				Text string `json:"text"`
			} `json:"path"`
			Lines struct {
				Text string `json:"text"`
			} `json:"lines"`
			LineNumber int          `json:"line_number"`
			Submatches []rgSubmatch `json:"submatches"`
		} `json:"data"`
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)

	var matches []protocol.SearchMatch
	truncated := false
	for scanner.Scan() {
		var msg rgMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		if msg.Type != "match" {
			continue
		}
		rel := filepath.ToSlash(strings.TrimPrefix(msg.Data.Path.Text, "./"))
		if !s.isAllowedSearchMatch(canonRoot, rel) {
			continue
		}
		if len(matches) >= limit {
			truncated = true
			_ = cmd.Process.Kill()
			break
		}
		lineText := strings.TrimRight(msg.Data.Lines.Text, "\r\n")
		if len(lineText) > MaxLinePreviewBytes {
			lineText = lineText[:MaxLinePreviewBytes]
		}
		col, mStart, mEnd := 0, 0, 0
		if len(msg.Data.Submatches) > 0 {
			mStart = msg.Data.Submatches[0].Start
			mEnd = msg.Data.Submatches[0].End
			col = mStart + 1
		}
		matches = append(matches, protocol.SearchMatch{
			Path:       rel,
			Line:       msg.Data.LineNumber,
			Column:     col,
			LineText:   lineText,
			MatchStart: mStart,
			MatchEnd:   mEnd,
		})
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		truncated = true
	} else if waitErr != nil && !truncated {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
			// Exit code 1 means zero matches in ripgrep.
		} else if strings.Contains(strings.ToLower(stderr.String()), "regex parse error") {
			return protocol.SearchResult{}, errInvalidPattern
		} else if len(matches) == 0 {
			return protocol.SearchResult{}, waitErr
		}
	}

	return protocol.SearchResult{
		Query:     params.Query,
		Matches:   matches,
		Truncated: truncated,
		ElapsedMs: time.Since(start).Milliseconds(),
	}, nil
}

func (s *SearchService) searchContentPureGo(ctx context.Context, canonRoot string, params protocol.SearchContentParams, limit int, start time.Time) (protocol.SearchResult, error) {
	var re *regexp.Regexp
	if params.Regex {
		pat := params.Query
		if !params.CaseSensitive {
			pat = "(?i)" + pat
		}
		var err error
		re, err = regexp.Compile(pat)
		if err != nil {
			return protocol.SearchResult{}, errors.Join(errInvalidPattern, err)
		}
	}
	needle := params.Query
	if !params.CaseSensitive {
		needle = strings.ToLower(needle)
	}

	files, err := s.getOrBuildIndex(ctx, canonRoot)
	if err != nil {
		return protocol.SearchResult{}, err
	}

	var matches []protocol.SearchMatch
	truncated := false

	for _, rel := range files {
		if ctx.Err() != nil {
			truncated = true
			break
		}
		if len(params.Globs) > 0 && !matchesAnyGlob(rel, params.Globs) {
			continue
		}
		if !s.isAllowedSearchMatch(canonRoot, rel) {
			continue
		}
		abs := filepath.Join(canonRoot, filepath.FromSlash(rel))
		f, info, err := openRegularReadOnly(abs)
		if err != nil {
			continue
		}
		if info.Size() > MaxTextReadBytes {
			_ = f.Close()
			continue
		}
		data, readErr := readFileLimited(f, MaxTextReadBytes)
		_ = f.Close()
		if readErr != nil || bytes.IndexByte(data, 0) >= 0 {
			continue
		}

		lineNum := 0
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 16<<10), int(MaxTextReadBytes))
		for sc.Scan() {
			lineNum++
			line := sc.Text()
			var mStart, mEnd int
			matched := false
			if re != nil {
				if loc := re.FindStringIndex(line); loc != nil {
					mStart, mEnd, matched = loc[0], loc[1], true
				}
			} else {
				haystack := line
				if !params.CaseSensitive {
					haystack = strings.ToLower(line)
				}
				if idx := strings.Index(haystack, needle); idx >= 0 {
					mStart, mEnd, matched = idx, idx+len(needle), true
				}
			}
			if !matched {
				continue
			}
			if len(matches) >= limit {
				truncated = true
				break
			}
			preview := line
			if len(preview) > MaxLinePreviewBytes {
				preview = preview[:MaxLinePreviewBytes]
			}
			matches = append(matches, protocol.SearchMatch{
				Path:       rel,
				Line:       lineNum,
				Column:     mStart + 1,
				LineText:   preview,
				MatchStart: mStart,
				MatchEnd:   mEnd,
			})
		}
		if truncated {
			break
		}
	}

	return protocol.SearchResult{
		Query:     params.Query,
		Matches:   matches,
		Truncated: truncated,
		ElapsedMs: time.Since(start).Milliseconds(),
	}, nil
}

func readFileLimited(f *os.File, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(f, limit))
}

func matchesAnyGlob(rel string, globs []string) bool {
	for _, g := range globs {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if ok, err := doublestar.Match(g, rel); err == nil && ok {
			return true
		}
		if ok, err := doublestar.Match(g, filepath.Base(rel)); err == nil && ok {
			return true
		}
	}
	return false
}

var ripgrepGlobEscaper = strings.NewReplacer(
	`\`, `\\`,
	`*`, `\*`,
	`?`, `\?`,
	`[`, `\[`,
	`]`, `\]`,
	`{`, `\{`,
	`}`, `\}`,
)

func indexWorkspaceFiles(ctx context.Context, canonRoot, dataDir string, capLimit int) ([]string, error) {
	// Fast path: git ls-files respects .gitignore automatically.
	if files, ok := indexViaGit(ctx, canonRoot, dataDir, capLimit); ok {
		return files, nil
	}
	return indexViaWalk(ctx, canonRoot, dataDir, capLimit)
}

func indexViaGit(ctx context.Context, canonRoot, dataDir string, capLimit int) ([]string, bool) {
	if _, err := os.Stat(filepath.Join(canonRoot, ".git")); err != nil {
		return nil, false
	}
	cmd := exec.CommandContext(ctx, "git", "-c", "core.quotepath=false", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = canonRoot
	cmd.Env = git.SafeEnv(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"))
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	excludeAllDataDir := dataDir != "" && isContained(canonRoot, dataDir) && !isContained(dataDir, canonRoot)
	parts := bytes.Split(out, []byte{0})
	files := make([]string, 0, min(len(parts), capLimit))
	for _, raw := range parts {
		if len(raw) == 0 {
			continue
		}
		rel := string(raw)
		abs := filepath.Join(canonRoot, filepath.FromSlash(rel))
		if !isContained(canonRoot, abs) || isBlockedDataDir(dataDir, abs) || (excludeAllDataDir && isContained(dataDir, abs)) {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil && (!isContained(canonRoot, resolved) || isBlockedDataDir(dataDir, resolved) || (excludeAllDataDir && isContained(dataDir, resolved))) {
			continue
		}
		files = append(files, rel)
		if len(files) >= capLimit {
			break
		}
	}
	sort.Strings(files)
	return files, true
}

func indexViaWalk(ctx context.Context, canonRoot, dataDir string, capLimit int) ([]string, error) {
	skipDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".cache":       true,
		"dist":         true,
		"build":        true,
		"target":       true,
		".next":        true,
		"__pycache__":  true,
		".venv":        true,
	}
	var files []string
	err := filepath.WalkDir(canonRoot, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		if p == canonRoot {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if skipDirs[name] || isForbiddenSegment(name) || isBlockedDataDir(dataDir, p) {
				return filepath.SkipDir
			}
			return nil
		}
		if name == ".DS_Store" || isBlockedDataDir(dataDir, p) {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if resolved, err := filepath.EvalSymlinks(p); err != nil || !isContained(canonRoot, resolved) || isBlockedDataDir(dataDir, resolved) {
				return nil
			}
		}
		rel, relErr := filepath.Rel(canonRoot, p)
		if relErr != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= capLimit {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// fuzzyScore returns (score, matched) where qLower must appear as an ordered
// subsequence in path (case-insensitive), rewarding exact basename, prefix,
// word-boundary, and contiguous character matches.
func fuzzyScore(qLower, path string) (int, bool) {
	pLower := strings.ToLower(path)
	baseLower := strings.ToLower(filepath.Base(path))

	if baseLower == qLower {
		return 10_000, true
	}

	qi := 0
	score := 0
	consecutive := 0
	firstMatch := -1
	baseOffset := len(pLower) - len(baseLower)

	for pi := 0; pi < len(pLower) && qi < len(qLower); pi++ {
		if pLower[pi] == qLower[qi] {
			if firstMatch < 0 {
				firstMatch = pi
			}
			consecutive++
			score += 10 + consecutive*8
			if pi == 0 || pi == baseOffset {
				score += 40
			} else {
				prev := pLower[pi-1]
				if prev == '/' || prev == '_' || prev == '-' || prev == '.' {
					score += 25
				}
			}
			if pi >= baseOffset {
				score += 15
			}
			qi++
		} else {
			consecutive = 0
		}
	}
	if qi < len(qLower) {
		return 0, false
	}
	if strings.HasPrefix(baseLower, qLower) {
		score += 500
	} else if strings.Contains(baseLower, qLower) {
		score += 200
	}
	// Slight preference for shorter paths.
	score -= len(path)
	return score, true
}
