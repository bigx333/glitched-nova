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
	"unicode/utf8"
)

// payloadKind and payloadVersion mark a browser annotation's JSON.
const (
	payloadKind    = "browser-annotation"
	payloadVersion = 1
)

// MaxPayloadBytes is the one budget of an annotation's JSON: Payload
// makes it fit, and the chat's card (ReadCard) and the agent's envelope
// (Envelope) read no more.
const MaxPayloadBytes = 64 << 10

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
// image, a file named image, shows; nil without one. It fits
// MaxPayloadBytes: past it, the elements' HTML is cut first, then their
// selectors, then the last targets dropped; never the comment.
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
	return fit(p, encodePayload)
}

// fit is p encoded within MaxPayloadBytes, measured as encode writes it:
// the targets' HTML is cut first, then their selectors, then the last
// targets dropped; never the comment.
func fit(p payload, encode func(payload) []byte) []byte {
	data := encode(p)
	for len(data) > MaxPayloadBytes {
		if !shrinkTargets(p.Targets) {
			if len(p.Targets) == 0 {
				break
			}
			p.Targets = p.Targets[:len(p.Targets)-1]
		}
		data = encode(p)
	}
	return data
}

// shrinkTargets halves the longest HTML of ts, else the longest selector
// past 64 characters; false when neither is left to cut.
func shrinkTargets(ts []target) bool {
	longest := func(get func(*target) *string, floor int) int {
		n := 0
		for i := range ts {
			n = max(n, utf8.RuneCountInString(*get(&ts[i])))
		}
		if n <= floor {
			return 0
		}
		for i := range ts {
			*get(&ts[i]) = clip(*get(&ts[i]), max(floor, n/2))
		}
		return n
	}
	if longest(func(t *target) *string { return &t.HTML }, 0) > 0 {
		return true
	}
	return longest(func(t *target) *string { return &t.Selector }, 64) > 0
}

func encodePayload(p payload) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(p) // fixed types: it can't fail
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// readPayload reads a browser annotation's JSON, as Payload makes it,
// within MaxPayloadBytes: anything else is an error.
func readPayload(data []byte) (payload, error) {
	if len(data) > MaxPayloadBytes {
		return payload{}, errors.New("annotate: the annotation is too large")
	}
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return payload{}, fmt.Errorf("annotate: the annotation is not JSON: %w", err)
	}
	if p.Kind != payloadKind || p.Version != payloadVersion {
		return payload{}, fmt.Errorf("annotate: not a browser annotation (%q v%d)", p.Kind, p.Version)
	}
	return p, nil
}

// Envelope is a browser annotation's JSON as the agent reads it: only the
// fields Payload writes, bounded as the page's answer is, compact, with
// <, > and & escaped so the page's text in it can't close the tag around
// it. It names the screenshot only when images, the image files sent with
// it, has it. Any other file, though named as an annotation, is an error.
func Envelope(data []byte, images map[string]bool) ([]byte, error) {
	p, err := readPayload(data)
	if err != nil {
		return nil, err
	}
	out := payload{
		Kind:     payloadKind,
		Version:  payloadVersion,
		Page:     line(p.Page, maxTitle),
		URL:      webURL(line(p.URL, maxURL)),
		Comment:  clip(strings.TrimSpace(strings.ToValidUTF8(p.Comment, "�")), maxComment),
		Viewport: p.Viewport,
		Targets:  []target{},
	}
	if p.Screenshot != nil && p.Screenshot.File != "" {
		if file := path.Base(strings.ReplaceAll(line(p.Screenshot.File, maxTitle), "\\", "/")); images[file] {
			out.Screenshot = &screenshot{File: file, Crop: p.Screenshot.Crop}
		}
	}
	for _, t := range p.Targets {
		if len(out.Targets) == maxElements+maxRegions {
			break
		}
		switch t.Kind {
		case "element":
			out.Targets = append(out.Targets, target{Kind: "element", Tag: line(strings.ToLower(t.Tag), maxTag),
				Selector: line(t.Selector, maxSelector), Rect: t.Rect, HTML: clip(strings.ToValidUTF8(t.HTML, "�"), maxHTML)})
		case "region":
			out.Targets = append(out.Targets, target{Kind: "region", Rect: t.Rect})
		}
	}
	// json.Marshal escapes <, > and & to 6 bytes each, so the envelope is
	// fitted to the budget as it is written, not as the payload was.
	return fit(out, func(p payload) []byte {
		data, _ := json.Marshal(p) // fixed types: it can't fail
		return data
	}), nil
}

// WithoutScreenshot is a browser annotation's JSON naming no screenshot,
// for a chat that can't attach the image.
func WithoutScreenshot(data []byte) ([]byte, error) {
	p, err := readPayload(data)
	if err != nil {
		return nil, err
	}
	p.Screenshot = nil
	return encodePayload(p), nil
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
const MaxCardBytes = MaxPayloadBytes

// ReadCard reads a card from an annotation's JSON, as Payload makes it.
// The file is an attachment, so anyone's: what it shows is bounded as the
// page's answer is, its URL only http(s) and its image a bare file name.
func ReadCard(data []byte) (Card, error) {
	p, err := readPayload(data)
	if err != nil {
		return Card{}, err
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
