package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"glitched-nova/internal/protocol"
)

// maxLinkedThreadContext caps how many linked threads one message describes.
const maxLinkedThreadContext = 10

// appendLinkedThreadContext returns text with a <linked_threads> block that
// tells the agent which other threads text links to and how to read them.
// Self-links and unknown threads are left out. The block goes only to the
// provider; stored messages keep the text the user sent.
func (e *Engine) appendLinkedThreadContext(ctx context.Context, currentThreadID, text string) string {
	var lines []string
	for _, id := range protocol.ExtractThreadLinkIDs(text) {
		if id == currentThreadID {
			continue
		}
		if len(lines) == maxLinkedThreadContext {
			break
		}
		th, err := e.store.GetThread(ctx, id)
		if err != nil || th.ID == currentThreadID {
			continue
		}
		fields := []string{"thread_id: " + th.ID}
		if th.Code != "" {
			fields = append(fields, "code: "+th.Code)
		}
		fields = append(fields,
			fmt.Sprintf("title: %q", strings.Join(strings.Fields(th.Title), " ")),
			"kind: "+string(th.Kind),
			"status: "+string(th.Status),
		)
		if th.ProjectID != "" {
			if pr, err := e.store.GetProject(ctx, th.ProjectID); err == nil && pr.Name != "" {
				fields = append(fields, fmt.Sprintf("project: %q", pr.Name))
			}
		}
		if th.Branch != "" {
			fields = append(fields, "branch: "+th.Branch)
		}
		lines = append(lines, "- "+strings.Join(fields, " | "))
	}
	if len(lines) == 0 {
		return text
	}
	block := "<linked_threads>\n" +
		"The user linked these Glitched Nova threads. Read one with `thread_get` (`thread_id`, `include_messages: true`), and use `thread_read_item` for truncated items.\n" +
		strings.Join(lines, "\n") + "\n</linked_threads>"
	if strings.TrimSpace(text) == "" {
		return block
	}
	return text + "\n\n" + block
}
