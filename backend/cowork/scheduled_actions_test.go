package cowork

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestScheduledConversationMessages(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("COWORK_AUTH", "")
	t.Setenv("AGENT_CONNECTION_ENCRYPTION_KEY", "")

	workspace, member, thread := key(), key(), key()
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	d.Accounts["user@example.com"] = Account{ID: member, Name: "Casey", Workspace: workspace}
	d.Workspaces[workspace] = &Workspace{ID: workspace, Role: "Developer", Owner: member,
		Agents:  []workspaceAgent{{ID: "sales-lead", Role: "Sales Lead", Name: "Sam"}},
		Threads: []Thread{{ID: thread, AgentID: "sales-lead"}},
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}

	id := "schedule_cowork-" + workspace + "-00000000-1111-2222-3333-444444444444"
	authorize := func(session, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("POST", "/api/schedule/authorize", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Cowork-Worker", session)
		response := httptest.NewRecorder()
		API(response, request)
		return response
	}
	message := fmt.Sprintf(`{"ID":%q,"ThreadID":%q,"Kind":"message","Text":"Reminder."}`, id, thread)
	if response := authorize("", message); response.Code != http.StatusForbidden {
		t.Fatalf("expected worker authorization requirement, got %d", response.Code)
	}
	response := authorize(newWorkerSession(member), message)
	var authorization struct{ Token string }
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &authorization) != nil || authorization.Token == "" {
		t.Fatalf("expected a schedule authorization, got %d", response.Code)
	}

	fire := func(schedule, token string, occurrence int64) int {
		request := httptest.NewRequest("POST", "/internal/schedule-fire",
			strings.NewReader(fmt.Sprintf(`{"ID":%q,"RunID":%q}`, schedule, fmt.Sprintf("sched_%s_%d", schedule, occurrence))))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		FireConversationSchedule(response, request)
		return response.Code
	}
	now := time.Now().UnixMilli()
	if code := fire(id+"x", authorization.Token, now); code != http.StatusForbidden {
		t.Fatalf("expected authorization to be bound to the schedule ID, got %d", code)
	}
	for _, occurrence := range []int64{now - 300_000, now - 300_000, now} {
		if code := fire(id, authorization.Token, occurrence); code != http.StatusNoContent {
			t.Fatalf("unexpected delivery status %d", code)
		}
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	messages := d.Workspaces[workspace].Threads[0].Messages
	if len(messages) != 2 || len(d.Workspaces[workspace].Messages) != 0 {
		t.Fatalf("expected one message per occurrence in the originating thread, got %+v", messages)
	}
	for _, message := range messages {
		if message.Text != "Reminder." || !message.Agent || message.Author != "Sam" {
			t.Fatalf("unexpected reminder message %+v", message)
		}
	}

	stubTaskScope(t, func(input workerRequest) string {
		if input.Role != "Sales Lead" || input.Task.Title != "Draft an update" {
			t.Errorf("unexpected scope check: %+v", input)
		}
		return `{"ScopeAllowed":true}`
	})
	taskID := "schedule_cowork-" + workspace + "-55555555-1111-2222-3333-444444444444"
	taskInput := fmt.Sprintf(`{"ID":%q,"ThreadID":%q,"Kind":"task","Title":"Draft an update","Brief":"Draft a sales update.","TimeZone":"America/Regina"}`, taskID, thread)
	response = authorize(newWorkerSession(member), taskInput)
	var taskAuthorization struct{ Token string }
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &taskAuthorization) != nil || taskAuthorization.Token == "" {
		t.Fatalf("expected task schedule authorization, got %d", response.Code)
	}
	for _, occurrence := range []int64{now - 300_000, now - 300_000, now} {
		if code := fire(taskID, taskAuthorization.Token, occurrence); code != http.StatusNoContent {
			t.Fatalf("unexpected queue status %d", code)
		}
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	space := d.Workspaces[workspace]
	if len(space.Tasks) != 2 || nextWorkspaceTask(space, time.Now(), "Sales Lead") == nil {
		t.Fatalf("expected both occurrences to be available to the task dispatcher, got %+v", space.Tasks)
	}
	for _, task := range space.Tasks {
		if task.Title != "Draft an update" || task.AgentID != "sales-lead" || task.ThreadID != thread || task.ScheduledTimeZone != "America/Regina" {
			t.Fatalf("unexpected scheduled task %+v", task)
		}
	}

	delete(d.Accounts, "user@example.com")
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	if code := fire(id, authorization.Token, now); code != http.StatusGone {
		t.Fatalf("expected authorization to stop after the member is removed, got %d", code)
	}
}
