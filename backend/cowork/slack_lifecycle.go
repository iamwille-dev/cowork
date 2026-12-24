package cowork

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type slackInstallationRecord struct {
	AgentID, State string
	ChangedAt      time.Time
}

type slackIdentityRecord struct {
	MemberID, Installation, AgentID, ThreadID string
	VerifiedAt                                time.Time
	RevokedAt                                 *time.Time `json:",omitempty"`
}

func revokeSlackIdentity(d *database, space *Workspace, id, reason string) {
	identity, ok := space.SlackIdentities[id]
	if !ok || identity.RevokedAt != nil {
		return
	}
	now := time.Now()
	identity.RevokedAt = &now
	space.SlackIdentities[id] = identity
	d.trackSystem("channel_identity_revoked", id+":"+identity.VerifiedAt.Format(time.RFC3339Nano), space, identity.AgentID, identity.ThreadID, "slack", id,
		map[string]any{"identity_link_id": id, "installation_id": identity.Installation, "destination_channel": "slack", "reason_code": reason})
}

func applySlackLifecycle(d *database, space *Workspace, agentKey, installation, state, kind, reason string, at time.Time) {
	if space.SlackInstallations == nil {
		space.SlackInstallations = map[string]slackInstallationRecord{}
	}
	previous, exists := space.SlackInstallations[installation]
	if exists && (previous.State == state || previous.ChangedAt.After(at)) {
		return
	}
	agent, active := slackAgent(space, agentKey)
	id := agent.ID
	if !active {
		id = previous.AgentID
		if id == "" {
			id, _ = strings.CutPrefix(agentKey, "agent:")
		}
	}
	if state == "connected" {
		for _, record := range space.SlackInstallations {
			if id != "" && record.AgentID == id && record.State == "disconnected" && kind == "new" {
				kind = "reconnected"
				break
			}
		}
		d.trackSystem("channel_installation_connected", installation, space, id, "", "slack", installation, map[string]any{"installation_id": installation, "destination_channel": "slack", "installation_type": kind})
	} else {
		d.trackSystem("channel_installation_disconnected", installation, space, id, "", "slack", installation, map[string]any{"installation_id": installation, "destination_channel": "slack", "reason_code": reason})
		for identityID, identity := range space.SlackIdentities {
			if identity.Installation == installation {
				revokeSlackIdentity(d, space, identityID, "installation_disconnected")
			}
		}
		for i := range space.Threads {
			thread := &space.Threads[i]
			if thread.Slack == nil || thread.Slack.Installation != installation ||
				(thread.Slack.SharedState != slackLinkActive && thread.Slack.SharedState != slackLinkPending) {
				continue
			}
			thread.Slack.SharedState = slackLinkUnlinked
			binding := slackBindingID(space, thread)
			d.trackSystem("channel_unlinked", binding+":"+installation, space, thread.AgentID, thread.ID, "slack", binding,
				map[string]any{"binding_id": binding, "destination_channel": "slack", "reason_code": "installation_disconnected"})
			for j := range thread.Messages {
				message := &thread.Messages[j]
				if message.SlackDelivery == "pending" || message.SlackDelivery == "retryable_failure" {
					message.SlackDelivery = "blocked"
					trackSharedDeliveryStatus(d, space, thread, message, "blocked", "installation_disconnected")
				}
			}
		}
	}
	space.SlackInstallations[installation] = slackInstallationRecord{id, state, at}
}

func slackLifecycleAPI(w http.ResponseWriter, d *database, space *Workspace, actor channelActor, body json.RawMessage) {
	var input struct {
		State, Kind, Reason string
		At                  time.Time
	}
	if actor.Channel != "slack" || !slackLinkCode.MatchString(actor.Installation) || json.Unmarshal(body, &input) != nil ||
		input.At.IsZero() || input.At.After(time.Now().Add(time.Minute)) ||
		(input.State != "connected" && input.State != "disconnected") ||
		(input.State == "connected" && input.Kind != "new" && input.Kind != "migrated") ||
		(input.State == "disconnected" && input.Reason != "administrator_disconnected" && input.Reason != "app_uninstalled") {
		fail(w, 400, "Invalid Slack installation lifecycle event.")
		return
	}
	applySlackLifecycle(d, space, actor.Agent, actor.Installation, input.State, input.Kind, input.Reason, input.At)
	if saveTaskChange(w, d, "Could not save Slack installation state.") {
		jsonReply(w, 200, map[string]bool{"ok": true})
	}
}
