package cowork

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func completionWorkspace(t *testing.T) (*database, *Workspace, Account, Account, workspaceAgent) {
	t.Helper()
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	agent := workspaceAgent{ID: "social-media", Role: "Social Media", Name: "Sofia"}
	space := &Workspace{ID: key(), Agents: []workspaceAgent{agent}}
	owner := Account{ID: key(), Name: "Owner", Email: "owner@example.test", Workspace: space.ID, ClerkID: "owner-clerk"}
	member := Account{ID: key(), Name: "Member", Email: "member@example.test", Workspace: space.ID, ClerkID: "member-clerk"}
	space.Owner = owner.ID
	d.Workspaces[space.ID], d.Accounts[owner.Email], d.Accounts[member.Email] = space, owner, member
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	return d, space, owner, member, agent
}

func TestPrivateSlackDMOnlyOwnerCanLinkReadAndWrite(t *testing.T) {
	d, space, owner, member, agent := completionWorkspace(t)
	t.Setenv("MASTRA_ENCRYPTION_KEY", strings.Repeat("k", 32))
	threadID := key()
	space.Threads = []Thread{{ID: threadID, AgentID: agent.ID, PrivateMemberID: member.ID, Title: "Private campaign", Messages: []Message{{Text: "confidential-content", At: time.Now(), SenderID: member.ID}}}}
	space.Tasks = []Task{{ID: key(), ThreadID: threadID, PrivateMemberID: member.ID, Title: "confidential-task"}}
	space.Reminders = []Reminder{{ID: key(), PrivateMemberID: member.ID, Text: "confidential-reminder"}}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	req := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "/api/thread/slack/link-code", strings.NewReader(`{"ID":"`+threadID+`"}`))
	}
	rec := httptest.NewRecorder()
	createSlackLinkCode(rec, req(), d, owner, space)
	if rec.Code != 404 {
		t.Fatal("Workspace owner could link another member's private thread", rec.Code)
	}
	rec = httptest.NewRecorder()
	createSlackLinkCode(rec, req(), d, member, space)
	if rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	var code struct{ Code string }
	if err := json.Unmarshal(rec.Body.Bytes(), &code); err != nil {
		t.Fatal(err)
	}
	actor := channelActor{WorkspaceID: space.ID, Agent: "agent:" + agent.ID, AgentInstance: &agent.ID, Channel: "slack", Installation: key(),
		Conversation: "slack:D123:", SenderID: "UMEMBER", VerifiedSlackEmail: member.Email}
	call := func(action string, actor channelActor, identity string, audience []string, linkCode string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(struct {
			channelActor
			Data map[string]any
		}{actor, map[string]any{"Audience": audience, "ParticipantID": identity, "LinkCode": linkCode, "ID": "1.2", "At": time.Now(), "Text": "Follow up"}})
		req := httptest.NewRequest(http.MethodPost, "/internal/channel-tools/shared-slack/"+action, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+channelBridgeSecret("slack"))
		rec := httptest.NewRecorder()
		ChannelToolBridge(rec, req)
		return rec
	}
	// A private thread cannot be expanded to a shared audience using its code.
	shared := actor
	shared.Conversation = "slack:G123:1.1"
	if got := call("link", shared, actor.SenderID, []string{member.Email}, code.Code); got.Code != 403 {
		t.Fatal("Private thread was shareable", got.Code)
	}
	if got := call("link", actor, "UOTHER", []string{member.Email}, code.Code); got.Code != 403 {
		t.Fatal("Wrong Slack participant linked", got.Code)
	}
	if got := call("link", actor, actor.SenderID, []string{member.Email}, code.Code); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	d, _ = load()
	space = d.Workspaces[space.ID]
	if len(space.Threads) != 1 || space.Threads[0].Slack.SharedState != slackLinkPending || space.Threads[0].Slack.PrivateSlackUser != "UMEMBER" {
		t.Fatal("Wrong private binding")
	}
	confirm := func(account Account) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		shareSlackThread(rec, httptest.NewRequest(http.MethodPost, "/api/thread/slack/share", strings.NewReader(`{"ID":"`+threadID+`","Enabled":true}`)), d, account, space)
		return rec
	}
	if got := confirm(owner); got.Code != 404 {
		t.Fatal("Other member confirmed the DM", got.Code)
	}
	if got := confirm(member); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	if got := call("message", actor, actor.SenderID, []string{member.Email}, ""); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	d, _ = load()
	space = d.Workspaces[space.ID]
	rec = httptest.NewRecorder()
	view(rec, d, owner)
	for _, secret := range []string{"confidential-content", "Follow up", "confidential-task", "confidential-reminder", threadID} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("Private data leaked: %s", secret)
		}
	}
	rec = httptest.NewRecorder()
	runAgent(rec, httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"ThreadID":"`+threadID+`","Text":"attempt"}`)), d, owner, space)
	if rec.Code != 404 {
		t.Fatal("Another member wrote to private thread", rec.Code)
	}
	rec = httptest.NewRecorder()
	makeGuestInvite(rec, d, space, member.ID, threadID, "guest@example.test")
	if rec.Code != 404 {
		t.Fatal("Private conversation invited guest", rec.Code)
	}
	rec = httptest.NewRecorder()
	view(rec, d, member)
	if !strings.Contains(rec.Body.String(), "confidential-content") || !strings.Contains(rec.Body.String(), "Follow up") || strings.Contains(rec.Body.String(), "UMEMBER") {
		t.Fatal("Private view is incorrect", rec.Body.String())
	}
	turn, claimed := claimSharedTurn(time.Now())
	if !claimed || !turn.Request.PrivateConversation || !turn.Request.UseWorkspaceMemory || turn.MemberID != member.ID {
		t.Fatalf("Private turn did not use the verified member's context: %+v", turn)
	}
	items := []string{"Prefers concise marketing updates."}
	finishSharedTurn(turn, workerResponse{Reply: "Saved", AgentMemory: &items}, nil)
	d, _ = load()
	space = d.Workspaces[space.ID]
	if !strings.Contains(strings.Join(space.memoryFor(member.ID, agent.ID).Items, ""), "concise") || len(space.memoryFor(owner.ID, agent.ID).Items) != 0 {
		t.Fatal("Private turn memory was not member-scoped.")
	}
	oldBinding := slackBindingID(space, &space.Threads[0])
	applySlackLifecycle(d, space, actor.Agent, actor.Installation, "disconnected", "", "app_uninstalled", time.Now())
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	createSlackLinkCode(rec, req(), d, member, space)
	if rec.Code != 200 {
		t.Fatal("Unlinked DM could not obtain a new code", rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &code); err != nil {
		t.Fatal(err)
	}
	actor.Installation = key()
	if got := call("link", actor, actor.SenderID, []string{member.Email}, code.Code); got.Code != 200 {
		t.Fatal("Replacement DM could not link", got.Body.String())
	}
	d, _ = load()
	space = d.Workspaces[space.ID]
	if got := confirm(member); got.Code != 200 {
		t.Fatal(got.Body.String())
	}
	if space.Threads[0].Slack.BindingID == oldBinding || space.Threads[0].Messages[len(space.Threads[0].Messages)-1].DeliveryBindingID != oldBinding {
		t.Fatal("Historic delivery moved to replacement binding.")
	}
	if _, ok := claimSharedDelivery(time.Now()); ok {
		t.Fatal("Historic reply was queued for the replacement DM")
	}
}

func TestSlackUnknownDeliveryReconcilesWithoutResendAndRetriesRateLimit(t *testing.T) {
	d, space, _, member, agent := completionWorkspace(t)
	now := time.Now()
	thread := Thread{ID: key(), AgentID: agent.ID, PrivateMemberID: member.ID, Slack: &slackThread{Agent: "agent:" + agent.ID, Installation: key(), Conversation: "slack:D123:", SharedState: slackLinkActive, PrivateSlackUser: "UMEMBER", BindingID: key()},
		Messages: []Message{{ID: key(), Text: "reply", Agent: true, Origin: "agent", At: now, SlackDelivery: "pending"}}}
	space.Threads = []Thread{thread}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	first, ok := claimSharedDelivery(now)
	if !ok || first.Reconcile || first.Attempt != 1 {
		t.Fatalf("Unexpected claim %+v", first)
	}
	finishSharedDelivery(first, workerResponse{DeliveryStatus: "unknown"}, nil)
	if _, ok := claimSharedDelivery(now); ok {
		t.Fatal("Ambiguous send was reclaimed as a post")
	}
	check, ok := claimSharedDelivery(now.Add(2 * time.Minute))
	if !ok || !check.Reconcile || check.Attempt != 1 || check.Check != 1 {
		t.Fatalf("Expected read-only reconciliation: %+v", check)
	}
	finishSharedDelivery(check, workerResponse{DeliveryStatus: "confirmed", SlackMessageID: "1.2"}, nil)
	d, _ = load()
	space = d.Workspaces[space.ID]
	if space.Threads[0].Messages[0].SlackDelivery != "confirmed" {
		t.Fatal("Reconciliation did not confirm delivery")
	}
	space.Threads[0].Messages = append(space.Threads[0].Messages, Message{ID: key(), At: now, Agent: true, SlackDelivery: "pending"})
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	second, ok := claimSharedDelivery(now)
	if !ok || second.Reconcile {
		t.Fatal("Expected next send")
	}
	finishSharedDelivery(second, workerResponse{DeliveryStatus: "retryable_failure", DeliveryRetrySeconds: 60}, nil)
	if _, ok := claimSharedDelivery(now); ok {
		t.Fatal("Retried before Slack retry time")
	}
	retry, ok := claimSharedDelivery(now.Add(2 * time.Minute))
	if !ok || retry.Reconcile || retry.Attempt != 2 || retry.MessageID != second.MessageID {
		t.Fatalf("Unexpected retry %+v", retry)
	}
	finishSharedDelivery(retry, workerResponse{DeliveryStatus: "confirmed", SlackMessageID: "1.3"}, nil)
	d, _ = load()
	space = d.Workspaces[space.ID]
	safeID, unknownID := key(), key()
	space.Threads[0].Messages = append(space.Threads[0].Messages,
		Message{ID: safeID, At: now, Agent: true, SlackDelivery: "failed", DeliveryRetrySafe: true, DeliveryAttempts: 5},
		Message{ID: unknownID, At: now, Agent: true, SlackDelivery: "unknown", DeliveryChecks: maxSlackDeliveryChecks})
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	reconcileSlackThread(rec, httptest.NewRequest(http.MethodPost, "/api/thread/slack/reconcile", strings.NewReader(`{"ID":"`+thread.ID+`","RetryFailed":true}`)), d, member, space)
	if rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	manual, ok := claimSharedDelivery(time.Now().Add(time.Second))
	if !ok || manual.MessageID != safeID || manual.Reconcile {
		t.Fatalf("Unsafe recovery: %+v", manual)
	}
}

func TestSlackLifecycleRevokesIdentityAndBinding(t *testing.T) {
	d, space, _, member, agent := completionWorkspace(t)
	installation := key()
	space.Threads = []Thread{{ID: key(), AgentID: agent.ID, PrivateMemberID: member.ID, Slack: &slackThread{Installation: installation, Agent: "agent:" + agent.ID, Conversation: "slack:D123:", SharedState: slackLinkActive, PrivateSlackUser: "UMEMBER", BindingID: key()}}}
	now := time.Now()
	applySlackLifecycle(d, space, "agent:"+agent.ID, installation, "connected", "new", "", now)
	trackSlackIdentity(d, space, member, agent.ID, installation, space.Threads[0].ID)
	applySlackLifecycle(d, space, "agent:"+agent.ID, installation, "disconnected", "", "app_uninstalled", now.Add(time.Second))
	applySlackLifecycle(d, space, "agent:"+agent.ID, installation, "disconnected", "", "app_uninstalled", now.Add(time.Second))
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	if space.Threads[0].Slack.SharedState != slackLinkUnlinked {
		t.Fatal("Installation unlink did not take effect")
	}
	for _, name := range []string{"channel_installation_connected", "channel_installation_disconnected", "channel_identity_revoked"} {
		var count int
		if err := storage.db.QueryRow("SELECT count(*) FROM cowork_tracking_outbox WHERE event_name=$1", name).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s %d %v", name, count, err)
		}
	}
}

func TestLegacyMetaMigrationRequiresVerifiedIdentityAndAtomicallyRetiresOldPath(t *testing.T) {
	d, space, owner, member, agent := completionWorkspace(t)
	t.Setenv("AGENT_CONNECTIONS_DATABASE_URL", "")
	// This test owns a dedicated schema only if it does not already exist.
	db := storage.db
	if _, err := db.Exec(`CREATE SCHEMA agent_connections`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA agent_connections CASCADE`) })
	if _, err := db.Exec(`CREATE TABLE agent_connections.connections(id text PRIMARY KEY, owner_id text, kind text, social_subject text, social_label text);
		CREATE TABLE agent_connections.agent_grants(connection_id text REFERENCES agent_connections.connections(id) ON DELETE CASCADE);
		INSERT INTO agent_connections.connections VALUES('legacy','owner-clerk','instagram','123','Original'),('other','member-clerk','instagram','123','Other tenant');
		INSERT INTO agent_connections.agent_grants VALUES('legacy'),('other')`); err != nil {
		t.Fatal(err)
	}
	resource := socialResource{ID: key(), RemoteID: "123", Label: "Verified"}
	connection := socialConnection{ID: key(), Platform: "instagram", RemoteConnectionID: "ca_test", AuthConfigID: "ac_test", Status: "active", Resources: []socialResource{resource}}
	space.SocialConnections = []socialConnection{connection}
	space.Agents[0].ConnectionIDs = []string{"legacy", "other-connection"}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	failRead := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/connected_accounts/ca_test":
			jsonReply(w, 200, map[string]any{"id": "ca_test", "user_id": composioUser(space.ID), "status": "ACTIVE", "toolkit": map[string]string{"slug": "instagram"}, "auth_config": map[string]string{"id": "ac_test"}})
		case "/tools/execute/proxy":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["endpoint"] == instagramGraph+"123/media" {
				if failRead {
					w.WriteHeader(502)
					return
				}
				jsonReply(w, 200, map[string]any{"status": 200, "data": map[string]any{"data": []map[string]string{{"id": "post-123"}}}})
				return
			}
			jsonReply(w, 200, map[string]any{"status": 200, "data": map[string]string{"id": "123", "username": "verified"}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := composioClient{"test", server.URL, server.Client()}
	migrate := func(account Account, legacy string) bool {
		rec := httptest.NewRecorder()
		return migrateLegacyMeta(rec, httptest.NewRequest(http.MethodPost, "/api/social/migrate", nil), d, account, space, client, legacy, resource.ID, agent.ID)
	}
	if migrate(member, "legacy") || migrate(owner, "other") || migrate(owner, "legacy") {
		t.Fatal("Unverified legacy migration succeeded")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM agent_connections.connections").Scan(&count); err != nil || count != 2 {
		t.Fatal("Failed migration retired credentials", count, err)
	}
	failRead = false
	if !migrate(owner, "legacy") {
		t.Fatal("Verified migration failed")
	}
	d, _ = load()
	space = d.Workspaces[space.ID]
	if space.SocialConnections[0].Resources[0].AgentID != agent.ID || len(space.Agents[0].ConnectionIDs) != 1 || space.Agents[0].ConnectionIDs[0] != "other-connection" {
		t.Fatal("Grant was not transferred")
	}
	for _, query := range []string{"SELECT count(*) FROM agent_connections.connections WHERE id='other'", "SELECT count(*) FROM agent_connections.agent_grants", "SELECT count(*) FROM agent_connections.cowork_social_migrations", "SELECT count(*) FROM cowork_tracking_outbox WHERE event_name='legacy_social_connection_migrated'"} {
		if err := db.QueryRow(query).Scan(&count); err != nil || count != 1 {
			t.Fatal(query, count, err)
		}
	}
}

func TestRunAndSafetyEventsUseObservedMetricsAndResolution(t *testing.T) {
	d, space, owner, _, agent := completionWorkspace(t)
	now := time.Now()
	request := workerRequest{Role: agent.Role, ThreadID: "thread"}
	startTrackedRun(d, space, &request, agent, key(), "chat", "web", now)
	cost := 0.002
	tokens := int64(12)
	finishTrackedRun(d, space, request, workerResponse{Telemetry: &workerTelemetry{Invocations: []modelInvocation{
		{ModelID: "openai/gpt-4.1-mini", Provider: "openrouter", Status: "succeeded", DurationMS: 50, InputTokens: &tokens, CostUSD: &cost},
		{ModelID: "openai/gpt-4.1-mini", Provider: "openrouter", Status: "failed", DurationMS: 20},
	}}, ApprovalRequests: []approvalAction{{}}}, "succeeded", "")
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	if err := checkWorkspaceTracking(d, space, time.Now()); err != nil {
		t.Fatal(err)
	}
	openSafetyIncident(d, space, agent.ID, request.ThreadID, "duplicate_agent_turn", "high", "test-operation", "duplicate_canonical_reply")
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	for id := range space.SafetyIncidents {
		if !resolveSafetyIncident(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), d, space, owner, id) {
			t.Fatal("Resolve failed")
		}
	}
	for name, expected := range map[string]int{"agent_run_started": 1, "agent_run_finished": 1, "agent_run_waiting": 1, "agent_step_completed": 2, "model_invocation_completed": 2, "safety_incident_opened": 1, "safety_incident_resolved": 1} {
		var count int
		if err := storage.db.QueryRow("SELECT count(*) FROM cowork_tracking_outbox WHERE event_name=$1", name).Scan(&count); err != nil || count != expected {
			t.Fatalf("%s %d %v", name, count, err)
		}
	}
	var unknown int
	if err := storage.db.QueryRow(`SELECT count(*) FROM cowork_tracking_outbox WHERE event_name='model_invocation_completed' AND envelope->'properties'->>'cost_status'='unavailable' AND NOT (envelope->'properties' ? 'cost_usd')`).Scan(&unknown); err != nil || unknown != 1 {
		t.Fatalf("Unknown cost fabricated: %d %v", unknown, err)
	}
}
