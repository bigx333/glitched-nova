package browsermcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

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
