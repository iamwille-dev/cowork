package connections

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type socialPostsInput struct {
	ConnectionID string `json:"connection_id" jsonschema:"Explicit account ID from list_connections"`
	Limit        int    `json:"limit,omitempty" jsonschema:"Number of posts from 1 to 20. Defaults to 10"`
	After        string `json:"after,omitempty" jsonschema:"Optional next_cursor from a previous call for the same account"`
}

type socialPost struct {
	ID           string `json:"id"`
	Message      string `json:"message,omitempty"`
	Caption      string `json:"caption,omitempty"`
	Permalink    string `json:"permalink,omitempty"`
	PermalinkURL string `json:"permalink_url,omitempty"`
	CreatedTime  string `json:"created_time,omitempty"`
	Timestamp    string `json:"timestamp,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
}

type socialPosts struct {
	Posts      []socialPost `json:"posts"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

func (a *app) mountSocialTools(server *mcp.Server) {
	for _, kind := range socialKinds {
		provider, configured := a.social[kind]
		if !configured {
			continue
		}
		name := kind + "_list_posts"
		description := "Read published posts from the selected Facebook Page. Returns post text, timestamps, and links."
		if kind == "instagram" {
			description = "Read posts from the selected Instagram professional account. Returns captions, media types, timestamps, and links."
		}
		mcp.AddTool(server, &mcp.Tool{
			Name: name, Description: description,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		}, func(ctx context.Context, _ *mcp.CallToolRequest, in socialPostsInput) (*mcp.CallToolResult, socialPosts, error) {
			finish := a.startActivity(ctx, name, in.ConnectionID)
			posts, err := a.listSocialPosts(ctx, ctx.Value(principalKey{}).(principal), kind, provider, in)
			finish(err == nil)
			return nil, posts, err
		})
	}
}

func (a *app) listSocialPosts(ctx context.Context, p principal, kind string, provider socialProvider, in socialPostsInput) (socialPosts, error) {
	var output socialPosts
	if in.Limit < 0 || in.Limit > 20 || len(in.After) > 2048 {
		return output, errors.New("INVALID_REQUEST")
	}
	if in.Limit == 0 {
		in.Limit = 10
	}
	subject, sealed, credential, err := a.socialAccess(ctx, p, kind, in.ConnectionID)
	if err != nil {
		return output, err
	}
	params := url.Values{"limit": {strconv.Itoa(in.Limit)}}
	if in.After != "" {
		params.Set("after", in.After)
	}
	endpoint := provider.graphURL + "/" + subject + "/published_posts"
	if kind == "instagram" {
		if (provider.configID != "") != (credential.LoginMode == "unified") {
			return output, errSocialReauth
		}
		credential, err = a.refreshInstagram(ctx, p, in.ConnectionID, provider, sealed, credential)
		if err != nil {
			return output, err
		}
		endpoint = instagramGraph(provider) + "/" + subject + "/media"
		params.Set("fields", "id,caption,media_type,timestamp,permalink")
		if credential.LoginMode == "unified" {
			facebookParams(provider, credential.Token, params)
		}
	} else {
		params.Set("fields", "id,message,created_time,permalink_url")
		facebookParams(provider, credential.Token, params)
	}
	var result socialPage[socialPost]
	if err := a.socialRequest(ctx, http.MethodGet, endpoint, params, credential.Token, &result); err != nil {
		return output, err
	}
	if result.Data == nil {
		return output, errSocialRequest
	}
	return socialPosts{Posts: result.Data, NextCursor: result.nextCursor()}, nil
}

func (a *app) socialAccess(ctx context.Context, p principal, kind, id string) (string, []byte, socialCredential, error) {
	var subject string
	var sealed []byte
	var credential socialCredential
	err := a.db.QueryRowContext(ctx, `SELECT c.social_subject,c.credential FROM connections c
		WHERE c.owner_id=$1 AND c.id=$2 AND c.kind=$4 AND EXISTS (
			SELECT 1 FROM connection_access g WHERE g.owner_id=c.owner_id AND g.connection_id=c.id AND g.client_id=$3
		)`, p.owner, id, p.client, kind).Scan(&subject, &sealed)
	if err != nil || !socialSubjectPattern.MatchString(subject) {
		return "", nil, credential, errors.New("CONNECTION_UNAVAILABLE")
	}
	body, err := a.openCredential(p.owner, id, sealed)
	if err != nil || json.Unmarshal([]byte(body), &credential) != nil || credential.Token == "" {
		return "", nil, credential, errors.New("CREDENTIAL_UNAVAILABLE")
	}
	return subject, sealed, credential, nil
}

func (a *app) refreshInstagram(ctx context.Context, p principal, id string, provider socialProvider, sealed []byte, credential socialCredential) (socialCredential, error) {
	if credential.LoginMode == "unified" {
		// System-user tokens must never use the legacy Instagram refresh endpoint.
		if !credential.ExpiresAt.IsZero() && !credential.ExpiresAt.After(time.Now()) {
			return socialCredential{}, errSocialReauth
		}
		return credential, nil
	}
	remaining := time.Until(credential.ExpiresAt)
	if remaining <= 0 {
		return socialCredential{}, errSocialReauth
	}
	if remaining > 7*24*time.Hour {
		return credential, nil
	}
	var token socialToken
	params := url.Values{"grant_type": {"ig_refresh_token"}, "access_token": {credential.Token}}
	if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/refresh_access_token", params, "", &token); err != nil {
		// A concurrent request or reconnect may already have supplied a fresh credential.
		_, _, current, lookupErr := a.socialAccess(ctx, p, "instagram", id)
		if lookupErr != nil {
			return socialCredential{}, lookupErr
		}
		if current.ExpiresAt.After(credential.ExpiresAt) {
			return current, nil
		}
		if errors.Is(err, errSocialReauth) || errors.Is(err, errSocialScope) {
			return socialCredential{}, err
		}
		// A transient refresh failure should not prevent reading while the token is valid.
		return current, nil
	}
	if token.AccessToken == "" || token.ExpiresIn <= 0 {
		return socialCredential{}, errSocialRequest
	}
	body, err := json.Marshal(expiringSocialCredential(token))
	if err != nil {
		return socialCredential{}, errSocialRequest
	}
	_, err = a.db.ExecContext(ctx, `UPDATE connections SET credential=$4 WHERE owner_id=$1 AND id=$2 AND credential=$3
		AND EXISTS (SELECT 1 FROM connection_access WHERE owner_id=$1 AND connection_id=$2 AND client_id=$5)`,
		p.owner, id, sealed, a.sealCredential(p.owner, id, string(body)), p.client)
	if err != nil {
		return socialCredential{}, errors.New("CREDENTIAL_UNAVAILABLE")
	}
	_, _, current, err := a.socialAccess(ctx, p, "instagram", id)
	return current, err
}
