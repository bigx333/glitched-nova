package browsermcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// InternalVisualPreviewTool is the internal-only bridge tool name used by
// nova mcp's html_preview to render an HTML snapshot inside the running Nova
// desktop app. It is intentionally omitted from nova-browser's public Tools.
const InternalVisualPreviewTool = "__nova_visual_preview"

// VisualPreviewRequest describes one off-screen HTML visual preview capture.
type VisualPreviewRequest struct {
	HTML       string `json:"html"`
	Width      int    `json:"width,omitempty"`
	Appearance string `json:"appearance,omitempty"`
	Title      string `json:"title,omitempty"`
}

// VisualPreviewResult holds rendered PNG bytes and layout/console metrics from
// the Nova desktop app's visual preview renderer.
type VisualPreviewResult struct {
	PNG             []byte   `json:"-"`
	Width           int      `json:"width,omitempty"`
	ContentHeight   int      `json:"contentHeight,omitempty"`
	CapturedHeight  int      `json:"capturedHeight,omitempty"`
	ConsoleMessages []string `json:"consoleMessages,omitempty"`
}

// CallVisualPreview dials the running Nova desktop app's peer-verified Unix
// socket (browser.sock + browser.token) to capture an HTML visual preview.
// Returns ErrNoApp when the desktop app socket is unavailable.
func CallVisualPreview(ctx context.Context, dataDir, threadID string, req VisualPreviewRequest) (*VisualPreviewResult, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, ErrNoApp
	}
	rawArgs, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal visual preview request: %w", err)
	}

	reply, err := DialWithThread(dataDir, strings.TrimSpace(threadID))(ctx, InternalVisualPreviewTool, rawArgs)
	if err != nil {
		return nil, err
	}

	var out VisualPreviewResult
	if trimmed := strings.TrimSpace(reply.Text); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
			return nil, fmt.Errorf("decode visual preview metadata: %w", err)
		}
	}
	out.PNG = reply.Image
	return &out, nil
}
