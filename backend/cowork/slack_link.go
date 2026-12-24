package cowork

import (
	"net/http"
	"regexp"
	"time"
)

var slackLinkCode = regexp.MustCompile(`^[a-f0-9]{48}$`)

type slackLinkIntent struct {
	ThreadID, AgentID, MemberID string
	Expires                     time.Time
}

func namedThread(space *Workspace, id string) *Thread {
	for i := range space.Threads {
		if space.Threads[i].ID == id {
			return &space.Threads[i]
		}
	}
	return nil
}

func existingSlackLinkAllowed(d *database, space *Workspace, thread *Thread) bool {
	if thread == nil || thread.ID == "" || thread.TelegramTopic != "" || (thread.Slack != nil && thread.Slack.SharedState != slackLinkUnlinked) ||
		thread.AgentID == "" || space.threadHasRemovedAgent(thread.ID) || hasActiveGuestGrant(d, space.ID, thread.ID) {
		return false
	}
	for _, message := range thread.Messages {
		if message.TurnState == "queued" || (message.TurnState == "running" &&
			(message.TurnStarted == nil || time.Since(*message.TurnStarted) < sharedTurnLease)) {
			return false
		}
	}
	for _, approval := range space.ActionApprovals {
		if approval.ThreadID == thread.ID && (approval.Status == "Pending" ||
			approval.Status == "Running" && time.Since(approval.DecidedAt) < approvalExecutionTimeout) {
			return false
		}
	}
	return true
}

func createSlackLinkCode(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace) {
	if r.Method != http.MethodPost {
		fail(w, 405, "Use a JSON POST.")
		return
	}
	var input struct{ ID string }
	if !decode(w, r, &input) {
		return
	}
	thread := namedThread(space, input.ID)
	if !mayManageSlackBinding(w, space, account, thread) {
		return
	}
	if !existingSlackLinkAllowed(d, space, thread) {
		fail(w, 409, "Choose a named Cowork conversation with an active agent, no guest access and no unfinished turns or approvals.")
		return
	}
	if space.SlackLinkIntents == nil {
		space.SlackLinkIntents = map[string]slackLinkIntent{}
	}
	now := time.Now()
	for hash, intent := range space.SlackLinkIntents {
		if intent.ThreadID == thread.ID || !intent.Expires.After(now) {
			delete(space.SlackLinkIntents, hash)
		}
	}
	code := key()
	expiry := now.Add(10 * time.Minute)
	space.SlackLinkIntents[hashToken(code)] = slackLinkIntent{thread.ID, thread.AgentID, account.ID, expiry}
	if saveTaskChange(w, d, "Could not create a Slack link code.") {
		jsonReply(w, 200, map[string]any{"code": code, "expires": expiry})
	}
}

func consumeSlackLinkCode(d *database, space *Workspace, member Account, agent workspaceAgent, actor channelActor, code string) *Thread {
	if !slackLinkCode.MatchString(code) {
		return nil
	}
	hash := hashToken(code)
	intent, ok := space.SlackLinkIntents[hash]
	if !ok || !intent.Expires.After(time.Now()) || intent.MemberID != member.ID || intent.AgentID != agent.ID {
		return nil
	}
	thread := namedThread(space, intent.ThreadID)
	private := slackDirectMessage.MatchString(actor.Conversation)
	if !existingSlackLinkAllowed(d, space, thread) || thread.AgentID != agent.ID ||
		(private && thread.PrivateMemberID != member.ID) || (!private && (thread.PrivateMemberID != "" || !space.canManage(member))) {
		return nil
	}
	previousBinding := boundSlackThread(space, actor)
	if previousBinding != nil && previousBinding != thread {
		if !private || previousBinding.PrivateMemberID != member.ID || !existingSlackLinkAllowed(d, space, previousBinding) {
			return nil
		}
	}
	if previousBinding != nil && previousBinding.Slack.SharedState != slackLinkUnlinked {
		return nil
	}
	// Older delivery records retain the identity of their original binding.
	if previousBinding != nil && previousBinding != thread {
		preserveSlackDeliveryBinding(space, previousBinding)
		previousBinding.Slack = nil
	}
	if thread.Slack != nil {
		preserveSlackDeliveryBinding(space, thread)
	}
	// Older Cowork messages predate canonical message IDs. Preserve their text,
	// authors and timestamps and assign identity/order before accepting new turns.
	sequence := 0
	for i := range thread.Messages {
		message := &thread.Messages[i]
		if message.ID == "" {
			message.ID = key()
		}
		if message.Agent {
			if message.Origin == "" {
				message.Origin = "agent"
			}
			continue
		}
		if message.Origin == "" {
			message.Origin = "web"
		}
		sequence = max(sequence+1, message.Sequence)
		message.Sequence = sequence
	}
	thread.Slack = &slackThread{Installation: actor.Installation, Conversation: actor.Conversation,
		Agent: actor.Agent, SharedState: slackLinkPending, BindingID: key(), FromWeb: true}
	if private {
		thread.Slack.PrivateSlackUser = actor.SenderID
	}
	delete(space.SlackLinkIntents, hash)
	return thread
}

func preserveSlackDeliveryBinding(space *Workspace, thread *Thread) {
	for i := range thread.Messages {
		message := &thread.Messages[i]
		if message.SlackDelivery != "" && message.DeliveryBindingID == "" {
			message.DeliveryBindingID = slackBindingID(space, thread)
		}
	}
}
