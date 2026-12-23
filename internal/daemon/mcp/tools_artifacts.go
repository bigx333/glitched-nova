package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"glitched-nova/internal/protocol"
)

func (s *Server) registerArtifactTools() {
	s.registerTool("artifact_list", "List this thread's saved verification artifacts, optionally filtered by PR or kind.",
		objSchema(map[string]any{
			"pr_number": intMinSchema("Filter by linked PR number.", 1),
			"kind":      enumSchema("string", "Filter by artifact type.", "screenshot", "recording", "file"),
		}), s.handleArtifactList)
	s.registerTool("artifact_save", "Persist a workspace file in this thread. Images (5 MiB) and recordings (50 MiB) are recognized by extension. Other files may be up to 10 MiB.",
		objSchema(map[string]any{
			"path":             strSchema("File inside this thread's workspace."),
			"public_url":       strSchema("Optional existing public asset URL for PR descriptions. This tool does not upload the file."),
			"duration_seconds": map[string]any{"type": "number", "minimum": 0, "description": "Optional recording duration in seconds."},
		}, "path"), s.handleArtifactSave)
	s.registerTool("artifact_attach_pr", "Link saved artifacts from this thread to a pull request. Optionally update the PR description with public links.",
		objSchema(map[string]any{
			"pr_number":    intMinSchema("Pull request number.", 1),
			"pr_url":       strSchema("Optional pull request URL."),
			"artifact_ids": strArraySchema("Artifact IDs. Omit to link all saved artifacts in this thread."),
			"update_body":  boolSchema("Update the Nova section of the PR description. Defaults to false."),
		}, "pr_number"), s.handleArtifactAttachPR)
}

func (s *Server) artifactContext() (string, error) {
	if err := s.requireClient(); err != nil {
		return "", err
	}
	return s.requireThreadID()
}

func (s *Server) handleArtifactList(ctx context.Context, raw json.RawMessage) (any, error) {
	threadID, err := s.artifactContext()
	if err != nil {
		return nil, err
	}
	args, err := decodeToolArgs[struct {
		PRNumber int                   `json:"pr_number"`
		Kind     protocol.ArtifactKind `json:"kind"`
	}](raw)
	if err != nil {
		return nil, err
	}
	return s.client.ArtifactList(ctx, protocol.ArtifactListParams{ThreadID: threadID, PRNumber: args.PRNumber, Kind: args.Kind})
}

func (s *Server) handleArtifactSave(ctx context.Context, raw json.RawMessage) (any, error) {
	threadID, err := s.artifactContext()
	if err != nil {
		return nil, err
	}
	args, err := decodeToolArgs[struct {
		Path            string  `json:"path"`
		PublicURL       string  `json:"public_url"`
		DurationSeconds float64 `json:"duration_seconds"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(args.Path) == "" {
		return nil, errInvalidArgs("path is required")
	}
	return s.client.ArtifactSave(ctx, protocol.ArtifactSaveParams{ThreadID: threadID, Path: args.Path, PublicURL: args.PublicURL, DurationSeconds: args.DurationSeconds})
}

func (s *Server) handleArtifactAttachPR(ctx context.Context, raw json.RawMessage) (any, error) {
	threadID, err := s.artifactContext()
	if err != nil {
		return nil, err
	}
	args, err := decodeToolArgs[struct {
		PRNumber   int      `json:"pr_number"`
		PRURL      string   `json:"pr_url"`
		IDs        []string `json:"artifact_ids"`
		UpdateBody bool     `json:"update_body"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.PRNumber <= 0 {
		return nil, errInvalidArgs("pr_number must be positive")
	}
	return s.client.ArtifactAttachPR(ctx, protocol.ArtifactAttachPRParams{ThreadID: threadID, PRNumber: args.PRNumber, PRURL: args.PRURL, ArtifactIDs: args.IDs, UpdateBody: args.UpdateBody})
}
