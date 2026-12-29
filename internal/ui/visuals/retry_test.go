package visuals

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

type awayFetcher struct {
	mu      sync.Mutex
	err     error
	content map[string]string
}

func (f *awayFetcher) FetchContent(_ context.Context, id string, _ int, _ string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(f.content[id]), "", f.err
}

func (*awayFetcher) SaveUIState(context.Context, string, string) error { return nil }

// A visual's file that couldn't be loaded is asked for again as it comes into
// view, and a page says why there is nothing to see (144).
func TestVisualThatFailedIsLoadedAgain(t *testing.T) {
	prev := visualRetryAfter
	visualRetryAfter = 30 * time.Millisecond
	defer func() { visualRetryAfter = prev }()
	f := &awayFetcher{err: errors.New("the hub is away <for> a moment"), content: map[string]string{}}
	// The test's goroutine is the UI's.
	onUI := make(chan func(), 64)
	rt := NewRuntime(RuntimeConfig{Fetcher: f, OnUI: func(fn func()) { onUI <- fn }})
	defer rt.Close()
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			for len(onUI) > 0 {
				(<-onUI)()
			}
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	item := ImageItem{ID: "img", Version: 1}
	wait("the errors don't show", func() bool {
		_, _, why, ready := rt.LookupContent("w", 1, "")
		img, imgReady := rt.Images.Lookup(item)
		return ready && why != "" && imgReady && img.Err != ""
	})

	_, url := rt.Protocol.RegisterView(ViewBindingOptions{VisualID: "page", Version: 1})
	rec := httptest.NewRecorder()
	rt.Protocol.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
	if body := rec.Body.String(); !strings.Contains(body, "the hub is away &lt;for&gt; a moment") || !strings.Contains(body, "Load again") {
		t.Fatalf("the page says %q", body)
	}

	f.mu.Lock()
	f.err = nil
	f.content["w"], f.content["img"] = "{}", `<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"/>`
	f.mu.Unlock()
	wait("a widget isn't asked for again", func() bool {
		data, _, _, ready := rt.LookupContent("w", 1, "")
		return ready && len(data) > 0
	})
	wait("an image isn't asked for again", func() bool { img, ok := rt.Images.Lookup(item); return ok && img.Valid() })
}

// A picture that couldn't be loaded says why, and a click loads it again
// instead of opening an empty lightbox.
func TestImageThatFailedIsRetriedOnClick(t *testing.T) {
	const why = "build-box is asleep. Wake it, then try again."
	f := &awayFetcher{err: errors.New(why), content: map[string]string{}}
	item := ImageItem{ID: "img", Version: 1, Title: "Crew map"}
	opened := 0
	// The test's goroutine is the UI's.
	onUI := make(chan func(), 64)
	cache := NewImageCache(f, func(fn func()) { onUI <- fn }, 4)
	defer cache.Close()
	settle := func(valid bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			img, ok := cache.Lookup(item)
			for len(onUI) > 0 {
				(<-onUI)()
			}
			if ok && img.Valid() == valid {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("the image didn't settle (valid=%v)", valid)
			}
		}
	}
	settle(false)
	tt := ui.NewTester(func() {
		RenderImageGroup("grp", []ImageItem{item}, cache, theme.Palette{}, func(int) { opened++ })
	}, 700, 400)
	defer tt.Close()
	if !tt.HasText(why) || !tt.HasText("Try again") {
		t.Fatalf("the failure isn't explained: %v", tt.Texts())
	}

	f.mu.Lock()
	f.err = nil
	f.content["img"] = `<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"/>`
	f.mu.Unlock()
	if err := tt.Click("Crew map"); err != nil {
		t.Fatal(err)
	}
	settle(true)
	settle(true) // the last change is on screen
	if opened != 0 || tt.HasText("Try again") {
		t.Fatalf("after the retry: opened %d times, %v", opened, tt.Texts())
	}
	if err := tt.Click("Crew map"); err != nil || opened != 1 {
		t.Fatalf("a loaded image doesn't open: %d, %v", opened, err)
	}
}
