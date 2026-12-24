package cowork

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type conversationSchedule struct {
	ID, Kind, Text, Title, Brief, Repository, TimeZone string
	ChangesUI                                          bool
}

type scheduledActionGrant struct {
	conversationSchedule
	Workspace, Member, Thread, Agent, Role string
	Channel                                *channelActor `json:",omitempty"`
}

var conversationScheduleSuffix = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var telegramScheduleTopic = regexp.MustCompile(`^telegram:(-[0-9]+)(?::([1-9][0-9]*))?$`)

func scheduleGrantContext(id string) []byte { return []byte("cowork-conversation-schedule\x00" + id) }

func authorizeConversationSchedule(w http.ResponseWriter, r *http.Request, space *Workspace, member Account) {
	var input struct {
		conversationSchedule
		ThreadID string
	}
	if !decode(w, r, &input) {
		return
	}
	if !space.threadVisibleTo(input.ThreadID, member.ID) || space.threadHasRemovedAgent(input.ThreadID) ||
		telegramThread(space, input.ThreadID) || (slackLinked(space, input.ThreadID) && sharedSlackThread(space, input.ThreadID) == nil) {
		fail(w, 404, "Conversation or agent unavailable.")
		return
	}
	agent := space.threadAgent(input.ThreadID)
	issueScheduledActionGrant(w, r, scheduledActionGrant{
		conversationSchedule: input.conversationSchedule,
		Workspace:            space.ID, Member: member.ID, Thread: input.ThreadID, Agent: agent.ID, Role: agent.Role,
	})
}

func issueScheduledActionGrant(w http.ResponseWriter, r *http.Request, grant scheduledActionGrant) {
	prefix := "schedule_cowork-" + grant.Workspace + "-"
	if suffix, ok := strings.CutPrefix(grant.ID, prefix); !ok || !conversationScheduleSuffix.MatchString(suffix) {
		fail(w, 400, "Invalid schedule ID.")
		return
	}
	switch grant.Kind {
	case "message":
		grant.Text = strings.TrimSpace(grant.Text)
		if grant.Text == "" || utf8.RuneCountInString(grant.Text) > 4000 {
			fail(w, 400, "Enter a scheduled message of up to 4,000 characters.")
			return
		}
	case "task":
		grant.Title, grant.Brief = strings.TrimSpace(grant.Title), strings.TrimSpace(grant.Brief)
		if grant.Title == "" || len(grant.Title) > 120 || grant.Brief == "" || len(grant.Brief) > 6000 || len(grant.Repository) > 500 {
			fail(w, 400, "Enter a title and a task brief within the displayed limits.")
			return
		}
		if _, err := time.LoadLocation(grant.TimeZone); err != nil || grant.TimeZone == "" || grant.TimeZone == "Local" {
			fail(w, 400, "Choose a valid IANA time zone for the scheduled task.")
			return
		}
		if !validateTaskAssignment(r.Context(), w, grant.Role, grant.task()) {
			return
		}
	default:
		fail(w, 400, "Choose a scheduled message or task.")
		return
	}

	aead, err := agentConnectionCipher(true)
	if err != nil {
		fail(w, 500, "Could not secure the schedule authorization.")
		return
	}
	payload, err := json.Marshal(grant)
	if err != nil {
		fail(w, 500, "Could not prepare the schedule authorization.")
		return
	}
	token := aead.Seal(nil, nil, payload, scheduleGrantContext(grant.ID))
	jsonReply(w, 200, map[string]string{"token": base64.RawURLEncoding.EncodeToString(token)})
}

func (grant scheduledActionGrant) task() Task {
	return Task{Title: grant.Title, Brief: grant.Brief, Repository: grant.Repository, UI: grant.ChangesUI,
		ThreadID: grant.Thread, AgentID: grant.Agent, AgentRole: grant.Role, Status: "Scheduled", ScheduledTimeZone: grant.TimeZone}
}

func scheduledSlackAgent(space *Workspace, binding string) (workspaceAgent, bool) {
	if agent, ok := slackAgent(space, binding); ok {
		return agent, true
	}
	role := channelAgentRole(space, binding)
	if len(space.Agents) == 0 && roles[role] && !space.channelAgentRemoved(binding) {
		agent, _ := space.agent("")
		return agent, agent.Role == role
	}
	return workspaceAgent{}, false
}

func (grant scheduledActionGrant) target(d *database, space *Workspace) (Account, workspaceAgent, bool) {
	if grant.Channel == nil {
		account, member := driveMember(d, space.ID, grant.Member)
		agent := space.threadAgent(grant.Thread)
		valid := member && space.threadVisibleTo(grant.Thread, grant.Member) && !space.threadHasRemovedAgent(grant.Thread) &&
			!telegramThread(space, grant.Thread) && (!slackLinked(space, grant.Thread) || sharedSlackThread(space, grant.Thread) != nil)
		return account, agent, valid && agent.ID == grant.Agent && agent.Role == grant.Role
	}

	actor := *grant.Channel
	var agent workspaceAgent
	var active bool
	switch actor.Channel {
	case "slack":
		agent, active = scheduledSlackAgent(space, actor.Agent)
	case "telegram":
		agent, active = telegramAgent(space, actor.Agent)
		active = active && telegramInstallationMatches(d, space, actor.Agent, actor.Installation, actor.Conversation)
	}
	return actor.account(), agent, active && agent.ID == grant.Agent && agent.Role == grant.Role
}

//encore:api public raw method=POST path=/internal/schedule-fire
func FireConversationSchedule(w http.ResponseWriter, r *http.Request) {
	var input struct{ ID, RunID string }
	if !decode(w, r, &input) {
		return
	}
	fire, matches := strings.CutPrefix(input.RunID, "sched_"+input.ID+"_")
	occurrence, parseErr := strconv.ParseInt(fire, 10, 64)
	encoded, auth := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	sealed, decodeErr := base64.RawURLEncoding.DecodeString(encoded)
	if !matches || parseErr != nil || occurrence <= 0 || occurrence > time.Now().UnixMilli() ||
		!auth || decodeErr != nil || len(sealed) > 30_000 {
		fail(w, 403, "Schedule authorization required.")
		return
	}
	aead, err := agentConnectionCipher(false)
	if err != nil {
		fail(w, 500, "Could not open schedule authorization.")
		return
	}
	raw, openErr := aead.Open(nil, nil, sealed, scheduleGrantContext(input.ID))
	var grant scheduledActionGrant
	if openErr != nil || json.Unmarshal(raw, &grant) != nil || grant.ID != input.ID {
		fail(w, 403, "Invalid schedule authorization.")
		return
	}

	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		fail(w, 500, "Could not load workspace.")
		return
	}
	space := d.Workspaces[grant.Workspace]
	if space == nil {
		fail(w, 410, "Workspace unavailable.")
		return
	}
	author, agent, active := grant.target(d, space)
	if !active {
		fail(w, 410, "Conversation or agent unavailable.")
		return
	}
	if space.ScheduleFires[grant.ID] >= occurrence {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if space.ScheduleFires == nil {
		space.ScheduleFires = make(map[string]int64)
	}

	var outbound any
	now := time.Now().UTC()
	if grant.Kind == "task" {
		task := grant.task()
		if threadMessages(space, task.ThreadID) == nil {
			fail(w, 410, "Conversation unavailable.")
			return
		}
		digest := sha256.Sum256([]byte(input.RunID))
		due := time.UnixMilli(occurrence).UTC()
		task.ID, task.Author, task.MemoryMemberID, task.ScheduledFor = hex.EncodeToString(digest[:24]), author.Name, author.ID, &due
		task.PrivateMemberID = space.privateThreadOwner(task.ThreadID)
		if task.PrivateMemberID != "" && task.PrivateMemberID != author.ID {
			fail(w, 403, "Private conversation unavailable.")
			return
		}
		space.Tasks = append(space.Tasks, task)
	} else {
		if grant.Channel != nil {
			actor := *grant.Channel
			if actor.Channel == "telegram" {
				topic := telegramScheduleTopic.FindStringSubmatch(actor.Topic)
				botKey := telegramBotKey(space.ID, actor.Agent)
				if topic == nil || topic[1] != actor.Conversation {
					fail(w, 410, "Telegram conversation unavailable.")
					return
				}
				token, err := openTelegramToken(botKey, d.TelegramBots[botKey])
				if err != nil {
					fail(w, 500, "Could not unlock the Telegram token.")
					return
				}
				outbound = map[string]any{"Text": grant.Text, "Telegram": map[string]string{
					"Token": token, "ChatID": topic[1], "TopicID": topic[2],
				}}
			} else {
				outbound = map[string]any{"Text": grant.Text, "Actor": actor}
			}
		}
		if grant.Channel == nil || (grant.Channel.Channel == "telegram" && grant.Thread != "") {
			messages := threadMessages(space, grant.Thread)
			if messages == nil {
				fail(w, 410, "Conversation unavailable.")
				return
			}
			message := Message{ID: key(), Text: grant.Text, Author: agent.Name, At: now, Agent: true, Origin: "agent"}
			if thread := sharedSlackThread(space, grant.Thread); thread != nil && thread.Slack.SharedState == slackLinkActive {
				message.SlackDelivery = "pending"
				trackSharedDeliveryQueued(d, space, thread, &message)
			}
			*messages = append(*messages, message)
		}
	}

	// A workflow replay must not enqueue work or deliver another copy of the same occurrence.
	space.ScheduleFires[grant.ID] = occurrence
	if !saveTaskChange(w, d, "Could not save scheduled action.") {
		return
	}
	if outbound == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	jsonReply(w, 200, outbound)
}
