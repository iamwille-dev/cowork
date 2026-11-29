package cowork

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTeamInviteExpiryAndLegacyCodes(t *testing.T) {
	d := emptyDatabase()
	space := &Workspace{ID: "team", Invite: "legacy", TeamInvitations: map[string]teamInvitation{}}
	d.Workspaces[space.ID] = space
	d.Workspaces["new"] = &Workspace{ID: "new"}
	now := time.Now()
	token := teamInvitePrefix + key()
	space.TeamInvitations[hashToken(token)] = teamInvitation{Email: "test@example.com", Role: teamAdministrator, Expires: now}
	account := Account{ID: "member", Email: "test@example.com"}
	if joined, _ := joinInvitedWorkspace(d, &account, token, now); joined {
		t.Fatal("expired invitation granted access")
	}
	if joined, _ := joinInvitedWorkspace(d, &account, " ", now); joined {
		t.Fatal("expired or blank invitation granted access")
	}
	if invites := teamInvitations(space, now); len(invites) != 1 || invites[0].Status != "Expired" || invites[0].EmailStatus != "Link only" {
		t.Fatalf("expired invitation should remain visible with its status: %+v", invites)
	}
	if joined, inviter := joinInvitedWorkspace(d, &account, " legacy ", now); !joined || inviter != "" || account.Workspace != space.ID || account.WorkspaceAdmin {
		t.Fatal("legacy invitation should grant member access")
	}
}

func TestTeamInvitationAndPermissions(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("COWORK_AUTH", "")
	request := func(method, route, body string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		result := httptest.NewRecorder()
		API(result, r)
		if result.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, route, result.Code, want, result.Body.String())
		}
		return result
	}
	type teamView struct {
		Admin       bool
		ViewerID    string
		Workspace   Workspace
		TeamInvites []teamInvitationView
	}
	read := func(response *httptest.ResponseRecorder, output any) {
		t.Helper()
		if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
			t.Fatal(err)
		}
	}
	invite := func(cookie *http.Cookie, email, role string) (id, code string) {
		t.Helper()
		var grant struct{ ID, Token string }
		read(request("POST", "team/invite", `{"Email":"`+email+`","Role":"`+role+`"}`, cookie, http.StatusCreated), &grant)
		if grant.ID != hashToken(grant.Token) || !strings.HasPrefix(grant.Token, teamInvitePrefix) {
			t.Fatal("expected a token and separately addressable invitation")
		}
		return grant.ID, grant.Token
	}
	signup := func(email, code string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return request("POST", "signup", `{"Name":"Teammate","Email":"`+email+`","Password":"test password","Role":"Developer","Invite":"`+code+`"}`, nil, want)
	}
	created := signup("owner@example.com", "", http.StatusOK)
	owner := created.Result().Cookies()[0]
	var ownerView teamView
	read(created, &ownerView)
	if !ownerView.Admin {
		t.Fatal("workspace creator should have administrator access")
	}

	_, first := invite(owner, "member@example.com", teamAdministrator)
	_, code := invite(owner, " MEMBER@example.com ", teamMember)
	marked := request("POST", "team/invite/sent", `{"Token":"`+code+`"}`, owner, http.StatusOK)
	if !strings.Contains(marked.Body.String(), `"EmailStatus":"Sent"`) {
		t.Fatal("email delivery should be visible in team settings")
	}
	signup("member@example.com", first, http.StatusBadRequest)
	signup("wrong@example.com", code, http.StatusBadRequest)
	_, adminCode := invite(owner, "admin@example.com", teamAdministrator)
	joined := signup("member@example.com", code, http.StatusOK)
	if joined.Header().Get("X-Cowork-Team-Inviter") != base64.RawURLEncoding.EncodeToString([]byte("owner@example.com")) {
		t.Fatal("workspace join should notify the invitation sender")
	}
	if replay := signup("member@example.com", code, http.StatusBadRequest); replay.Header().Get("X-Cowork-Team-Inviter") != "" {
		t.Fatal("replaying an invitation should not notify the sender again")
	}
	member := joined.Result().Cookies()[0]
	var memberView teamView
	read(joined, &memberView)
	if memberView.Admin || memberView.Workspace.ID != ownerView.Workspace.ID || len(memberView.TeamInvites) > 0 || len(memberView.Workspace.TeamInvitations) > 0 {
		t.Fatal("invited member should have access only to regular workspace features")
	}
	request("POST", "thread", `{"Text":"Team conversation"}`, member, http.StatusOK)
	for _, route := range []string{"team/invite", "team/invite/revoke", "team/role", "integration", "agent/add", "agent/update", "agent/remove", "agent-grants", "agent-connection", "telegram", "git-token"} {
		request("POST", route, `{}`, member, http.StatusForbidden)
	}
	request("GET", "drive/activity", "", member, http.StatusForbidden)

	adminResponse := signup("admin@example.com", adminCode, http.StatusOK)
	admin := adminResponse.Result().Cookies()[0]
	var adminView teamView
	read(adminResponse, &adminView)
	if !adminView.Admin || adminView.Workspace.ID != ownerView.Workspace.ID || len(adminView.TeamInvites) != 2 {
		t.Fatal("administrator should join the original workspace and see the two invitations")
	}
	for _, invite := range adminView.TeamInvites {
		if invite.Status != "Accepted" || invite.AcceptedAt == nil {
			t.Fatalf("consumed invite should remain visible as accepted: %+v", invite)
		}
	}
	request("GET", "drive/activity", "", admin, http.StatusOK)
	request("POST", "integration", `{"Channel":"WhatsApp","Destination":"team"}`, admin, http.StatusOK)
	id, revoked := invite(admin, "revoked@example.com", teamMember)
	revokedResponse := request("POST", "team/invite/revoke", `{"ID":"`+id+`"}`, admin, http.StatusOK)
	if !strings.Contains(revokedResponse.Body.String(), `"Status":"Revoked"`) {
		t.Fatal("revoked invite should remain visible")
	}
	signup("revoked@example.com", revoked, http.StatusBadRequest)

	request("POST", "team/role", `{"ID":"`+ownerView.ViewerID+`","Role":"Member"}`, admin, http.StatusForbidden)
	request("POST", "team/role", `{"ID":"`+memberView.ViewerID+`","Role":"Administrator"}`, admin, http.StatusOK)
	request("POST", "agent/update", `{}`, member, http.StatusBadRequest)
	request("POST", "team/role", `{"ID":"`+memberView.ViewerID+`","Role":"Member"}`, admin, http.StatusOK)
	request("POST", "agent/update", `{}`, member, http.StatusForbidden)
}
