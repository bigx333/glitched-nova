package provider

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"glitched-nova/internal/textdiff"
)

// FileEdit is what a permission request wants to change in a file.
type FileEdit struct {
	Path    string
	OldPath string // Set if the file moves.
	Status  string // As protocol.DiffFile has it.
	Spans   []textdiff.Span
	// Note tells the user what the lines leave out.
	Note string
}

// maxComparedFile is the size of a file up to which an edit is compared with it.
const maxComparedFile = 1 << 20

// readForCompare returns the text of a file. missing says that there is none, and
// why what stands in the way of comparing with it.
func readForCompare(path string) (text string, missing bool, why string) {
	fi, err := os.Stat(path)
	switch {
	case os.IsNotExist(err):
		return "", true, ""
	case err != nil || !fi.Mode().IsRegular():
		return "", false, "can't be read"
	case fi.Size() > maxComparedFile:
		return "", false, "is too large"
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false, "can't be read"
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxComparedFile+1))
	switch {
	case err != nil:
		return "", false, "can't be read"
	case len(raw) > maxComparedFile:
		return "", false, "is too large"
	case !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0):
		return "", false, "isn't text"
	}
	return string(raw), false, ""
}

// newLineEnds says that a file gets other line ends, which the comparison ignores.
func newLineEnds(was, now string) string {
	mixed := func(s string) bool {
		n := strings.Count(s, "\r\n")
		return n > 0 && n < strings.Count(s, "\n")
	}
	switch crlf := strings.Contains(was, "\r\n"); {
	case was != now && (mixed(was) || mixed(now)):
		return "This has both CRLF and LF line ends. Changes of them aren't shown."
	case !strings.Contains(was, "\n") || !strings.Contains(now, "\n") || crlf == strings.Contains(now, "\r\n"):
		return ""
	case crlf:
		return "This also changes the line ends of the whole file from CRLF to LF."
	default:
		return "This also changes the line ends of the file from LF to CRLF."
	}
}

// unixLines has the line ends that Claude compares with.
func unixLines(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// claudeFileEdits returns what one of Claude's tools for files would change, read
// from the file as it is now.
func claudeFileEdits(tool string, input map[string]any, cwd string) []FileEdit {
	type replace struct {
		old, new string
		all      bool
	}
	replaceOf := func(m map[string]any) replace {
		all, _ := m["replace_all"].(bool)
		return replace{unixLines(asString(m["old_string"])), unixLines(asString(m["new_string"])), all}
	}
	path := asString(input["file_path"])
	var replaces []replace
	switch tool {
	case "Edit":
		replaces = []replace{replaceOf(input)}
	case "MultiEdit":
		edits, _ := input["edits"].([]any)
		for _, e := range edits {
			if m, ok := e.(map[string]any); ok {
				replaces = append(replaces, replaceOf(m))
			}
		}
	case "Write":
	case "NotebookEdit":
		e := FileEdit{Path: asString(input["notebook_path"]), Status: "modified", Note: "This is the new text of a cell. The one it replaces isn't shown."}
		switch asString(input["edit_mode"]) {
		case "insert":
			e.Note = "This is a new cell. Its place isn't shown."
		case "delete":
			e.Note = "This deletes a cell, which isn't shown."
		default:
		}
		if e.Path == "" {
			return nil
		}
		if id := asString(input["cell_id"]); id != "" {
			e.Note += " Cell: " + id + "."
		}
		if src := asString(input["new_source"]); src != "" {
			e.Spans = []textdiff.Span{{OldLine: 1, NewLine: 1, New: src}}
		}
		return []FileEdit{e}
	default:
		return nil
	}
	if path == "" || tool == "MultiEdit" && len(replaces) == 0 {
		return nil
	}
	file := path
	if !filepath.IsAbs(file) {
		file = filepath.Join(cwd, file)
	}
	was, missing, why := readForCompare(file)
	e := FileEdit{Path: path, Status: "modified"}
	if missing {
		e.Status = "added"
	}

	if tool == "Write" {
		if why != "" {
			e.Note = replacesUnseen(why)
		} else {
			e.Note = newLineEnds(was, asString(input["content"]))
		}
		e.Spans = []textdiff.Span{{OldLine: 1, NewLine: 1, Old: unixLines(was), New: unixLines(asString(input["content"]))}}
		return []FileEdit{e}
	}

	was = unixLines(was)
	now := was
	for _, r := range replaces {
		found := strings.Count(now, r.old)
		switch {
		case why != "":
		case r.old == "" && now == "":
			now = r.new
		case r.old == "" || found == 0:
			why = "doesn't have the text to replace"
		case found > 1 && !r.all:
			why = "has the text to replace more than once"
		case len(now)+found*(len(r.new)-len(r.old)) > maxComparedFile:
			why = "becomes too large"
		case r.all:
			now = strings.ReplaceAll(now, r.old, r.new)
		default:
			now = strings.Replace(now, r.old, r.new, 1)
		}
	}
	if why == "" {
		e.Spans = []textdiff.Span{{OldLine: 1, NewLine: 1, Old: was, New: now}}
		return []FileEdit{e}
	}
	e.Status = "modified"
	e.Note = onlyGiven(why)
	for _, r := range replaces {
		if r.all {
			e.Note += " It replaces the text everywhere in the file."
			break
		}
	}
	for _, r := range replaces {
		e.Spans = append(e.Spans, textdiff.Span{OldLine: 1, NewLine: 1, Old: r.old, New: r.new})
	}
	return []FileEdit{e}
}

var codexHunk = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// codexFileEdit is a change as Codex describes it: diff is the content of a file
// that is added or deleted, and the hunks of one that is updated.
func codexFileEdit(path, kind, movePath, diff string) FileEdit {
	e := FileEdit{Path: path, Status: "modified"}
	switch kind {
	case "add":
		e.Status, e.Spans = "added", []textdiff.Span{{OldLine: 1, NewLine: 1, New: diff}}
		return e
	case "delete":
		e.Status, e.Spans = "deleted", []textdiff.Span{{OldLine: 1, NewLine: 1, Old: diff}}
		return e
	}
	if movePath != "" && movePath != path {
		e.Path, e.OldPath, e.Status = movePath, path, "renamed"
	}
	var last byte
	unread := false
	for _, l := range strings.SplitAfter(diff, "\n") {
		if m := codexHunk.FindStringSubmatch(l); m != nil {
			from, _ := strconv.Atoi(m[1])
			to, _ := strconv.Atoi(m[2])
			e.Spans = append(e.Spans, textdiff.Span{OldLine: max(from, 1), NewLine: max(to, 1)})
			last = 0
			continue
		}
		if l == "" || len(e.Spans) == 0 {
			unread = unread || strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "--- ") && !strings.HasPrefix(l, "+++ ")
			continue
		}
		s := &e.Spans[len(e.Spans)-1]
		switch l[0] {
		case '-':
			s.Old += l[1:]
		case '+':
			s.New += l[1:]
		case ' ':
			s.Old, s.New = s.Old+l[1:], s.New+l[1:]
		case '\n':
			s.Old, s.New = s.Old+l, s.New+l
		case '\\': // The line before has no line feed.
			if last != '+' {
				s.Old = strings.TrimSuffix(s.Old, "\n")
			}
			if last != '-' {
				s.New = strings.TrimSuffix(s.New, "\n")
			}
		default:
			unread = true
		}
		last = l[0]
	}
	if unread {
		e.Note = "Nova can't read all of what the agent says about this change."
	}
	return e
}

func codexItemEdits(changes []codexChange) []FileEdit {
	var out []FileEdit
	for _, c := range changes {
		if c.Path != "" {
			out = append(out, codexFileEdit(c.Path, string(c.Kind.Type), c.Kind.MovePath, c.Diff))
		}
	}
	return out
}

// codexPatchEdits reads the changes of an applyPatchApproval, by path.
func codexPatchEdits(changes map[string]any) []FileEdit {
	var out []FileEdit
	for path, c := range changes {
		m, _ := c.(map[string]any)
		kind := asString(m["type"])
		diff := asString(m["unified_diff"])
		if kind != "update" {
			diff = asString(m["content"])
		}
		if kind != "" {
			out = append(out, codexFileEdit(path, kind, asString(m["move_path"]), diff))
		}
	}
	slices.SortFunc(out, func(a, b FileEdit) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// acpFileEdits reads the diffs in the content of an ACP tool call. Their texts can
// be whole files or only the parts that change: ACP doesn't say.
func acpFileEdits(content json.RawMessage, cwd string) []FileEdit {
	var items []json.RawMessage
	_ = json.Unmarshal(content, &items)
	var out []FileEdit
	for _, raw := range items {
		var c struct {
			Type    string  `json:"type"`
			Path    string  `json:"path"`
			OldText *string `json:"oldText"` // Without one the file is new.
			NewText string  `json:"newText"`
		}
		if json.Unmarshal(raw, &c) != nil || c.Type != "diff" || c.Path == "" {
			continue
		}
		file := c.Path
		if !filepath.IsAbs(file) {
			file = filepath.Join(cwd, file)
		}
		was, missing, why := readForCompare(file)
		e := FileEdit{Path: c.Path, Status: "modified"}
		span := textdiff.Span{OldLine: 1, NewLine: 1, Old: unixLines(was), New: unixLines(c.NewText)}
		switch {
		case missing:
			e.Status = "added"
			if c.OldText != nil {
				span.Old = unixLines(*c.OldText)
			}
		case c.OldText == nil && why != "":
			e.Note = replacesUnseen(why)
		case c.OldText == nil:
			e.Note = newLineEnds(was, c.NewText)
		default:
			old, was := unixLines(*c.OldText), unixLines(was)
			if why == "" && strings.Count(was, old) != 1 {
				why = "doesn't have the text to replace, or has it more than once"
			}
			if why != "" {
				span.Old, e.Note = old, onlyGiven(why)
			} else {
				span.New = strings.Replace(was, old, span.New, 1)
			}
		}
		e.Spans = []textdiff.Span{span}
		out = append(out, e)
	}
	return out
}

func replacesUnseen(why string) string {
	return "This replaces the whole file. What it has now isn't shown: the file " + why + "."
}

func onlyGiven(why string) string {
	return "This is only the text that the agent gave, without its place: the file " + why + "."
}
