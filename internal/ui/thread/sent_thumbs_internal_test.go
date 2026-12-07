package thread

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestSentThumbRetryBackoffDoubles(t *testing.T) {
	failedAt := time.Unix(1000, 0)
	for failures, wait := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 4: 4 * time.Minute} {
		e := sentThumb{failures: failures, failedAt: failedAt}
		if e.retryDue(failedAt.Add(wait - time.Second)) {
			t.Errorf("failures=%d: retry due before %v", failures, wait)
		}
		if !e.retryDue(failedAt.Add(wait)) {
			t.Errorf("failures=%d: retry not due at %v", failures, wait)
		}
	}
	if (sentThumb{failures: sentThumbMaxAttempts, failedAt: failedAt}).retryDue(failedAt.Add(24 * time.Hour)) {
		t.Error("retry due after the attempt cap")
	}
	if (sentThumb{failures: 1, failedAt: failedAt, permanent: true}).retryDue(failedAt.Add(24 * time.Hour)) {
		t.Error("retry due after a permanent failure")
	}
}

type gatedDownloader struct {
	state.BaseBackend
	started chan struct{}
	release chan struct{}
}

func (g *gatedDownloader) DownloadAttachment(ctx context.Context, _ string) ([]byte, error) {
	g.started <- struct{}{}
	select {
	case <-g.release:
		return nil, errors.New("not needed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// A download waits for a free download slot before it starts, so previews
// queued behind others don't each hold a full image in memory.
func TestSentThumbDownloadWaitsForSlot(t *testing.T) {
	for range cap(sentThumbDownloadSlots) {
		sentThumbDownloadSlots <- struct{}{}
	}
	drained := false
	drain := func() {
		if !drained {
			drained = true
			for range cap(sentThumbDownloadSlots) {
				<-sentThumbDownloadSlots
			}
		}
	}
	defer drain()

	g := &gatedDownloader{started: make(chan struct{}, 1), release: make(chan struct{})}
	st := state.NewAppState(g)
	st.ActiveHub.Kind = "remote"
	st.AttachWindow(&mygo.Window{})
	sentAttachmentThumb(st, protocol.Attachment{ID: "att-slot", Filename: "slot.png", MimeType: "image/png"})

	select {
	case <-g.started:
		t.Fatal("download started with every download slot taken")
	case <-time.After(100 * time.Millisecond):
	}
	drain()
	select {
	case <-g.started:
	case <-time.After(5 * time.Second):
		t.Fatal("download never started after slots freed")
	}
	st.AttachWindow(nil) // apply runs inline rather than on a main loop
	close(g.release)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sentThumbs.Lock()
		loading := sentThumbs.m["att-slot"].loading
		sentThumbs.Unlock()
		if !loading {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	sentThumbs.Lock()
	delete(sentThumbs.m, "att-slot")
	sentThumbs.Unlock()
}

func TestSentThumbFailureResetsOnHubSwitch(t *testing.T) {
	g := &gatedDownloader{started: make(chan struct{}, 4), release: make(chan struct{})}
	close(g.release) // every download fails at once
	st := state.NewAppState(g)
	st.ActiveHub = state.HubProfileView{ID: "hub-a", Kind: "remote"}
	att := protocol.Attachment{ID: "att-hub", Filename: "hub.png", MimeType: "image/png"}
	sentThumbs.Lock()
	sentThumbs.m[att.ID] = sentThumb{failures: 1, failedAt: time.Now(), failedHub: "hub-a", permanent: true}
	sentThumbs.Unlock()
	defer func() {
		sentThumbs.Lock()
		delete(sentThumbs.m, att.ID)
		sentThumbs.Unlock()
	}()

	sentAttachmentThumb(st, att)
	if len(g.started) != 0 {
		t.Fatal("a permanent failure on the same hub must not retry")
	}
	st.ActiveHub.ID = "hub-b"
	sentAttachmentThumb(st, att)
	if len(g.started) != 1 {
		t.Fatalf("switching hubs should retry; downloads=%d", len(g.started))
	}
}

// A sent annotation larger than a card can be isn't downloaded at all.
func TestSentAnnotationCardSkipsOversizedDownloads(t *testing.T) {
	g := &gatedDownloader{started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(g.release)
	st := state.NewAppState(g)
	st.ActiveHub.Kind = "remote"
	st.AttachWindow(&mygo.Window{})
	card, failed := sentAnnotationCard(nil, st, protocol.Attachment{
		ID: "att-huge-ann", Filename: "a" + protocol.AnnotationFileSuffix,
		MimeType: protocol.AnnotationMIME, Size: annotate.MaxCardBytes + 1,
	})
	if card != nil || !failed {
		t.Fatalf("card %+v, failed %v; want no card", card, failed)
	}
	select {
	case <-g.started:
		t.Fatal("downloaded an annotation past the card size")
	case <-time.After(100 * time.Millisecond):
	}
}
