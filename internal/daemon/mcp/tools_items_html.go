package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
)

const (
	minThreadReadItemMaxChars     = 256
	defaultThreadReadItemMaxChars = 8000
	maxThreadReadItemMaxChars     = 32000
	threadReadItemPageSize        = 200
	maxThreadReadItemPages        = 25
	maxJournalToolOutputBytes     = 1024 * 1024

	minHTMLVisualHeight  = 160
	maxHTMLVisualHeight  = 1200
	maxHTMLArtifactBytes = 2 * 1024 * 1024 // 2 MiB
)

func (s *Server) registerItemAndVisualTools() {
	s.registerTool(
		"nova_thread_read_item",
		"Read full text or output of a specific thread message or turn item with rune-safe pagination (for mid-thread provider handoff or truncated items).",
		objSchema(map[string]any{
			"item_id":     strSchema("Message ID or TurnItem ID (or toolCallId) to read."),
			"itemId":      strSchema("Alias for item_id."),
			"thread_id":   strSchema("Optional thread ID or 'this'. Defaults to the current thread."),
			"threadId":    strSchema("Alias for thread_id."),
			"text_offset": intMinSchema("Character (rune) offset into the item's full text (default 0).", 0),
			"textOffset":  intMinSchema("Alias for text_offset.", 0),
			"max_chars":   intRangeSchema("Maximum characters (runes) to return in this page (default 8000, min 256, max 32000).", minThreadReadItemMaxChars, maxThreadReadItemMaxChars),
			"maxChars":    intRangeSchema("Alias for max_chars.", minThreadReadItemMaxChars, maxThreadReadItemMaxChars),
		}, "item_id"),
		s.handleThreadReadItem,
	)

	s.registerTool(
		"nova_html_render",
		"Render a self-contained interactive HTML visual (chart, diagram, diff, or mockup) from inline HTML or a workspace .html file without needing a dev server.",
		objSchema(map[string]any{
			"title":       strSchema("Human-readable title for the HTML visual."),
			"html":        strSchema("Inline self-contained HTML document (HTML/CSS/JS, max 2 MiB). Provide either 'html' or 'path'."),
			"path":        strSchema("Path to an existing .html/.htm file inside the workspace (max 2 MiB). Provide either 'html' or 'path'."),
			"description": strSchema("Optional one-line summary of the visual."),
			"height":      intRangeSchema("Optional suggested display height in pixels (160..1200).", minHTMLVisualHeight, maxHTMLVisualHeight),
		}, "title"),
		s.handleHTMLRender,
	)
}

type threadReadItemResponse struct {
	ItemID        string `json:"itemId"`
	Kind          string `json:"kind"`
	Role          string `json:"role"`
	Title         string `json:"title"`
	TotalChars    int    `json:"totalChars"`
	TextOffset    int    `json:"textOffset"`
	ReturnedChars int    `json:"returnedChars"`
	HasMore       bool   `json:"hasMore"`
	NextOffset    int    `json:"nextOffset"`
	Text          string `json:"text"`
}

func (s *Server) handleThreadReadItem(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		ItemIDSnake     string `json:"item_id"`
		ItemIDCamel     string `json:"itemId"`
		ThreadIDSnake   string `json:"thread_id"`
		ThreadIDCamel   string `json:"threadId"`
		TextOffsetSnake *int   `json:"text_offset"`
		TextOffsetCamel *int   `json:"textOffset"`
		MaxCharsSnake   *int   `json:"max_chars"`
		MaxCharsCamel   *int   `json:"maxChars"`
	}](raw)
	if err != nil {
		return nil, err
	}

	itemID := firstNonEmptyStr(args.ItemIDSnake, args.ItemIDCamel)
	if itemID == "" {
		return nil, errInvalidArgs("item_id is required")
	}

	textOffset := 0
	if args.TextOffsetSnake != nil {
		textOffset = *args.TextOffsetSnake
	} else if args.TextOffsetCamel != nil {
		textOffset = *args.TextOffsetCamel
	}
	if textOffset < 0 {
		return nil, errInvalidArgs("text_offset must be >= 0")
	}

	maxChars := defaultThreadReadItemMaxChars
	if args.MaxCharsSnake != nil {
		maxChars = *args.MaxCharsSnake
	} else if args.MaxCharsCamel != nil {
		maxChars = *args.MaxCharsCamel
	}
	if maxChars < minThreadReadItemMaxChars || maxChars > maxThreadReadItemMaxChars {
		return nil, errInvalidArgs("max_chars must be between %d and %d", minThreadReadItemMaxChars, maxThreadReadItemMaxChars)
	}

	threadID := firstNonEmptyStr(args.ThreadIDSnake, args.ThreadIDCamel)
	if threadID == "" || strings.EqualFold(threadID, "this") {
		threadID, err = s.requireThreadID()
		if err != nil {
			return nil, err
		}
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	var beforeID string
	for page := 0; page < maxThreadReadItemPages; page++ {
		res, err := s.client.MessageList(ctx, protocol.MessageListParams{
			ThreadID: threadID,
			BeforeID: beforeID,
			Limit:    threadReadItemPageSize,
		})
		if err != nil {
			return nil, err
		}
		if res == nil {
			break
		}

		for _, m := range res.Messages {
			if m.ID == itemID {
				fullText := extractMessageText(m)
				title := fmt.Sprintf("%s message", m.Role)
				if strings.TrimSpace(m.ModelID) != "" {
					title = fmt.Sprintf("%s message (%s)", m.Role, strings.TrimSpace(m.ModelID))
				}
				return paginateThreadItem(m.ID, "message", string(m.Role), title, fullText, textOffset, maxChars), nil
			}
		}

		if page == 0 {
			for _, it := range res.TurnItems {
				if it.ID == itemID || (it.ToolCallID != "" && it.ToolCallID == itemID) {
					fullText := s.extractTurnItemText(ctx, threadID, it)
					kind := string(it.Kind)
					if kind == "" {
						kind = "turn_item"
					}
					title := firstNonEmptyStr(it.Title, it.ToolName, kind)
					return paginateThreadItem(it.ID, kind, "tool", title, fullText, textOffset, maxChars), nil
				}
			}
		}

		if !res.HasMore || len(res.Messages) == 0 {
			break
		}
		oldestID := res.Messages[0].ID
		if oldestID == "" || oldestID == beforeID {
			break
		}
		beforeID = oldestID
	}

	return nil, fmt.Errorf("thread item %q not found in thread %s", itemID, threadID)
}

func extractMessageText(m protocol.Message) string {
	if m.Text != "" {
		return m.Text
	}
	if len(m.Parts) > 0 {
		var parts []string
		for _, p := range m.Parts {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return m.Reasoning
}

func (s *Server) extractTurnItemText(ctx context.Context, threadID string, it protocol.TurnItem) string {
	output := it.OutputPreview
	if it.JournalLength > 0 || output == "" {
		if jRes, err := s.client.ThreadReadToolOutput(ctx, protocol.ThreadReadToolOutputParams{
			ThreadID: threadID,
			ItemID:   it.ID,
			Offset:   0,
			Limit:    maxJournalToolOutputBytes,
		}); err == nil && jRes != nil && jRes.Content != "" {
			output = jRes.Content
		}
	}

	input := strings.TrimSpace(it.InputSummary)
	errText := strings.TrimSpace(it.Error)

	var sections []string
	if input != "" && output == "" && errText == "" {
		return input
	}
	if input == "" && errText == "" {
		return output
	}
	if input != "" {
		sections = append(sections, "Input:\n"+input)
	}
	if output != "" {
		sections = append(sections, "Output:\n"+output)
	}
	if errText != "" {
		sections = append(sections, "Error:\n"+errText)
	}
	return strings.Join(sections, "\n\n")
}

func paginateThreadItem(itemID, kind, role, title, fullText string, textOffset, maxChars int) threadReadItemResponse {
	runes := []rune(fullText)
	totalChars := len(runes)

	start := textOffset
	if start > totalChars {
		start = totalChars
	}
	end := start + maxChars
	if end > totalChars {
		end = totalChars
	}
	slice := string(runes[start:end])
	returned := end - start

	return threadReadItemResponse{
		ItemID:        itemID,
		Kind:          kind,
		Role:          role,
		Title:         title,
		TotalChars:    totalChars,
		TextOffset:    textOffset,
		ReturnedChars: returned,
		HasMore:       end < totalChars,
		NextOffset:    end,
		Text:          slice,
	}
}

// --- Interactive HTML Visual Renderer ---

type htmlRenderResponse struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
	Height       int    `json:"height,omitempty"`
	ArtifactPath string `json:"artifactPath"`
	FileURL      string `json:"fileUrl"`
	Bytes        int    `json:"bytes"`
	Kind         string `json:"kind"`
}

func (s *Server) handleHTMLRender(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Title       string `json:"title"`
		HTML        string `json:"html"`
		Path        string `json:"path"`
		Description string `json:"description"`
		Height      *int   `json:"height"`
	}](raw)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}

	hasHTML := strings.TrimSpace(args.HTML) != ""
	rawPath := strings.TrimSpace(args.Path)
	hasPath := rawPath != ""
	if !hasHTML && !hasPath {
		return nil, errInvalidArgs("either html or path is required")
	}
	if hasHTML && hasPath {
		return nil, errInvalidArgs("provide either html or path, not both")
	}

	height := 0
	if args.Height != nil {
		height = *args.Height
		if height < minHTMLVisualHeight || height > maxHTMLVisualHeight {
			return nil, errInvalidArgs("height must be between %d and %d", minHTMLVisualHeight, maxHTMLVisualHeight)
		}
	}

	var content []byte
	if hasHTML {
		if len(args.HTML) > maxHTMLArtifactBytes {
			return nil, errInvalidArgs("html exceeds maximum size of %d bytes", maxHTMLArtifactBytes)
		}
		content = []byte(args.HTML)
	} else {
		content, err = s.readWorkspaceHTMLFile(ctx, rawPath)
		if err != nil {
			return nil, err
		}
	}

	artifactDir, err := s.htmlArtifactDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return nil, fmt.Errorf("create html artifact dir: %w", err)
	}

	id := fmt.Sprintf("html_%s_%s", slugifyArtifactSegment(title, "visual", 32), randomHexBytes(4))
	artifactPath := filepath.Join(artifactDir, id+".html")
	if err := os.WriteFile(artifactPath, content, 0o600); err != nil {
		return nil, fmt.Errorf("write html artifact: %w", err)
	}

	absPath, err := filepath.Abs(artifactPath)
	if err != nil {
		absPath = artifactPath
	}
	fileURL := (&url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}).String()

	return htmlRenderResponse{
		ID:           id,
		Title:        title,
		Description:  strings.TrimSpace(args.Description),
		Height:       height,
		ArtifactPath: absPath,
		FileURL:      fileURL,
		Bytes:        len(content),
		Kind:         "html_visual",
	}, nil
}

func (s *Server) htmlArtifactDir() (string, error) {
	baseDir := s.dataDir
	if baseDir == "" {
		baseDir = strings.TrimSpace(os.Getenv(lifecycle.EnvDataDir))
	}
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "nova-mcp")
	}
	threadSeg := sanitizePathSegment(s.threadID)
	if threadSeg == "" {
		threadSeg = "default"
	}
	return filepath.Join(baseDir, "html-artifacts", threadSeg), nil
}

func (s *Server) allowedHTMLRoots(ctx context.Context) []string {
	var roots []string
	addRoot := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return
		}
		for _, existing := range roots {
			if existing == abs {
				return
			}
		}
		roots = append(roots, abs)
	}

	if s.workspaceDir != "" {
		addRoot(s.workspaceDir)
	}
	if s.client != nil && s.threadID != "" {
		if th, err := s.client.ThreadGet(ctx, s.threadID); err == nil && th != nil {
			if th.WorktreePath != "" {
				addRoot(th.WorktreePath)
			}
			projID := firstNonEmptyStr(th.ProjectID, s.projectID)
			if projID != "" {
				if proj, perr := s.client.ProjectGet(ctx, projID); perr == nil && proj != nil && proj.RootPath != "" {
					addRoot(proj.RootPath)
				}
			}
		}
	}
	if len(roots) == 0 {
		if cwd, err := os.Getwd(); err == nil {
			addRoot(cwd)
		}
		if s.dataDir != "" {
			addRoot(s.dataDir)
		}
	}
	return roots
}

func (s *Server) readWorkspaceHTMLFile(ctx context.Context, rawPath string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(rawPath))
	if ext != ".html" && ext != ".htm" {
		return nil, errInvalidArgs("path %q must reference an .html or .htm file", rawPath)
	}

	roots := s.allowedHTMLRoots(ctx)
	if len(roots) == 0 {
		return nil, errInvalidArgs("cannot resolve workspace root for path %q", rawPath)
	}

	var candidate string
	if filepath.IsAbs(rawPath) {
		candidate = filepath.Clean(rawPath)
	} else {
		cleaned := filepath.Clean(rawPath)
		if cleaned == "." || !filepath.IsLocal(cleaned) {
			return nil, errInvalidArgs("path %q must stay inside the workspace", rawPath)
		}
		for _, root := range roots {
			joined := filepath.Join(root, cleaned)
			if _, err := os.Stat(joined); err == nil {
				candidate = joined
				break
			}
		}
		if candidate == "" {
			candidate = filepath.Join(roots[0], cleaned)
		}
	}

	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return nil, fmt.Errorf("read html file %q: %w", rawPath, err)
	}

	insideRoot := false
	for _, root := range roots {
		realRoot, rerr := filepath.EvalSymlinks(root)
		if rerr != nil {
			realRoot = root
		}
		if isPathWithinRoot(realRoot, realTarget) {
			insideRoot = true
			break
		}
	}
	if !insideRoot {
		return nil, errInvalidArgs("path %q must be inside the workspace", rawPath)
	}

	f, err := os.Open(realTarget)
	if err != nil {
		return nil, fmt.Errorf("open html file %q: %w", rawPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat html file %q: %w", rawPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, errInvalidArgs("path %q must be a regular file", rawPath)
	}
	if info.Size() > maxHTMLArtifactBytes {
		return nil, errInvalidArgs("html file %q exceeds maximum size of %d bytes", rawPath, maxHTMLArtifactBytes)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxHTMLArtifactBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read html file %q: %w", rawPath, err)
	}
	if len(data) > maxHTMLArtifactBytes {
		return nil, errInvalidArgs("html file %q exceeds maximum size of %d bytes", rawPath, maxHTMLArtifactBytes)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errInvalidArgs("html file %q is empty", rawPath)
	}
	return data, nil
}

func isPathWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func sanitizePathSegment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func slugifyArtifactSegment(raw, fallback string, maxLen int) string {
	slug := slugifyFilename(raw)
	if slug == "memory" && strings.TrimSpace(raw) != "memory" {
		slug = fallback
	}
	if maxLen > 0 && len(slug) > maxLen {
		slug = strings.TrimRight(slug[:maxLen], "-")
	}
	if slug == "" {
		return fallback
	}
	return slug
}

func randomHexBytes(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(buf)
}
