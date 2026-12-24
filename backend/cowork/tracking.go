package cowork

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

//go:embed tracking_registry.json
var trackingRegistryJSON []byte

type trackingProperty struct {
	Type     string            `json:"type"`
	Required bool              `json:"required"`
	Enum     []string          `json:"enum"`
	Items    *trackingProperty `json:"items"`
}

type trackingDefinition struct {
	Version    int                         `json:"schema_version"`
	Source     string                      `json:"source"`
	Properties map[string]trackingProperty `json:"properties"`
}

var trackingRegistry = func() map[string]trackingDefinition {
	var result map[string]trackingDefinition
	if err := json.Unmarshal(trackingRegistryJSON, &result); err != nil {
		panic("Invalid Cowork tracking registry")
	}
	return result
}()

// Domain events are persisted with state changes. The registry only permits
// opaque IDs, bounded codes, dates, booleans and numeric values.
var trackingString = regexp.MustCompile(`^[A-Za-z0-9_:.+/-]{1,200}$`)

func validTrackingProperty(def trackingProperty, value any) bool {
	switch def.Type {
	case "string":
		v, ok := value.(string)
		return ok && trackingString.MatchString(v) && (len(def.Enum) == 0 || slices.Contains(def.Enum, v))
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "integer", "number":
		switch v := value.(type) {
		case int:
			return v >= 0
		case int64:
			return v >= 0
		case float64:
			return def.Type == "number" && v >= 0
		default:
			return false
		}
	case "array":
		items, ok := value.([]string)
		if !ok || def.Items == nil || len(items) > 100 {
			return false
		}
		for _, item := range items {
			if !validTrackingProperty(*def.Items, item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

type trackingContext struct {
	Workspace, Agent, Conversation, Channel, ActorType, Actor, Correlation string
}

type trackingEvent struct {
	ID           string         `json:"event_id"`
	Name         string         `json:"event_name"`
	Version      int            `json:"schema_version"`
	OccurredAt   time.Time      `json:"occurred_at"`
	ReceivedAt   time.Time      `json:"received_at"`
	Environment  string         `json:"environment"`
	Test         bool           `json:"is_test"`
	Source       string         `json:"source"`
	ActorType    string         `json:"actor_type"`
	Actor        *string        `json:"actor_id"`
	Workspace    *string        `json:"workspace_id"`
	Agent        *string        `json:"agent_id"`
	Brand        *string        `json:"brand_id"`
	Conversation *string        `json:"conversation_id"`
	Channel      *string        `json:"channel"`
	Correlation  *string        `json:"correlation_id"`
	Properties   map[string]any `json:"properties"`
}

func nullableTrackingValue(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func trackingEnvironment() (string, bool) {
	environment := os.Getenv("COWORK_ANALYTICS_ENVIRONMENT")
	if environment != "production" && environment != "test" {
		environment = "staging"
	}
	return environment, environment != "production" || os.Getenv("COWORK_ANALYTICS_TEST") == "1"
}

func newTrackingEvent(name, logicalID string, ctx trackingContext, properties map[string]any) (trackingEvent, error) {
	def, ok := trackingRegistry[name]
	if !ok || ctx.Workspace == "" || logicalID == "" || ctx.Correlation == "" {
		return trackingEvent{}, errors.New("Unknown event or incomplete tracking context")
	}
	for _, value := range []string{ctx.Workspace, ctx.Agent, ctx.Conversation, ctx.Actor, ctx.Correlation} {
		if value != "" && !trackingString.MatchString(value) {
			return trackingEvent{}, errors.New("Invalid opaque tracking identifier")
		}
	}
	if !slices.Contains([]string{"user", "agent", "system"}, ctx.ActorType) || ctx.Actor == "" ||
		ctx.Channel != "" && !slices.Contains([]string{"web", "slack", "telegram", "sms"}, ctx.Channel) {
		return trackingEvent{}, errors.New("Invalid tracking actor or channel")
	}
	for key, value := range properties {
		property, ok := def.Properties[key]
		if !ok || !validTrackingProperty(property, value) {
			return trackingEvent{}, fmt.Errorf("Invalid tracking property %s for %s", key, name)
		}
	}
	for key, property := range def.Properties {
		if _, ok := properties[key]; property.Required && !ok {
			return trackingEvent{}, fmt.Errorf("Missing tracking property %s for %s", key, name)
		}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	environment, isTest := trackingEnvironment()
	return trackingEvent{
		ID:   uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join([]string{"cowork", ctx.Workspace, name, logicalID}, "\x00"))).String(),
		Name: name, Version: def.Version, OccurredAt: now, ReceivedAt: now, Environment: environment,
		Test: isTest, Source: def.Source, ActorType: ctx.ActorType, Actor: nullableTrackingValue(ctx.Actor),
		Workspace: nullableTrackingValue(ctx.Workspace), Agent: nullableTrackingValue(ctx.Agent),
		Conversation: nullableTrackingValue(ctx.Conversation), Channel: nullableTrackingValue(ctx.Channel),
		Correlation: nullableTrackingValue(ctx.Correlation), Properties: properties,
	}, nil
}

func (d *database) track(name, logicalID string, ctx trackingContext, properties map[string]any) {
	event, err := newTrackingEvent(name, logicalID, ctx, properties)
	if err != nil {
		d.trackingErr = err
		return
	}
	d.trackingEvents = append(d.trackingEvents, event)
}

func (d *database) trackUser(name, logicalID string, space *Workspace, account Account, agent, thread, channel, correlation string, properties map[string]any) {
	d.track(name, logicalID, trackingContext{space.ID, agent, thread, channel, "user", account.ID, correlation}, properties)
}

func (d *database) trackSystem(name, logicalID string, space *Workspace, agent, thread, channel, correlation string, properties map[string]any) {
	d.track(name, logicalID, trackingContext{space.ID, agent, thread, channel, "system", "worker:" + space.ID, correlation}, properties)
}

const trackingSchema = `
CREATE TABLE IF NOT EXISTS cowork_tracking_outbox (
	event_id uuid PRIMARY KEY,
	workspace_id text NOT NULL,
	event_name text NOT NULL,
	occurred_at timestamptz NOT NULL,
	envelope jsonb NOT NULL,
	status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sending','delivered','failed')),
	attempts integer NOT NULL DEFAULT 0,
	next_attempt_at timestamptz NOT NULL DEFAULT now(),
	lease_until timestamptz,
	delivered_at timestamptz,
	error_code text
);
CREATE INDEX IF NOT EXISTS cowork_tracking_pending_idx ON cowork_tracking_outbox (next_attempt_at) WHERE status IN ('pending','sending');
CREATE INDEX IF NOT EXISTS cowork_tracking_workspace_idx ON cowork_tracking_outbox (workspace_id, occurred_at DESC);
`

func writeTrackingEvents(ctx context.Context, tx *sql.Tx, events []trackingEvent) error {
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO cowork_tracking_outbox(event_id,workspace_id,event_name,occurred_at,envelope)
			VALUES($1,$2,$3,$4,$5::jsonb) ON CONFLICT(event_id) DO NOTHING`,
			event.ID, *event.Workspace, event.Name, event.OccurredAt, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func saveTracking(d *database) error {
	if d.trackingErr != nil {
		return d.trackingErr
	}
	if len(d.trackingEvents) == 0 {
		return nil
	}
	db, err := storage.connect(context.Background())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeTrackingEvents(ctx, tx, d.trackingEvents); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.trackingEvents = nil
	return nil
}

type posthogConfig struct {
	Endpoint, Token string
}

func configuredPosthog() (posthogConfig, bool) {
	host, err := url.Parse(strings.TrimRight(strings.TrimSpace(os.Getenv("POSTHOG_HOST")), "/"))
	token := strings.TrimSpace(os.Getenv("POSTHOG_PROJECT_TOKEN"))
	if err != nil || host.Scheme != "https" || host.Hostname() == "" || host.User != nil ||
		host.Path != "" || host.RawQuery != "" || host.Fragment != "" || token == "" {
		return posthogConfig{}, false
	}
	return posthogConfig{host.String() + "/i/v1/analytics/events", token}, true
}

type claimedTrackingEvent struct {
	Event    trackingEvent
	Attempts int
}

func claimTrackingEvents(ctx context.Context, db *sql.DB) ([]claimedTrackingEvent, error) {
	rows, err := db.QueryContext(ctx, `
		WITH batch AS (
			SELECT event_id FROM cowork_tracking_outbox
			WHERE (status='pending' AND next_attempt_at <= now()) OR (status='sending' AND lease_until <= now())
			ORDER BY occurred_at LIMIT 50 FOR UPDATE SKIP LOCKED
		)
		UPDATE cowork_tracking_outbox AS outbox
		SET status='sending', attempts=attempts+1, lease_until=now()+interval '60 seconds'
		FROM batch WHERE outbox.event_id=batch.event_id
		RETURNING outbox.envelope, outbox.attempts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []claimedTrackingEvent
	for rows.Next() {
		var entry claimedTrackingEvent
		var raw []byte
		if err := rows.Scan(&raw, &entry.Attempts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &entry.Event); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

type posthogResult struct {
	Result string `json:"result"`
}

func sendTrackingEvents(ctx context.Context, config posthogConfig, events []claimedTrackingEvent, client *http.Client) (map[string]posthogResult, error) {
	if len(events) == 0 {
		return nil, nil
	}
	batch := make([]map[string]any, 0, len(events))
	for _, entry := range events {
		event := entry.Event
		properties := make(map[string]any, len(event.Properties)+14)
		for key, value := range event.Properties {
			properties[key] = value
		}
		properties["event_id"] = event.ID
		properties["received_at"] = event.ReceivedAt.Format("2006-01-02T15:04:05.000Z07:00")
		properties["schema_version"] = event.Version
		properties["environment"] = event.Environment
		properties["is_test"] = event.Test
		properties["source"] = event.Source
		properties["actor_type"] = event.ActorType
		properties["actor_id"] = event.Actor
		properties["workspace_id"] = event.Workspace
		properties["agent_id"] = event.Agent
		properties["brand_id"] = event.Brand
		properties["conversation_id"] = event.Conversation
		properties["channel"] = event.Channel
		properties["correlation_id"] = event.Correlation
		groups := map[string]string{"workspace": *event.Workspace}
		if event.Brand != nil {
			groups["brand"] = *event.Brand
		}
		properties["$groups"] = groups
		batch = append(batch, map[string]any{
			"event": event.Name, "uuid": event.ID, "distinct_id": *event.Actor, "timestamp": event.OccurredAt.Format("2006-01-02T15:04:05.000Z07:00"),
			"options": map[string]bool{"process_person_profile": event.ActorType == "user", "disable_skew_correction": true}, "properties": properties,
		})
	}
	now := time.Now().UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00")
	raw, err := json.Marshal(map[string]any{"created_at": now, "batch": batch})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+config.Token)
	req.Header.Set("User-Agent", "cowork-backend/1.0")
	req.Header.Set("PostHog-Sdk-Info", "cowork-backend/1.0")
	req.Header.Set("PostHog-Request-Id", uuid.NewString())
	req.Header.Set("PostHog-Attempt", "1")
	req.Header.Set("PostHog-Request-Timestamp", now)
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Tracking delivery unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Tracking delivery returned HTTP %d", res.StatusCode)
	}
	var result struct {
		Results map[string]posthogResult `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result); err != nil || result.Results == nil {
		return nil, errors.New("Tracking delivery did not return acknowledgements")
	}
	return result.Results, nil
}

func finishTrackingEvents(ctx context.Context, db *sql.DB, events []claimedTrackingEvent, results map[string]posthogResult) error {
	for _, entry := range events {
		status, code := "pending", "delivery_unconfirmed"
		switch results[entry.Event.ID].Result {
		case "ok", "warning":
			status, code = "delivered", ""
		case "drop":
			status, code = "failed", "sink_rejected"
		}
		if status == "pending" && entry.Attempts >= 8 {
			status, code = "failed", "retry_exhausted"
		}
		if err := finishTrackingEvent(ctx, db, entry, status, code); err != nil {
			return err
		}
	}
	return nil
}

func finishTrackingEvent(ctx context.Context, db *sql.DB, entry claimedTrackingEvent, status, code string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	delay := time.Duration(1<<min(entry.Attempts, 8)) * time.Second
	result, err := tx.ExecContext(ctx, `
		UPDATE cowork_tracking_outbox
		SET status=$3,error_code=NULLIF($4,''),lease_until=NULL,next_attempt_at=now()+($5::bigint*interval '1 second'),
			delivered_at=CASE WHEN $3='delivered' THEN now() ELSE NULL END
		WHERE event_id=$1 AND attempts=$2 AND status='sending'`,
		entry.Event.ID, entry.Attempts, status, code, int64(delay/time.Second))
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 && status == "failed" && entry.Event.Name != "event_delivery_failed" {
		workspace := *entry.Event.Workspace
		event, err := newTrackingEvent("event_delivery_failed", entry.Event.ID, trackingContext{
			Workspace: workspace, ActorType: "system", Actor: "worker:" + workspace, Correlation: entry.Event.ID,
		}, map[string]any{"event_name": entry.Event.Name, "error_code": code})
		if err != nil {
			return err
		}
		if err := writeTrackingEvents(ctx, tx, []trackingEvent{event}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func init() {
	if _, configured := configuredPosthog(); configured && strings.TrimSpace(os.Getenv("DATABASE_URL")) != "" {
		go dispatchTrackingEvents()
	}
}

func dispatchTrackingEvents() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for range ticker.C {
		config, ok := configuredPosthog()
		if !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		db, err := storage.connect(ctx)
		if err == nil {
			var batch []claimedTrackingEvent
			batch, err = claimTrackingEvents(ctx, db)
			if err == nil && len(batch) > 0 {
				results, _ := sendTrackingEvents(ctx, config, batch, client)
				err = finishTrackingEvents(ctx, db, batch, results)
			}
		}
		if err != nil {
			log.Print("Cowork tracking outbox could not advance")
		}
		cancel()
	}
}

type trackingSummary struct {
	ConnectAttempts, Connected, ReadsSucceeded, ReadsPartial, ReadsFailed, ReadsBlocked int
	CrossChannelMessages, SlackDeliveriesConfirmed                                      int
	Pending, Delivered, Failed                                                          int
	ExportConfigured                                                                    bool
}

func workspaceTrackingSummary(ctx context.Context, db *sql.DB, workspace string) (trackingSummary, error) {
	var summary trackingSummary
	_, summary.ExportConfigured = configuredPosthog()
	err := db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE event_name='integration_connect_started'),
		count(*) FILTER (WHERE event_name='integration_connected'),
		count(*) FILTER (WHERE event_name='social_read_completed' AND envelope->'properties'->>'status'='succeeded'),
		count(*) FILTER (WHERE event_name='social_read_completed' AND envelope->'properties'->>'status'='partial'),
		count(*) FILTER (WHERE event_name='social_read_completed' AND envelope->'properties'->>'status'='failed'),
		count(*) FILTER (WHERE event_name='social_read_completed' AND envelope->'properties'->>'status'='blocked'),
		count(*) FILTER (WHERE event_name='cross_channel_conversation_continued'),
		count(*) FILTER (WHERE event_name='message_delivery_updated' AND envelope->'properties'->>'status'='confirmed')
	FROM cowork_tracking_outbox WHERE workspace_id=$1 AND occurred_at>=now()-interval '7 days'`, workspace).Scan(
		&summary.ConnectAttempts, &summary.Connected, &summary.ReadsSucceeded, &summary.ReadsPartial, &summary.ReadsFailed, &summary.ReadsBlocked,
		&summary.CrossChannelMessages, &summary.SlackDeliveriesConfirmed)
	if err != nil {
		return summary, err
	}
	err = db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE status IN ('pending','sending')),count(*) FILTER(WHERE status='delivered'),count(*) FILTER(WHERE status='failed')
	FROM cowork_tracking_outbox WHERE workspace_id=$1`, workspace).Scan(&summary.Pending, &summary.Delivered, &summary.Failed)
	return summary, err
}
