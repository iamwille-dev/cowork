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

func TestApprovalDecisionsArePrivateAndClaimedOnce(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	d.Accounts["reviewer"] = Account{ID: "reviewer", Name: "Avery", Workspace: "space"}
	d.Accounts["teammate"] = Account{ID: "teammate", Name: "Blake", Workspace: "space"}
	d.Sessions["reviewer-session"], d.Sessions["teammate-session"] = "reviewer", "teammate"
	space := &Workspace{ID: "space", Role: "Developer", AgentConnectionEnabled: true,
		Threads: []Thread{{ID: "thread"}},
		Tasks:   []Task{{ID: "task", ThreadID: "thread", Status: "Ready for review"}},
	}
	d.Workspaces[space.ID] = space
	action := approvalAction{Kind: githubIssueApproval, ConnectionID: "github", Owner: "example", Repo: "project", Title: "Exact draft", Body: "Original body"}
	second := action
	second.Title = "Decline this draft"
	ids := saveApprovalRequests(space, "reviewer", "thread", "", []approvalAction{action, action, second})
	if len(ids) != 2 {
		t.Fatalf("expected two unique approval records, got %v", ids)
	}
	native := approvalAction{Tool: "searchDrive", RunID: "cowork:space:resume-run", ToolCallID: "search",
		Scope: "", Args: json.RawMessage(`{"query":"checkout"}`)}
	once := native
	once.ToolCallID = "read"
	once.Tool = "readDriveFile"
	decline := native
	decline.ToolCallID = "edit"
	decline.Tool = "editDriveFile"
	nativeIDs := saveApprovalRequests(space, "reviewer", "thread", "", []approvalAction{native, once, decline})
	if len(nativeIDs) != 3 {
		t.Fatalf("expected three tool calls, got %v", nativeIDs)
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}

	post := func(route, session string, input map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(input)
		r := httptest.NewRequest(http.MethodPost, "/api/"+route, strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "cowork_session", Value: session})
		response := httptest.NewRecorder()
		API(response, r)
		return response
	}
	requireStatus := func(res *httptest.ResponseRecorder, expected int) {
		t.Helper()
		if res.Code != expected {
			t.Fatalf("received %d, want %d: %s", res.Code, expected, res.Body.String())
		}
	}
	decide := func(id, thread, decision, session string) *httptest.ResponseRecorder {
		return post("approval/decide", session, map[string]string{
			"ID": id, "ThreadID": thread, "Decision": decision, "Body": "Replacement from browser",
		})
	}

	previous := workerClient
	t.Cleanup(func() { workerClient = previous })
	requests := make(chan workerRequest, 2)
	resumed := make(chan workerRequest, 3)
	release := make(chan struct{})
	defer close(release)
	workerClient = &http.Client{Transport: scheduledWorkerTransport(func(r *http.Request) (*http.Response, error) {
		var request workerRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		if request.Resume != nil {
			resumed <- request
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"Reply":"Continued the conversation."}`))}, nil
		}
		requests <- request
		<-release
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"IssueNumber":42}`))}, nil
	})}
	requireStatus(decide(ids[0], "thread", "approve", "teammate-session"), http.StatusNotFound)
	requireStatus(decide(ids[0], "other", "approve", "reviewer-session"), http.StatusNotFound)
	requireStatus(decide(ids[1], "thread", "reject", "reviewer-session"), http.StatusOK)
	requireStatus(decide(ids[1], "thread", "approve", "reviewer-session"), http.StatusConflict)
	if len(requests) != 0 {
		t.Fatal("a denied or rejected approval reached the worker")
	}
	r := httptest.NewRequest(http.MethodGet, "/api/workspace", nil)
	r.AddCookie(&http.Cookie{Name: "cowork_session", Value: "teammate-session"})
	teammate := httptest.NewRecorder()
	API(teammate, r)
	requireStatus(teammate, http.StatusOK)
	if strings.Contains(teammate.Body.String(), action.Body) || strings.Contains(teammate.Body.String(), ids[0]) {
		t.Fatal("approval preview was visible to another member")
	}

	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- decide(ids[0], "thread", "approve", "reviewer-session") }()
	var request workerRequest
	select {
	case request = <-requests:
	case res := <-finished:
		t.Fatalf("approval did not reach the worker: %d %s", res.Code, res.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the approved action")
	}
	if request.Approval == nil || !request.Approval.sameCall(action) || request.AgentConnectionWorkspace != space.ID {
		t.Fatalf("worker received a different approval: %+v", request.Approval)
	}
	requireStatus(decide(ids[0], "thread", "approve", "reviewer-session"), http.StatusConflict)
	release <- struct{}{}
	response := <-finished
	requireStatus(response, http.StatusOK)
	if !strings.Contains(response.Body.String(), "https://github.com/example/project/issues/42") {
		t.Fatal("the approved issue URL was not returned")
	}

	requireStatus(decide(nativeIDs[0], "thread", "always", "reviewer-session"), http.StatusOK)
	requireStatus(decide(nativeIDs[1], "thread", "once", "reviewer-session"), http.StatusOK)
	requireStatus(decide(nativeIDs[2], "thread", "decline", "reviewer-session"), http.StatusOK)
	for i, call := range []approvalAction{native, once, decline} {
		select {
		case request := <-resumed:
			if request.Resume.RunID != call.RunID || request.Resume.ToolCallID != call.ToolCallID ||
				request.Resume.Declined != (i == 2) || len(request.ToolGrants) != 1 || request.ToolGrants[0] != native.grant() {
				t.Fatalf("unexpected resume request: %+v, grants %v", request.Resume, request.ToolGrants)
			}
		default:
			t.Fatal("missing resume request")
		}
	}

	feedback := map[string]string{"ID": "task", "ThreadID": "thread", "Decision": "changes", "Feedback": "Cover mobile."}
	requireStatus(post("task/review", "reviewer-session", feedback), http.StatusOK)
	requireStatus(post("task/review", "reviewer-session", feedback), http.StatusConflict)
	saved, err := load()
	if err != nil {
		t.Fatal(err)
	}
	task := saved.Workspaces[space.ID].Tasks[0]
	if task.Status != "In progress" || task.Review == nil || task.Review.By != "Avery" || task.Review.Feedback != "Cover mobile." {
		t.Fatalf("review not recorded: %+v", task)
	}
	grants := saved.Workspaces[space.ID].ToolGrants
	if len(grants) != 1 || len(grants["reviewer"]) != 1 || grants["reviewer"][0] != native.grant() {
		t.Fatalf("unexpected stored grants: %v", grants)
	}
}
