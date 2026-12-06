package annotate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Block formats a for the composer: a header line naming the page, then a
// fenced JSON block of what was marked, which an agent reads unambiguously.
// shot says a screenshot cropped to the marks is attached. Page text can't
// end the fence early: JSON keeps it on lines that start with a quote or a
// brace, and the fence is longer than any run of backticks it holds.
func Block(a Annotation, shot bool) string {
	type box struct {
		X      int `json:"x"`
		Y      int `json:"y"`
		Width  int `json:"width"`
		Height int `json:"height"`
	}
	toBox := func(r Rect) box {
		return box{round(r.X), round(r.Y), round(r.Width), round(r.Height)}
	}
	type target struct {
		Kind     string `json:"kind"`
		Tag      string `json:"tag,omitempty"`
		Selector string `json:"selector,omitempty"`
		Rect     box    `json:"rect"`
		HTML     string `json:"html,omitempty"`
	}
	type viewport struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	}
	title, url := line(a.Title, maxTitle), line(a.URL, maxURL)
	body := struct {
		Page       string   `json:"page,omitempty"`
		URL        string   `json:"url,omitempty"`
		Comment    string   `json:"comment,omitempty"`
		Viewport   viewport `json:"viewport"`
		Screenshot string   `json:"screenshot,omitempty"`
		Targets    []target `json:"targets"`
	}{
		Page:     title,
		URL:      url,
		Comment:  a.Comment,
		Viewport: viewport{round(a.Viewport.Width), round(a.Viewport.Height)},
	}
	if r, ok := a.cropRect(); shot && ok {
		b := toBox(r)
		body.Screenshot = fmt.Sprintf("attached image, cropped to x=%d y=%d width=%d height=%d (CSS px)", b.X, b.Y, b.Width, b.Height)
	}
	for _, e := range a.Elements {
		body.Targets = append(body.Targets, target{Kind: "element", Tag: e.Tag, Selector: e.Selector, Rect: toBox(e.Rect), HTML: e.HTML})
	}
	for _, r := range a.Regions {
		body.Targets = append(body.Targets, target{Kind: "region", Rect: toBox(r)})
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(body) // fixed types: it can't fail
	js := strings.TrimSuffix(buf.String(), "\n")
	fence := strings.Repeat("`", max(3, longestRun(js, '`')+1))

	header := "Browser annotation"
	switch {
	case title != "" && url != "":
		header += " of " + title + " (" + url + ")"
	case title != "":
		header += " of " + title
	case url != "":
		header += " of " + url
	}
	return header + ":\n" + fence + "annotation\n" + js + "\n" + fence
}

func round(f float64) int { return int(math.Round(f)) }

// longestRun is the length of the longest run of c in s.
func longestRun(s string, c byte) int {
	best, n := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			n++
			best = max(best, n)
		} else {
			n = 0
		}
	}
	return best
}
