package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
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

func readDrafts(path string) (map[string]state.ComposerDraft, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]state.ComposerDraft{}, nil
	}
	if err != nil {
		return nil, err
	}
	drafts := map[string]state.ComposerDraft{}
	return drafts, json.Unmarshal(data, &drafts)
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
	return s
}

// keepPhoneDrafts is keepDrafts for the phone app, whose shell has the drafts.
func keepPhoneDrafts(sh *mobile.Shell, dir string) *draftSaver {
	s, drafts := openDrafts(dir)
	sh.LoadDrafts(drafts, s.keep)
	return s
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
