package mobile

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/visuals"
)

// filesHub has the files and artifacts of every thread.
type filesHub struct {
	*mockMobileBackend
	at        sync.Mutex
	files     map[string]string
	crew      map[string]string // what is in crewFolder instead
	err       error
	calls     []string
	during    func() // runs once, while the hub answers
	writes    []protocol.FSWriteParams
	cut       string // a file that is too long
	saving    func() // runs once, after a file was written and before the hub answers
	artifacts []protocol.ThreadArtifact
}

const crewFolder = "/srv/wt/crew-1"

func (h *filesHub) in(root string) map[string]string {
	if root == crewFolder && h.crew != nil {
		return h.crew
	}
	return h.files
}

func (h *filesHub) Call(ctx context.Context, method string, params, result any) error {
	h.at.Lock()
	defer h.at.Unlock()
	if during := h.during; during != nil && (method == protocol.MethodFSList || method == protocol.MethodSearchFiles) {
		h.during = nil
		defer during()
	}
	switch p := params.(type) {
	case protocol.FSListParams:
		h.calls = append(h.calls, "list "+p.RelPath)
		if h.err != nil {
			return h.err
		}
		found := map[string]protocol.FileEntry{}
		for name, text := range h.files {
			rel := name
			if p.RelPath != "" {
				var in bool
				if rel, in = strings.CutPrefix(name, p.RelPath+"/"); !in {
					continue
				}
			}
			first, _, dir := strings.Cut(rel, "/")
			found[first] = protocol.FileEntry{Name: first, Path: path.Join(p.RelPath, first), IsDir: dir, Size: int64(len(text))}
		}
		var out []protocol.FileEntry
		for _, e := range found {
			out = append(out, e)
		}
		return copyJSON(protocol.FSListResult{Entries: out}, result)
	case protocol.FSReadParams:
		h.calls = append(h.calls, "read "+p.RelPath)
		text, ok := h.in(p.RootPath)[p.RelPath] // the hub takes no absolute paths
		if h.err != nil {
			return h.err
		} else if !ok {
			return &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "no such file"}
		}
		fc := protocol.FileContent{Path: p.RelPath, Kind: "text", Content: text, Size: int64(len(text)), SHA256: digest(text)}
		if strings.HasSuffix(p.RelPath, ".bin") {
			fc.Kind, fc.Content, fc.Base64, fc.MimeType = "binary", "", "AAEC", "application/octet-stream"
		}
		fc.Truncated = p.RelPath == h.cut
		return copyJSON(fc, result)
	case protocol.FSPathParams:
		if h.err != nil {
			return h.err
		}
		if _, ok := h.in(p.RootPath)[p.RelPath]; !ok && method == protocol.MethodFSStat {
			return &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "no such file"}
		}
		return nil
	case protocol.FSWriteParams:
		h.writes = append(h.writes, p)
		was, ok := h.in(p.RootPath)[p.RelPath]
		switch {
		case h.err != nil:
			return h.err
		case p.CreateOnly && ok:
			return &protocol.RPCError{Code: protocol.ErrCodeAlreadyExists, Message: "there is one"}
		case p.ExpectedSHA != "" && (!ok || p.ExpectedSHA != digest(was)):
			return &protocol.RPCError{Code: protocol.ErrCodeConflict, Message: "changed"}
		}
		h.in(p.RootPath)[p.RelPath] = p.Content
		if saving := h.saving; saving != nil {
			h.saving = nil
			h.at.Unlock()
			saving()
			h.at.Lock()
		}
		return copyJSON(protocol.FSWriteResult{SHA256: digest(p.Content)}, result)
	case protocol.SearchFilesParams:
		if h.err != nil {
			return h.err
		}
		var res protocol.SearchResult
		for name := range h.files {
			if strings.Contains(strings.ToLower(name), strings.ToLower(p.Query)) {
				res.Files = append(res.Files, name)
			}
		}
		slices.Sort(res.Files)
		return copyJSON(res, result)
	case protocol.ArtifactListParams:
		return copyJSON(protocol.ArtifactListResult{Artifacts: h.artifacts}, result)
	case protocol.ArtifactScanParams:
		h.artifacts = append(h.artifacts, protocol.ThreadArtifact{ID: "new", ThreadID: p.ThreadID, Kind: protocol.ArtifactFile, FileName: "coverage.txt", SizeBytes: 2048})
		return copyJSON(protocol.ArtifactListResult{Artifacts: h.artifacts}, result)
	case protocol.ArtifactDeleteParams:
		h.artifacts = slices.DeleteFunc(h.artifacts, func(a protocol.ThreadArtifact) bool { return a.ID == p.ID })
		return nil
	}
	return h.mockMobileBackend.Call(ctx, method, params, result)
}

func digest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func (h *filesHub) DownloadArtifact(context.Context, string, string) ([]byte, error) {
	return testPhoto(400, 300), nil
}

func sampleFiles() map[string]string {
	var long strings.Builder
	long.WriteString("package ui\n\n// Row draws one thread of the list, and keeps its height while the title is measured again.\nfunc Row(st *State, id string) {\n")
	for i := range 200 {
		fmt.Fprintf(&long, "\tdraw(%d) // step %d\n", i, i)
	}
	long.WriteString("}\n")
	return map[string]string{
		"README.md":            "# Capy swarm\n\nRead the [guide](docs/guide.md) first.\n\n| Part | State |\n|---|---|\n| Phone | done |\n",
		"docs/guide.md":        "# Guide\n\nThe rows are in [row.go](../internal/ui/row.go#L120), next to [the plan](plan.md).\n",
		"docs/plan.md":         "# Plan\n\nShip it.\n",
		"internal/ui/row.go":   long.String(),
		"internal/ui/shot.png": "x",
		"build.csv":            "name,seconds,runs,machine\nunit,42,3,hub\nrace,610,1,boat-worker\n",
		"firmware.bin":         "x",
		"go.mod":               "module capy\n",
	}
}

func filesPhone(t *testing.T) (*filesHub, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	hub := &filesHub{mockMobileBackend: &mockMobileBackend{}, files: sampleFiles()}
	st := seededAppState(hub.mockMobileBackend, &mockMobileHubs{})
	st.Backend = hub
	rt := visuals.NewRuntime(visuals.RuntimeConfig{})
	t.Cleanup(rt.Close)
	st.VisualRuntime = rt
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := ui.NewTester(func() {
		rt.AttachFactory(nil, ui.Current().Post) // images load on goroutines
		RootView(st, sh)
	}, 390, 844)
	t.Cleanup(tt.Close)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	return hub, st, sh, tt
}

func shows(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	for range 100 {
		if _, ok := tt.Find(label); ok {
			return
		}
		time.Sleep(2 * time.Millisecond)
		tt.Advance(16 * time.Millisecond)
	}
	t.Fatalf("no %q; texts=%q", label, tt.Texts())
}

// The files are reached from the menu of a thread, a folder at a time, and back
// leads up again and to the chat.
func TestFilesOfAThread(t *testing.T) {
	_, st, sh, tt := filesPhone(t)
	sh.DraftText = "half written"
	sh.Sync()
	press(t, tt, "Thread menu")
	press(t, tt, "Files")
	wantTexts(t, tt, "Files", "capy-swarm", "docs", "README.md")
	if d, r := findRect(t, tt, "internal"), findRect(t, tt, "build.csv"); d.Y > r.Y {
		t.Error("a file is above the folders")
	}
	press(t, tt, "internal")
	press(t, tt, "ui")
	wantTexts(t, tt, "capy-swarm/internal/ui", "row.go")
	press(t, tt, "row.go")
	wantTexts(t, tt, "row.go", "capy-swarm/internal/ui/row.go")
	if _, ok := tt.Find("Preview"); ok {
		t.Error("a Go file has no preview")
	}
	for _, want := range []string{"internal/ui", "internal", ""} {
		back(tt)
		if at := sh.shownFile(); at.path != want || at.thread != "th-1" {
			t.Fatalf("back led to %+v, want %q", at, want)
		}
	}
	back(tt)
	if sh.ActiveThreadID != "th-1" || sh.DraftText != "half written" {
		t.Fatalf("back led to chat %q with the draft %q", sh.ActiveThreadID, sh.DraftText)
	}
	advanceFrames(tt, 100*time.Millisecond)
	press(t, tt, "Thread menu")
	press(t, tt, "Files")
	if len(sh.openedFiles) != 1 {
		t.Errorf("holds %d items", len(sh.openedFiles))
	}
	_ = st
}

// A link in a reply opens the file at its line, and an image in the lightbox. A
// Markdown file links to files next to it.
// CHAT-34. Follow a link in the reply itself.
func TestFileLinks(t *testing.T) {
	_, st, sh, tt := filesPhone(t)
	open := func(dest string) { sh.MarkdownOpts.OnLink(dest); advanceFrames(tt, 200*time.Millisecond) }

	st.ActiveMessages["th-1"] = []protocol.Message{{
		ID: "link", ThreadID: "th-1", Role: agent, Status: "complete", Text: "See [the row](internal/ui/row.go#L120).",
	}}
	st.TouchThreadMessages("th-1")
	tt.Frame()
	link, ok := tt.AccessByRole(ui.RoleLink, "the row")
	if !ok {
		t.Fatal("no file link in the reply")
	}
	tapRect(tt, link.Bounds)
	settle(tt)
	if at := sh.shownFile(); at != (fileAt{thread: "th-1", path: "internal/ui/row.go", file: true, line: 120}) {
		t.Fatalf("opened %+v", at)
	}
	if code := sh.openedFiles[sh.Page.ID].code; code.Buffer.Pos(code.Cursor()).Line != 119 {
		t.Errorf("the cursor is at %d", code.Cursor())
	}
	back(tt)

	open("file:/srv/repos/capy-swarm/README.md")
	wantTexts(t, tt, "README.md", "Capy swarm")
	open("docs/guide.md")
	wantTexts(t, tt, "Guide")
	open("plan.md")
	wantTexts(t, tt, "Ship it.")
	back(tt)
	open("../internal/ui/row.go:7")
	if at := sh.shownFile(); at.path != "internal/ui/row.go" || at.line != 7 {
		t.Fatalf("opened %+v", at)
	}

	open("shot.png")
	if !st.VisualRuntime.Lightbox.Open.Peek() || sh.shownFile().path != "internal/ui/row.go" {
		t.Error("an image opens in the lightbox")
	}
	st.VisualRuntime.Lightbox.Open.Set(false)
	open("/srv/repos/capy-swarm/internal/ui/shot.png")
	if imgs := st.VisualRuntime.Lightbox.Images.Peek(); imgs[0].ID != "file-th-1--internal/ui/shot.png" {
		t.Errorf("an absolute path opens %q", imgs[0].ID)
	}
	st.VisualRuntime.Lightbox.Open.Set(false)

	if dest, ok := sh.MarkdownOpts.CodeLink("internal/ui/row.go:7"); !ok || dest != "file:internal/ui/row.go:7" {
		t.Errorf("a path in code leads to %q", dest)
	}
	sh.openTab(TabIssues)
	if _, ok := sh.MarkdownOpts.CodeLink("internal/ui/row.go:7"); ok {
		t.Error("an issue has no files to open")
	}
}

func TestFileViews(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	open := func(p string) {
		st.OpenWorkspaceFile("th-1", p, 0)
		advanceFrames(tt, 200*time.Millisecond)
	}
	open("README.md")
	wantTexts(t, tt, "Capy swarm", "Phone")
	press(t, tt, "Edit")
	if _, ok := tt.Find("Capy swarm"); ok {
		t.Error("the preview still shows")
	}
	open("build.csv")
	wantTexts(t, tt, "seconds", "boat-worker")
	open("firmware.bin")
	wantTexts(t, tt, "Binary or media file")
	open("gone.go")
	wantTexts(t, tt, "Could not load gone.go", "no such file")
	hub.files["gone.go"] = "package back\n"
	press(t, tt, "Retry")
	f := sh.openedFiles[sh.Page.ID]
	if f.code.Buffer.String() != "package back\n" {
		t.Fatalf("shows %q", f.code.Buffer.String())
	}

	// What can't be read again stays, with the reason.
	hub.err = errors.New("the disk is gone")
	press(t, tt, "Reload file")
	wantTexts(t, tt, "the disk is gone", "gone.go")
	if !f.loaded.Peek() {
		t.Error("the text went away")
	}
}

func TestFilterFiles(t *testing.T) {
	_, _, sh, tt := filesPhone(t)
	sh.openFiles("th-1")
	advanceFrames(tt, 200*time.Millisecond)
	press(t, tt, "Filter files")
	tt.Type("row")
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "row.go", "internal/ui")
	if _, ok := tt.Find("README.md"); ok {
		t.Error("README.md doesn't match")
	}
	press(t, tt, "row.go, internal/ui")
	if sh.shownFile().path != "internal/ui/row.go" {
		t.Fatalf("opened %+v", sh.shownFile())
	}
	back(tt)
	wantTexts(t, tt, "row.go", "internal/ui")
	press(t, tt, "Clear filter")
	wantTexts(t, tt, "README.md")
	press(t, tt, "Filter files")
	tt.Type("nothing like it")
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "No matching files")
}

// A sleeping machine isn't asked, and is once it is awake.
func TestFilesOfASleepingMachine(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	st.Threads[0].HostID = "host-boat-1"
	st.Sandboxes[0].State = "stopped"
	st.Touch(state.DomainThreads, state.DomainData)
	sh.openFiles("th-1")
	advanceFrames(tt, 200*time.Millisecond)
	if !st.BoatHostStatus("host-boat-1").DeferReads || len(hub.calls) > 0 {
		t.Fatalf("status %+v, asked %q", st.BoatHostStatus("host-boat-1"), hub.calls)
	}
	wantTexts(t, tt, "Machine is sleeping")
	st.Sandboxes[0].State = "running"
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "README.md")

	st.Sandboxes[0].State = "stopped"
	st.Touch(state.DomainData)
	press(t, tt, "Filter files")
	tt.Type("row")
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "Could not search", "Machine is sleeping.")
}

// Crew that the app knows only from its Captain's roster has files too, and
// another hub has none of them.
func TestFilesOfCrewAndAnotherHub(t *testing.T) {
	_, st, sh, tt := filesPhone(t)
	st.CaptainRosters = map[string][]protocol.Thread{"cap-1": {{ID: "crew-1", Title: "Crew", CaptainID: "cap-1", ProjectID: "proj-1", WorktreePath: "/srv/wt/crew-1"}}}
	st.Touch(state.DomainThreads)
	sh.openFiles("crew-1")
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "crew-1", "README.md")

	st.ResetForHubSwitch()
	st.Touch(state.DomainConnection)
	tt.Frame()
	advanceFrames(tt, 200*time.Millisecond)
	if sh.Page != (PageRef{}) || len(sh.trail) != 0 {
		t.Fatalf("still shows %+v, with %v behind", sh.Page, sh.trail)
	}
}

// What a thread's old folder answers after the thread moved doesn't show.
func TestFilesOfAThreadThatMoves(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	st.Sandboxes[0].State = "stopped"
	moves := func() {
		st.Threads[0].HostID = "host-boat-1"
		sh.openedFiles[sh.Page.ID].follow(st)
	}
	hub.during = moves
	sh.openFiles("th-1")
	advanceFrames(tt, 200*time.Millisecond)
	f := sh.openedFiles[sh.Page.ID]
	if len(hub.calls) != 1 || f.loaded.Peek() {
		t.Fatalf("asked %q, shows %d files", hub.calls, len(f.entries))
	}
	wantTexts(t, tt, "Machine is sleeping")

	st.Threads[0].HostID = "local"
	st.Touch(state.DomainThreads)
	advanceFrames(tt, 200*time.Millisecond)
	wantTexts(t, tt, "README.md")
	hub.during = moves
	press(t, tt, "Filter files")
	tt.Type("r")
	advanceFrames(tt, 200*time.Millisecond)
	if found := f.found.Peek(); len(found.files) > 0 {
		t.Fatalf("found %q in the old folder", found.files)
	}
	st.Sandboxes[0].State = "running"
	st.Touch(state.DomainData)
	advanceFrames(tt, 200*time.Millisecond)
	if found := f.found.Peek(); found.query != "r" || len(found.files) == 0 {
		t.Fatalf("found %+v on the new machine", found)
	}
}

func TestTableTooLarge(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	for name, text := range map[string]string{
		"wide.csv":  strings.Repeat("a,", 100_000) + "a\n1\n",
		"long.csv":  "a,b\n" + strings.Repeat("1,2\n", 6000),
		"short.csv": "a\n" + strings.Repeat("1\n", 200_000) + "\"", // stops before the error at its end
		"heavy.csv": "a,b\n1," + strings.Repeat("x", 600<<10) + "\n",
	} {
		hub.files[name] = text
		st.OpenWorkspaceFile("th-1", name, 0)
		advanceFrames(tt, 200*time.Millisecond)
		wantTexts(t, tt, "This file is too large to show as a table here.")
		if _, ok := tt.Find("Table"); ok || sh.openedFiles[sh.Page.ID].code.Buffer.Len() != len(text) {
			t.Errorf("%s: want its text only", name)
		}
	}
}

func TestLongFolder(t *testing.T) {
	hub, _, sh, tt := filesPhone(t)
	hub.files = map[string]string{}
	for i := range 450 {
		hub.files[fmt.Sprintf("f%03d.txt", i)] = ""
	}
	sh.openFiles("th-1")
	advanceFrames(tt, 200*time.Millisecond)
	for _, more := range []string{"Show 200 more", "Show 50 more"} {
		sh.scroll.ScrollTo(0, sh.scroll.MaxY())
		advanceFrames(tt, 200*time.Millisecond)
		press(t, tt, more)
	}
	wantTexts(t, tt, "f449.txt")
}

func TestArtifactsOfAThread(t *testing.T) {
	hub, st, sh, tt := filesPhone(t)
	shot := testPhoto(400, 300)
	hub.artifacts = []protocol.ThreadArtifact{
		{ID: "a1", ThreadID: "th-1", Kind: protocol.ArtifactScreenshot, FileName: "menu.png", SizeBytes: int64(len(shot)), SHA256: fmt.Sprintf("%x", sha256.Sum256(shot))},
		{ID: "a2", ThreadID: "th-1", Kind: protocol.ArtifactRecording, FileName: "scroll.mp4", SizeBytes: 3 << 20, DurationSeconds: 71},
	}
	press(t, tt, "Thread menu")
	press(t, tt, "Artifacts")
	shows(t, tt, "menu.png")
	wantTexts(t, tt, "Recording · 3.0 MiB · 1:11")

	press(t, tt, "Open menu.png")
	if !st.VisualRuntime.Lightbox.Open.Peek() {
		t.Fatal("a screenshot opens in the lightbox")
	}
	st.VisualRuntime.Lightbox.Open.Set(false)
	advanceFrames(tt, time.Second)

	press(t, tt, "Scan the thread’s artifacts folder")
	shows(t, tt, "coverage.txt")

	press(t, tt, "Delete menu.png")
	shows(t, tt, `Delete "menu.png"?`)
	wantTexts(t, tt, "This deletes the copy that Nova saved, and can't be undone. Scan won't add this version again.")
	press(t, tt, "Cancel")
	advanceFrames(tt, time.Second)
	if len(hub.artifacts) != 3 {
		t.Fatal("deleted without a yes")
	}
	press(t, tt, "Delete menu.png")
	press(t, tt, "Delete")
	for range 100 {
		if _, ok := tt.Find("menu.png"); !ok {
			break
		}
		time.Sleep(2 * time.Millisecond)
		tt.Frame()
	}
	if len(hub.artifacts) != 2 {
		t.Fatalf("has %+v", hub.artifacts)
	}
	back(tt)
	if sh.ActiveThreadID != "th-1" {
		t.Fatalf("back led to %q", sh.ActiveThreadID)
	}
}

// A type is offered while there is a file of it; a tap on the one that is on
// shows everything again.
func TestArtifactFilterOnThePhone(t *testing.T) {
	hub, _, _, tt := filesPhone(t)
	for i, name := range []string{"a.md", "b.zip", "c.md", "d.md", "e.md", "f.md", "g.md", "h.md"} {
		hub.artifacts = append(hub.artifacts, protocol.ThreadArtifact{ID: fmt.Sprint("a", i), ThreadID: "th-1", Kind: protocol.ArtifactFile, FileName: name, SizeBytes: 1})
	}
	press(t, tt, "Thread menu")
	press(t, tt, "Artifacts")
	shows(t, tt, "b.zip")
	has := func(name string, want bool) {
		t.Helper()
		advanceFrames(tt, time.Second)
		if _, ok := tt.Find(name); ok != want {
			t.Fatalf("%s shows: %v, want %v; %q", name, ok, want, tt.Texts())
		}
	}
	has("f.md", false)
	press(t, tt, "Show more (3 left)")
	has("h.md", true)
	press(t, tt, "Show less")
	has("Media", false)
	press(t, tt, "Binaries artifacts, 1")
	has("a.md", false)
	has("b.zip", true)
	press(t, tt, "Binaries artifacts, 1")
	has("a.md", true)
	press(t, tt, "Binaries artifacts, 1")
	press(t, tt, "Delete b.zip")
	press(t, tt, "Delete")
	shows(t, tt, "a.md")
	has("b.zip", false)
	has("Binaries", false)
	has("Markdown", false)
}

// With every type on a small phone the last one is a swipe away, and the filter
// stays there when the list changes.
func TestArtifactFilterScrolls(t *testing.T) {
	hub, st, _, tt := filesPhone(t)
	tt.Resize(320, 640)
	for i, name := range []string{"a.png", "b.md", "c.txt", "d.go", "e.zip", "f"} {
		hub.artifacts = append(hub.artifacts, protocol.ThreadArtifact{ID: fmt.Sprint("a", i), ThreadID: "th-1", Kind: protocol.ArtifactFile, FileName: name, SizeBytes: 1})
	}
	press(t, tt, "Thread menu")
	press(t, tt, "Artifacts")
	shows(t, tt, "a.png")
	at := func(name string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(name)
		if !ok {
			t.Fatalf("no %s in %q", name, tt.Texts())
		}
		return r
	}
	if r := at("Other artifacts, 1"); r.X < 320 {
		t.Fatalf("all types fit: %+v", r)
	}
	first := at("Media artifacts, 1")
	tt.Scroll(ui.Point{X: 160, Y: first.Y + first.H/2}, 1000, 0)
	advanceFrames(tt, time.Second)
	if r := at("Other artifacts, 1"); r.X < 0 || r.X+r.W > 320 {
		t.Fatalf("Other is out of reach at %+v", r)
	}
	press(t, tt, "Other artifacts, 1")
	hub.artifacts = append(slices.Clone(hub.artifacts), protocol.ThreadArtifact{ID: "g", ThreadID: "th-1", Kind: protocol.ArtifactFile, FileName: "g", SizeBytes: 1})
	st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreadArtifacts, Scopes: protocol.HintScopes{ThreadID: "th-1"}})
	shows(t, tt, "Other artifacts, 2")
	advanceFrames(tt, time.Second)
	if r := at("Other artifacts, 2"); r.X < 0 || r.X+r.W > 320.5 {
		t.Fatalf("the filter went back: Other is at %+v", r)
	}
	wantNoTexts(t, tt, "a.png")
	wantTexts(t, tt, "f", "g")
}

func fileScenes() []mobileScene {
	var out []mobileScene
	for _, w := range []float32{320, 390, 430} {
		scene := func(name string, setup func(*mobileGallery, *filesHub)) {
			out = append(out, mobileScene{name: fmt.Sprintf("files-%s-%.0f", name, w), setup: func(g *mobileGallery) {
				hub := &filesHub{mockMobileBackend: g.be, files: sampleFiles()}
				g.st.Backend = hub
				g.tt.Resize(w, 640)
				openChat(galWorking)(g)
				g.settle()
				setup(g, hub)
				g.settle()
			}})
		}
		file := func(p string, line int) func(*mobileGallery, *filesHub) {
			return func(g *mobileGallery, _ *filesHub) { g.st.OpenWorkspaceFile(galWorking, p, line) }
		}
		scene("menu", func(g *mobileGallery, _ *filesHub) { g.tap("Thread menu") })
		scene("root", func(g *mobileGallery, _ *filesHub) { g.sh.openFiles(galWorking) })
		scene("folder", func(g *mobileGallery, _ *filesHub) {
			g.sh.openPage(filesPage, fileAt{thread: galWorking, path: "internal/ui"}.id())
		})
		scene("found", func(g *mobileGallery, _ *filesHub) {
			g.sh.openFiles(galWorking)
			g.settle()
			g.sh.openedFiles[g.sh.Page.ID].filter.Set("o")
		})
		scene("failed", func(g *mobileGallery, h *filesHub) {
			h.err = context.DeadlineExceeded
			g.sh.openFiles(galWorking)
		})
		scene("code", file("internal/ui/row.go", 0))
		scene("line", file("internal/ui/row.go", 120))
		scene("markdown", file("README.md", 0))
		scene("table", file("build.csv", 0))
		scene("binary", file("firmware.bin", 0))
		edited := func(g *mobileGallery, h *filesHub, name string) {
			file(name, 1)(g, h)
			g.settle()
			d := perHub(g.sh, newFilesUI).open[g.sh.openedFiles[g.sh.Page.ID].slot()]
			d.Buffer.Set("# Plan\n\nShip it on Friday.\n")
		}
		scene("edited", func(g *mobileGallery, h *filesHub) { edited(g, h, "docs/plan.md") })
		scene("conflict", func(g *mobileGallery, h *filesHub) {
			edited(g, h, "docs/plan.md")
			g.settle()
			h.files["docs/plan.md"] = "theirs"
			g.tap("Save")
		})
		scene("gone", func(g *mobileGallery, h *filesHub) {
			edited(g, h, "docs/plan.md")
			g.settle()
			delete(h.files, "docs/plan.md")
			g.tap("Reload file")
		})
		scene("unsaved-asleep", func(g *mobileGallery, h *filesHub) {
			edited(g, h, "docs/plan.md")
			for i := range g.st.Threads {
				if g.st.Threads[i].ID == galWorking {
					g.st.Threads[i].HostID = "host-boat-1"
				}
			}
			g.st.Sandboxes = []protocol.SandboxInstance{{ID: "sb-1", HostID: "host-boat-1", ProviderID: protocol.SandboxProviderBoat, State: "stopped"}}
			g.st.Touch(state.DomainThreads, state.DomainData)
			g.sh.openFiles(galWorking)
		})
		scene("moved", func(g *mobileGallery, h *filesHub) {
			edited(g, h, "docs/plan.md")
			g.settle()
			for i := range g.st.Threads {
				if g.st.Threads[i].ID == galWorking {
					g.st.Threads[i].WorktreePath = "/srv/wt/moved"
				}
			}
			g.st.Touch(state.DomainThreads)
		})
		scene("unsaved", func(g *mobileGallery, h *filesHub) {
			edited(g, h, "docs/plan.md")
			edited(g, h, "go.mod")
			g.sh.openFiles(galWorking)
		})
		scene("new", func(g *mobileGallery, h *filesHub) {
			g.sh.openFiles(galWorking)
			g.settle()
			g.tap("New file")
		})
		artifacts := []protocol.ThreadArtifact{
			{ID: "a1", Kind: protocol.ArtifactScreenshot, FileName: "thread-menu-on-a-small-phone-dark.png", SizeBytes: 231_000},
			{ID: "a2", Kind: protocol.ArtifactRecording, FileName: "scroll.mp4", SizeBytes: 3 << 20, DurationSeconds: 71},
			{ID: "a3", Kind: protocol.ArtifactFile, FileName: "coverage.txt", SizeBytes: 812},
		}
		scene("artifacts", func(g *mobileGallery, h *filesHub) { h.artifacts = artifacts; g.sh.openPage(artifactsPage, galWorking) })
		scene("artifacts-types", func(g *mobileGallery, h *filesHub) {
			h.artifacts = slices.Clone(artifacts)
			for i, name := range []string{"report.md", "nova-arm64.apk", "timings.json", "notes.md", "core.1234", "fix.patch"} {
				h.artifacts = append(h.artifacts, protocol.ThreadArtifact{ID: fmt.Sprint("b", i), Kind: protocol.ArtifactFile, FileName: name, SizeBytes: 4096})
			}
			g.sh.openPage(artifactsPage, galWorking)
		})
		scene("artifacts-chosen", func(g *mobileGallery, h *filesHub) {
			h.artifacts = append(slices.Clone(artifacts), protocol.ThreadArtifact{ID: "b", Kind: protocol.ArtifactFile, FileName: "report.md", SizeBytes: 4096})
			g.sh.openPage(artifactsPage, galWorking)
			g.settle()
			g.tap("Media artifacts, 2")
		})
		scene("artifacts-delete", func(g *mobileGallery, h *filesHub) {
			h.artifacts = slices.Clone(artifacts)
			h.artifacts[0].SourcePath = ".nova/artifacts/thread-menu-on-a-small-phone-dark.png"
			g.sh.openPage(artifactsPage, galWorking)
			g.settle()
			g.tap("Delete " + h.artifacts[0].FileName)
		})
		scene("artifacts-none", func(g *mobileGallery, h *filesHub) { g.sh.openPage(artifactsPage, galWorking) })
	}
	return out
}
