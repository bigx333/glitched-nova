package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"glitched-nova/internal/protocol"
)

const (
	// MaxSkillsPerScope caps discovered skills per scope to bound scans.
	MaxSkillsPerScope = 128
	// MaxSkillFileBytes caps SKILL.md size read during discovery.
	MaxSkillFileBytes = 256 << 10
)

// SkillOption configures a SkillStore.
type SkillOption func(*SkillStore)

// WithGlobalSkillRoots overrides the user-global skill root directories
// (defaults to ~/.glitched-nova/skills, ~/.agents/skills, and ~/.claude/skills).
func WithGlobalSkillRoots(roots ...string) SkillOption {
	return func(s *SkillStore) {
		s.globalRoots = append([]string(nil), roots...)
		s.globalRootsSet = true
	}
}

// WithExtraGlobalSkillRoots prepends additional global skill directories
// (such as <dataDir>/skills) ahead of the default global roots unless
// WithGlobalSkillRoots overrides the list.
func WithExtraGlobalSkillRoots(roots ...string) SkillOption {
	return func(s *SkillStore) {
		for _, r := range roots {
			if strings.TrimSpace(r) != "" {
				s.extraGlobalRoots = append(s.extraGlobalRoots, r)
			}
		}
	}
}

// SkillStore discovers, parses, and persists SKILL.md files across project and
// user-global directories.
type SkillStore struct {
	globalRoots      []string
	globalRootsSet   bool
	extraGlobalRoots []string
}

// NewSkillStore creates a SkillStore.
func NewSkillStore(opts ...SkillOption) *SkillStore {
	s := &SkillStore{}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if !s.globalRootsSet {
		var roots []string
		roots = append(roots, s.extraGlobalRoots...)
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			roots = append(roots,
				filepath.Join(home, ".glitched-nova", "skills"),
				filepath.Join(home, ".agents", "skills"),
				filepath.Join(home, ".claude", "skills"),
			)
		}
		s.globalRoots = roots
	}
	return s
}

// Discover scans project skills (`.glitched-nova/skills/*/SKILL.md`,
// `.agents/skills/*/SKILL.md`, and `.claude/skills/*/SKILL.md` under
// projectRoot) and user global skills.
func (s *SkillStore) Discover(projectRoot, projectID string) ([]protocol.Skill, error) {
	var results []protocol.Skill
	seen := make(map[string]bool)

	scanRoots := func(roots []string, scope, projID string) {
		count := 0
		for _, root := range roots {
			if strings.TrimSpace(root) == "" || count >= MaxSkillsPerScope {
				continue
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
			for _, ent := range entries {
				if count >= MaxSkillsPerScope {
					break
				}
				if !ent.IsDir() {
					continue
				}
				skillPath := filepath.Join(root, ent.Name(), "SKILL.md")
				canon := canonicalEval(skillPath)
				if seen[canon] {
					continue
				}
				sk, err := ParseSkillFile(skillPath, scope, projID)
				if err != nil {
					continue
				}
				seen[canon] = true
				results = append(results, sk)
				count++
			}
		}
	}

	if strings.TrimSpace(projectRoot) != "" {
		scanRoots([]string{
			filepath.Join(projectRoot, ".glitched-nova", "skills"),
			filepath.Join(projectRoot, ".agents", "skills"),
			filepath.Join(projectRoot, ".claude", "skills"),
		}, "project", projectID)
	}
	scanRoots(s.globalRoots, "global", "")

	sort.Slice(results, func(i, j int) bool {
		if results[i].Scope != results[j].Scope {
			return results[i].Scope == "project"
		}
		return strings.ToLower(results[i].Name) < strings.ToLower(results[j].Name)
	})
	return results, nil
}

type skillFrontmatter struct {
	Name                   string `yaml:"name"`
	Description            string `yaml:"description"`
	Globs                  any    `yaml:"globs"`
	AlwaysApply            *bool  `yaml:"alwaysApply"`
	AlwaysApplySn          *bool  `yaml:"always_apply"`
	DisableModelInvocation bool   `yaml:"disable-model-invocation"`
}

// ParseSkillFile reads a SKILL.md file and parses its YAML frontmatter using
// go.yaml.in/yaml/v4.
func ParseSkillFile(path, scope, projectID string) (protocol.Skill, error) {
	f, _, err := openRegularReadOnly(path)
	if err != nil {
		return protocol.Skill{}, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, MaxSkillFileBytes))
	if err != nil {
		return protocol.Skill{}, err
	}

	fmRaw, body := splitYAMLFrontmatter(raw)
	var fm skillFrontmatter
	if len(fmRaw) > 0 {
		if err := yaml.Unmarshal(fmRaw, &fm); err != nil {
			return protocol.Skill{}, fmt.Errorf("skills: parse frontmatter %s: %w", path, err)
		}
	}

	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = filepath.Base(filepath.Dir(path))
	}
	alwaysApply := false
	if fm.AlwaysApply != nil {
		alwaysApply = *fm.AlwaysApply
	} else if fm.AlwaysApplySn != nil {
		alwaysApply = *fm.AlwaysApplySn
	}

	globs := normalizeGlobsField(fm.Globs)
	canon := canonicalEval(path)
	sum := sha256.Sum256([]byte(scope + ":" + canon))

	return protocol.Skill{
		ID:                     "skill_" + hex.EncodeToString(sum[:8]),
		Name:                   name,
		Description:            strings.TrimSpace(fm.Description),
		Scope:                  scope,
		ProjectID:              projectID,
		SourcePath:             canon,
		Globs:                  globs,
		AlwaysApply:            alwaysApply,
		DisableModelInvocation: fm.DisableModelInvocation,
		Enabled:                true,
		Content:                strings.TrimSpace(string(body)),
	}, nil
}

// skillMarker is a file in the folder that SaveSkill makes, with the ID of the
// skill. Only that says whose folder it is: a name or a path can lead to another.
const skillMarker = ".nova-skill"

// MakeSkillDir makes the folder dir of a skill, and those between base and it, but
// never base: a project's folder that moved away doesn't come back. Links on the
// way are followed. A skill without a copy has an empty dir, and only needs base.
func MakeSkillDir(base, dir string) error {
	if dir == "" {
		_, err := os.ReadDir(base)
		return err
	}
	if dir == base || dir == filepath.Dir(dir) {
		return nil
	}
	if err := MakeSkillDir(base, filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("skills: make the skill's folder: %w", err)
	}
	return nil
}

// SaveSkill writes a SKILL.md file under `<skillsRoot>/<slug>/SKILL.md` with
// YAML frontmatter and Markdown content, and marks the folder as the skill's. It
// has to be there, see MakeSkillDir.
func SaveSkill(skillsRoot string, skill protocol.Skill) (protocol.Skill, error) {
	if strings.TrimSpace(skillsRoot) == "" {
		return protocol.Skill{}, errors.New("skills: skillsRoot is required")
	}
	slug := sanitizeSlug(skill.Name)
	if slug == "" {
		return protocol.Skill{}, errors.New("skills: skill name is required")
	}
	dir := filepath.Join(skillsRoot, slug)
	if owner := SkillCopyOwner(dir); owner != "" && owner != skill.ID { // It came just now.
		return protocol.Skill{}, fmt.Errorf("skills: %s is another skill's folder", dir)
	}

	fmDoc := struct {
		Name                   string   `yaml:"name"`
		Description            string   `yaml:"description,omitempty"`
		Globs                  []string `yaml:"globs,omitempty"`
		AlwaysApply            bool     `yaml:"alwaysApply,omitempty"`
		DisableModelInvocation bool     `yaml:"disable-model-invocation,omitempty"`
	}{
		Name:                   strings.TrimSpace(skill.Name),
		Description:            strings.TrimSpace(skill.Description),
		Globs:                  skill.Globs,
		AlwaysApply:            skill.AlwaysApply,
		DisableModelInvocation: skill.DisableModelInvocation,
	}
	fmBytes, err := yaml.Marshal(&fmDoc)
	if err != nil {
		return protocol.Skill{}, err
	}

	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(fmBytes)
	buf.WriteString("---\n\n")
	buf.WriteString(strings.TrimSpace(skill.Content))
	buf.WriteByte('\n')

	if skill.ID != "" {
		if err := replaceFile(filepath.Join(dir, skillMarker), []byte(skill.ID+"\n"), 0o644); err != nil {
			return protocol.Skill{}, err
		}
	}
	skillPath := filepath.Join(dir, "SKILL.md")
	if err := replaceFile(skillPath, buf.Bytes(), 0o644); err != nil {
		return protocol.Skill{}, err
	}
	scope := skill.Scope
	if scope == "" {
		scope = "project"
	}
	return ParseSkillFile(skillPath, scope, skill.ProjectID)
}

// SkillCopyDir returns the folder in skillsRoot where SaveSkill puts a skill of
// this name, or "" if it saves none.
func SkillCopyDir(skillsRoot, name string) string {
	slug := sanitizeSlug(name)
	if slug == "" {
		return ""
	}
	return filepath.Join(skillsRoot, slug)
}

// SkillCopyOwner returns the ID of the skill that SaveSkill made dir for, or "" if
// nothing says so.
func SkillCopyOwner(dir string) string {
	f, _, err := openRegularReadOnly(filepath.Join(dir, skillMarker))
	if err != nil {
		return ""
	}
	defer f.Close()
	id, _ := io.ReadAll(io.LimitReader(f, 1<<10))
	return strings.TrimSpace(string(id))
}

// SkillCopyHolds reports whether the SKILL.md in dir is what SaveSkill writes for
// the skill.
func SkillCopyHolds(dir string, skill protocol.Skill) bool {
	has, err := ParseSkillFile(filepath.Join(dir, "SKILL.md"), "", "")
	return err == nil && has.Name == strings.TrimSpace(skill.Name) && has.Description == strings.TrimSpace(skill.Description) &&
		slices.Equal(has.Globs, normalizeGlobsField(skill.Globs)) &&
		has.AlwaysApply == skill.AlwaysApply && has.DisableModelInvocation == skill.DisableModelInvocation &&
		has.Content == strings.TrimSpace(strings.ReplaceAll(skill.Content, "\r\n", "\n"))
}

func splitYAMLFrontmatter(raw []byte) (frontmatter []byte, body []byte) {
	// Normalize CRLF -> LF for frontmatter delimiter matching.
	norm := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(norm, []byte("---\n")) {
		return nil, raw
	}
	rest := norm[4:]
	idx := bytes.Index(rest, []byte("\n---\n"))
	if idx >= 0 {
		return rest[:idx], rest[idx+5:]
	}
	if bytes.HasSuffix(rest, []byte("\n---")) {
		return rest[:len(rest)-4], nil
	}
	return nil, raw
}

func normalizeGlobsField(v any) []string {
	if v == nil {
		return nil
	}
	var out []string
	switch val := v.(type) {
	case string:
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	case []any:
		for _, item := range val {
			if s, ok := item.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					out = append(out, s)
				}
			}
		}
	case []string:
		for _, s := range val {
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == ' ' || r == '/' || r == '.':
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	res := strings.Trim(b.String(), "-")
	if len(res) > 80 {
		res = res[:80]
	}
	return res
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return replaceFile(path, data, perm)
}

// replaceFile is atomicWriteFile in a folder that has to be there.
func replaceFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := newReplacement(path)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
