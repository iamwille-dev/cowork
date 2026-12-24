package cowork

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

type legacyMetaAccount struct {
	ID, Kind, Label string
	Subject         string `json:"-"`
	Matches         []string
}

type legacyMetaCutover struct {
	Owner, Kind, Subject, LegacyID, AccountID string
}

// Direct Meta connections belong to the original workspace owner's Clerk
// identity. Their credentials remain isolated from the Composio adapter.
func legacyMetaOwner(space *Workspace, account Account) string {
	if account.ID == space.Owner && account.Workspace == space.ID {
		return account.ClerkID
	}
	return ""
}

func legacyMetaAccounts(ctx context.Context, space *Workspace, account Account) ([]legacyMetaAccount, error) {
	result := []legacyMetaAccount{}
	owner := legacyMetaOwner(space, account)
	if owner == "" {
		return result, nil
	}
	if strings.TrimSpace(os.Getenv("AGENT_CONNECTIONS_DATABASE_URL")) != "" {
		return result, errors.New("Legacy Meta cutover requires the workspace and Agent Connections schemas in the same PostgreSQL database.")
	}
	db, err := storage.connect(ctx)
	if err != nil {
		return nil, err
	}
	var exists bool
	if err = db.QueryRowContext(ctx, `SELECT to_regclass('agent_connections.connections') IS NOT NULL AND EXISTS(
		SELECT 1 FROM information_schema.columns WHERE table_schema='agent_connections' AND table_name='connections' AND column_name='social_subject')`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return result, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id,kind,social_subject,social_label FROM agent_connections.connections
		WHERE owner_id=$1 AND kind IN ('instagram','facebook') ORDER BY kind,social_label,id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var row legacyMetaAccount
		if err := rows.Scan(&row.ID, &row.Kind, &row.Subject, &row.Label); err != nil {
			return nil, err
		}
		row.Matches = []string{}
		for _, connection := range space.SocialConnections {
			if connection.Platform != row.Kind || connection.Status != "active" {
				continue
			}
			for _, resource := range connection.Resources {
				if !resource.Unavailable && resource.RemoteID == row.Subject {
					row.Matches = append(row.Matches, resource.ID)
				}
			}
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func applyLegacyMetaCutover(ctx context.Context, tx *sql.Tx, cutover *legacyMetaCutover) error {
	if cutover == nil {
		return nil
	}
	// Use the same lock as legacy OAuth account persistence, including reconnects.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, cutover.Owner+":"+cutover.Kind); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS agent_connections.cowork_social_migrations (
		owner_id text NOT NULL,kind text NOT NULL CHECK(kind IN ('instagram','facebook')),social_subject text NOT NULL,
		legacy_connection_id text NOT NULL,cowork_account_id text NOT NULL,migrated_at timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY(owner_id,kind,social_subject))`); err != nil {
		return err
	}
	var subject string
	if err := tx.QueryRowContext(ctx, `SELECT social_subject FROM agent_connections.connections WHERE owner_id=$1 AND kind=$2 AND id=$3 FOR UPDATE`, cutover.Owner, cutover.Kind, cutover.LegacyID).Scan(&subject); err != nil || subject != cutover.Subject {
		return errors.New("Legacy Meta connection changed before migration")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_connections.cowork_social_migrations(owner_id,kind,social_subject,legacy_connection_id,cowork_account_id)
		VALUES($1,$2,$3,$4,$5)`, cutover.Owner, cutover.Kind, cutover.Subject, cutover.LegacyID, cutover.AccountID); err != nil {
		return err
	}
	// The old grants and agent credentials are foreign-key cascades. This
	// deletion is committed atomically with the new Cowork grant and event.
	_, err := tx.ExecContext(ctx, `DELETE FROM agent_connections.connections WHERE owner_id=$1 AND kind=$2 AND id=$3 AND social_subject=$4`, cutover.Owner, cutover.Kind, cutover.LegacyID, cutover.Subject)
	return err
}

func migrateLegacyMeta(w http.ResponseWriter, r *http.Request, d *database, account Account, space *Workspace, client composioClient, legacyID, resourceID, agentID string) bool {
	owner := legacyMetaOwner(space, account)
	if owner == "" {
		fail(w, 403, "The original workspace owner must authorize migration of legacy Meta credentials.")
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	legacy, err := legacyMetaAccounts(ctx, space, account)
	if err != nil {
		fail(w, 503, "Legacy Meta migration storage is unavailable.")
		return false
	}
	var selected *legacyMetaAccount
	for i := range legacy {
		if legacy[i].ID == legacyID {
			selected = &legacy[i]
			break
		}
	}
	connection, resource := socialResourceByID(space, resourceID)
	agent, active := space.agent(agentID)
	if selected == nil || resource == nil || !active || agent.ID == "" || agent.Role != "Social Media" ||
		!slices.Contains(selected.Matches, resourceID) || selected.Kind != connection.Platform || selected.Subject != resource.RemoteID ||
		connection.Status != "active" || resource.Unavailable || (resource.AgentID != "" && resource.AgentID != agent.ID) {
		fail(w, 409, "Select a newly authorized Composio account with the same verified Meta account identity.")
		return false
	}
	for _, other := range space.SocialConnections {
		if other.ID == connection.ID || other.Platform != connection.Platform || other.Status == "revoked" {
			continue
		}
		for _, candidate := range other.Resources {
			if candidate.RemoteID == resource.RemoteID && candidate.AgentID != "" && !candidate.Unavailable {
				fail(w, 409, "Remove the other active Composio grant before migrating this account.")
				return false
			}
		}
	}
	if client.active(ctx, space.ID, *connection) != nil {
		fail(w, 502, "Composio authorization could not be verified. Your existing Meta connection is still available.")
		return false
	}
	posts, postErr := client.read(ctx, space.ID, *connection, *resource, "posts", 1)
	if postErr != nil || posts == nil {
		fail(w, 502, "Composio could not read the matching account's published posts. Your existing Meta connection is still available.")
		return false
	}
	profile, profileErr := client.read(ctx, space.ID, *connection, *resource, "account", 1)
	resource.PostsVerified = true
	resource.AccountVerified = profileErr == nil && len(socialObject(profile)) > 0
	resource.AgentID = agent.ID
	for i := range space.Agents {
		space.Agents[i].ConnectionIDs = slices.DeleteFunc(space.Agents[i].ConnectionIDs, func(id string) bool { return id == legacyID })
	}
	d.legacyMetaCutover = &legacyMetaCutover{owner, selected.Kind, selected.Subject, selected.ID, resource.ID}
	legacyRef := hashToken(space.ID + ":" + selected.ID)
	d.trackUser("legacy_social_connection_migrated", legacyRef, space, account, agent.ID, "", "web", resource.ID,
		map[string]any{"platform": connection.Platform, "account_id": resource.ID, "connection_id": connection.ID, "legacy_connection_ref": legacyRef})
	d.trackUser("social_grant_changed", key(), space, account, agent.ID, "", "web", resource.ID, map[string]any{"platform": connection.Platform, "connector": "composio", "account_id": resource.ID, "grant_id": hashToken(resource.ID + ":" + agent.ID), "decision": "granted", "operation_classes": []string{"read"}, "reason_code": "legacy_migration"})
	return saveTaskChange(w, d, "Could not migrate the legacy account. Its previous connection has been preserved.")
}
