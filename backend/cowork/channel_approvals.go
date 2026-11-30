package cowork

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

type channelApproval struct {
	ID, AgentID, Role, Subject, Status string
	PromptID                           string `json:",omitempty"`
	Actor                              channelActor
	Action                             approvalAction
}

type channelApprovalCard struct {
	ID, Tool, Preview, Scope string
}

func channelApprovalSubject(d *database, space *Workspace, actor channelActor) string {
	if member, ok := slackDMMember(d, space, actor); ok {
		return member.ID
	}
	return "channel:" + actor.Channel + ":" + actor.Installation + ":" + actor.SenderID
}

func (record channelApproval) belongsTo(actor channelActor, agentID, role, subject string) bool {
	original := record.Actor
	return record.AgentID == agentID && record.Role == role && record.Subject == subject &&
		original.Channel == actor.Channel && original.Installation == actor.Installation &&
		original.Agent == actor.Agent && original.Conversation == actor.Conversation &&
		original.Topic == actor.Topic && original.SenderID == actor.SenderID
}

func channelApprovalAPI(w http.ResponseWriter, r *http.Request, d *database, space *Workspace, actor channelActor, agentID, role string, body json.RawMessage) {
	subject := channelApprovalSubject(d, space, actor)
	if r.URL.Path == "/internal/channel-tools/approval/request" {
		var action approvalAction
		if json.Unmarshal(body, &action) != nil || action.RunID == "" || !action.valid() ||
			!strings.HasPrefix(action.RunID, "cowork:"+space.ID+":") {
			fail(w, 400, "Invalid tool approval.")
			return
		}
		if actor.Channel == "telegram" {
			topic := actor.Topic
			if actor.Agent != "" {
				topic = actor.Agent + ":" + topic
			}
			if !slices.ContainsFunc(space.Threads, func(thread Thread) bool {
				return thread.ID == actor.ThreadID && thread.TelegramTopic == topic && thread.AgentID == agentID
			}) {
				fail(w, 403, "Telegram conversation unavailable.")
				return
			}
		}
		binding := actor
		binding.VerifiedSlackEmail, binding.Author = "", ""
		if actor.Channel == "slack" {
			binding.ThreadID = actor.boundThreadID(space)
		}
		for _, record := range space.ChannelApprovals {
			if record.belongsTo(actor, agentID, role, subject) && record.Action.sameCall(action) && record.Status == "Pending" {
				jsonReply(w, 200, map[string]string{"ID": record.ID})
				return
			}
		}
		record := channelApproval{ID: key()[:32], AgentID: agentID, Role: role, Subject: subject, Status: "Pending", Actor: binding, Action: action}
		space.ChannelApprovals = append(space.ChannelApprovals, record)
		if saveTaskChange(w, d, "Could not save the tool approval.") {
			jsonReply(w, 200, map[string]string{"ID": record.ID})
		}
		return
	}

	var input struct{ ID, Decision, Reply, PromptID string }
	if json.Unmarshal(body, &input) != nil {
		fail(w, 400, "Invalid tool decision.")
		return
	}
	for i := range space.ChannelApprovals {
		record := &space.ChannelApprovals[i]
		if record.ID != input.ID {
			continue
		}
		// Slack can omit the parent timestamp when a user clicks an ephemeral message.
		// In that case, bind the callback using the timestamp we got when posting it.
		if r.URL.Path == "/internal/channel-tools/approval/claim" && actor.Channel == "slack" &&
			input.PromptID != "" && input.PromptID == record.PromptID {
			channel, _, _ := strings.Cut(strings.TrimPrefix(record.Actor.Conversation, "slack:"), ":")
			if actor.Conversation == "slack:"+channel+":" {
				actor.Conversation = record.Actor.Conversation
			}
		}
		if !record.belongsTo(actor, agentID, role, subject) {
			break
		}
		if r.URL.Path == "/internal/channel-tools/approval/prompt" {
			if actor.Channel != "slack" || record.Status != "Pending" || input.PromptID == "" || len(input.PromptID) > 64 {
				fail(w, 409, "This approval cannot be linked to a Slack message.")
				return
			}
			record.PromptID = input.PromptID
			if saveTaskChange(w, d, "Could not link the approval to its Slack message.") {
				jsonReply(w, 200, map[string]bool{"ok": true})
			}
			return
		}
		if r.URL.Path == "/internal/channel-tools/approval/finish" {
			if record.Status != "Claimed" || len(input.Reply) > 12000 {
				fail(w, 409, "This tool decision cannot be completed.")
				return
			}
			record.Status = "Complete"
			if actor.Channel == "telegram" && input.Reply != "" {
				if messages := threadMessages(space, record.Actor.ThreadID); messages != nil {
					name := space.threadAgent(record.Actor.ThreadID).Name
					*messages = append(*messages, Message{Author: name, Text: input.Reply, At: time.Now(), Agent: true})
				}
			}
			if saveTaskChange(w, d, "Could not save the tool outcome.") {
				jsonReply(w, 200, map[string]bool{"ok": true})
			}
			return
		}
		if input.Decision != "once" && input.Decision != "always" && input.Decision != "decline" {
			fail(w, 400, "Choose a tool decision.")
			return
		}
		if record.Status != "Pending" {
			fail(w, 409, "This tool approval has already been decided.")
			return
		}
		record.Status = "Claimed"
		if input.Decision == "always" {
			grant := record.Action.grant()
			if !slices.Contains(space.ToolGrants[subject], grant) {
				if space.ToolGrants == nil {
					space.ToolGrants = make(map[string][]toolGrant)
				}
				space.ToolGrants[subject] = append(space.ToolGrants[subject], grant)
			}
		}
		if saveTaskChange(w, d, "Could not save the tool decision.") {
			jsonReply(w, 200, map[string]any{
				"Resume": toolApprovalResume{RunID: record.Action.RunID, ToolCallID: record.Action.ToolCallID,
					Tool: record.Action.Tool, Declined: input.Decision == "decline"},
				"ThreadID": record.Actor.ThreadID, "Conversation": record.Actor.Conversation, "TimeZone": record.Action.TimeZone,
			})
		}
		return
	}
	fail(w, 404, "This approval belongs to its original requester and conversation.")
}
