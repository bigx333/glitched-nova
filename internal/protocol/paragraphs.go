package protocol

import "strings"

// ParagraphGap returns the newlines missing between two blocks of text for
// next to start a paragraph of its own after before. Newlines that either
// block already has there count, so blocks that are apart stay as they are.
func ParagraphGap(before, next string) string {
	end := strings.TrimRight(before, " \t\r\n")
	start := strings.TrimLeft(next, "\r\n")
	if end == "" || start == "" {
		return ""
	}
	have := strings.Count(before[len(end):], "\n") + strings.Count(next[:len(next)-len(start)], "\n")
	return strings.Repeat("\n", max(0, 2-have))
}
