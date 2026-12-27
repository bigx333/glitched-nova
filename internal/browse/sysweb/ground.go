package sysweb

import (
	"context"
	"time"
)

// groundScript asks a page whether it paints a ground of its own, and which
// color scheme it takes when it doesn't: "own", "light" or "dark", or "" for
// a page with nothing in it yet.
const groundScript = `
const html = document.documentElement, body = document.body;
if (!html || !body || location.protocol === "about:") return "";
const paints = (e) => {
	const s = getComputedStyle(e);
	const c = s.backgroundColor.replace(/\s/g, "");
	return s.backgroundImage !== "none" || !(c === "transparent" || /^rgba\(.*,0(\.0+)?\)$/.test(c));
};
if (paints(html) || paints(body)) return "own";
if (!body.childNodes.length) return "";
const meta = document.querySelector('meta[name="color-scheme"]');
const scheme = getComputedStyle(html).colorScheme + " " + (meta ? meta.content : "");
const dark = /\bdark\b/.test(scheme) && (!/\blight\b/.test(scheme) || matchMedia("(prefers-color-scheme: dark)").matches);
return dark ? "dark" : "light";
`

// groundOf is the color behind a page that answered groundScript with
// answer. A page without one is written for the engine's own: white, or
// near black in a dark scheme. "" leaves the color as it is.
func groundOf(answer any) string {
	switch answer {
	case "light":
		return "#ffffff"
	case "dark":
		return "#1e1e1e"
	case "own":
		return Background // Behind the page's own; the next one starts on it.
	}
	return ""
}

// giveGround gives a page that sets no ground the one it is written for:
// text without a color is black, and can't be read on Background. The page is
// asked, as a color that changes before it paints would flash.
func giveGround(eval func(context.Context, string) (any, error), set func(color string) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	answer, err := eval(ctx, groundScript)
	if err != nil {
		return
	}
	if color := groundOf(answer); color != "" {
		_ = set(color)
	}
}
