package git

import (
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestFormatPRArtifactsSection(t *testing.T) {
	t.Parallel()
	body := "Original PR\n\n## Tests\n\nPassed"
	var artifacts []protocol.ThreadArtifact
	for _, link := range []string{"", "/api/artifacts/thread/sha", "file:///private/shot.png", "http://127.0.0.1:8080/a", "http://127.1/a", "http://localhost./x", "http://[::1]/", "http://[::ffff:127.0.0.1]/", "http://10.0.0.1/", "http://192.168.1.1/", "https://localhost/a", "https://hub.local/a", "http://100.64.0.7/a", "https://user:pass@example.com/a", "https://example.com/a?token=secret", "https://cdn.example.com/a>\n<!-- nova-artifacts:end -->"} {
		artifacts = append(artifacts, protocol.ThreadArtifact{Kind: protocol.ArtifactScreenshot, FileName: "private.png", PublicURL: link})
	}
	if got := FormatPRArtifactsSection(body, artifacts); got != body {
		t.Fatalf("private URL escaped: %s", got)
	}
	for i := range protocol.MaxPRScreenshots + 1 {
		artifacts = append(artifacts, protocol.ThreadArtifact{Kind: protocol.ArtifactScreenshot, FileName: "a](b).png", PublicURL: fmt.Sprintf("https://cdn.example.com/%d.png", i)})
	}
	artifacts = append(artifacts, protocol.ThreadArtifact{Kind: protocol.ArtifactRecording, FileName: "recording.mov", PublicURL: "https://cdn.example.com/movie.mov"})
	got := FormatPRArtifactsSection(body, artifacts)
	if !strings.HasPrefix(got, body) || strings.Contains(got, "private") || strings.Count(got, "![") != protocol.MaxPRScreenshots || !strings.Contains(got, "## Screenshots") || !strings.Contains(got, "## Artifacts") || !strings.Contains(got, `a\](b).png`) {
		t.Fatal(got)
	}
	if again := FormatPRArtifactsSection(got, artifacts); again != got {
		t.Fatal(again)
	}
	got = FormatPRArtifactsSection(got+"\nAfter", artifacts[len(artifacts)-1:])
	if !strings.HasSuffix(got, "\nAfter") || strings.Contains(got, "Screenshots") || strings.Count(got, artifactsStart) != 1 || strings.Count(got, artifactsEnd) != 1 {
		t.Fatal(got)
	}
}
