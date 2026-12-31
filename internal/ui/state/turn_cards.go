package state

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

// FormatRelativeAgo formats ts relative to now as "Just now", "5m ago",
// "2h ago", or "2d ago".
func FormatRelativeAgo(now, ts time.Time) string {
	if ts.IsZero() {
		return "Just now"
	}
	d := now.Sub(ts)
	if d < time.Minute {
		return "Just now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// NormalizeVisualURL normalizes a visual artifact URL or local file path so
// PanePreview / sysweb can load novavisual://, file://, http://, and https:// URLs cleanly.
func NormalizeVisualURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "novavisual://") || strings.HasPrefix(lower, "file://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/") || filepath.IsAbs(s) {
		return (&url.URL{
			Scheme: "file",
			Path:   filepath.ToSlash(s),
		}).String()
	}
	return s
}

// NotificationCardData is the parsed presentation model for a
// protocol.TurnItemKindNotification turn item.
type NotificationCardData struct {
	Title       string
	StatusLabel string // "Completed" | "Failed" | "Needs you" | "Working"
	StatusKind  string // "completed" | "failed" | "needs_you" | "working"
	// Preview is the collapsed preview as Markdown source; show it through
	// PlainPreviewCache.Text, which strips markup and joins it onto one line.
	Preview      string
	FullBody     string
	FromThreadID string
	FromTitle    string
	Branch       string
	Error        string
}

type notificationJSONPayload struct {
	FromThreadID string `json:"fromThreadId"`
	FromTitle    string `json:"fromTitle"`
	State        string `json:"state"`
	Status       string `json:"status"`
	Summary      string `json:"summary"`
	Branch       string `json:"branch"`
	Error        string `json:"error"`
	Reports      []struct {
		CrewThreadID string `json:"crewThreadId"`
		Title        string `json:"title"`
		Status       string `json:"status"`
		Branch       string `json:"branch"`
		Summary      string `json:"summary"`
		Error        string `json:"error"`
	} `json:"reports"`
}

// keepFailedCrewReports narrows the card of a mixed crew batch to its failed
// runs. The Captain is told about all of them.
func keepFailedCrewReports(item *protocol.TurnItem, meta *notificationJSONPayload) {
	failed := 0
	for _, r := range meta.Reports {
		if r.Status == string(protocol.RunStatusFailed) {
			failed++
		}
	}
	total := len(meta.Reports)
	if failed == 0 || item.Title != fmt.Sprintf("%d crew runs finished (%d completed, %d failed)", total, total-failed, failed) {
		return
	}
	var lines []string
	for _, r := range meta.Reports {
		if r.Status != string(protocol.RunStatusFailed) {
			continue
		}
		detail := r.Error
		if detail == "" {
			detail = r.Summary
		}
		lines = append(lines, "- "+r.Title+": "+strings.Join(strings.Fields(detail), " "))
		item.Title = "Crew failed: " + r.Title
		meta.FromThreadID, meta.FromTitle, meta.Branch, meta.Error = r.CrewThreadID, r.Title, r.Branch, r.Error
		meta.Summary = detail
	}
	if len(lines) > 1 {
		item.Title = fmt.Sprintf("%d crew runs failed", len(lines))
		meta.Branch, meta.Error = "", ""
		meta.Summary = strings.Join(lines, "\n")
	}
	item.Error, item.OutputPreview = "", meta.Summary
}

// ParseNotificationTurnItem extracts structured metadata, status badge,
// collapsed preview, and expanded body from a notification TurnItem.
func ParseNotificationTurnItem(item protocol.TurnItem) NotificationCardData {
	var meta notificationJSONPayload
	parsed := false
	if raw := strings.TrimSpace(item.InputSummary); strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &meta); err == nil {
			parsed = true
		}
	}
	if !parsed && len(item.Meta) > 0 {
		_ = json.Unmarshal(item.Meta, &meta)
	}
	keepFailedCrewReports(&item, &meta)

	fromThreadID := strings.TrimSpace(meta.FromThreadID)
	if fromThreadID == "" {
		fromThreadID = strings.TrimSpace(item.SubThreadID)
	}
	fromTitle := strings.TrimSpace(meta.FromTitle)

	title := strings.TrimSpace(item.Title)
	if title == "" {
		if fromTitle != "" {
			title = "Agent update: " + fromTitle
		} else {
			title = "Agent notification"
		}
	}

	errText := strings.TrimSpace(meta.Error)
	if errText == "" {
		errText = strings.TrimSpace(item.Error)
	}

	statusRaw := strings.ToLower(strings.TrimSpace(meta.Status))
	stateRaw := strings.ToLower(strings.TrimSpace(meta.State))

	statusKind := "completed"
	statusLabel := "Completed"
	switch {
	case statusRaw == "failed" || statusRaw == "error" || stateRaw == "failed" || stateRaw == "error" ||
		item.Phase == protocol.TurnPhaseFailed || errText != "":
		statusKind = "failed"
		statusLabel = "Failed"
	case stateRaw == "needs_you" || statusRaw == "needs_you" || stateRaw == "waiting" || statusRaw == "waiting" || stateRaw == "needs_attention":
		statusKind = "needs_you"
		statusLabel = "Needs you"
	case stateRaw == "working" || statusRaw == "working" || statusRaw == "running" ||
		item.Phase == protocol.TurnPhaseRunning || item.Phase == protocol.TurnPhaseForming:
		statusKind = "working"
		statusLabel = "Working"
	}

	preview := strings.TrimSpace(item.OutputPreview)
	summary := strings.TrimSpace(meta.Summary)
	if preview == "" {
		if summary != "" {
			preview = summary
		} else if errText != "" {
			preview = errText
		}
	}
	fullBody := summary
	if fullBody == "" {
		fullBody = preview
	}
	if errText != "" && !strings.Contains(fullBody, errText) {
		if fullBody != "" {
			fullBody += "\n" + errText
		} else {
			fullBody = errText
		}
	}
	if fullBody == "" {
		fullBody = title
	}

	return NotificationCardData{
		Title:        title,
		StatusLabel:  statusLabel,
		StatusKind:   statusKind,
		Preview:      preview,
		FullBody:     fullBody,
		FromThreadID: fromThreadID,
		FromTitle:    fromTitle,
		Branch:       strings.TrimSpace(meta.Branch),
		Error:        errText,
	}
}

// MarkdownText returns the text that the chat shows of Markdown src, a line for
// each paragraph, heading, cell, line of code and name of an alert. Forced line
// breaks stay.
func MarkdownText(src string) string {
	d := parser.Parse(src)
	var b strings.Builder
	for i := 1; i < d.Len(); i++ {
		switch d.Block(i).Kind {
		case parser.Paragraph, parser.Heading, parser.TableCell:
			in := d.Inlines(i)
			for k := range in {
				if in[k].Kind == parser.LineBreak {
					b.WriteByte('\n')
				} else {
					b.WriteString(parser.PlainText(in[k : k+1]))
				}
			}
		case parser.CodeBlock, parser.MathBlock, parser.HTMLBlock:
			b.WriteString(d.Lines(i))
		case parser.Quote:
			if d.Block(i).Alert == parser.NoAlert {
				continue
			}
			b.WriteString(d.Block(i).Alert.String())
		default:
			continue
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// MarkdownPlainText returns the text of Markdown src without its markup,
// whitespace collapsed onto one line: code spans and blocks as their
// code, emphasis and links as their text, headings and list items
// without their markers.
func MarkdownPlainText(src string) string {
	d := parser.Parse(src)
	var b strings.Builder
	for i := 1; i < d.Len(); i++ {
		switch d.Block(i).Kind {
		case parser.Paragraph, parser.Heading, parser.TableCell:
			b.WriteString(parser.PlainText(d.Inlines(i)))
		case parser.CodeBlock, parser.MathBlock:
			b.WriteString(d.Lines(i))
		default:
			continue
		}
		b.WriteByte(' ')
	}
	text := strings.Join(strings.Fields(b.String()), " ")
	if text == "" {
		return strings.Join(strings.Fields(src), " ")
	}
	return text
}

// PlainPreviewCache memoizes MarkdownPlainText per turn item so collapsed
// previews parse their Markdown once per text, not once per frame. The
// zero value is ready to use; a nil cache computes without memoizing.
type PlainPreviewCache struct {
	entries map[string]plainPreview
}

type plainPreview struct {
	src, text string
}

// Text returns MarkdownPlainText(src), reusing the result last computed
// for id while src is unchanged.
func (c *PlainPreviewCache) Text(id, src string) string {
	if c == nil || id == "" {
		return MarkdownPlainText(src)
	}
	if e, ok := c.entries[id]; ok && e.src == src {
		return e.text
	}
	if c.entries == nil {
		c.entries = make(map[string]plainPreview)
	}
	text := MarkdownPlainText(src)
	c.entries[id] = plainPreview{src: src, text: text}
	return text
}

// HTMLVisualData is the parsed presentation model for an html_render
// TurnItem rendered as an inline HTML Visual Card.
type HTMLVisualData struct {
	ID           string
	Title        string
	Description  string
	FileURL      string
	ArtifactPath string
	Height       int
	Bytes        int
}

type htmlVisualJSONPayload struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	FileURL      string `json:"fileUrl"`
	ArtifactPath string `json:"artifactPath"`
	Height       int    `json:"height"`
	Bytes        int    `json:"bytes"`
}

func decodeHTMLVisualJSONObject(raw []byte) (htmlVisualJSONPayload, bool) {
	var out htmlVisualJSONPayload
	if err := json.Unmarshal(raw, &out); err == nil {
		if out.Kind == "html_visual" || out.FileURL != "" || out.ArtifactPath != "" {
			return out, true
		}
	}
	// Also unwrap tool_call envelopes: {"tool":"html_render","result":{...}}.
	var wrapped struct {
		Tool   string          `json:"tool"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && len(wrapped.Result) > 0 {
		if err := json.Unmarshal(wrapped.Result, &out); err == nil {
			if out.Kind == "html_visual" || out.FileURL != "" || out.ArtifactPath != "" {
				return out, true
			}
		}
	}
	return htmlVisualJSONPayload{}, false
}

func decodeHTMLVisualJSON(raw string) (htmlVisualJSONPayload, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return htmlVisualJSONPayload{}, false
	}
	if out, ok := decodeHTMLVisualJSONObject([]byte(s)); ok {
		return out, true
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			if out, ok := decodeHTMLVisualJSONObject([]byte(s[start : end+1])); ok {
				return out, true
			}
		}
	}
	return htmlVisualJSONPayload{}, false
}

// ParseHTMLVisualTurnItem detects an html_render TurnItem (either by tool
// name or by an "html_render" / "html_visual" JSON payload in OutputPreview / liveOutput / Meta).
func ParseHTMLVisualTurnItem(item protocol.TurnItem, liveOutput string) (HTMLVisualData, bool) {
	toolLower := strings.ToLower(strings.TrimSpace(item.ToolName))
	isHTMLTool := toolLower == "html_render" ||
		strings.HasSuffix(toolLower, "__html_render") ||
		strings.HasSuffix(toolLower, "_html_render") ||
		strings.HasSuffix(toolLower, ".html_render") ||
		strings.HasSuffix(toolLower, ":html_render") ||
		strings.HasSuffix(toolLower, "/html_render")

	var payload htmlVisualJSONPayload
	hasPayload := false
	for _, candidate := range []string{liveOutput, item.OutputPreview, string(item.Meta)} {
		if p, ok := decodeHTMLVisualJSON(candidate); ok {
			payload = p
			hasPayload = true
			break
		}
	}

	if !isHTMLTool && (!hasPayload || !strings.EqualFold(payload.Kind, "html_visual")) {
		return HTMLVisualData{}, false
	}

	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = strings.TrimSpace(item.Title)
	}
	if title == "" || strings.EqualFold(title, "html_render") {
		title = "Interactive Visual"
	}

	desc := strings.TrimSpace(payload.Description)
	if desc == "" {
		if sum := strings.TrimSpace(item.InputSummary); sum != "" && !strings.HasPrefix(sum, "{") {
			desc = sum
		}
	}

	rawURL := strings.TrimSpace(payload.FileURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(payload.ArtifactPath)
	}
	fileURL := NormalizeVisualURL(rawURL)

	return HTMLVisualData{
		ID:           strings.TrimSpace(payload.ID),
		Title:        title,
		Description:  desc,
		FileURL:      fileURL,
		ArtifactPath: strings.TrimSpace(payload.ArtifactPath),
		Height:       payload.Height,
		Bytes:        payload.Bytes,
	}, true
}

// VisualTurnData is the unified presentation model for all three generative UI
// display tools: show_visual (native widgets), html_render (interactive HTML),
// and show_image (inline images).
type VisualTurnData struct {
	ID           string
	Version      int
	VisualKind   visual.Kind
	PayloadKind  string
	Title        string
	Description  string
	FileURL      string
	APIURL       string
	ArtifactPath string
	Width        int
	Height       int
	Bytes        int
	ContentType  string
	Widget       *visual.WidgetSpec
	Failed       bool
	ErrorText    string
	ToolKey      string
}

type visualTurnJSONPayload struct {
	ID           string          `json:"id"`
	Version      int             `json:"version"`
	Kind         string          `json:"kind"`
	VisualKind   string          `json:"visualKind"`
	Title        string          `json:"title"`
	Description  string          `json:"description"`
	Caption      string          `json:"caption"`
	FileURL      string          `json:"fileUrl"`
	APIURL       string          `json:"apiUrl"`
	ArtifactPath string          `json:"artifactPath"`
	Width        int             `json:"width"`
	Height       int             `json:"height"`
	Bytes        int             `json:"bytes"`
	ContentType  string          `json:"contentType"`
	Spec         json.RawMessage `json:"spec"`
}

func hasSuffixASCIIFold(s, suffix string) bool {
	if len(s) < len(suffix) {
		return false
	}
	off := len(s) - len(suffix)
	for i := 0; i < len(suffix); i++ {
		c := s[off+i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != suffix[i] {
			return false
		}
	}
	return true
}

func canonicalVisualTool(toolName string) string {
	trimmed := strings.TrimSpace(toolName)
	if trimmed == "" {
		return ""
	}
	for _, target := range [...]string{"show_visual", "html_render", "show_image", "html_preview"} {
		if !hasSuffixASCIIFold(trimmed, target) {
			continue
		}
		prefixLen := len(trimmed) - len(target)
		if prefixLen == 0 {
			return target
		}
		switch trimmed[prefixLen-1] {
		case '_', '.', ':', '/':
			return target
		}
	}
	return ""
}

// IsDisplayVisualTool reports whether toolName (with or without provider/MCP
// prefixes such as mcp__nova__, mcp_nova_, nova:, nova/, or nova.) invokes one
// of Nova's inline display visual tools (show_visual, html_render, show_image).
func IsDisplayVisualTool(toolName string) bool {
	switch canonicalVisualTool(toolName) {
	case "show_visual", "html_render", "show_image":
		return true
	default:
		return false
	}
}

// IsVisualPreviewTool reports whether toolName invokes html_preview (with or
// without provider/MCP prefixes).
func IsVisualPreviewTool(toolName string) bool {
	return canonicalVisualTool(toolName) == "html_preview"
}

func visualKindFromPayload(payload visualTurnJSONPayload) (visual.Kind, string) {
	kind := strings.ToLower(strings.TrimSpace(payload.Kind))
	vk := strings.ToLower(strings.TrimSpace(payload.VisualKind))
	switch {
	case kind == visual.PayloadKindWidget || vk == string(visual.KindWidget):
		return visual.KindWidget, "show_visual"
	case kind == visual.PayloadKindHTML || vk == string(visual.KindHTML):
		return visual.KindHTML, "html_render"
	case kind == visual.PayloadKindImage || vk == string(visual.KindImage):
		return visual.KindImage, "show_image"
	default:
		return "", ""
	}
}

func visualKindFromTool(toolKey string) visual.Kind {
	switch toolKey {
	case "show_visual":
		return visual.KindWidget
	case "html_render":
		return visual.KindHTML
	case "show_image":
		return visual.KindImage
	default:
		return ""
	}
}

func payloadLooksLikeVisual(p visualTurnJSONPayload) bool {
	if vk, _ := visualKindFromPayload(p); vk != "" {
		return true
	}
	return p.FileURL != "" || p.ArtifactPath != "" || p.APIURL != "" || len(p.Spec) > 0
}

const maxCutVisualDepth = 4

// containsASCIIFold reports whether s contains the lowercase ASCII needle
// without allocating.
func containsASCIIFold(s, needle string) bool {
	n := len(needle)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := needle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != first && c != firstUpper {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			sc := s[i+j]
			if sc >= 'A' && sc <= 'Z' {
				sc += 'a' - 'A'
			}
			if sc != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// containsVisualToolMarker reports whether s mentions one of the canonical
// visual tool names.
func containsVisualToolMarker(s string) bool {
	return containsASCIIFold(s, "show_visual") ||
		containsASCIIFold(s, "html_render") ||
		containsASCIIFold(s, "show_image") ||
		containsASCIIFold(s, "html_preview")
}

// containsVisualPayloadMarker reports whether s contains any JSON object brace
// and at least one visual tool name or display payload kind marker required for
// a non-visual tool item to parse as a visual.
func containsVisualPayloadMarker(s string) bool {
	if strings.IndexByte(s, '{') < 0 {
		return false
	}
	return containsVisualToolMarker(s) ||
		containsASCIIFold(s, "widget_visual") ||
		containsASCIIFold(s, "html_visual") ||
		containsASCIIFold(s, "image_visual") ||
		containsASCIIFold(s, "visualkind") ||
		strings.Contains(s, `\u`)
}

func decodeVisualTurnJSONObject(raw []byte) (payload visualTurnJSONPayload, wrappedTool string, ok bool, validJSON bool) {
	var wrapped struct {
		Tool   string          `json:"tool"`
		Result json.RawMessage `json:"result"`
		// The hub's tool_call puts the start of a long result here.
		TruncatedResult string `json:"truncatedResult"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil {
		validJSON = true
		if strings.TrimSpace(wrapped.Tool) != "" || len(wrapped.Result) > 0 {
			wt := canonicalVisualTool(wrapped.Tool)
			if wt == "html_preview" {
				return visualTurnJSONPayload{}, wt, true, true
			}
			if wt != "" && len(wrapped.Result) == 0 && wrapped.TruncatedResult != "" {
				payload, _, _ := decodeCutVisual(wrapped.TruncatedResult, 0)
				return payload, wt, true, true
			}
			if len(wrapped.Result) > 0 {
				var inner visualTurnJSONPayload
				if err := json.Unmarshal(wrapped.Result, &inner); err == nil && (payloadLooksLikeVisual(inner) || wt != "") {
					return inner, wt, true, true
				}
			}
			if wt != "" {
				return visualTurnJSONPayload{}, wt, true, true
			}
		}
	}

	var out visualTurnJSONPayload
	if err := json.Unmarshal(raw, &out); err == nil {
		validJSON = true
		if payloadLooksLikeVisual(out) {
			return out, "", true, true
		}
	}
	return visualTurnJSONPayload{}, "", false, validJSON
}

func decodeVisualTurnJSON(raw string) (visualTurnJSONPayload, string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.IndexByte(s, '{') < 0 {
		return visualTurnJSONPayload{}, "", false
	}
	if out, wt, ok, valid := decodeVisualTurnJSONObject([]byte(s)); ok {
		return out, wt, true
	} else if valid {
		return visualTurnJSONPayload{}, "", false
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start && !(start == 0 && end == len(s)-1) {
			if out, wt, ok, valid := decodeVisualTurnJSONObject([]byte(s[start : end+1])); ok {
				return out, wt, true
			} else if valid {
				return visualTurnJSONPayload{}, "", false
			}
		}
		return decodeCutVisual(s[start:], 0)
	}
	return visualTurnJSONPayload{}, "", false
}

// decodeCutVisual reads a visual's answer that was cut off: the daemon keeps
// only the start of a tool's output. What came whole counts, above all the
// ID the hub has the visual under.
func decodeCutVisual(raw string, depth int) (payload visualTurnJSONPayload, wrappedTool string, ok bool) {
	if depth >= maxCutVisualDepth {
		return visualTurnJSONPayload{}, "", false
	}
	whole, lastKey, rest := wholeMembers(raw)
	var tool string
	if rawTool := whole["tool"]; len(rawTool) > 0 {
		_ = json.Unmarshal(rawTool, &tool)
	}
	wrappedTool = canonicalVisualTool(tool)
	inner := ""
	switch {
	case len(whole["result"]) > 0:
		inner = string(whole["result"])
	case len(whole["truncatedResult"]) > 0:
		_ = json.Unmarshal(whole["truncatedResult"], &inner)
	case lastKey == "result":
		inner = rest
	case lastKey == "truncatedResult":
		inner = cutString(rest)
	}
	if inner != "" {
		payload, _, ok = decodeCutVisual(inner, depth+1)
		return payload, wrappedTool, ok || wrappedTool != ""
	}
	if wrappedTool != "" {
		return payload, wrappedTool, true
	}
	if len(whole) == 0 {
		return visualTurnJSONPayload{}, "", false
	}
	members, err := json.Marshal(whole)
	if err != nil || json.Unmarshal(members, &payload) != nil || !payloadLooksLikeVisual(payload) {
		return visualTurnJSONPayload{}, "", false
	}
	return payload, "", true
}

// wholeMembers returns the members of a JSON object that came whole, and the
// name and the start of the one it was cut off in.
func wholeMembers(raw string) (whole map[string]json.RawMessage, lastKey, rest string) {
	whole = map[string]json.RawMessage{}
	dec := json.NewDecoder(strings.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return whole, "", ""
	}
	for dec.More() {
		t, err := dec.Token()
		key, isKey := t.(string)
		if err != nil || !isKey {
			return whole, "", ""
		}
		rest = strings.TrimLeft(raw[dec.InputOffset():], " \t\r\n:")
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return whole, key, rest
		}
		// A number at the very end may go on after the cut.
		if strings.TrimSpace(raw[dec.InputOffset():]) == "" {
			return whole, key, rest
		}
		whole[key] = value
	}
	return whole, "", ""
}

// cutString reads the start of a JSON string that was cut off.
func cutString(raw string) string {
	// An escape cut in two is at most six bytes long (\u0000), after the
	// daemon's own "...".
	raw = strings.TrimSuffix(raw, "...")
	for range 8 {
		var out string
		if json.Unmarshal([]byte(raw+`"`), &out) == nil {
			return out
		}
		if len(raw) < 2 {
			break
		}
		raw = raw[:len(raw)-1]
	}
	return ""
}

func extractVisualInputMeta(raw string) (title, desc, wrappedTool string) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return "", "", ""
	}
	var env struct {
		Tool        string          `json:"tool"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		Caption     string          `json:"caption"`
		Arguments   json.RawMessage `json:"arguments"`
		Args        json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return "", "", ""
	}
	wrappedTool = canonicalVisualTool(env.Tool)
	title = strings.TrimSpace(env.Title)
	desc = strings.TrimSpace(env.Description)
	if desc == "" {
		desc = strings.TrimSpace(env.Caption)
	}
	for _, nested := range []json.RawMessage{env.Arguments, env.Args} {
		if len(nested) == 0 {
			continue
		}
		var inner struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Caption     string `json:"caption"`
		}
		if err := json.Unmarshal(nested, &inner); err == nil {
			if title == "" {
				title = strings.TrimSpace(inner.Title)
			}
			if desc == "" {
				desc = strings.TrimSpace(inner.Description)
			}
			if desc == "" {
				desc = strings.TrimSpace(inner.Caption)
			}
		}
	}
	return title, desc, wrappedTool
}

func conciseVisualError(item protocol.TurnItem, liveOutput string) string {
	for _, cand := range []string{item.Error, liveOutput, item.OutputPreview} {
		trimmed := strings.TrimSpace(cand)
		if trimmed == "" {
			continue
		}
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			trimmed = strings.TrimSpace(trimmed[:nl])
		}
		if len(trimmed) > 200 {
			trimmed = trimmed[:197] + "..."
		}
		return trimmed
	}
	return "Visual failed to render"
}

// ParseVisualTurnItem parses a TurnItem emitted by show_visual, html_render
// (v1 or v2), or show_image — including provider-prefixed tool names and
// tool_call wrapper envelopes. Returns false for html_preview and unrelated items.
func ParseVisualTurnItem(item protocol.TurnItem, liveOutput string) (VisualTurnData, bool) {
	toolKey := canonicalVisualTool(item.ToolName)
	if toolKey == "html_preview" {
		return VisualTurnData{}, false
	}

	var inTitle, inDesc, inTool string
	parsedInput := false
	if toolKey == "" && (containsVisualToolMarker(item.InputSummary) ||
		(strings.Contains(item.InputSummary, `\u`) && strings.HasPrefix(strings.TrimSpace(item.InputSummary), "{"))) {
		inTitle, inDesc, inTool = extractVisualInputMeta(item.InputSummary)
		parsedInput = true
	}
	knownDisplayTool := toolKey != "" || (inTool != "" && inTool != "html_preview")

	var (
		payload     visualTurnJSONPayload
		wrappedTool string
		hasPayload  bool
	)
	for _, candidate := range []string{liveOutput, item.OutputPreview, string(item.Meta)} {
		if candidate == "" {
			continue
		}
		// Non-visual tools without a display tool in their input envelope can
		// only parse as a visual if the candidate carries a visual tool name
		// or explicit display payload kind marker.
		if !knownDisplayTool && !containsVisualPayloadMarker(candidate) {
			continue
		}
		if p, wt, ok := decodeVisualTurnJSON(candidate); ok {
			payload = p
			wrappedTool = wt
			hasPayload = true
			break
		}
	}
	if wrappedTool == "html_preview" {
		return VisualTurnData{}, false
	}

	if !knownDisplayTool && wrappedTool == "" && !hasPayload {
		return VisualTurnData{}, false
	}

	if !parsedInput {
		inTitle, inDesc, inTool = extractVisualInputMeta(item.InputSummary)
	}
	if inTool == "html_preview" && toolKey == "" && wrappedTool == "" {
		return VisualTurnData{}, false
	}

	if toolKey == "" {
		if wrappedTool != "" {
			toolKey = wrappedTool
		} else if inTool != "" && inTool != "html_preview" {
			toolKey = inTool
		}
	}

	visKind, payloadTool := visualKindFromPayload(payload)
	if toolKey == "" {
		toolKey = payloadTool
	}
	if visKind == "" && toolKey != "" {
		visKind = visualKindFromTool(toolKey)
	}

	if visKind == "" {
		return VisualTurnData{}, false
	}

	// Ensure non-display tool names without an explicit display payload kind do
	// not match accidentally just because they contain a generic fileUrl.
	if !IsDisplayVisualTool(item.ToolName) && wrappedTool == "" && inTool == "" {
		if _, pTool := visualKindFromPayload(payload); pTool == "" {
			return VisualTurnData{}, false
		}
	}

	version := payload.Version
	if version <= 0 {
		version = 1
	}

	title := strings.TrimSpace(payload.Title)
	if title == "" {
		title = inTitle
	}
	if title == "" {
		title = strings.TrimSpace(item.Title)
	}
	if title == "" || strings.EqualFold(title, item.ToolName) || canonicalVisualTool(title) != "" {
		switch visKind {
		case visual.KindHTML:
			title = "Interactive Visual"
		case visual.KindWidget:
			title = "Visual"
		case visual.KindImage:
			title = "Image"
		}
	}

	desc := strings.TrimSpace(payload.Description)
	if desc == "" {
		desc = strings.TrimSpace(payload.Caption)
	}
	if desc == "" {
		desc = inDesc
	}
	if desc == "" {
		if sum := strings.TrimSpace(item.InputSummary); sum != "" && !strings.HasPrefix(sum, "{") {
			desc = sum
		}
	}

	rawURL := strings.TrimSpace(payload.FileURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(payload.ArtifactPath)
	}
	fileURL := NormalizeVisualURL(rawURL)

	payloadKind := strings.TrimSpace(payload.Kind)
	if payloadKind == "" {
		switch visKind {
		case visual.KindWidget:
			payloadKind = visual.PayloadKindWidget
		case visual.KindHTML:
			payloadKind = visual.PayloadKindHTML
		case visual.KindImage:
			payloadKind = visual.PayloadKindImage
		}
	}

	var widgetSpec *visual.WidgetSpec
	if visKind == visual.KindWidget && hasPayload && len(payload.Spec) > 0 {
		if validated, err := visual.ValidateWidgetRaw(payload.Spec); err == nil {
			specCopy := validated
			widgetSpec = &specCopy
		}
	}

	failed := item.Phase == protocol.TurnPhaseFailed || strings.TrimSpace(item.Error) != ""
	errText := ""
	if failed {
		errText = conciseVisualError(item, liveOutput)
	}

	return VisualTurnData{
		ID:           strings.TrimSpace(payload.ID),
		Version:      version,
		VisualKind:   visKind,
		PayloadKind:  payloadKind,
		Title:        title,
		Description:  desc,
		FileURL:      fileURL,
		APIURL:       strings.TrimSpace(payload.APIURL),
		ArtifactPath: strings.TrimSpace(payload.ArtifactPath),
		Width:        payload.Width,
		Height:       payload.Height,
		Bytes:        payload.Bytes,
		ContentType:  strings.TrimSpace(payload.ContentType),
		Widget:       widgetSpec,
		Failed:       failed,
		ErrorText:    errText,
		ToolKey:      toolKey,
	}, true
}
