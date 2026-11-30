package cowork

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGmailDigestScheduleKeepsResultsPrivateAndRechecksGrant(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	mail := strings.Repeat("m", 40)
	d.Accounts["owner"] = Account{ID: "owner", Workspace: "space"}
	d.Accounts["member"] = Account{ID: "member", Workspace: "space"}
	d.Sessions["owner"], d.Sessions["member"] = "owner", "member"
	space := &Workspace{ID: "space", Owner: "owner", Role: "Product Manager", AgentConnectionEnabled: true,
		Agents:  []workspaceAgent{{ID: "product-manager", Role: "Product Manager", ConnectionIDs: []string{mail, "other"}}},
		Threads: []Thread{{ID: "thread", AgentID: "product-manager"}}}
	d.Workspaces[space.ID] = space
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	previous := workerClient
	t.Cleanup(func() { workerClient = previous })
	var checks, runs int
	workerClient = &http.Client{Transport: scheduledWorkerTransport(func(r *http.Request) (*http.Response, error) {
		var request workerRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.AgentConnectionWorkspace != "space" || request.AgentConnectionIDs == nil ||
			len(*request.AgentConnectionIDs) != 1 || (*request.AgentConnectionIDs)[0] != mail ||
			request.Task.GmailConnectionID != mail || request.Task.ThreadID != "" || len(request.AgentMemory) != 0 {
			t.Fatalf("unexpected Gmail access: %+v", request)
		}
		body := `{"ScopeAllowed":true}`
		switch r.URL.Path {
		case "/gmail-digest-check":
			checks++
		case "/gmail-digest":
			runs++
			body = `{"Reply":"Private inbox digest","Note":"Summarized the inbox."}`
		default:
			t.Fatalf("unexpected worker request %q", r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	request := func(session, route, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		r := httptest.NewRequest(method, "/api/"+route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "cowork_session", Value: session})
		response := httptest.NewRecorder()
		API(response, r)
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", session, route, response.Code, want, response.Body)
		}
		return response
	}
	due := time.Now().UTC().Add(time.Hour)
	body, err := json.Marshal(taskSchedule{Title: "Gmail digest", Brief: "Summarize unread mail.", ThreadID: "thread", Recurrence: "daily", Due: &due, GmailConnectionID: mail})
	if err != nil {
		t.Fatal(err)
	}
	request("member", "task/schedule", string(body), 403)
	schedule := request("owner", "task/schedule", string(body), 200).Header().Get("X-Cowork-Record-Id")
	dispatch, err := claimNextTask(due)
	if err != nil || dispatch.Task.RunRecurrence != "daily" || dispatch.Task.PrivateMemberID != "owner" {
		t.Fatalf("expected private recurring instance, got %+v, %v", dispatch.Task, err)
	}
	if err := executeTaskRun(dispatch, false); err != nil {
		t.Fatal(err)
	}
	if result := request("owner", "workspace", "", 200).Body.String(); !strings.Contains(result, "Private inbox digest") || !strings.Contains(result, "Summarized the inbox.") {
		t.Fatalf("owner could not read the result: %s", result)
	}
	for _, list := range []*httptest.ResponseRecorder{
		request("member", "workspace", "", 200),
		request("member", "task/find", `{"Query":"Gmail digest"}`, 200),
	} {
		if strings.Contains(list.Body.String(), "Gmail digest") || strings.Contains(list.Body.String(), "Private inbox digest") {
			t.Fatal("private Gmail task appeared in a member response")
		}
	}
	request("member", "task/schedule/update", `{"ID":"`+schedule+`","Action":"cancel"}`, 404)
	request("member", "task/update", `{"ID":"`+dispatch.Task.ID+`","ExpectedStatus":"Ready for review","Status":"Completed"}`, 404)
	request("owner", "agent-grants", `{"Grants":{"product-manager":[]}}`, 200)
	revoked, err := claimNextTask(due.AddDate(0, 0, 1))
	if err != nil || revoked.Task.ID == "" || revoked.AgentConnectionWorkspace != "" {
		t.Fatalf("expected a run without the revoked grant, got %+v, %v", revoked.Task, err)
	}
	if err := executeTaskRun(revoked, false); err != nil {
		t.Fatal(err)
	}
	if result := request("owner", "workspace", "", 200).Body.String(); !strings.Contains(result, "Gmail access changed") {
		t.Fatalf("owner could not see the revoked grant failure: %s", result)
	}
	if checks != 1 || runs != 1 {
		t.Fatalf("unexpected Gmail dispatches: %d checks, %d runs", checks, runs)
	}
}

func TestSlackGmailDigestRequiresOwnerDMAndUsesEasternWallTime(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("MASTRA_ENCRYPTION_KEY", strings.Repeat("a", 48))
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	workspace, mailbox := strings.Repeat("a", 48), strings.Repeat("m", 40)
	owner := "owner@example.test"
	d.Accounts[owner] = Account{ID: "owner", Name: "Owner", Email: owner, Workspace: workspace}
	d.Accounts["teammate@example.test"] = Account{ID: "member", Email: "teammate@example.test", Workspace: workspace, WorkspaceAdmin: true}
	d.Workspaces[workspace] = &Workspace{ID: workspace, Owner: "owner", Role: "Product Manager", AgentConnectionEnabled: true,
		Agents: []workspaceAgent{{ID: "anna", Role: "Product Manager", ConnectionIDs: []string{mailbox}}},
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}

	previous := workerClient
	t.Cleanup(func() { workerClient = previous })
	checks := 0
	workerClient = &http.Client{Transport: scheduledWorkerTransport(func(r *http.Request) (*http.Response, error) {
		var request workerRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path != "/gmail-digest-check" || request.AgentConnectionWorkspace != workspace ||
			request.AgentConnectionIDs == nil || len(*request.AgentConnectionIDs) != 1 || (*request.AgentConnectionIDs)[0] != mailbox {
			t.Fatalf("unexpected worker request %q: %+v", r.URL.Path, request)
		}
		checks++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ScopeAllowed":true}`))}, nil
	})}

	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	march := time.Date(time.Now().Year()+1, time.March, 1, 7, 0, 0, 0, location)
	secondSunday := march.AddDate(0, 0, (7-int(march.Weekday()))%7+7)
	firstRun := secondSunday.AddDate(0, 0, -1)
	schedule := taskSchedule{Title: "Unread Gmail digest", Brief: "Summarize unread mail.", GmailConnectionID: mailbox,
		TimeZone: location.String(), LocalDue: firstRun.Format("2006-01-02T15:04"), Recurrence: "daily", ThreadID: "ignored"}
	call := func(actor channelActor, route string, data any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(struct {
			channelActor
			Data any
		}{actor, data})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/internal/channel-tools/"+route, strings.NewReader(string(body)))
		request.Header.Set("Authorization", "Bearer "+channelBridgeSecret("slack"))
		response := httptest.NewRecorder()
		ChannelToolBridge(response, request)
		if response.Code != status {
			t.Fatalf("%s got %d, want %d: %s", route, response.Code, status, response.Body)
		}
		return response
	}
	agent := "anna"
	dm := channelActor{WorkspaceID: workspace, Channel: "slack", Agent: "agent:" + agent, AgentInstance: &agent,
		Installation: "installed", Conversation: "slack:D123:", SenderID: "U123", VerifiedSlackEmail: "Owner@Example.Test"}
	for _, actor := range []channelActor{
		{Conversation: "slack:C123:1700000000.123", VerifiedSlackEmail: owner},
		{Conversation: "slack:G123:1700000000.123", VerifiedSlackEmail: owner},
		{Conversation: dm.Conversation, VerifiedSlackEmail: "teammate@example.test"},
		{Conversation: dm.Conversation},
	} {
		blocked := dm
		blocked.Conversation, blocked.VerifiedSlackEmail = actor.Conversation, actor.VerifiedSlackEmail
		if body := call(blocked, "context", taskSchedule{}, http.StatusOK).Body.String(); strings.Contains(body, "CanScheduleGmailDigest") {
			t.Fatalf("ineligible Slack sender received the scheduler: %s", body)
		}
		call(blocked, "task/schedule", schedule, http.StatusForbidden)
	}
	if body := call(dm, "context", taskSchedule{}, http.StatusOK).Body.String(); !strings.Contains(body, `"CanScheduleGmailDigest":true`) {
		t.Fatalf("owner did not receive the scheduler: %s", body)
	}
	ungranted := schedule
	ungranted.GmailConnectionID = strings.Repeat("x", 40)
	call(dm, "task/schedule", ungranted, http.StatusUnprocessableEntity)

	response := call(dm, "task/schedule", schedule, http.StatusOK)
	if body := response.Body.String(); strings.Contains(body, mailbox) || strings.Contains(body, "workspace") || strings.Contains(body, owner) {
		t.Fatalf("Slack received private workspace data: %s", body)
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	tasks := d.Workspaces[workspace].Tasks
	if len(tasks) != 1 || checks != 1 {
		t.Fatalf("got %d saved tasks and %d grant checks", len(tasks), checks)
	}
	task := tasks[0]
	if task.ID != response.Header().Get("X-Cowork-Record-Id") || task.PrivateMemberID != "owner" ||
		task.ThreadID != "" || task.MemoryMemberID != "" || task.ScheduledTimeZone != location.String() ||
		task.ScheduledFor == nil || !task.ScheduledFor.Equal(firstRun) {
		t.Fatalf("unexpected private schedule: %+v", task)
	}
	if next := nextOccurrence(task, firstRun); !next.Equal(secondSunday) || next.Sub(firstRun) != 23*time.Hour {
		t.Fatalf("Eastern run drifted across daylight saving: %s", next)
	}
	pause := scheduleUpdate{ID: task.ID, Action: "pause"}
	blocked := dm
	blocked.VerifiedSlackEmail = "teammate@example.test"
	call(blocked, "task/schedule/update", pause, http.StatusNotFound)
	call(dm, "task/schedule/update", pause, http.StatusOK)
	title := "Morning inbox"
	call(dm, "task/schedule/update", scheduleUpdate{ID: task.ID, Action: "edit", Title: &title}, http.StatusOK)
	call(dm, "task/schedule/update", scheduleUpdate{ID: task.ID, Action: "resume"}, http.StatusOK)
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	updated := d.Workspaces[workspace].Tasks[0]
	if updated.Title != title || updated.Brief != task.Brief || updated.Recurrence != "daily" || updated.Status != "Scheduled" {
		t.Fatalf("schedule update changed unrequested fields: %+v", updated)
	}

	context := call(dm, "context", taskSchedule{}, http.StatusOK)
	var private struct {
		DriveGrant    string
		PrivateMemory *agentMemory
	}
	if err := json.Unmarshal(context.Body.Bytes(), &private); err != nil || private.PrivateMemory == nil {
		t.Fatalf("missing private tools in verified DM: %v", err)
	}
	grant, valid := parseDriveGrant(private.DriveGrant)
	if _, actor, authorized := authorizeDriveWorker(d, grant); !valid || !authorized || actor.Account.ID != "owner" {
		t.Fatal("Drive grant did not authorize the verified member")
	}
	shared := dm
	shared.Conversation = "slack:C123:1700000000.123"
	update := map[string]any{"Revision": private.PrivateMemory.Revision, "Items": []string{"Prefers short replies."}}
	call(shared, "memory", update, http.StatusForbidden)
	call(dm, "memory", update, http.StatusOK)
	call(dm, "memory", update, http.StatusConflict)
	d, err = load()
	if err != nil || d.Workspaces[workspace].memoryFor("owner", agent).Items[0] != "Prefers short replies." {
		t.Fatalf("private memory was not saved: %v", err)
	}

}
