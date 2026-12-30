package state

import (
	"context"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

// LinkedPull is a pull request of a thread. Source is the crew thread that has
// it, or nil when it is the thread's own.
type LinkedPull struct {
	PR     protocol.PullRequest
	Source *protocol.Thread
}

// OpenPull says that a pull request in state s can still be merged or closed.
func OpenPull(s protocol.PullState) bool {
	return s == protocol.PullStateOpen || s == protocol.PullStateDraft
}

// OpenPullsCount counts the open pull requests, drafts too, for the badges.
func (s *AppState) OpenPullsCount() int {
	n := 0
	for _, pr := range s.Pulls {
		if OpenPull(pr.State) {
			n++
		}
	}
	return n
}

// HasCrew says that other threads work for th: it is a Captain.
func HasCrew(th *protocol.Thread) bool {
	return th != nil && (th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil)
}

// LinkedPulls returns the pull requests of a thread and, for a Captain, those
// of its crew and children: more holds the ones that the caller read itself.
// A pull request is a thread's when the hub linked it there or its head branch
// is the thread's branch. Open ones come first.
func (s *AppState) LinkedPulls(threadID string, more ...[]protocol.Thread) []LinkedPull {
	th, ok := s.KnownThread(threadID)
	if !ok {
		th = &protocol.Thread{ID: threadID}
	}
	owners := []*protocol.Thread{th}
	if HasCrew(th) {
		owners = append(owners, captainPullOwners(th, s.Threads, append(more, s.CaptainRosters[th.ID]))...)
	}
	for i, o := range owners {
		if th := s.read.byID[o.ID]; th != nil {
			owners[i] = th // no older than any list has it
		}
	}
	owns := func(o *protocol.Thread, pr protocol.PullRequest) bool {
		if pr.LinkedThreadID != "" {
			return pr.LinkedThreadID == o.ID
		}
		if o.Branch == "" || pr.HeadBranch != o.Branch {
			return false
		}
		return pr.ProjectID == "" || o.ProjectID == "" || pr.ProjectID == o.ProjectID
	}
	var out []LinkedPull
	for _, pr := range s.Pulls {
		if i := slices.IndexFunc(owners, func(o *protocol.Thread) bool { return owns(o, pr) }); i > 0 {
			out = append(out, LinkedPull{PR: pr, Source: owners[i]})
		} else if i == 0 {
			out = append(out, LinkedPull{PR: pr})
		}
	}
	slices.SortStableFunc(out, func(a, b LinkedPull) int {
		if oa, ob := OpenPull(a.PR.State), OpenPull(b.PR.State); oa != ob {
			if oa {
				return -1
			}
			return 1
		}
		return b.PR.UpdatedAt.Compare(a.PR.UpdatedAt)
	})
	return out
}

// captainPullOwners returns the Captain's direct children and crew from the
// cache and from the fetched lists: subagent-kind crew never reach the cache.
// The cache copy of a thread wins over a fetched one.
func captainPullOwners(captain *protocol.Thread, cached []protocol.Thread, fetched [][]protocol.Thread) []*protocol.Thread {
	member := make(map[string]bool)
	if captain.CaptainMeta != nil {
		for _, id := range captain.CaptainMeta.CrewIDs {
			member[id] = true
		}
	}
	for _, list := range fetched {
		for i := range list {
			member[list[i].ID] = true
		}
	}
	seen := map[string]bool{"": true, captain.ID: true}
	var out []*protocol.Thread
	for _, list := range append([][]protocol.Thread{cached}, fetched...) {
		for i := range list {
			t := &list[i]
			if !seen[t.ID] && (member[t.ID] || t.ParentThreadID == captain.ID || t.CaptainID == captain.ID) {
				seen[t.ID] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// CrewRead is what the hub says about the threads that work for one. Subagents
// and crew on other machines can be in neither the cache nor the rosters.
type CrewRead struct {
	Children, Crew       []protocol.Thread
	WithCrew             bool // whether Crew was asked for
	ChildrenErr, CrewErr error
}

// ReadCrew asks the hub for a thread's children and, withCrew, for a Captain's
// crew. Each has its own deadline, so that a slow one can't starve the other.
func ReadCrew(ctx context.Context, hub Backend, threadID string, withCrew bool) CrewRead {
	r := CrewRead{WithCrew: withCrew}
	ask := func(method string, out any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, crewReadTimeout)
		defer cancel()
		return hub.Call(ctx, method, protocol.IDParams{ID: threadID}, out)
	}
	var children protocol.ThreadChildrenResult
	r.ChildrenErr = ask(protocol.MethodThreadChildren, &children)
	r.Children = children.Children
	if withCrew {
		var crew protocol.ThreadListResult
		r.CrewErr = ask(protocol.MethodCaptainCrewList, &crew)
		r.Crew = crew.Threads
	}
	return r
}

const crewReadTimeout = 15 * time.Second

// LinkedIssues returns the issues that a thread is linked to.
func (s *AppState) LinkedIssues(threadID string) []protocol.Issue {
	var out []protocol.Issue
	for _, iss := range s.Issues {
		if slices.Contains(iss.LinkedThreadIDs, threadID) {
			out = append(out, iss)
		}
	}
	return out
}

// MoveThreadToFolder puts a thread in a folder, or in none for "".
func (s *AppState) MoveThreadToFolder(run RunCall, threadID, folderID string) {
	th, ok := s.KnownThread(threadID)
	if !ok || th.FolderID == folderID {
		return
	}
	was := th.FolderID
	s.TryThreadChange(run, threadID, "Failed to move thread to folder", func(th *protocol.Thread) { th.FolderID = folderID }, func(cur *protocol.Thread, tried, was protocol.Thread) {
		Back(&cur.FolderID, tried.FolderID, was.FolderID)
	}, func(ctx context.Context, hub Backend) error {
		if folderID != "" {
			return hub.Call(ctx, protocol.MethodFolderAssign, protocol.FolderThreadParams{FolderID: folderID, ThreadID: threadID}, nil)
		}
		return hub.Call(ctx, protocol.MethodFolderUnassign, protocol.FolderThreadParams{FolderID: was, ThreadID: threadID}, nil)
	})
}
