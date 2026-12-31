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

	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/ui/state"
)

// clientDraftsFileName has what the composers of the desktop app hold unsent.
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
	return lifecycle.WriteFileAtomic(path, data, 0o600)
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

// draftSaver keeps st's drafts in a file, soon after they change.
type draftSaver struct {
	path string
	st   *state.AppState

	mu    sync.Mutex
	next  map[string]state.ComposerDraft // nil once written
	write sync.Mutex                     // held while writing, so that the newest are written last
}

const draftSaveDelay = time.Second

// keepDrafts gives st the drafts kept in dir and keeps them there from now on.
func keepDrafts(st *state.AppState, dir string) *draftSaver {
	s := &draftSaver{path: filepath.Join(dir, clientDraftsFileName), st: st}
	drafts, err := readDrafts(s.path)
	if err != nil {
		log.Printf("nova: read unsent messages: %v", err)
	}
	if drafts == nil {
		drafts = map[string]state.ComposerDraft{}
	}
	st.LoadDrafts(drafts, s.changed)
	return s
}

func (s *draftSaver) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == nil {
		time.AfterFunc(draftSaveDelay, s.save)
	}
	s.next = s.st.Drafts()
}

// save writes what changed since the last time.
func (s *draftSaver) save() {
	s.write.Lock()
	defer s.write.Unlock()
	s.mu.Lock()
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
