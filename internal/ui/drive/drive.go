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
	TreeLoading map[string]bool
	ReadFetched map[string]bool
	ReadLoading map[string]bool
	Digests     map[string]string    // Of Contents, by ReadKey.
	Problems    map[string]string    // Why a file can't be edited, by ReadKey.
	Open        map[string]*OpenFile // By ReadKey.
	Trouble     map[string]string    // Why a volume's files or versions couldn't be read.
	loads       map[string]*load     // The last load of each volume.
	seen        map[string]int       // The version of each volume that ReadFetched is about.
	reads       map[string]int       // Counts the reads of a file, by ReadKey: only the last one's answer counts.
	sending     state.InFlight

	TreeRev *ui.Signal[int]
	ReadRev *ui.Signal[int]
	SaveRev *ui.Signal[int]
}

// load is one reading of a volume. It is of the version that the hub had told of
// as it began, or of a newer one that it found.
type load struct {
	version int
	stream  uint64 // The connection it began on.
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
		TreeLoading:   make(map[string]bool),
		ReadFetched:   make(map[string]bool),
		ReadLoading:   make(map[string]bool),
		Digests:       make(map[string]string),
		Problems:      make(map[string]string),
		Open:          make(map[string]*OpenFile),
		Trouble:       make(map[string]string),
		loads:         make(map[string]*load),
		reads:         make(map[string]int),
		seen:          make(map[string]int),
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
}

// Modified returns the open file of volID at relPath if it has unsaved edits.
func (ds *State) Modified(volID, relPath string) *OpenFile {
	if of := ds.Open[ReadKey(volID, relPath)]; of != nil && of.Buffer.Modified() {
		return of
	}
	return nil
}

// ModifiedIn returns the paths of volID with unsaved edits; of all volumes for "".
func (ds *State) ModifiedIn(volID string) []string {
	var out []string
	for key, of := range ds.Open {
		vid, relPath, _ := strings.Cut(key, "\x00")
		if of.Buffer.Modified() && (volID == "" || vid == volID) {
			out = append(out, relPath)
		}
	}
	slices.Sort(out)
	return out
}

// FreePath returns relPath, or a name like it that no file of volID has.
func (ds *State) FreePath(volID, relPath string) string {
	taken := func(p string) bool {
		return slices.ContainsFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool { return strings.EqualFold(strings.Trim(e.Path, "/"), p) })
	}
	ext := path.Ext(relPath)
	name, free := strings.TrimSuffix(relPath, ext), relPath
	for n := 2; taken(free); n++ {
		free = fmt.Sprintf("%s-%d%s", name, n, ext)
	}
	return free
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

// FetchVolume reads the files and versions of a volume. If the hub tells of a newer
// version meanwhile, or the connection was made anew under a load that failed,
// what came is obsolete and it is read again.
func (ds *State) FetchVolume(st *state.AppState, volID string, refresh bool) {
	if volID == "" {
		return
	}
	if !refresh && (ds.TreeFetched[volID] || ds.TreeLoading[volID]) {
		return
	}
	vol, _ := VolumeByID(st, volID)
	this := &load{vol.CurrentVersion, st.EventStreamSeq}
	ds.loads[volID] = this
	ds.TreeLoading[volID] = true
	var treeRes protocol.DriveTreeResult
	var verRes protocol.DriveVersionsResult
	var treeErr, verErr error
	call(st, func(ctx context.Context, hub state.Backend) error {
		// In this order the files are never older than the versions say.
		verErr = hub.Call(ctx, protocol.MethodDriveVersions, protocol.IDParams{ID: volID}, &verRes)
		treeErr = hub.Call(ctx, protocol.MethodDriveTree, protocol.DriveTreeParams{VolumeID: volID}, &treeRes)
		return cmp.Or(treeErr, verErr)
	}, func() {
		if ds.loads[volID] == this {
			ds.TreeLoading[volID] = false
		}
	}, func(err error) {
		if ds.loads[volID] != this {
			return
		}
		for _, v := range verRes.Versions {
			this.version = max(this.version, v.Version)
		}
		if vol, _ := VolumeByID(st, volID); vol.CurrentVersion > this.version || err != nil && st.EventStreamSeq != this.stream {
			ds.FetchVolume(st, volID, true)
			return
		}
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
					st.DriveVolumes[i].CurrentVersion = this.version
					break
				}
			}
		}
		ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
		st.Touch(state.DomainData)
	})
}

func (ds *State) FetchFile(st *state.AppState, volID, relPath string, refresh bool) {
	if volID == "" || relPath == "" {
		return
	}
	k := ReadKey(volID, relPath)
	if !refresh && (ds.ReadFetched[k] || ds.ReadLoading[k]) {
		return
	}
	ds.dropReads(k)
	this := ds.reads[k]
	ds.ReadLoading[k] = true
	var fc protocol.FileContent
	call(st, func(ctx context.Context, hub state.Backend) error {
		return hub.Call(ctx, protocol.MethodDriveRead, protocol.DriveReadParams{
			VolumeID: volID,
			Path:     relPath,
		}, &fc)
	}, func() { ds.ReadLoading[k] = ds.ReadLoading[k] && ds.reads[k] != this }, func(err error) {
		if ds.reads[k] != this {
			return
		}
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

// dropReads has no answer count of a read that is under way: the file is another
// one by now.
func (ds *State) dropReads(key string) {
	ds.reads[key]++
	ds.ReadLoading[key] = false
}

// forgetReads has each file of a volume read again when it is shown.
func (ds *State) forgetReads(volID string) {
	for k := range ds.reads {
		if strings.HasPrefix(k, volID+"\x00") {
			delete(ds.ReadFetched, k)
			ds.dropReads(k)
		}
	}
}

// Changing reports whether a file is being written or deleted. That is one thing
// at a time, so that each begins from what the last one left.
func (ds *State) Changing(volID, relPath string) func() bool {
	return ds.sending.Has("file-" + ReadKey(volID, relPath))
}

// Write saves content, unless the file is Changing. base is the digest of the version it was made
// from, or "" for a new file; the hub refuses to replace another one, and
// onConflict runs. A nil base replaces whatever is there.
func (ds *State) Write(st *state.AppState, volID, cleanPath, content, message string, base *string, onSuccess, onConflict func()) {
	var entry protocol.DriveEntry
	k := ReadKey(volID, cleanPath)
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
		ds.dropReads(k)
		ds.ReadFetched[k] = true
		ds.Digests[k] = entry.SHA256
		delete(ds.Problems, k)
		if of := ds.Open[k]; of != nil {
			of.Base = entry.SHA256
		}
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
		ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
		ds.SaveRev.Set(ds.SaveRev.Peek() + 1)
		ds.FetchVolume(st, volID, true)
	})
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
	lose := make(map[string]string, len(unsaved))
	for _, relPath := range unsaved {
		key := ReadKey(v.ID, relPath)
		lose[key] = ds.Open[key].Buffer.String()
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
func (ds *State) Restore(st *state.AppState, vol *protocol.DriveVolume, targetVersion int, lose map[string]string) {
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
		ds.forgetReads(vid)
		for k, of := range ds.Open {
			text, ok := lose[k]
			if strings.HasPrefix(k, prefix) && (!of.Buffer.Modified() || ok && text == of.Buffer.String()) {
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

// Follow reads the volume that active names, and again when the hub has a newer
// version. Files are read anew then, except one with unsaved edits. Call it in
// a view that shows the volume.
func (ds *State) Follow(st *state.AppState, active func() string) {
	ui.Watch(active, func(vid, _ string) { ds.FetchVolume(st, vid, false) })
	ui.Watch(func() uint64 {
		st.Track(state.DomainConnection)
		return st.EventStreamSeq
	}, func(_, _ uint64) {
		// A load that is still on its way finds out itself.
		if vid := active(); ds.Trouble[vid] != "" && !ds.TreeLoading[vid] && ds.loads[vid].stream != st.EventStreamSeq {
			ds.FetchVolume(st, vid, true)
		}
	})
	type revision struct {
		id      string
		version int
	}
	ui.Watch(func() revision {
		st.Track(state.DomainData)
		vol, _ := VolumeByID(st, active())
		return revision{vol.ID, vol.CurrentVersion}
	}, func(now, _ revision) {
		if l := ds.loads[now.id]; l != nil && !ds.TreeLoading[now.id] && now.version > l.version {
			ds.FetchVolume(st, now.id, true)
		}
		// It may have changed while another page or volume was visible.
		seen, known := ds.seen[now.id]
		if ds.seen[now.id] = max(seen, now.version); now.id == "" || !known || now.version <= seen {
			return
		}
		ds.forgetReads(now.id)
		if ds.Modified(now.id, ds.SelectedPath.Peek()) != nil {
			return
		}
		ds.FetchFile(st, now.id, ds.SelectedPath.Peek(), true)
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
	if volID == "" || relPath == "" || of == nil || ds.Problems[key] != "" {
		return
	}
	// What is typed while the file is being saved isn't in it.
	sent := of.Buffer.Snapshot()
	var lines strings.Builder // each with its own end
	_, _ = sent.WriteTo(&lines)
	text := lines.String()
	saved := func() {
		of.Buffer.MarkSavedAt(sent)
		st.PushToast(state.ToastSuccess, "Drive saved", fmt.Sprintf("Saved %s", relPath))
	}
	var base *string
	if from := of.Base; from != "" {
		base = &from
	}
	ds.Write(st, volID, relPath, text, "Updated "+relPath, base, saved, func() {
		st.Modal = &state.ModalState{
			Kind:         "confirm",
			Title:        fmt.Sprintf("%q has changed", path.Base(relPath)),
			Body:         "A newer version was saved since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
			ConfirmLabel: "Replace",
			Danger:       true,
			OnConfirm: func() {
				ds.Write(st, volID, relPath, text, "Updated "+relPath, nil, saved, nil)
			},
			AltLabel: "Keep Both",
			OnAlt: func() {
				mine := ds.FreePath(volID, relPath)
				ds.Write(st, volID, mine, text, "Added "+mine, new(string), func() {
					// What was typed since goes along, unsaved.
					of.Buffer.MarkSavedAt(sent)
					delete(ds.Open, key)
					k := ReadKey(volID, mine) // The same if the file is gone by now.
					ds.Open[k] = &OpenFile{Buffer: of.Buffer, Base: ds.Digests[k]}
					ds.FetchFile(st, volID, relPath, true)
					moved(mine)
					st.PushToast(state.ToastSuccess, "Drive saved", "Your text is in "+mine)
				}, nil)
			},
		}
		st.Touch(state.DomainModal)
	})
}

// AskDelete deletes a file, after a question if it has unsaved edits.
func (ds *State) AskDelete(st *state.AppState, volID, relPath string, deleted func()) {
	if volID == "" || relPath == "" {
		return
	}
	key, lose := ReadKey(volID, relPath), ""
	if of := ds.Modified(volID, relPath); of != nil {
		lose = of.Buffer.String()
	}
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
			ds.dropReads(key)
			ds.Entries[volID] = slices.DeleteFunc(ds.Entries[volID], func(e protocol.DriveEntry) bool {
				return strings.Trim(e.Path, "/") == relPath
			})
			// What was typed since stays open, to be saved again.
			if of := ds.Modified(volID, relPath); of == nil || of.Buffer.String() == lose {
				delete(ds.Open, key)
				deleted()
			}
			ds.TreeRev.Set(ds.TreeRev.Peek() + 1)
			ds.ReadRev.Set(ds.ReadRev.Peek() + 1)
			ds.FetchVolume(st, volID, true)
			st.PushToast(state.ToastInfo, "File deleted", relPath)
		})
	}
	if ds.Modified(volID, relPath) == nil {
		remove()
		return
	}
	st.Confirm(fmt.Sprintf("Delete %q?", path.Base(relPath)), "Your unsaved changes are lost. The saved versions stay in the volume's history.", "Delete", remove)
}

// Add makes a new file, and never replaces one.
func (ds *State) Add(st *state.AppState, volID, relPath, body string, added func(relPath string)) {
	clean := strings.Trim(strings.TrimSpace(relPath), "/")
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
	base := path.Base(name)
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
