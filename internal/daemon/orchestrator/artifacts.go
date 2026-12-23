package orchestrator

import (
	"context"

	"glitched-nova/internal/protocol"
)

// ScanThreadArtifacts also prepares the ignored drop directory before a turn,
// including for threads that reuse an existing provider session.
func (e *Engine) ScanThreadArtifacts(ctx context.Context, thread protocol.Thread) (protocol.ArtifactListResult, error) {
	if thread.WorktreePath == "" && thread.ProjectID != "" {
		p, err := e.store.GetProject(ctx, thread.ProjectID)
		if err != nil {
			return protocol.ArtifactListResult{}, err
		}
		thread.WorktreePath = p.RootPath
	}
	res, err := e.store.ScanThreadArtifacts(ctx, thread)
	for _, a := range res.Artifacts {
		e.EmitHint(ctx, protocol.TableThreadArtifacts, protocol.HintInsert, a.ID, protocol.HintScopes{ThreadID: a.ThreadID, ProjectID: a.ProjectID})
	}
	return res, err
}
