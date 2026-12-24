package cowork

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
)

type taskSchedule struct {
	Title, Brief, ThreadID, TimeZone, Recurrence, Assignee, GmailConnectionID string
	LocalDue                                                                  string
	Repository                                                                string
	UI                                                                        bool
	Due                                                                       *time.Time
	DelaySeconds                                                              int64
}

func scheduleTask(w http.ResponseWriter, r *http.Request, d *database, a Account, space *Workspace) {
	var input taskSchedule
	if !decode(w, r, &input) {
		return
	}
	if saveTaskSchedule(r.Context(), w, d, a, space, input, space.threadAgent(input.ThreadID)) != nil {
		view(w, d, a)
	}
}

func saveTaskSchedule(ctx context.Context, w http.ResponseWriter, d *database, a Account, space *Workspace, input taskSchedule, fallback workspaceAgent) *Task {
	if !space.threadVisibleTo(input.ThreadID, a.ID) {
		fail(w, 404, "Conversation not found.")
		return nil
	}
	title, brief := strings.TrimSpace(input.Title), strings.TrimSpace(input.Brief)
	if title == "" || len(title) > 120 || brief == "" || len(brief) > 6000 || len(input.Repository) > 500 {
		fail(w, 400, "Enter a title and a task brief within the displayed limits.")
		return nil
	}
	location, err := time.LoadLocation(input.TimeZone)
	if input.LocalDue != "" {
		const format = "2006-01-02T15:04"
		if input.GmailConnectionID == "" || input.Due != nil || input.DelaySeconds != 0 ||
			input.TimeZone == "" || input.TimeZone == "Local" || err != nil {
			fail(w, 400, "Choose a local first run and a valid IANA time zone for the Gmail digest.")
			return nil
		}
		localDue, err := time.ParseInLocation(format, input.LocalDue, location)
		if err != nil || localDue.Format(format) != input.LocalDue {
			fail(w, 400, "Choose a valid local first run in the selected time zone.")
			return nil
		}
		input.Due = &localDue
	}
	if err != nil || input.TimeZone == "Local" {
		location = time.UTC
	}
	if input.Recurrence != "" && (recurrenceDays(input.Recurrence) == 0 || input.Due == nil || input.DelaySeconds != 0) {
		fail(w, 400, "Choose a first run date and time for a daily or weekly schedule.")
		return nil
	}
	now := time.Now()
	var due time.Time
	switch {
	case input.Due != nil && input.DelaySeconds == 0:
		due = input.Due.UTC()
	case input.Due == nil && input.DelaySeconds > 0 && input.DelaySeconds <= 31536000:
		due = now.Add(time.Duration(input.DelaySeconds) * time.Second).UTC()
	}
	if !due.After(now) {
		fail(w, 400, "Choose a future date or a timer of up to one year.")
		return nil
	}
	if input.Assignee == "" && space.threadHasRemovedAgent(input.ThreadID) {
		fail(w, http.StatusBadRequest, "Select an active agent for the scheduled run.")
		return nil
	}
	agent, member, ok := taskAssignee(d, space, input.Assignee, fallback)
	if !ok || member != "" {
		fail(w, 400, "Select an agent in this workspace for the scheduled run.")
		return nil
	}
	task := Task{
		ID: key(), Title: title, Brief: brief, Author: a.Name, Status: "Scheduled", Repository: strings.TrimSpace(input.Repository), UI: input.UI,
		MemoryMemberID: a.ID, PrivateMemberID: space.privateThreadOwner(input.ThreadID),
		ThreadID: input.ThreadID, AgentID: agent.ID, AgentRole: agent.Role, ScheduledFor: &due, ScheduledTimeZone: location.String(),
	}
	if input.Recurrence != "" {
		task.Recurrence, task.RecurrenceStart = input.Recurrence, &due
	}
	if input.GmailConnectionID != "" {
		if a.ID != space.Owner || hasActiveGuestGrant(d, space.ID, input.ThreadID) {
			fail(w, 403, "The workspace owner can schedule a private Gmail digest in Cowork web chat without guests.")
			return nil
		}
		task.PrivateMemberID, task.GmailConnectionID = a.ID, input.GmailConnectionID
		task.ThreadID, task.MemoryMemberID = "", ""
		if !validateGmailDigest(ctx, w, d, space, agent, task) {
			return nil
		}
	} else if !validateTaskAssignment(ctx, w, agent.Role, task) {
		return nil
	}
	space.Tasks = append(space.Tasks, task)
	if !saveTaskChange(w, d, "Could not save scheduled task.") {
		return nil
	}
	w.Header().Set("X-Cowork-Record-Id", task.ID)
	return &task
}

func configureGmailDigest(d *database, space *Workspace, agent workspaceAgent, request *workerRequest) {
	task := request.Task
	if task.PrivateMemberID == "" || task.PrivateMemberID != space.Owner || !space.AgentConnectionEnabled ||
		!providerConnectionID.MatchString(task.GmailConnectionID) ||
		(agent.ID != "" && !slices.Contains(agent.ConnectionIDs, task.GmailConnectionID)) {
		return
	}
	if stored := d.AgentConnectionKeys[space.ID]; stored != "" {
		aead, err := agentConnectionCipher(false)
		if err != nil {
			return
		}
		request.AgentConnectionKey, err = openAgentConnectionKey(aead, space.ID, stored)
		if err != nil {
			return
		}
	}
	ids := []string{task.GmailConnectionID}
	request.AgentConnectionWorkspace, request.AgentConnectionIDs = space.ID, &ids
}

func validateGmailDigest(ctx context.Context, w http.ResponseWriter, d *database, space *Workspace, agent workspaceAgent, task Task) bool {
	request := workerRequest{Task: task}
	configureGmailDigest(d, space, agent, &request)
	if request.AgentConnectionWorkspace == "" {
		fail(w, http.StatusUnprocessableEntity, "Choose a Gmail account enabled for this agent in Settings.")
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	mutex.Unlock()
	result, err := worker(ctx, "gmail-digest-check", request, "")
	mutex.Lock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "Cowork could not verify Gmail access. Try again shortly.")
		return false
	}
	if result.Error != "" || !result.ScopeAllowed {
		fail(w, http.StatusUnprocessableEntity, "The selected Gmail account is unavailable to this agent. Check its grant in Settings.")
		return false
	}
	return true
}

func recurrenceDays(recurrence string) int {
	switch recurrence {
	case "daily":
		return 1
	case "weekly":
		return 7
	default:
		return 0
	}
}

type scheduleUpdate struct {
	ID, Action, LocalDue     string
	Title, Brief, Recurrence *string
}

func updateSchedule(w http.ResponseWriter, r *http.Request, d *database, a Account, space *Workspace) {
	var input scheduleUpdate
	if !decode(w, r, &input) {
		return
	}
	if applyScheduleUpdate(r.Context(), w, d, a, space, input) != nil {
		view(w, d, a)
	}
}

func applyScheduleUpdate(ctx context.Context, w http.ResponseWriter, d *database, a Account, space *Workspace, input scheduleUpdate) *Task {
	for index := range space.Tasks {
		task := &space.Tasks[index]
		if task.ID != input.ID || !task.visibleTo(a.ID) || task.ScheduledFor == nil || task.RunRecurrence != "" {
			continue
		}
		if task.Status == "Canceled" && input.Action == "cancel" {
			w.Header().Set("X-Cowork-Record-Id", task.ID)
			return task
		}
		if task.Status != "Scheduled" && task.Status != "Paused" {
			fail(w, 409, "This schedule is no longer active.")
			return nil
		}
		now := time.Now()
		switch input.Action {
		case "pause":
			if task.RecurrenceStart == nil {
				fail(w, 400, "Only recurring schedules can be paused.")
				return nil
			}
			task.Status = "Paused"
		case "resume":
			if task.RecurrenceStart == nil {
				fail(w, 400, "Only recurring schedules can be resumed.")
				return nil
			}
			if task.Status == "Paused" && !task.ScheduledFor.After(now) {
				next := nextOccurrence(*task, now)
				task.ScheduledFor = &next
			}
			task.Status = "Scheduled"
		case "cancel":
			task.Status = "Canceled"
		case "edit":
			title, brief, recurrence := task.Title, task.Brief, task.Recurrence
			if input.Title != nil {
				title = strings.TrimSpace(*input.Title)
			}
			if input.Brief != nil {
				brief = strings.TrimSpace(*input.Brief)
			}
			if input.Recurrence != nil {
				recurrence = *input.Recurrence
			}
			if title == "" || len(title) > 120 || brief == "" || len(brief) > 6000 || (recurrence != "" && recurrenceDays(recurrence) == 0) {
				fail(w, 400, "Enter a title, a task brief, and a valid frequency.")
				return nil
			}
			updated := *task
			if input.LocalDue != "" {
				const localFormat = "2006-01-02T15:04"
				location, err := time.LoadLocation(task.ScheduledTimeZone)
				if err != nil {
					fail(w, 400, "This schedule has an invalid time zone.")
					return nil
				}
				due, err := time.ParseInLocation(localFormat, input.LocalDue, location)
				if err != nil || due.Format(localFormat) != input.LocalDue || !due.After(now) {
					fail(w, 400, "Choose a valid future date and time in the schedule’s time zone.")
					return nil
				}
				due = due.UTC()
				updated.ScheduledFor = &due
			}
			if recurrence == "" {
				updated.RecurrenceStart = nil
			} else if input.LocalDue != "" || task.Recurrence != recurrence {
				updated.RecurrenceStart = updated.ScheduledFor
			}
			updated.Title, updated.Brief, updated.Recurrence = title, brief, recurrence
			if task.GmailConnectionID == "" && (title != task.Title || brief != task.Brief) && !validateTaskAssignment(ctx, w, assignedTaskRole(space, updated), updated) {
				return nil
			}
			if task.GmailConnectionID == "" {
				updated.MemoryMemberID = a.ID
			}
			*task = updated
		default:
			fail(w, 400, "Choose a schedule action.")
			return nil
		}
		if !saveTaskChange(w, d, "Could not save schedule changes.") {
			return nil
		}
		w.Header().Set("X-Cowork-Record-Id", task.ID)
		return task
	}
	fail(w, 404, "Schedule not found.")
	return nil
}

// Use calendar dates in the schedule's time zone so offsets can change without drifting the scheduled hour.
func nextOccurrence(task Task, now time.Time) time.Time {
	location, err := time.LoadLocation(task.ScheduledTimeZone)
	if err != nil {
		location = time.UTC
	}
	start := task.RecurrenceStart.In(location)
	date := func(instant time.Time) time.Time {
		year, month, day := instant.In(location).Date()
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	firstDay, today, claimedDay := date(start), date(now), date(*task.ScheduledFor)
	interval := recurrenceDays(task.Recurrence)
	days := int((today.Unix() - firstDay.Unix()) / 86400)
	nextDay := today.AddDate(0, 0, -(days % interval))
	if !nextDay.After(claimedDay) {
		nextDay = claimedDay.AddDate(0, 0, interval)
	}
	atLocalTime := func(day time.Time) time.Time {
		year, month, dayOfMonth := day.Date()
		hour, minute, second := start.Clock()
		candidate := time.Date(year, month, dayOfMonth, hour, minute, second, start.Nanosecond(), location)
		// During a spring-forward gap, move forward by the gap if time.Date chose the earlier side.
		actualHour, actualMinute, actualSecond := candidate.Clock()
		wallDifference := (hour-actualHour)*3600 + (minute-actualMinute)*60 + second - actualSecond
		if date(candidate).Equal(day) && wallDifference > 0 {
			candidate = candidate.Add(time.Duration(wallDifference) * time.Second)
		}
		return candidate.UTC()
	}
	next := atLocalTime(nextDay)
	if !next.After(now) {
		next = atLocalTime(nextDay.AddDate(0, 0, interval))
	}
	return next
}
