package cowork

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type socialResource struct {
	ID, RemoteID, Label string
	AgentID             string `json:",omitempty"`
	Unavailable         bool   `json:",omitempty"`
	PostsVerified       bool   `json:",omitempty"`
	AccountVerified     bool   `json:",omitempty"`
}

type socialConnection struct {
	ID, Platform, RemoteConnectionID, AuthConfigID, ConnectedBy string
	AttemptID                                                   string `json:",omitempty"`
	Status, Error                                               string
	Resources                                                   []socialResource
	CreatedAt                                                   time.Time
}

type socialConnectionIntent struct {
	ID, Platform, Actor, AuthConfigID, RemoteConnectionID string
	Expires                                               time.Time
}

type socialResourceView struct {
	ID, Label, AgentID             string
	Unavailable                    bool
	PostsVerified, AccountVerified bool
}

type socialConnectionView struct {
	ID, Platform, Status, Error string
	Resources                   []socialResourceView
}

func socialConnectionViews(space *Workspace) []socialConnectionView {
	result := make([]socialConnectionView, 0, len(space.SocialConnections))
	for _, connection := range space.SocialConnections {
		row := socialConnectionView{ID: connection.ID, Platform: connection.Platform, Status: connection.Status, Error: connection.Error, Resources: []socialResourceView{}}
		for _, resource := range connection.Resources {
			row.Resources = append(row.Resources, socialResourceView{resource.ID, resource.Label, resource.AgentID, resource.Unavailable, resource.PostsVerified, resource.AccountVerified})
		}
		result = append(result, row)
	}
	return result
}

func mergeSocialResources(previous, found []socialResource) []socialResource {
	for i := range found {
		for _, old := range previous {
			if old.RemoteID == found[i].RemoteID {
				found[i].ID, found[i].AgentID = old.ID, old.AgentID
				found[i].PostsVerified, found[i].AccountVerified = old.PostsVerified, old.AccountVerified
				break
			}
		}
	}
	// Failed rediscovery cannot leave an old grant usable.
	for _, old := range previous {
		seen := false
		for _, resource := range found {
			if old.RemoteID == resource.RemoteID {
				seen = true
				break
			}
		}
		if !seen {
			old.Unavailable = true
			found = append(found, old)
		}
	}
	return found
}

func socialConnectionByID(space *Workspace, id string) *socialConnection {
	for i := range space.SocialConnections {
		if space.SocialConnections[i].ID == id {
			return &space.SocialConnections[i]
		}
	}
	return nil
}

func socialResourceByID(space *Workspace, id string) (*socialConnection, *socialResource) {
	for i := range space.SocialConnections {
		connection := &space.SocialConnections[i]
		for j := range connection.Resources {
			if connection.Resources[j].ID == id {
				return connection, &connection.Resources[j]
			}
		}
	}
	return nil, nil
}

func socialProviderConfigured(client composioClient, platform string) bool {
	return client.key != "" && socialAuthConfig(platform) != ""
}

func socialSettings(w http.ResponseWriter, r *http.Request, space *Workspace, account Account) {
	client := configuredComposio()
	providers := map[string]bool{}
	for _, platform := range socialPlatforms {
		providers[platform] = socialProviderConfigured(client, platform)
	}
	legacy, err := legacyMetaAccounts(r.Context(), space, account)
	errorText := ""
	if err != nil {
		errorText = "Legacy Meta migration is unavailable on this deployment."
	}
	jsonReply(w, http.StatusOK, map[string]any{"providers": providers, "connections": socialConnectionViews(space), "legacy": legacy, "legacyError": errorText})
}

func socialAPI(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace, action string) {
	if action == "analytics" && r.Method == http.MethodGet {
		socialAnalytics(w, r, space, space.canManage(account))
		return
	}
	if !requireWorkspaceAdmin(w, space, account) {
		return
	}
	client := configuredComposio()
	if r.Method == http.MethodGet && action == "connections" {
		socialSettings(w, r, space, account)
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "Use a JSON POST.")
		return
	}
	var input struct {
		Platform, ID, AgentID, AttemptID, ConnectedAccountID, Status, LegacyID string
		Enabled                                                                bool
	}
	if !decode(w, r, &input) {
		return
	}
	switch action {
	case "quality/check":
		if err := checkWorkspaceTracking(d, space, time.Now()); err != nil {
			fail(w, 500, "Could not run tracking checks.")
			return
		}
		if saveTaskChange(w, d, "Could not record tracking checks.") {
			jsonReply(w, 200, map[string]bool{"ok": true})
		}
		return
	case "incident/resolve":
		if resolveSafetyIncident(w, r, d, space, account, input.ID) {
			jsonReply(w, 200, map[string]bool{"ok": true})
		}
		return
	case "migrate":
		if migrateLegacyMeta(w, r, d, account, space, client, input.LegacyID, input.ID, input.AgentID) {
			socialSettings(w, r, space, account)
		}
		return
	case "start":
		config := socialAuthConfig(input.Platform)
		origin, err := url.Parse(strings.TrimRight(os.Getenv("COWORK_PUBLIC_URL"), "/"))
		if config == "" || client.key == "" || err != nil || origin.Hostname() == "" ||
			origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" ||
			(origin.Scheme != "https" && !(origin.Scheme == "http" && (origin.Hostname() == "localhost" || origin.Hostname() == "127.0.0.1"))) {
			fail(w, 503, "This Composio integration is not configured.")
			return
		}
		if space.SocialConnectionIntents == nil {
			space.SocialConnectionIntents = map[string]socialConnectionIntent{}
		}
		for id, intent := range space.SocialConnectionIntents {
			if !intent.Expires.After(time.Now()) && intent.RemoteConnectionID == "" {
				delete(space.SocialConnectionIntents, id)
			}
		}
		intent := socialConnectionIntent{ID: key(), Platform: input.Platform, Actor: account.ID, AuthConfigID: config, Expires: time.Now().Add(15 * time.Minute)}
		space.SocialConnectionIntents[intent.ID] = intent
		trackSocialConnection(d, space, account, "integration_connect_started", intent.ID, intent.Platform, map[string]any{"connection_attempt_id": intent.ID})
		if save(d) != nil {
			fail(w, 500, "Could not start the connection.")
			return
		}
		callback := origin.String() + "/settings?section=agent-connection&social_attempt=" + intent.ID
		link, err := client.link(r.Context(), space.ID, config, callback)
		if err != nil {
			trackSocialConnection(d, space, account, "integration_connect_failed", intent.ID, intent.Platform, map[string]any{"connection_attempt_id": intent.ID, "error_code": "provider_link_failed", "stage": "initiation"})
			_ = saveTracking(d)
			fail(w, 502, "Could not create the Composio connection link. Check the auth configuration.")
			return
		}
		intent.RemoteConnectionID = link.ID
		space.SocialConnectionIntents[intent.ID] = intent
		if save(d) != nil {
			_ = client.request(r.Context(), http.MethodDelete, "/connected_accounts/"+link.ID, nil, nil)
			fail(w, 500, "Could not save the connection attempt.")
			return
		}
		jsonReply(w, 200, map[string]string{"url": link.URL})
		return
	case "complete":
		for _, connection := range space.SocialConnections {
			if connection.AttemptID != "" && connection.AttemptID == input.AttemptID &&
				connection.ConnectedBy == account.ID && connection.RemoteConnectionID == input.ConnectedAccountID {
				socialSettings(w, r, space, account)
				return
			}
		}
		intent, exists := space.SocialConnectionIntents[input.AttemptID]
		if !exists || intent.Actor != account.ID || !intent.Expires.After(time.Now()) ||
			intent.RemoteConnectionID == "" || intent.RemoteConnectionID != input.ConnectedAccountID {
			fail(w, 403, "The connection attempt could not be verified. Start a new connection.")
			return
		}
		connection := socialConnection{ID: key(), Platform: intent.Platform, RemoteConnectionID: intent.RemoteConnectionID,
			AuthConfigID: intent.AuthConfigID, ConnectedBy: account.ID, AttemptID: intent.ID, Status: "active", CreatedAt: time.Now()}
		if input.Status != "success" || client.active(r.Context(), space.ID, connection) != nil {
			trackSocialConnection(d, space, account, "integration_connect_failed", intent.ID, intent.Platform, map[string]any{"connection_attempt_id": intent.ID, "error_code": "authorization_unverified", "stage": "callback_verification"})
			_ = saveTracking(d)
			fail(w, 409, "The connection is not active or did not grant access. Reconnect the account.")
			return
		}
		for _, existing := range space.SocialConnections {
			if existing.RemoteConnectionID == connection.RemoteConnectionID {
				fail(w, 409, "This connection is already saved.")
				return
			}
		}
		resources, err := client.discover(r.Context(), space.ID, connection)
		if err != nil {
			connection.Error = "Account discovery failed. Refresh the connection after checking provider permissions."
		}
		connection.Resources = resources
		trackDiscovery(d, space, account, &connection, resources, err)
		reconnect := false
		for _, existing := range space.SocialConnections {
			if existing.Platform != connection.Platform || existing.Status == "active" {
				continue
			}
			for _, old := range existing.Resources {
				for _, found := range resources {
					if old.RemoteID == found.RemoteID {
						reconnect = true
					}
				}
			}
		}
		trackSocialConnection(d, space, account, "integration_connected", intent.ID, intent.Platform, map[string]any{"connection_attempt_id": intent.ID, "connection_id": connection.ID, "resource_count": len(resources), "connection_method": "unknown_oauth", "is_reconnect": reconnect})
		// Never silently transfer grants across OAuth connections.
		space.SocialConnections = append(space.SocialConnections, connection)
		delete(space.SocialConnectionIntents, input.AttemptID)
	case "refresh":
		connection := socialConnectionByID(space, input.ID)
		if connection == nil || connection.Status == "revoked" {
			fail(w, 404, "Connection unavailable.")
			return
		}
		if err := client.active(r.Context(), space.ID, *connection); err != nil {
			if errors.Is(err, errSocialInactive) {
				if connection.Status != "reauth_required" {
					trackSocialConnection(d, space, account, "integration_reauth_required", key(), connection.Platform, map[string]any{"connection_id": connection.ID, "reason_code": "inactive_connection", "health_state": "expired"})
				}
				connection.Status = "reauth_required"
			}
			connection.Error = "Could not verify connection health. Reconnect if authorization has expired."
		} else {
			connection.Status, connection.Error = "active", ""
			resources, err := client.discover(r.Context(), space.ID, *connection)
			trackDiscovery(d, space, account, connection, resources, err)
			if err != nil {
				connection.Error = "Could not discover social accounts. Check provider permissions."
				for i := range connection.Resources {
					connection.Resources[i].Unavailable = true
				}
			} else {
				connection.Resources = mergeSocialResources(connection.Resources, resources)
			}
		}
	case "grant":
		connection, resource := socialResourceByID(space, input.ID)
		if resource == nil || connection.Status == "revoked" {
			fail(w, 404, "Social account unavailable.")
			return
		}
		previousAgent := resource.AgentID
		if input.Enabled {
			agent, exists := space.agent(input.AgentID)
			if !exists || agent.ID == "" || agent.Role != "Social Media" || connection.Status != "active" || resource.Unavailable {
				fail(w, 400, "Choose an active social account and Social Media coworker.")
				return
			}
			// Direct Meta credentials must be retired by an explicitly verified cutover before granting the same account.
			if connection.Platform == "facebook" || connection.Platform == "instagram" {
				if owner, ok := driveMember(d, space.ID, space.Owner); ok {
					legacy, lookupErr := legacyMetaAccounts(r.Context(), space, owner)
					if lookupErr == nil {
						for _, old := range legacy {
							if old.Kind == connection.Platform && old.Subject == resource.RemoteID {
								fail(w, 409, "This account has a legacy Meta connection. Ask the workspace owner to verify and migrate it.")
								return
							}
						}
					}
				}
			}
			for _, other := range space.SocialConnections {
				if other.ID == connection.ID || other.Platform != connection.Platform || other.Status == "revoked" {
					continue
				}
				for _, granted := range other.Resources {
					if granted.RemoteID == resource.RemoteID && granted.AgentID != "" && !granted.Unavailable {
						fail(w, 409, "Remove the existing grant for this account before granting another connection.")
						return
					}
				}
			}
			if err := client.active(r.Context(), space.ID, *connection); err != nil {
				fail(w, 502, "Could not verify the social connection. Reconnect and try again.")
				return
			}
			posts, postsErr := client.read(r.Context(), space.ID, *connection, *resource, "posts", 1)
			profile, profileErr := client.read(r.Context(), space.ID, *connection, *resource, "account", 1)
			resource.PostsVerified = postsErr == nil && posts != nil
			resource.AccountVerified = profileErr == nil && len(socialObject(profile)) > 0
			capabilities := []string{}
			for capability, verified := range map[string]bool{"posts": resource.PostsVerified, "account": resource.AccountVerified} {
				status := "unavailable"
				if verified {
					status = "verified"
					capabilities = append(capabilities, capability)
				}
				trackSocialConnection(d, space, account, "social_capability_verified", key(), connection.Platform, map[string]any{"account_id": resource.ID, "capability": capability, "status": status, "verification_source": "live_test"})
			}
			if !resource.PostsVerified && !resource.AccountVerified {
				if err := save(d); err != nil {
					fail(w, 500, "Could not save capability verification.")
					return
				}
				fail(w, 502, "The provider did not authorize a supported read. Check the account permissions.")
				return
			}
			resource.AgentID = agent.ID
			types := map[string]string{"instagram": "professional", "facebook": "page", "tiktok": "creator", "linkedin": "organization"}
			trackSocialConnection(d, space, account, "social_resource_selected", key(), connection.Platform, map[string]any{"connection_id": connection.ID, "account_id": resource.ID, "account_type": types[connection.Platform], "capabilities": capabilities})
		} else {
			resource.AgentID = ""
		}
		if previousAgent != resource.AgentID || input.Enabled {
			decision := "updated"
			if previousAgent == "" {
				decision = "granted"
			}
			if resource.AgentID == "" {
				decision = "revoked"
			}
			agentID := resource.AgentID
			if agentID == "" {
				agentID = previousAgent
			}
			d.trackUser("social_grant_changed", key(), space, account, agentID, "", "web", resource.ID, map[string]any{"platform": connection.Platform, "connector": "composio", "account_id": resource.ID, "grant_id": hashToken(resource.ID + ":" + agentID), "decision": decision, "operation_classes": []string{"read"}})
		}
	case "disconnect":
		connection := socialConnectionByID(space, input.ID)
		if connection == nil {
			fail(w, 404, "Connection unavailable.")
			return
		}
		if connection.Status != "revoked" {
			trackSocialConnection(d, space, account, "integration_disconnected", connection.ID, connection.Platform, map[string]any{"connection_id": connection.ID, "reason_code": "administrator_disconnected", "cleanup_state": "pending"})
			for i := range connection.Resources {
				resource := &connection.Resources[i]
				if resource.AgentID != "" {
					d.trackUser("social_grant_changed", key(), space, account, resource.AgentID, "", "web", resource.ID, map[string]any{"platform": connection.Platform, "connector": "composio", "account_id": resource.ID, "grant_id": hashToken(resource.ID + ":" + resource.AgentID), "decision": "revoked", "operation_classes": []string{"read"}, "reason_code": "connection_disconnected"})
				}
				trackSocialConnection(d, space, account, "social_resource_disconnected", resource.ID, connection.Platform, map[string]any{"connection_id": connection.ID, "account_id": resource.ID, "reason_code": "connection_disconnected"})
				resource.AgentID = ""
			}
		}
		connection.Status = "revoked"
		connection.Error = "Provider cleanup pending."
		if save(d) != nil {
			fail(w, 500, "Could not revoke local access.")
			return
		}
		if composioID.MatchString(connection.RemoteConnectionID) {
			path := "/connected_accounts/" + connection.RemoteConnectionID
			// Revocation is best effort for providers that support it. Always
			// remove Composio's credential even if the upstream revoke is unsupported.
			_ = client.request(r.Context(), http.MethodPost, path+"/revoke", nil, nil)
			err := client.request(r.Context(), http.MethodDelete, path, nil, nil)
			var remoteError composioError
			if err == nil || (errors.As(err, &remoteError) && remoteError.status == http.StatusNotFound) {
				connection.Error = ""
			}
		}
		cleanupID, status := key(), "confirmed"
		props := map[string]any{"connection_id": connection.ID, "cleanup_attempt_id": cleanupID}
		if connection.Error != "" {
			status = "retryable_failure"
			props["error_code"] = "provider_cleanup_failed"
		}
		props["status"] = status
		trackSocialConnection(d, space, account, "integration_cleanup_finished", cleanupID, connection.Platform, props)
	default:
		fail(w, 404, "Unknown social connection operation.")
		return
	}
	if save(d) != nil {
		fail(w, 500, "Could not save the connection.")
		return
	}
	socialSettings(w, r, space, account)
}

type socialTurnGrant struct {
	WorkspaceID, AgentID, MemberID, ThreadID string
	Expires                                  int64
	PrivateSlack                             bool
	Channel, TaskID, RunID                   string
	TaskStarted                              int64
}

func newSocialGrant(d *database, space *Workspace, agent workspaceAgent, member Account, thread string, privateSlack bool, channels ...string) string {
	if configuredComposio().key == "" || agent.ID == "" || agent.Role != "Social Media" ||
		member.ID == "" || member.Workspace != space.ID {
		return ""
	}
	authorized := false
	for _, connection := range space.SocialConnections {
		if connection.Status == "active" {
			for _, resource := range connection.Resources {
				if resource.AgentID == agent.ID && !resource.Unavailable && (resource.PostsVerified || resource.AccountVerified) {
					authorized = true
					break
				}
			}
		}
	}
	if !authorized {
		return ""
	}
	if !privateSlack && !protectCredentialThread(d, space.ID, thread) {
		return ""
	}
	channel := "web"
	if privateSlack || len(channels) > 0 && channels[0] == "slack" {
		channel = "slack"
	}
	grant := socialTurnGrant{RunID: key(), WorkspaceID: space.ID, AgentID: agent.ID, MemberID: member.ID, ThreadID: thread, Expires: time.Now().Add(3 * time.Minute).Unix(), PrivateSlack: privateSlack, Channel: channel}
	return signSocialGrant(grant)
}

func signSocialGrant(grant socialTurnGrant) string {
	raw, _ := json.Marshal(grant)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + hex.EncodeToString(signWorkerSession("social:"+payload))
}

func socialTaskThreadAllowed(space *Workspace, thread string) bool {
	return !telegramThread(space, thread) && (!slackLinked(space, thread) || sharedSlackThread(space, thread) != nil)
}

func taskSocialGrant(d *database, space *Workspace, agent workspaceAgent, task Task) string {
	member, active := driveMember(d, space.ID, task.MemoryMemberID)
	started := taskRunStarted(task)
	if !active || started == nil || !socialTaskThreadAllowed(space, task.ThreadID) {
		return ""
	}
	token := newSocialGrant(d, space, agent, member, task.ThreadID, false)
	grant, ok := parseSocialGrant(token)
	if !ok {
		return ""
	}
	grant.TaskID, grant.TaskStarted = task.ID, started.UnixNano()
	grant.RunID = task.ID
	grant.Channel = ""
	return signSocialGrant(grant)
}

func correlateSocialGrant(token, run string) string {
	grant, ok := parseSocialGrant(token)
	if !ok {
		return ""
	}
	grant.RunID = run
	return signSocialGrant(grant)
}

func parseSocialGrant(token string) (socialTurnGrant, bool) {
	var grant socialTurnGrant
	if len(token) > 2048 {
		return grant, false
	}
	payload, signature, ok := strings.Cut(token, ".")
	signed, err := hex.DecodeString(signature)
	if !ok || err != nil || !hmac.Equal(signed, signWorkerSession("social:"+payload)) {
		return grant, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	return grant, err == nil && json.Unmarshal(raw, &grant) == nil && grant.Expires >= time.Now().Unix()
}

func authorizeSocialGrant(d *database, grant socialTurnGrant) (*Workspace, bool) {
	space := d.Workspaces[grant.WorkspaceID]
	_, member := driveMember(d, grant.WorkspaceID, grant.MemberID)
	if space == nil || !member || !space.threadVisibleTo(grant.ThreadID, grant.MemberID) || grant.Expires < time.Now().Unix() {
		return nil, false
	}
	agent, active := space.agent(grant.AgentID)
	if !active || agent.ID == "" || agent.Role != "Social Media" {
		return nil, false
	}
	if grant.TaskID != "" {
		for _, task := range space.Tasks {
			started := taskRunStarted(task)
			if task.ID == grant.TaskID && task.Status == "Running" && task.AgentID == agent.ID && task.MemoryMemberID == grant.MemberID &&
				task.ThreadID == grant.ThreadID && started != nil && started.UnixNano() == grant.TaskStarted && socialTaskThreadAllowed(space, task.ThreadID) && !hasActiveGuestGrant(d, space.ID, task.ThreadID) {
				return space, true
			}
		}
		return nil, false
	}
	if !grant.PrivateSlack && (threadMessages(space, grant.ThreadID) == nil || space.threadAgent(grant.ThreadID).ID != agent.ID ||
		hasActiveGuestGrant(d, space.ID, grant.ThreadID)) {
		return nil, false
	}
	return space, true
}

func authorizedSocialResource(d *database, grant socialTurnGrant, id, operation string) (*socialConnection, *socialResource) {
	space, ok := authorizeSocialGrant(d, grant)
	if !ok {
		return nil, nil
	}
	connection, resource := socialResourceByID(space, id)
	if resource == nil || resource.AgentID != grant.AgentID || resource.Unavailable || connection.Status != "active" ||
		((operation == "posts" || operation == "post_metrics") && !resource.PostsVerified) || (operation == "account" && !resource.AccountVerified) {
		return nil, nil
	}
	return connection, resource
}

func sameSocialResource(connection, previous *socialConnection, resource, previousResource *socialResource) bool {
	return connection != nil && resource != nil && connection.ID == previous.ID &&
		connection.RemoteConnectionID == previous.RemoteConnectionID && connection.AuthConfigID == previous.AuthConfigID &&
		connection.Platform == previous.Platform && resource.ID == previousResource.ID && resource.RemoteID == previousResource.RemoteID
}

//encore:api public raw method=POST path=/internal/social-read
func SocialRead(w http.ResponseWriter, r *http.Request) {
	grant, ok := parseSocialGrant(r.Header.Get("X-Cowork-Social"))
	if !ok {
		fail(w, 403, "Social account access requires an authorized agent turn.")
		return
	}
	var input struct {
		Operation, AccountID, Cursor, PostRef string
		Limit                                 int
	}
	if !decode(w, r, &input) {
		return
	}
	mutex.Lock()
	defer mutex.Unlock()
	d, err := load()
	if err != nil {
		fail(w, 500, "Could not load social access.")
		return
	}
	space, ok := authorizeSocialGrant(d, grant)
	if !ok {
		fail(w, 403, "Social account access is no longer available.")
		return
	}
	started, readID := time.Now(), key()
	if input.Operation == "list" {
		accounts := []map[string]any{}
		for _, connection := range space.SocialConnections {
			if connection.Status != "active" {
				continue
			}
			for _, resource := range connection.Resources {
				if resource.AgentID == grant.AgentID && !resource.Unavailable {
					capabilities := []string{}
					if resource.PostsVerified {
						capabilities = append(capabilities, "posts")
					}
					if resource.AccountVerified {
						capabilities = append(capabilities, "account")
					}
					accounts = append(accounts, map[string]any{"id": resource.ID, "platform": connection.Platform, "label": resource.Label, "capabilities": capabilities})
				}
			}
		}
		trackSocialRead(d, space, grant, nil, "", "list", readID, started, "succeeded", len(accounts), true, "")
		if saveTracking(d) != nil {
			fail(w, 500, "Could not record social read.")
			return
		}
		jsonReply(w, 200, map[string]any{"accounts": accounts})
		return
	}
	if input.Operation != "posts" && input.Operation != "account" && input.Operation != "post_metrics" {
		fail(w, 400, "Unsupported social operation.")
		return
	}
	connection, resource := authorizedSocialResource(d, grant, input.AccountID, input.Operation)
	if resource == nil {
		trackSocialRead(d, space, grant, nil, "", input.Operation, readID, started, "blocked", 0, false, "grant_missing")
		d.track("social_action_blocked", readID, socialTrackingContext(grant, readID), map[string]any{"operation_class": "read", "reason_code": "grant_missing"})
		_ = saveTracking(d)
		fail(w, 403, "Social account or read capability is unavailable to this agent.")
		return
	}
	cursor, postID := "", ""
	if input.Cursor != "" {
		ref, verified := verifySocialRef(input.Cursor, grant, *connection, *resource, "cursor")
		if !verified || input.Operation != "posts" {
			trackSocialBlockedRead(d, space, grant, connection, resource.ID, input.Operation, readID, started, "invalid_target")
			fail(w, 400, "Invalid or expired post cursor.")
			return
		}
		cursor, input.Limit = ref.Value, ref.Limit
	}
	if input.Operation == "post_metrics" {
		ref, verified := verifySocialRef(input.PostRef, grant, *connection, *resource, "post")
		if !verified {
			trackSocialBlockedRead(d, space, grant, connection, resource.ID, input.Operation, readID, started, "invalid_target")
			fail(w, 400, "Use a post_ref from list_social_posts for this account.")
			return
		}
		postID = ref.Value
	}
	client := configuredComposio()
	mutex.Unlock()
	healthErr := client.active(r.Context(), grant.WorkspaceID, *connection)
	mutex.Lock()
	latest, err := load()
	if err != nil {
		fail(w, 500, "Could not verify current social access.")
		return
	}
	currentConnection, currentResource := authorizedSocialResource(latest, grant, input.AccountID, input.Operation)
	if !sameSocialResource(currentConnection, connection, currentResource, resource) {
		trackSocialRead(latest, space, grant, nil, "", input.Operation, readID, started, "blocked", 0, false, "authorization_changed")
		_ = saveTracking(latest)
		fail(w, 403, "Social access changed before the read.")
		return
	}
	if healthErr != nil {
		trackSocialRead(latest, space, grant, currentConnection, currentResource.ID, input.Operation, readID, started, "failed", 0, false, "connection_health")
		if errors.Is(healthErr, errSocialInactive) {
			trackSocialReauth(latest, space, grant, currentConnection)

			currentConnection.Status = "reauth_required"
			currentConnection.Error = "Reconnect this account."
			_ = save(latest)
		} else {
			_ = saveTracking(latest)
		}
		fail(w, 502, "Could not verify the social connection. Ask your workspace administrator to check its status.")
		return
	}
	mutex.Unlock()
	var result any
	var readErr error
	if input.Operation == "post_metrics" {
		result, readErr = client.postMetrics(r.Context(), grant.WorkspaceID, *currentConnection, *currentResource, postID)
	} else {
		result, readErr = client.read(r.Context(), grant.WorkspaceID, *currentConnection, *currentResource, input.Operation, input.Limit, cursor)
	}
	mutex.Lock()
	latest, err = load()
	if err != nil {
		fail(w, 500, "Could not verify current social access.")
		return
	}
	verifiedConnection, verifiedResource := authorizedSocialResource(latest, grant, input.AccountID, input.Operation)
	if !sameSocialResource(verifiedConnection, currentConnection, verifiedResource, currentResource) {
		trackSocialRead(latest, space, grant, nil, "", input.Operation, readID, started, "blocked", 0, false, "authorization_changed")
		_ = saveTracking(latest)
		fail(w, 403, "Social access changed during the read.")
		return
	}
	if readErr != nil {
		trackSocialRead(latest, space, grant, verifiedConnection, verifiedResource.ID, input.Operation, readID, started, "failed", 0, false, "provider_read_failed")
		_ = saveTracking(latest)
		fail(w, 502, "Social data is unavailable. Check the account permissions or try again later.")
		return
	}
	observed := time.Now().UTC()
	observations := []socialObservation{}
	status, count, complete := "succeeded", 1, true
	data := socialObject(result)
	switch input.Operation {
	case "posts":
		posts, _ := data["posts"].([]map[string]any)
		count = len(posts)
		complete = data["coverage"] == "complete"
		if !complete {
			status = "partial"
		}
		next := socialString(data["next_cursor"])
		delete(data, "next_cursor")
		if next != "" {
			data["next_cursor"] = issueSocialRef(grant, *connection, *resource, "cursor", next, data["limit"].(int))
		}
		for _, post := range posts {
			id := socialString(post["id"])
			post["post_ref"] = issueSocialRef(grant, *connection, *resource, "post", id, 0)
			observationRef := metricPostRef(space.ID, resource.ID, id)
			post["observation_ref"] = observationRef[:10]
			observations = append(observations, socialObservation{observationRef, observed, normalizedSocialMetrics(post), "available_post_fields"})
		}
	case "account", "post_metrics":
		postRef := ""
		if input.Operation == "post_metrics" {
			postRef = metricPostRef(space.ID, resource.ID, postID)
		}
		metrics := normalizedSocialMetrics(data)
		count = len(metrics)
		// Provider permissions and object type determine which fields are available.
		if count == 0 {
			status = "partial"
		}
		observations = append(observations, socialObservation{postRef, observed, metrics, "available_provider_fields"})
		data["metrics"] = metrics
		if postRef != "" {
			data["observation_ref"] = postRef[:10]
		}
		data["coverage"] = "available_provider_fields"
	}
	trackSocialRead(latest, space, grant, verifiedConnection, verifiedResource.ID, input.Operation, readID, started, status, count, complete, "")
	if err := saveSocialRead(latest, space.ID, resource.ID, connection.Platform, readID, observations); err != nil {
		fail(w, 500, "Could not record social analytics.")
		return
	}
	jsonReply(w, 200, map[string]any{"account": resource.Label, "platform": connection.Platform, "observedAt": observed, "data": result})
}
