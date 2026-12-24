package cowork

import (
	"strconv"
	"time"
)

func nextMessageSequence(messages []Message) int {
	sequence := 0
	for _, message := range messages {
		if !message.Agent {
			sequence = max(sequence+1, message.Sequence)
		}
	}
	return sequence + 1
}

func slackBindingID(space *Workspace, thread *Thread) string {
	if thread.Slack.BindingID != "" {
		return thread.Slack.BindingID
	}
	return hashToken("binding:" + space.ID + ":" + thread.ID + ":" + thread.Slack.Installation + ":" + thread.Slack.Conversation)
}

func trackSlackIdentity(d *database, space *Workspace, member Account, agent, installation, thread string) {
	id := hashToken(space.ID + ":" + installation + ":" + member.ID)
	if space.SlackIdentities == nil {
		space.SlackIdentities = map[string]slackIdentityRecord{}
	}
	previous, exists := space.SlackIdentities[id]
	if exists && previous.RevokedAt == nil {
		return
	}
	now := time.Now()
	space.SlackIdentities[id] = slackIdentityRecord{MemberID: member.ID, Installation: installation, AgentID: agent, ThreadID: thread, VerifiedAt: now}
	logicalID := id
	if exists {
		logicalID = id + ":" + now.Format(time.RFC3339Nano)
	}
	d.trackUser("channel_identity_verified", logicalID, space, member, agent, thread, "slack", id,
		map[string]any{"identity_link_id": id, "installation_id": installation, "destination_channel": "slack", "verification_method": "verified_slack_email"})
}

func trackSharedAcceptance(d *database, space *Workspace, thread *Thread, member Account, id, origin string, added bool) {
	if !added {
		d.trackUser("conversation_message_deduplicated", key(), space, member, thread.AgentID, thread.ID, origin, id,
			map[string]any{"message_id": id, "source_channel": origin, "reason_code": "duplicate_message"})
		return
	}
	var previous *Message
	for i := range thread.Messages {
		message := &thread.Messages[i]
		if message.ID == id {
			d.trackUser("conversation_message_accepted", id, space, member, thread.AgentID, thread.ID, origin, id,
				map[string]any{"message_id": id, "source_channel": origin, "sequence_number": message.Sequence, "audience_type": conversationAudience(thread), "attachment_count": 0})
			if previous != nil && previous.ID != "" && previous.Origin != origin && (previous.Origin == "web" || previous.Origin == "slack") {
				d.trackUser("cross_channel_conversation_continued", id, space, member, thread.AgentID, thread.ID, origin, id,
					map[string]any{"message_id": id, "previous_message_id": previous.ID, "from_channel": previous.Origin, "to_channel": origin, "audience_type": conversationAudience(thread), "elapsed_seconds": max(0, int64(message.At.Sub(previous.At)/time.Second))})
			}
			if thread.Slack != nil && message.SlackDelivery == "pending" {
				trackSharedDeliveryQueued(d, space, thread, message)
			}
			return
		}
		if !message.Agent {
			previous = message
		}
	}
}

func trackSharedTurnClaimed(d *database, space *Workspace, thread *Thread, message *Message) {
	d.trackSystem("conversation_turn_claimed", message.ID, space, thread.AgentID, thread.ID, message.Origin, message.ID,
		map[string]any{"turn_id": message.ID, "message_id": message.ID, "source_channel": message.Origin, "sequence_number": message.Sequence, "attempt_number": 1})
}

func trackSharedTurnFinished(d *database, space *Workspace, thread *Thread, message *Message, status, reply, code string) {
	duration := int64(0)
	if message.TurnStarted != nil {
		duration = max(0, time.Since(*message.TurnStarted).Milliseconds())
	}
	props := map[string]any{"turn_id": message.ID, "message_id": message.ID, "status": status, "duration_ms": duration}
	if reply != "" {
		props["reply_message_id"] = reply
	}
	if code != "" {
		props["error_code"] = code
	}
	d.trackSystem("conversation_turn_completed", message.ID, space, thread.AgentID, thread.ID, message.Origin, message.ID, props)
}

func deliveryProperties(space *Workspace, thread *Thread, message *Message) map[string]any {
	binding := message.DeliveryBindingID
	if binding == "" {
		binding = slackBindingID(space, thread)
	}
	return map[string]any{"delivery_id": hashToken(binding + ":" + message.ID), "message_id": message.ID, "binding_id": binding, "destination_channel": "slack"}
}

func trackSharedDeliveryQueued(d *database, space *Workspace, thread *Thread, message *Message) {
	message.DeliveryBindingID = slackBindingID(space, thread)
	props := deliveryProperties(space, thread, message)
	kind := "human"
	if message.Agent {
		kind = "agent"
	}
	props["message_kind"] = kind
	d.trackSystem("message_delivery_queued", props["delivery_id"].(string), space, thread.AgentID, thread.ID, "slack", message.ID, props)
}

func trackSharedDeliveryStatus(d *database, space *Workspace, thread *Thread, message *Message, status, code string) {
	props := deliveryProperties(space, thread, message)
	attempt := message.DeliveryAttempts
	if attempt == 0 && message.DeliveryStarted != nil {
		attempt = 1
	}
	props["attempt_number"], props["status"], props["elapsed_ms"] = attempt, status, max(0, time.Since(message.At).Milliseconds())
	if code != "" {
		props["error_code"] = code
	}
	d.trackSystem("message_delivery_updated", props["delivery_id"].(string)+":"+status+":"+strconv.Itoa(attempt)+":"+strconv.Itoa(message.DeliveryChecks), space, thread.AgentID, thread.ID, "slack", message.ID, props)
}

func trackSharedBlocked(d *database, space *Workspace, agent string, thread *Thread, action, reason string) {
	actions := map[string]string{"link": "binding", "message": "message_ingest", "delivery": "delivery"}
	eventAction, ok := actions[action]
	if !ok {
		return
	}
	threadID := ""
	if thread != nil {
		threadID = thread.ID
	}
	id := key()
	d.trackSystem("conversation_access_blocked", id, space, agent, threadID, "slack", id, map[string]any{"source_channel": "slack", "action": eventAction, "reason_code": reason})
	_ = saveTracking(d)
}
