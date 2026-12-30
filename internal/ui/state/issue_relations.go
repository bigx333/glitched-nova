package state

import (
	"cmp"
	"context"
	"slices"

	"glitched-nova/internal/protocol"
)

// IssueRelationKinds are the ways in which an issue can relate to another.
var IssueRelationKinds = []protocol.IssueRelationKind{
	protocol.IssueRelationBlocks,
	protocol.IssueRelationBlockedBy,
	protocol.IssueRelationRelated,
	protocol.IssueRelationDuplicate,
}

func IssueRelationLabel(kind protocol.IssueRelationKind) string {
	switch kind {
	case protocol.IssueRelationBlocks:
		return "Blocks"
	case protocol.IssueRelationBlockedBy:
		return "Blocked by"
	case protocol.IssueRelationDuplicate:
		return "Duplicate"
	case protocol.IssueRelationRelated:
		return "Related"
	default:
		return string(kind)
	}
}

// AddIssueRelation relates the issue id to another one. added runs once the hub
// has done it.
func (s *AppState) AddIssueRelation(id, targetID string, kind protocol.IssueRelationKind, added func()) {
	if targetID == "" || targetID == id {
		return
	}
	kind = cmp.Or(kind, protocol.IssueRelationRelated)
	var made protocol.IssueRelation
	s.issueSending.RunOnHub(s, s.ActiveHub.ID+" relate "+id, func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodIssueRelationAdd, protocol.IssueRelationAddParams{IssueID: id, TargetIssueID: targetID, Kind: kind}, &made)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Add relation failed", err.Error())
			return
		}
		made.TargetIssueID, made.Kind = cmp.Or(made.TargetIssueID, targetID), cmp.Or(made.Kind, kind)
		if target := s.FindIssue(targetID); target != nil {
			made.TargetCode, made.TargetTitle = cmp.Or(made.TargetCode, target.Code), cmp.Or(made.TargetTitle, target.Title)
		}
		// The hub's list may have come before its answer.
		if iss := s.FindIssue(id); iss != nil && made.ID != "" && !hasRelation(iss, made.ID) {
			iss.Relations = append(slices.Clone(iss.Relations), made)
			s.Touch(DomainData)
		}
		added()
		s.PushToast(ToastSuccess, "Relation added", IssueRelationLabel(made.Kind)+" "+cmp.Or(made.TargetCode, made.TargetTitle))
	})
}

// AddingIssueRelation reports whether an AddIssueRelation of the issue id is on
// its way. The result is reactive.
func (s *AppState) AddingIssueRelation(id string) func() bool {
	return s.issueSending.Has(s.ActiveHub.ID + " relate " + id)
}

func hasRelation(iss *protocol.Issue, relID string) bool {
	return slices.ContainsFunc(iss.Relations, func(r protocol.IssueRelation) bool { return r.ID == relID })
}

// RemoveIssueRelation takes the relation relID off the issue id.
func (s *AppState) RemoveIssueRelation(id, relID string) {
	s.issueSending.RunOnHub(s, s.ActiveHub.ID+" unrelate "+relID, func(ctx context.Context, hub Backend) error {
		return hub.Call(ctx, protocol.MethodIssueRelationDelete, protocol.IDParams{ID: relID}, nil)
	}, func(err error) {
		if err != nil {
			s.PushToast(ToastError, "Remove relation failed", err.Error())
			return
		}
		if iss := s.FindIssue(id); iss != nil {
			iss.Relations = slices.DeleteFunc(slices.Clone(iss.Relations), func(r protocol.IssueRelation) bool { return r.ID == relID })
			s.Touch(DomainData)
		}
	})
}

// RemovingIssueRelation reports whether a RemoveIssueRelation is on its way.
// The result is reactive.
func (s *AppState) RemovingIssueRelation(relID string) func() bool {
	return s.issueSending.Has(s.ActiveHub.ID + " unrelate " + relID)
}
