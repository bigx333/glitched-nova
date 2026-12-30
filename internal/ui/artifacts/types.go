package artifacts

import (
	"mime"
	"path/filepath"
	"strings"

	"glitched-nova/internal/protocol"
)

// Type is what the lists of artifacts filter by. Each artifact is of one.
type Type uint8

const (
	Media    Type = iota + 1 // images, video and audio
	Markdown                 // the notes and reports that agents write
	Document                 // other things to read: PDF, HTML, text, logs
	Code                     // source, data and diffs
	Binary                   // archives, packages and programs
	Other
)

var typeNames = [...]string{Media: "Media", Markdown: "Markdown", Document: "Docs", Code: "Code", Binary: "Binaries", Other: "Other"}

func (t Type) String() string { return typeNames[t] }

var typeOfExt = func() map[string]Type {
	out := make(map[string]Type)
	for t, exts := range map[Type]string{
		Media:    "png jpg jpeg gif webp svg heic heif avif bmp tif tiff ico mp4 m4v webm mov mkv avi mp3 m4a aac wav ogg oga opus flac",
		Markdown: "md markdown mdx mdown mkd",
		Document: "pdf html htm txt text log rtf doc docx odt ppt pptx odp pages epub tex rst adoc asciidoc org",
		Code: "go js mjs cjs jsx ts mts cts tsx py rb rs java kt kts swift c h cc cpp cxx hpp m mm cs php pl lua r scala dart zig ex exs erl hs clj vue svelte " +
			"css scss sass less sh bash zsh fish ps1 bat cmd sql graphql gql proto kage glsl wgsl tf gradle cmake mk nix ipynb " +
			"json jsonl ndjson json5 csv tsv yaml yml toml ini cfg conf env xml plist xls xlsx ods parquet lock mod sum diff patch",
		Binary: "zip tar gz tgz bz2 tbz2 xz txz zst 7z rar jar war aar apk aab ipa dmg pkg deb rpm msi exe appimage iso img bin dll so dylib a o wasm sqlite sqlite3 db",
	} {
		for _, ext := range strings.Fields(exts) {
			out["."+ext] = t
		}
	}
	return out
}()

var typeOfName = map[string]Type{
	"makefile": Code, "dockerfile": Code, "containerfile": Code, "justfile": Code, "gemfile": Code, "rakefile": Code,
	"readme": Document, "license": Document, "changelog": Document, "notice": Document, "authors": Document,
}

// TypeOf tells the type of a by its name. What its content is comes first only
// for pictures and sound, since .ts is TypeScript as well as video, and last
// for the rest: the hub calls every other file a stream of bytes.
func TypeOf(a protocol.ThreadArtifact) Type {
	content, _, _ := mime.ParseMediaType(a.ContentType)
	major, _, _ := strings.Cut(content, "/")
	if a.Kind == protocol.ArtifactScreenshot || a.Kind == protocol.ArtifactRecording || major == "image" || major == "video" || major == "audio" {
		return Media
	}
	name := strings.ToLower(a.FileName)
	if t, ok := typeOfExt[filepath.Ext(name)]; ok {
		return t
	}
	if t, ok := typeOfName[name]; ok {
		return t
	}
	if strings.Contains(name, ".so.") { // libnova.so.1
		return Binary
	}
	switch content {
	case "text/markdown", "text/x-markdown":
		return Markdown
	case "application/json", "application/xml", "text/csv", "text/x-diff", "text/x-patch", "text/css", "text/javascript", "application/javascript":
		return Code
	case "application/zip", "application/gzip", "application/x-tar", "application/x-7z-compressed", "application/vnd.android.package-archive", "application/x-executable", "application/x-mach-binary":
		return Binary
	case "application/pdf":
		return Document
	}
	if major == "text" {
		return Document
	}
	return Other
}
