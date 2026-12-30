package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// The hub owns the issues of its sandboxes. A sandbox passes every call about
// them on, and the hub decides by its own record which ones that machine may
// see: those made there, and those of the Captains that it starts crew for there.

const (
	hubIssuesPath     = hubRPCPrefix + "issues"
	methodIssueExport = "issue.export"
)

// hubIssueCall is a call about issues that a sandbox passes on.
type hubIssueCall struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	// CaptainID is that of the agent who asks, for the issues it makes.
	CaptainID string `json:"captainId,omitempty"`
	// Project is the one in Params, whose ID means nothing to the hub.
	Project *protocol.LaunchProject `json:"project,omitempty"`
	// ChangeID is that of a change, see issue_changes.go.
	ChangeID string `json:"changeId,omitempty"`
}

// --- On the sandbox ---

func (s *Server) issuesOnHub(ctx context.Context, req protocol.Request) (any, error) {
	call := hubIssueCall{Method: req.Method, Params: req.Params}
	if own := s.agentSelf(ctx); own.Kind == protocol.ThreadKindCaptain {
		call.CaptainID = own.ID
	} else if call.CaptainID = own.CaptainID; call.CaptainID == "" && own.ID != "" {
		if c, err := s.store.CrewCaptain(ctx, own.ID); err == nil {
			call.CaptainID = c.CaptainID
		}
	}
	var named struct {
		ProjectID string `json:"projectId"`
	}
	_ = json.Unmarshal(req.Params, &named)
	if named.ProjectID != "" {
		if p, err := s.store.GetProject(ctx, named.ProjectID); err == nil {
			call.Project = launchProject(p)
		}
	}
	switch req.Method {
	case protocol.MethodIssueCreate, protocol.MethodIssueUpdate, protocol.MethodIssueAddComment:
		return s.changeOnHub(ctx, call)
	}
	body, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	res, err := s.askHubForIssues(ctx, hubIssuesPath, body)
	if errors.Is(err, errHubSilent) {
		return nil, protocol.NewRPCError(protocol.ErrCodeUnavailable, "The Nova hub, which keeps the issues, didn't answer, so they can't be read now. Try again when it is back. New issues, updates and comments are saved on this VM until then.", true)
	}
	return res, err
}

// askHubForIssues returns errHubSilent when the hub gave no answer.
func (s *Server) askHubForIssues(ctx context.Context, path string, body []byte) (json.RawMessage, error) {
	status, raw, err := s.askHub(ctx, 0, path, body)
	var reply hubReply
	switch {
	case err == nil && status == http.StatusForbidden:
		return nil, errNotManaged
	case err == nil && status == http.StatusNotFound:
		return nil, refuse(protocol.ErrCodeUnsupported, "The Nova hub keeps the issues, but it runs an older version that can't share them with a VM. Update it first.")
	case err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil:
		return nil, errHubSilent
	case reply.Error != nil:
		return nil, reply.Error
	}
	return reply.Result, nil
}

func launchProject(p protocol.Project) *protocol.LaunchProject {
	return &protocol.LaunchProject{Name: p.Name, CloneURL: protocol.ProjectCloneURL(p), RepoIdentity: p.RepoIdentity}
}

// exportIssues returns a page of the issues that are only on this machine. It
// stays well below what a client reads at once.
func (s *Server) exportIssues(ctx context.Context, skip int) (store.IssueExport, error) {
	list, err := s.store.ListIssues(ctx, protocol.IssueListParams{IncludeArchived: true})
	if err != nil {
		return store.IssueExport{}, err
	}
	const enough = 4 << 20
	all := list.Issues
	out := store.IssueExport{IssueListResult: list, Projects: map[string]protocol.LaunchProject{}}
	out.Issues = nil
	// Nothing goes out that the hub would cut off anyway.
	out.States = out.States[:min(len(out.States), store.MaxIssueRows)]
	for i := range out.States {
		out.States[i].Name, out.States[i].Color = store.Cut(out.States[i].Name, store.MaxIssueName), ""
	}
	out.Labels = out.Labels[:min(len(out.Labels), store.MaxIssueRows)]
	for i := range out.Labels {
		out.Labels[i].Name, out.Labels[i].Color = store.Cut(out.Labels[i].Name, store.MaxIssueName), store.Cut(out.Labels[i].Color, store.MaxIssueName)
	}
	for _, iss := range all {
		out.MaxNumber = max(out.MaxNumber, iss.Number)
		for _, r := range iss.Relations {
			if skip == 0 && len(out.Relations) < store.MaxRelationsTaken {
				r.TargetCode, r.TargetTitle = "", ""
				out.Relations = append(out.Relations, r)
			}
		}
	}
	size, i := 0, max(skip, 0)
	for ; i < len(all) && len(out.Issues) < store.MaxIssuesTaken && size < enough; i++ {
		iss := all[i]
		iss.Description = store.Cut(iss.Description, store.MaxIssueText)
		iss.Relations = nil
		iss.Title = store.Cut(iss.Title, store.MaxIssueName)
		iss.LinkedPRURLs = iss.LinkedPRURLs[:min(len(iss.LinkedPRURLs), store.MaxIssueRows)]
		iss.LinkedThreadIDs = iss.LinkedThreadIDs[:min(len(iss.LinkedThreadIDs), store.MaxIssueRows)]
		for _, links := range [][]string{iss.LinkedPRURLs, iss.LinkedThreadIDs} {
			for i := range links {
				links[i] = store.Cut(links[i], store.MaxIssueName)
			}
		}
		raw, _ := json.Marshal(iss)
		if len(raw) > 4*enough {
			slog.Warn("an issue is too big for the hub to take over", "code", iss.Code, "bytes", len(raw))
			continue
		}
		size += len(raw)
		out.Issues = append(out.Issues, iss)
		comments, err := s.store.ListIssueComments(ctx, iss.ID)
		if err != nil {
			return out, err
		}
		ofThis := 0
		for _, c := range comments {
			raw, _ := json.Marshal(c)
			if ofThis += len(raw); ofThis > enough {
				break
			}
			size += len(raw)
			out.Comments = append(out.Comments, c)
		}
		if p, err := s.store.GetProject(ctx, iss.ProjectID); err == nil {
			if there := launchProject(p); len(there.RepoIdentity)+len(there.CloneURL) <= 2*store.MaxIssueName {
				there.Name = "" // The hub goes by the repo.
				out.Projects[p.ID] = *there
			}
		}
	}
	if i < len(all) {
		out.Next = i
	}
	return out, nil
}

// --- On the hub ---

// issueCaptains returns the Captains whose issues a sandbox may see.
func (s *Server) issueCaptains(ctx context.Context, hostID string) ([]string, error) {
	ids, err := s.store.RemoteCaptainsOn(ctx, hostID)
	if err != nil {
		return nil, err
	}
	links, err := s.store.CrewLinksOn(ctx, hostID)
	for _, l := range links {
		if l.ByHub {
			ids = append(ids, l.CaptainID)
		}
	}
	return ids, err
}

// answerIssues does what a sandbox asks for, with the issues it may see.
func (s *Server) answerIssues(ctx context.Context, hostID string, call hubIssueCall) (any, error) {
	res, err := s.answerIssueCall(ctx, hostID, call)
	if err != nil {
		return nil, err
	}
	return s.warnOfStrangers(ctx, protocol.Request{Method: call.Method, Params: call.Params}, res), nil
}

func (s *Server) answerIssueCall(ctx context.Context, hostID string, call hubIssueCall) (any, error) {
	select {
	case <-s.takeOverIssues(hostID):
	case <-time.After(issueTakeoverWait): // The rest of the issues work without it.
	}
	captains, err := s.issueCaptains(ctx, hostID)
	if err != nil {
		return nil, err
	}
	mayUse := func(iss protocol.Issue) bool {
		return iss.FromHostID == hostID || (iss.CaptainID != "" && slices.Contains(captains, iss.CaptainID))
	}
	get := func(id string) (protocol.Issue, error) {
		iss, err := s.store.GetIssue(ctx, id)
		if err != nil || !mayUse(iss) {
			return iss, protocol.NewRPCError(protocol.ErrCodeNotFound, "issue "+id+" isn't one of this VM or its Captain", false)
		}
		return iss, nil
	}
	show := func(iss protocol.Issue) protocol.Issue {
		iss.Relations = slices.DeleteFunc(iss.Relations, func(r protocol.IssueRelation) bool { _, err := get(r.TargetIssueID); return err != nil })
		return iss
	}
	do := func(params any) (any, error) {
		raw, err := protocol.MarshalParams(params)
		if err != nil {
			return nil, err
		}
		res, err := s.handleIssueRPC(ctx, protocol.Request{Method: call.Method, Params: raw})
		if iss, ok := res.(protocol.Issue); ok {
			res = show(iss)
		}
		return res, err
	}

	switch call.Method {
	case protocol.MethodIssueList:
		p, err := decodeParams[protocol.IssueListParams](call.Params)
		if err != nil {
			return nil, err
		}
		// Issues of a project that the hub doesn't have are stored without one.
		inProject := p.ProjectID != ""
		p.ProjectID = s.issueProject(ctx, p.ProjectID, call.Project)
		res, err := s.store.ListIssues(ctx, p)
		res.Issues = slices.DeleteFunc(res.Issues, func(iss protocol.Issue) bool {
			return !mayUse(iss) || (inProject && iss.ProjectID != p.ProjectID)
		})
		for i := range res.Issues {
			res.Issues[i] = show(res.Issues[i])
		}
		return res, err
	case protocol.MethodIssueGet, protocol.MethodIssueComments:
		p, err := decodeParams[protocol.IDParams](call.Params)
		if err != nil {
			return nil, err
		}
		if _, err := get(p.ID); err != nil {
			return nil, err
		}
		return do(p)
	case protocol.MethodIssueCreate:
		p, err := decodeParams[protocol.IssueCreateParams](call.Params)
		if err != nil {
			return nil, err
		}
		if p.CaptainID == "" && slices.Contains(captains, call.CaptainID) {
			p.CaptainID = call.CaptainID
		} else if p.CaptainID != "" && !slices.Contains(captains, p.CaptainID) {
			return nil, forbidden("%q isn't a Captain that the hub knows on this VM", p.CaptainID)
		}
		p.ProjectID, p.FromHostID = s.issueProject(ctx, p.ProjectID, call.Project), hostID
		if call.ChangeID != "" {
			p.ID = issueIDPrefix + call.ChangeID
		}
		return s.createIssue(ctx, p)
	case protocol.MethodIssueUpdate:
		p, err := decodeParams[protocol.IssueUpdateParams](call.Params)
		if err != nil {
			return nil, err
		}
		iss, err := get(p.ID)
		if err != nil {
			return nil, err
		}
		for _, id := range p.LinkedThreadIDs {
			if !slices.Contains(iss.LinkedThreadIDs, id) && !s.mayLinkThread(ctx, hostID, captains, id) {
				return nil, forbidden("thread %q belongs to another machine and another Captain, so it can't be linked from here", id)
			}
		}
		return do(p)
	case protocol.MethodIssueAddComment:
		p, err := decodeParams[protocol.IssueAddCommentParams](call.Params)
		if err != nil {
			return nil, err
		}
		if _, err := get(p.IssueID); err != nil {
			return nil, err
		}
		return do(p)
	case protocol.MethodIssueStateList, protocol.MethodIssueLabelList:
		return do(struct{}{})
	}
	return nil, forbidden("%s isn't available on a VM. The user can do that in the Nova app.", call.Method)
}

// mayLinkThread reports whether a sandbox may link a thread: one of its own or
// of its Captains, going by the hub's record of who has it.
func (s *Server) mayLinkThread(ctx context.Context, hostID string, captains []string, id string) bool {
	if slices.Contains(captains, id) {
		return true
	}
	if l, err := s.store.CrewLink(ctx, id); err == nil {
		return l.HostID == hostID || slices.Contains(captains, l.CaptainID)
	}
	if th, err := s.store.GetThread(ctx, id); err == nil {
		return th.CaptainID != "" && slices.Contains(captains, th.CaptainID)
	}
	if c, err := s.store.RemoteCaptain(ctx, id); err == nil {
		return c.HostID == hostID
	}
	s.remoteIndexMu.RLock()
	host := s.remoteThreads[id]
	s.remoteIndexMu.RUnlock()
	if host != "" {
		return host == hostID
	}
	host, _, err := s.store.LookupRemoteThreadHistoryCacheHost(ctx, id)
	return err == nil && (host == "" || host == hostID) // A thread that is new to the hub is no other machine's.
}

// issueProject returns the hub's project for one that a sandbox names, or "".
func (s *Server) issueProject(ctx context.Context, id string, there *protocol.LaunchProject) string {
	projects, err := s.store.ListProjectsByHost(ctx, protocol.ProjectListParams{HostID: string(protocol.HostKindLocal), IncludeArchived: true})
	if err != nil {
		return ""
	}
	i := slices.IndexFunc(projects, func(p protocol.Project) bool {
		if there == nil {
			return p.ID == id && id != ""
		}
		return sameRepo(p, *there)
	})
	if i < 0 {
		return ""
	}
	return projects[i].ID
}

// issueTakeover is the takeover of a sandbox's issues over one connection.
type issueTakeover struct {
	mu      sync.Mutex
	running chan struct{} // closed when the last try has ended
	done    bool
}

// issueTakeoverWait is how long an issue call waits for a takeover.
const issueTakeoverWait = 5 * time.Second

// greetIssuesOf takes over the issues of a sandbox that has connected.
func (s *Server) greetIssuesOf(ctx context.Context, hostID string) {
	if s.managesSandbox(ctx, hostID) {
		s.takeOverIssues(hostID)
	}
}

// takeOverIssues has the issues that are only on a sandbox copied to the hub,
// once for each connection, and returns what closes when that has ended. After a
// failure the next call tries again.
func (s *Server) takeOverIssues(hostID string) <-chan struct{} {
	v, _ := s.issueTakeovers.LoadOrStore(hostID, &issueTakeover{})
	t := v.(*issueTakeover)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running != nil {
		select {
		case <-t.running:
			if t.done {
				return t.running
			}
		default:
			return t.running
		}
	}
	running := make(chan struct{})
	t.running = running
	s.goCleanup(func() {
		ctx, cancel := context.WithTimeout(s.bgCtx, 2*time.Minute)
		defer cancel()
		err := s.copyIssues(ctx, hostID)
		if err != nil && s.bgCtx.Err() == nil {
			// One with an older novad has no such call.
			slog.Info("the issues of a sandbox stay there for now", "name", s.machineName(s.bgCtx, hostID), "host", hostID, "err", err)
		}
		t.mu.Lock()
		t.done = err == nil
		t.mu.Unlock()
		close(running)
	})
	return running
}

// copyIssues copies the issues that are only on a sandbox to the hub, page by
// page. The hub remembers each one that it took, so this can stop anywhere and
// run again.
func (s *Server) copyIssues(ctx context.Context, hostID string) error {
	cli, err := s.hosts.NoWakePeerClient(ctx, hostID)
	if err != nil {
		return err
	}
	const maxPages = 100
	var relations []protocol.IssueRelation // the first page has all of them
	for page, skip := 0, 0; page < maxPages; page++ {
		var there store.IssueExport
		if err := cli.Call(ctx, methodIssueExport, issueExportParams{Skip: skip}, &there); err != nil {
			return err
		}
		if page == 0 {
			relations = there.Relations[:min(len(there.Relations), store.MaxRelationsTaken)]
		}
		there.Relations = relations
		if err := s.takeOverPage(ctx, hostID, &there); err != nil {
			return err
		}
		if there.Next <= skip {
			break
		}
		if skip = there.Next; page == maxPages-1 {
			slog.Warn("a sandbox has more issues than the hub takes over", "name", s.machineName(ctx, hostID), "host", hostID, "taken", skip)
		}
	}
	return nil
}

type issueExportParams struct {
	Skip int `json:"skip"`
}

func (s *Server) takeOverPage(ctx context.Context, hostID string, there *store.IssueExport) error {
	captains, err := s.issueCaptains(ctx, hostID)
	if err != nil {
		return err
	}
	here, err := s.store.RemoteCaptainsOn(ctx, hostID)
	if err != nil {
		return err
	}
	there.Issues = there.Issues[:min(len(there.Issues), store.MaxIssuesTaken)]
	for i := range there.Issues {
		iss := &there.Issues[i]
		if !slices.Contains(captains, iss.CaptainID) {
			iss.CaptainID = ""
			if len(here) == 1 {
				iss.CaptainID = here[0]
			}
		}
		project, ok := there.Projects[iss.ProjectID]
		if iss.ProjectID = ""; ok {
			iss.ProjectID = s.issueProject(ctx, "", &project)
		}
		links := iss.LinkedThreadIDs[:min(len(iss.LinkedThreadIDs), store.MaxIssueRows)]
		iss.LinkedThreadIDs = slices.DeleteFunc(links, func(id string) bool { return !s.mayLinkThread(ctx, hostID, captains, id) })
	}
	taken, err := s.store.TakeOverIssues(ctx, hostID, s.machineName(ctx, hostID), *there)
	for _, id := range taken {
		s.engine.EmitHint(ctx, protocol.TableIssues, protocol.HintInsert, id, protocol.HintScopes{IssueID: id})
	}
	if len(taken) > 0 {
		s.engine.EmitHint(ctx, protocol.TableIssueLabels, protocol.HintUpdate, "", protocol.HintScopes{})
	}
	return err
}
