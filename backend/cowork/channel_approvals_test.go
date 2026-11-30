package cowork

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestToolApprovalBelongsToChannelRequester(t *testing.T) {
	useTestPostgres(t)
	t.Setenv("COWORK_TELEGRAM_BRIDGE_SECRET", "telegram-test-secret")
	t.Setenv("MASTRA_ENCRYPTION_KEY", strings.Repeat("a", 48))
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	workspace := strings.Repeat("a", 48)
	d.Workspaces[workspace] = &Workspace{
		ID: workspace, Role: "Developer", Channels: map[string]string{"Telegram": "-1001"},
		Threads: []Thread{{ID: "topic", TelegramTopic: "telegram:-1001:7"}},
	}
	d.TelegramBots = map[string]telegramBot{workspace: {Version: "telegram-installation"}}
	if err := save(d); err != nil {
		t.Fatal(err)
	}

	call := func(actor channelActor, route string, payload any, status int, output any) {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(struct {
			channelActor
			Data json.RawMessage
		}{actor, data})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/internal/channel-tools/"+route, strings.NewReader(string(body)))
		request.Header.Set("Authorization", "Bearer "+channelBridgeSecret(actor.Channel))
		response := httptest.NewRecorder()
		ChannelToolBridge(response, request)
		if response.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", actor.Channel, route, response.Code, status, response.Body)
		}
		if output != nil {
			if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, actor := range []channelActor{
		{WorkspaceID: workspace, Channel: "slack", Installation: "slack-installation", Conversation: "slack:C123:1.2", SenderID: "U123"},
		{WorkspaceID: workspace, Channel: "telegram", Installation: "telegram-installation", Conversation: "-1001",
			Topic: "telegram:-1001:7", ThreadID: "topic", SenderID: "123"},
	} {
		t.Run(actor.Channel, func(t *testing.T) {
			action := approvalAction{Tool: "findTasks", Scope: "connection:one", RunID: "cowork:" + workspace + ":" + actor.Channel,
				ToolCallID: "call", Args: json.RawMessage("{}")}
			var prompt struct{ ID string }
			call(actor, "approval/request", action, 200, &prompt)
			if len(prompt.ID) != 32 {
				t.Fatalf("unexpected card ID %q", prompt.ID)
			}
			var retry struct{ ID string }
			call(actor, "approval/request", action, 200, &retry)
			if retry.ID != prompt.ID {
				t.Fatal("repeated request returned another approval")
			}
			decision := map[string]string{"ID": prompt.ID, "Decision": "always"}
			other := actor
			other.SenderID = "someone-else"
			call(other, "approval/claim", decision, 404, nil)
			wrongThread := actor
			if actor.Channel == "telegram" {
				wrongThread.Topic = "telegram:-1001:8"
			} else {
				wrongThread.Conversation = "slack:C123:1.3"
			}
			call(wrongThread, "approval/claim", decision, 404, nil)
			callback := actor
			callback.ThreadID = ""
			if actor.Channel == "slack" {
				call(actor, "approval/prompt", map[string]string{"ID": prompt.ID, "PromptID": "2.3"}, 200, nil)
				callback.Conversation = "slack:C123:"
				decision["PromptID"] = "2.4"
				call(callback, "approval/claim", decision, 404, nil)
				decision["PromptID"] = "2.3"
				call(wrongThread, "approval/claim", decision, 404, nil)
			}
			var result struct {
				Resume                 toolApprovalResume
				ThreadID, Conversation string
			}
			call(callback, "approval/claim", decision, 200, &result)
			if result.Resume.RunID != action.RunID || result.Resume.ToolCallID != action.ToolCallID || result.Resume.Declined ||
				result.ThreadID != actor.ThreadID || result.Conversation != actor.Conversation {
				t.Fatalf("unexpected claim: %+v", result)
			}
			call(callback, "approval/claim", decision, 409, nil)
			callback.Conversation = result.Conversation
			var updated workerRequest
			call(callback, "context", nil, 200, &updated)
			if len(updated.ToolGrants) != 1 || updated.ToolGrants[0] != action.grant() {
				t.Fatalf("grant missing: %v", updated.ToolGrants)
			}
			updated = workerRequest{}
			call(other, "context", nil, 200, &updated)
			if len(updated.ToolGrants) != 0 {
				t.Fatal("another channel user inherited the approval")
			}
			call(callback, "approval/finish", map[string]string{"ID": prompt.ID, "Reply": "Task search finished."}, 200, nil)
		})
	}
}
