package skills

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const overlayPluginManifest = `{"name":"glitched-nova","version":"1.0.0","description":"Skills Glitched Nova gives its agents"}`

// OverlaySource identifies where a Nova-managed skill was discovered.
type OverlaySource string

const (
	OverlaySourceProject OverlaySource = "project"
	OverlaySourceDataDir OverlaySource = "datadir"
	OverlaySourceHome    OverlaySource = "home"
	OverlaySourceDrive   OverlaySource = "drive"
	OverlaySourcePstack  OverlaySource = "pstack"
)

// OverlaySkill is one validated skill directory ready to stage into a run
// plugin overlay.
type OverlaySkill struct {
	Name                   string
	Description            string
	DisableModelInvocation bool
	Source                 OverlaySource
	Dir                    string
	Hash                   string
	folder                 os.FileInfo
}

// OverlaySet is the resolved set of skills staged for a harness session.
type OverlaySet struct {
	Skills []OverlaySkill
}

// Hash returns a deterministic content hash identifying this exact set of
// skill names and directory trees.
func (s OverlaySet) Hash() string {
	h := sha256.New()
	for _, sk := range s.Skills {
		fmt.Fprintf(h, "%s\x00%s\n", sk.Name, sk.Hash)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// OverlayRunsDir returns the root directory holding staged per-run skill
// plugin overlays under dataDir.
func OverlayRunsDir(dataDir string) string {
	return filepath.Join(dataDir, "run-skills")
}

// OverlaySkillFile returns the staged SKILL.md path inside root for name.
func OverlaySkillFile(root, name string) string {
	return filepath.Join(root, "skills", name, "SKILL.md")
}

// FindOverlaySkills collects Nova-owned skills from `.glitched-nova/skills`
// (project, then worktree fallback to projectRoot), `<dataDir>/skills`,
// `<homeDir>/.glitched-nova/skills`, and `<dataDir>/drive/skills`.
//
// `.agents/skills` and `.claude/skills` are intentionally omitted because Claude
// Code and Codex discover those natively. Precedence is project > dataDir >
// home > drive; disabled keys are excluded.
func FindOverlaySkills(dataDir, homeDir, cwd, projectRoot string, disabled map[string]bool) OverlaySet {
	return FindOverlaySkillsWithPstack(dataDir, homeDir, cwd, projectRoot, "", disabled)
}

// FindOverlaySkillsWithPstack collects Nova-owned skills into a single overlay
// with precedence project > dataDir > home > drive > pstack. When
// pstackSkillsDir is non-empty, its skills are merged as the lowest-precedence
// tier; disabled keys are excluded.
func FindOverlaySkillsWithPstack(dataDir, homeDir, cwd, projectRoot, pstackSkillsDir string, disabled map[string]bool) OverlaySet {
	dataDir = strings.TrimSpace(dataDir)
	homeDir = strings.TrimSpace(homeDir)
	cwd = strings.TrimSpace(cwd)
	projectRoot = strings.TrimSpace(projectRoot)
	pstackSkillsDir = strings.TrimSpace(pstackSkillsDir)

	dataCanon := ""
	worktreesCanon := ""
	if dataDir != "" {
		dataCanon = canonicalOverlayPath(dataDir)
		worktreesCanon = filepath.Join(dataCanon, "worktrees")
	}

	var tiers [][]OverlaySkill
	if base, projDir := overlayProjectSkillsDir(dataCanon, worktreesCanon, cwd, projectRoot); projDir != "" {
		tiers = append(tiers, scanOverlayRoot(OverlaySourceProject, projDir, canonicalOverlayPath(base), dataCanon, disabled))
	}

	var dataSkillsCanon string
	if dataDir != "" {
		dataSkillsDir := filepath.Join(dataDir, "skills")
		dataSkillsCanon = canonicalOverlayPath(dataSkillsDir)
		tiers = append(tiers, scanOverlayRoot(OverlaySourceDataDir, dataSkillsDir, "", dataCanon, disabled))
	}
	if homeDir != "" {
		homeSkillsDir := filepath.Join(homeDir, ".glitched-nova", "skills")
		if canonicalOverlayPath(homeSkillsDir) != dataSkillsCanon {
			tiers = append(tiers, scanOverlayRoot(OverlaySourceHome, homeSkillsDir, "", dataCanon, disabled))
		}
	}
	if dataDir != "" {
		driveSkillsDir := filepath.Join(dataDir, "drive", "skills")
		tiers = append(tiers, scanOverlayRoot(OverlaySourceDrive, driveSkillsDir, "", dataCanon, disabled))
	}
	if pstackSkillsDir != "" {
		tiers = append(tiers, scanOverlayRoot(OverlaySourcePstack, pstackSkillsDir, "", dataCanon, disabled))
	}

	seen := make(map[string]bool)
	var selected []OverlaySkill
	for _, tier := range tiers {
		for _, sk := range tier {
			key := strings.ToLower(sk.Name)
			if seen[key] {
				continue
			}
			seen[key] = true
			selected = append(selected, sk)
		}
	}
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].Name < selected[j].Name
	})
	return OverlaySet{Skills: selected}
}

func overlayProjectSkillsDir(dataCanon, worktreesCanon, cwd, projectRoot string) (base, dir string) {
	if cwd == "" {
		return "", ""
	}
	base = cwd
	if projectRoot != "" {
		if _, err := os.Lstat(filepath.Join(cwd, ".glitched-nova", "skills")); errors.Is(err, fs.ErrNotExist) {
			base = projectRoot
		}
	}
	baseCanon := canonicalOverlayPath(base)
	if dataCanon != "" && isWithinOverlayDir(baseCanon, dataCanon) && !isWithinOverlayDir(baseCanon, worktreesCanon) {
		return "", ""
	}
	return base, filepath.Join(base, ".glitched-nova", "skills")
}

func scanOverlayRoot(src OverlaySource, dir, projectBaseCanon, dataCanon string, disabled map[string]bool) []OverlaySkill {
	rootCanon := canonicalOverlayPath(dir)
	fi, err := os.Stat(rootCanon)
	if err != nil || !fi.IsDir() {
		return nil
	}
	if src == OverlaySourceProject && !isWithinOverlayDir(rootCanon, projectBaseCanon) {
		return nil
	}
	if src != OverlaySourceProject && dataCanon != "" && src != OverlaySourceDataDir && src != OverlaySourceDrive && src != OverlaySourcePstack && isWithinOverlayDir(rootCanon, dataCanon) {
		return nil
	}

	entries, err := os.ReadDir(rootCanon)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []OverlaySkill
	for _, ent := range entries {
		if len(out) >= overlayMaxSkills {
			break
		}
		name := ent.Name()
		if strings.HasPrefix(name, ".") || !validOverlaySkillName(name) {
			continue
		}
		if disabled[strings.ToLower(name)] {
			continue
		}
		if !ent.IsDir() && ent.Type()&fs.ModeSymlink == 0 {
			continue
		}
		sk, ok := loadOverlaySkill(src, filepath.Join(rootCanon, name), rootCanon, projectBaseCanon, dataCanon, name, disabled)
		if !ok {
			continue
		}
		out = append(out, sk)
	}
	return out
}

func loadOverlaySkill(src OverlaySource, skillPath, rootCanon, projectBaseCanon, dataCanon, dirName string, disabled map[string]bool) (OverlaySkill, bool) {
	target := canonicalOverlayPath(skillPath)
	fi, err := os.Stat(target)
	if err != nil || !fi.IsDir() {
		return OverlaySkill{}, false
	}
	switch src {
	case OverlaySourceProject:
		if !isWithinOverlayDir(target, projectBaseCanon) {
			return OverlaySkill{}, false
		}
	default:
		if dataCanon != "" && isWithinOverlayDir(target, dataCanon) && !isWithinOverlayDir(target, rootCanon) {
			return OverlaySkill{}, false
		}
	}

	var md []byte
	hash, err := walkOverlayTree(target, fi, func(rel string, _ bool, data []byte) error {
		if rel == "SKILL.md" {
			md = append([]byte(nil), data...)
		}
		return nil
	})
	if err != nil || md == nil {
		return OverlaySkill{}, false
	}
	fmName, fmDesc, fmDisableModel := parseOverlayFrontmatter(md)
	if fmName != "" && disabled[strings.ToLower(fmName)] {
		return OverlaySkill{}, false
	}
	return OverlaySkill{
		Name:                   dirName,
		Description:            fmDesc,
		DisableModelInvocation: fmDisableModel,
		Source:                 src,
		Dir:                    target,
		Hash:                   hash,
		folder:                 fi,
	}, true
}

func parseOverlayFrontmatter(raw []byte) (name, description string, disableModelInvocation bool) {
	norm := bytes.ReplaceAll(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(norm, []byte("---\n")) {
		return "", "", false
	}
	rest := norm[4:]
	var fm []byte
	if idx := bytes.Index(rest, []byte("\n---\n")); idx >= 0 {
		fm = rest[:idx]
	} else if bytes.HasSuffix(rest, []byte("\n---")) {
		fm = rest[:len(rest)-4]
	} else {
		return "", "", false
	}
	var doc struct {
		Name                   string `yaml:"name"`
		Description            string `yaml:"description"`
		DisableModelInvocation bool   `yaml:"disable-model-invocation"`
	}
	if yaml.Unmarshal(fm, &doc) != nil {
		return "", "", false
	}
	return strings.TrimSpace(doc.Name), strings.TrimSpace(doc.Description), doc.DisableModelInvocation
}

func validOverlaySkillName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isSep := c == '-' || c == '_'
		if i == 0 || i == len(name)-1 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && !isSep {
			return false
		}
	}
	return true
}

func canonicalOverlayPath(p string) string {
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

func isWithinOverlayDir(path, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// BuildOverlay materializes set as a read-only Claude Code plugin directory at
// `<dataDir>/run-skills/<set.Hash()>` and returns that path (or "" if empty).
func BuildOverlay(dataDir string, set OverlaySet) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" || len(set.Skills) == 0 {
		return "", nil
	}
	runs := OverlayRunsDir(dataDir)
	root := filepath.Join(runs, set.Hash())
	if _, err := os.Lstat(root); err == nil {
		return root, nil
	}
	if err := os.MkdirAll(runs, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(runs, ".build-")
	if err != nil {
		return "", err
	}
	if err := fillOverlayDir(tmp, set); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, root); err != nil {
		_ = os.RemoveAll(tmp)
		if _, statErr := os.Lstat(root); statErr == nil {
			return root, nil
		}
		return "", err
	}
	return root, nil
}

func fillOverlayDir(dir string, set OverlaySet) error {
	pluginDir := filepath.Join(dir, ".claude-plugin")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(overlayPluginManifest+"\n"), 0o444); err != nil {
		return err
	}
	for _, sk := range set.Skills {
		if err := copyOverlayTree(sk.Dir, sk.folder, filepath.Join(dir, "skills", sk.Name), sk.Hash); err != nil {
			return fmt.Errorf("skills: stage %s: %w", sk.Name, err)
		}
	}
	return nil
}

// ClearOverlays removes all staged skill overlays under dataDir.
func ClearOverlays(dataDir string) error {
	if strings.TrimSpace(dataDir) == "" {
		return nil
	}
	return os.RemoveAll(OverlayRunsDir(dataDir))
}
