package visual

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// PrepareHTMLOptions controls local asset resolution when normalizing HTML visuals.
type PrepareHTMLOptions struct {
	AllowedRoots []string
	StrictImages bool
}

// PreparedHTML is the normalized, self-contained HTML artifact produced by PrepareHTML.
type PreparedHTML struct {
	HTML          string
	Bytes         int
	Warnings      []string
	MissingImages []string
	InlinedImages int
}

var forbiddenViewportUnits = map[string]struct{}{
	"vh":   {},
	"svh":  {},
	"lvh":  {},
	"dvh":  {},
	"vb":   {},
	"vmax": {},
}

// PrepareHTML validates and normalizes an HTML visual: rejects viewport-height
// CSS units, inlines verified local images as data URIs, warns on external scripts,
// and ensures a full HTML document shell.
func PrepareHTML(raw string, opts PrepareHTMLOptions) (PreparedHTML, error) {
	if strings.TrimSpace(raw) == "" {
		return PreparedHTML{}, fmt.Errorf("html content is empty")
	}
	if len(raw) > MaxHTMLBytes {
		return PreparedHTML{}, fmt.Errorf("html content size %d bytes exceeds limit of %d bytes", len(raw), MaxHTMLBytes)
	}

	if err := rejectViewportHeightUnits(raw); err != nil {
		return PreparedHTML{}, err
	}

	inliner := newHTMLImageInliner(opts)
	rewritten, warnings, err := rewriteHTMLDocument(raw, inliner)
	if err != nil {
		return PreparedHTML{}, err
	}

	if !hasHTMLRootTag(rewritten) {
		rewritten = "<!doctype html><html><head><meta charset=\"utf-8\"></head><body>" + rewritten + "</body></html>"
	}

	return PreparedHTML{
		HTML:          rewritten,
		Bytes:         len(rewritten),
		Warnings:      warnings,
		MissingImages: inliner.missing,
		InlinedImages: inliner.inlinedCount,
	}, nil
}

// rejectViewportHeightUnits scans <style> blocks and inline style attributes
// with accurate 1-based line numbers, skipping HTML comments and <script> bodies.
func rejectViewportHeightUnits(doc string) error {
	n := len(doc)
	i := 0
	line := 1
	for i < n {
		if strings.HasPrefix(doc[i:], "<!--") {
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				return nil
			}
			line += strings.Count(doc[i:i+4+end+3], "\n")
			i += 4 + end + 3
			continue
		}
		if doc[i] != '<' {
			if doc[i] == '\n' {
				line++
			}
			i++
			continue
		}
		if i+1 >= n || !isASCIIAlpha(doc[i+1]) {
			if doc[i] == '\n' {
				line++
			}
			i++
			continue
		}

		tagNameStart := i + 1
		tagNameEnd := tagNameStart
		for tagNameEnd < n && isTagNameChar(doc[tagNameEnd]) {
			tagNameEnd++
		}
		tagName := strings.ToLower(doc[tagNameStart:tagNameEnd])

		attrs, tagEnd, attrLines := parseTagAttributes(doc, tagNameEnd, line)
		for _, attr := range attrs {
			if attr.name == "style" && attr.value != "" {
				if err := checkCSSViewportHeight(attr.value, attr.valueLine); err != nil {
					return err
				}
			}
		}

		line = attrLines
		i = tagEnd
		if tagName == "style" {
			closeStart, closeEnd := findClosingTag(doc, i, "style")
			cssBody := doc[i:closeStart]
			if err := checkCSSViewportHeight(cssBody, line); err != nil {
				return err
			}
			line += strings.Count(doc[i:closeEnd], "\n")
			i = closeEnd
		} else if tagName == "script" {
			_, closeEnd := findClosingTag(doc, i, "script")
			line += strings.Count(doc[i:closeEnd], "\n")
			i = closeEnd
		}
	}
	return nil
}

func checkCSSViewportHeight(css string, startLine int) error {
	n := len(css)
	i := 0
	line := startLine
	for i < n {
		// Skip CSS block comments.
		if css[i] == '/' && i+1 < n && css[i+1] == '*' {
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				return nil
			}
			line += strings.Count(css[i:i+2+end+2], "\n")
			i += 2 + end + 2
			continue
		}
		// Skip quoted CSS strings.
		if css[i] == '"' || css[i] == '\'' {
			quote := css[i]
			i++
			for i < n {
				if css[i] == '\\' && i+1 < n {
					if css[i+1] == '\n' {
						line++
					}
					i += 2
					continue
				}
				if css[i] == '\n' {
					line++
				}
				if css[i] == quote {
					i++
					break
				}
				i++
			}
			continue
		}
		// Skip url(...) arguments so filenames like url(100vh.png) do not false-positive.
		if (i == 0 || !isCSSIdentChar(css[i-1])) && hasFoldPrefix(css[i:], "url(") {
			end, lines := skipCSSURLFunc(css, i+4)
			line += lines
			i = end
			continue
		}

		// Check for a CSS numeric dimension followed by a forbidden viewport unit.
		startsNumber := isASCIIDigit(css[i]) || (css[i] == '.' && i+1 < n && isASCIIDigit(css[i+1]))
		if startsNumber && canStartCSSNumber(css, i) {
			j := i
			for j < n && isASCIIDigit(css[j]) {
				j++
			}
			if j < n && css[j] == '.' && j+1 < n && isASCIIDigit(css[j+1]) {
				j++
				for j < n && isASCIIDigit(css[j]) {
					j++
				}
			}
			k := j
			for k < n && (css[k] == ' ' || css[k] == '\t') {
				k++
			}
			unitStart := k
			for k < n && isCSSIdentChar(css[k]) {
				k++
			}
			if k > unitStart {
				unit := strings.ToLower(css[unitStart:k])
				if _, forbidden := forbiddenViewportUnits[unit]; forbidden {
					return fmt.Errorf(
						"line %d: viewport-height CSS unit %q is not allowed; avoid viewport-height CSS units like vh/dvh; inline visuals auto-size to content height and vh causes infinite resize loops",
						line, unit,
					)
				}
			}
			i = k
			continue
		}

		if css[i] == '\n' {
			line++
		}
		i++
	}
	return nil
}

func canStartCSSNumber(css string, idx int) bool {
	if idx == 0 {
		return true
	}
	prev := css[idx-1]
	if prev == '-' {
		return idx-1 == 0 || !isCSSIdentChar(css[idx-2])
	}
	return !isCSSIdentChar(prev)
}

func skipCSSURLFunc(css string, i int) (int, int) {
	n := len(css)
	lines := 0
	for i < n && isSpaceByte(css[i]) {
		if css[i] == '\n' {
			lines++
		}
		i++
	}
	if i < n && (css[i] == '"' || css[i] == '\'') {
		q := css[i]
		i++
		for i < n {
			if css[i] == '\\' && i+1 < n {
				if css[i+1] == '\n' {
					lines++
				}
				i += 2
				continue
			}
			if css[i] == '\n' {
				lines++
			}
			if css[i] == q {
				i++
				break
			}
			i++
		}
	}
	for i < n {
		if css[i] == '\n' {
			lines++
		}
		if css[i] == ')' {
			return i + 1, lines
		}
		i++
	}
	return n, lines
}

type htmlAttr struct {
	name      string
	rawStart  int
	rawEnd    int
	valStart  int
	valEnd    int
	quote     byte
	value     string
	valueLine int
}

func parseTagAttributes(doc string, i int, line int) ([]htmlAttr, int, int) {
	n := len(doc)
	var attrs []htmlAttr
	for i < n {
		for i < n && isSpaceByte(doc[i]) {
			if doc[i] == '\n' {
				line++
			}
			i++
		}
		if i >= n {
			return attrs, n, line
		}
		if doc[i] == '>' {
			return attrs, i + 1, line
		}
		if doc[i] == '/' && i+1 < n && doc[i+1] == '>' {
			return attrs, i + 2, line
		}

		attrStart := i
		nameStart := i
		for i < n && !isSpaceByte(doc[i]) && doc[i] != '=' && doc[i] != '>' && doc[i] != '/' {
			i++
		}
		if i == nameStart {
			if doc[i] == '\n' {
				line++
			}
			i++
			continue
		}
		name := strings.ToLower(doc[nameStart:i])

		for i < n && isSpaceByte(doc[i]) {
			if doc[i] == '\n' {
				line++
			}
			i++
		}
		if i >= n || doc[i] != '=' {
			attrs = append(attrs, htmlAttr{name: name, rawStart: attrStart, rawEnd: i, valueLine: line})
			continue
		}
		i++ // skip '='
		for i < n && isSpaceByte(doc[i]) {
			if doc[i] == '\n' {
				line++
			}
			i++
		}
		if i >= n {
			attrs = append(attrs, htmlAttr{name: name, rawStart: attrStart, rawEnd: n, valueLine: line})
			return attrs, n, line
		}

		valLine := line
		var quote byte
		valStart := i
		valEnd := i
		if doc[i] == '"' || doc[i] == '\'' {
			quote = doc[i]
			i++
			valStart = i
			for i < n && doc[i] != quote {
				if doc[i] == '\n' {
					line++
				}
				i++
			}
			valEnd = i
			if i < n {
				i++ // skip closing quote
			}
		} else {
			valStart = i
			for i < n && !isSpaceByte(doc[i]) && doc[i] != '>' {
				i++
			}
			valEnd = i
		}
		attrs = append(attrs, htmlAttr{
			name:      name,
			rawStart:  attrStart,
			rawEnd:    i,
			valStart:  valStart,
			valEnd:    valEnd,
			quote:     quote,
			value:     doc[valStart:valEnd],
			valueLine: valLine,
		})
	}
	return attrs, n, line
}

func findClosingTag(doc string, from int, tagName string) (bodyEnd int, afterClose int) {
	n := len(doc)
	target := "</" + tagName
	i := from
	for i < n {
		rel := strings.IndexByte(doc[i:], '<')
		if rel < 0 {
			return n, n
		}
		pos := i + rel
		if hasFoldPrefix(doc[pos:], target) {
			afterName := pos + len(target)
			if afterName >= n || isSpaceByte(doc[afterName]) || doc[afterName] == '>' {
				gt := strings.IndexByte(doc[afterName:], '>')
				if gt < 0 {
					return pos, n
				}
				return pos, afterName + gt + 1
			}
		}
		i = pos + 1
	}
	return n, n
}

func rewriteHTMLDocument(doc string, inliner *htmlImageInliner) (string, []string, error) {
	var out strings.Builder
	out.Grow(len(doc))
	var warnings []string

	n := len(doc)
	i := 0
	for i < n {
		if strings.HasPrefix(doc[i:], "<!--") {
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				out.WriteString(doc[i:])
				break
			}
			out.WriteString(doc[i : i+4+end+3])
			i += 4 + end + 3
			continue
		}
		if doc[i] != '<' || i+1 >= n || !isASCIIAlpha(doc[i+1]) {
			out.WriteByte(doc[i])
			i++
			continue
		}

		tagNameStart := i + 1
		tagNameEnd := tagNameStart
		for tagNameEnd < n && isTagNameChar(doc[tagNameEnd]) {
			tagNameEnd++
		}
		tagName := strings.ToLower(doc[tagNameStart:tagNameEnd])
		attrs, tagEnd, _ := parseTagAttributes(doc, tagNameEnd, 1)

		if tagName == "script" {
			for _, attr := range attrs {
				if attr.name == "src" {
					src := strings.TrimSpace(html.UnescapeString(attr.value))
					if isExternalScriptSrc(src) {
						warnings = append(warnings, fmt.Sprintf(
							"external script %q is blocked by sandbox CSP; prefer self-contained inline JS, SVG, or Canvas",
							src,
						))
					}
				}
			}
			_, closeEnd := findClosingTag(doc, tagEnd, "script")
			out.WriteString(doc[i:closeEnd])
			i = closeEnd
			continue
		}

		if tagName == "style" {
			out.WriteString(doc[i:tagEnd])
			bodyEnd, closeEnd := findClosingTag(doc, tagEnd, "style")
			rewrittenCSS, err := rewriteCSSURLs(doc[tagEnd:bodyEnd], inliner)
			if err != nil {
				return "", nil, err
			}
			out.WriteString(rewrittenCSS)
			out.WriteString(doc[bodyEnd:closeEnd])
			i = closeEnd
			continue
		}

		// Rewrite src on <img>/<source> and url(...) inside inline style attributes.
		cursor := i
		for _, attr := range attrs {
			if (tagName == "img" || tagName == "source") && attr.name == "src" {
				ref := strings.TrimSpace(html.UnescapeString(attr.value))
				dataURI, replaced, err := inliner.inlineRef(ref)
				if err != nil {
					return "", nil, err
				}
				if replaced {
					out.WriteString(doc[cursor:attr.rawStart])
					out.WriteString("src=\"")
					out.WriteString(dataURI)
					out.WriteByte('"')
					cursor = attr.rawEnd
				}
			} else if attr.name == "style" && attr.value != "" {
				rewrittenStyle, err := rewriteCSSURLs(attr.value, inliner)
				if err != nil {
					return "", nil, err
				}
				if rewrittenStyle != attr.value {
					out.WriteString(doc[cursor:attr.valStart])
					out.WriteString(rewrittenStyle)
					cursor = attr.valEnd
				}
			}
		}
		out.WriteString(doc[cursor:tagEnd])
		i = tagEnd
	}
	return out.String(), warnings, nil
}

func rewriteCSSURLs(css string, inliner *htmlImageInliner) (string, error) {
	if !containsFold(css, "url(") {
		return css, nil
	}
	var out strings.Builder
	out.Grow(len(css))
	n := len(css)
	i := 0
	for i < n {
		if css[i] == '/' && i+1 < n && css[i+1] == '*' {
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				out.WriteString(css[i:])
				break
			}
			out.WriteString(css[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}
		if css[i] == '"' || css[i] == '\'' {
			q := css[i]
			start := i
			i++
			for i < n {
				if css[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if css[i] == q {
					i++
					break
				}
				i++
			}
			out.WriteString(css[start:i])
			continue
		}
		if (i == 0 || !isCSSIdentChar(css[i-1])) && hasFoldPrefix(css[i:], "url(") {
			funcStart := i
			j := i + 4
			for j < n && isSpaceByte(css[j]) {
				j++
			}
			var ref string
			if j < n && (css[j] == '"' || css[j] == '\'') {
				q := css[j]
				j++
				valStart := j
				for j < n {
					if css[j] == '\\' && j+1 < n {
						j += 2
						continue
					}
					if css[j] == q {
						break
					}
					j++
				}
				ref = css[valStart:j]
				if j < n {
					j++
				}
				for j < n && isSpaceByte(css[j]) {
					j++
				}
				if j < n && css[j] == ')' {
					j++
				}
			} else {
				valStart := j
				for j < n && css[j] != ')' {
					j++
				}
				ref = strings.TrimSpace(css[valStart:j])
				if j < n && css[j] == ')' {
					j++
				}
			}

			unescapedRef := strings.TrimSpace(html.UnescapeString(ref))
			if len(unescapedRef) >= 2 && ((unescapedRef[0] == '"' && unescapedRef[len(unescapedRef)-1] == '"') ||
				(unescapedRef[0] == '\'' && unescapedRef[len(unescapedRef)-1] == '\'')) {
				unescapedRef = strings.TrimSpace(unescapedRef[1 : len(unescapedRef)-1])
			}
			dataURI, replaced, err := inliner.inlineRef(unescapedRef)
			if err != nil {
				return "", err
			}
			if replaced {
				// Base64 data URIs are safe unquoted in CSS url(...), avoiding quote conflicts inside style="...".
				out.WriteString("url(")
				out.WriteString(dataURI)
				out.WriteByte(')')
			} else {
				out.WriteString(css[funcStart:j])
			}
			i = j
			continue
		}
		out.WriteByte(css[i])
		i++
	}
	return out.String(), nil
}

type htmlImageInliner struct {
	roots        []string
	strictImages bool
	missing      []string
	inlinedCount int
	totalBytes   int
}

func newHTMLImageInliner(opts PrepareHTMLOptions) *htmlImageInliner {
	roots := make([]string, 0, len(opts.AllowedRoots))
	for _, r := range opts.AllowedRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		abs, err := filepath.Abs(r)
		if err != nil {
			continue
		}
		if realRoot, err := filepath.EvalSymlinks(abs); err == nil {
			abs = realRoot
		}
		roots = append(roots, filepath.Clean(abs))
	}
	return &htmlImageInliner{
		roots:        roots,
		strictImages: opts.StrictImages,
	}
}

func (in *htmlImageInliner) inlineRef(ref string) (string, bool, error) {
	if ref == "" || shouldSkipImageRef(ref) {
		return "", false, nil
	}

	localPath, ok := extractLocalImagePath(ref)
	if !ok {
		return "", false, nil
	}

	realPath, outsideRoot, err := in.resolvePath(localPath)
	if err != nil {
		in.missing = append(in.missing, ref)
		if in.strictImages {
			if outsideRoot {
				return "", false, fmt.Errorf("local image %q resolves outside allowed roots", ref)
			}
			return "", false, fmt.Errorf("local image %q: %w", ref, err)
		}
		return "", false, nil
	}

	f, err := os.Open(realPath)
	if err != nil {
		in.missing = append(in.missing, ref)
		if in.strictImages {
			return "", false, fmt.Errorf("open local image %q: %w", ref, err)
		}
		return "", false, nil
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		in.missing = append(in.missing, ref)
		if in.strictImages {
			return "", false, fmt.Errorf("local image %q is not a regular file", ref)
		}
		return "", false, nil
	}
	if info.Size() > MaxInlineImageBytes {
		return "", false, fmt.Errorf("local image %q size %d bytes exceeds inline limit of %d bytes", ref, info.Size(), MaxInlineImageBytes)
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxInlineImageBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("read local image %q: %w", ref, err)
	}
	if len(data) > MaxInlineImageBytes {
		return "", false, fmt.Errorf("local image %q exceeds inline limit of %d bytes", ref, MaxInlineImageBytes)
	}

	mimeType, valid := sniffInlineImageMIME(data)
	if !valid {
		return "", false, fmt.Errorf("local image %q failed image magic-byte validation (expected PNG, JPEG, GIF, WebP, or SVG)", ref)
	}

	if in.totalBytes+len(data) > MaxTotalInlinedBytes {
		return "", false, fmt.Errorf("inlining %q would exceed total inlined image limit of %d bytes", ref, MaxTotalInlinedBytes)
	}
	in.totalBytes += len(data)
	in.inlinedCount++

	encoded := base64.StdEncoding.EncodeToString(data)
	return "data:" + mimeType + ";base64," + encoded, true, nil
}

func (in *htmlImageInliner) resolvePath(localPath string) (realPath string, outsideRoot bool, err error) {
	if len(in.roots) == 0 {
		return "", true, fmt.Errorf("no allowed roots configured")
	}

	if filepath.IsAbs(localPath) {
		resolved, evalErr := filepath.EvalSymlinks(localPath)
		if evalErr != nil {
			return "", false, fmt.Errorf("not found")
		}
		resolved = filepath.Clean(resolved)
		if !isWithinAnyRoot(resolved, in.roots) {
			return "", true, fmt.Errorf("outside allowed roots")
		}
		return resolved, false, nil
	}

	for _, root := range in.roots {
		cand := filepath.Join(root, localPath)
		if _, statErr := os.Lstat(cand); statErr != nil {
			continue
		}
		resolved, evalErr := filepath.EvalSymlinks(cand)
		if evalErr != nil {
			return "", false, fmt.Errorf("broken symlink")
		}
		resolved = filepath.Clean(resolved)
		if !isWithinRoot(resolved, root) {
			return "", true, fmt.Errorf("symlink or path escapes allowed root")
		}
		return resolved, false, nil
	}
	return "", false, fmt.Errorf("not found")
}

func isWithinAnyRoot(path string, roots []string) bool {
	for _, r := range roots {
		if isWithinRoot(path, r) {
			return true
		}
	}
	return false
}

func isWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func shouldSkipImageRef(ref string) bool {
	lower := strings.ToLower(strings.TrimSpace(ref))
	if lower == "" || strings.HasPrefix(lower, "#") || strings.HasPrefix(lower, "//") {
		return true
	}
	for _, prefix := range []string{"http:", "https:", "data:", "blob:", "novavisual:", "mailto:", "javascript:"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func extractLocalImagePath(ref string) (string, bool) {
	trimmed := strings.TrimSpace(ref)
	if hasFoldPrefix(trimmed, "file://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Path == "" {
			return "", false
		}
		return u.Path, true
	}
	if idx := strings.IndexAny(trimmed, "?#"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

func sniffInlineImageMIME(data []byte) (string, bool) {
	if mimeType, _, _, ok := sniffRasterImage(data); ok {
		return mimeType, true
	}
	if isValidSVG(data) {
		return "image/svg+xml", true
	}
	return "", false
}

func isValidSVG(data []byte) bool {
	if len(data) == 0 || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return false
	}
	s := string(data)
	s = strings.TrimPrefix(s, "\ufeff")
	for {
		s = strings.TrimSpace(s)
		switch {
		case hasFoldPrefix(s, "<?xml"):
			end := strings.Index(s, "?>")
			if end < 0 {
				return false
			}
			s = s[end+2:]
		case strings.HasPrefix(s, "<!--"):
			end := strings.Index(s, "-->")
			if end < 0 {
				return false
			}
			s = s[end+3:]
		case hasFoldPrefix(s, "<!doctype"):
			end := strings.IndexByte(s, '>')
			if end < 0 {
				return false
			}
			s = s[end+1:]
		default:
			if !hasFoldPrefix(s, "<svg") {
				return false
			}
			if len(s) == 4 {
				return false
			}
			next := s[4]
			return isSpaceByte(next) || next == '>' || next == '/'
		}
	}
}

func isExternalScriptSrc(src string) bool {
	lower := strings.ToLower(strings.TrimSpace(src))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//")
}

func hasHTMLRootTag(doc string) bool {
	n := len(doc)
	i := 0
	for i < n {
		if strings.HasPrefix(doc[i:], "<!--") {
			end := strings.Index(doc[i+4:], "-->")
			if end < 0 {
				return false
			}
			i += 4 + end + 3
			continue
		}
		if doc[i] == '<' && hasFoldPrefix(doc[i:], "<html") {
			after := i + 5
			if after >= n || isSpaceByte(doc[after]) || doc[after] == '>' || doc[after] == '/' {
				return true
			}
		}
		i++
	}
	return false
}

func hasFoldPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isTagNameChar(b byte) bool {
	return isASCIIAlpha(b) || isASCIIDigit(b) || b == '-' || b == ':' || b == '_'
}

func isCSSIdentChar(b byte) bool {
	return isASCIIAlpha(b) || isASCIIDigit(b) || b == '-' || b == '_' || b >= 0x80
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}
