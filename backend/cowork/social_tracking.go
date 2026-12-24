package cowork

import "time"

func socialTrackingContext(grant socialTurnGrant, read string) trackingContext {
	channel := grant.Channel
	if channel == "" && grant.TaskID == "" {
		channel = "web"
	}
	if grant.PrivateSlack {
		channel = "slack"
	}
	actorType, actor := "user", grant.MemberID
	if grant.TaskID != "" {
		actorType, actor = "agent", grant.AgentID
	}
	correlation := grant.RunID
	if correlation == "" {
		correlation = read
	}
	return trackingContext{grant.WorkspaceID, grant.AgentID, grant.ThreadID, channel, actorType, actor, correlation}
}

func trackSocialRead(d *database, space *Workspace, grant socialTurnGrant, connection *socialConnection, account, operation, readID string, started time.Time, status string, count int, complete bool, code string) {
	names := map[string]string{"list": "list_social_accounts", "posts": "list_social_posts", "account": "get_social_account_metrics", "post_metrics": "get_social_post_metrics"}
	props := map[string]any{"connector": "composio", "read_id": readID, "operation": names[operation], "status": status, "result_count": count, "duration_ms": max(0, time.Since(started).Milliseconds()), "pagination_complete": complete}
	if connection != nil {
		props["platform"] = connection.Platform
		props["account_id"] = account
	}
	if code != "" {
		props["error_code"] = code
	}
	ctx := socialTrackingContext(grant, readID)
	d.track("social_read_completed", readID, ctx, props)
	if grant.RunID != "" {
		tool := map[string]any{"run_id": grant.RunID, "tool_name": names[operation], "side_effect_class": "read", "status": status, "duration_ms": props["duration_ms"], "tool_attempt_id": readID}
		if connection != nil {
			tool["platform"], tool["account_id"] = connection.Platform, account
		}
		if code != "" {
			tool["error_code"] = code
		}
		ctx.ActorType, ctx.Actor = "agent", grant.AgentID
		d.track("tool_call_completed", readID, ctx, tool)
	}
}

func trackSocialReauth(d *database, space *Workspace, grant socialTurnGrant, connection *socialConnection) {
	d.track("integration_reauth_required", key(), socialTrackingContext(grant, connection.ID),
		map[string]any{"platform": connection.Platform, "connector": "composio", "connection_id": connection.ID, "reason_code": "inactive_connection", "health_state": "expired"})
}

func trackSocialConnection(d *database, space *Workspace, account Account, name, id, platform string, props map[string]any) {
	props["platform"], props["connector"] = platform, "composio"
	d.trackUser(name, id, space, account, "", "", "web", id, props)
}

func trackDiscovery(d *database, space *Workspace, account Account, connection *socialConnection, resources []socialResource, err error) {
	id, status := key(), "succeeded"
	props := map[string]any{"connection_id": connection.ID, "discovery_id": id, "resource_count": len(resources)}
	if err != nil {
		status = "failed"
		props["error_code"] = "provider_discovery_failed"
	}
	props["status"] = status
	trackSocialConnection(d, space, account, "social_resource_discovery_finished", id, connection.Platform, props)
}

func trackSignup(d *database, account Account, joined bool, method string) {
	space := d.Workspaces[account.Workspace]
	if space == nil {
		return
	}
	d.trackUser("signup_completed", account.ID, space, account, "", "", "web", account.ID, map[string]any{"auth_method": method})
	if joined {
		role := "member"
		if account.WorkspaceAdmin {
			role = "administrator"
		}
		d.trackUser("membership_accepted", account.ID, space, account, "", "", "web", account.ID, map[string]any{"role": role})
		return
	}
	d.trackUser("workspace_created", space.ID, space, account, "", "", "web", space.ID, map[string]any{"entrypoint": "signup"})
	for _, agent := range space.Agents {
		trackSocialAgentEnabled(d, space, account, agent, "new_agent")
	}
}

func trackSocialAgentEnabled(d *database, space *Workspace, account Account, agent workspaceAgent, enrollment string) {
	if agent.Role == "Social Media" && agent.ID != "" {
		d.trackUser("social_agent_enabled", agent.ID, space, account, agent.ID, "", "web", agent.ID, map[string]any{"enrollment_type": enrollment})
	}
}

func trackSocialBlockedRead(d *database, space *Workspace, grant socialTurnGrant, connection *socialConnection, account, operation, id string, started time.Time, reason string) {
	trackSocialRead(d, space, grant, connection, account, operation, id, started, "blocked", 0, false, reason)
	d.track("social_action_blocked", id, socialTrackingContext(grant, id), map[string]any{"operation_class": "read", "reason_code": reason, "account_id": account, "platform": connection.Platform})
	_ = saveTracking(d)
}
