package cowork

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const githubIssueApproval = "github_create_issue"
const approvalExecutionTimeout = 4 * time.Minute

type approvalAction struct {
	Kind, ConnectionID, Owner, Repo, Title, Body string
	ConnectionLabel                              string `json:",omitempty"`
	Tool, Scope, RunID, ToolCallID, TimeZone     string
	Args                                         json.RawMessage `json:",omitempty"`
}

type toolGrant struct{ Tool, Scope string }

type toolApprovalResume struct {
	RunID, ToolCallID, Tool string
	Declined                bool `json:",omitempty"`
}

type actionApproval struct {
	ID, ThreadID, AgentID, MemberID, Status string
	Action                                  approvalAction
	DecidedAt                               time.Time
	IssueNumber                             int
	Failure                                 string `json:",omitempty"`
	AgentRole, Decision                     string `json:",omitempty"`
}

type actionApprovalView struct {
	ID, Status, Repository, Title, Body string
	ConnectionLabel                     string          `json:",omitempty"`
	IssueURL                            string          `json:",omitempty"`
	Failure                             string          `json:",omitempty"`
	Tool, Scope, Decision               string          `json:",omitempty"`
	Args                                json.RawMessage `json:",omitempty"`
}

var approvalRepoName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
var approvalToolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (action approvalAction) valid() bool {
	if action.RunID != "" {
		return approvalToolName.MatchString(action.Tool) && len(action.RunID) <= 128 &&
			action.ToolCallID != "" && len(action.ToolCallID) <= 256 && len(action.Scope) <= 256 &&
			len(action.Args) > 0 && len(action.Args) <= 1<<20 && action.Args[0] == '{' && json.Valid(action.Args)
	}
	validName := func(name string) bool {
		return approvalRepoName.MatchString(name) && name != "." && name != ".."
	}
	return action.Kind == githubIssueApproval && action.ConnectionID != "" && len(action.ConnectionID) <= 120 &&
		validName(action.Owner) && validName(action.Repo) && strings.TrimSpace(action.Title) != "" &&
		len(action.Title) <= 256 && len(action.Body) <= 48<<10
}

func saveApprovalRequests(space *Workspace, memberID, threadID, agentID string, actions []approvalAction) []string {
	var ids []string
	now := time.Now()
	for _, action := range actions {
		if !action.valid() || (action.RunID != "" && !strings.HasPrefix(action.RunID, "cowork:"+space.ID+":")) {
			continue
		}
		if slices.ContainsFunc(space.ActionApprovals, func(existing actionApproval) bool {
			return existing.MemberID == memberID && existing.ThreadID == threadID && existing.AgentID == agentID &&
				existing.Action.sameCall(action) && (existing.Status == "Pending" ||
				(existing.Status == "Running" && now.Sub(existing.DecidedAt) <= approvalExecutionTimeout))
		}) {
			continue
		}
		approval := actionApproval{
			ID: key(), ThreadID: threadID, AgentID: agentID, MemberID: memberID,
			Status: "Pending", AgentRole: space.threadAgent(threadID).Role, Action: action,
		}
		space.ActionApprovals = append(space.ActionApprovals, approval)
		ids = append(ids, approval.ID)
	}
	return ids
}

func (action approvalAction) sameCall(other approvalAction) bool {
	if action.RunID != "" || other.RunID != "" {
		return action.RunID == other.RunID && action.ToolCallID == other.ToolCallID
	}
	return action.Kind == other.Kind && action.ConnectionID == other.ConnectionID && action.Owner == other.Owner &&
		action.Repo == other.Repo && action.Title == other.Title && action.Body == other.Body
}

func (action approvalAction) grant() toolGrant {
	if action.RunID != "" {
		return toolGrant{Tool: action.Tool, Scope: action.Scope}
	}
	return toolGrant{Tool: githubIssueApproval, Scope: "connection:" + action.ConnectionID}
}

func approvalViews(approvals []actionApproval, memberID string, now time.Time) []actionApprovalView {
	views := make([]actionApprovalView, 0)
	for _, approval := range approvals {
		if approval.MemberID != memberID {
			continue
		}
		action := approval.Action
		status := approval.Status
		if status == "Running" && now.Sub(approval.DecidedAt) > approvalExecutionTimeout {
			status = "Outcome unknown"
		}
		view := actionApprovalView{
			ID: approval.ID, Status: status, Title: action.Title, Body: action.Body, ConnectionLabel: action.ConnectionLabel,
			Failure: approval.Failure, Tool: action.grant().Tool, Scope: action.grant().Scope, Decision: approval.Decision, Args: action.Args,
		}
		if action.Repo != "" {
			view.Repository = action.Owner + "/" + action.Repo
		}
		if action.Tool == githubIssueApproval {
			var args struct{ Owner, Repo string }
			if json.Unmarshal(action.Args, &args) == nil && approvalRepoName.MatchString(args.Owner) && approvalRepoName.MatchString(args.Repo) {
				view.Repository = args.Owner + "/" + args.Repo
			}
		}
		if approval.IssueNumber > 0 && view.Repository != "" {
			view.IssueURL = "https://github.com/" + view.Repository + "/issues/" + strconv.Itoa(approval.IssueNumber)
		}
		views = append(views, view)
	}
	return views
}

func prepareChatConnection(d *database, space *Workspace, agent workspaceAgent, threadID string, request *workerRequest) error {
	if agent.ID != "" {
		ids := append([]string{}, agent.ConnectionIDs...)
		request.AgentConnectionIDs = &ids
	}
	request.AgentConnectionPaused = !space.AgentConnectionEnabled && d.AgentConnectionKeys[space.ID] != ""
	if !space.AgentConnectionEnabled || (agent.ID != "" && len(agent.ConnectionIDs) == 0) || !protectCredentialThread(d, space.ID, threadID) {
		return nil
	}
	request.AgentConnectionWorkspace = space.ID
	stored := d.AgentConnectionKeys[space.ID]
	if stored == "" {
		return nil
	}
	aead, err := agentConnectionCipher(false)
	if err != nil {
		return err
	}
	request.AgentConnectionKey, err = openAgentConnectionKey(aead, space.ID, stored)
	return err
}

func prepareWebTurn(d *database, space *Workspace, account Account, agent workspaceAgent, threadID, zone string) (workerRequest, string, error) {
	hasGuests := hasActiveGuestGrant(d, space.ID, threadID)
	memory := space.memoryFor(account.ID, agent.ID)
	request := workerRequest{
		Role: agent.Role, AgentName: agent.Name, WorkspaceID: space.ID, ThreadID: threadID, TimeZone: zone,
		UseWorkspaceMemory: !hasGuests, ToolGrants: append([]toolGrant(nil), space.ToolGrants[account.ID]...),
		ScheduleSession:        newWorkerSession(account.ID),
		CanScheduleGmailDigest: account.ID == space.Owner && !hasGuests && space.AgentConnectionEnabled,
	}
	if !hasGuests {
		request.DriveGrant = newDriveGrant(space, account.ID, threadID, agent.ID, nil)
		request.AgentMemory = memory.Items
	}
	if err := prepareChatConnection(d, space, agent, threadID, &request); err != nil {
		return request, "", errors.New("Could not unlock the saved Agent Connection key.")
	}
	if agent.ID == "" && len(d.GitTokens[space.ID]) > 0 && protectCredentialThread(d, space.ID, threadID) {
		tokens, err := unlockGitTokens(space.ID, d.GitTokens[space.ID])
		if err != nil {
			return request, "", errors.New("Could not unlock the saved Git tokens.")
		}
		request.GitTokens = tokens
	}
	return request, memory.Revision, nil
}

func recordWebReply(space *Workspace, account Account, agent workspaceAgent, request workerRequest, memoryRevision string, result workerResponse) bool {
	messages := threadMessages(space, request.ThreadID)
	if messages == nil {
		return false
	}
	if request.UseWorkspaceMemory && result.AgentMemory != nil {
		items, err := normalizeAgentMemory(*result.AgentMemory)
		if err == nil {
			err = space.replaceAgentMemory(account.ID, agent.ID, memoryRevision, items)
		}
		confirmation := "Agent memory updated."
		if space.canManage(account) {
			confirmation += " View it in Settings → Agents."
		}
		if err != nil {
			confirmation = err.Error()
		}
		result.Reply = strings.TrimSpace(result.Reply + "\n\n" + confirmation)
	}
	reply := Message{Author: request.AgentName, Text: result.Reply, At: time.Now(), Agent: true}
	if space.threadAgent(request.ThreadID).ID == agent.ID && !space.threadHasRemovedAgent(request.ThreadID) {
		for i := range result.ApprovalRequests {
			result.ApprovalRequests[i].TimeZone = request.TimeZone
		}
		reply.ApprovalIDs = saveApprovalRequests(space, account.ID, request.ThreadID, agent.ID, result.ApprovalRequests)
	}
	if reply.Text != "" || len(reply.ApprovalIDs) > 0 {
		*messages = append(*messages, reply)
	}
	return true
}

func decideApproval(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace) {
	var input struct {
		ID, ThreadID, Decision string
	}
	if !decode(w, r, &input) {
		return
	}
	switch input.Decision {
	case "approve":
		input.Decision = "once"
	case "reject":
		input.Decision = "decline"
	case "once", "always", "decline":
	default:
		fail(w, 400, "Choose whether to approve once, always approve, or decline.")
		return
	}
	for i := range space.ActionApprovals {
		approval := &space.ActionApprovals[i]
		if approval.ID != input.ID || approval.ThreadID != input.ThreadID || approval.MemberID != account.ID {
			continue
		}
		if approval.Status != "Pending" {
			fail(w, 409, "This approval has already been decided.")
			return
		}
		if input.Decision == "decline" && approval.Action.RunID == "" {
			approval.Status, approval.Decision, approval.DecidedAt = "Declined", input.Decision, time.Now()
			if saveTaskChange(w, d, "Could not save the decision.") {
				view(w, d, account)
			}
			return
		}
		executeApproval(w, r, d, account, space, approval, input.Decision)
		return
	}
	fail(w, 404, "Approval not found in this conversation.")
}

func executeApproval(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace, approval *actionApproval, decision string) {
	threadID := approval.ThreadID
	agent := space.threadAgent(threadID)
	if !approval.Action.valid() || threadMessages(space, threadID) == nil || space.threadHasRemovedAgent(threadID) ||
		agent.ID != approval.AgentID || (approval.AgentRole != "" && agent.Role != approval.AgentRole) ||
		slackLinked(space, threadID) || telegramThread(space, threadID) {
		fail(w, 409, "The agent or conversation for this approval is no longer available.")
		return
	}
	zone := approval.Action.TimeZone
	if zone == "" {
		zone = "UTC"
	}
	request, memoryRevision, err := prepareWebTurn(d, space, account, agent, threadID, zone)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if approval.Action.RunID == "" && request.AgentConnectionWorkspace == "" {
		fail(w, 409, "The agent's connection is no longer available for this conversation.")
		return
	}
	session := ""
	if approval.Action.RunID == "" {
		request.Approval = &approval.Action
	} else {
		request.Resume = &toolApprovalResume{RunID: approval.Action.RunID, ToolCallID: approval.Action.ToolCallID,
			Tool: approval.Action.Tool, Declined: decision == "decline"}
		request.Messages = []Message{{Author: account.Name, SenderID: account.ID}}
		session = tokenFor(r)
		if clerkEnabled() {
			session = newWorkerSession(account.ID)
		}
	}
	if decision == "always" {
		grant := approval.Action.grant()
		if !slices.Contains(request.ToolGrants, grant) {
			request.ToolGrants = append(request.ToolGrants, grant)
			if space.ToolGrants == nil {
				space.ToolGrants = make(map[string][]toolGrant)
			}
			space.ToolGrants[account.ID] = request.ToolGrants
		}
	}
	id := approval.ID
	approval.Status, approval.Decision, approval.DecidedAt = "Running", decision, time.Now()
	if !saveTaskChange(w, d, "Could not save the decision.") {
		return
	}

	// Once claimed, never replay the provider write automatically.
	mutex.Unlock()
	result, runErr := worker(context.WithoutCancel(r.Context()), "approval", request, session)
	mutex.Lock()
	latest, err := load()
	if err != nil || latest.Workspaces[space.ID] == nil {
		fail(w, 500, "Could not reload the approval outcome.")
		return
	}
	for i := range latest.Workspaces[space.ID].ActionApprovals {
		current := &latest.Workspaces[space.ID].ActionApprovals[i]
		if current.ID != id || current.Status != "Running" {
			continue
		}
		switch {
		case runErr != nil:
			current.Status = "Outcome unknown"
		case result.Error != "":
			current.Status, current.Failure = "Could not run", result.Error
		case request.Resume != nil:
			current.Status, current.IssueNumber = "Approved", result.IssueNumber
			if decision == "decline" {
				current.Status = "Declined"
			}
			if !request.UseWorkspaceMemory || !hasActiveGuestGrant(latest, space.ID, threadID) {
				recordWebReply(latest.Workspaces[space.ID], account, agent, request, memoryRevision, result)
			}
		case result.IssueNumber > 0:
			current.Status, current.IssueNumber = "Approved", result.IssueNumber
		default:
			current.Status = "Outcome unknown"
		}
		if saveTaskChange(w, latest, "Could not save the outcome. Check before retrying.") {
			view(w, latest, account)
		}
		return
	}
	fail(w, 409, "The approval changed. Check before retrying.")
}
