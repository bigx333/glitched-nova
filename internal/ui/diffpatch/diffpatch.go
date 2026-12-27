// Package diffpatch reads patches for the diff viewer.
package diffpatch

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/egoist/mygo/ui/editor"
)

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@(.*)$`)

// Parse is editor.ParsePatch, and also reads a patch that was cut off, as the
// hub does with very long ones: its hunks then have the lines that came.
func Parse(patch string) ([]editor.FilePatch, error) {
	files, err := editor.ParsePatch(patch)
	if err == nil && len(files) > 0 {
		return files, nil
	}
	mended := mend(patch)
	if mended == patch {
		return files, err
	}
	return editor.ParsePatch(mended)
}

// mend has the headers of a patch's hunks count the lines that are there.
func mend(patch string) string {
	lines := strings.Split(strings.TrimSuffix(patch, "\n"), "\n")
	out := make([]string, 0, len(lines))
	header, olds, news := -1, 0, 0
	finish := func() {
		if header < 0 {
			return
		}
		if m := hunkHeader.FindStringSubmatch(out[header]); olds+news > 0 {
			out[header] = fmt.Sprintf("@@ -%s,%d +%s,%d @@%s", m[1], olds, m[2], news, m[3])
		} else {
			out = out[:header]
		}
		header, olds, news = -1, 0, 0
	}
	for _, l := range lines {
		switch {
		case hunkHeader.MatchString(l):
			finish()
			header = len(out)
		case header < 0:
		case strings.HasPrefix(l, "@@"), strings.HasPrefix(l, "diff --git "):
			finish()
			if strings.HasPrefix(l, "@@") {
				continue // a header that was cut off itself
			}
		case strings.HasPrefix(l, "+"):
			news++
		case strings.HasPrefix(l, "-"):
			olds++
		case strings.HasPrefix(l, `\`):
		default:
			if l == "" {
				l = " "
			}
			olds, news = olds+1, news+1
		}
		out = append(out, l)
	}
	finish()
	return strings.Join(out, "\n") + "\n"
}
