package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// clientDraftsFileName has what the message boxes of this app hold unsent.
const clientDraftsFileName = "client-drafts.json"

// During Send and Edit the outbox entry is the commit point. Until both
// files are written, the draft contains what to show with and without that
// launch. A different draft with identical text or files is never a match.
type diskDraft struct {
	state.ComposerDraft
	LaunchID       string               `json:"launchId,omitempty"`
	WhileLaunching *state.ComposerDraft `json:"whileLaunching,omitempty"`
}

func readDrafts(path string) (map[string]state.ComposerDraft, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]state.ComposerDraft{}, nil
	}
	if err != nil {
		return nil, err
	}
	var stored map[string]diskDraft
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	drafts := make(map[string]state.ComposerDraft, len(stored))
	var outbox map[string][]state.UnsentMessage
	for key, d := range stored {
		if d.LaunchID != "" {
			if outbox == nil {
				outbox, err = readUnsent(filepath.Join(filepath.Dir(path), clientUnsentFileName))
				if err != nil && outbox == nil {
					// A damaged outbox must not hide the drafts too.
					log.Printf("nova: match launch drafts: %v", err)
				}
			}
			if len(outbox[d.LaunchID]) > 0 {
				if d.WhileLaunching == nil {
					continue
				}
				d.ComposerDraft = *d.WhileLaunching
			}
		}
		if d.LaunchID == "" || !d.Empty() {
			drafts[key] = d.ComposerDraft
		}
	}
	if outbox != nil { // Resolve a stop between writes before the hub can answer.
		if err := writeDrafts(path, drafts); err != nil {
			return drafts, err
		}
	}
	return drafts, nil
}

func writeDrafts(path string, drafts map[string]state.ComposerDraft) error {
	data, err := json.Marshal(drafts)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}

// removeDraftsForHub drops what was kept for a hub that was removed.
func removeDraftsForHub(path, hubID string) error {
	drafts, err := readDrafts(path)
	if err != nil {
		return err
	}
	n := len(drafts)
	if state.DropHubDrafts(drafts, hubID); len(drafts) == n {
		return nil
	}
	return writeDrafts(path, drafts)
}

// draftSaver keeps the drafts of an app in a file, soon after they change.
type draftSaver struct {
	path  string
	mu    sync.Mutex
	next  map[string]state.ComposerDraft // nil once written
	batch int                            // which next it is
	write sync.Mutex                     // held while writing, so that the newest are written last
}

const draftSaveDelay = time.Second

// openDrafts returns the drafts kept in dir, and what keeps them there from now on.
func openDrafts(dir string) (*draftSaver, map[string]state.ComposerDraft) {
	s := &draftSaver{path: filepath.Join(dir, clientDraftsFileName)}
	drafts, err := readDrafts(s.path)
	if err != nil {
		log.Printf("nova: read unsent messages: %v", err)
	}
	if drafts == nil {
		drafts = map[string]state.ComposerDraft{}
	}
	return s, drafts
}

// keepDrafts gives st the drafts kept in dir and keeps them there from now on.
func keepDrafts(st *state.AppState, dir string) *draftSaver {
	s, drafts := openDrafts(dir)
	st.LoadDrafts(drafts, func() { s.keep(st.Drafts()) })
	st.TransferLaunch = func(id, project string, edit *state.ComposerDraft, commit func() error) error {
		return s.transfer(st.Drafts(), st.ActiveHub.Key(), state.NewThreadChat(project), id, edit, commit)
	}
	return s
}

// keepPhoneDrafts is keepDrafts for the phone app, whose shell has the drafts.
func keepPhoneDrafts(st *state.AppState, sh *mobile.Shell, dir string) *draftSaver {
	s, drafts := openDrafts(dir)
	sh.LoadDrafts(drafts, s.keep)
	st.TransferLaunch = func(id, project string, edit *state.ComposerDraft, commit func() error) error {
		return s.transfer(sh.LaunchDrafts(st), st.ActiveHub.ID, "", id, edit, commit)
	}
	return s
}

// transfer holds off older timers while the two atomic files change hands.
// The first write contains the complete draft, including files, even if the
// app is killed before the outbox changes. The last write drops the marker.
func (s *draftSaver) transfer(before map[string]state.ComposerDraft, hub, chat, id string, edit *state.ComposerDraft, commit func() error) error {
	s.write.Lock()
	defer s.write.Unlock()
	key := state.DraftKey(hub, chat)
	d, had := before[key]
	after := maps.Clone(before)
	pending := state.DraftKey(hub, id)
	marked := diskDraft{ComposerDraft: d, LaunchID: id}
	if edit == nil {
		delete(after, key)
	} else {
		if had {
			marked.WhileLaunching = &d
		}
		if chat == "" {
			// The phone shell holds the draft typed during setup separately.
			marked.ComposerDraft = state.JoinComposerDrafts(state.JoinComposerDrafts(*edit, before[pending]), d)
		} else {
			marked.ComposerDraft = state.JoinComposerDrafts(d, *edit)
		}
		marked.At = time.Now()
		after[key] = marked.ComposerDraft
		delete(after, pending)
	}
	staged := make(map[string]diskDraft, len(before))
	for k, draft := range before {
		staged[k] = diskDraft{ComposerDraft: draft}
	}
	staged[key] = marked
	if typed, ok := before[pending]; ok && edit != nil {
		staged[pending] = diskDraft{LaunchID: id, WhileLaunching: &typed}
	}
	data, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.path, data, 0600); err != nil {
		return err
	}
	s.mu.Lock()
	s.next = nil
	s.mu.Unlock()
	err = commit()
	if err != nil {
		after = before
	}
	if cleanup := writeDrafts(s.path, after); cleanup != nil {
		log.Printf("nova: finish launch draft: %v", cleanup)
		s.keep(after)
	}
	return err
}

// keep has drafts, which nobody changes any more, written soon.
func (s *draftSaver) keep(drafts map[string]state.ComposerDraft) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == nil {
		s.batch++
		batch := s.batch
		time.AfterFunc(draftSaveDelay, func() { s.saveBatch(batch) })
	}
	s.next = drafts
}

// save writes what changed since the last time.
func (s *draftSaver) save() { s.saveBatch(0) }

// saveBatch is save for the timer of a batch. If that was written before its time,
// the next one has a whole second again.
func (s *draftSaver) saveBatch(batch int) {
	s.write.Lock()
	defer s.write.Unlock()
	s.mu.Lock()
	if batch != 0 && batch != s.batch {
		s.mu.Unlock()
		return
	}
	drafts := s.next
	s.next = nil
	s.mu.Unlock()
	if drafts == nil {
		return
	}
	if err := writeDrafts(s.path, drafts); err != nil {
		log.Printf("nova: keep unsent messages: %v", err)
	}
}
