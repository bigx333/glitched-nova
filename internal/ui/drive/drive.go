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

	TreeRev *ui.Signal[int]
	ReadRev *ui.Signal[int]
	SaveRev *ui.Signal[int]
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

func (ds *State) FetchVolume(st *state.AppState, volID string, refresh bool) {
	if volID == "" {
		return
	}
	if !refresh && (ds.TreeFetched[volID] || ds.TreeLoading[volID]) {
		return
	}
	ds.TreeLoading[volID] = true
	var treeRes protocol.DriveTreeResult
	var treeOK bool
	var verRes protocol.DriveVersionsResult
	var verOK bool
	st.RunAsync(0, func(ctx context.Context) error {
		if err := st.Backend.Call(ctx, protocol.MethodDriveTree, protocol.DriveTreeParams{VolumeID: volID}, &treeRes); err == nil {
			treeOK = true
		}
		if err := st.Backend.Call(ctx, protocol.MethodDriveVersions, protocol.IDParams{ID: volID}, &verRes); err == nil {
			verOK = true
		}
		return nil
	}, func(_ error) {
		ds.TreeLoading[volID] = false
		ds.TreeFetched[volID] = true
		if treeOK {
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
		if verOK {
			// The hub counts up from the first; what to go back to is near the end.
			slices.SortStableFunc(verRes.Versions, func(a, b protocol.DriveVersion) int { return cmp.Compare(b.Version, a.Version) })
			ds.Versions[volID] = verRes.Versions
			if len(verRes.Versions) > 0 {
				maxVer := 0
				for _, v := range verRes.Versions {
					if v.Version > maxVer {
						maxVer = v.Version
					}
				}
				for i := range st.DriveVolumes {
					if st.DriveVolumes[i].ID == volID && maxVer > 0 {
						st.DriveVolumes[i].CurrentVersion = maxVer
						break
					}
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
	ds.ReadLoading[k] = true
	var fc protocol.FileContent
	st.RunAsync(0, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveRead, protocol.DriveReadParams{
			VolumeID: volID,
			Path:     relPath,
		}, &fc)
	}, func(err error) {
		ds.ReadLoading[k] = false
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

// Write saves content. base is the digest of the version it was made
// from, or "" for a new file; the hub refuses to replace another one, and
// onConflict runs. A nil base replaces whatever is there.
func (ds *State) Write(st *state.AppState, volID, cleanPath, content, message string, base *string, onSuccess, onConflict func()) {
	var entry protocol.DriveEntry
	st.RunAsync(0, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveWrite, protocol.DriveWriteParams{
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
		k := ReadKey(volID, cleanPath)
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

func (ds *State) Restore(st *state.AppState, vol *protocol.DriveVolume, targetVersion int) {
	vid := vol.ID
	vname := vol.Name
	var restored protocol.DriveVolume
	st.RunAsync(0, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodDriveRestore, protocol.DriveRestoreParams{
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
		for k := range ds.Open {
			if strings.HasPrefix(k, prefix) {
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
