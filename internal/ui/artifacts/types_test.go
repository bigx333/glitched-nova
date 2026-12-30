package artifacts

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestTypeOf(t *testing.T) {
	const bytes = "application/octet-stream" // what the hub says of most files
	for _, tc := range []struct {
		name, content string
		want          Type
	}{
		{"shot.png", "image/png", Media},
		{"SHOT.JPG", "", Media},
		{"logo.svg", bytes, Media},
		{"demo.webm", "video/webm", Media},
		{"voice.mp3", bytes, Media},
		{"voice", "audio/ogg; codecs=opus", Media},
		{"report.md", bytes, Markdown},
		{"NOTES.MARKDOWN", bytes, Markdown},
		{"notes", "text/markdown; charset=utf-8", Markdown},
		{"paper.pdf", bytes, Document},
		{"page.html", bytes, Document},
		{"coverage.txt", bytes, Document},
		{"build.log", bytes, Document},
		{"LICENSE", bytes, Document},
		{"notes", "text/plain", Document},
		{"main.go", bytes, Code},
		{"main.go", "text/plain", Code},
		{"app.ts", bytes, Code},
		{"data.json", bytes, Code},
		{"table.csv", "text/csv", Code},
		{"fix.patch", bytes, Code},
		{"Makefile", bytes, Code},
		{".env", bytes, Code},
		{"data", "application/json", Code},
		{"src.zip", bytes, Binary},
		{"src.tar.gz", bytes, Binary},
		{"nova.apk", bytes, Binary},
		{"Nova.dmg", bytes, Binary},
		{"setup.exe", bytes, Binary},
		{"archive", "application/zip", Binary},
		{"thing.xyz", bytes, Other},
		{"thing", "", Other},
		{"", "", Other},
	} {
		if got := TypeOf(protocol.ThreadArtifact{Kind: protocol.ArtifactFile, FileName: tc.name, ContentType: tc.content}); got != tc.want {
			t.Errorf("%q as %q is %v, want %v", tc.name, tc.content, got, tc.want)
		}
	}
	if got := TypeOf(protocol.ThreadArtifact{Kind: protocol.ArtifactRecording, FileName: "demo"}); got != Media {
		t.Errorf("a recording is %v", got)
	}
	for typ := Media; typ <= Other; typ++ {
		if typ.String() == "" {
			t.Errorf("type %d has no name", typ)
		}
	}
}

func TestDeleteNote(t *testing.T) {
	const url = " What was uploaded for a pull request stays online."
	for _, tc := range []struct {
		a    protocol.ThreadArtifact
		want string
	}{
		{protocol.ThreadArtifact{Kind: protocol.ArtifactScreenshot, SourcePath: "out/a.png"}, "This deletes the copy that Nova saved, not the original at out/a.png in the thread's folder. Scan won't add it again unless it changes."},
		{protocol.ThreadArtifact{Kind: protocol.ArtifactFile, SourcePath: "out/a.md", PublicURL: "https://x"}, "This deletes the copy that Nova saved, not the original at out/a.md in the thread's folder." + url},
		{protocol.ThreadArtifact{Kind: protocol.ArtifactFile}, "This deletes the copy that Nova saved. Nova knows of no other, and this can't be undone."},
	} {
		if got := deleteNote(tc.a); got != tc.want {
			t.Errorf("%+v:\n%s", tc.a, got)
		}
	}
}
