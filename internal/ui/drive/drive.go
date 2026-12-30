// Package drive has what the Drive pages of the desktop and the phone share: the
// volumes, what is known of their files and versions, and what is done with
// them. How that looks is up to each app.
package drive

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// State is what a Drive page shows, and what is known of the volumes.
type State struct {
	ScopeFilter   *ui.Signal[protocol.DriveVolumeScope]
	SelectedVolID *ui.Signal[string]
	SelectedPath  *ui.Signal[string]

	// Cached daemon volume contents & version snapshots
	Entries     map[string][]protocol.DriveEntry
	Contents    map[string]map[string]string
	Versions    map[string][]protocol.DriveVersion
	TreeFetched map[string]bool
	ReadFetched map[string]bool
	Digests     map[string]string    // Of Contents, by ReadKey.
	Problems    map[string]string    // Why a file can't be edited, by ReadKey.
	Open        map[string]*OpenFile // By ReadKey.
	Trouble     map[string]string    // Why a volume's files or versions couldn't be read.
	loads       map[string]*load     // The last one of each volume, by ID, and file, by ReadKey.
	sending     state.InFlight

	TreeRev *ui.Signal[int]
	ReadRev *ui.Signal[int]
	SaveRev *ui.Signal[int]
}

// load is one reading of a volume's list or of a file. Only what the last one of
// each brings counts.
type load struct {
	hub, stream  uint64 // The epoch and the connection that it began in.
	version      int    // Of the volume, as the hub had told by then, or a newer one that it found.
	busy, failed bool
}

func New() *State {
	return &State{
		ScopeFilter:   ui.NewSignal(protocol.DriveScopeUser),
		SelectedVolID: ui.NewSignal(""),
		SelectedPath:  ui.NewSignal(""),
		Entries:       make(map[string][]protocol.DriveEntry),
		Contents:      make(map[string]map[string]string),
		Versions:      make(map[string][]protocol.DriveVersion),
		TreeFetched:   make(map[string]bool),
		ReadFetched:   make(map[string]bool),
		Digests:       make(map[string]string),
		Problems:      make(map[string]string),
		Open:          make(map[string]*OpenFile),
		Trouble:       make(map[string]string),
		loads:         make(map[string]*load),
		TreeRev:       ui.NewSignal(0),
		ReadRev:       ui.NewSignal(0),
		SaveRev:       ui.NewSignal(0),
	}
}

// OpenFile is a file as it is being edited. It stays while others are
// open, so nothing typed is lost on the way.
type OpenFile struct {
	Buffer *editor.Buffer
	Base   string // The digest of the file that the edit began from, or "" if unknown.
	// draft is set when the text is unsaved whatever the buffer says: the version
	// that the buffer knows as saved was taken away, or a save may have replaced it.
	draft bool
}

// Modified reports whether it has unsaved edits.
func (of *OpenFile) Modified() bool { return of.draft || of.Buffer.Modified() }

// Sending returns the text as it is saved now, each line with its own end. What is
// typed while it is on its way isn't in it. Until Saved, the text is unsaved.
func (of *OpenFile) Sending() (editor.Snapshot, string) {
	sent := of.Buffer.Snapshot()
	var lines strings.Builder
	_, _ = sent.WriteTo(&lines)
	of.draft = true
	return sent, lines.String()
}

// Saved takes note that what Sending returned was saved.
func (of *OpenFile) Saved(sent editor.Snapshot) {
	of.Buffer.MarkSavedAt(sent)
	of.draft = false
}

// OnlyDrafts returns a fresh state with nothing but the unsaved edits and what is on
// its way, for when the hub is left and used again.
func (ds *State) OnlyDrafts() *State {
	next := New()
	next.sending = ds.sending
	for key, of := range ds.Open {
		if of.Modified() {
			next.Open[key] = of
		}
	}
	return next
}

// Holds reports whether b is the text of an open file.
func (ds *State) Holds(b *editor.Buffer) bool {
	for _, of := range ds.Open {
		if of.Buffer == b {
			return true
		}
	}
	return false
}

// GivenUp is an open file as it was when the user agreed to lose its edits.
type GivenUp struct {
	of   *OpenFile
	text string
}

func (ds *State) giveUp(key string) GivenUp {
	if of := ds.Open[key]; of != nil {
		return GivenUp{of, of.Buffer.String()}
	}
	return GivenUp{}
}

// drop closes the file at key. If it was changed since it was given up, it stays as
// an unsaved draft, even if it is as it was saved last: that version is gone.
func (ds *State) drop(key string, was GivenUp) (dropped bool) {
	of := ds.Open[key]
	if of != nil && (of == was.of || of.Modified()) && of.Buffer.String() != was.text {
		of.draft = true
		return false
	}
	delete(ds.Open, key)
	return true
}

// Modified returns the open file of volID at relPath if it has unsaved edits.
func (ds *State) Modified(volID, relPath string) *OpenFile {
	if of := ds.Open[ReadKey(volID, relPath)]; of != nil && of.Modified() {
		return of
	}
	return nil
}

// ModifiedIn returns the paths of volID with unsaved edits; of all volumes for "".
func (ds *State) ModifiedIn(volID string) []string {
	var out []string
	for key, of := range ds.Open {
		vid, relPath, _ := strings.Cut(key, "\x00")
		if of.Modified() && (volID == "" || vid == volID) {
			out = append(out, relPath)
		}
	}
	slices.Sort(out)
	return out
}

// Gone reports whether a file isn't in its volume any more, or not yet.
func (ds *State) Gone(volID, relPath string) bool {
	return ds.TreeFetched[volID] && !slices.ContainsFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return strings.Trim(e.Path, "/") == relPath })
}

// Listed are the files to show of a volume: those it has, and those that are Gone
// with unsaved edits, which would be lost to the user otherwise.
func (ds *State) Listed(volID string) []protocol.DriveEntry {
	out := slices.Clone(ds.Entries[volID])
	for _, p := range ds.ModifiedIn(volID) {
		if ds.Gone(volID, p) {
			out = append(out, protocol.DriveEntry{VolumeID: volID, Path: p})
		}
	}
	return out
}

// Problem says why a file can't be edited, or "". One with unsaved edits can be
// saved whatever a later read said: the hub refuses to replace a version that they
// weren't made from, and makes one that is Gone anew.
func (ds *State) Problem(volID, relPath string) string {
	if of := ds.Modified(volID, relPath); of != nil && (of.Base != "" || ds.Gone(volID, relPath)) {
		return ""
	}
	return ds.Problems[ReadKey(volID, relPath)]
}

// FreePath returns relPath, or a name like it that no file of volID has, nor unsaved
// edits of one that is Gone, nor one that is on its way, nor what is refused.
func (ds *State) FreePath(volID, relPath string, refused ...string) string {
	taken := func(p string) bool {
		same := func(other string) bool { return strings.EqualFold(other, p) }
		return ds.Changing(volID, p)() || slices.ContainsFunc(ds.ModifiedIn(volID), same) || slices.ContainsFunc(refused, same) ||
			slices.ContainsFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return same(strings.Trim(e.Path, "/")) })
	}
	free := relPath
	for n := 2; taken(free); n++ {
		free = CopyName(relPath, n)
	}
	return free
}

// CopyName is the name of the nth file that is called like relPath.
func CopyName(relPath string, n int) string {
	ext := path.Ext(relPath)
	return fmt.Sprintf("%s-%d%s", strings.TrimSuffix(relPath, ext), n, ext)
}

func ReadKey(volID, relPath string) string {
	return volID + "\x00" + relPath
}

// call asks the hub on screen. What comes back after a switch to another one is
// dropped, but over is called in any case.
func call(st *state.AppState, work func(ctx context.Context, hub state.Backend) error, over func(), done func(err error)) {
	hub, epoch := st.PinHub(), st.HubEpoch()
	st.RunAsync(0, func(ctx context.Context) error { return work(ctx, hub) }, func(err error) {
		if over(); epoch == st.HubEpoch() {
			done(err)
		}
	})
}

func (ds *State) newLoad(st *state.AppState, key, volID string) *load {
	vol, _ := VolumeByID(st, volID)
	ds.loads[key] = &load{hub: st.HubEpoch(), stream: st.EventStreamSeq, version: vol.CurrentVersion}
	return ds.loads[key]
}

// Loading reports whether a volume, by ID, or a file, by ReadKey, is being read.
func (ds *State) Loading(st *state.AppState, key string) bool {
	l := ds.loads[key]
	return l != nil && l.busy && l.hub == st.HubEpoch() // An answer to another epoch is dropped.
}

// due reports whether key has to be read: it never was, the hub has told of a
// newer version since, or it failed on an older connection.
func (ds *State) due(st *state.AppState, key, volID string, have bool) bool {
	l := ds.loads[key]
	switch {
	case ds.Loading(st, key):
		return false
	case l == nil || l.busy || !have: // Busy for an epoch that is over.
		return l != nil || !have
	}
	vol, _ := VolumeByID(st, volID)
	return vol.CurrentVersion > l.version || l.failed && l.stream != st.EventStreamSeq
}

// read asks the hub on screen, and again if the answer is out of date by the time
// it comes. work returns the version that it found, if it did.
func (ds *State) read(st *state.AppState, key, volID string, work func(ctx context.Context, hub state.Backend) (int, error), done func(err error)) {
	this, hub, found := ds.newLoad(st, key, volID), st.PinHub(), 0
	this.busy = true
	st.RunAsync(0, func(ctx context.Context) (err error) {
		found, err = work(ctx, hub)
		return err
	}, func(err error) {
		if ds.loads[key] != this || this.hub != st.HubEpoch() {
			return
		}
		this.busy, this.failed, this.version = false, err != nil, max(this.version, found)
		if ds.due(st, key, volID, true) {
			ds.read(st, key, volID, work, done)
			return
		}
		done(err)
	})
}

// FetchVolume reads the files and versions of a volume, if that is due or refresh.
func (ds *State) FetchVolume(st *state.AppState, volID string, refresh bool) {
	if volID == "" {
		return
	}
	if !refresh && !ds.due(st, volID, volID, ds.TreeFetched[volID]) {
		return
	}
	var treeRes protocol.DriveTreeResult
	var verRes protocol.DriveVersionsResult
	var treeErr, verErr error
	version := 0
	ds.read(st, volID, volID, func(ctx context.Context, hub state.Backend) (int, error) {
		treeRes, verRes, version = protocol.DriveTreeResult{}, protocol.DriveVersionsResult{}, 0
		// In this order the files are never older than the versions say.
		verErr = hub.Call(ctx, protocol.MethodDriveVersions, protocol.IDParams{ID: volID}, &verRes)
		treeErr = hub.Call(ctx, protocol.MethodDriveTree, protocol.DriveTreeParams{VolumeID: volID}, &treeRes)
		for _, v := range verRes.Versions {
			version = max(version, v.Version)
		}
		return version, cmp.Or(treeErr, verErr)
	}, func(err error) {
		ds.TreeFetched[volID] = true
		delete(ds.Trouble, volID)
		if err != nil {
			ds.Trouble[volID] = err.Error()
		}
		if treeErr == nil {
			ds.Entries[volID] = treeRes.Entries
			var totalBytes int64
			fileCount := 0
			for _, e := range treeRes.Entries {
				if !e.IsDir {
					fileCount++
					totalBytes += e.Size
				}
			}
			for i := range st.DriveVolumes {
				if st.DriveVolumes[i].ID == volID {
					st.DriveVolumes[i].FileCount = fileCount
					st.DriveVolumes[i].TotalBytes = totalBytes
					break
				}
			}
		}
		if verErr == nil {
			// The hub counts up from the first; what to go back to is near the end.
			slices.SortStableFunc(verRes.Versions, func(a, b protocol.DriveVersion) int { return cmp.Compare(b.Version, a.Version) })
			ds.Versions[volID] = verRes.Versions
			for i := range st.DriveVolumes {
				if st.DriveVolumes[i].ID == volID {
					st.DriveVolumes[i].CurrentVersion = max(st.DriveVolumes[i].CurrentVersion, version)
					break
				}
			}
		}
		ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
		st.Touch(state.DomainData)
	})
}

// FetchFile reads a file, if that is due or refresh.
func (ds *State) FetchFile(st *state.AppState, volID, relPath string, refresh bool) {
	if volID == "" || relPath == "" {
		return
	}
	k := ReadKey(volID, relPath)
	if !refresh && !ds.due(st, k, volID, ds.ReadFetched[k]) {
		return
	}
	var fc protocol.FileContent
	ds.read(st, k, volID, func(ctx context.Context, hub state.Backend) (int, error) {
		fc = protocol.FileContent{}
		return 0, hub.Call(ctx, protocol.MethodDriveRead, protocol.DriveReadParams{
			VolumeID: volID,
			Path:     relPath,
		}, &fc)
	}, func(err error) {
		ds.ReadFetched[k] = true
		// What isn't the whole text must not be edited: saving would put it in
		// the file's place.
		delete(ds.Problems, k)
		switch {
		case err != nil:
			ds.Problems[k] = "It couldn't be read: " + err.Error()
		case fc.Kind != "" && fc.Kind != "text":
			ds.Problems[k] = "It isn't a text file."
		case fc.Truncated:
			ds.Problems[k] = "It is too large to edit here."
		default:
			if ds.Contents[volID] == nil {
				ds.Contents[volID] = make(map[string]string)
			}
			ds.Contents[volID][relPath] = fc.Content
			ds.Digests[k] = fc.SHA256
		}
		// A realtime refresh can finish after the user has started typing.
		// Their text stays, with the version it began from, so that saving
		// notices the other one.
		if ds.Modified(volID, relPath) == nil {
			delete(ds.Open, k)
		}
		ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
	})
}

// Changing reports whether a file is being written or deleted. That is one thing
// at a time, so that each begins from what the last one left.
func (ds *State) Changing(volID, relPath string) func() bool {
	return ds.sending.Has("file-" + ReadKey(volID, relPath))
}

// Write saves content, unless the file is Changing. base is the digest of the version it was made
// from, or "" for a new file; the hub refuses to replace another one, and
// onConflict runs. A nil base replaces whatever is there. What is open of the file
// keeps its Base, as it can have begun from another version. The files at the keys in
// also are Changing with it.
func (ds *State) Write(st *state.AppState, volID, cleanPath, content, message string, base *string, onSuccess, onConflict func(), also ...string) {
	var entry protocol.DriveEntry
	k := ReadKey(volID, cleanPath)
	before, _ := VolumeByID(st, volID)
	for i, key := range also {
		also[i] = "file-" + key
	}
	ds.sending.RunOnHub(st, "file-"+k, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
			VolumeID: volID,
			Path:     cleanPath,
			Content:  content,
			Message:  message,

			BaseSHA256: base,
		}, &entry)
	}, func(err error) {
		if state.IsConflict(err) && onConflict != nil {
			onConflict()
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, "Drive write failed", err.Error())
			return
		}
		if ds.Contents[volID] == nil {
			ds.Contents[volID] = make(map[string]string)
		}
		ds.Contents[volID][cleanPath] = content
		ds.ReadFetched[k] = true
		// What was read before this doesn't count. A version that was told of since
		// can be another one's.
		ds.newLoad(st, k, volID).version = before.CurrentVersion
		ds.Digests[k] = entry.SHA256
		delete(ds.Problems, k)
		if entry.Path == "" {
			entry = protocol.DriveEntry{
				VolumeID: volID,
				Path:     cleanPath,
				Size:     int64(len(content)),
			}
		}
		if idx := slices.IndexFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return strings.Trim(e.Path, "/") == cleanPath }); idx >= 0 {
			ds.Entries[volID][idx] = entry
		} else {
			ds.Entries[volID] = append(ds.Entries[volID], entry)
		}
		if onSuccess != nil {
			onSuccess()
		}
		ds.FetchFile(st, volID, cleanPath, false)
		ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
		ds.SaveRev.Set(ds.SaveRev.Peek() + 1)
		ds.FetchVolume(st, volID, true)
	}, also...)
}

func (ds *State) ActiveVolume(st *state.AppState) string {
	volumes := VolumesForScope(st.DriveVolumes, ds.ScopeFilter.Get())
	if len(volumes) == 0 {
		return ""
	}
	sel := ds.SelectedVolID.Get()
	for _, v := range volumes {
		if v.ID == sel {
			return v.ID
		}
	}
	return volumes[0].ID
}

func VolumeByID(st *state.AppState, volID string) (protocol.DriveVolume, bool) {
	for _, v := range st.DriveVolumes {
		if v.ID == volID {
			return v, true
		}
	}
	return protocol.DriveVolume{}, false
}

type Tree struct {
	Roots     []string
	Children  map[string][]string
	IsDir     map[string]bool
	FirstFile string
}

func BuildTree(entries []protocol.DriveEntry) Tree {
	m := Tree{
		Children: make(map[string][]string),
		IsDir:    make(map[string]bool),
		Roots:    make([]string, 0),
	}
	seen := make(map[string]bool)
	addNode := func(p string, isDir bool) {
		p = strings.Trim(p, "/")
		if p == "" || seen[p] {
			if isDir {
				m.IsDir[p] = true
			}
			return
		}
		seen[p] = true
		if isDir {
			m.IsDir[p] = true
		}
		parent := path.Dir(p)
		if parent == "." || parent == "/" {
			m.Roots = append(m.Roots, p)
		} else {
			m.Children[parent] = append(m.Children[parent], p)
		}
	}

	for _, e := range entries {
		clean := strings.Trim(e.Path, "/")
		if !e.IsDir && m.FirstFile == "" && clean != "" {
			m.FirstFile = clean
		}
		parts := strings.Split(clean, "/")
		for i := 0; i < len(parts)-1; i++ {
			dir := strings.Join(parts[:i+1], "/")
			addNode(dir, true)
		}
		addNode(clean, e.IsDir)
	}
	slices.Sort(m.Roots)
	for k := range m.Children {
		slices.Sort(m.Children[k])
	}
	return m
}

func VolumesForScope(vols []protocol.DriveVolume, scope protocol.DriveVolumeScope) []protocol.DriveVolume {
	out := make([]protocol.DriveVolume, 0)
	for _, v := range vols {
		if scope == "" || v.Scope == scope {
			out = append(out, v)
		}
	}
	return out
}

// Restoring reports whether a version of volID is being restored.
func (ds *State) Restoring(volID string) func() bool { return ds.sending.Has("restore-" + volID) }

// AskRestore restores a version, after a question if that loses unsaved edits.
func (ds *State) AskRestore(st *state.AppState, volID string, version int) {
	v, ok := VolumeByID(st, volID)
	if !ok {
		return
	}
	unsaved := ds.ModifiedIn(v.ID)
	lose := make(map[string]GivenUp, len(unsaved))
	for _, relPath := range unsaved {
		key := ReadKey(v.ID, relPath)
		lose[key] = ds.giveUp(key)
	}
	restore := func() { ds.Restore(st, &v, version, lose) }
	if len(unsaved) == 0 {
		restore()
		return
	}
	st.Confirm(fmt.Sprintf("Restore v%d?", version), "Your unsaved changes are lost in "+strings.Join(unsaved, ", ")+".", "Restore", restore)
}

// Restore restores a version. Of the unsaved edits only lose is dropped, by
// ReadKey: what was typed since stays, with the version it began from.
func (ds *State) Restore(st *state.AppState, vol *protocol.DriveVolume, targetVersion int, lose map[string]GivenUp) {
	vid := vol.ID
	vname := vol.Name
	var restored protocol.DriveVolume
	ds.sending.RunOnHub(st, "restore-"+vid, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodDriveRestore, protocol.DriveRestoreParams{
			VolumeID: vid,
			Version:  targetVersion,
		}, &restored)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Restore failed", err.Error())
			return
		}
		if restored.ID != "" {
			for i := range st.DriveVolumes {
				if st.DriveVolumes[i].ID == vid {
					st.DriveVolumes[i] = restored
					break
				}
			}
		}
		delete(ds.Contents, vid)
		prefix := vid + "\x00"
		for k := range ds.ReadFetched {
			if strings.HasPrefix(k, prefix) {
				delete(ds.ReadFetched, k)
			}
		}
		for k, of := range ds.Open {
			if was, ok := lose[k]; ok {
				ds.drop(k, was)
			} else if strings.HasPrefix(k, prefix) && !of.Modified() {
				delete(ds.Open, k)
			}
		}
		ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
		st.Touch(state.DomainData)
		ds.FetchVolume(st, vid, true)
		if sel := ds.SelectedPath.Peek(); sel != "" {
			ds.FetchFile(st, vid, sel, true)
		}
		st.PushToast(state.ToastSuccess, "Version restored", fmt.Sprintf("Restored %s to v%d", vname, targetVersion))
	})
}

// Scopes are the volumes' scopes, in the order that the pages show them.
var Scopes = []struct {
	Scope protocol.DriveVolumeScope
	Label string
}{
	{protocol.DriveScopeUser, "User"},
	{protocol.DriveScopeProject, "Project"},
	{protocol.DriveScopeCaptain, "Captain"},
	{protocol.DriveScopeAutomation, "Automation"},
	{protocol.DriveScopeThread, "Thread"},
}

// NewName is what a new volume in the scope that shows is called at first.
func (ds *State) NewName() string {
	scope := string(ds.ScopeFilter.Peek())
	return strings.ToUpper(scope[:1]) + scope[1:] + " Drive"
}

// Creating reports whether a new volume is on its way.
func (ds *State) Creating() func() bool { return ds.sending.Has("create") }

// Create makes a volume in the scope that shows.
func (ds *State) Create(st *state.AppState, name string, done func(volID string)) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	scope := ds.ScopeFilter.Peek()
	var created protocol.DriveVolume
	ds.sending.RunOnHub(st, "create", func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodDriveVolumeCreate, protocol.DriveVolumeCreateParams{
			Scope: scope,
			Name:  name,
		}, &created)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Create volume failed", err.Error())
			return
		}
		if created.ID == "" {
			st.PushToast(state.ToastError, "Create volume failed", "daemon returned empty volume ID")
			return
		}
		if _, listed := VolumeByID(st, created.ID); !listed {
			st.DriveVolumes = append(st.DriveVolumes, created)
		}
		ds.SelectedVolID.Set(created.ID)
		ds.SelectedPath.Set("")
		done(created.ID)
		st.Touch(state.DomainData)
		ds.FetchVolume(st, created.ID, true)
		st.PushToast(state.ToastSuccess, "Volume created", created.Name)
	})
}

// Follow reads the volume that active names, and the file selected of it, whenever
// that is due. A file with unsaved edits stays as it is. Call it in a view that
// shows the volume.
func (ds *State) Follow(st *state.AppState, active func() string) {
	type place struct {
		hub, stream  uint64
		volume, file string
		version      int
	}
	ui.Watch(func() place {
		st.Track(state.DomainData, state.DomainConnection)
		id := active()
		vol, _ := VolumeByID(st, id)
		return place{st.HubEpoch(), st.EventStreamSeq, id, ds.SelectedPath.Get(), vol.CurrentVersion}
	}, func(now, _ place) {
		ds.FetchVolume(st, now.volume, false)
		if ds.Modified(now.volume, now.file) == nil {
			ds.FetchFile(st, now.volume, now.file, false)
		}
	})
}

// Mount is where a thread's machine has its volumes as a folder.
type Mount struct {
	Path *ui.Signal[string] // "" for none
	Busy *ui.Signal[bool]
	Sync func()
}

// NewMount follows the mount of the thread that threadID names, for as long as
// the view that calls it is shown. synced runs after Sync.
func NewMount(st *state.AppState, threadID func() string, synced func()) *Mount {
	type target struct {
		hub, stream           uint64
		id, worktree, project string
	}
	m := &Mount{Path: ui.NewSignal(""), Busy: ui.NewSignal(false)}
	var generation int
	ui.OnCleanup(func() { generation++ })
	request := func(threadID, action string) {
		generation++
		token := generation
		m.Busy.Set(true)
		var res protocol.DriveSyncMountResult
		call(st, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodDriveSyncMount, protocol.DriveSyncMountParams{ThreadID: threadID, Action: action}, &res)
		}, func() {}, func(err error) {
			if token != generation {
				return
			}
			m.Busy.Set(false)
			if err == nil {
				m.Path.Set(res.Path)
			}
			if action == "inspect" {
				return
			}
			if err != nil {
				st.PushToast(state.ToastError, "Drive sync failed", err.Error())
				return
			}
			if len(res.Warnings) > 0 {
				st.PushToast(state.ToastWarning, "Drive sync incomplete", res.Warnings[0])
			} else if res.Mounted {
				st.PushToast(state.ToastSuccess, "Drive synced", res.Path)
			}
			synced()
		})
	}
	var shown string
	ui.Watch(func() target {
		st.Track(state.DomainNav, state.DomainThreads, state.DomainConnection)
		if th, ok := st.KnownThread(threadID()); ok && th != nil {
			return target{st.HubEpoch(), st.EventStreamSeq, th.ID, th.WorktreePath, th.ProjectID}
		}
		return target{}
	}, func(t, was target) {
		was.stream = t.stream
		if t == was && m.Path.Peek() != "" {
			return // Connected anew, and it is known.
		}
		generation++
		shown = t.id
		m.Path.Set("")
		m.Busy.Set(false)
		if t.id != "" {
			request(t.id, "inspect")
		}
	})
	m.Sync = func() {
		if shown != "" {
			request(shown, "sync")
		}
	}
	return m
}

// Size writes a number of bytes.
func Size(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024*1024*1024))
	}
}

// Save writes the unsaved text of an open file. If the hub has a newer version it
// asks; moved gets the name of a file that keeps the text beside that one.
func (ds *State) Save(st *state.AppState, volID, relPath string, moved func(to string)) {
	key := ReadKey(volID, relPath)
	of := ds.Open[key]
	if volID == "" || relPath == "" || of == nil || ds.Problem(volID, relPath) != "" {
		return
	}
	sent, text := of.Sending()
	saved := func() {
		of.Saved(sent)
		of.Base = ds.Digests[key]
		st.PushToast(state.ToastSuccess, "Drive saved", fmt.Sprintf("Saved %s", relPath))
	}
	var base *string
	if from := of.Base; from != "" {
		base = &from
	}
	if ds.Gone(volID, relPath) {
		base = new(string) // Only if it is still gone.
	}
	var keepBoth func(refused []string)
	keepBoth = func(refused []string) {
		mine := relPath
		if len(refused) > 0 || !ds.Gone(volID, relPath) {
			mine = ds.FreePath(volID, relPath, refused...)
		}
		// The files known of can be old, so the hub may refuse a name that seems free.
		var taken func()
		if len(refused) < 9 {
			taken = func() { keepBoth(append(refused, mine)) }
		}
		ds.Write(st, volID, mine, text, "Added "+mine, new(string), func() {
			k := ReadKey(volID, mine)
			_, now := of.Sending()
			switch {
			case ds.Open[key] != of:
				// The edits were discarded meanwhile. What is open now is not of this copy.
			case ds.Open[k] == nil || k == key:
				// What was typed since goes along, unsaved.
				of.Buffer.MarkSavedAt(sent)
				delete(ds.Open, key)
				ds.Open[k] = &OpenFile{Buffer: of.Buffer, Base: ds.Digests[k]}
				moved(mine)
			case now == text:
				// The copy was opened already and stays as it is.
				delete(ds.Open, key)
				moved(mine)
			}
			ds.FetchFile(st, volID, relPath, true)
			st.PushToast(state.ToastSuccess, "Drive saved", "Your text is in "+mine)
		}, taken, key)
	}
	ds.Write(st, volID, relPath, text, "Updated "+relPath, base, saved, func() {
		AskConflict(st, relPath, func() {
			ds.Write(st, volID, relPath, text, "Updated "+relPath, nil, saved, nil)
		}, func() { keepBoth(nil) })
	})
}

// AskConflict asks what to do with the user's text of a file that has changed.
func AskConflict(st *state.AppState, relPath string, replace, keepBoth func()) {
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("%q has changed", path.Base(relPath)),
		Body:         "A newer version was saved since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
		ConfirmLabel: "Replace",
		Danger:       true,
		OnConfirm:    replace,
		AltLabel:     "Keep Both",
		OnAlt:        keepBoth,
	}
	st.Touch(state.DomainModal)
}

// AskDelete deletes a file, after a question if it has unsaved edits or always.
func (ds *State) AskDelete(st *state.AppState, volID, relPath string, always bool, deleted func()) {
	if volID == "" || relPath == "" {
		return
	}
	key := ReadKey(volID, relPath)
	lose := ds.giveUp(key)
	remove := func() {
		ds.sending.RunOnHub(st, "file-"+key, func(ctx context.Context, hub state.Backend) error {
			return hub.Call(ctx, protocol.MethodDriveDelete, protocol.DriveDeleteParams{
				VolumeID: volID,
				Path:     relPath,
				Message:  "Deleted " + relPath,
			}, nil)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "Delete failed", err.Error())
				return
			}
			delete(ds.Contents[volID], relPath)
			delete(ds.ReadFetched, key)
			delete(ds.loads, key) // What is on its way of it doesn't count.
			ds.Entries[volID] = slices.DeleteFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool {
				return strings.Trim(e.Path, "/") == relPath
			})
			if ds.drop(key, lose) {
				deleted()
			}
			ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
			ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
			ds.FetchVolume(st, volID, true)
			st.PushToast(state.ToastInfo, "File deleted", relPath)
		})
	}
	body := "The saved versions stay in the volume's history."
	if ds.Modified(volID, relPath) != nil {
		body = "Your unsaved changes are lost. " + body
	} else if !always {
		remove()
		return
	}
	st.Confirm(fmt.Sprintf("Delete %q?", path.Base(relPath)), body, "Delete", remove)
}

// CleanPath is relPath as the hub keeps it: with /, and neither that nor spaces
// around it.
func CleanPath(relPath string) string {
	return strings.TrimFunc(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), func(r rune) bool {
		return r == '/' || unicode.IsSpace(r)
	})
}

// Add makes a new file, and never replaces one.
func (ds *State) Add(st *state.AppState, volID, relPath, body string, added func(relPath string)) {
	clean := CleanPath(relPath)
	if volID == "" || clean == "" {
		return
	}
	ds.Write(st, volID, clean, body, "Added "+clean, new(string), func() {
		added(clean)
		ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
		st.PushToast(state.ToastSuccess, "File added", clean)
	}, func() {
		st.PushToast(state.ToastError, "Create file failed", clean+" is there already. Choose another name.")
	})
}

// Upload puts a file named name in the volume's uploads. Drive takes only text.
func (ds *State) Upload(st *state.AppState, volID, name string, raw []byte, uploaded func(relPath string)) {
	base := path.Base(CleanPath(name))
	if base == "" || base == "." || base == "/" {
		base = "uploaded.txt"
	}
	if !utf8.Valid(raw) {
		// It would travel as text, and arrive broken.
		st.PushToast(state.ToastError, "Upload failed", base+" isn't a text file, and Drive takes only text here.")
		return
	}
	relPath := ds.FreePath(volID, "uploads/"+base)
	ds.Write(st, volID, relPath, string(raw), "Uploaded "+path.Base(relPath), new(string), func() {
		uploaded(relPath)
		ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
		st.PushToast(state.ToastSuccess, "File uploaded", relPath)
	}, func() {
		ds.FetchVolume(st, volID, true)
		st.PushToast(state.ToastError, "Upload failed", relPath+" was made meanwhile. Upload it again to give it another name.")
	})
}
