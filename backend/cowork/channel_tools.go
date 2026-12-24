package cowork

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

type channelActor struct {
	WorkspaceID, Channel, Agent, Installation, Conversation, ThreadID, SenderID, Author string
	Topic                                                                               string  `json:",omitempty"`
	AgentInstance                                                                       *string `json:",omitempty"`
	VerifiedSlackEmail                                                                  string  `json:",omitempty"`
}

func (actor channelActor) account() Account {
	displayName := strings.TrimSpace(actor.Author)
	if displayName == "" || len(displayName) > 160 {
		displayName = actor.SenderID
	}
	return Account{ID: actor.Channel + ":" + actor.SenderID, Name: displayName + " (" + actor.Channel + ")", Workspace: actor.WorkspaceID}
}

func (actor channelActor) boundThreadID(space *Workspace) string {
	if actor.Channel == "slack" {
		if thread := boundSlackThread(space, actor); thread != nil {
			return thread.ID
		}
	}
	if actor.Channel == "telegram" && actor.ThreadID != "" && telegramThread(space, actor.ThreadID) && !space.threadHasRemovedAgent(actor.ThreadID) {
		return actor.ThreadID
	}
	return ""
}

var namedChannelAgents = map[string]struct{ Name, Role string }{
	"ada": {"Ada", "Developer"},
	"sam": {"Sam", "Sales Lead"},
}

func channelAgentRole(space *Workspace, agent string) string {
	if agent == "" {
		return space.Role
	}
	return namedChannelAgents[agent].Role
}

func (space *Workspace) channelAgentRemoved(slug string) bool {
	role := namedChannelAgents[slug].Role
	if !space.RemovedAgentRoles[role] {
		return false
	}
	for _, agent := range space.Agents {
		if agent.Role == role {
			return false
		}
	}
	return true
}

var channelWorkspaceID = regexp.MustCompile(`^[a-f0-9]{48}$`)

func channelBridgeSecret(channel string) string {
	switch channel {
	case "telegram":
		if secret := strings.TrimSpace(os.Getenv("COWORK_TELEGRAM_BRIDGE_SECRET")); secret != "" {
			return secret
		}
		if key := strings.TrimSpace(os.Getenv("MASTRA_ENCRYPTION_KEY")); len(key) >= 32 {
			digest := sha256.Sum256([]byte("cowork-telegram-tools\x00" + key))
			return hex.EncodeToString(digest[:])
		}
	case "slack":
		key := strings.TrimSpace(os.Getenv("MASTRA_ENCRYPTION_KEY"))
		if len(key) >= 32 {
			digest := sha256.Sum256([]byte("cowork-slack-tools\x00" + key))
			return hex.EncodeToString(digest[:])
		}
	}
	return ""
}

//encore:api public raw method=POST path=/internal/channel-tools/*action
func ChannelToolBridge(w http.ResponseWriter, r *http.Request) {
	var input struct {
		channelActor
		Data json.RawMessage
	}
	if !decode(w, r, &input) {
		return
	}
	secret := channelBridgeSecret(input.Channel)
	if secret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) != 1 {
		fail(w, 403, "Channel bridge access required.")
		return
	}
	if !channelWorkspaceID.MatchString(input.WorkspaceID) || input.Installation == "" || input.SenderID == "" || len(input.SenderID) > 128 {
		fail(w, 400, "Invalid channel participant.")
		return
	}
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		fail(w, 500, "Could not load workspace.")
		return
	}
	space := d.Workspaces[input.WorkspaceID]
	if space == nil && r.URL.Path == "/internal/channel-tools/slack-lifecycle" {
		w.WriteHeader(410)
		return
	}
	if space == nil || (input.Channel == "telegram" && !telegramInstallationMatches(d, space, input.Agent, input.Installation, input.Conversation)) {
		fail(w, 403, "Channel installation unavailable.")
		return
	}

	if r.URL.Path == "/internal/channel-tools/slack-lifecycle" {
		slackLifecycleAPI(w, d, space, input.channelActor, input.Data)
		return
	}
	role := channelAgentRole(space, input.Agent)
	var activeAgent workspaceAgent
	if id, managed := strings.CutPrefix(input.Agent, "agent:"); managed {
		var active bool
		activeAgent, active = space.agent(id)
		if id == "" || !active || input.AgentInstance == nil || *input.AgentInstance != id {
			fail(w, 403, "Channel agent unavailable.")
			return
		}
		role = activeAgent.Role
	} else {
		for _, agent := range space.Agents {
			if agent.Role == role {
				activeAgent = agent
				break
			}
		}
	}
	if !roles[role] || space.channelAgentRemoved(input.Agent) {
		fail(w, 403, "Channel agent unavailable.")
		return
	}
	if input.AgentInstance != nil && *input.AgentInstance != activeAgent.ID {
		fail(w, 403, "Channel agent changed in this workspace.")
		return
	}

	switch r.URL.Path {
	case "/internal/channel-tools/shared-slack/status", "/internal/channel-tools/shared-slack/link", "/internal/channel-tools/shared-slack/message", "/internal/channel-tools/shared-slack/delivery":
		sharedSlackAPI(w, r, d, space, input.channelActor, activeAgent, input.Data)
	case "/internal/channel-tools/approval/request", "/internal/channel-tools/approval/prompt", "/internal/channel-tools/approval/claim", "/internal/channel-tools/approval/finish":
		channelApprovalAPI(w, r, d, space, input.channelActor, activeAgent.ID, role, input.Data)
	case "/internal/channel-tools/available":
		jsonReply(w, http.StatusOK, map[string]string{"agentID": activeAgent.ID})
	case "/internal/channel-tools/slack-message":
		recordSlackTurn(w, d, space, input.channelActor, input.Data)
	case "/internal/channel-tools/memory":
		member, verified := slackDMMember(d, space, input.channelActor)
		if !verified {
			fail(w, http.StatusForbidden, "Private memory requires a verified Cowork member in a direct message.")
			return
		}
		var data struct {
			Revision string
			Items    *[]string
		}
		if json.Unmarshal(input.Data, &data) != nil || data.Items == nil {
			fail(w, http.StatusBadRequest, "Provide the updated memory list.")
			return
		}
		items, err := normalizeAgentMemory(*data.Items)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := space.replaceAgentMemory(member.ID, activeAgent.ID, data.Revision, items); err != nil {
			fail(w, http.StatusConflict, "Agent memory changed. Ask again to update the latest version.")
			return
		}
		if saveTaskChange(w, d, "Could not save agent memory.") {
			jsonReply(w, http.StatusOK, map[string]bool{"saved": true})
		}
	case "/internal/channel-tools/context":
		context := workerRequest{Role: role, WorkspaceID: space.ID, AgentConnectionPaused: !space.AgentConnectionEnabled && d.AgentConnectionKeys[space.ID] != ""}
		if input.Channel == "slack" {
			_, context.GmailDigestBlocker = slackGmailDigestOwner(d, space, input.channelActor)
			context.CanScheduleGmailDigest = context.GmailDigestBlocker == "" && space.AgentConnectionEnabled
		}
		if activeAgent.ID != "" {
			context.AgentName = activeAgent.Name
			ids := append([]string{}, activeAgent.ConnectionIDs...)
			context.AgentConnectionIDs = &ids
		}
		primary, _ := space.agent("")
		if primary.ID != "" && context.AgentConnectionIDs == nil {
			fail(w, 403, "Channel agent is disabled in this workspace.")
			return
		}
		if context.AgentConnectionIDs == nil && len(d.GitTokens[space.ID]) > 0 {
			context.GitTokens, err = unlockGitTokens(space.ID, d.GitTokens[space.ID])
		}
		if err == nil && space.AgentConnectionEnabled && (context.AgentConnectionIDs == nil || len(*context.AgentConnectionIDs) > 0) {
			context.AgentConnectionWorkspace = space.ID
			if stored := d.AgentConnectionKeys[space.ID]; stored != "" {
				aead, cipherErr := agentConnectionCipher(false)
				if cipherErr != nil {
					err = cipherErr
				} else {
					context.AgentConnectionKey, err = openAgentConnectionKey(aead, space.ID, stored)
				}
			}
		}
		if err != nil {
			fail(w, 500, "Could not unlock repository access.")
			return
		}
		result := struct {
			workerRequest
			PrivateMemory *agentMemory `json:",omitempty"`
		}{workerRequest: context}
		result.ToolGrants = space.ToolGrants[channelApprovalSubject(d, space, input.channelActor)]
		if member, verified := slackDMMember(d, space, input.channelActor); verified {
			memory := space.memoryFor(member.ID, activeAgent.ID)
			result.PrivateMemory = &memory
			result.DriveGrant = signDriveGrant(driveGrant{WorkspaceID: space.ID, MemberID: member.ID,
				AgentID: activeAgent.ID, PrivateChannel: true, Expires: time.Now().Add(3 * time.Minute).Unix()})
			result.SocialGrant = newSocialGrant(d, space, activeAgent, member, "", true)
		}
		jsonReply(w, 200, result)
	case "/internal/channel-tools/schedule/authorize":
		var data conversationSchedule
		if json.Unmarshal(input.Data, &data) != nil {
			fail(w, 400, "Invalid scheduled action.")
			return
		}
		actor := input.channelActor
		actor.VerifiedSlackEmail = ""
		if actor.Channel == "slack" {
			agent, active := scheduledSlackAgent(space, actor.Agent)
			if !active || agent.ID != activeAgent.ID {
				fail(w, 403, "Slack agent unavailable.")
				return
			}
		}
		issueScheduledActionGrant(w, r, scheduledActionGrant{
			conversationSchedule: data, Workspace: space.ID, Thread: actor.boundThreadID(space),
			Agent: activeAgent.ID, Role: role, Channel: &actor,
		})
	case "/internal/channel-tools/reminder":
		var data struct {
			Text string
			Due  time.Time
		}
		if json.Unmarshal(input.Data, &data) != nil || strings.TrimSpace(data.Text) == "" ||
			len([]rune(data.Text)) > 4000 || !data.Due.After(time.Now()) {
			fail(w, 400, "Enter a reminder of up to 4,000 characters and a future due time.")
			return
		}
		reminder := appendReminder(space, data.Text, input.channelActor.account().Name, data.Due)
		if save(d) != nil {
			fail(w, 500, "Could not save reminder.")
			return
		}
		w.Header().Set("X-Cowork-Record-Id", reminder.ID)
		jsonReply(w, http.StatusOK, reminder)
	case "/internal/channel-tools/task/find":
		var data struct{ Query string }
		if json.Unmarshal(input.Data, &data) != nil {
			fail(w, 400, "Invalid task search.")
			return
		}
		memberID := ""
		if owner, blocker := slackGmailDigestOwner(d, space, input.channelActor); blocker == "" {
			memberID = owner.ID
		}
		replyBoardTaskMatches(w, space, memberID, data.Query)
	case "/internal/channel-tools/task/update":
		var data taskUpdate
		if json.Unmarshal(input.Data, &data) != nil {
			fail(w, 400, "Invalid task update.")
			return
		}
		data.Assignee = nil
		saveBoardTaskUpdate(r.Context(), w, d, input.channelActor.account(), space, data)
	case "/internal/channel-tools/task/schedule/update":
		var data scheduleUpdate
		if json.Unmarshal(input.Data, &data) != nil {
			fail(w, 400, "Invalid task schedule update.")
			return
		}
		account := input.channelActor.account()
		if owner, blocker := slackGmailDigestOwner(d, space, input.channelActor); blocker == "" {
			account = owner
		}
		if task := applyScheduleUpdate(r.Context(), w, d, account, space, data); task != nil {
			jsonReply(w, http.StatusOK, map[string]string{"ID": task.ID, "Title": task.Title, "Status": task.Status})
		}
	case "/internal/channel-tools/task/schedule":
		var data taskSchedule
		if json.Unmarshal(input.Data, &data) != nil {
			fail(w, 400, "Invalid task schedule.")
			return
		}
		data.Assignee = ""
		activeAgent.Role = role
		if data.GmailConnectionID != "" {
			owner, blocker := slackGmailDigestOwner(d, space, input.channelActor)
			if blocker != "" {
				fail(w, http.StatusForbidden, blocker)
				return
			}
			data.ThreadID, data.Repository, data.UI = "", "", false
			task := saveTaskSchedule(r.Context(), w, d, owner, space, data, activeAgent)
			if task != nil {
				jsonReply(w, http.StatusOK, map[string]any{
					"ID": task.ID, "Title": task.Title, "Status": task.Status, "ScheduledFor": task.ScheduledFor,
					"ScheduledTimeZone": task.ScheduledTimeZone, "Recurrence": task.Recurrence,
				})
			}
			return
		}
		data.ThreadID = input.channelActor.boundThreadID(space)
		account := input.channelActor.account()
		if saveTaskSchedule(r.Context(), w, d, account, space, data, activeAgent) != nil {
			view(w, d, account)
		}
	case "/internal/channel-tools/task":
		var data struct {
			Title, Brief, Repository string
			UI, Background           bool
			ThreadID                 string
		}
		if err := json.Unmarshal(input.Data, &data); err != nil {
			fail(w, 400, "Invalid task.")
			return
		}
		data.ThreadID = input.channelActor.boundThreadID(space)
		// Construct the task request from allowlisted fields. Its workspace and author
		// come from the channel binding, outside the model's tool inputs.
		body, _ := json.Marshal(data)
		taskRequest, err := http.NewRequestWithContext(r.Context(), http.MethodPost, r.URL.String(), strings.NewReader(string(body)))
		if err != nil {
			fail(w, 400, "Invalid task request.")
			return
		}
		createBoardTask(w, taskRequest, d, input.channelActor.account(), space, role)
	default:
		fail(w, 404, "Unknown channel tool.")
	}
}
