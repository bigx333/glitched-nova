package artifacts

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

type downloader interface {
	DownloadArtifact(context.Context, string, string) ([]byte, error)
}

// Open shows a screenshot in the lightbox, plays a recording in the system's
// player and shows any other file in its folder. A phone, which has no folders
// to show, offers the apps that take the file.
func Open(parent context.Context, st *state.AppState, a protocol.ThreadArtifact, loading *ui.Signal[bool]) {
	c, epoch := ui.Current(), st.HubEpoch()
	d, ok := st.PinHub().(downloader)
	if !ok {
		st.PushToast(state.ToastError, "Artifact unavailable", "Connect to the hub to open this file.")
		return
	}
	if a.Kind == protocol.ArtifactScreenshot {
		st.VisualRuntime.OpenImages([]visuals.ImageItem{{
			ID:    "artifact-" + a.SHA256,
			Title: a.FileName,
			Load: func() visuals.ImageLoader {
				return func(ctx context.Context) (visuals.LoadedImage, error) {
					data, err := d.DownloadArtifact(ctx, a.ThreadID, a.SHA256)
					if epoch != st.HubEpoch() {
						return visuals.LoadedImage{}, errors.New("this screenshot is from another hub")
					}
					if err == nil {
						err = verify(a, data)
					}
					return visuals.LoadedImage{Data: data}, err
				}
			},
		}}, 0)
		return
	}
	loading.Set(true)
	go func() {
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		defer cancel()
		data, err := d.DownloadArtifact(ctx, a.ThreadID, a.SHA256)
		var path string
		if err == nil {
			path, err = saveForSystem(a, data)
		}
		c.Post(func() {
			if parent.Err() != nil {
				return
			}
			loading.Set(false)
			if epoch != st.HubEpoch() {
				return
			}
			if err == nil {
				if a.Kind == protocol.ArtifactRecording {
					err = mygo.Shell.OpenPath(path)
				} else {
					err = mygo.Shell.RevealItem(path)
					if errors.Is(err, errors.ErrUnsupported) {
						err = mygo.Share(mygo.ShareOptions{Files: []string{path}})
					}
				}
			}
			if err != nil {
				st.PushToast(state.ToastError, "Could not open "+a.FileName, err.Error())
			}
		})
	}()
}

func verify(a protocol.ThreadArtifact, data []byte) error {
	if int64(len(data)) != a.SizeBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != a.SHA256 {
		return errors.New("artifact download failed integrity check")
	}
	return nil
}

// Never pass a hub token to an external app or launch an arbitrary downloaded
// executable. Only media with a known extension goes to a system player.
func saveForSystem(a protocol.ThreadArtifact, data []byte) (string, error) {
	if err := verify(a, data); err != nil {
		return "", err
	}
	if !filepath.IsLocal(a.FileName) || filepath.Base(a.FileName) != a.FileName {
		return "", errors.New("invalid filename")
	}
	if a.Kind == protocol.ArtifactRecording {
		switch strings.ToLower(filepath.Ext(a.FileName)) {
		case ".mov", ".webm", ".mp4":
		default:
			return "", errors.New("unsupported recording type")
		}
	}
	dir, err := os.MkdirTemp("", "nova-artifact-*")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, a.FileName)
	if err := os.WriteFile(path, data, 0600); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	// Give the system player time to open and seek within its private copy.
	time.AfterFunc(time.Hour, func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	})
	return path, nil
}
