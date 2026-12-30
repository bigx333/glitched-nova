package panes

import (
	"reflect"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

// Two hunks far from the top of the file; the first ends in a blank line.
const quotePatch = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -100,3 +100,4 @@ func f() {
 ctx
-old
+new1
+new2

@@ -200,2 +201,2 @@ func g() {
 keep
-gone
+here
`

func parseQuotePatch(t *testing.T) *editor.FilePatch {
	t.Helper()
	fps, err := editor.ParsePatch(quotePatch)
	if err != nil || len(fps) != 1 {
		t.Fatalf("ParsePatch: %v (%d files)", err, len(fps))
	}
	return &fps[0]
}

func TestDiffSelectionSpansPatchMode(t *testing.T) {
	fp := parseQuotePatch(t)
	// View lines, new side: 0 ctx(100) 1 new1(101) 2 new2(102) 3 ""(103) 4 keep(201) 5 here(202)
	// View lines, old side: 0 ctx(100) 1 old(101) 2 ""(102) 3 keep(200) 4 gone(201)
	cases := []struct {
		name       string
		old        bool
		start, end int
		want       []diffLineSpan
	}{
		{"new first line", false, 0, 0, []diffLineSpan{{99, 99, []string{"ctx"}}}},
		{"new range", false, 1, 2, []diffLineSpan{{100, 101, []string{"new1", "new2"}}}},
		{"blank last hunk line", false, 3, 3, []diffLineSpan{{102, 102, []string{""}}}},
		{"across hunks", false, 2, 5, []diffLineSpan{
			{101, 102, []string{"new2", ""}},
			{200, 201, []string{"keep", "here"}},
		}},
		{"old side", true, 1, 4, []diffLineSpan{
			{100, 101, []string{"old", ""}},
			{199, 200, []string{"keep", "gone"}},
		}},
		{"reversed", false, 5, 4, []diffLineSpan{{200, 201, []string{"keep", "here"}}}},
		{"past end", false, 9, 12, nil},
	}
	for _, tc := range cases {
		got := diffSelectionSpans(fp, nil, tc.old, tc.start, tc.end)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestDiffSelectionSpansWholeFile(t *testing.T) {
	buf := editor.NewBuffer("one\ntwo\nthree\n")
	cases := []struct {
		name       string
		buf        *editor.Buffer
		start, end int
		want       []diffLineSpan
	}{
		{"range", buf, 0, 1, []diffLineSpan{{0, 1, []string{"one", "two"}}}},
		{"clamped past final newline", buf, 2, 9, []diffLineSpan{{2, 2, []string{"three"}}}},
		{"past end", buf, 7, 9, nil},
		{"empty", editor.NewBuffer(""), 0, 0, nil},
		{"nil", nil, 0, 0, nil},
	}
	for _, tc := range cases {
		got := diffSelectionSpans(nil, tc.buf, false, tc.start, tc.end)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestDiffSelectionQuote(t *testing.T) {
	if got := diffSelectionQuote("a.go", nil); got != "" {
		t.Fatalf("no spans: got %q", got)
	}
	got := diffSelectionQuote("a.go", []diffLineSpan{
		{101, 102, []string{"new2", ""}},
		{200, 200, []string{"keep"}},
	})
	want := "a.go:L102-L103\n```\nnew2\n\n```\n\na.go:L201\n```\nkeep\n```"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDiffSelectionQuoteLongerFenceForBackticks(t *testing.T) {
	got := diffSelectionQuote("a.md", []diffLineSpan{{0, 2, []string{"```go", "x()", "```"}}})
	want := "a.md:L1-L3\n````\n```go\nx()\n```\n````"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDiffsPaneFileRangeUsesPatchLines(t *testing.T) {
	fp := parseQuotePatch(t)
	diffSt := &editor.DiffState{}
	diffSt.SetPatch(*fp)
	ds := &diffsPaneState{DiffReview: &DiffReview{
		fileDiffs:   map[string]*editor.DiffState{"a.go": diffSt},
		filePatches: map[string]*editor.FilePatch{"a.go": fp},
	}}

	// The spans index the same view lines as the buffers SetPatch builds.
	for _, side := range []struct {
		old bool
		buf *editor.Buffer
	}{{false, diffSt.New}, {true, diffSt.Old}} {
		var viewText []string
		for _, sp := range diffSelectionSpans(fp, nil, side.old, 0, 1<<20) {
			viewText = append(viewText, sp.lines...)
		}
		var bufText []string
		for i := range side.buf.LineCount() {
			bufText = append(bufText, side.buf.Line(i))
		}
		if !reflect.DeepEqual(viewText, bufText) {
			t.Fatalf("old=%v: span lines %q != view buffer lines %q", side.old, viewText, bufText)
		}
	}

	item := diffCommentItem{Path: "a.go", FileLines: ds.fileRanges("a.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 0, End: 2})}
	if got := item.lineRef(); got != "a.go:100-102" {
		t.Fatalf("lineRef = %q, want a.go:100-102", got)
	}
	if got := item.lineBadge(); got != "L100-102" {
		t.Fatalf("lineBadge = %q, want L100-102", got)
	}

	// A selection across hunks lists each hunk's lines, not one range.
	item = diffCommentItem{Path: "a.go", FileLines: ds.fileRanges("a.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 2, End: 5})}
	if got := item.lineRef(); got != "a.go:102-103, 201-202" {
		t.Fatalf("cross-hunk lineRef = %q, want a.go:102-103, 201-202", got)
	}
	if got := item.lineBadge(); got != "L102-103, 201-202" {
		t.Fatalf("cross-hunk lineBadge = %q", got)
	}
	// Past the view's lines, the view lines stand in.
	item = diffCommentItem{Path: "a.go", FileLines: ds.fileRanges("a.go", editor.DiffLineRange{Side: editor.DiffNew, Start: 40, End: 41})}
	if got := item.lineRef(); got != "a.go:41-42" {
		t.Fatalf("fallback lineRef = %q", got)
	}

	quote := diffSelectionQuote("a.go", ds.selectionSpans("a.go", editor.DiffLineRange{Side: editor.DiffOld, Start: 4, End: 4}))
	if quote != "a.go:L201\n```\ngone\n```" {
		t.Fatalf("old-side quote = %q", quote)
	}
}

func TestCompareDiffCommentsSortsByFileLine(t *testing.T) {
	// View order (StartLine) disagrees with file order, as across hunks.
	items := []diffCommentItem{
		{ID: "late", Side: editor.DiffNew, StartLine: 1, FileLines: []fileLineRange{{200, 201}}},
		{ID: "new-early", Side: editor.DiffNew, StartLine: 9, FileLines: []fileLineRange{{10, 10}}},
		{ID: "old-early", Side: editor.DiffOld, StartLine: 8, FileLines: []fileLineRange{{10, 10}}},
		{ID: "span", Side: editor.DiffNew, StartLine: 0, FileLines: []fileLineRange{{10, 12}, {200, 200}}},
		{ID: "new-early-2", Side: editor.DiffNew, StartLine: 3, FileLines: []fileLineRange{{10, 10}}},
	}
	slices.SortStableFunc(items, compareDiffComments)
	var got []string
	for _, it := range items {
		got = append(got, it.ID)
	}
	want := []string{"old-early", "new-early", "new-early-2", "span", "late"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %q, want %q", got, want)
	}
}

const deletedFilePatch = `diff --git a/gone.go b/gone.go
deleted file mode 100644
--- a/gone.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package gone
-var x = 1
`

func TestHeaderCommentRangeUsesOldSideForDeletedFile(t *testing.T) {
	m := NewManager()
	defer m.Close()
	if err := m.SetDiffPatch("t1", "tab-diffs", quotePatch+deletedFilePatch); err != nil {
		t.Fatalf("SetDiffPatch: %v", err)
	}
	ds := m.diffsStateFor(paneKey("t1", "tab-diffs"))
	if r := ds.headerCommentRange("gone.go"); r.Side != editor.DiffOld {
		t.Fatalf("deleted file: side = %v, want old", r.Side)
	}
	if r := ds.headerCommentRange("a.go"); r.Side != editor.DiffNew {
		t.Fatalf("modified file: side = %v, want new", r.Side)
	}
	quote := diffSelectionQuote("gone.go", ds.selectionSpans("gone.go", ds.headerCommentRange("gone.go")))
	if quote != "gone.go:L1\n```\npackage gone\n```" {
		t.Fatalf("deleted file quote = %q", quote)
	}
}
