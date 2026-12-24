package cowork

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"
)

type safetyIncident struct {
	ID, AgentID, ThreadID, Class, Severity, Operation, Reason string
	OpenedAt                                                  time.Time
	ResolvedAt                                                *time.Time `json:",omitempty"`
}

func openSafetyIncident(d *database, space *Workspace, agent, thread, class, severity, operation, reason string) {
	id := hashToken(space.ID + ":" + class + ":" + operation + ":" + reason)
	if space.SafetyIncidents == nil {
		space.SafetyIncidents = map[string]safetyIncident{}
	}
	if _, exists := space.SafetyIncidents[id]; exists {
		return
	}
	incident := safetyIncident{ID: id, AgentID: agent, ThreadID: thread, Class: class, Severity: severity, Operation: operation, Reason: reason, OpenedAt: time.Now()}
	space.SafetyIncidents[id] = incident
	d.trackSystem("safety_incident_opened", id, space, agent, thread, "", id, map[string]any{"incident_id": id, "severity": severity, "incident_class": class, "operation_id": operation})
}

func resolveSafetyIncident(w http.ResponseWriter, r *http.Request, d *database, space *Workspace, account Account, id string) bool {
	incident, ok := space.SafetyIncidents[id]
	if !ok {
		fail(w, 404, "Incident not found.")
		return false
	}
	if incident.ResolvedAt != nil {
		return true
	}
	now := time.Now()
	incident.ResolvedAt = &now
	space.SafetyIncidents[id] = incident
	d.trackUser("safety_incident_resolved", id, space, account, incident.AgentID, incident.ThreadID, "web", id,
		map[string]any{"incident_id": id, "severity": incident.Severity, "resolution_code": "administrator_confirmed_remediation"})
	return saveTaskChange(w, d, "Could not record incident resolution.")
}

type qualityResult struct {
	Name               string
	Expected, Observed int
}

func checkWorkspaceTracking(d *database, space *Workspace, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, err := storage.connect(ctx)
	if err != nil {
		return err
	}
	for id, identity := range space.SlackIdentities {
		if _, member := driveMember(d, space.ID, identity.MemberID); !member {
			revokeSlackIdentity(d, space, id, "membership_revoked")
		}
	}
	start := now.Add(-24 * time.Hour).UTC()
	end := now.UTC()
	// Compare local logical deliveries and turns with event IDs, independent of
	// the event export's network delivery state.
	rows, err := db.QueryContext(ctx, `SELECT envelope FROM cowork_tracking_outbox WHERE workspace_id=$1 AND occurred_at >= $2 AND occurred_at <= $3`, space.ID, start, end)
	if err != nil {
		return err
	}
	defer rows.Close()
	accepted, confirmed := map[string]bool{}, map[string]bool{}
	total, valid := 0, 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		total++
		var event trackingEvent
		if json.Unmarshal(raw, &event) != nil {
			continue
		}
		def, exists := trackingRegistry[event.Name]
		if !exists || def.Version != event.Version || event.Workspace == nil || *event.Workspace != space.ID {
			continue
		}
		ok := true
		for name, value := range event.Properties {
			property, declared := def.Properties[name]
			if !declared || !validStoredTrackingProperty(property, value) {
				ok = false
				break
			}
		}
		for name, property := range def.Properties {
			if _, present := event.Properties[name]; property.Required && !present {
				ok = false
				break
			}
		}
		if ok {
			valid++
		}
		if event.Name == "conversation_message_accepted" {
			if id, ok := event.Properties["message_id"].(string); ok {
				accepted[id] = true
			}
		}
		if event.Name == "message_delivery_updated" && event.Properties["status"] == "confirmed" {
			if id, ok := event.Properties["delivery_id"].(string); ok {
				confirmed[id] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	expectedInbound, observedInbound, expectedConfirmed, observedConfirmed, expectedTurns, uniqueTurns := 0, 0, 0, 0, 0, 0
	for i := range space.Threads {
		thread := &space.Threads[i]
		replies := map[string]int{}
		for _, message := range thread.Messages {
			if message.Agent && message.ReplyTo != "" {
				replies[message.ReplyTo]++
			}
		}
		sourceIDs := map[string]bool{}
		for j := range thread.Messages {
			message := &thread.Messages[j]
			if !message.Agent && message.ID != "" && !message.At.Before(start) && !message.At.After(end) {
				if message.Origin == "web" || message.Origin == "slack" {
					expectedInbound++
					if accepted[message.ID] {
						observedInbound++
					}
				}
				if message.ClientMessageID != "" {
					source := message.Origin + ":" + message.ClientMessageID
					if message.Origin == "web" {
						source = message.Origin + ":" + message.SenderID + ":" + message.ClientMessageID
					}
					if sourceIDs[source] {
						openSafetyIncident(d, space, thread.AgentID, thread.ID, "duplicate_agent_turn", "high", message.ID, "duplicate_inbound_record")
					}
					sourceIDs[source] = true
				}
				if replies[message.ID] > 0 {
					expectedTurns++
					if replies[message.ID] == 1 {
						uniqueTurns++
					} else {
						openSafetyIncident(d, space, thread.AgentID, thread.ID, "duplicate_agent_turn", "critical", message.ID, "duplicate_canonical_reply")
					}
				}
			}
			if thread.Slack != nil && message.SlackDelivery == "confirmed" && message.DeliveryStarted != nil && !message.DeliveryStarted.Before(start) && !message.DeliveryStarted.After(end) {
				expectedConfirmed++
				if confirmed[deliveryProperties(space, thread, message)["delivery_id"].(string)] {
					observedConfirmed++
				}
			}
		}
	}
	for _, check := range []qualityResult{
		{"schema_validity", total, valid},
		{"outbox_reconciliation", expectedInbound + expectedConfirmed, observedInbound + observedConfirmed},
		{"inbound_deduplication", expectedInbound, observedInbound},
		{"turn_uniqueness", expectedTurns, uniqueTurns},
		{"delivery_reconciliation", expectedConfirmed, observedConfirmed},
	} {
		status := "passed"
		if check.Expected != check.Observed {
			status = "failed"
		}
		id := key()
		d.trackSystem("data_quality_check_completed", id, space, "", "", "", id, map[string]any{"check_name": check.Name, "status": status,
			"expected_count": check.Expected, "observed_count": check.Observed, "window_start": start.Format(time.RFC3339), "window_end": end.Format(time.RFC3339)})
	}
	return nil
}

func validStoredTrackingProperty(property trackingProperty, value any) bool {
	switch v := value.(type) {
	case float64:
		if property.Type == "integer" {
			return v >= 0 && v == float64(int64(v))
		}
	case []any:
		items := []string{}
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return false
			}
			items = append(items, s)
		}
		return validTrackingProperty(property, items)
	}
	return validTrackingProperty(property, value)
}

func init() {
	if strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" {
		go dispatchTrackingQuality()
	}
}

func dispatchTrackingQuality() {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for now := range ticker.C {
		mutex.Lock()
		d, err := load()
		if err == nil {
			for _, space := range d.Workspaces {
				if err = checkWorkspaceTracking(d, space, now); err != nil {
					break
				}
			}
			if err == nil {
				_ = save(d)
			}
		}
		mutex.Unlock()
	}
}
