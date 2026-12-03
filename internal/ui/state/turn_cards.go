package state

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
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
// PanePreview / sysweb can load file://, http://, and https:// URLs cleanly.
func NormalizeVisualURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "file://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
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
	Title        string
	StatusLabel  string // "Completed" | "Failed" | "Needs you" | "Working"
	StatusKind   string // "completed" | "failed" | "needs_you" | "working"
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
	// Keep collapsed preview crisp on one line.
	singleLinePreview := strings.Join(strings.Fields(preview), " ")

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
		Preview:      singleLinePreview,
		FullBody:     fullBody,
		FromThreadID: fromThreadID,
		FromTitle:    fromTitle,
		Branch:       strings.TrimSpace(meta.Branch),
		Error:        errText,
	}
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
