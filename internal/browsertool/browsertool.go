// Package browsertool has what a call of an agent's browser tool takes and
// answers with. It is apart from browsermcp, which carries the calls, so that
// the browser pane can be in the phone app without the daemon's code.
package browsertool

import (
	"context"
	"encoding/json"
	"errors"
)

// Reply is what a tool call answers with: Text, optionally accompanied by
// a PNG Image (encoded as an MCP image content block).
type Reply struct {
	Text     string `json:"text,omitempty"`
	Image    []byte `json:"image,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Text constructs a plain-text Reply.
func Text(s string) Reply { return Reply{Text: s} }

type threadKey struct{}

// WithThread attaches the calling agent's Nova thread id to ctx.
func WithThread(ctx context.Context, thread string) context.Context {
	return context.WithValue(ctx, threadKey{}, thread)
}

// ThreadFromContext returns the calling thread id from ctx, or "" if unset.
func ThreadFromContext(ctx context.Context) string {
	v, _ := ctx.Value(threadKey{}).(string)
	return v
}

// Call runs a tool: it answers the agent with a Reply, or says why the
// tool failed.
type Call func(ctx context.Context, tool string, args json.RawMessage) (Reply, error)

// ErrNoApp is why a tool fails while the app isn't open.
var ErrNoApp = errors.New("The Nova app isn't open on this machine, so its browser can't be reached. Ask the user to open Nova, then try again.")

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
