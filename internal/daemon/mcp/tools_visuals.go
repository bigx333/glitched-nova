package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"glitched-nova/internal/browsermcp"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

const (
	visualInlineReplyNote = "Shown inline above your reply. Don't announce or restate what the visual already shows."
	imageInlineReplyNote  = "Shown inline above your reply. Don't describe what the image already shows."
)

func showVisualToolDescription() string {
	return "Render a frameless native interactive visual (KPI dashboard, chart, sortable table, progress bars, or reactive controls) directly inline in the thread.\n\n" +
		"Node types:\n" +
		"- Layout: column, row, grid (columns 1..6), section (title, subtitle), divider, spacer\n" +
		"- Display: text (size xs/sm/md/lg/xl, weight normal/medium/semibold/bold, mono), badge, callout, stat (label, value or expr, delta, deltaTone, sparkline), progress (percent, max, expr), code (text, language), kv (items[{key,value,tone,mono}])\n" +
		"- Data: table (tableColumns[{key,label,align,numeric,sortable}], rows, filterStateKey, sortStateKey), chart (chartKind: bar/hbar/stacked/line/area/donut, categories, series[{name,values,tone,visibleWhen}], unit, prefix, decimals, showLegend, height 120..480)\n" +
		"- Interactive: tabs, select (stateKey, options[{value,label}]), toggle (stateKey bool, label), slider (stateKey numeric, min, max, step), button (label, action: set | send_prompt | open_file | open_url | copy)\n\n" +
		"Frameless styling: Never pass raw CSS, hex colors, padding, margin, border, shadow, or font properties. Use semantic tone tokens only: " + strings.Join(visual.TokenNames, ", ") + ".\n\n" +
		"Reactivity: Declare initial primitives in top-level `state`, reference keys via `when` ({stateKey, equals, notEquals, gt, lt, truthy}), `expr` ({stateKey, multiply, add, decimals, prefix, suffix}), and `{{key}}` text interpolation. Pass `id` to update an existing visual in place.\n\n" +
		"Example `spec`:\n```json\n" + visual.DefaultWidgetExampleJSON() + "\n```"
}

func htmlPreviewToolDescription() string {
	return "Render a self-contained HTML visual off-screen in the Nova desktop app and return a PNG screenshot plus layout height and console warnings/errors before calling html_render. " +
		"Checks for banned viewport-height CSS units (vh/svh/lvh/dvh/vb/vmax) and reports any missing local images in missingImages. " +
		"When the desktop app is unavailable, runs static HTML checks and returns rendered: false without failing."
}

func htmlRenderToolDescription() string {
	return "Render a self-contained interactive HTML/SVG/Canvas visual directly inline in the thread without needing a dev server. " +
		"For complex layouts, call html_preview first to inspect rendering and console output, then publish with html_render. " +
		"Pass `id` from a previous html_render result to update the same visual in place (v1 -> v2).\n\n" +
		"Theme & layout rules:\n" +
		"- Use Nova CSS variables: --nova-bg, --nova-surface, --nova-surface-subtle, --nova-fg, --nova-muted, --nova-faint, --nova-border, --nova-accent, --nova-accent-fg, --nova-success, --nova-warning, --nova-danger, --nova-chart-1..--nova-chart-6, --nova-font-sans, --nova-font-mono, --nova-radius (or short aliases --background, --foreground, --card, --muted, --border, --accent, --chart-1..6).\n" +
		"- Keep html/body frameless with background: transparent so the visual blends into the thread. Inline visuals auto-size to content height.\n" +
		"- NEVER use viewport-height CSS units (vh, svh, lvh, dvh, vb, vmax); they cause resize loops and are rejected.\n" +
		"- Local workspace images referenced via <img src> or CSS url(...) are automatically validated and inlined as data URIs.\n\n" +
		"Interactive window.nova bridge:\n" +
		"- window.nova.sendPrompt(text, {label}), window.nova.openFile(path, line), window.nova.copy(text), window.nova.openLink(url)\n" +
		"- window.nova.getState() / window.nova.setState(obj) (persisted JSON object up to 16 KiB)\n" +
		"- window.nova.theme / window.nova.onThemeChange(cb), window.nova.resize(height)"
}

func showImageToolDescription() string {
	return "Display a local workspace image file (PNG, JPEG, GIF, or WebP) inline in the thread. Validates image magic bytes and pixel dimensions and confines reads to the active workspace."
}

func (s *Server) registerVisualTools() {
	s.registerTool(
		"show_visual",
		showVisualToolDescription(),
		objSchema(map[string]any{
			"title": strSchema("Human-readable title for the native visual."),
			"spec": map[string]any{
				"type":        "object",
				"description": "Declarative WidgetSpec JSON object ({version: 1, state?: {...}, root: {...}}). Must use semantic tone tokens and never raw CSS/hex colors.",
			},
			"description": strSchema("Optional one-line summary of the visual."),
			"id":          strSchema("Optional existing visual ID to update in place (increments version)."),
		}, "title", "spec"),
		s.handleShowVisual,
	)

	s.registerTool(
		"html_preview",
		htmlPreviewToolDescription(),
		objSchema(map[string]any{
			"html":       strSchema("Inline self-contained HTML document to preview (max 4 MiB). Provide either 'html' or 'path'."),
			"path":       strSchema("Path to an existing .html/.htm file inside the workspace. Provide either 'html' or 'path'."),
			"width":      intRangeSchema("Preview viewport width in CSS pixels (240..1400, default 728).", visual.MinPreviewWidth, visual.MaxPreviewWidth),
			"appearance": enumSchema("string", "Optional preview color scheme ('dark' or 'light'). Defaults to the app's current theme.", "dark", "light"),
			"title":      strSchema("Optional title for the preview."),
		}),
		s.handleHTMLPreview,
	)

	s.registerTool(
		"html_render",
		htmlRenderToolDescription(),
		objSchema(map[string]any{
			"title":       strSchema("Human-readable title for the HTML visual."),
			"html":        strSchema("Inline self-contained HTML document (HTML/CSS/JS, max 4 MiB). Provide either 'html' or 'path'."),
			"path":        strSchema("Path to an existing .html/.htm file inside the workspace (max 4 MiB). Provide either 'html' or 'path'."),
			"description": strSchema("Optional one-line summary of the visual."),
			"height":      intRangeSchema("Optional suggested display height in pixels (80..2000).", visual.MinHeight, visual.MaxHeight),
			"id":          strSchema("Optional existing visual ID to update in place (increments version)."),
		}, "title"),
		s.handleHTMLRender,
	)

	s.registerTool(
		"show_image",
		showImageToolDescription(),
		objSchema(map[string]any{
			"path":    strSchema("Path to a local PNG, JPEG, GIF, or WebP file inside the workspace."),
			"title":   strSchema("Optional display title for the image (defaults to the filename)."),
			"caption": strSchema("Optional one-line caption shown with the image."),
		}, "path"),
		s.handleShowImage,
	)
}

type showVisualResponse struct {
	ID          string            `json:"id"`
	Version     int               `json:"version"`
	Kind        string            `json:"kind"`
	VisualKind  string            `json:"visualKind"`
	Title       string            `json:"title"`
	Description string            `json:"description,omitempty"`
	APIURL      string            `json:"apiUrl,omitempty"`
	FileURL     string            `json:"fileUrl,omitempty"`
	Bytes       int               `json:"bytes"`
	Spec        visual.WidgetSpec `json:"spec"`
	Message     string            `json:"message"`
}

func (s *Server) handleShowVisual(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Title       string          `json:"title"`
		Spec        json.RawMessage `json:"spec"`
		Description string          `json:"description"`
		ID          string          `json:"id"`
	}](raw)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		return nil, errInvalidArgs("title is required")
	}
	rawSpec := bytes.TrimSpace(args.Spec)
	if len(rawSpec) == 0 || bytes.Equal(rawSpec, []byte("null")) {
		return nil, errInvalidArgs("spec is required")
	}
	id := strings.TrimSpace(args.ID)
	if id != "" && !isSafeVisualToolID(id) {
		return nil, errInvalidArgs("invalid visual id %q", id)
	}

	// Return validation errors as normal MCP tool errors (isError=true) so the
	// model receives exact field-path diagnostics and can retry cleanly.
	spec, err := visual.ValidateWidgetRaw(rawSpec)
	if err != nil {
		return nil, err
	}

	canonical, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("encode validated widget spec: %w", err)
	}
	desc := strings.TrimSpace(args.Description)

	if s.client != nil && s.threadID != "" {
		pub, err := s.client.VisualPublish(ctx, protocol.VisualPublishParams{
			ID:            id,
			ThreadID:      s.threadID,
			Kind:          protocol.VisualKindWidget,
			Title:         title,
			Description:   desc,
			ContentType:   "application/json; charset=utf-8",
			ContentBase64: base64.StdEncoding.EncodeToString(canonical),
		})
		if err != nil {
			return nil, err
		}
		art := pub.Artifact
		return showVisualResponse{
			ID:          art.ID,
			Version:     art.Version,
			Kind:        visual.PayloadKindWidget,
			VisualKind:  string(protocol.VisualKindWidget),
			Title:       art.Title,
			Description: art.Description,
			APIURL:      art.APIURL,
			FileURL:     art.FileURL,
			Bytes:       art.Bytes,
			Spec:        spec,
			Message:     visualInlineReplyNote,
		}, nil
	}

	if id == "" {
		id = fmt.Sprintf("vis_widget_%s_%s", slugifyArtifactSegment(title, "visual", 32), randomHexBytes(4))
	}
	artifactDir := s.localArtifactDir("visuals")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return nil, fmt.Errorf("create visuals dir: %w", err)
	}
	artifactPath := filepath.Join(artifactDir, id+".json")
	version := 1
	if _, err := os.Stat(artifactPath); err == nil {
		version = 2
	}
	if err := os.WriteFile(artifactPath, canonical, 0o600); err != nil {
		return nil, fmt.Errorf("write widget artifact: %w", err)
	}
	return showVisualResponse{
		ID:          id,
		Version:     version,
		Kind:        visual.PayloadKindWidget,
		VisualKind:  string(protocol.VisualKindWidget),
		Title:       title,
		Description: desc,
		FileURL:     fileURLFromPath(artifactPath),
		Bytes:       len(canonical),
		Spec:        spec,
		Message:     visualInlineReplyNote,
	}, nil
}

type htmlPreviewResponse struct {
	Rendered        bool     `json:"rendered"`
	Reason          string   `json:"reason,omitempty"`
	Width           int      `json:"width"`
	ContentHeight   int      `json:"contentHeight,omitempty"`
	CapturedHeight  int      `json:"capturedHeight,omitempty"`
	ConsoleMessages []string `json:"consoleMessages,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
	MissingImages   []string `json:"missingImages,omitempty"`
	InlinedImages   int      `json:"inlinedImages,omitempty"`
	Message         string   `json:"message,omitempty"`
}

func (s *Server) handleHTMLPreview(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		HTML       string `json:"html"`
		Path       string `json:"path"`
		Width      *int   `json:"width"`
		Appearance string `json:"appearance"`
		Title      string `json:"title"`
	}](raw)
	if err != nil {
		return nil, err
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

	width := visual.DefaultPreviewWidth
	if args.Width != nil {
		width = *args.Width
		if width < visual.MinPreviewWidth || width > visual.MaxPreviewWidth {
			return nil, errInvalidArgs("width must be between %d and %d", visual.MinPreviewWidth, visual.MaxPreviewWidth)
		}
	}

	appearance := strings.ToLower(strings.TrimSpace(args.Appearance))
	if appearance != "" && appearance != "dark" && appearance != "light" {
		return nil, errInvalidArgs("appearance must be 'dark' or 'light'")
	}

	rawHTML, roots, err := s.loadHTMLInput(ctx, args.HTML, rawPath)
	if err != nil {
		return nil, err
	}

	prepared, err := visual.PrepareHTML(rawHTML, visual.PrepareHTMLOptions{
		AllowedRoots: roots,
		StrictImages: false,
	})
	if err != nil {
		return nil, err
	}

	previewRes, err := browsermcp.CallVisualPreview(ctx, s.effectiveDataDir(), s.threadID, browsermcp.VisualPreviewRequest{
		HTML:       prepared.HTML,
		Width:      width,
		Appearance: appearance,
		Title:      strings.TrimSpace(args.Title),
	})
	if err != nil {
		if errors.Is(err, browsermcp.ErrNoApp) {
			return htmlPreviewResponse{
				Rendered:      false,
				Reason:        "desktop_app_unavailable",
				Width:         width,
				Warnings:      prepared.Warnings,
				MissingImages: prepared.MissingImages,
				InlinedImages: prepared.InlinedImages,
				Message:       "Static HTML checks passed; desktop visual preview renderer is not running on this host.",
			}, nil
		}
		return nil, err
	}

	outWidth := previewRes.Width
	if outWidth <= 0 {
		outWidth = width
	}
	meta := htmlPreviewResponse{
		Rendered:        true,
		Width:           outWidth,
		ContentHeight:   previewRes.ContentHeight,
		CapturedHeight:  previewRes.CapturedHeight,
		ConsoleMessages: previewRes.ConsoleMessages,
		Warnings:        prepared.Warnings,
		MissingImages:   prepared.MissingImages,
		InlinedImages:   prepared.InlinedImages,
	}
	encoded, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode html_preview result: %w", err)
	}

	blocks := []ContentBlock{{
		Type: "text",
		Text: string(encoded),
	}}
	if len(previewRes.PNG) > 0 {
		blocks = append(blocks, ContentBlock{
			Type:     "image",
			MimeType: "image/png",
			Data:     base64.StdEncoding.EncodeToString(previewRes.PNG),
		})
	}
	return &CallToolResult{
		Content: blocks,
		IsError: false,
	}, nil
}

type htmlRenderResponse struct {
	ID            string   `json:"id"`
	Version       int      `json:"version"`
	Title         string   `json:"title"`
	Description   string   `json:"description,omitempty"`
	Height        int      `json:"height,omitempty"`
	ArtifactPath  string   `json:"artifactPath,omitempty"`
	APIURL        string   `json:"apiUrl,omitempty"`
	FileURL       string   `json:"fileUrl"`
	Bytes         int      `json:"bytes"`
	Kind          string   `json:"kind"`
	VisualKind    string   `json:"visualKind"`
	Warnings      []string `json:"warnings,omitempty"`
	InlinedImages int      `json:"inlinedImages,omitempty"`
	Message       string   `json:"message"`
}

func (s *Server) handleHTMLRender(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Title       string `json:"title"`
		HTML        string `json:"html"`
		Path        string `json:"path"`
		Description string `json:"description"`
		Height      *int   `json:"height"`
		ID          string `json:"id"`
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
		if height < visual.MinHeight || height > visual.MaxHeight {
			return nil, errInvalidArgs("height must be between %d and %d", visual.MinHeight, visual.MaxHeight)
		}
	}

	id := strings.TrimSpace(args.ID)
	if id != "" && !isSafeVisualToolID(id) {
		return nil, errInvalidArgs("invalid visual id %q", id)
	}

	rawHTML, roots, err := s.loadHTMLInput(ctx, args.HTML, rawPath)
	if err != nil {
		return nil, err
	}

	prepared, err := visual.PrepareHTML(rawHTML, visual.PrepareHTMLOptions{
		AllowedRoots: roots,
		StrictImages: true,
	})
	if err != nil {
		return nil, err
	}

	desc := strings.TrimSpace(args.Description)
	content := []byte(prepared.HTML)

	if s.client != nil && s.threadID != "" {
		pub, err := s.client.VisualPublish(ctx, protocol.VisualPublishParams{
			ID:            id,
			ThreadID:      s.threadID,
			Kind:          protocol.VisualKindHTML,
			Title:         title,
			Description:   desc,
			Height:        height,
			ContentType:   "text/html; charset=utf-8",
			ContentBase64: base64.StdEncoding.EncodeToString(content),
		})
		if err != nil {
			return nil, err
		}
		art := pub.Artifact
		return htmlRenderResponse{
			ID:            art.ID,
			Version:       art.Version,
			Title:         art.Title,
			Description:   art.Description,
			Height:        art.Height,
			ArtifactPath:  pathFromFileURL(art.FileURL),
			APIURL:        art.APIURL,
			FileURL:       art.FileURL,
			Bytes:         art.Bytes,
			Kind:          visual.PayloadKindHTML,
			VisualKind:    string(protocol.VisualKindHTML),
			Warnings:      prepared.Warnings,
			InlinedImages: prepared.InlinedImages,
			Message:       visualInlineReplyNote,
		}, nil
	}

	artifactDir := s.localArtifactDir("html-artifacts")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return nil, fmt.Errorf("create html artifact dir: %w", err)
	}
	if id == "" {
		id = fmt.Sprintf("html_%s_%s", slugifyArtifactSegment(title, "visual", 32), randomHexBytes(4))
	}
	artifactPath := filepath.Join(artifactDir, id+".html")
	version := 1
	if _, err := os.Stat(artifactPath); err == nil {
		version = 2
	}
	if err := os.WriteFile(artifactPath, content, 0o600); err != nil {
		return nil, fmt.Errorf("write html artifact: %w", err)
	}

	absPath, err := filepath.Abs(artifactPath)
	if err != nil {
		absPath = artifactPath
	}
	return htmlRenderResponse{
		ID:            id,
		Version:       version,
		Title:         title,
		Description:   desc,
		Height:        height,
		ArtifactPath:  absPath,
		FileURL:       fileURLFromPath(absPath),
		Bytes:         len(content),
		Kind:          visual.PayloadKindHTML,
		VisualKind:    string(protocol.VisualKindHTML),
		Warnings:      prepared.Warnings,
		InlinedImages: prepared.InlinedImages,
		Message:       visualInlineReplyNote,
	}, nil
}

type showImageResponse struct {
	ID           string `json:"id"`
	Version      int    `json:"version"`
	Kind         string `json:"kind"`
	VisualKind   string `json:"visualKind"`
	Title        string `json:"title"`
	Description  string `json:"description,omitempty"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	ContentType  string `json:"contentType"`
	Bytes        int    `json:"bytes"`
	APIURL       string `json:"apiUrl,omitempty"`
	FileURL      string `json:"fileUrl"`
	ArtifactPath string `json:"artifactPath,omitempty"`
	Message      string `json:"message"`
}

func (s *Server) handleShowImage(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Path    string `json:"path"`
		Title   string `json:"title"`
		Caption string `json:"caption"`
	}](raw)
	if err != nil {
		return nil, err
	}

	rawPath := strings.TrimSpace(args.Path)
	if rawPath == "" {
		return nil, errInvalidArgs("path is required")
	}

	data, realPath, err := s.readWorkspaceFile(ctx, rawPath, visual.MaxImageBytes, "image file")
	if err != nil {
		return nil, err
	}

	meta, err := visual.ValidateImageBytes(data)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		base := filepath.Base(realPath)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		if stem != "" {
			title = stem
		} else {
			title = base
		}
	}
	caption := strings.TrimSpace(args.Caption)

	if s.client != nil && s.threadID != "" {
		pub, err := s.client.VisualPublish(ctx, protocol.VisualPublishParams{
			ThreadID:      s.threadID,
			Kind:          protocol.VisualKindImage,
			Title:         title,
			Description:   caption,
			Width:         meta.Width,
			Height:        meta.Height,
			ContentType:   meta.MIMEType,
			ContentBase64: base64.StdEncoding.EncodeToString(data),
		})
		if err != nil {
			return nil, err
		}
		art := pub.Artifact
		return showImageResponse{
			ID:           art.ID,
			Version:      art.Version,
			Kind:         visual.PayloadKindImage,
			VisualKind:   string(protocol.VisualKindImage),
			Title:        art.Title,
			Description:  art.Description,
			Width:        art.Width,
			Height:       art.Height,
			ContentType:  art.ContentType,
			Bytes:        art.Bytes,
			APIURL:       art.APIURL,
			FileURL:      art.FileURL,
			ArtifactPath: pathFromFileURL(art.FileURL),
			Message:      imageInlineReplyNote,
		}, nil
	}

	artifactDir := s.localArtifactDir("visuals")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return nil, fmt.Errorf("create visuals dir: %w", err)
	}
	id := fmt.Sprintf("vis_image_%s_%s", slugifyArtifactSegment(title, "image", 32), randomHexBytes(4))
	artifactPath := filepath.Join(artifactDir, id+meta.Ext)
	if err := os.WriteFile(artifactPath, data, 0o600); err != nil {
		return nil, fmt.Errorf("write image artifact: %w", err)
	}
	absPath, err := filepath.Abs(artifactPath)
	if err != nil {
		absPath = artifactPath
	}
	return showImageResponse{
		ID:           id,
		Version:      1,
		Kind:         visual.PayloadKindImage,
		VisualKind:   string(protocol.VisualKindImage),
		Title:        title,
		Description:  caption,
		Width:        meta.Width,
		Height:       meta.Height,
		ContentType:  meta.MIMEType,
		Bytes:        meta.Bytes,
		FileURL:      fileURLFromPath(absPath),
		ArtifactPath: absPath,
		Message:      imageInlineReplyNote,
	}, nil
}

func (s *Server) loadHTMLInput(ctx context.Context, inlineHTML, rawPath string) (string, []string, error) {
	roots := s.allowedWorkspaceRoots(ctx)
	if strings.TrimSpace(inlineHTML) != "" {
		if len(inlineHTML) > visual.MaxHTMLBytes {
			return "", nil, errInvalidArgs("html exceeds maximum size of %d bytes", visual.MaxHTMLBytes)
		}
		return inlineHTML, roots, nil
	}

	ext := strings.ToLower(filepath.Ext(rawPath))
	if ext != ".html" && ext != ".htm" {
		return "", nil, errInvalidArgs("path %q must reference an .html or .htm file", rawPath)
	}
	data, realPath, err := s.readWorkspaceFile(ctx, rawPath, visual.MaxHTMLBytes, "html file")
	if err != nil {
		return "", nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return "", nil, errInvalidArgs("html file %q is empty", rawPath)
	}

	// Append the HTML file's directory after workspace roots so relative images
	// beside the HTML file resolve without shadowing workspace-root paths.
	fileDir := filepath.Dir(realPath)
	hasDir := false
	for _, r := range roots {
		if r == fileDir {
			hasDir = true
			break
		}
	}
	if !hasDir && fileDir != "" {
		roots = append(roots, fileDir)
	}
	return string(data), roots, nil
}

func isSafeVisualToolID(id string) bool {
	if len(id) == 0 || len(id) > 96 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func fileURLFromPath(p string) string {
	absPath, err := filepath.Abs(p)
	if err != nil {
		absPath = p
	}
	return (&url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}).String()
}

func pathFromFileURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "file" {
		return ""
	}
	return filepath.FromSlash(u.Path)
}
