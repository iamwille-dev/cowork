package cowork

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const socialMetricSchema = `
CREATE TABLE IF NOT EXISTS cowork_social_metric_observations (
    workspace_id text NOT NULL,
    account_id text NOT NULL,
    post_ref text NOT NULL DEFAULT '',
    read_id text NOT NULL,
    observed_at timestamptz NOT NULL,
    platform text NOT NULL,
    metrics jsonb NOT NULL,
    coverage text NOT NULL,
    PRIMARY KEY(read_id,post_ref)
);
CREATE INDEX IF NOT EXISTS cowork_social_metrics_latest ON cowork_social_metric_observations(workspace_id,account_id,post_ref,observed_at DESC);
`

type socialReadRef struct {
	Workspace, Connection, Account, Agent, Kind, Value string
	Limit                                              int
	Expires                                            int64
}

func socialRefCipher() cipher.AEAD {
	block, err := aes.NewCipher(signWorkerSession("social-read-reference"))
	if err != nil {
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return aead
}

func issueSocialRef(grant socialTurnGrant, connection socialConnection, resource socialResource, kind, value string, limit int) string {
	ref := socialReadRef{grant.WorkspaceID, connection.ID, resource.ID, grant.AgentID, kind, value, limit, time.Now().Add(24 * time.Hour).Unix()}
	raw, _ := json.Marshal(ref)
	aead := socialRefCipher()
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return ""
	}
	sealed := aead.Seal(nonce, nonce, raw, []byte("cowork-social-ref"))
	return base64.RawURLEncoding.EncodeToString(sealed)
}

func verifySocialRef(token string, grant socialTurnGrant, connection socialConnection, resource socialResource, kind string) (socialReadRef, bool) {
	var ref socialReadRef
	if len(token) > 8192 {
		return ref, false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	aead := socialRefCipher()
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return ref, false
	}
	raw, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte("cowork-social-ref"))
	ok := err == nil && json.Unmarshal(raw, &ref) == nil && ref.Workspace == grant.WorkspaceID && ref.Connection == connection.ID &&
		ref.Account == resource.ID && ref.Agent == grant.AgentID && ref.Kind == kind && ref.Expires >= time.Now().Unix() && ref.Value != ""
	return ref, ok
}

func (c composioClient) postMetrics(ctx context.Context, workspace string, connection socialConnection, resource socialResource, id string) (map[string]any, error) {
	if !socialRemoteID.MatchString(id) {
		return nil, errors.New("Invalid post ID")
	}
	switch connection.Platform {
	case "instagram":
		data, err := c.proxy(ctx, workspace, connection, "GET", instagramGraph+id, []proxyParameter{query("fields", "id,like_count,comments_count")}, nil)
		if err != nil || socialString(data["id"]) != id {
			return nil, errors.New("Post unavailable")
		}
		metrics := socialFields(data, "like_count", "comments_count")
		insights, err := c.proxy(ctx, workspace, connection, "GET", instagramGraph+id+"/insights", []proxyParameter{query("metric", "reach,saved,shares,views")}, nil)
		if err == nil {
			addGraphInsights(metrics, insights)
		}
		return metrics, nil
	case "facebook":
		data, err := c.proxy(ctx, workspace, connection, "GET", facebookGraph+id, []proxyParameter{query("fields", "id,reactions.limit(0).summary(true),comments.limit(0).summary(true),shares")}, nil)
		if err != nil || socialString(data["id"]) != id {
			return nil, errors.New("Post unavailable")
		}
		metrics := map[string]any{}
		for _, field := range []string{"reactions", "comments"} {
			if n, ok := socialObject(socialObject(data[field])["summary"])["total_count"].(json.Number); ok {
				metrics[field+"_count"] = n
			}
		}
		if n, ok := socialObject(data["shares"])["count"].(json.Number); ok {
			metrics["share_count"] = n
		}
		insights, err := c.proxy(ctx, workspace, connection, "GET", facebookGraph+id+"/insights", []proxyParameter{query("metric", "post_impressions_unique,post_clicks")}, nil)
		if err == nil {
			addGraphInsights(metrics, insights)
		}
		return metrics, nil
	case "tiktok":
		user, err := c.proxy(ctx, workspace, connection, "GET", tiktokAPI+"user/info/", []proxyParameter{query("fields", "open_id,display_name")}, nil)
		if err != nil || socialString(socialObject(socialObject(user["data"])["user"])["open_id"]) != resource.RemoteID {
			return nil, errSocialInactive
		}
		data, err := c.proxy(ctx, workspace, connection, "POST", tiktokAPI+"video/query/", []proxyParameter{query("fields", "id,view_count,like_count,comment_count,share_count")}, map[string]any{"filters": map[string]any{"video_ids": []string{id}}})
		if err != nil {
			return nil, err
		}
		for _, value := range socialArray(socialObject(data["data"])["videos"]) {
			row := socialObject(value)
			if socialString(row["id"]) == id {
				return socialFields(row, "view_count", "like_count", "comment_count", "share_count"), nil
			}
		}
	case "linkedin":
		field, property := "shares", "share"
		if strings.HasPrefix(id, "urn:li:ugcPost:") {
			field, property = "ugcPosts", "ugcPost"
		} else if !strings.HasPrefix(id, "urn:li:share:") {
			return nil, errors.New("Unsupported LinkedIn post ID")
		}
		params := append(linkedinHeaders(), query("q", "organizationalEntity"), query("organizationalEntity", resource.RemoteID), query(field+"[0]", id))
		data, err := c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"organizationalEntityShareStatistics", params, nil)
		if err != nil {
			return nil, err
		}
		for _, value := range socialArray(data["elements"]) {
			row := socialObject(value)
			if socialString(row[property]) == id && socialString(row["organizationalEntity"]) == resource.RemoteID {
				return socialFields(socialObject(row["totalShareStatistics"]), "clickCount", "commentCount", "impressionCount", "likeCount", "shareCount", "uniqueImpressionsCount"), nil
			}
		}
	}
	return nil, errors.New("Post metrics unavailable")
}

func addGraphInsights(metrics map[string]any, data map[string]any) {
	for _, value := range socialArray(data["data"]) {
		row := socialObject(value)
		name := socialString(row["name"])
		if _, allowed := metricNames[name]; !allowed {
			continue
		}
		values := socialArray(row["values"])
		if len(values) > 0 {
			if n, ok := socialObject(values[len(values)-1])["value"].(json.Number); ok {
				metrics[name] = n
			}
		}
	}
}

// Keep provider definitions distinct. Values are cumulative observations at the time of the read.
var metricNames = map[string]string{
	"followers_count": "followers", "follower_count": "followers", "follows_count": "following", "following_count": "following",
	"media_count": "published_media", "video_count": "published_videos", "fan_count": "page_fans", "likes_count": "account_likes",
	"lifetime_page_views": "lifetime_page_views", "like_count": "likes", "likeCount": "likes", "comments_count": "comments",
	"comment_count": "comments", "commentCount": "comments", "reactions_count": "reactions", "share_count": "shares", "shareCount": "shares",
	"view_count": "video_views", "views": "views", "reach": "reach", "saved": "saves", "shares": "shares",
	"post_impressions_unique": "unique_post_impressions", "post_clicks": "post_clicks", "impressionCount": "impressions",
	"uniqueImpressionsCount": "unique_impressions", "clickCount": "clicks",
}

func normalizedSocialMetrics(data map[string]any) map[string]json.Number {
	metrics := map[string]json.Number{}
	for field, name := range metricNames {
		if number, ok := data[field].(json.Number); ok {
			if _, err := strconv.ParseInt(number.String(), 10, 64); err == nil {
				metrics[name] = number
			}
		}
	}
	return metrics
}

type socialObservation struct {
	PostRef    string
	ObservedAt time.Time
	Metrics    map[string]json.Number
	Coverage   string
}

func saveSocialRead(d *database, workspace, account, platform, readID string, observations []socialObservation) error {
	if d.trackingErr != nil {
		return d.trackingErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := storage.connect(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, observation := range observations {
		if len(observation.Metrics) == 0 {
			continue
		}
		raw, err := json.Marshal(observation.Metrics)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO cowork_social_metric_observations(workspace_id,account_id,post_ref,read_id,observed_at,platform,metrics,coverage)
		 VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8) ON CONFLICT DO NOTHING`, workspace, account, observation.PostRef, readID, observation.ObservedAt, platform, string(raw), observation.Coverage); err != nil {
			return err
		}
	}
	if err := writeTrackingEvents(ctx, tx, d.trackingEvents); err != nil {
		return err
	}
	return tx.Commit()
}

func metricPostRef(workspace, account, remote string) string {
	return hashToken(workspace + ":" + account + ":" + remote)
}

func socialAnalytics(w http.ResponseWriter, r *http.Request, space *Workspace, admin ...bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	db, err := storage.connect(ctx)
	if err != nil {
		fail(w, 500, "Could not load analytics.")
		return
	}
	accounts := []map[string]any{}
	for _, connection := range space.SocialConnections {
		if connection.Status != "active" {
			continue
		}
		for _, resource := range connection.Resources {
			agent, active := space.agent(resource.AgentID)
			if resource.AgentID == "" || !active || agent.Role != "Social Media" || resource.Unavailable || (!resource.AccountVerified && !resource.PostsVerified) {
				continue
			}
			rows, err := db.QueryContext(ctx, `SELECT post_ref,observed_at,metrics,coverage FROM (
			 SELECT DISTINCT ON(post_ref) post_ref,observed_at,metrics,coverage FROM cowork_social_metric_observations
			 WHERE workspace_id=$1 AND account_id=$2 ORDER BY post_ref,observed_at DESC,read_id DESC
			) s ORDER BY (post_ref='') DESC,observed_at DESC LIMIT 21`, space.ID, resource.ID)
			if err != nil {
				fail(w, 500, "Could not load analytics.")
				return
			}
			observations := []socialObservation{}
			for rows.Next() {
				var observation socialObservation
				var raw []byte
				if err = rows.Scan(&observation.PostRef, &observation.ObservedAt, &raw, &observation.Coverage); err != nil {
					break
				}
				if err = json.Unmarshal(raw, &observation.Metrics); err != nil {
					break
				}
				if observation.PostRef == "" && !resource.AccountVerified || observation.PostRef != "" && !resource.PostsVerified {
					continue
				}
				observations = append(observations, observation)
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
			if err != nil {
				fail(w, 500, "Could not load analytics.")
				return
			}
			accounts = append(accounts, map[string]any{"id": resource.ID, "platform": connection.Platform, "label": resource.Label, "agent": agent.Name, "observations": observations})
		}
	}
	result := map[string]any{"accounts": accounts}
	if len(admin) > 0 && admin[0] {
		activity, err := workspaceTrackingSummary(ctx, db, space.ID)
		if err != nil {
			fail(w, 500, "Could not load workspace activity.")
			return
		}
		result["activity"] = activity
		incidents := []map[string]any{}
		for _, incident := range space.SafetyIncidents {
			if incident.ResolvedAt == nil {
				incidents = append(incidents, map[string]any{"id": incident.ID, "severity": incident.Severity, "class": incident.Class, "reason": incident.Reason, "openedAt": incident.OpenedAt})
			}
		}
		result["incidents"] = incidents
		qualityRows, err := db.QueryContext(ctx, `SELECT DISTINCT ON(envelope->'properties'->>'check_name') envelope->'properties'
			FROM cowork_tracking_outbox WHERE workspace_id=$1 AND event_name='data_quality_check_completed'
			ORDER BY envelope->'properties'->>'check_name',occurred_at DESC`, space.ID)
		if err != nil {
			fail(w, 500, "Could not load tracking quality.")
			return
		}
		quality := []json.RawMessage{}
		for qualityRows.Next() {
			var properties json.RawMessage
			if err = qualityRows.Scan(&properties); err != nil {
				break
			}
			quality = append(quality, properties)
		}
		if err == nil {
			err = qualityRows.Err()
		}
		qualityRows.Close()
		if err != nil {
			fail(w, 500, "Could not load tracking quality.")
			return
		}
		result["quality"] = quality
	}
	jsonReply(w, 200, result)
}
