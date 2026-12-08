package pstack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"glitched-nova/internal/pstacksheet"
)

const defaultModelsSheetTemplate = `# Nova pstack model sheet
# Run /setup-pstack to detect available providers and configure per-role models.
# Add a line "session hook: off" to disable the pstack session preamble.
# defaults: 3
# budget: medium
`

// SaveModelsSheet atomically writes content to <dataDir>/pstack/models.md with
// 0600 permissions.
func (m *Manager) SaveModelsSheet(content string) error {
	m.packMu.Lock()
	defer m.packMu.Unlock()
	return m.saveModelsSheetLocked(content)
}

func (m *Manager) saveModelsSheetLocked(content string) error {
	if err := os.MkdirAll(m.rootDir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(m.ModelsPath(), []byte(content), 0o600)
}

func (m *Manager) ensureDefaultModelsSheet() error {
	m.packMu.Lock()
	defer m.packMu.Unlock()
	p := m.ModelsPath()
	if _, err := os.Stat(p); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return m.saveModelsSheetLocked(defaultModelsSheetTemplate)
}

func (m *Manager) readModelsSheet() string {
	b, err := os.ReadFile(m.ModelsPath())
	if err != nil {
		return ""
	}
	return string(b)
}

// BuildSystemPromptSection returns the pstack SessionStart preamble and active
// model sheet lines to append to the orchestrator's system prompt.
// It returns "" when pstack is disabled, not installed, running in a subagent,
// or when models.md contains a "session hook: off" directive.
func (m *Manager) BuildSystemPromptSection(enabled bool, isSubagent bool) string {
	if !enabled || isSubagent {
		return ""
	}

	m.packMu.RLock()
	defer m.packMu.RUnlock()

	if !m.isInstalledLocked() {
		return ""
	}

	modelsContent := m.readModelsSheet()
	hookDisabled, activeLines := pstacksheet.ActivePromptLines(modelsContent)
	if hookDisabled {
		return ""
	}

	preamble := ""
	if b, err := os.ReadFile(filepath.Join(m.packDir(), "session-start.md")); err == nil {
		preamble = strings.TrimSpace(string(b))
	}
	if preamble == "" {
		preamble = m.defaultSessionStartPreamble()
	}

	if len(activeLines) == 0 {
		return preamble
	}

	var sb strings.Builder
	sb.WriteString(preamble)
	sb.WriteString("\n\nModel sheet (")
	sb.WriteString(m.ModelsPath())
	sb.WriteString("):\n")
	sb.WriteString(strings.Join(activeLines, "\n"))
	return sb.String()
}

func (m *Manager) defaultSessionStartPreamble() string {
	potetoSkill := filepath.Join(m.packDir(), "skills", "poteto-mode", "SKILL.md")
	agentsDir := filepath.Join(m.packDir(), "agents")
	return fmt.Sprintf(`## Nova pstack (SessionStart)
You have Nova's managed pstack pack installed.
- For multi-file edits, architecture choices, unknown bugs, or perf work, read and follow %s first.
- Subagent personas live under %s.
- Use subagent_create to dispatch working subagents and review panels using the provider, model, and effort from the model sheet below.
- Call provider_capabilities to inspect available providers, models, and supported effort levels (for example during /setup-pstack).`, potetoSkill, agentsDir)
}
