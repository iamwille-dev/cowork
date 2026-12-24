package cowork

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var socialPlatforms = []string{"instagram", "facebook", "tiktok", "linkedin"}
var composioID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,120}$`)
var socialRemoteID = regexp.MustCompile(`^[A-Za-z0-9_:-]{1,200}$`)

type composioClient struct {
	key, base string
	http      *http.Client
}

func configuredComposio() composioClient {
	return composioClient{
		key: strings.TrimSpace(os.Getenv("COMPOSIO_API_KEY")), base: "https://backend.composio.dev/api/v3.1",
		http: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func socialAuthConfig(platform string) string {
	for _, kind := range socialPlatforms {
		if kind == platform {
			id := strings.TrimSpace(os.Getenv("COMPOSIO_" + strings.ToUpper(kind) + "_AUTH_CONFIG_ID"))
			if composioID.MatchString(id) {
				return id
			}
		}
	}
	return ""
}

func composioUser(workspace string) string { return "cowork_workspace_" + workspace }

type composioError struct{ status int }

func (err composioError) Error() string {
	return fmt.Sprintf("Composio request failed (%d)", err.status)
}

func (c composioClient) request(ctx context.Context, method, path string, body, result any) error {
	if c.key == "" {
		return errors.New("Composio is not configured")
	}
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("x-api-key", c.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("Composio is unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return composioError{res.StatusCode}
	}
	if result == nil {
		return nil
	}
	decoder := json.NewDecoder(io.LimitReader(res.Body, 2<<20))
	decoder.UseNumber()
	return decoder.Decode(result)
}

type composioLink struct {
	ID  string `json:"connected_account_id"`
	URL string `json:"redirect_url"`
}

func (c composioClient) link(ctx context.Context, workspace, config, callback string) (composioLink, error) {
	var link composioLink
	err := c.request(ctx, "POST", "/connected_accounts/link", map[string]string{
		"user_id": composioUser(workspace), "auth_config_id": config, "callback_url": callback,
	}, &link)
	if err != nil {
		return link, err
	}
	target, err := url.Parse(link.URL)
	if err != nil || target.Scheme != "https" || target.User != nil ||
		(target.Hostname() != "connect.composio.dev" && target.Hostname() != "backend.composio.dev") ||
		!composioID.MatchString(link.ID) {
		return link, errors.New("invalid Composio connection link")
	}
	return link, nil
}

type composioAccount struct {
	ID       string `json:"id"`
	UserID   string `json:"user_id"`
	Status   string `json:"status"`
	Disabled bool   `json:"is_disabled"`
	Toolkit  struct {
		Slug string `json:"slug"`
	} `json:"toolkit"`
	AuthConfig struct {
		ID       string `json:"id"`
		Disabled bool   `json:"is_disabled"`
	} `json:"auth_config"`
}

func (c composioClient) active(ctx context.Context, workspace string, connection socialConnection) error {
	if !composioID.MatchString(connection.RemoteConnectionID) {
		return errors.New("invalid connection")
	}
	var account composioAccount
	if err := c.request(ctx, "GET", "/connected_accounts/"+connection.RemoteConnectionID, nil, &account); err != nil {
		var remote composioError
		if errors.As(err, &remote) && remote.status == http.StatusNotFound {
			return errSocialInactive
		}
		return err
	}
	if account.ID != connection.RemoteConnectionID || account.UserID != composioUser(workspace) ||
		account.AuthConfig.ID != connection.AuthConfigID || account.Toolkit.Slug != connection.Platform ||
		account.Status != "ACTIVE" || account.Disabled || account.AuthConfig.Disabled {
		return errSocialInactive
	}
	return nil
}

var errSocialInactive = errors.New("Reconnect this social account.")

type proxyParameter struct {
	In    string `json:"in"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func query(name, value string) proxyParameter { return proxyParameter{"query", name, value} }

func (c composioClient) proxy(ctx context.Context, workspace string, connection socialConnection, method, endpoint string, params []proxyParameter, body any) (map[string]any, error) {
	// Only fixed provider endpoints constructed in this file reach this method.
	var response struct {
		Status int            `json:"status"`
		Data   map[string]any `json:"data"`
	}
	payload := map[string]any{
		"user_id": composioUser(workspace), "connected_account_id": connection.RemoteConnectionID,
		"endpoint": endpoint, "method": method, "parameters": params,
	}
	if body != nil {
		payload["body"] = body
	}
	if err := c.request(ctx, "POST", "/tools/execute/proxy", payload, &response); err != nil {
		return nil, err
	}
	if response.Status < 200 || response.Status >= 300 || response.Data == nil {
		return nil, composioError{response.Status}
	}
	if failure, ok := response.Data["error"].(map[string]any); ok {
		if code, exists := failure["code"]; exists && code != "ok" && code != json.Number("0") {
			return nil, errors.New("social provider rejected the read")
		}
	}
	return response.Data, nil
}

func (c composioClient) execute(ctx context.Context, workspace string, connection socialConnection, slug string, args map[string]any) (map[string]any, error) {
	var response struct {
		Successful bool           `json:"successful"`
		Data       map[string]any `json:"data"`
	}
	if err := c.request(ctx, "POST", "/tools/execute/"+slug, map[string]any{
		"user_id": composioUser(workspace), "connected_account_id": connection.RemoteConnectionID, "arguments": args,
	}, &response); err != nil {
		return nil, err
	}
	if !response.Successful || response.Data == nil {
		return nil, errors.New("social provider rejected the read")
	}
	return response.Data, nil
}

func socialObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func socialArray(value any) []any {
	items, _ := value.([]any)
	return items
}

func socialString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func socialFields(object map[string]any, fields ...string) map[string]any {
	result := map[string]any{}
	for _, field := range fields {
		// Only scalar approved fields are returned, never tokens or provider URL cursors.
		switch value := object[field].(type) {
		case string, json.Number, bool:
			result[field] = value
		}
	}
	return result
}

func socialList(data map[string]any, name string) []any {
	items := socialArray(data[name])
	if items == nil {
		items = socialArray(socialObject(data["data"])[name])
	}
	return items
}

const instagramGraph = "https://graph.instagram.com/v25.0/"
const facebookGraph = "https://graph.facebook.com/v25.0/"
const tiktokAPI = "https://open.tiktokapis.com/v2/"
const linkedinAPI = "https://api.linkedin.com/rest/"

func linkedinHeaders() []proxyParameter {
	version := strings.TrimSpace(os.Getenv("COMPOSIO_LINKEDIN_API_VERSION"))
	if len(version) != 6 {
		version = "202611"
	}
	return []proxyParameter{{"header", "Linkedin-Version", version}, {"header", "X-Restli-Protocol-Version", "2.0.0"}}
}

func socialResourceFrom(id, label string) (socialResource, bool) {
	if !socialRemoteID.MatchString(id) || strings.TrimSpace(label) == "" {
		return socialResource{}, false
	}
	return socialResource{ID: key(), RemoteID: id, Label: strings.TrimSpace(label)}, true
}

func (c composioClient) discover(ctx context.Context, workspace string, connection socialConnection) ([]socialResource, error) {
	var result []socialResource
	appendResource := func(id, label string) {
		if r, ok := socialResourceFrom(id, label); ok {
			result = append(result, r)
		}
	}
	switch connection.Platform {
	case "instagram":
		data, err := c.proxy(ctx, workspace, connection, "GET", instagramGraph+"me", []proxyParameter{query("fields", "user_id,username")}, nil)
		if err != nil {
			return nil, err
		}
		appendResource(socialString(data["user_id"]), socialString(data["username"]))
	case "facebook":
		data, err := c.proxy(ctx, workspace, connection, "GET", facebookGraph+"me/accounts",
			[]proxyParameter{query("fields", "id,name"), query("limit", "100")}, nil)
		if err != nil {
			return nil, err
		}
		for _, item := range socialArray(data["data"]) {
			page := socialObject(item)
			appendResource(socialString(page["id"]), socialString(page["name"]))
		}
	case "tiktok":
		data, err := c.proxy(ctx, workspace, connection, "GET", tiktokAPI+"user/info/", []proxyParameter{query("fields", "open_id,display_name")}, nil)
		if err != nil {
			return nil, err
		}
		user := socialObject(socialObject(data["data"])["user"])
		appendResource(socialString(user["open_id"]), socialString(user["display_name"]))
	case "linkedin":
		params := append(linkedinHeaders(), query("q", "roleAssignee"), query("role", "ADMINISTRATOR"), query("state", "APPROVED"), query("count", "100"))
		data, err := c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"organizationAcls", params, nil)
		if err != nil {
			return nil, err
		}
		for _, item := range socialArray(data["elements"]) {
			role := socialObject(item)
			if role["role"] != "ADMINISTRATOR" || role["state"] != "APPROVED" {
				continue
			}
			urn := socialString(role["organization"])
			id, ok := strings.CutPrefix(urn, "urn:li:organization:")
			if !ok || !socialRemoteID.MatchString(id) {
				continue
			}
			org, err := c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"organizations/"+id, linkedinHeaders(), nil)
			if err != nil {
				continue
			}
			appendResource(urn, socialString(org["localizedName"]))
		}
	default:
		return nil, errors.New("unsupported social platform")
	}
	if len(result) == 0 {
		return nil, errors.New("No eligible business or creator accounts were returned. Check account permissions.")
	}
	return result, nil
}

// read operates on a server-selected resource. Request input cannot supply a provider
// endpoint, tool slug, or a remote resource identifier.
func (c composioClient) read(ctx context.Context, workspace string, connection socialConnection, resource socialResource, operation string, limit int, cursors ...string) (any, error) {
	if !socialRemoteID.MatchString(resource.RemoteID) {
		return nil, errors.New("invalid social resource")
	}
	if operation != "posts" && operation != "account" {
		return nil, errors.New("unsupported operation")
	}
	if limit < 1 || limit > 20 {
		limit = 10
	}
	count := strconv.Itoa(limit)
	cursor := ""
	if len(cursors) > 0 {
		cursor = cursors[0]
	}
	next := ""
	coverage := "complete"
	var data map[string]any
	var err error
	var items []any
	var fields []string
	switch connection.Platform {
	case "instagram":
		if operation == "account" {
			data, err = c.proxy(ctx, workspace, connection, "GET", instagramGraph+resource.RemoteID,
				[]proxyParameter{query("fields", "id,username,followers_count,follows_count,media_count")}, nil)
			return socialFields(data, "id", "username", "followers_count", "follows_count", "media_count"), err
		}
		params := []proxyParameter{query("fields", "id,caption,media_type,timestamp,permalink,like_count,comments_count"), query("limit", count)}
		if cursor != "" {
			params = append(params, query("after", cursor))
		}
		data, err = c.proxy(ctx, workspace, connection, "GET", instagramGraph+resource.RemoteID+"/media", params, nil)
		next, coverage = graphNext(data)
		items, fields = socialArray(data["data"]), []string{"id", "caption", "media_type", "timestamp", "permalink", "like_count", "comments_count"}
	case "facebook":
		if operation == "account" {
			data, err = c.proxy(ctx, workspace, connection, "GET", facebookGraph+resource.RemoteID,
				[]proxyParameter{query("fields", "id,name,fan_count,followers_count")}, nil)
			return socialFields(data, "id", "name", "fan_count", "followers_count"), err
		}
		args := map[string]any{"page_id": resource.RemoteID, "limit": limit, "fields": "id,message,created_time,permalink_url"}
		if cursor != "" {
			args["after"] = cursor
		}
		data, err = c.execute(ctx, workspace, connection, "FACEBOOK_LIST_PUBLISHED_PAGE_POSTS", args)
		page := data
		if socialObject(data["data"]) != nil {
			page = socialObject(data["data"])
		}
		next, coverage = graphNext(page)
		items, fields = socialList(data, "data"), []string{"id", "message", "created_time", "permalink_url"}
		if items == nil {
			items = socialList(data, "posts")
		}
	case "tiktok":
		// TikTok's read endpoints always target the authenticated user's own account.
		// Confirm it still matches the resource the administrator selected.
		data, err = c.proxy(ctx, workspace, connection, "GET", tiktokAPI+"user/info/",
			[]proxyParameter{query("fields", "open_id,display_name")}, nil)
		if err != nil || socialString(socialObject(socialObject(data["data"])["user"])["open_id"]) != resource.RemoteID {
			return nil, errSocialInactive
		}
		if operation == "account" {
			data, err = c.proxy(ctx, workspace, connection, "GET", tiktokAPI+"user/info/",
				[]proxyParameter{query("fields", "open_id,display_name,follower_count,following_count,likes_count,video_count")}, nil)
			return socialFields(socialObject(socialObject(data["data"])["user"]), "open_id", "display_name", "follower_count", "following_count", "likes_count", "video_count"), err
		}
		body := map[string]any{"max_count": limit}
		if cursor != "" {
			n, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil || n < 0 {
				return nil, errors.New("Invalid TikTok cursor")
			}
			body["cursor"] = n
		}
		data, err = c.proxy(ctx, workspace, connection, "POST", tiktokAPI+"video/list/",
			[]proxyParameter{query("fields", "id,title,video_description,create_time,share_url,view_count,like_count,comment_count,share_count")}, body)
		page := socialObject(data["data"])
		if page["has_more"] == true {
			next = socialString(page["cursor"])
			coverage = "partial"
		} else if page["has_more"] != false {
			coverage = "partial"
		}
		items, fields = socialArray(socialObject(data["data"])["videos"]), []string{"id", "title", "video_description", "create_time", "share_url", "view_count", "like_count", "comment_count", "share_count"}
	case "linkedin":
		id, ok := strings.CutPrefix(resource.RemoteID, "urn:li:organization:")
		if !ok || !socialRemoteID.MatchString(id) {
			return nil, errors.New("invalid organization")
		}
		if operation == "account" {
			data, err = c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"organizations/"+id, linkedinHeaders(), nil)
			profile := socialFields(data, "id", "localizedName", "vanityName")
			if err != nil {
				return nil, err
			}
			params := append(linkedinHeaders(), query("q", "organization"), query("organization", resource.RemoteID))
			stats, statsErr := c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"organizationPageStatistics", params, nil)
			if statsErr == nil {
				for _, item := range socialArray(stats["elements"]) {
					row := socialObject(item)
					if row["organization"] == resource.RemoteID {
						views := socialObject(socialObject(row["totalPageStatistics"])["views"])
						if count, ok := socialObject(views["allPageViews"])["pageViews"].(json.Number); ok {
							profile["lifetime_page_views"] = count
						}
					}
				}
			}
			return profile, nil
		}
		params := append(linkedinHeaders(), query("q", "author"), query("author", resource.RemoteID), query("count", count), query("sortBy", "LAST_MODIFIED"))
		start := 0
		if cursor != "" {
			n, err := strconv.Atoi(cursor)
			if err != nil || n < 0 || n > 100000 {
				return nil, errors.New("Invalid LinkedIn cursor")
			}
			start = n
			params = append(params, query("start", cursor))
		}
		data, err = c.proxy(ctx, workspace, connection, "GET", linkedinAPI+"posts", params, nil)
		paging := socialObject(data["paging"])
		for _, link := range socialArray(paging["links"]) {
			row := socialObject(link)
			if row["rel"] != "next" {
				continue
			}
			coverage = "partial"
			target, err := url.Parse(socialString(row["href"]))
			if err == nil {
				if offset, err := strconv.Atoi(target.Query().Get("start")); err == nil && offset > start && offset <= 100000 {
					next = strconv.Itoa(offset)
				}
			}
			if next == "" && start+limit <= 100000 {
				next = strconv.Itoa(start + limit)
			}
		}
		if paging == nil && len(socialArray(data["elements"])) >= limit {
			coverage = "partial"
		}
		items, fields = socialArray(data["elements"]), []string{"id", "commentary", "createdAt", "publishedAt", "lifecycleState"}
	default:
		return nil, errors.New("unsupported social platform")
	}
	if err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("The provider did not return a recognizable post list.")
	}
	result := make([]map[string]any, 0, min(len(items), limit))
	for _, item := range items[:min(len(items), limit)] {
		if connection.Platform == "linkedin" && socialObject(item)["lifecycleState"] != "PUBLISHED" {
			continue
		}
		post := socialFields(socialObject(item), fields...)
		if socialRemoteID.MatchString(socialString(post["id"])) {
			result = append(result, post)
		}
	}
	if len(items) > limit {
		coverage = "partial"
		next = ""
	}
	if next != "" && next == cursor {
		next = ""
		coverage = "partial"
	}
	return map[string]any{"posts": result, "limit": limit, "coverage": coverage, "next_cursor": next}, nil
}

func graphNext(data map[string]any) (string, string) {
	paging := socialObject(data["paging"])
	if socialString(paging["next"]) == "" {
		return "", "complete"
	}
	cursor := socialString(socialObject(paging["cursors"])["after"])
	if len(cursor) > 4096 {
		cursor = ""
	}
	return cursor, "partial"
}
