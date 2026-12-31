package orchestrator

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/redact"
	"glitched-nova/internal/textdiff"
)

// maxRequestedPatch is how much of the patches of one request the card gets.
const maxRequestedPatch = 256 << 10

// requestedFiles compares the files of a permission request for its card, without
// the secrets in vals.
func requestedFiles(edits []provider.FileEdit, vals map[string]string) []protocol.RequestedFile {
	hide := hideInParts(vals)
	var out []protocol.RequestedFile
	room := maxRequestedPatch
	for _, e := range edits {
		hidden := false
		spans := make([]textdiff.Span, 0, len(e.Spans))
		for _, s := range e.Spans {
			// Before the comparison, which breaks a secret of several lines up.
			old, new := hide(s.Old), hide(s.New)
			hidden = hidden || old != s.Old || new != s.New
			s.Old, s.New = old, new
			spans = append(spans, s)
		}
		f := protocol.RequestedFile{DiffFile: protocol.DiffFile{Path: e.Path, OldPath: e.OldPath, Status: e.Status}, Note: e.Note, Partial: hidden || e.Note != ""}
		f.Patch, f.Additions, f.Deletions = textdiff.Hunks(spans)
		if hidden {
			f.Note = strings.TrimSpace(f.Note + " Secrets are hidden by their names, so a change of a secret itself may not show.")
		} else if f.Patch == "" && f.Note == "" && f.Status == "modified" {
			f.Note = "The text of the file stays the same."
		}
		if len(f.Patch) > room {
			f.Patch, f.Truncated = cutPatch(f.Patch, room), true
		}
		room -= len(f.Patch)
		out = append(out, f)
	}
	return out
}

// hideInParts is redact.Text for text that can have only some lines of a
// secret, with other line ends than the secret has: a hunk begins and ends anywhere.
// Each line of a secret stays a line, so those after it keep their numbers.
func hideInParts(vals map[string]string) func(string) string {
	type part struct{ text, mask string }
	var parts []part
	for name, v := range vals {
		v = strings.Trim(strings.ReplaceAll(v, "\r\n", "\n"), "\n")
		if len(v) < redact.MinLength {
			continue
		}
		lines := strings.Split(v, "\n")
		masks := slices.Clone(lines)
		for i, l := range lines {
			if strings.TrimSpace(l) != "" {
				masks[i] = "[" + name + "]"
			}
			if l = strings.TrimSpace(l); len(l) >= redact.MinLength {
				parts = append(parts, part{l, "[" + name + "]"})
			}
		}
		for _, end := range []string{"\n", "\r\n"} {
			parts = append(parts, part{strings.Join(lines, end), strings.Join(masks, end)})
		}
	}
	// The first that fits counts: the longest.
	slices.SortFunc(parts, func(a, b part) int {
		return cmp.Or(cmp.Compare(len(b.text), len(a.text)), strings.Compare(a.text, b.text), strings.Compare(a.mask, b.mask))
	})
	pairs := make([]string, 0, 2*len(parts))
	for _, p := range parts {
		pairs = append(pairs, p.text, p.mask)
	}
	return strings.NewReplacer(pairs...).Replace
}

// cutPatch cuts patch to n bytes, after a line if there is one.
func cutPatch(patch string, n int) string {
	patch = patch[:n]
	if i := strings.LastIndexByte(patch, '\n'); i > 0 && strings.Count(patch[:i], "\n") > 0 {
		return patch[:i+1]
	}
	for len(patch) > 0 && !utf8.ValidString(patch[max(0, len(patch)-utf8.UTFMax):]) {
		patch = patch[:len(patch)-1]
	}
	return patch
}
