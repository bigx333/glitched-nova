package panes

import (
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/ui/changes"
	"glitched-nova/internal/ui/state"
)

func FileBufferForTest(m *Manager, threadID, tabID string) *editor.Buffer {
	return m.fileStateFor(paneKey(threadID, tabID)).editorState.Buffer
}

func DiffTargetForTest(st *state.AppState, threadID string) (root, host, base string) {
	t := changes.TargetOf(st, threadID)
	return t.WorktreePath, t.HostID, t.BaseBranch
}

func SetFilesFilterForTest(m *Manager, threadID, tabID, filter string) {
	m.filesStateFor(paneKey(threadID, tabID)).filter.Set(filter)
}
