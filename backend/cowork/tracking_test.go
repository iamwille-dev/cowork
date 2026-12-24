package cowork

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTrackingOutboxCommitsWithStateAndAcknowledgesEvents(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key()}
	member := Account{ID: key(), Workspace: space.ID}
	d.Workspaces[space.ID] = space
	contextData := trackingContext{space.ID, "social-media", "thread", "web", "user", member.ID, "thread"}
	properties := map[string]any{"audience_type": "shared_team", "origin_channel": "web", "creation_type": "new"}
	event, err := newTrackingEvent("conversation_created", "thread", contextData, properties)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := newTrackingEvent("conversation_created", "thread", contextData, properties)
	if err != nil || replay.ID != event.ID {
		t.Fatal("Event identity was not stable", err)
	}
	if _, err := newTrackingEvent("conversation_created", "thread", contextData, map[string]any{"text": "private caption"}); err == nil {
		t.Fatal("Undeclared text was accepted")
	}
	d.trackingEvents = []trackingEvent{event, replay}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := storage.db.QueryRow("SELECT count(*) FROM cowork_tracking_outbox").Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox count %d: %v", count, err)
	}
	batch, err := claimTrackingEvents(context.Background(), storage.db)
	if err != nil || len(batch) != 1 || batch[0].Attempts != 1 {
		t.Fatalf("claim %v: %v", batch, err)
	}
	if other, err := claimTrackingEvents(context.Background(), storage.db); err != nil || len(other) != 0 {
		t.Fatalf("Concurrent claim %v: %v", other, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("Incorrect sink authorization")
		}
		var body struct {
			Batch []struct {
				UUID       string
				Properties map[string]any
				Timestamp  string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Batch) != 1 {
			t.Errorf("Invalid capture batch: %v", err)
			w.WriteHeader(400)
			return
		}
		if got := body.Batch[0]; got.UUID != event.ID || got.Properties["workspace_id"] != space.ID || !strings.Contains(got.Timestamp, ".") {
			t.Errorf("Incorrect event: %#v", got)
		}
		jsonReply(w, 200, map[string]any{"results": map[string]any{event.ID: map[string]string{"result": "ok"}}})
	}))
	defer server.Close()
	results, err := sendTrackingEvents(context.Background(), posthogConfig{server.URL, "test-token"}, batch, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := finishTrackingEvents(context.Background(), storage.db, batch, results); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := storage.db.QueryRow("SELECT status FROM cowork_tracking_outbox WHERE event_id=$1", event.ID).Scan(&status); err != nil || status != "delivered" {
		t.Fatalf("delivery %s: %v", status, err)
	}

	stale, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storage.db.Exec("UPDATE cowork_storage_revision SET revision=revision+1 WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	stale.track("conversation_created", "other", contextData, properties)
	if err := save(stale); err == nil {
		t.Fatal("Stale state commit succeeded")
	}
	if err := storage.db.QueryRow("SELECT count(*) FROM cowork_tracking_outbox").Scan(&count); err != nil || count != 1 {
		t.Fatalf("Rolled-back event persisted: %d: %v", count, err)
	}
}

func TestTrackingRetryPreservesEventIdentity(t *testing.T) {
	useTestPostgres(t)
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	space := &Workspace{ID: key()}
	member := Account{ID: key()}
	d.trackUser("conversation_created", "thread", space, member, "social-media", "thread", "web", "thread", map[string]any{"audience_type": "shared_team", "origin_channel": "web", "creation_type": "new"})
	if err := saveTracking(d); err != nil {
		t.Fatal(err)
	}
	batch, err := claimTrackingEvents(context.Background(), storage.db)
	if err != nil || len(batch) != 1 {
		t.Fatal("Missing event", err)
	}
	if err := finishTrackingEvents(context.Background(), storage.db, batch, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.db.Exec("UPDATE cowork_tracking_outbox SET next_attempt_at=$1", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	retried, err := claimTrackingEvents(context.Background(), storage.db)
	if err != nil || len(retried) != 1 || retried[0].Event.ID != batch[0].Event.ID || retried[0].Attempts != 2 {
		t.Fatalf("Bad retry: %v %v", retried, err)
	}
}
