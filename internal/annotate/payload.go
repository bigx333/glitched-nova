package annotate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path"
	"strings"
)

// payloadKind and payloadVersion mark a browser annotation's JSON.
const (
	payloadKind    = "browser-annotation"
	payloadVersion = 1
)

type box struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type size struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type target struct {
	Kind     string `json:"kind"`
	Tag      string `json:"tag,omitempty"`
	Selector string `json:"selector,omitempty"`
	Rect     box    `json:"rect"`
	HTML     string `json:"html,omitempty"`
}

type screenshot struct {
	File string `json:"file"`
	Crop box    `json:"crop"`
}

type payload struct {
	Kind       string      `json:"kind"`
	Version    int         `json:"version"`
	Page       string      `json:"page,omitempty"`
	URL        string      `json:"url,omitempty"`
	Comment    string      `json:"comment,omitempty"`
	Viewport   size        `json:"viewport"`
	Screenshot *screenshot `json:"screenshot,omitempty"`
	Targets    []target    `json:"targets"`
}

// Payload is a as the JSON the chat attaches: what was marked on the page
// and the user's comment, which novad hands the agent as context and the
// app shows as a card. shot is the part of the viewport the screenshot
// image, a file named image, shows; nil without one.
func Payload(a Annotation, shot *Rect, image string) []byte {
	toBox := func(r Rect) box { return box{round(r.X), round(r.Y), round(r.Width), round(r.Height)} }
	p := payload{
		Kind:     payloadKind,
		Version:  payloadVersion,
		Page:     line(a.Title, maxTitle),
		URL:      line(a.URL, maxURL),
		Comment:  clip(strings.TrimSpace(strings.ToValidUTF8(a.Comment, "�")), maxComment),
		Viewport: size{round(a.Viewport.Width), round(a.Viewport.Height)},
		Targets:  []target{},
	}
	if shot != nil {
		p.Screenshot = &screenshot{File: image, Crop: toBox(*shot)}
	}
	for _, e := range a.Elements {
		p.Targets = append(p.Targets, target{Kind: "element", Tag: e.Tag, Selector: e.Selector, Rect: toBox(e.Rect), HTML: e.HTML})
	}
	for _, r := range a.Regions {
		p.Targets = append(p.Targets, target{Kind: "region", Rect: toBox(r)})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(p) // fixed types: it can't fail
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// Card is what the chat shows of an annotation: its page, the host of its
// URL, the comment, the first target, how many elements and regions it
// marks, and the file name of its screenshot.
type Card struct {
	Page, URL, Host, Comment string
	Target                   string
	Elements, Regions        int
	Image                    string
}

// MaxCardBytes bounds the annotation JSON ReadCard reads.
const MaxCardBytes = maxPayload

// ReadCard reads a card from an annotation's JSON, as Payload makes it.
// The file is an attachment, so anyone's: what it shows is bounded as the
// page's answer is, its URL only http(s) and its image a bare file name.
func ReadCard(data []byte) (Card, error) {
	if len(data) > MaxCardBytes {
		return Card{}, errors.New("annotate: the annotation is too large")
	}
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return Card{}, fmt.Errorf("annotate: the annotation is not JSON: %w", err)
	}
	if p.Kind != payloadKind || p.Version != payloadVersion {
		return Card{}, fmt.Errorf("annotate: not a browser annotation (%q v%d)", p.Kind, p.Version)
	}
	c := Card{
		Page:    line(p.Page, maxTitle),
		URL:     webURL(line(p.URL, maxURL)),
		Comment: clip(strings.TrimSpace(strings.ToValidUTF8(p.Comment, "�")), maxComment),
	}
	if u, err := url.Parse(c.URL); err == nil && c.URL != "" {
		c.Host = u.Hostname()
	}
	if p.Screenshot != nil && p.Screenshot.File != "" {
		c.Image = path.Base(strings.ReplaceAll(line(p.Screenshot.File, maxTitle), "\\", "/"))
	}
	for _, t := range p.Targets {
		switch t.Kind {
		case "element":
			if c.Elements == 0 {
				c.Target = line(strings.ToLower(t.Tag), maxTag) + line(t.Selector, maxSelector)
				if strings.HasPrefix(line(t.Selector, maxSelector), line(strings.ToLower(t.Tag), maxTag)) {
					c.Target = line(t.Selector, maxSelector)
				}
			}
			c.Elements++
		case "region":
			c.Regions++
		}
	}
	return c, nil
}

// Label is the card's one line: the comment, cut to 48 characters, else
// the page, else "Browser annotation".
func (c Card) Label() string {
	switch {
	case c.Comment != "":
		return clip(line(c.Comment, maxComment), 48)
	case c.Page != "":
		return c.Page
	}
	return "Browser annotation"
}

// Targets counts what the card marks, as "1 element, 2 regions".
func (c Card) Targets() string {
	var parts []string
	plural := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	if c.Elements > 0 {
		parts = append(parts, plural(c.Elements, "element"))
	}
	if c.Regions > 0 {
		parts = append(parts, plural(c.Regions, "region"))
	}
	return strings.Join(parts, ", ")
}

func round(f float64) int { return int(math.Round(f)) }
