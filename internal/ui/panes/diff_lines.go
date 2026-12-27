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

// fileLineRange is a run of file lines, 0-based and inclusive.
type fileLineRange struct{ start, end int }

// fileRanges is the file lines a selection in path's diff view covers, one
// range per hunk it touches, or the view lines when they map to none.
func (ds *diffsPaneState) fileRanges(path string, r editor.DiffLineRange) []fileLineRange {
	return spanRanges(ds.selectionSpans(path, r), r)
}

func spanRanges(spans []diffLineSpan, r editor.DiffLineRange) []fileLineRange {
	if len(spans) == 0 {
		start, end := normalizeDiffRange(r.Start, r.End)
		return []fileLineRange{{start, end}}
	}
	out := make([]fileLineRange, len(spans))
	for i, s := range spans {
		out[i] = fileLineRange{s.start, s.end}
	}
	return out
}

// formatLineRanges writes ranges 1-based, as "10-12, 200-201".
func formatLineRanges(ranges []fileLineRange) string {
	parts := make([]string, len(ranges))
	for i, r := range ranges {
		start, end := normalizeDiffRange(r.start, r.end)
		parts[i] = fmt.Sprint(start + 1)
		if end > start {
			parts[i] += fmt.Sprintf("-%d", end+1)
		}
	}
	return strings.Join(parts, ", ")
}

// headerCommentRange is where the file header's Comment button starts a
// comment: the first line of the new side, or of the old side when the new
// side has none (a deleted file).
func (ds *diffsPaneState) headerCommentRange(path string) editor.DiffLineRange {
	r := editor.DiffLineRange{Side: editor.DiffNew}
	if len(ds.selectionSpans(path, r)) == 0 {
		if old := (editor.DiffLineRange{Side: editor.DiffOld}); len(ds.selectionSpans(path, old)) > 0 {
			return old
		}
	}
	return r
}

// viewLineOf is the line of path's diff view that shows a line of the file on
// one side, or the first when the view doesn't have it.
func (ds *diffsPaneState) viewLineOf(path string, side editor.DiffSide, fileLine int) int {
	fp := ds.filePatches[path]
	if fp == nil {
		return fileLine // The view holds the whole files.
	}
	old := side == editor.DiffOld
	view := 0
	for _, h := range fp.Hunks {
		file := max(0, h.NewStart-1)
		if old {
			file = max(0, h.OldStart-1)
		}
		for _, l := range h.Lines {
			if l == "" || l[0] == '\\' || (old && l[0] == '+') || (!old && l[0] == '-') {
				continue
			}
			if file == fileLine {
				return view
			}
			view++
			file++
		}
	}
	return 0
}
