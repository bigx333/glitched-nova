package thread

import (
	"testing"

	"glitched-nova/internal/annotate"
)

// A card hides, and its remove drops, only a screenshot the browser pane
// made: a user's own photo.png stays, whatever a card's JSON names.
func TestCardImagesAreTheBrowserPanesOnly(t *testing.T) {
	cards := []*annotate.Card{{Image: "photo.png"}, {Image: "browser-annotation-5.png"}, nil}
	got := annotationImages(cards)
	if len(got) != 1 || !got["browser-annotation-5.png"] {
		t.Fatalf("hidden images = %v, want browser-annotation-5.png only", got)
	}
	if isCardImage(annotate.Card{Image: "photo.png"}, "photo.png") {
		t.Fatal("removing a card would drop the user's photo.png")
	}
	if !isCardImage(annotate.Card{Image: "browser-annotation-5.png"}, "browser-annotation-5.png") {
		t.Fatal("removing a card keeps its screenshot")
	}
}
