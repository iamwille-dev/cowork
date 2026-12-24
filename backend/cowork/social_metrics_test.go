package cowork

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSocialCursorAndPostMetricReferenceBinding(t *testing.T) {
	grant := socialTurnGrant{WorkspaceID: "space", AgentID: "social-media"}
	connection := socialConnection{ID: "connection"}
	resource := socialResource{ID: "account"}
	token := issueSocialRef(grant, connection, resource, "post", "provider-post", 0)
	if ref, ok := verifySocialRef(token, grant, connection, resource, "post"); !ok || ref.Value != "provider-post" {
		t.Fatal("Valid reference was rejected")
	}
	if _, ok := verifySocialRef(token, grant, connection, socialResource{ID: "other"}, "post"); ok {
		t.Fatal("Cross-account reference accepted")
	}
	grant.WorkspaceID = "other"
	if _, ok := verifySocialRef(token, grant, connection, resource, "post"); ok {
		t.Fatal("Cross-workspace reference accepted")
	}
	if _, ok := verifySocialRef(token+"1", grant, connection, resource, "cursor"); ok {
		t.Fatal("Invalid reference accepted")
	}
}

func TestInstagramPaginationAndPostMetricProjection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Endpoint   string
			Parameters []proxyParameter
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		data := map[string]any{}
		switch body.Endpoint {
		case instagramGraph + "selected/media":
			cursor := ""
			for _, param := range body.Parameters {
				if param.Name == "after" {
					cursor = param.Value
				}
			}
			data["data"] = []map[string]any{{"id": "post", "like_count": 0, "access_token": "private-secret"}}
			if cursor == "" {
				data["paging"] = map[string]any{"next": "https://example.com/?access_token=private-secret", "cursors": map[string]string{"after": "next-page"}}
			} else if cursor != "next-page" {
				t.Errorf("Unexpected cursor %s", cursor)
			}
		case instagramGraph + "post":
			data = map[string]any{"id": "post", "like_count": 0, "comments_count": 7}
		case instagramGraph + "post/insights":
			data["data"] = []map[string]any{{"name": "reach", "values": []map[string]int{{"value": 10}}}, {"name": "unapproved_field", "values": []map[string]int{{"value": 20}}}}
		default:
			t.Errorf("Unexpected endpoint %s", body.Endpoint)
			w.WriteHeader(400)
			return
		}
		jsonReply(w, 200, map[string]any{"status": 200, "data": data})
	}))
	defer server.Close()
	client := composioClient{"test", server.URL, server.Client()}
	connection := socialConnection{Platform: "instagram"}
	resource := socialResource{RemoteID: "selected"}
	first, err := client.read(context.Background(), "space", connection, resource, "posts", 1)
	if err != nil || socialObject(first)["next_cursor"] != "next-page" || socialObject(first)["coverage"] != "partial" {
		t.Fatalf("First page %v %v", first, err)
	}
	raw, _ := json.Marshal(first)
	if strings.Contains(string(raw), "private-secret") {
		t.Fatal("Provider tokens leaked")
	}
	second, err := client.read(context.Background(), "space", connection, resource, "posts", 1, "next-page")
	if err != nil || socialObject(second)["coverage"] != "complete" {
		t.Fatalf("Second page %v %v", second, err)
	}
	data, err := client.postMetrics(context.Background(), "space", connection, resource, "post")
	if err != nil {
		t.Fatal(err)
	}
	metrics := normalizedSocialMetrics(data)
	if metrics["likes"] != "0" || metrics["comments"] != "7" || metrics["reach"] != "10" || len(metrics) != 3 {
		t.Fatalf("Invalid metric projection: %v", metrics)
	}
}

func TestSocialAnalyticsLatestAndRevocation(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key(), Agents: []workspaceAgent{{ID: "social-media", Role: "Social Media", Name: "Sofia"}}}
	resource := socialResource{ID: key(), Label: "Test account", AgentID: "social-media", AccountVerified: true}
	space.SocialConnections = []socialConnection{{ID: key(), Platform: "instagram", Status: "active", Resources: []socialResource{resource}}}
	now := time.Now()
	for i, obs := range []socialObservation{{"", now.Add(-time.Hour), map[string]json.Number{"followers": "9"}, "available_provider_fields"}, {"", now, map[string]json.Number{"followers": "10"}, "available_provider_fields"}} {
		if err := saveSocialRead(d, space.ID, resource.ID, "instagram", key(), []socialObservation{obs}); err != nil {
			t.Fatalf("snapshot %d: %v", i, err)
		}
	}
	if err := saveSocialRead(d, "other", resource.ID, "instagram", key(), []socialObservation{{"", now, map[string]json.Number{"followers": "99"}, "available_provider_fields"}}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	socialAnalytics(rec, httptest.NewRequest(http.MethodGet, "/api/social/analytics", nil), space)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"followers":10`) || strings.Contains(rec.Body.String(), `"followers":99`) || strings.Contains(rec.Body.String(), `"followers":9`) {
		t.Fatalf("Unexpected analytics: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	socialAnalytics(rec, httptest.NewRequest(http.MethodGet, "/api/social/analytics", nil), space, true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"activity":`) {
		t.Fatalf("Missing admin activity: %s", rec.Body.String())
	}
	space.SocialConnections[0].Resources[0].AgentID = ""
	rec = httptest.NewRecorder()
	socialAnalytics(rec, httptest.NewRequest(http.MethodGet, "/api/social/analytics", nil), space)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"accounts":[]`) {
		t.Fatalf("Revoked analytics: %s", rec.Body.String())
	}
}

func TestScheduledSocialGrantRechecksTaskAndMember(t *testing.T) {
	t.Setenv("COMPOSIO_API_KEY", "test")
	d := emptyDatabase()
	agent := workspaceAgent{ID: "social-media", Role: "Social Media"}
	space := &Workspace{ID: key(), Agents: []workspaceAgent{agent}}
	member := Account{ID: key(), Email: "member@example.test", Workspace: space.ID}
	d.Accounts[member.Email], d.Workspaces[space.ID] = member, space
	space.Threads = []Thread{{ID: key(), AgentID: agent.ID}}
	resource := socialResource{ID: key(), AgentID: agent.ID, AccountVerified: true}
	space.SocialConnections = []socialConnection{{ID: key(), Status: "active", Resources: []socialResource{resource}}}
	now := time.Now()
	task := Task{ID: key(), Status: "Running", AgentID: agent.ID, ThreadID: space.Threads[0].ID, MemoryMemberID: member.ID, WorkflowStarted: &now}
	space.Tasks = []Task{task}
	token := taskSocialGrant(d, space, agent, task)
	grant, ok := parseSocialGrant(token)
	if !ok || grant.TaskID != task.ID {
		t.Fatal("Missing run-scoped social grant")
	}
	if _, resource := authorizedSocialResource(d, grant, resource.ID, "account"); resource == nil {
		t.Fatal("Current task could not read account")
	}
	space.Tasks[0].Status = "Completed"
	if _, resource := authorizedSocialResource(d, grant, resource.ID, "account"); resource != nil {
		t.Fatal("Finished task reused grant")
	}
	space.Tasks[0].Status = "Running"
	delete(d.Accounts, member.Email)
	if _, resource := authorizedSocialResource(d, grant, resource.ID, "account"); resource != nil {
		t.Fatal("Removed member reused task grant")
	}
}

func TestProviderPostMetricsAdapters(t *testing.T) {
	cases := []struct{ platform, account, post, metric, want string }{
		{"facebook", "123", "123_456", "reactions", "8"},
		{"tiktok", "selected", "video", "video_views", "22"},
		{"linkedin", "urn:li:organization:123", "urn:li:ugcPost:456", "impressions", "40"},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Endpoint   string
					Method     string
					Parameters []proxyParameter
					Body       map[string]any
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				data := map[string]any{}
				switch body.Endpoint {
				case facebookGraph + tc.post:
					data = map[string]any{"id": tc.post, "reactions": map[string]any{"summary": map[string]int{"total_count": 8}}}
				case facebookGraph + tc.post + "/insights":
					data["data"] = []map[string]any{{"name": "post_clicks", "values": []map[string]int{{"value": 2}}}}
				case tiktokAPI + "user/info/":
					data["data"] = map[string]any{"user": map[string]string{"open_id": tc.account}}
				case tiktokAPI + "video/query/":
					ids := socialArray(socialObject(body.Body["filters"])["video_ids"])
					if body.Method != "POST" || len(ids) != 1 || ids[0] != tc.post {
						t.Errorf("Invalid TikTok filter %v", body)
					}
					data["data"] = map[string]any{"videos": []map[string]any{{"id": tc.post, "view_count": 22}}}
				case linkedinAPI + "organizationalEntityShareStatistics":
					q := map[string]string{}
					for _, param := range body.Parameters {
						q[param.Name] = param.Value
					}
					if q["organizationalEntity"] != tc.account || q["ugcPosts[0]"] != tc.post {
						t.Errorf("Invalid LinkedIn scope %v", q)
					}
					data["elements"] = []map[string]any{{"organizationalEntity": tc.account, "ugcPost": tc.post, "totalShareStatistics": map[string]int{"impressionCount": 40}}}
				default:
					t.Errorf("Unexpected endpoint %s", body.Endpoint)
					w.WriteHeader(400)
					return
				}
				jsonReply(w, 200, map[string]any{"status": 200, "data": data})
			}))
			defer server.Close()
			client := composioClient{"test", server.URL, server.Client()}
			result, err := client.postMetrics(context.Background(), "space", socialConnection{Platform: tc.platform}, socialResource{RemoteID: tc.account}, tc.post)
			if err != nil || normalizedSocialMetrics(result)[tc.metric].String() != tc.want {
				t.Fatalf("Metrics %v: %v", result, err)
			}
		})
	}
}
