package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v4"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

var (
	ErrMemoryNotFound = errors.New("memory: topic not found")
)

type memoryFrontmatter struct {
	ID             string               `yaml:"id"`
	Scope          protocol.MemoryScope `yaml:"scope"`
	ProjectID      string               `yaml:"projectId,omitempty"`
	File           string               `yaml:"file"`
	Title          string               `yaml:"title"`
	Description    string               `yaml:"description,omitempty"`
	SourceThreadID string               `yaml:"sourceThreadId,omitempty"`
	Forgotten      bool                 `yaml:"forgotten,omitempty"`
	ForgottenAt    *time.Time           `yaml:"forgottenAt,omitempty"`
	CreatedAt      time.Time            `yaml:"createdAt"`
	UpdatedAt      time.Time            `yaml:"updatedAt"`
}

// MemoryStore persists inspectable, editable local Markdown memory topic files
// under `{dataDir}/memory/<scope>/<slug>.md` with soft forget and restore.
type MemoryStore struct {
	mu      sync.Mutex
	dataDir string
}

// NewMemoryStore initializes a MemoryStore rooted under dataDir.
func NewMemoryStore(dataDir string) *MemoryStore {
	return &MemoryStore{dataDir: dataDir}
}

// List returns memory topics matching scope, projectID, search query, and
// forgotten visibility.
func (m *MemoryStore) List(params protocol.MemoryListParams) ([]protocol.MemoryTopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	all, err := m.scanAllLocked()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(params.Query))
	var out []protocol.MemoryTopic
	for _, rec := range all {
		t := rec.topic
		if !params.IncludeForgotten && t.Forgotten {
			continue
		}
		if params.Scope != "" && t.Scope != params.Scope {
			continue
		}
		if params.ProjectID != "" && t.ProjectID != params.ProjectID {
			continue
		}
		if q != "" {
			hay := strings.ToLower(t.Title + "\n" + t.Description + "\n" + t.Body + "\n" + t.File)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// Get loads a single memory topic by ID.
func (m *MemoryStore) Get(id string) (protocol.MemoryTopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok, err := m.findByIDLocked(id)
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if !ok {
		return protocol.MemoryTopic{}, ErrMemoryNotFound
	}
	return rec.topic, nil
}

// Save creates or updates a Markdown memory topic file on disk.
func (m *MemoryStore) Save(params protocol.MemorySaveParams) (protocol.MemoryTopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(params.Title) == "" && strings.TrimSpace(params.File) == "" {
		return protocol.MemoryTopic{}, errors.New("memory: title or file is required")
	}
	scope := params.Scope
	if scope == "" {
		scope = protocol.MemoryScopeUser
	}

	now := time.Now().UTC()
	var existingPath string
	var existing *protocol.MemoryTopic
	if strings.TrimSpace(params.ID) != "" {
		if rec, ok, err := m.findByIDLocked(params.ID); err == nil && ok {
			existingPath = rec.path
			cp := rec.topic
			existing = &cp
		}
	}

	if params.BaseUpdatedAt != nil && (existing == nil || !existing.UpdatedAt.Equal(*params.BaseUpdatedAt)) {
		return protocol.MemoryTopic{}, fmt.Errorf("%w: the memory topic has changed meanwhile", store.ErrConflict)
	}

	id := strings.TrimSpace(params.ID)
	if id == "" {
		id = "mem_" + uuid.NewString()
	}

	slugSource := strings.TrimSuffix(strings.TrimSpace(params.File), ".md")
	if slugSource == "" {
		slugSource = params.Title
	}
	slug := sanitizeSlug(slugSource)
	if slug == "" {
		slug = id
	}
	// Never write over another topic, forgotten ones included. Without an ID the
	// caller means the topic of that name, as agents do to update one.
	base := slug
	for n := 2; strings.TrimSpace(params.ID) != ""; n++ {
		held, err := readMemoryFile(m.topicPath(scope, strings.TrimSpace(params.ProjectID), slug))
		if errors.Is(err, os.ErrNotExist) || (err == nil && held.ID == id) {
			break
		}
		slug = fmt.Sprintf("%s-%d", base, n)
	}
	fileName := slug + ".md"

	title := strings.TrimSpace(params.Title)
	if title == "" {
		title = slug
	}

	topic := protocol.MemoryTopic{
		ID:             id,
		Scope:          scope,
		ProjectID:      strings.TrimSpace(params.ProjectID),
		File:           fileName,
		Title:          title,
		Description:    strings.TrimSpace(params.Description),
		Body:           params.Body,
		SourceThreadID: strings.TrimSpace(params.SourceThreadID),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if existing != nil {
		topic.CreatedAt = existing.CreatedAt
		topic.Forgotten = existing.Forgotten
		topic.ForgottenAt = existing.ForgottenAt
	}

	targetPath := m.topicPath(topic.Scope, topic.ProjectID, slug)
	if err := writeMemoryFile(targetPath, topic); err != nil {
		return protocol.MemoryTopic{}, err
	}
	if existingPath != "" && canonicalEval(existingPath) != canonicalEval(targetPath) {
		_ = os.Remove(existingPath)
	}
	return topic, nil
}

// Forget marks a memory topic as forgotten (soft-delete) without losing its Markdown file.
func (m *MemoryStore) Forget(id string) (protocol.MemoryTopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok, err := m.findByIDLocked(id)
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if !ok {
		return protocol.MemoryTopic{}, ErrMemoryNotFound
	}
	now := time.Now().UTC()
	rec.topic.Forgotten = true
	rec.topic.ForgottenAt = &now
	rec.topic.UpdatedAt = now
	if err := writeMemoryFile(rec.path, rec.topic); err != nil {
		return protocol.MemoryTopic{}, err
	}
	return rec.topic, nil
}

// Restore clears the forgotten flag on a memory topic.
func (m *MemoryStore) Restore(id string) (protocol.MemoryTopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok, err := m.findByIDLocked(id)
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	if !ok {
		return protocol.MemoryTopic{}, ErrMemoryNotFound
	}
	rec.topic.Forgotten = false
	rec.topic.ForgottenAt = nil
	rec.topic.UpdatedAt = time.Now().UTC()
	if err := writeMemoryFile(rec.path, rec.topic); err != nil {
		return protocol.MemoryTopic{}, err
	}
	return rec.topic, nil
}

// Delete permanently removes the Markdown file for topic id.
func (m *MemoryStore) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok, err := m.findByIDLocked(id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMemoryNotFound
	}
	return os.Remove(rec.path)
}

type memoryRecord struct {
	path  string
	topic protocol.MemoryTopic
}

func (m *MemoryStore) topicPath(scope protocol.MemoryScope, projectID, slug string) string {
	scopeTok := sanitizeSlug(string(scope))
	if scopeTok == "" {
		scopeTok = string(protocol.MemoryScopeUser)
	}
	if (scope == protocol.MemoryScopeProject || scope == protocol.MemoryScopeProjectUser) && projectID != "" {
		return filepath.Join(m.dataDir, "memory", scopeTok, sanitizeSlug(projectID), slug+".md")
	}
	return filepath.Join(m.dataDir, "memory", scopeTok, slug+".md")
}

func (m *MemoryStore) scanAllLocked() ([]memoryRecord, error) {
	root := filepath.Join(m.dataDir, "memory")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil, nil
	}
	var records []memoryRecord
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		topic, parseErr := readMemoryFile(p)
		if parseErr != nil {
			return nil
		}
		records = append(records, memoryRecord{path: p, topic: topic})
		return nil
	})
	return records, err
}

func (m *MemoryStore) findByIDLocked(id string) (memoryRecord, bool, error) {
	all, err := m.scanAllLocked()
	if err != nil {
		return memoryRecord{}, false, err
	}
	for _, rec := range all {
		if rec.topic.ID == id {
			return rec, true, nil
		}
	}
	return memoryRecord{}, false, nil
}

func writeMemoryFile(path string, topic protocol.MemoryTopic) error {
	fm := memoryFrontmatter{
		ID:             topic.ID,
		Scope:          topic.Scope,
		ProjectID:      topic.ProjectID,
		File:           topic.File,
		Title:          topic.Title,
		Description:    topic.Description,
		SourceThreadID: topic.SourceThreadID,
		Forgotten:      topic.Forgotten,
		ForgottenAt:    topic.ForgottenAt,
		CreatedAt:      topic.CreatedAt,
		UpdatedAt:      topic.UpdatedAt,
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(fmBytes)
	buf.WriteString("---\n\n")
	buf.WriteString(strings.TrimRight(topic.Body, "\n"))
	buf.WriteByte('\n')
	return atomicWriteFile(path, buf.Bytes(), 0o600)
}

func readMemoryFile(path string) (protocol.MemoryTopic, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return protocol.MemoryTopic{}, err
	}
	fmBytes, body := splitYAMLFrontmatter(raw)
	if len(fmBytes) == 0 {
		info, _ := os.Stat(path)
		mod := time.Now().UTC()
		if info != nil {
			mod = info.ModTime().UTC()
		}
		base := filepath.Base(path)
		return protocol.MemoryTopic{
			ID:        "mem_" + sanitizeSlug(strings.TrimSuffix(base, ".md")),
			Scope:     protocol.MemoryScopeUser,
			File:      base,
			Title:     strings.TrimSuffix(base, ".md"),
			Body:      strings.TrimSpace(string(raw)),
			CreatedAt: mod,
			UpdatedAt: mod,
		}, nil
	}
	var fm memoryFrontmatter
	if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
		return protocol.MemoryTopic{}, err
	}
	return protocol.MemoryTopic{
		ID:             fm.ID,
		Scope:          fm.Scope,
		ProjectID:      fm.ProjectID,
		File:           fm.File,
		Title:          fm.Title,
		Description:    fm.Description,
		Body:           strings.TrimSpace(string(body)),
		SourceThreadID: fm.SourceThreadID,
		Forgotten:      fm.Forgotten,
		ForgottenAt:    fm.ForgottenAt,
		CreatedAt:      fm.CreatedAt,
		UpdatedAt:      fm.UpdatedAt,
	}, nil
}
