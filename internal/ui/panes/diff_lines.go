package panes

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui/editor"
)

// diffLineSpan is a run of consecutive file lines (0-based, inclusive) picked
// in a diff view, with their text.
type diffLineSpan struct {
	start, end int
	lines      []string
}

// diffSelectionSpans maps view lines start..end of one side of a diff view to
// the file lines they show, split where the view skips lines between hunks.
//
// fp is the patch the view was made from with SetPatch: the view then holds
// only the hunks, one after another, so a view line is not a file line. A nil
// fp means the view holds the whole files, from buf.
func diffSelectionSpans(fp *editor.FilePatch, buf *editor.Buffer, old bool, start, end int) []diffLineSpan {
	start, end = normalizeDiffRange(start, end)
	if fp == nil {
		return wholeFileSpans(buf, start, end)
	}
	var spans []diffLineSpan
	view := 0
	for _, h := range fp.Hunks {
		file := max(0, h.NewStart-1)
		if old {
			file = max(0, h.OldStart-1)
		}
		cur := -1 // index in spans of this hunk's span, once started
		for _, l := range h.Lines {
			if l == "" || l[0] == '\\' || (old && l[0] == '+') || (!old && l[0] == '-') {
				continue
			}
			if view >= start && view <= end {
				text := strings.TrimSuffix(l[1:], "\r")
				if cur < 0 {
					spans = append(spans, diffLineSpan{start: file, end: file})
					cur = len(spans) - 1
				}
				spans[cur].end = file
				spans[cur].lines = append(spans[cur].lines, text)
			}
			view++
			file++
		}
	}
	return spans
}

func wholeFileSpans(buf *editor.Buffer, start, end int) []diffLineSpan {
	if buf == nil {
		return nil
	}
	// A text's final newline leaves an empty last line the diff does not show.
	last := buf.LineCount() - 1
	if last >= 0 && buf.Line(last) == "" {
		last--
	}
	end = min(end, last)
	if start > end {
		return nil
	}
	span := diffLineSpan{start: start, end: end}
	for i := start; i <= end; i++ {
		span.lines = append(span.lines, strings.TrimRight(buf.Line(i), "\r\n"))
	}
	return []diffLineSpan{span}
}

// diffSelectionQuote is the "Add to chat" text for spans of path: each span's
// "path:Lstart-Lend" and its lines in a code fence. It is "" with no spans.
func diffSelectionQuote(path string, spans []diffLineSpan) string {
	blocks := make([]string, 0, len(spans))
	for _, s := range spans {
		ref := fmt.Sprintf("%s:L%d", path, s.start+1)
		if s.end > s.start {
			ref += fmt.Sprintf("-L%d", s.end+1)
		}
		fence := codeFence(s.lines)
		blocks = append(blocks, ref+"\n"+fence+"\n"+strings.Join(s.lines, "\n")+"\n"+fence)
	}
	return strings.Join(blocks, "\n\n")
}

// codeFence is a backtick fence longer than any backtick run in lines.
func codeFence(lines []string) string {
	longest := 0
	for _, line := range lines {
		run := 0
		for _, r := range line {
			if r != '`' {
				run = 0
				continue
			}
			run++
			longest = max(longest, run)
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

// selectionSpans maps a selection in path's diff view to file lines.
func (ds *diffsPaneState) selectionSpans(path string, r editor.DiffLineRange) []diffLineSpan {
	diffSt := ds.fileDiffs[path]
	if diffSt == nil {
		return nil
	}
	old := r.Side == editor.DiffOld
	buf := diffSt.New
	if old {
		buf = diffSt.Old
	}
	return diffSelectionSpans(ds.filePatches[path], buf, old, r.Start, r.End)
}

// fileRange is the first and last file line (0-based) a selection in path's
// diff view covers, or the view lines when they map to none.
func (ds *diffsPaneState) fileRange(path string, r editor.DiffLineRange) (int, int) {
	spans := ds.selectionSpans(path, r)
	if len(spans) == 0 {
		return normalizeDiffRange(r.Start, r.End)
	}
	return spans[0].start, spans[len(spans)-1].end
}
