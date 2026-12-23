package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"testing"

	"glitched-nova/internal/protocol"
)

func capturePNG(t *testing.T, size int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, size, size))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestWorkspaceArtifactsGitSafety(t *testing.T) {
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
		return string(out)
	}
	git("init")
	id := "thread/../nested id:42"
	dir, err := OpenWorkspaceArtifacts(work, id)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if !regexp.MustCompile(`^[a-zA-Z0-9_-]+$`).MatchString(filepath.Base(dir.Name())) {
		t.Fatal(dir.Name())
	}
	if filepath.Join(work, ArtifactDirectory(id)) != dir.Name() {
		t.Fatal(dir.Name())
	}
	if err = dir.WriteFile("hello.png", capturePNG(t, 4), 0600); err != nil {
		t.Fatal(err)
	}
	rule, err := os.ReadFile(filepath.Join(work, ".nova", "artifacts", ".gitignore"))
	if err != nil || string(rule) != "*\n" {
		t.Fatalf("ignore rule %q, %v", rule, err)
	}
	if status := git("status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatal(status)
	}
	git("add", "-A")
	if staged := git("ls-files"); staged != "" {
		t.Fatal(staged)
	}
}

func TestThreadArtifactScanConcurrentDedupAndDeletion(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{WorktreePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := OpenWorkspaceArtifacts(th.WorktreePath, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	png1 := capturePNG(t, 4)
	for _, name := range []string{"a.png", "b.PNG", "not-automatic.log"} {
		if err = dir.WriteFile(name, png1, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.ScanThreadArtifacts(ctx, th); err != nil {
				t.Errorf("scan: %v", err)
			}
		})
	}
	wg.Wait()
	list, err := s.ListThreadArtifacts(ctx, protocol.ArtifactListParams{ThreadID: th.ID})
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	a := list[0]
	hash := fmt.Sprintf("%x", sha256.Sum256(png1))
	if a.SHA256 != hash || a.ContentType != "image/png" || a.Kind != protocol.ArtifactScreenshot || a.Status != protocol.ArtifactReady {
		t.Fatalf("metadata %+v", a)
	}
	blob := filepath.Join(s.DataDir(), "artifacts", th.ID, hash+".png")
	if data, err := os.ReadFile(blob); err != nil || !bytes.Equal(data, png1) {
		t.Fatalf("blob %s: %v", blob, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(blob)); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected temp files: %v %v", entries, err)
	}
	saved, op, err := s.SaveThreadArtifact(ctx, th, protocol.ArtifactSaveParams{Path: a.SourcePath, PublicURL: "https://cdn.example.com/a.png"})
	if err != nil || saved.ID != a.ID || op != protocol.HintUpdate || saved.Status != protocol.ArtifactUploaded {
		t.Fatalf("uploaded=%+v err=%v", saved, err)
	}
	if err := dir.WriteFile("a.png", capturePNG(t, 5), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := s.ScanThreadArtifacts(ctx, th)
	if err != nil || len(res.Artifacts) != 1 || res.Artifacts[0].ID == a.ID {
		t.Fatalf("changed: %+v %v", res, err)
	}
	if _, err = s.DeleteThreadArtifact(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(blob); !os.IsNotExist(err) {
		t.Fatalf("blob survived deletion: %v", err)
	}
	if res, err = s.ScanThreadArtifacts(ctx, th); err != nil || len(res.Artifacts) != 0 {
		t.Fatalf("resurrected: %+v %v", res, err)
	}
	if _, err = dir.Stat("b.PNG"); err != nil {
		t.Fatalf("source disappeared: %v", err)
	}
	if _, op, err = s.SaveThreadArtifact(ctx, th, protocol.ArtifactSaveParams{Path: filepath.Join(dir.Name(), "b.PNG")}); err != nil || op != protocol.HintInsert {
		t.Fatalf("explicit restore: %s %v", op, err)
	}
}

func TestArtifactInputGuards(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	work := t.TempDir()
	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{WorktreePath: work})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := OpenWorkspaceArtifacts(work, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	external := filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(external, capturePNG(t, 3), 0600); err != nil {
		t.Fatal(err)
	}
	if err := dir.Symlink(external, "escape.png"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(external), filepath.Join(work, "portal")); err != nil {
		t.Fatal(err)
	}
	for name, limit := range map[string]int64{"oversize.png": protocol.MaxScreenshotBytes, "oversize.mp4": protocol.MaxRecordingBytes, "oversize.log": protocol.MaxArtifactFileBytes, "empty.txt": -1} {
		f, err := dir.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(limit + 1); err != nil {
			t.Fatal(err)
		}
		f.Close()
		if _, _, err = s.SaveThreadArtifact(ctx, th, protocol.ArtifactSaveParams{Path: filepath.Join(dir.Name(), name)}); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	b64 := base64.StdEncoding.EncodeToString(capturePNG(t, 2))
	for _, p := range []protocol.ArtifactSaveParams{
		{Path: external}, {Path: "portal/outside.png"}, {Path: "../outside.png"}, {Path: filepath.Join(dir.Name(), "escape.png")},
		{Path: "portal/../missing.txt"}, {FileName: "../a.png", ContentBase64: b64}, {FileName: "a.jpg", ContentBase64: b64},
		{FileName: "a.png", ContentBase64: "%%%%"}, {FileName: "a.bmp", ContentBase64: b64, Kind: protocol.ArtifactScreenshot},
		{FileName: "a.avi", ContentBase64: b64, Kind: protocol.ArtifactRecording}, {FileName: "a.mov", ContentBase64: b64},
		{FileName: "a.webm", ContentBase64: b64}, {FileName: "a.mp4", ContentBase64: b64}, {FileName: "a.png", ContentBase64: b64, Kind: protocol.ArtifactFile},
		{FileName: "a.png\nheader", ContentBase64: b64}, {FileName: "a.png", ContentBase64: b64, Path: "a.png"},
	} {
		if _, _, err := s.SaveThreadArtifact(ctx, th, p); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	if res, err := s.ScanThreadArtifacts(ctx, th); err != nil || len(res.Artifacts) != 0 || len(res.Skipped) != 3 {
		t.Fatalf("scan: %+v %v", res, err)
	}
	other := t.TempDir()
	if err := os.Symlink(filepath.Dir(external), filepath.Join(other, ".nova")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenWorkspaceArtifacts(other, th.ID); err == nil {
		t.Fatal("followed symlinked .nova")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(external), "artifacts")); !os.IsNotExist(err) {
		t.Fatal("wrote outside workspace")
	}
}

func TestAutomaticRecordingDurations(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	th, err := s.CreateThread(ctx, protocol.ThreadCreateParams{WorktreePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := OpenWorkspaceArtifacts(th.WorktreePath, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	// One ISO movie header with timescale 1000 and duration 1250, and an
	// EBML Segment.Info.Duration of 1250 ticks at the default scale.
	movie := "\x00\x00\x00\x24moov\x00\x00\x00\x1cmvhd" + string(make([]byte, 12)) + "\x00\x00\x03\xe8\x00\x00\x04\xe2"
	for name, data := range map[string]string{
		"test.mp4":  "\x00\x00\x00\x10ftypisom\x00\x00\x02\x00" + movie,
		"test.mov":  "\x00\x00\x00\x10ftypqt  \x00\x00\x02\x00" + movie,
		"test.webm": "\x1a\x45\xdf\xa3\x87\x42\x82\x84webm\x18\x53\x80\x67\xff\x15\x49\xa9\x66\x87\x44\x89\x84\x44\x9c\x40\x00",
	} {
		if err := dir.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.ScanThreadArtifacts(ctx, th)
	if err != nil || len(res.Artifacts) != 3 {
		t.Fatalf("scan %+v %v", res, err)
	}
	for _, a := range res.Artifacts {
		if a.DurationSeconds != 1.25 || a.Kind != protocol.ArtifactRecording {
			t.Fatalf("duration %+v", a)
		}
	}
}
