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

func TestSharedSlackLinkRequiresCoworkAdministratorConfirmation(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("MASTRA_ENCRYPTION_KEY", strings.Repeat("k", 32))
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key(), Role: "Social Media", Agents: []workspaceAgent{{ID: "social-media", Role: "Social Media", Name: "Sofia"}}}
	owner := Account{ID: key(), Name: "Owner", Email: "owner@example.test", Workspace: space.ID}
	teammate := Account{ID: key(), Name: "Teammate", Email: "team@example.test", Workspace: space.ID}
	space.Owner = owner.ID
	d.Workspaces[space.ID], d.Accounts[owner.Email], d.Accounts[teammate.Email] = space, owner, teammate
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	instance := space.Agents[0].ID
	actor := channelActor{WorkspaceID: space.ID, Agent: "agent:" + instance, AgentInstance: &instance, Channel: "slack",
		Installation: "install", Conversation: "slack:G123:1.1", SenderID: "UOWNER", VerifiedSlackEmail: owner.Email}
	call := func(action string, actor channelActor, audience []string) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(struct {
			channelActor
			Data map[string]any
		}{actor, map[string]any{"Audience": audience, "ID": "1.2", "Text": "Recent posts?", "At": time.Now()}})
		req := httptest.NewRequest(http.MethodPost, "/internal/channel-tools/shared-slack/"+action, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+channelBridgeSecret("slack"))
		rec := httptest.NewRecorder()
		ChannelToolBridge(rec, req)
		return rec
	}
	teammateActor := actor
	teammateActor.SenderID, teammateActor.VerifiedSlackEmail = "UTEAM", teammate.Email
	audience := []string{owner.Email, teammate.Email}
	if got := call("link", teammateActor, audience); got.Code != 403 {
		t.Fatalf("Member requested a shared link: %d", got.Code)
	}
	if got := call("link", actor, []string{owner.Email, "unverified@example.test"}); got.Code != 403 {
		t.Fatalf("Unverified audience linked: %d", got.Code)
	}
	linked := call("link", actor, audience)
	if linked.Code != 200 {
		t.Fatalf("Link request failed: %s", linked.Body.String())
	}
	if got := call("message", teammateActor, audience); got.Code != 403 {
		t.Fatalf("Pending link accepted a message: %d", got.Code)
	}
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	space = d.Workspaces[space.ID]
	thread := &space.Threads[0]
	if thread.Slack.SharedState != slackLinkPending || len(thread.Messages) != 0 {
		t.Fatal("Pending link should have an empty transcript")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/thread/slack/share", strings.NewReader(`{"ID":"`+thread.ID+`","Enabled":true}`))
	rec := httptest.NewRecorder()
	shareSlackThread(rec, req, d, owner, space)
	if rec.Code != 200 {
		t.Fatalf("Admin approval failed: %s", rec.Body.String())
	}
	if got := call("message", teammateActor, audience); got.Code != 200 {
		t.Fatalf("Verified teammate could not continue: %s", got.Body.String())
	}
	if got := call("message", teammateActor, []string{owner.Email, "unverified@example.test"}); got.Code != 403 {
		t.Fatalf("Expanded audience received access: %d", got.Code)
	}
}

func TestSharedSlackQueueDeduplicatesAndOrdersCanonicalTurns(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key(), Role: "Social Media",
		Agents: []workspaceAgent{{ID: "social-media", Role: "Social Media", Name: "Sofia"}}}
	member := Account{ID: key(), Workspace: space.ID, Name: "Marketing", Email: "marketing@example.test"}
	d.Accounts[member.Email], d.Workspaces[space.ID] = member, space
	space.Threads = []Thread{{ID: key(), AgentID: "social-media", Slack: &slackThread{
		Installation: "installation", Conversation: "slack:G123:1.2", Agent: "agent:social-media", SharedState: slackLinkActive,
	}}}
	thread := &space.Threads[0]
	first, added := enqueueSharedMessage(thread, member, "First question", "slack", "1.3", "UTC", time.Now())
	if !added {
		t.Fatal("First Slack message was not accepted")
	}
	if duplicate, added := enqueueSharedMessage(thread, member, "First question", "slack", "1.3", "UTC", time.Now()); added || duplicate != first {
		t.Fatal("Duplicate Slack delivery created another message")
	}
	second, _ := enqueueSharedMessage(thread, member, "Follow up in Cowork", "web", "web-1", "UTC", time.Now())
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	turn, ok := claimSharedTurn(time.Now())
	if !ok || turn.MessageID != first || !turn.Request.SharedConversation || len(turn.Request.Messages) != 1 || turn.Request.Messages[0].Origin != "slack" {
		t.Fatalf("Unexpected first turn: %+v, %v", turn, ok)
	}
	if _, ok := claimSharedTurn(time.Now()); ok {
		t.Fatal("Concurrent turn claimed in the same conversation")
	}
	finishSharedTurn(turn, workerResponse{Reply: "First answer"}, nil)
	finishSharedTurn(turn, workerResponse{Reply: "Duplicate answer"}, nil)
	next, ok := claimSharedTurn(time.Now())
	if !ok || next.MessageID != second || len(next.Request.Messages) != 3 || next.Request.Messages[1].Text != "First answer" {
		t.Fatalf("Second turn did not receive canonical prior answer: %+v", next)
	}
	firstDelivery, ok := claimSharedDelivery(time.Now())
	if !ok || firstDelivery.Text != "First answer" || !firstDelivery.AgentMessage {
		t.Fatalf("First outbound delivery should be the first agent reply, not an echo: %+v", firstDelivery)
	}
	finishSharedDelivery(firstDelivery, workerResponse{DeliveryStatus: "confirmed", SlackMessageID: "1.4"}, nil)
	secondDelivery, ok := claimSharedDelivery(time.Now())
	if !ok || secondDelivery.MessageID != second || secondDelivery.AgentMessage {
		t.Fatalf("Second delivery should mirror the web participant: %+v", secondDelivery)
	}
	finishSharedDelivery(secondDelivery, workerResponse{}, nil)
	if _, ok := claimSharedDelivery(time.Now()); ok {
		t.Fatal("Unknown delivery was replayed")
	}
}

func TestSlackAudienceRejectsOtherWorkspace(t *testing.T) {
	d := emptyDatabase()
	space := &Workspace{ID: key()}
	d.Accounts["member@example.test"] = Account{ID: key(), Workspace: space.ID}
	d.Accounts["outsider@example.test"] = Account{ID: key(), Workspace: key()}
	if !verifiedSlackAudience(d, space, []string{" MEMBER@example.test "}) {
		t.Fatal("verified member rejected")
	}
	if verifiedSlackAudience(d, space, []string{"member@example.test", "outsider@example.test"}) ||
		verifiedSlackAudience(d, space, []string{}) {
		t.Fatal("broader audience accepted")
	}
	if !slackAudienceContains([]string{"member@example.test"}, strings.ToUpper("member@example.test")) {
		t.Fatal("member email was not normalized")
	}
}

func TestExistingCoworkConversationLinkPreservesHistoryAndConsumesCode(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	agent := workspaceAgent{ID: "social-media", Role: "Social Media", Name: "Sofia"}
	space := &Workspace{ID: key(), Agents: []workspaceAgent{agent}}
	admin := Account{ID: key(), Workspace: space.ID, Email: "admin@example.test", Name: "Admin"}
	teammate := Account{ID: key(), Workspace: space.ID, Email: "team@example.test", Name: "Teammate"}
	space.Owner = admin.ID
	threadID := key()
	previous := Message{Text: "Campaign context", SenderID: admin.ID, At: time.Now()}
	space.Threads = []Thread{{ID: threadID, AgentID: agent.ID, Messages: []Message{previous}}}
	d.Workspaces[space.ID], d.Accounts[admin.Email], d.Accounts[teammate.Email] = space, admin, teammate
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/thread/slack/link-code", strings.NewReader(`{"ID":"`+threadID+`"}`))
	rec := httptest.NewRecorder()
	createSlackLinkCode(rec, req, d, admin, space)
	if rec.Code != 200 {
		t.Fatalf("Link code: %s", rec.Body.String())
	}
	var response struct{ Code string }
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || !slackLinkCode.MatchString(response.Code) {
		t.Fatal("Invalid code", err)
	}
	actor := channelActor{Installation: "install", Conversation: "slack:G123:1.2", Agent: "agent:" + agent.ID}
	if consumeSlackLinkCode(d, space, teammate, agent, actor, response.Code) != nil {
		t.Fatal("Another member consumed the code")
	}
	thread := consumeSlackLinkCode(d, space, admin, agent, actor, response.Code)
	if thread == nil || thread.ID != threadID || len(space.Threads) != 1 || len(thread.Messages) != 1 || thread.Messages[0].Text != previous.Text || thread.Messages[0].SlackDelivery != "" || thread.Messages[0].ID == "" || thread.Messages[0].Origin != "web" || thread.Messages[0].Sequence != 1 {
		t.Fatalf("Unexpected linked conversation: %#v", thread)
	}
	if consumeSlackLinkCode(d, space, admin, agent, actor, response.Code) != nil {
		t.Fatal("Code is reusable")
	}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/thread/slack/share", strings.NewReader(`{"ID":"`+threadID+`","Enabled":true}`))
	rec = httptest.NewRecorder()
	shareSlackThread(rec, req, d, admin, space)
	if rec.Code != 200 {
		t.Fatalf("Confirm: %s", rec.Body.String())
	}
	id, added := enqueueSharedMessage(thread, teammate, "Follow-up", "slack", "1.3", "UTC", time.Now())
	trackSharedAcceptance(d, space, thread, teammate, id, "slack", added)
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	if thread.Messages[1].Sequence != 2 {
		t.Fatal("History sequence was not preserved")
	}
	var count int
	if err := storage.db.QueryRow("SELECT count(*) FROM cowork_tracking_outbox WHERE event_name='cross_channel_conversation_continued'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("Cross-channel event missing: %d %v", count, err)
	}
}
