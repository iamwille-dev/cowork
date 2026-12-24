package cowork

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (task Task) visibleTo(memberID string) bool {
	return task.PrivateMemberID == "" || task.PrivateMemberID == memberID
}

func taskAssignee(d *database, space *Workspace, selection string, fallback workspaceAgent) (workspaceAgent, string, bool) {
	if selection == "" {
		// Conversation and channel calls already supply their own default agent.
		return fallback, "", true
	}
	kind, id, _ := strings.Cut(selection, ":")
	switch kind {
	case "agent":
		if selection == "agent:" || id != "" {
			agent, ok := space.agent(id)
			return agent, "", ok
		}
	case "member":
		for _, member := range d.Accounts {
			if id != "" && member.ID == id && member.Workspace == space.ID {
				return workspaceAgent{}, id, true
			}
		}
	}
	return workspaceAgent{}, "", false
}

func createBoardTask(w http.ResponseWriter, r *http.Request, d *database, a Account, space *Workspace, channelRole string) {
	var input struct {
		Title, Brief, Repository, ThreadID, Assignee string
		UI, PlanOnly, Background                     bool
	}
	if !decode(w, r, &input) {
		return
	}
	if !space.threadVisibleTo(input.ThreadID, a.ID) {
		fail(w, 404, "Conversation not found.")
		return
	}
	if channelRole == "" && input.Assignee == "" && space.threadHasRemovedAgent(input.ThreadID) {
		fail(w, http.StatusConflict, "The agent for this conversation was removed. Start a new conversation to continue.")
		return
	}
	fallback := space.threadAgent(input.ThreadID)
	if channelRole != "" && channelRole != fallback.Role {
		fallback = workspaceAgent{Role: channelRole, Name: channelRole + " agent"}
		for _, agent := range space.Agents {
			if agent.Role == channelRole {
				fallback = agent
				break
			}
		}
	}
	agent, member, ok := taskAssignee(d, space, input.Assignee, fallback)
	if !ok || (space.privateThreadOwner(input.ThreadID) != "" && member != "" && member != a.ID) {
		fail(w, 400, "Select an eligible assignee for this conversation.")
		return
	}
	title, brief := strings.TrimSpace(input.Title), strings.TrimSpace(input.Brief)
	if title == "" || len(title) > 120 || brief == "" || len(brief) > 6000 || len(input.Repository) > 500 {
		fail(w, 400, "Enter a title and a task brief within the displayed limits.")
		return
	}
	task := Task{
		ID: key(), Title: title, Brief: brief, Repository: strings.TrimSpace(input.Repository),
		Author: a.Name, Status: "Assigned", UI: input.UI, ThreadID: input.ThreadID,
		AgentID: agent.ID, AgentRole: agent.Role, AssigneeMemberID: member,
		PrivateMemberID: space.privateThreadOwner(input.ThreadID),
		Background:      input.Background && !input.UI && strings.TrimSpace(input.Repository) == "",
	}
	if member == "" && !validateTaskAssignment(r.Context(), w, agent.Role, task) {
		return
	}
	now := time.Now().UTC()
	if member == "" {
		task.MemoryMemberID, task.QueuedAt = a.ID, &now
	}
	space.Tasks = append(space.Tasks, task)
	var request workerRequest
	if usesDeveloperWorkflow(task, agent.Role) && !input.PlanOnly {
		if next := nextWorkspaceTask(space, now, agent.Role); next != nil && next.ID == task.ID {
			request = startTaskRun(d, space, next, agent, now)
		}
	}
	if !saveTaskChange(w, d, "Could not save task.") {
		return
	}
	w.Header().Set("X-Cowork-Record-Id", task.ID)
	if request.Task.ID == "" {
		view(w, d, a)
		return
	}
	mutex.Unlock()
	err := executeTaskRun(request, true)
	mutex.Lock()
	if err != nil {
		fail(w, 500, "Task saved. Could not save the agent result.")
		return
	}
	latest, err := load()
	if err != nil {
		fail(w, 500, "Task saved. Could not reload workspace.")
		return
	}
	view(w, latest, a)
}

func boardTaskStatus(status string) bool {
	switch status {
	case "Assigned", "In progress", "Ready for review", "Blocked", "Completed":
		return true
	}
	return false
}

func taskRunActive(task Task, now time.Time) bool {
	return task.Status == "Running" && (task.ScheduledStarted != nil ||
		(task.WorkflowStarted != nil && now.Before(task.WorkflowStarted.Add(taskRunLease))))
}

type taskUpdate struct {
	ID, ExpectedStatus, Status string
	Assignee, Title, Brief     *string
}

type taskReview struct {
	Decision, By, Feedback string
	At                     time.Time
}

func reviewTask(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace) {
	var input struct {
		ID, ThreadID, Decision, Feedback string
	}
	if !decode(w, r, &input) {
		return
	}
	feedback := strings.TrimSpace(input.Feedback)
	if len(feedback) > 4000 || (input.Decision == "changes" && feedback == "") {
		fail(w, 400, "Describe the requested changes in up to 4,000 characters.")
		return
	}
	status := "Completed"
	switch input.Decision {
	case "approve":
	case "changes":
		status = "In progress"
	default:
		fail(w, 400, "Choose whether to approve the task or request changes.")
		return
	}
	for i := range space.Tasks {
		task := &space.Tasks[i]
		if task.ID != input.ID || task.ThreadID != input.ThreadID || !task.visibleTo(account.ID) {
			continue
		}
		now := time.Now()
		if code, message := applyTaskUpdate(d, space, task, taskUpdate{ExpectedStatus: "Ready for review", Status: status}, now); code != 200 {
			fail(w, code, message)
			return
		}
		task.Review = &taskReview{Decision: input.Decision, By: account.Name, Feedback: feedback, At: now}
		if saveTaskChange(w, d, "Could not save the task review.") {
			view(w, d, account)
		}
		return
	}
	fail(w, 404, "Task not found in this conversation.")
}

func applyTaskUpdate(d *database, space *Workspace, task *Task, input taskUpdate, now time.Time) (int, string) {
	if input.Status == "" && input.Assignee == nil && input.Title == nil && input.Brief == nil {
		return 400, "Choose a task change."
	}
	if input.ExpectedStatus == "" || input.ExpectedStatus != task.Status {
		return 409, "This task’s status changed. Refresh the task and try again."
	}
	if taskRunActive(*task, now) {
		return 409, "This task can be edited when the agent finishes its run."
	}
	updated := *task
	if input.Status != "" {
		if !boardTaskStatus(input.Status) {
			return 400, "Choose a status from the task board."
		}
		switch task.Status {
		case "Scheduled", "Paused", "Canceled":
			return 409, "Use the schedule controls to manage this task."
		}
		updated.Status = input.Status
		if input.Status == "Ready for review" && task.Status != input.Status {
			updated.Review = nil
		}
	}
	if input.Assignee != nil {
		if task.GmailConnectionID != "" {
			return 400, "Create a new Gmail digest to use a different agent."
		}
		if *input.Assignee == "" {
			return 400, "Select an agent or a team member."
		}
		agent, member, ok := taskAssignee(d, space, *input.Assignee, workspaceAgent{})
		if !ok {
			return 400, "Select an agent or a team member in this workspace."
		}
		if task.PrivateMemberID != "" && member != "" && member != task.PrivateMemberID {
			return 400, "A private task can only be assigned to its owner or an agent."
		}
		if member != "" && (task.Status == "Scheduled" || task.Status == "Paused") {
			return 400, "Scheduled runs require an agent assignee."
		}
		updated.AgentID, updated.AgentRole, updated.AssigneeMemberID = agent.ID, agent.Role, member
	}
	if input.Title != nil {
		updated.Title = strings.TrimSpace(*input.Title)
		if updated.Title == "" || len(updated.Title) > 120 {
			return 400, "Enter a task title within the displayed limit."
		}
	}
	if input.Brief != nil {
		updated.Brief = strings.TrimSpace(*input.Brief)
		if updated.Brief == "" || len(updated.Brief) > 6000 {
			return 400, "Enter a task brief within the displayed limit."
		}
	}
	if updated.Status == "Assigned" && updated.AssigneeMemberID == "" &&
		(task.Status != updated.Status || task.AgentID != updated.AgentID ||
			task.AgentRole != updated.AgentRole || task.AssigneeMemberID != updated.AssigneeMemberID) {
		now = now.UTC()
		updated.QueuedAt, updated.RetryAfter = &now, nil
	}
	if updated.Status != "Running" {
		updated.WorkflowStarted = nil
	}
	*task = updated
	return 200, ""
}

func updateBoardTask(w http.ResponseWriter, r *http.Request, d *database, a Account, space *Workspace) {
	var input taskUpdate
	if !decode(w, r, &input) {
		return
	}
	saveBoardTaskUpdate(r.Context(), w, d, a, space, input)
}

func saveBoardTaskUpdate(ctx context.Context, w http.ResponseWriter, d *database, a Account, space *Workspace, input taskUpdate) {
	for i := range space.Tasks {
		task := &space.Tasks[i]
		if task.ID != input.ID || !task.visibleTo(a.ID) {
			continue
		}
		updated := *task
		if code, message := applyTaskUpdate(d, space, &updated, input, time.Now()); code != 200 {
			fail(w, code, message)
			return
		}
		if updated.GmailConnectionID == "" && updated.AssigneeMemberID == "" && (input.Assignee != nil || task.Title != updated.Title || task.Brief != updated.Brief) {
			role := assignedTaskRole(space, updated)
			if role != "" && !validateTaskAssignment(ctx, w, role, updated) {
				return
			}
		}
		*task = updated
		if !saveTaskChange(w, d, "Could not save task changes.") {
			return
		}
		w.Header().Set("X-Cowork-Record-Id", task.ID)
		view(w, d, a)
		return
	}
	fail(w, 404, "Task not found in this workspace.")
}

func saveTaskChange(w http.ResponseWriter, d *database, message string) bool {
	err := save(d)
	if errors.Is(err, errStaleWorkspace) {
		fail(w, http.StatusConflict, "The workspace changed. Try again.")
	} else if err != nil {
		fail(w, http.StatusInternalServerError, message)
	}
	return err == nil
}

func findBoardTasks(w http.ResponseWriter, r *http.Request, space *Workspace, memberID string) {
	var input struct{ Query string }
	if !decode(w, r, &input) {
		return
	}
	replyBoardTaskMatches(w, space, memberID, input.Query)
}

func replyBoardTaskMatches(w http.ResponseWriter, space *Workspace, memberID, query string) {
	query = strings.ToLower(strings.TrimSpace(query))
	type match struct {
		ID, Title, Status, Author string
		PreviewURL                string      `json:",omitempty"`
		Review                    *taskReview `json:",omitempty"`
	}
	matches := []match{}
	more := false
	for i := len(space.Tasks) - 1; i >= 0; i-- {
		task := space.Tasks[i]
		if !task.visibleTo(memberID) {
			continue
		}
		if query != "" && task.ID != query && !strings.Contains(strings.ToLower(task.Title), query) {
			continue
		}
		if len(matches) == 20 {
			more = true
			break
		}
		result := match{ID: task.ID, Title: task.Title, Status: task.Status, Author: task.Author, Review: task.Review}
		for _, artifact := range task.Artifacts {
			if artifact.Name == "Sandbox preview" {
				result.PreviewURL = artifact.URL
				break
			}
		}
		matches = append(matches, result)
	}
	jsonReply(w, 200, map[string]any{"tasks": matches, "more": more})
}
