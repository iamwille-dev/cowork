package cowork

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComposioWorkspaceBindingAndResourceRead(t *testing.T) {
	workspace := strings.Repeat("a", 48)
	connection := socialConnection{Platform: "facebook", RemoteConnectionID: "ca_example", AuthConfigID: "ac_facebook", Status: "active"}
	var wrongUser bool
	var readCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-api-key"); got != "test-key" {
			t.Errorf("API key header = %q", got)
		}
		switch r.URL.Path {
		case "/connected_accounts/link":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["user_id"] != composioUser(workspace) || body["auth_config_id"] != "ac_facebook" {
				t.Errorf("Unexpected connect request: %v", body)
			}
			jsonReply(w, 201, map[string]string{"connected_account_id": "ca_example", "redirect_url": "https://connect.composio.dev/link/example"})
		case "/connected_accounts/ca_example":
			userID := composioUser(workspace)
			if wrongUser {
				userID = "another-workspace"
			}
			jsonReply(w, 200, map[string]any{"id": connection.RemoteConnectionID, "user_id": userID, "status": "ACTIVE",
				"toolkit": map[string]string{"slug": "facebook"}, "auth_config": map[string]string{"id": connection.AuthConfigID}})
		case "/tools/execute/proxy":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["endpoint"] != facebookGraph+"me/accounts" || body["user_id"] != composioUser(workspace) || body["connected_account_id"] != connection.RemoteConnectionID {
				t.Errorf("Unexpected discovery: %v", body)
			}
			jsonReply(w, 200, map[string]any{"status": 200, "data": map[string]any{"data": []map[string]string{
				{"id": "123", "name": "Selected", "access_token": "must-not-return"},
				{"id": "456", "name": "Other"},
			}}})
		case "/tools/execute/FACEBOOK_LIST_PUBLISHED_PAGE_POSTS":
			readCalls++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			args := socialObject(body["arguments"])
			if body["user_id"] != composioUser(workspace) || body["connected_account_id"] != connection.RemoteConnectionID || args["page_id"] != "123" {
				t.Errorf("Unexpected tool request: %v", body)
			}
			jsonReply(w, 200, map[string]any{"successful": true, "data": map[string]any{"data": []map[string]string{
				{"id": "post-1", "message": "A post", "access_token": "must-not-return"},
			}}})
		default:
			t.Errorf("Unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	client := composioClient{"test-key", server.URL, server.Client()}
	ctx := context.Background()
	if link, err := client.link(ctx, workspace, connection.AuthConfigID, "https://cowork.example/callback"); err != nil || link.ID != connection.RemoteConnectionID {
		t.Fatalf("link: %v %v", link, err)
	}
	if err := client.active(ctx, workspace, connection); err != nil {
		t.Fatal(err)
	}
	wrongUser = true
	if err := client.active(ctx, workspace, connection); err != errSocialInactive {
		t.Fatalf("wrong workspace accepted: %v", err)
	}
	wrongUser = false
	resources, err := client.discover(ctx, workspace, connection)
	if err != nil || len(resources) != 2 {
		t.Fatalf("discovery: %v %v", resources, err)
	}
	result, err := client.read(ctx, workspace, connection, resources[0], "posts", 10)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if readCalls != 1 || !strings.Contains(string(raw), "A post") || strings.Contains(string(raw), "must-not-return") {
		t.Fatalf("Unexpected projected result %s", raw)
	}
	if _, err := client.read(ctx, workspace, connection, resources[0], "publish", 10); err == nil || readCalls != 1 {
		t.Fatal("Mutation dispatched through read adapter")
	}
}

func TestSocialGrantIsBoundToMemberAgentAndConversation(t *testing.T) {
	t.Setenv("COMPOSIO_API_KEY", "test-key")
	d := emptyDatabase()
	member := Account{ID: key(), Email: "member@example.test", Workspace: key()}
	agent := workspaceAgent{ID: "social-media", Role: "Social Media"}
	space := &Workspace{ID: member.Workspace, Agents: []workspaceAgent{agent}, Threads: []Thread{{ID: key(), AgentID: agent.ID}}}
	space.SocialConnections = []socialConnection{{Status: "active", Resources: []socialResource{{ID: key(), AgentID: agent.ID, PostsVerified: true}}}}
	d.Accounts[member.Email], d.Workspaces[space.ID] = member, space
	token := newSocialGrant(d, space, agent, member, space.Threads[0].ID, false)
	grant, ok := parseSocialGrant(token)
	if !ok {
		t.Fatal("Valid grant could not be parsed")
	}
	if _, ok := authorizeSocialGrant(d, grant); !ok {
		t.Fatal("Member grant denied")
	}
	grant.WorkspaceID = key()
	if _, ok := authorizeSocialGrant(d, grant); ok {
		t.Fatal("Cross-workspace grant accepted")
	}
	delete(d.Accounts, member.Email)
	grant, _ = parseSocialGrant(token)
	if _, ok := authorizeSocialGrant(d, grant); ok {
		t.Fatal("Removed member grant accepted")
	}
	if _, ok := parseSocialGrant(token + "0"); ok {
		t.Fatal("Tampered grant accepted")
	}
}

func TestSocialResourceRefreshPreservesOnlyMatchingGrants(t *testing.T) {
	old := []socialResource{{ID: "first", RemoteID: "1", AgentID: "social"}, {ID: "second", RemoteID: "2", AgentID: "social"}}
	found := mergeSocialResources(old, []socialResource{{ID: "new", RemoteID: "1", Label: "Updated"}, {ID: "new-third", RemoteID: "3"}})
	if len(found) != 3 || found[0].ID != "first" || found[0].AgentID != "social" || found[1].AgentID != "" || !found[2].Unavailable {
		t.Fatalf("Unexpected resource refresh: %+v", found)
	}
}

func TestSocialReadListAndRevocation(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("COMPOSIO_API_KEY", "test-key")
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key(), Role: "Social Media", Agents: []workspaceAgent{{ID: "social-media", Role: "Social Media"}}}
	member := Account{ID: key(), Workspace: space.ID, Email: "member@example.test"}
	d.Workspaces[space.ID], d.Accounts[member.Email] = space, member
	space.Threads = []Thread{{ID: key(), AgentID: space.Agents[0].ID}}
	space.SocialConnections = []socialConnection{{ID: key(), Status: "active", Platform: "instagram", RemoteConnectionID: "ca_secret_ref",
		Resources: []socialResource{
			{ID: key(), RemoteID: "remote-id", Label: "Granted", AgentID: "social-media", PostsVerified: true},
			{ID: key(), RemoteID: "other-id", Label: "Other", PostsVerified: true},
		}}}
	grant := newSocialGrant(d, space, space.Agents[0], member, space.Threads[0].ID, false)
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	request := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/social-read", strings.NewReader(body))
		req.Header.Set("X-Cowork-Social", grant)
		recorder := httptest.NewRecorder()
		SocialRead(recorder, req)
		return recorder
	}
	list := request(`{"Operation":"list"}`)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "Granted") || strings.Contains(list.Body.String(), "Other") ||
		strings.Contains(list.Body.String(), "ca_secret_ref") || strings.Contains(list.Body.String(), "remote-id") {
		t.Fatalf("Unexpected account listing: %d %s", list.Code, list.Body.String())
	}
	forged := request(`{"Operation":"posts","AccountID":"` + space.SocialConnections[0].Resources[1].ID + `"}`)
	if forged.Code != 403 {
		t.Fatalf("Unselected account was accepted: %d", forged.Code)
	}
	space.SocialConnections[0].Resources[0].AgentID = ""
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	revoked := request(`{"Operation":"posts","AccountID":"` + space.SocialConnections[0].Resources[0].ID + `"}`)
	if revoked.Code != 403 {
		t.Fatalf("Revoked account was accepted: %d", revoked.Code)
	}
}

func TestOtherSocialPlatformReadAdapters(t *testing.T) {
	for _, platform := range []string{"instagram", "tiktok", "linkedin"} {
		t.Run(platform, func(t *testing.T) {
			workspace := key()
			connection := socialConnection{Platform: platform, RemoteConnectionID: "ca_selected", AuthConfigID: "ac_selected"}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				if r.URL.Path != "/tools/execute/proxy" || body["user_id"] != composioUser(workspace) || body["connected_account_id"] != connection.RemoteConnectionID {
					t.Errorf("Unexpected scoped tool call: %s", r.URL.Path)
					w.WriteHeader(403)
					return
				}
				var data string
				switch body["endpoint"] {
				case instagramGraph + "me":
					data = `{"user_id":"42","username":"brand"}`
				case instagramGraph + "42":
					data = `{"id":"42","username":"brand","followers_count":100}`
				case instagramGraph + "42/media":
					data = `{"data":[{"id":"post-1","caption":"Recent Instagram post"}]}`
				case tiktokAPI + "user/info/":
					data = `{"data":{"user":{"open_id":"creator-42","display_name":"brand","follower_count":100}},"error":{"code":"ok"}}`
				case tiktokAPI + "video/list/":
					if body["method"] != "POST" {
						t.Error("TikTok video list uses a read POST")
					}
					data = `{"data":{"videos":[{"id":"post-1","title":"Recent TikTok post"}]},"error":{"code":"ok"}}`
				case linkedinAPI + "organizationAcls":
					data = `{"elements":[{"organization":"urn:li:organization:42","role":"ADMINISTRATOR","state":"APPROVED"},{"organization":"urn:li:organization:99","role":"ANALYST","state":"APPROVED"}]}`
				case linkedinAPI + "organizations/42":
					data = `{"id":42,"localizedName":"brand"}`
				case linkedinAPI + "organizationPageStatistics":
					data = `{"elements":[{"organization":"urn:li:organization:42","totalPageStatistics":{"views":{"allPageViews":{"pageViews":100}}}}]}`
				case linkedinAPI + "posts":
					data = `{"elements":[{"id":"post-1","commentary":"Recent LinkedIn post","lifecycleState":"PUBLISHED"},{"id":"draft","commentary":"unpublished draft","lifecycleState":"DRAFT"}]}`
				default:
					t.Errorf("Unexpected provider endpoint: %v", body["endpoint"])
					w.WriteHeader(400)
					return
				}
				jsonReply(w, 200, map[string]any{"status": 200, "data": json.RawMessage(data)})
			}))
			defer server.Close()
			client := composioClient{"test-key", server.URL, server.Client()}
			resources, err := client.discover(context.Background(), workspace, connection)
			if err != nil || len(resources) != 1 || resources[0].Label != "brand" {
				t.Fatalf("Discovery failed: %v %v", resources, err)
			}
			result, err := client.read(context.Background(), workspace, connection, resources[0], "posts", 10)
			raw, _ := json.Marshal(result)
			if err != nil || !strings.Contains(string(raw), "post-1") || strings.Contains(string(raw), "unpublished draft") {
				t.Fatalf("Unexpected posts: %s %v", raw, err)
			}
			profile, err := client.read(context.Background(), workspace, connection, resources[0], "account", 10)
			raw, _ = json.Marshal(profile)
			if err != nil || !strings.Contains(string(raw), "brand") || !strings.Contains(string(raw), "100") {
				t.Fatalf("Unexpected account metrics: %s %v", raw, err)
			}
		})
	}
}
