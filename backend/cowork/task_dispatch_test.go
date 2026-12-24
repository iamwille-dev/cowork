package cowork

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBackgroundTasksSaveDeliverablesAndRecordBlockers(t *testing.T) {
	useTestPostgres(t)
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	d.Workspaces["space"] = &Workspace{
		ID: "space", Role: "Developer",
		Tasks: []Task{
			{ID: "unavailable", Status: "Scheduled", ScheduledFor: &due},
			{ID: "note-only", Status: "Scheduled", ScheduledFor: &due},
			{ID: "general", Status: "Assigned", Background: true},
		},
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	previous := workerClient
	t.Cleanup(func() { workerClient = previous })
	workerClient = &http.Client{Transport: scheduledWorkerTransport(func(r *http.Request) (*http.Response, error) {
		var input workerRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			return nil, err
		}
		if r.URL.Path != "/scheduled-task" || input.Role != "Developer" {
			t.Errorf("unexpected worker route %q for %q", r.URL.Path, input.Role)
		}
		responses := map[string]string{
			"unavailable": `{"Error":"The required source is unavailable."}`,
			"note-only":   `{"Note":"Could not read the source."}`,
			"general":     `{"Reply":"Workshop checklist","Steps":["Read the supplied brief","Drafted the checklist"]}`,
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responses[input.Task.ID]))}, nil
	})}
	for range 3 {
		request, err := claimNextTask(now)
		if err != nil || request.Task.ID == "" {
			t.Fatalf("expected work to dispatch, got %q, %v", request.Task.ID, err)
		}
		if err := executeTaskRun(request, false); err != nil {
			t.Fatal(err)
		}
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	tasks := d.Workspaces["space"].Tasks
	for _, task := range tasks[:2] {
		if task.Status != "Failed" || task.Error == "" || task.Result != "" {
			t.Fatalf("unsuccessful occurrence was saved as a result: %+v", task)
		}
	}
	if task := tasks[2]; task.Status != "Ready for review" || task.Result != "Workshop checklist" || len(task.Steps) != 2 {
		t.Fatalf("expected a general Developer task to deliver its result: %+v", task)
	}
}

func TestDispatcherDoesNotReplayAnInterruptedBackgroundWrite(t *testing.T) {
	useTestPostgres(t)
	now := time.Now().UTC()
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	d.Accounts["casey"] = Account{ID: "member", Workspace: "space"}
	d.Workspaces["space"] = &Workspace{
		ID: "space", Role: "Product Manager",
		ToolGrants: map[string][]toolGrant{"member": {{Tool: "editDriveFile"}}},
		Tasks:      []Task{{ID: "edit", Status: "Assigned", MemoryMemberID: "member"}},
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	request, err := claimNextTask(now)
	if err != nil || !request.Task.RunMayWrite || request.DriveGrant == "" {
		t.Fatalf("write-capable claim was not recorded: task %q, %v", request.Task.ID, err)
	}
	replayed, err := claimNextTask(now.Add(taskRunLease))
	if err != nil || replayed.Task.ID != "" {
		t.Fatalf("interrupted write was replayed: %q, %v", replayed.Task.ID, err)
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	if task := d.Workspaces["space"].Tasks[0]; task.Status != "Failed" || !strings.Contains(task.Error, "partial work") {
		t.Fatalf("expected an explicit interrupted outcome: %+v", task)
	}
}

func TestTaskDispatcherWaitsForTheAssignedAgent(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	due := now.Add(-time.Minute)
	d.Accounts["owner"] = Account{ID: "owner", Workspace: "space"}
	d.Sessions["session"] = "owner"
	d.Workspaces["space"] = &Workspace{
		ID: "space", Role: "Developer",
		Agents: []workspaceAgent{{ID: "developer", Role: "Developer"}, {ID: "sales", Role: "Sales Lead", Name: "Sam"}},
		Tasks: []Task{
			{ID: "active", AgentID: "developer", Status: "Running", WorkflowStarted: &now},
			{ID: "meeting", AgentID: "sales", Status: "In progress"},
			{ID: "human", AssigneeMemberID: "owner", Status: "Assigned"},
			{ID: "removed", AgentID: "missing", Status: "Assigned"},
			{ID: "review", AgentID: "developer", Status: "Ready for review"},
			{ID: "timer", AgentID: "developer", Status: "Scheduled", ScheduledFor: &due},
			{ID: "old-backlog", AgentID: "sales", Status: "Assigned", Title: "Write outreach"},
			{ID: "scheduled-ui", AgentID: "developer", Status: "Scheduled", ScheduledFor: &due, UI: true},
		},
	}
	d.Workspaces["other"] = &Workspace{ID: "other", Role: "Developer", Tasks: []Task{
		{ID: "independent", Status: "Assigned"},
	}}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	previous := workerClient
	t.Cleanup(func() { workerClient = previous })
	var dispatched []string
	workerClient = &http.Client{Transport: scheduledWorkerTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/task-scope" {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ScopeAllowed":true}`))}, nil
		}
		var request workerRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		dispatched = append(dispatched, r.URL.Path+":"+request.Task.ID)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"Reply":"Deliverable","Note":"Completed the brief."}`))}, nil
	})}
	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "cowork_session", Value: "session"})
		response := httptest.NewRecorder()
		API(response, r)
		if response.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, response.Code, response.Body.String())
		}
		return response
	}
	created := post("task", `{"Title":"Update website","Brief":"Build the approved UI.","UI":true}`)
	newID := created.Header().Get("X-Cowork-Record-Id")
	if newID == "" || len(dispatched) != 0 {
		t.Fatalf("new assignment should wait for the developer, got id %q and dispatches %v", newID, dispatched)
	}
	claim := func(want string) workerRequest {
		t.Helper()
		request, err := claimNextTask(time.Now().UTC())
		if err != nil || request.Task.ID != want {
			t.Fatalf("claim = %q, %v, want %q", request.Task.ID, err, want)
		}
		return request
	}
	run := func(request workerRequest) {
		t.Helper()
		if err := executeTaskRun(request, false); err != nil {
			t.Fatal(err)
		}
	}
	other := claim("independent")
	if other.WorkspaceID != "other" {
		t.Fatalf("unexpected workspace: %q", other.WorkspaceID)
	}
	claim("")
	post("task/update", `{"ID":"meeting","ExpectedStatus":"In progress","Status":"Completed"}`)
	sales := claim("old-backlog")
	if sales.Role != "Sales Lead" || sales.TimeZone != "UTC" {
		t.Fatalf("unexpected background dispatch: %+v", sales)
	}
	run(sales)
	run(other)

	active := workerRequest{WorkspaceID: "space", Task: d.Workspaces["space"].Tasks[0]}
	if err := finishTaskRun(active, workerResponse{}, nil); err != nil {
		t.Fatal(err)
	}
	run(claim("timer"))
	run(claim("scheduled-ui"))
	run(claim(newID))
	claim("")

	if want := "/scheduled-task:old-backlog,/task:independent,/scheduled-task:timer,/task:scheduled-ui,/task:" + newID; strings.Join(dispatched, ",") != want {
		t.Fatalf("dispatches = %v, want %s", dispatched, want)
	}
	latest, err := load()
	if err != nil {
		t.Fatal(err)
	}
	tasks := latest.Workspaces["space"].Tasks
	if tasks[2].Status != "Assigned" || tasks[3].Status != "Assigned" ||
		tasks[6].Status != "Ready for review" || tasks[6].Result != "Deliverable" ||
		len(tasks[6].Notes) != 1 || tasks[6].Notes[0].Author != "Sam" ||
		tasks[6].Notes[0].Text != "Completed the brief." || tasks[6].Notes[0].At.Before(now) ||
		tasks[8].Status != "Ready for review" || tasks[8].WorkflowStarted != nil || len(tasks[8].Notes) != 1 {
		t.Fatalf("unexpected board after dispatch: %+v", tasks)
	}
}

func TestTaskDispatcherRecoversWithoutDuplicatingRecurringRuns(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	due := now.Add(-time.Hour)
	d.Workspaces["space"] = &Workspace{ID: "space", Role: "Developer", Tasks: []Task{
		{ID: "expired", AgentRole: "Developer", Status: "Running", WorkflowStarted: &due},
		{ID: "daily", Status: "Scheduled", ScheduledFor: &due, Recurrence: "daily", RecurrenceStart: &due},
	}}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	if request, err := claimNextTask(now); err != nil || request.Task.ID != "" {
		t.Fatalf("an expired developer workflow should not be replayed: %+v, %v", request.Task, err)
	}
	first, err := claimNextTask(now)
	if err != nil || first.Task.ID == "" || first.Task.ID == "daily" {
		t.Fatalf("expected a recurring instance, got %+v, %v", first.Task, err)
	}
	if err := finishTaskRun(first, workerResponse{}, syscall.ECONNREFUSED); err != nil {
		t.Fatal(err)
	}
	if request, err := claimNextTask(now); err != nil || request.Task.ID != "" {
		t.Fatalf("retry should wait for backoff: %+v, %v", request.Task, err)
	}
	retry, err := claimNextTask(time.Now().UTC().Add(taskRetryDelay))
	if err != nil || retry.Task.ID != first.Task.ID {
		t.Fatalf("expected to retry the same occurrence, got %+v, %v", retry.Task, err)
	}
	if err := finishTaskRun(first, workerResponse{Reply: "Old claim", Note: "Stale note"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := finishTaskRun(retry, workerResponse{Reply: "Current claim"}, nil); err != nil {
		t.Fatal(err)
	}
	latest, err := load()
	if err != nil {
		t.Fatal(err)
	}
	tasks := latest.Workspaces["space"].Tasks
	if len(tasks) != 3 || tasks[0].Status != "Failed" || tasks[0].Error == "" ||
		len(tasks[0].Notes) != 1 || tasks[0].Notes[0].Text != tasks[0].Error ||
		!tasks[1].ScheduledFor.Equal(due.AddDate(0, 0, 1)) || tasks[2].Result != "Current claim" ||
		len(tasks[2].Notes) != 1 || tasks[2].Notes[0].Text != "I saved the task result for review." {
		t.Fatalf("unexpected recovery state: %+v", tasks)
	}
}
