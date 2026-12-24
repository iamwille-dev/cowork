package cowork

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var slackSharedThread = regexp.MustCompile(`^slack:[CG][A-Z0-9]+:[0-9]+\.[0-9]+$`)

const (
	slackLinkPending  = "pending"
	slackLinkActive   = "active"
	slackLinkUnlinked = "unlinked"
	sharedTurnLease   = 4 * time.Minute
)

func sharedSlackThread(space *Workspace, id string) *Thread {
	for i := range space.Threads {
		thread := &space.Threads[i]
		if thread.ID == id && thread.Slack != nil &&
			(thread.Slack.SharedState == slackLinkActive || thread.Slack.SharedState == slackLinkUnlinked) {
			return thread
		}
	}
	return nil
}

func slackSharedMember(d *database, space *Workspace, email string) (Account, bool) {
	email = strings.ToLower(strings.TrimSpace(email))
	member := d.Accounts[email]
	return member, member.ID != "" && member.Workspace == space.ID
}

func verifiedSlackAudience(d *database, space *Workspace, emails []string) bool {
	if len(emails) == 0 || len(emails) > 1000 {
		return false
	}
	for _, email := range emails {
		if _, ok := slackSharedMember(d, space, email); !ok {
			return false
		}
	}
	return true
}

func slackAudienceContains(emails []string, email string) bool {
	for _, candidate := range emails {
		if strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(email)) {
			return true
		}
	}
	return false
}

func sharedSlackAPI(w http.ResponseWriter, r *http.Request, d *database, space *Workspace, actor channelActor, agent workspaceAgent, body json.RawMessage) {
	if actor.Channel != "slack" || !strings.HasPrefix(actor.Agent, "agent:") || agent.ID == "" ||
		(!slackSharedThread.MatchString(actor.Conversation) && !slackDirectMessage.MatchString(actor.Conversation)) {
		fail(w, 403, "A managed Slack conversation is required.")
		return
	}
	if installation, known := space.SlackInstallations[actor.Installation]; known && installation.State == "disconnected" {
		fail(w, 403, "Slack installation was disconnected.")
		return
	}
	thread := boundSlackThread(space, actor)
	if thread != nil && thread.AgentID != agent.ID {
		fail(w, 403, "The conversation is assigned to another agent.")
		return
	}
	action := strings.TrimPrefix(r.URL.Path, "/internal/channel-tools/shared-slack/")
	if action == "status" {
		state := ""
		if thread != nil {
			state = thread.Slack.SharedState
		}
		jsonReply(w, 200, map[string]string{"State": state})
		return
	}
	private := slackDirectMessage.MatchString(actor.Conversation)
	var input struct {
		ID, Text, Title, TimeZone, LinkCode, ParticipantID string
		Audience                                           []string
		At                                                 time.Time
		Attempt, Check                                     int
		Reconcile                                          bool
	}
	if json.Unmarshal(body, &input) != nil || !verifiedSlackAudience(d, space, input.Audience) {
		trackSharedBlocked(d, space, agent.ID, thread, action, "audience_mismatch")
		fail(w, 403, "Every Slack participant must be a verified Cowork workspace member.")
		return
	}
	if private {
		if len(input.Audience) != 1 || input.ParticipantID == "" {
			trackSharedBlocked(d, space, agent.ID, thread, action, "audience_mismatch")
			fail(w, 403, "A verified one-to-one Slack direct message is required.")
			return
		}
		participant, verified := slackSharedMember(d, space, input.Audience[0])
		if !verified || (thread != nil && (thread.PrivateMemberID != participant.ID || thread.Slack.PrivateSlackUser != input.ParticipantID)) {
			if verified && thread != nil {
				revokeSlackIdentity(d, space, hashToken(space.ID+":"+actor.Installation+":"+thread.PrivateMemberID), "identity_mismatch")
				_ = save(d)
			}
			trackSharedBlocked(d, space, agent.ID, thread, action, "audience_mismatch")
			fail(w, 403, "This private Slack conversation belongs to another member.")
			return
		}
	}
	if action == "delivery" {
		if thread == nil || thread.Slack.SharedState != slackLinkActive {
			fail(w, 403, "The Slack conversation is no longer linked.")
			return
		}
		for _, message := range thread.Messages {
			expected := "sending"
			if input.Reconcile {
				expected = "reconciling"
			}
			if message.ID == input.ID && message.SlackDelivery == expected && message.DeliveryAttempts == input.Attempt && message.DeliveryChecks == input.Check {
				jsonReply(w, 200, map[string]bool{"authorized": true})
				return
			}
		}
		fail(w, 403, "Delivery is not pending.")
		return
	}
	member, verified := slackSharedMember(d, space, actor.VerifiedSlackEmail)
	if !verified || !slackAudienceContains(input.Audience, actor.VerifiedSlackEmail) || (private && actor.SenderID != input.ParticipantID) {
		trackSharedBlocked(d, space, agent.ID, thread, action, "unverified_identity")
		fail(w, 403, "Verify your Slack identity with Cowork before using the linked conversation.")
		return
	}
	switch action {
	case "link":
		if !private && !space.canManage(member) {
			fail(w, 403, "A workspace administrator must request the shared conversation.")
			return
		}
		if input.LinkCode != "" {
			thread = consumeSlackLinkCode(d, space, member, agent, actor, input.LinkCode)
			if thread == nil {
				trackSharedBlocked(d, space, agent.ID, nil, action, "binding_unavailable")
				fail(w, 409, "This link code is invalid, expired or the conversation is already in use.")
				return
			}
			trackSlackIdentity(d, space, member, agent.ID, actor.Installation, thread.ID)
			if saveTaskChange(w, d, "Could not request the shared conversation.") {
				jsonReply(w, 200, map[string]string{"ThreadID": thread.ID, "State": slackLinkPending})
			}
			return
		}
		if thread != nil && thread.Slack.SharedState != slackLinkUnlinked {
			if thread.Slack.SharedState == "" {
				fail(w, 409, "Start a new thread in a private Slack channel to enable sharing.")
				return
			}
			jsonReply(w, 200, map[string]string{"ThreadID": thread.ID, "State": thread.Slack.SharedState})
			return
		}
		if thread == nil {
			title := strings.TrimSpace(input.Title)
			if title == "" || len(title) > 100 {
				title = "Shared Slack conversation"
				if private {
					title = "Private Slack conversation"
				}
			}
			space.Threads = append(space.Threads, Thread{
				ID: key(), AgentID: agent.ID, Author: member.Name, Title: title, CreatedAt: time.Now(),
				Slack: &slackThread{Installation: actor.Installation, Conversation: actor.Conversation, Agent: actor.Agent, BindingID: key()},
			})
			thread = &space.Threads[len(space.Threads)-1]
			if private {
				thread.PrivateMemberID = member.ID
				thread.Slack.PrivateSlackUser = actor.SenderID
			}
			d.trackUser("conversation_created", thread.ID, space, member, agent.ID, thread.ID, "slack", thread.ID,
				map[string]any{"audience_type": conversationAudience(thread), "origin_channel": "slack", "creation_type": "new"})
		}
		thread.Slack.SharedState = slackLinkPending
		trackSlackIdentity(d, space, member, agent.ID, actor.Installation, thread.ID)
		if saveTaskChange(w, d, "Could not request the shared conversation.") {
			jsonReply(w, 200, map[string]string{"ThreadID": thread.ID, "State": slackLinkPending})
		}
	case "message":
		if thread == nil || thread.Slack.SharedState != slackLinkActive || input.ID == "" ||
			len(input.ID) > 128 || input.At.IsZero() || len(strings.TrimSpace(input.Text)) == 0 || len(input.Text) > 4000 {
			trackSharedBlocked(d, space, agent.ID, thread, action, "binding_unavailable")
			fail(w, 403, "The Slack thread is not available for shared chat.")
			return
		}
		messageID, added := enqueueSharedMessage(thread, member, input.Text, "slack", input.ID, input.TimeZone, input.At)
		trackSlackIdentity(d, space, member, agent.ID, actor.Installation, thread.ID)
		trackSharedAcceptance(d, space, thread, member, messageID, "slack", added)
		if added {
			if !saveTaskChange(w, d, "Could not save the Slack message.") {
				return
			}
		} else if err := save(d); err != nil {
			fail(w, 500, "Could not record the Slack replay.")
			return
		}
		jsonReply(w, 200, map[string]any{"ThreadID": thread.ID, "Duplicate": !added})
	default:
		fail(w, 404, "Unknown shared Slack action.")
	}
}

func shareSlackThread(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace) {
	if r.Method != http.MethodPost {
		fail(w, 405, "Use a JSON POST.")
		return
	}
	var input struct {
		ID      string
		Enabled bool
	}
	if !decode(w, r, &input) {
		return
	}
	for i := range space.Threads {
		thread := &space.Threads[i]
		if thread.ID != input.ID || thread.Slack == nil || thread.Slack.SharedState == "" ||
			space.threadHasRemovedAgent(thread.ID) {
			continue
		}
		if !mayManageSlackBinding(w, space, account, thread) {
			return
		}
		if input.Enabled {
			if thread.Slack.SharedState == slackLinkActive {
				view(w, d, account)
				return
			}
			if thread.Slack.SharedState != slackLinkPending {
				fail(w, 409, "Request a new Slack link before enabling sharing.")
				return
			}
			if hasActiveGuestGrant(d, space.ID, thread.ID) {
				fail(w, 409, "Remove guest access before linking Slack.")
				return
			}
			thread.Slack.SharedState = slackLinkActive
			if thread.Slack.BindingID == "" {
				thread.Slack.BindingID = key()
			}
			binding := slackBindingID(space, thread)
			d.trackUser("channel_linked", binding+":"+key(), space, account, thread.AgentID, thread.ID, "web", binding,
				map[string]any{"binding_id": binding, "installation_id": thread.Slack.Installation, "destination_channel": "slack", "audience_type": conversationAudience(thread)})
		} else {
			if thread.Slack.SharedState == slackLinkPending && thread.Slack.FromWeb {
				thread.Slack = nil
				if saveTaskChange(w, d, "Could not cancel the link.") {
					view(w, d, account)
				}
				return
			}
			if thread.Slack.SharedState == slackLinkUnlinked {
				view(w, d, account)
				return
			}
			binding := slackBindingID(space, thread)
			thread.Slack.SharedState = slackLinkUnlinked
			if thread.PrivateMemberID != "" {
				revokeSlackIdentity(d, space, hashToken(space.ID+":"+thread.Slack.Installation+":"+thread.PrivateMemberID), "member_unlinked")
			}
			d.trackUser("channel_unlinked", binding+":"+key(), space, account, thread.AgentID, thread.ID, "web", binding,
				map[string]any{"binding_id": binding, "destination_channel": "slack", "reason_code": "administrator_unlinked"})
			for j := range thread.Messages {
				if thread.Messages[j].SlackDelivery == "pending" || thread.Messages[j].SlackDelivery == "retryable_failure" {
					thread.Messages[j].SlackDelivery = "blocked"
					trackSharedDeliveryStatus(d, space, thread, &thread.Messages[j], "blocked", "unlinked")
				}
			}
		}
		if saveTaskChange(w, d, "Could not update the shared conversation.") {
			view(w, d, account)
		}
		return
	}
	fail(w, 404, "Shared conversation not found.")
}

func enqueueSharedMessage(thread *Thread, member Account, text, origin, sourceID, zone string, at time.Time) (string, bool) {
	for _, message := range thread.Messages {
		if sourceID != "" && message.Origin == origin && message.ClientMessageID == sourceID &&
			(origin == "slack" || message.SenderID == member.ID) {
			return message.ID, false
		}
	}
	if location, err := time.LoadLocation(zone); err != nil || zone == "Local" {
		zone = "UTC"
	} else {
		zone = location.String()
	}
	message := Message{ID: key(), Author: member.Name, Text: strings.TrimSpace(text), SenderID: member.ID, At: at,
		Origin: origin, ClientMessageID: sourceID, TurnState: "queued", TimeZone: zone, Sequence: nextMessageSequence(thread.Messages)}
	if origin == "slack" {
		message.SlackMessage = sourceID
	} else if thread.Slack.SharedState == slackLinkActive {
		message.SlackDelivery = "pending"
	}
	thread.Messages = append(thread.Messages, message)
	return message.ID, true
}

func acceptWebSharedTurn(w http.ResponseWriter, r *http.Request, d *database, space *Workspace, member Account, thread *Thread, text, zone, sourceID string) {
	if !space.threadVisibleTo(thread.ID, member.ID) {
		fail(w, 404, "Conversation not found.")
		return
	}
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 4000 || len(sourceID) > 128 {
		fail(w, 400, "Enter a message of up to 4,000 characters.")
		return
	}
	messageID, added := enqueueSharedMessage(thread, member, text, "web", sourceID, zone, time.Now())
	trackSharedAcceptance(d, space, thread, member, messageID, "web", added)
	if added {
		if !saveTaskChange(w, d, "Could not save the shared message.") {
			return
		}
	} else if err := saveTracking(d); err != nil {
		fail(w, 500, "Could not record the web replay.")
		return
	}
	workspaceID, threadID := space.ID, thread.ID
	// The durable dispatcher owns the turn, so a browser disconnect does not
	// cancel the shared conversation or allow a second turn for the message.
	deadline := time.Now().Add(160 * time.Second)
	for time.Now().Before(deadline) && r.Context().Err() == nil {
		mutex.Unlock()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
		mutex.Lock()
		latest, err := load()
		if err != nil {
			break
		}
		current, ok := driveMember(latest, workspaceID, member.ID)
		space = latest.Workspaces[workspaceID]
		if !ok || space == nil {
			fail(w, 403, "Workspace unavailable.")
			return
		}
		d, member = latest, current
		if thread := sharedSlackThread(space, threadID); thread != nil && space.threadVisibleTo(threadID, member.ID) {
			for _, message := range thread.Messages {
				if message.ID == messageID && (message.TurnState == "complete" || message.TurnState == "failed") {
					view(w, d, member)
					return
				}
			}
		}
	}
	view(w, d, member)
}

type sharedTurn struct {
	WorkspaceID, ThreadID, MessageID, MemberID, AgentID string
	Request                                             workerRequest
	MemoryRevision                                      string
}

func prepareSharedTurn(d *database, space *Workspace, member Account, agent workspaceAgent, threadID, zone, origin string) workerRequest {
	private := space.privateThreadOwner(threadID) == member.ID && member.ID != ""
	if private {
		request, _, err := prepareWebTurn(d, space, member, agent, threadID, zone)
		if err == nil {
			request.SharedConversation = true
			request.PrivateConversation = true
			request.SocialGrant = newSocialGrant(d, space, agent, member, threadID, false, origin)
			return request
		}
	}
	return workerRequest{
		Role: agent.Role, AgentName: agent.Name, WorkspaceID: space.ID, ThreadID: threadID, TimeZone: zone,
		SharedConversation: true, PrivateConversation: private, ToolGrants: append([]toolGrant(nil), space.ToolGrants[member.ID]...),
		SocialGrant: newSocialGrant(d, space, agent, member, threadID, false, origin),
	}
}

func claimSharedTurn(now time.Time) (sharedTurn, bool) {
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		return sharedTurn{}, false
	}
	changed := false
	for _, space := range d.Workspaces {
		for i := range space.Threads {
			thread := &space.Threads[i]
			if sharedSlackThread(space, thread.ID) == nil {
				continue
			}
			approvalRunning := false
			for _, approval := range space.ActionApprovals {
				if approval.ThreadID == thread.ID && approval.Status == "Running" && now.Sub(approval.DecidedAt) < approvalExecutionTimeout {
					approvalRunning = true
					break
				}
			}
			if approvalRunning {
				continue
			}
			running := false
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.TurnState == "running" {
					if message.TurnStarted != nil && now.Sub(*message.TurnStarted) < sharedTurnLease {
						running = true
					} else {
						// A crashed turn may have already performed a tool action.
						// Mark it failed instead of replaying it automatically.
						message.TurnState = "failed"
						trackSharedTurnFinished(d, space, thread, message, "failed", "", "turn_interrupted")
						agent, _ := space.agent(thread.AgentID)
						finishTrackedRun(d, space, workerRequest{TelemetryRunID: message.ID, TelemetryStarted: message.TurnStarted, TelemetryAgentID: thread.AgentID, TelemetryChannel: message.Origin, Role: agent.Role, ThreadID: thread.ID}, workerResponse{}, "failed", "turn_interrupted")
						changed = true
					}
				}
			}
			if running {
				continue
			}
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.TurnState != "queued" {
					continue
				}
				member, active := driveMember(d, space.ID, message.SenderID)
				agent, enabled := space.agent(thread.AgentID)
				if !active || !enabled || agent.ID == "" || !space.threadVisibleTo(thread.ID, member.ID) || hasActiveGuestGrant(d, space.ID, thread.ID) {
					message.TurnState = "failed"
					trackSharedTurnFinished(d, space, thread, message, "blocked", "", "authorization_changed")
					changed = true
					continue
				}
				message.TurnState, message.TurnStarted = "running", &now
				trackSharedTurnClaimed(d, space, thread, message)
				request := prepareSharedTurn(d, space, member, agent, thread.ID, message.TimeZone, message.Origin)
				startTrackedRun(d, space, &request, agent, message.ID, "chat", message.Origin, now)
				request.SocialGrant = correlateSocialGrant(request.SocialGrant, message.ID)
				request.Messages = append([]Message(nil), thread.Messages[max(0, j-23):j+1]...)
				if save(d) != nil {
					return sharedTurn{}, false
				}
				return sharedTurn{space.ID, thread.ID, message.ID, member.ID, agent.ID, request, space.memoryFor(member.ID, agent.ID).Revision}, true
			}
		}
	}
	if changed {
		_ = save(d)
	}
	return sharedTurn{}, false
}

func finishSharedTurn(turn sharedTurn, result workerResponse, runErr error) {
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		return
	}
	space := d.Workspaces[turn.WorkspaceID]
	if space == nil {
		return
	}
	thread := sharedSlackThread(space, turn.ThreadID)
	if thread == nil || thread.AgentID != turn.AgentID {
		return
	}
	for i := range thread.Messages {
		message := &thread.Messages[i]
		if message.ID != turn.MessageID || message.TurnState != "running" {
			continue
		}
		agent, active := space.agent(turn.AgentID)
		account, member := driveMember(d, space.ID, turn.MemberID)
		if !active || !member || !space.threadVisibleTo(thread.ID, turn.MemberID) || hasActiveGuestGrant(d, space.ID, thread.ID) {
			message.TurnState = "failed"
			trackSharedTurnFinished(d, space, thread, message, "blocked", "", "authorization_changed")
			finishTrackedRun(d, space, turn.Request, result, "blocked", "authorization_changed")
			_ = save(d)
			return
		}
		message.TurnState = "complete"
		if runErr != nil || result.Error != "" {
			message.TurnState = "failed"
			result.Reply = "I couldn’t finish this reply. Please send a new message to try again."
			result.ApprovalRequests = nil
		}
		if message.TurnState == "complete" && thread.PrivateMemberID == account.ID {
			saveWebMemoryUpdate(space, account, agent, turn.Request, turn.MemoryRevision, &result)
		}
		if result.Reply == "" {
			result.Reply = "I couldn’t produce a reply."
		}
		reply := Message{ID: key(), ReplyTo: message.ID, Author: agent.Name, Text: result.Reply, At: time.Now(), Agent: true, Origin: "agent"}
		if thread.Slack.SharedState == slackLinkActive {
			reply.SlackDelivery = "pending"
		}
		for j := range result.ApprovalRequests {
			result.ApprovalRequests[j].TimeZone = turn.Request.TimeZone
		}
		reply.ApprovalIDs = saveApprovalRequests(space, turn.MemberID, thread.ID, agent.ID, result.ApprovalRequests)
		status, code := "succeeded", ""
		if message.TurnState == "failed" {
			status, code = "failed", "worker_failed"
		}
		trackSharedTurnFinished(d, space, thread, message, status, reply.ID, code)
		finishTrackedRun(d, space, turn.Request, result, status, code)
		if reply.SlackDelivery == "pending" {
			trackSharedDeliveryQueued(d, space, thread, &reply)
		}
		// Insert the reply next to its inbound message, ahead of later queued turns.
		thread.Messages = append(thread.Messages, Message{})
		copy(thread.Messages[i+2:], thread.Messages[i+1:])
		thread.Messages[i+1] = reply
		_ = save(d)
		return
	}
}

type sharedSlackDelivery struct {
	WorkspaceID, ThreadID, AgentID, Agent, Installation, Conversation, MessageID, Text, Author string
	AgentMessage                                                                               bool
	Attempt, Check                                                                             int
	Reconcile                                                                                  bool
	SentAt                                                                                     *time.Time
}

const maxSlackDeliveryAttempts = 5
const maxSlackDeliveryChecks = 5

func slackDeliveryDue(message *Message, now time.Time) bool {
	return message.DeliveryNext == nil || !message.DeliveryNext.After(now)
}

func claimedSlackDelivery(space *Workspace, thread *Thread, message *Message, reconcile bool) sharedSlackDelivery {
	return sharedSlackDelivery{WorkspaceID: space.ID, ThreadID: thread.ID, AgentID: thread.AgentID, Agent: thread.Slack.Agent,
		Installation: thread.Slack.Installation, Conversation: thread.Slack.Conversation, MessageID: message.ID, Text: message.Text,
		Author: message.Author, AgentMessage: message.Agent, Attempt: message.DeliveryAttempts, Check: message.DeliveryChecks,
		Reconcile: reconcile, SentAt: message.DeliveryStarted}
}

func claimSharedDelivery(now time.Time) (sharedSlackDelivery, bool) {
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		return sharedSlackDelivery{}, false
	}
	changed := false
	for _, space := range d.Workspaces {
		for i := range space.Threads {
			thread := &space.Threads[i]
			if thread.Slack == nil || thread.Slack.SharedState == "" {
				continue
			}
			active := thread.Slack.SharedState == slackLinkActive && !space.threadHasRemovedAgent(thread.ID)
			if thread.PrivateMemberID != "" {
				_, member := driveMember(d, space.ID, thread.PrivateMemberID)
				active = active && member
			}
			sending := false
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.DeliveryBindingID != "" && message.DeliveryBindingID != slackBindingID(space, thread) {
					continue
				}
				switch message.SlackDelivery {
				case "sending":
					if message.DeliveryStarted != nil && now.Sub(*message.DeliveryStarted) < sharedTurnLease {
						sending = true
					} else {
						message.SlackDelivery = "unknown"
						if message.DeliveryAttempts == 0 {
							message.DeliveryAttempts = 1
						}
						next := now.Add(time.Minute)
						message.DeliveryNext = &next
						trackSharedDeliveryStatus(d, space, thread, message, "unknown", "delivery_interrupted")
						changed = true
					}
				case "reconciling":
					if message.DeliveryCheckStarted != nil && now.Sub(*message.DeliveryCheckStarted) < sharedTurnLease {
						sending = true
					} else {
						message.SlackDelivery = "unknown"
						next := now.Add(time.Minute)
						message.DeliveryNext = &next
						changed = true
					}
				}
			}
			if sending {
				continue
			}
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.DeliveryBindingID != "" && message.DeliveryBindingID != slackBindingID(space, thread) {
					continue
				}
				if active && message.SlackDelivery == "unknown" && message.DeliveryChecks < maxSlackDeliveryChecks && slackDeliveryDue(message, now) {
					message.SlackDelivery = "reconciling"
					message.DeliveryChecks++
					message.DeliveryCheckStarted = &now
					// Reconciliation only reads provider history.
					if save(d) != nil {
						return sharedSlackDelivery{}, false
					}
					return claimedSlackDelivery(space, thread, message, true), true
				}
			}
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.DeliveryBindingID != "" && message.DeliveryBindingID != slackBindingID(space, thread) {
					continue
				}
				if message.SlackDelivery != "pending" && message.SlackDelivery != "retryable_failure" {
					if message.TurnState == "running" || message.TurnState == "queued" {
						break
					}
					continue
				}
				if !active {
					message.SlackDelivery = "blocked"
					trackSharedDeliveryStatus(d, space, thread, message, "blocked", "authorization_changed")
					changed = true
					continue
				}
				if !slackDeliveryDue(message, now) {
					break
				}
				message.SlackDelivery, message.DeliveryStarted = "sending", &now
				message.DeliveryAttempts++
				message.DeliveryNext = nil
				message.DeliveryRetrySafe = false
				trackSharedDeliveryStatus(d, space, thread, message, "sending", "")
				if save(d) != nil {
					return sharedSlackDelivery{}, false
				}
				return claimedSlackDelivery(space, thread, message, false), true
			}
		}
	}
	if changed {
		_ = save(d)
	}
	return sharedSlackDelivery{}, false
}

func finishSharedDelivery(delivery sharedSlackDelivery, result workerResponse, runErr error) {
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		return
	}
	space := d.Workspaces[delivery.WorkspaceID]
	if space == nil {
		return
	}
	thread := sharedSlackThread(space, delivery.ThreadID)
	if thread == nil || thread.Slack.Installation != delivery.Installation || thread.Slack.Conversation != delivery.Conversation {
		return
	}
	for i := range thread.Messages {
		message := &thread.Messages[i]
		expected := "sending"
		if delivery.Reconcile {
			expected = "reconciling"
		}
		if message.ID != delivery.MessageID || message.SlackDelivery != expected || message.DeliveryAttempts != delivery.Attempt || message.DeliveryChecks != delivery.Check {
			continue
		}
		switch {
		case runErr == nil && result.DeliveryStatus == "confirmed" && result.SlackMessageID != "":
			message.SlackDelivery, message.SlackMessage = "confirmed", result.SlackMessageID
			message.DeliveryNext = nil
		case delivery.Reconcile:
			message.SlackDelivery = "unknown"
			next := time.Now().Add(time.Duration(1<<min(message.DeliveryChecks, 5)) * time.Minute)
			message.DeliveryNext = &next
			if result.DeliveryMatches > 1 {
				openSafetyIncident(d, space, thread.AgentID, thread.ID, "other", "high", message.ID, "duplicate_slack_delivery")
			}
		case runErr == nil && result.DeliveryStatus == "retryable_failure":
			message.DeliveryRetrySafe = true
			if message.DeliveryAttempts >= maxSlackDeliveryAttempts {
				message.SlackDelivery = "failed"
			} else {
				message.SlackDelivery = "retryable_failure"
				next := time.Now().Add(time.Duration(max(1<<min(message.DeliveryAttempts, 8), min(result.DeliveryRetrySeconds, 3600))) * time.Second)
				message.DeliveryNext = &next
			}
		case runErr == nil && (result.DeliveryStatus == "blocked" || result.DeliveryStatus == "failed"):
			message.SlackDelivery = result.DeliveryStatus
			message.DeliveryRetrySafe = true
		default:
			message.SlackDelivery = "unknown"
			next := time.Now().Add(time.Minute)
			message.DeliveryNext = &next
		}
		code := ""
		if message.SlackDelivery != "confirmed" {
			code = "delivery_" + message.SlackDelivery
		}
		trackSharedDeliveryStatus(d, space, thread, message, message.SlackDelivery, code)
		_ = save(d)
		return
	}
}

func reconcileSlackThread(w http.ResponseWriter, r *http.Request, d *database, member Account, space *Workspace) {
	if r.Method != http.MethodPost {
		fail(w, 405, "Use a JSON POST.")
		return
	}
	var input struct {
		ID          string
		RetryFailed bool
	}
	if !decode(w, r, &input) {
		return
	}
	thread := namedThread(space, input.ID)
	if !mayManageSlackBinding(w, space, member, thread) {
		return
	}
	if thread.Slack == nil || thread.Slack.SharedState != slackLinkActive {
		fail(w, 409, "Slack link is not active.")
		return
	}
	now := time.Now()
	for i := range thread.Messages {
		message := &thread.Messages[i]
		if message.DeliveryBindingID != "" && message.DeliveryBindingID != slackBindingID(space, thread) {
			continue
		}
		if input.RetryFailed {
			if message.DeliveryRetrySafe && (message.SlackDelivery == "failed" || message.SlackDelivery == "blocked") {
				message.SlackDelivery = "retryable_failure"
				message.DeliveryNext = &now
			}
		} else if message.SlackDelivery == "unknown" {
			message.DeliveryChecks = 0
			message.DeliveryNext = &now
		}
	}
	if saveTaskChange(w, d, "Could not queue Slack delivery checks.") {
		view(w, d, member)
	}
}

func init() {
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" {
		go dispatchSharedTurns()
		go dispatchSharedDeliveries()
	}
}

func dispatchSharedTurns() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	done := make(chan struct{}, 4)
	active := 0
	for {
		for active < cap(done) {
			turn, ok := claimSharedTurn(time.Now())
			if !ok {
				break
			}
			active++
			go func() {
				result, err := worker(context.Background(), "chat", turn.Request, newWorkerSession(turn.MemberID))
				finishSharedTurn(turn, result, err)
				done <- struct{}{}
			}()
		}
		select {
		case <-ticker.C:
		case <-done:
			active--
		}
	}
}

func dispatchSharedDeliveries() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	done := make(chan struct{}, 4)
	active := 0
	for {
		for active < cap(done) {
			delivery, ok := claimSharedDelivery(time.Now())
			if !ok {
				break
			}
			active++
			go func() {
				result, err := worker(context.Background(), "slack-delivery", workerRequest{SlackDelivery: &delivery}, "")
				finishSharedDelivery(delivery, result, err)
				done <- struct{}{}
			}()
		}
		select {
		case <-ticker.C:
		case <-done:
			active--
		}
	}
}
