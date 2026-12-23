package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type downloader interface {
	DownloadArtifact(context.Context, string, string) ([]byte, error)
}

func open(parent context.Context, st *state.AppState, a protocol.ThreadArtifact, preview *ui.Signal[ui.ImageSource], loading *ui.Signal[bool]) {
	c := ui.Current()
	d, ok := st.Backend.(downloader)
	if !ok {
		st.PushToast(state.ToastError, "Artifact unavailable", "Connect to the hub to open this file.")
		return
	}
	loading.Set(true)
	go func() {
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		defer cancel()
		data, err := d.DownloadArtifact(ctx, a.ThreadID, a.SHA256)
		var img ui.ImageSource
		var path string
		if err == nil {
			img, path, err = preparePreview(a, data)
		}
		c.Post(func() {
			if parent.Err() != nil {
				return
			}
			loading.Set(false)
			if err == nil {
				switch {
				case img != nil:
					preview.Set(img)
				case a.Kind == protocol.ArtifactRecording:
					err = mygo.Shell.OpenPath(path)
				default:
					err = mygo.Shell.RevealItem(path)
				}
			}
			if err != nil {
				st.PushToast(state.ToastError, "Could not open "+a.FileName, err.Error())
			}
		})
	}()
}

// Never pass a hub token to an external app or launch an arbitrary downloaded
// executable. Only media with a known extension goes to a system player.
func preparePreview(a protocol.ThreadArtifact, data []byte) (ui.ImageSource, string, error) {
	if int64(len(data)) != a.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != a.SHA256 {
		return nil, "", errors.New("artifact download failed integrity check")
	}
	if a.Kind == protocol.ArtifactScreenshot {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || int64(cfg.Width)*int64(cfg.Height) > protocol.MaxPreviewImagePixels {
			return nil, "", errors.New("cannot preview image at this size")
		}
		img, err := ui.DecodeImage(data)
		return img, "", err
	}
	if !filepath.IsLocal(a.FileName) || filepath.Base(a.FileName) != a.FileName {
		return nil, "", errors.New("invalid filename")
	}
	if a.Kind == protocol.ArtifactRecording {
		switch strings.ToLower(filepath.Ext(a.FileName)) {
		case ".mov", ".webm", ".mp4":
		default:
			return nil, "", errors.New("unsupported recording type")
		}
	}
	dir, err := os.MkdirTemp("", "nova-artifact-*")
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, a.FileName)
	if err := os.WriteFile(path, data, 0600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", err
	}
	// Give the system player time to open and seek within its private copy.
	time.AfterFunc(time.Hour, func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	})
	return nil, path, nil
}
