package cowork

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Account struct {
	ID, Name, Email, Salt, Password, Workspace string
	ClerkID                                    string `json:",omitempty"`
	WorkspaceAdmin                             bool   `json:",omitempty"`
	SessionMFA                                 bool   `json:"-"`
}
type Message struct {
	Author, Text         string
	At                   time.Time
	Agent                bool       `json:",omitempty"`
	SenderID             string     `json:",omitempty"`
	TelegramMessage      string     `json:",omitempty"`
	SlackMessage         string     `json:",omitempty"`
	ApprovalIDs          []string   `json:",omitempty"`
	ID                   string     `json:",omitempty"`
	Origin               string     `json:",omitempty"`
	ClientMessageID      string     `json:",omitempty"`
	ReplyTo              string     `json:",omitempty"`
	TurnState            string     `json:",omitempty"`
	TurnStarted          *time.Time `json:",omitempty"`
	TimeZone             string     `json:",omitempty"`
	SlackDelivery        string     `json:",omitempty"`
	DeliveryBindingID    string     `json:",omitempty"`
	DeliveryStarted      *time.Time `json:",omitempty"`
	DeliveryNext         *time.Time `json:",omitempty"`
	DeliveryCheckStarted *time.Time `json:",omitempty"`
	DeliveryAttempts     int        `json:",omitempty"`
	DeliveryRetrySafe    bool       `json:",omitempty"`
	DeliveryChecks       int        `json:",omitempty"`
	Sequence             int        `json:",omitempty"`
}
type Artifact struct{ Name, URL string }
type TaskNote struct {
	Author, Text string
	At           time.Time
}
type Thread struct {
	ID, Title, Author string
	CreatedAt         time.Time
	Messages          []Message
	AgentID           string       `json:",omitempty"`
	TelegramTopic     string       `json:",omitempty"`
	PrivateMemberID   string       `json:",omitempty"`
	Slack             *slackThread `json:",omitempty"`
}
type Task struct {
	ID, Title, Brief, Repository, Author, Status, Error string
	ThreadID                                            string `json:",omitempty"`
	AgentID                                             string `json:",omitempty"`
	AgentRole                                           string `json:",omitempty"`
	AssigneeMemberID                                    string `json:",omitempty"`
	MemoryMemberID                                      string `json:",omitempty"`
	PrivateMemberID                                     string `json:",omitempty"`
	GmailConnectionID                                   string `json:",omitempty"`
	UI                                                  bool
	Background                                          bool `json:",omitempty"`
	RunMayWrite                                         bool `json:",omitempty"`
	Steps                                               []string
	Artifacts                                           []Artifact
	Notes                                               []TaskNote  `json:",omitempty"`
	QueuedAt                                            *time.Time  `json:",omitempty"`
	RetryAfter                                          *time.Time  `json:",omitempty"`
	ScheduledFor                                        *time.Time  `json:",omitempty"`
	ScheduledStarted                                    *time.Time  `json:",omitempty"`
	WorkflowStarted                                     *time.Time  `json:",omitempty"`
	ScheduledTimeZone                                   string      `json:",omitempty"`
	Recurrence                                          string      `json:",omitempty"`
	RecurrenceStart                                     *time.Time  `json:",omitempty"`
	RunRecurrence                                       string      `json:",omitempty"`
	Result                                              string      `json:",omitempty"`
	Review                                              *taskReview `json:",omitempty"`
}
type Reminder struct {
	ID, Text, Author string
	Due              time.Time
	Done             bool
	PrivateMemberID  string `json:",omitempty"`
}
type ThreadInvite struct {
	ID, ThreadID, From, RecipientID string
}
type memberInfo struct{ ID, Name, Email, Role string }
type Workspace struct {
	ID, Role, Owner, Invite string
	TeamInvitations         map[string]teamInvitation `json:",omitempty"`
	Messages                []Message
	Invitations             []ThreadInvite `json:",omitempty"`
	Threads                 []Thread       `json:",omitempty"`
	Tasks                   []Task
	Reminders               []Reminder
	Channels                map[string]string
	AgentConnectionEnabled  bool                               `json:",omitempty"`
	Agents                  []workspaceAgent                   `json:",omitempty"`
	AgentMemories           map[string]map[string]agentMemory  `json:",omitempty"`
	RemovedAgentRoles       map[string]bool                    `json:",omitempty"`
	OnboardingStep          string                             `json:",omitempty"`
	ActionApprovals         []actionApproval                   `json:",omitempty"`
	ChannelApprovals        []channelApproval                  `json:",omitempty"`
	ToolGrants              map[string][]toolGrant             `json:",omitempty"`
	ScheduleFires           map[string]int64                   `json:",omitempty"`
	SocialConnections       []socialConnection                 `json:",omitempty"`
	SocialConnectionIntents map[string]socialConnectionIntent  `json:",omitempty"`
	SlackLinkIntents        map[string]slackLinkIntent         `json:",omitempty"`
	SafetyIncidents         map[string]safetyIncident          `json:",omitempty"`
	SlackInstallations      map[string]slackInstallationRecord `json:",omitempty"`
	SlackIdentities         map[string]slackIdentityRecord     `json:",omitempty"`
}

var roles = map[string]bool{"Developer": true, "Product Manager": true, "Sales Lead": true, "Social Media": true}
var mutex sync.Mutex

func key() string { var b [24]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func digest(password, salt string) string {
	value, _ := pbkdf2.Key(sha256.New, password, []byte(salt), 600000, 32)
	return hex.EncodeToString(value)
}
func jsonReply(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, code int, message string) {
	jsonReply(w, code, map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, value any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(value); err != nil {
		fail(w, 400, "Invalid request.")
		return false
	}
	return true
}
func session(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: "cowork_session", Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge, Secure: os.Getenv("COWORK_SECURE_COOKIE") == "1"})
}
func tokenFor(r *http.Request) string {
	cookie, err := r.Cookie("cowork_session")
	if err != nil {
		return ""
	}
	return cookie.Value
}
func view(w http.ResponseWriter, d *database, a Account) {
	space := *d.Workspaces[a.Workspace]
	approvals := approvalViews(space.ActionApprovals, a.ID, time.Now())
	space.ActionApprovals = nil
	space.ChannelApprovals = nil
	space.ToolGrants = nil
	space.ScheduleFires = nil
	space.SocialConnections = nil
	space.SocialConnectionIntents = nil
	space.SlackLinkIntents = nil
	space.SafetyIncidents = nil
	space.SlackInstallations = nil
	space.SlackIdentities = nil
	threads := make([]Thread, 0, len(space.Threads))
	for _, thread := range space.Threads {
		if !space.threadVisibleTo(thread.ID, a.ID) {
			continue
		}
		if thread.Slack != nil {
			binding := *thread.Slack
			binding.PrivateSlackUser = ""
			thread.Slack = &binding
		}
		threads = append(threads, thread)
	}
	space.Threads = threads
	reminders := make([]Reminder, 0, len(space.Reminders))
	for _, reminder := range space.Reminders {
		if reminder.PrivateMemberID == "" || reminder.PrivateMemberID == a.ID {
			reminders = append(reminders, reminder)
		}
	}
	space.Reminders = reminders
	if space.Tasks != nil {
		tasks := make([]Task, 0, len(space.Tasks))
		for _, task := range space.Tasks {
			if task.visibleTo(a.ID) {
				tasks = append(tasks, task)
			}
		}
		space.Tasks = tasks
	}
	agentMemories := space.AgentMemories[a.ID]
	space.AgentMemories = nil
	members := []string{}
	directory := []memberInfo{}
	invitations := []ThreadInvite{}
	for _, invite := range space.Invitations {
		if invite.RecipientID == a.ID && space.threadVisibleTo(invite.ThreadID, a.ID) {
			invitations = append(invitations, invite)
		}
	}
	space.Invitations = nil
	space.TeamInvitations = nil
	space.RemovedAgentRoles = nil
	for _, member := range d.Accounts {
		if member.Workspace == space.ID {
			members = append(members, member.Name)
			directory = append(directory, memberInfo{member.ID, member.Name, member.Email, space.memberRole(member)})
		}
	}
	sort.Slice(directory, func(i, j int) bool { return directory[i].Email < directory[j].Email })
	sort.Strings(members)
	isOwner := space.Owner == a.ID
	admin := space.canManage(a)
	var invites []teamInvitationView
	if admin {
		invites = teamInvitations(d.Workspaces[a.Workspace], time.Now())
	}
	if !isOwner {
		space.Invite = ""
	}
	defaultAgent, _ := space.agent("")
	jsonReply(w, 200, map[string]any{"name": a.Name, "admin": admin, "workspace": space, "defaultAgentId": defaultAgent.ID, "members": members, "directory": directory, "viewerId": a.ID, "threadInvitations": invitations, "teamInvites": invites, "agentMemories": agentMemories, "actionApprovals": approvals, "gitTokenStatus": gitTokenStatus(d.GitTokens[space.ID]), "telegramBot": d.TelegramBots[space.ID].Username, "telegramAgents": telegramAgentSettings(d, space.ID), "agentConnectionHasKey": admin && d.AgentConnectionKeys[space.ID] != "", "managedConnections": clerkEnabled() && os.Getenv("AGENT_CONNECTIONS_ENABLED") == "1"})
}

type credentials struct{ Name, Email, Password, Role, Invite string }

func authenticate(w http.ResponseWriter, r *http.Request, d *database, action string) {
	var input credentials
	if !decode(w, r, &input) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(input.Email))
	account, exists := d.Accounts[email]
	var inviter string
	if action == "signup" {
		input.Name = strings.TrimSpace(input.Name)
		if exists || !strings.Contains(email, "@") || len(email) > 254 || len(input.Name) < 1 || len(input.Name) > 80 || len(input.Password) < 8 || len(input.Password) > 128 {
			fail(w, 400, "Enter a new email, a name, and a password of 8–128 characters.")
			return
		}
		account = Account{ID: key(), Name: input.Name, Email: email, Salt: key()}
		account.Password = digest(input.Password, account.Salt)
		if input.Invite != "" {
			var joined bool
			if joined, inviter = joinInvitedWorkspace(d, &account, input.Invite, time.Now()); !joined {
				fail(w, 400, invalidTeamInvitation)
				return
			}
		} else {
			if !roles[input.Role] {
				fail(w, 400, "Choose an agent role.")
				return
			}
			account.Workspace = key()
			d.Workspaces[account.Workspace] = &Workspace{ID: account.Workspace, Role: input.Role, Owner: account.ID, Channels: map[string]string{}}
		}
		d.Accounts[email] = account
		trackSignup(d, account, input.Invite != "", "password")
	} else if len(input.Password) > 128 || !exists || subtle.ConstantTimeCompare([]byte(account.Password), []byte(digest(input.Password, account.Salt))) != 1 {
		fail(w, 401, "Email or password is incorrect.")
		return
	}
	token := key()
	delete(d.Sessions, tokenFor(r))
	d.Sessions[token] = email
	if err := save(d); err != nil {
		fail(w, 500, "Could not save the account.")
		return
	}
	session(w, token, 0)
	setTeamJoinNotification(w, inviter)
	view(w, d, account)
}

type workerRequest struct {
	TelemetryRunID, TelemetryAgentID, TelemetryChannel string               `json:",omitempty"`
	TelemetryStarted                                   *time.Time           `json:",omitempty"`
	Approval                                           *approvalAction      `json:",omitempty"`
	Resume                                             *toolApprovalResume  `json:",omitempty"`
	ToolGrants                                         []toolGrant          `json:",omitempty"`
	ChannelActor                                       *channelActor        `json:",omitempty"`
	GitTokens                                          map[string]string    `json:",omitempty"`
	Guest                                              bool                 `json:",omitempty"`
	AgentConnectionWorkspace                           string               `json:",omitempty"`
	AgentConnectionKey                                 string               `json:",omitempty"`
	AgentConnectionIDs                                 *[]string            `json:",omitempty"`
	AgentConnectionPaused                              bool                 `json:",omitempty"`
	SocialGrant                                        string               `json:",omitempty"`
	PrivateConversation                                bool                 `json:",omitempty"`
	SharedConversation                                 bool                 `json:",omitempty"`
	SlackDelivery                                      *sharedSlackDelivery `json:",omitempty"`
	ScheduleSession                                    string               `json:",omitempty"`
	CanScheduleGmailDigest                             bool                 `json:",omitempty"`
	GmailDigestBlocker                                 string               `json:",omitempty"`
	UseWorkspaceMemory                                 bool                 `json:",omitempty"`
	DriveGrant                                         string               `json:",omitempty"`
	WorkspaceID                                        string               `json:",omitempty"`
	ThreadID                                           string               `json:",omitempty"`
	Task                                               Task
	Role                                               string
	AgentName                                          string   `json:",omitempty"`
	AgentMemory                                        []string `json:",omitempty"`
	TimeZone                                           string
	Messages                                           []Message
}
type workerResponse struct {
	Telemetry            *workerTelemetry `json:",omitempty"`
	ApprovalRequests     []approvalAction
	ApprovalCard         *channelApprovalCard
	IssueNumber          int
	Reply                string
	Note                 string
	AgentMemory          *[]string
	Steps                []string
	Artifacts            []Artifact
	Error                string
	ScopeAllowed         bool
	ScopeUnavailable     bool
	DeliveryStatus       string
	SlackMessageID       string
	DeliveryRetrySeconds int
	DeliveryMatches      int
}

var workerClient = &http.Client{Timeout: 90 * time.Second}
var errWorkerResponse = errors.New("agent request failed")

func worker(ctx context.Context, path string, input workerRequest, session string) (workerResponse, error) {
	var output workerResponse
	body, err := json.Marshal(input)
	if err != nil {
		return output, err
	}
	request, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:4401/"+path, bytes.NewReader(body))
	if err != nil {
		return output, err
	}
	request.Header.Set("Content-Type", "application/json")
	client := workerClient
	switch path {
	case "task":
		// The dispatcher bounds the request by the run lease.
		taskClient := *workerClient
		taskClient.Timeout = 0
		client = &taskClient
	case "chat", "approval":
		request.Header.Set("X-Cowork-Session", session)
		if path == "chat" {
			client = &http.Client{Timeout: 180 * time.Second}
		} else if input.Resume != nil {
			approvalClient := *workerClient
			approvalClient.Timeout = 180 * time.Second
			client = &approvalClient
		}
	}
	res, err := client.Do(request)
	if err != nil {
		return output, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return output, errWorkerResponse
	}
	return output, json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&output)
}

//encore:api public raw method=GET,POST path=/api/*route
func API(w http.ResponseWriter, r *http.Request) {
	route := strings.TrimPrefix(r.URL.Path, "/api/")
	if r.Method != "GET" && (r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")) {
		fail(w, 405, "Use GET or a JSON POST.")
		return
	}
	if r.Method == "GET" && route == "health" {
		ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer cancel()
		if err := storage.ready(ctx); err != nil {
			fail(w, 503, "Workspace database unavailable.")
			return
		}
		jsonReply(w, 200, map[string]string{"status": "ok"})
		return
	}
	var subject, clerkSessionID string
	var sessionMFA bool
	var profile clerkProfile
	if clerkEnabled() && route != "schedule/authorize" && !strings.HasPrefix(route, "guest/") {
		if route == "signup" || route == "login" || route == "logout" {
			fail(w, http.StatusGone, "Use Clerk to sign in or out.")
			return
		}
		var status int
		subject, clerkSessionID, sessionMFA, status = clerkSession(w, r)
		if status == http.StatusServiceUnavailable {
			fail(w, status, "Cowork couldn’t check your session. Try again shortly.")
			return
		}
		if route == "security/revoke-other-sessions" {
			revokeOtherSessions(w, r, subject, clerkSessionID)
			return
		}
		if route == "onboarding" {
			if subject == "" {
				fail(w, http.StatusUnauthorized, "Sign in to continue.")
				return
			}
			var err error
			profile, err = profileForClerk(r.Context(), subject)
			if err != nil {
				fail(w, http.StatusForbidden, "Could not load your Clerk account. Make sure your primary email is verified and try again.")
				return
			}
		}
	}
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		fail(w, 500, "Could not load workspace.")
		return
	}
	if r.Method == "POST" && (route == "signup" || route == "login") {
		authenticate(w, r, d, route)
		return
	}
	if strings.HasPrefix(route, "guest/") {
		guestSession(w, r, d, route)
		return
	}
	if route == "schedule/authorize" {
		account, ok := workerAccount(r, d, route)
		if !ok || d.Workspaces[account.Workspace] == nil {
			fail(w, 403, "A signed-in agent turn is required to schedule an action.")
			return
		}
		authorizeConversationSchedule(w, r, d.Workspaces[account.Workspace], account)
		return
	}
	account, ok := d.Accounts[d.Sessions[tokenFor(r)]]
	if clerkEnabled() {
		if route == "onboarding" {
			onboardingAPI(w, r, d, profile)
			return
		}
		account, ok = accountForClerk(d, subject)
		account.SessionMFA = sessionMFA
		if !ok && subject == "" {
			account, ok = workerAccount(r, d, route)
		}
		if !ok && subject != "" && route == "workspace" {
			fail(w, http.StatusPreconditionRequired, "Finish setting up your workspace.")
			return
		}
	}
	if !ok && !clerkEnabled() {
		account, ok = workerAccount(r, d, route)
	}
	if !ok {
		fail(w, 401, "Sign in to continue.")
		return
	}
	space := d.Workspaces[account.Workspace]
	if action, ok := strings.CutPrefix(route, "social/"); ok {
		socialAPI(w, r, d, account, space, action)
		return
	}
	if route == "thread/slack/share" {
		shareSlackThread(w, r, d, account, space)
		return
	}
	if route == "thread/slack/reconcile" {
		reconcileSlackThread(w, r, d, account, space)
		return
	}
	if route == "thread/slack/link-code" {
		createSlackLinkCode(w, r, d, account, space)
		return
	}
	switch route {
	case "team/invite", "team/invite/revoke", "team/invite/sent", "team/role":
		teamAPI(w, r, d, account, space, route)
		return
	}
	if action, ok := strings.CutPrefix(route, "drive/"); ok {
		mutex.Unlock()
		defer mutex.Lock()
		driveBrowser(w, r, space, account, action)
		return
	}
	if r.Method == "GET" {
		if route == "telegram" {
			viewTelegramConnection(w, d, account, space, r.URL.Query().Get("agent"))
			return
		}
		if route == "slack-context" {
			type slackAgentSummary struct{ ID, Role, Name string }
			agents := make([]slackAgentSummary, 0, len(space.Agents))
			for _, agent := range space.Agents {
				if agent.ID != "" {
					agents = append(agents, slackAgentSummary{agent.ID, agent.Role, agent.Name})
				}
			}
			jsonReply(w, 200, map[string]any{"id": space.ID, "role": space.Role, "owner": space.canManage(account) && adminMFASatisfied(account.SessionMFA), "agents": agents})
			return
		}
		if route == "chat-session" {
			jsonReply(w, 200, map[string]string{"id": account.ID, "name": account.Name})
			return
		}
		if route == "workspace" {
			view(w, d, account)
			return
		}
		serveArtifact(w, r, space, account, route)
		return
	}
	if route == "logout" {
		delete(d.Sessions, tokenFor(r))
		if save(d) != nil {
			fail(w, 500, "Could not sign out.")
			return
		}
		session(w, "", -1)
		jsonReply(w, 200, map[string]bool{"ok": true})
		return
	}
	if route == "task/schedule" {
		scheduleTask(w, r, d, account, space)
		return
	}
	if route == "task/schedule/update" {
		updateSchedule(w, r, d, account, space)
		return
	}
	if route == "task/update" {
		updateBoardTask(w, r, d, account, space)
		return
	}
	if route == "task/review" {
		reviewTask(w, r, d, account, space)
		return
	}
	if route == "approval/decide" {
		decideApproval(w, r, d, account, space)
		return
	}
	if route == "task/find" {
		findBoardTasks(w, r, space, account.ID)
		return
	}
	if route == "task" {
		createBoardTask(w, r, d, account, space, "")
		return
	}
	if route == "chat" {
		runAgent(w, r, d, account, space)
		return
	}
	if route == "agent-connection" {
		updateAgentConnection(w, r, d, account, space)
		return
	}
	if route == "agent/add" {
		addWorkspaceAgent(w, r, d, account, space)
		return
	}
	if route == "agent/update" {
		updateWorkspaceAgent(w, r, d, account, space)
		return
	}
	if route == "agent/memory" {
		updateAgentMemory(w, r, d, account, space)
		return
	}
	if route == "agent/remove" {
		removeWorkspaceAgent(w, r, d, account, space)
		return
	}
	if route == "agent-grants" {
		updateAgentGrants(w, r, d, account, space)
		return
	}
	if route == "telegram" {
		updateTelegramBot(w, r, d, account, space)
		return
	}
	if route == "git-token" {
		updateGitToken(w, r, d, account, space)
		return
	}
	var input struct {
		Text, ID, Channel, Destination, ThreadID, MemberID, Email, AgentID string
		Due                                                                time.Time
		Private                                                            bool
	}
	if !decode(w, r, &input) {
		return
	}
	switch route {
	case "thread/invite/email/revoke":
		revokeGuestInvite(w, d, account, input.Text)
		return
	case "thread/invite/email":
		makeGuestInvite(w, d, space, account.ID, input.ThreadID, input.Email)
		return
	case "thread/invite":
		if !space.threadVisibleTo(input.ThreadID, account.ID) || space.privateThreadOwner(input.ThreadID) != "" {
			fail(w, 404, "Conversation not found.")
			return
		}
		found := false
		for _, member := range d.Accounts {
			if member.ID == input.MemberID && member.ID != account.ID && member.Workspace == space.ID {
				found = true
				break
			}
		}
		if !found {
			fail(w, 404, "Choose a teammate from this workspace.")
			return
		}
		for _, invite := range space.Invitations {
			if invite.ThreadID == input.ThreadID && invite.RecipientID == input.MemberID {
				view(w, d, account)
				return
			}
		}
		space.Invitations = append(space.Invitations, ThreadInvite{key(), input.ThreadID, account.Name, input.MemberID})
	case "thread/invite/accept":
		found := false
		for i, invite := range space.Invitations {
			if invite.ID == input.ID && invite.RecipientID == account.ID {
				space.Invitations = append(space.Invitations[:i], space.Invitations[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			fail(w, 404, "Invitation not found.")
			return
		}
	case "thread":
		title := strings.TrimSpace(input.Text)
		if utf8.RuneCountInString(title) > 200 {
			fail(w, 400, "Use a conversation title of up to 200 characters.")
			return
		}
		agent, ok := space.agent(input.AgentID)
		if !ok {
			fail(w, 400, "Choose an agent enabled in this workspace.")
			return
		}
		if title == "" {
			title = "Chat with " + agent.Name
		}
		thread := Thread{ID: key(), Title: title, Author: account.Name, CreatedAt: time.Now(), AgentID: agent.ID}
		if input.Private {
			thread.PrivateMemberID = account.ID
		}
		space.Threads = append(space.Threads, thread)
		d.trackUser("conversation_created", thread.ID, space, account, agent.ID, thread.ID, "web", thread.ID,
			map[string]any{"audience_type": conversationAudience(&thread), "origin_channel": "web", "creation_type": "new"})
	case "reminder":
		if strings.TrimSpace(input.Text) == "" || input.Due.IsZero() {
			fail(w, 400, "Enter a reminder and a due time.")
			return
		}
		if !space.threadVisibleTo(input.ThreadID, account.ID) {
			fail(w, 404, "Conversation not found.")
			return
		}
		reminder := appendReminder(space, input.Text, account.Name, input.Due)
		if owner := space.privateThreadOwner(input.ThreadID); owner != "" {
			space.Reminders[len(space.Reminders)-1].PrivateMemberID = owner
		}
		w.Header().Set("X-Cowork-Record-Id", reminder.ID)
	case "reminder/done":
		found := false
		for i := range space.Reminders {
			if space.Reminders[i].ID == input.ID && (space.Reminders[i].PrivateMemberID == "" || space.Reminders[i].PrivateMemberID == account.ID) {
				space.Reminders[i].Done = true
				found = true
				break
			}
		}
		if !found {
			fail(w, 404, "Reminder not found.")
			return
		}
	case "integration":
		if !requireWorkspaceAdmin(w, space, account) {
			return
		}
		if input.Channel != "Slack" && input.Channel != "WhatsApp" {
			fail(w, 400, "Unknown messaging channel.")
			return
		}
		destination := strings.TrimSpace(input.Destination)
		if space.Channels == nil {
			space.Channels = make(map[string]string)
		}
		space.Channels[input.Channel] = destination
	default:
		fail(w, 404, "Unknown endpoint.")
		return
	}
	if save(d) != nil {
		fail(w, 500, "Could not save changes.")
		return
	}
	view(w, d, account)
}

func appendReminder(space *Workspace, text, author string, due time.Time) Reminder {
	reminder := Reminder{ID: key(), Text: strings.TrimSpace(text), Author: author, Due: due}
	space.Reminders = append(space.Reminders, reminder)
	return reminder
}

// Empty IDs preserve the original shared workspace conversation.
func threadMessages(space *Workspace, id string) *[]Message {
	if id == "" {
		return &space.Messages
	}
	for i := range space.Threads {
		if space.Threads[i].ID == id {
			return &space.Threads[i].Messages
		}
	}
	return nil
}

func runAgent(w http.ResponseWriter, r *http.Request, d *database, a Account, space *Workspace) {
	var input struct {
		Text, TimeZone, ThreadID, MessageID string
	}
	if !decode(w, r, &input) {
		return
	}
	messages := threadMessages(space, input.ThreadID)
	if messages == nil || !space.threadVisibleTo(input.ThreadID, a.ID) {
		fail(w, 404, "Conversation not found.")
		return
	}
	if space.threadHasRemovedAgent(input.ThreadID) {
		fail(w, http.StatusConflict, "The agent for this conversation was removed. Start a new conversation to continue.")
		return
	}
	if thread := sharedSlackThread(space, input.ThreadID); thread != nil {
		acceptWebSharedTurn(w, r, d, space, a, thread, input.Text, input.TimeZone, input.MessageID)
		return
	}
	if telegramThread(space, input.ThreadID) || slackLinked(space, input.ThreadID) {
		fail(w, 403, "Reply to this conversation in its messaging channel.")
		return
	}
	input.Text = strings.TrimSpace(input.Text)
	if input.Text == "" || len(input.Text) > 4000 {
		fail(w, 400, "Enter a message of up to 4,000 characters.")
		return
	}
	location, err := time.LoadLocation(input.TimeZone)
	if err != nil || input.TimeZone == "Local" {
		location = time.UTC
	}
	agent := space.threadAgent(input.ThreadID)
	request, memoryRevision, err := prepareWebTurn(d, space, a, agent, input.ThreadID, location.String())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	now := time.Now()
	message := Message{ID: key(), Author: a.Name, Text: input.Text, At: now, SenderID: a.ID,
		Origin: "web", ClientMessageID: input.MessageID, Sequence: nextMessageSequence(*messages), TurnState: "running", TurnStarted: &now}
	if len(input.MessageID) > 128 {
		fail(w, 400, "Invalid message ID.")
		return
	}
	thread := namedThread(space, input.ThreadID)
	for _, existing := range *messages {
		if input.MessageID != "" && existing.Origin == "web" && existing.ClientMessageID == input.MessageID && existing.SenderID == a.ID {
			if thread != nil {
				trackSharedAcceptance(d, space, thread, a, existing.ID, "web", false)
				if saveTracking(d) != nil {
					fail(w, 500, "Could not record message replay.")
					return
				}
			}
			view(w, d, a)
			return
		}
	}
	*messages = append(*messages, message)
	if thread != nil {
		trackSharedAcceptance(d, space, thread, a, message.ID, "web", true)
		trackSharedTurnClaimed(d, space, thread, &message)
	}
	startTrackedRun(d, space, &request, agent, message.ID, "chat", "web", now)
	request.SocialGrant = correlateSocialGrant(request.SocialGrant, message.ID)
	request.Messages = (*messages)[max(0, len(*messages)-24):]

	if !saveTaskChange(w, d, "Could not save request.") {
		return
	}
	mutex.Unlock()
	session := tokenFor(r)
	if clerkEnabled() {
		session = newWorkerSession(a.ID)
	}
	result, err := worker(r.Context(), "chat", request, session)
	mutex.Lock()
	latest, loadErr := load()
	if loadErr != nil {
		fail(w, 500, "Could not reload workspace.")
		return
	}
	space = latest.Workspaces[a.Workspace]
	if space == nil {
		fail(w, 404, "Workspace not found.")
		return
	}
	currentMessages := threadMessages(space, input.ThreadID)
	if currentMessages == nil || !space.threadVisibleTo(input.ThreadID, a.ID) {
		fail(w, 404, "Conversation not found.")
		return
	}
	guestChanged := request.UseWorkspaceMemory && hasActiveGuestGrant(latest, space.ID, input.ThreadID)
	status, code, replyID := "succeeded", "", ""
	if guestChanged {
		status, code = "blocked", "authorization_changed"
	} else if err != nil || result.Error != "" {
		status, code = "failed", "worker_failed"
	}
	if err == nil && !guestChanged {
		before := len(*currentMessages)
		if !recordWebReply(latest, space, a, agent, request, memoryRevision, result) {
			fail(w, 404, "Conversation not found.")
			return
		}
		if len(*currentMessages) > before {
			reply := &(*currentMessages)[len(*currentMessages)-1]
			reply.ID, reply.Origin, reply.ReplyTo = key(), "agent", message.ID
			replyID = reply.ID
		}
	}
	for i := range *currentMessages {
		inbound := &(*currentMessages)[i]
		if inbound.ID != message.ID {
			continue
		}
		inbound.TurnState = "complete"
		if status != "succeeded" {
			inbound.TurnState = "failed"
		}
		if thread := namedThread(space, input.ThreadID); thread != nil {
			trackSharedTurnFinished(latest, space, thread, inbound, status, replyID, code)
		}
		break
	}
	finishTrackedRun(latest, space, request, result, status, code)
	if save(latest) != nil {
		fail(w, 500, "Could not save result.")
		return
	}
	if guestChanged {
		fail(w, 409, "Message saved. Guest access changed while the agent was replying.")
		return
	}
	if err != nil {
		fail(w, 502, "Message saved. The agent service was unavailable.")
		return
	}
	view(w, latest, a)
}

func fetchTaskArtifact(ctx context.Context, route string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:4401/"+route, nil)
	if err != nil {
		return nil, err
	}
	client := *workerClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(request)
}

func serveArtifact(w http.ResponseWriter, r *http.Request, space *Workspace, account Account, route string) {
	if !strings.HasPrefix(route, "artifact/") {
		fail(w, 404, "Unknown endpoint.")
		return
	}
	for _, task := range space.Tasks {
		if !task.visibleTo(account.ID) {
			continue
		}
		for _, artifact := range task.Artifacts {
			if artifact.URL != r.URL.Path {
				continue
			}
			// Restoring a live sandbox can take time, so let other workspace requests proceed.
			mutex.Unlock()
			defer mutex.Lock()
			res, err := fetchTaskArtifact(r.Context(), route)
			if err != nil {
				fail(w, 502, "Artifact service unavailable.")
				return
			}
			defer res.Body.Close()
			if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusTemporaryRedirect {
				db, err := storage.connect(r.Context())
				if err == nil {
					actor := driveActor{Account: account, Source: "member"}
					err = logDrive(r.Context(), db, actor, "open", task.ID+":"+path.Base(route), artifact.Name, task.PrivateMemberID)
				}
				if err != nil {
					driveError(w, err)
					return
				}
			}
			for _, header := range []string{"Content-Type", "Content-Security-Policy", "Content-Disposition"} {
				if value := res.Header.Get(header); value != "" {
					w.Header().Set(header, value)
				}
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "private, no-store")
			if res.StatusCode == http.StatusTemporaryRedirect {
				w.Header().Set("Location", res.Header.Get("Location"))
				w.Header().Set("Referrer-Policy", "no-referrer")
			}
			w.WriteHeader(res.StatusCode)
			io.Copy(w, res.Body)
			return
		}
	}
	fail(w, 404, "Artifact not found.")
}
