package connections

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestInstagramUnifiedOAuthAndPosts(t *testing.T) {
	t.Setenv("FACEBOOK_CLIENT_ID", "meta-app")
	t.Setenv("FACEBOOK_CLIENT_SECRET", "meta-secret")
	t.Setenv("INSTAGRAM_LOGIN_CONFIG_ID", "unified-config")
	ctx := context.Background()
	a := &app{db: testGatewayDB(t), key: testGatewayKey(t), social: configureSocial(), testers: map[string]bool{"owner": true}, origin: "https://hirecowork.com"}
	provider := a.social["instagram"]
	exchanges, reads := 0, 0
	a.httpClient = &http.Client{Transport: testGitHubTransport(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if r.URL.Host != "graph.facebook.com" {
			t.Fatalf("wrong API host: %s", r.URL.Host)
		}
		var body string
		switch r.URL.Path {
		case "/v27.0/oauth/access_token":
			exchanges++
			// Meta binds this code to the exact redirect URI in the login dialog.
			if q.Get("redirect_uri") != a.origin+socialCallback("instagram") {
				reply := httptest.NewRecorder()
				reply.WriteHeader(http.StatusBadRequest)
				reply.Body.WriteString(`{"error":{"code":100,"error_subcode":36008}}`)
				return reply.Result(), nil
			}
			if q.Get("client_id") != "meta-app" || q.Get("client_secret") != "meta-secret" || q.Get("code") != "code" || q.Get("grant_type") != "" {
				t.Fatal("incorrect system-user exchange")
			}
			body = `{"access_token":"system-token"}`
		case "/v27.0/me":
			if q.Get("fields") != "client_business_id" {
				t.Fatal("/me must identify the client business")
			}
			body = `{"id":"999","client_business_id":"123"}`
		case "/v27.0/me/assigned_instagram_accounts":
			if q.Get("fields") != "id,username" {
				t.Fatal("incorrect account fields")
			}
			if q.Get("after") == "next" {
				body = `{"data":[{"id":"202","username":"second"}]}`
			} else {
				body = `{"data":[{"id":"201","username":"first"}],"paging":{"next":"https://untrusted.invalid/","cursors":{"after":"next"}}}`
			}
		case "/v27.0/201/media":
			reads++
			body = `{"data":[{"id":"301","caption":"hello","access_token":"system-token"}]}`
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
		}
		if r.URL.Path != "/v27.0/oauth/access_token" && (r.Header.Get("Authorization") != "Bearer system-token" || q.Get("appsecret_proof") == "") {
			t.Fatal("missing token or proof")
		}
		reply := httptest.NewRecorder()
		reply.Body.WriteString(body)
		return reply.Result(), nil
	})}
	start := httptest.NewRecorder()
	a.startSocial("instagram")(start, httptest.NewRequest(http.MethodPost, "/", nil), "owner", "session")
	var response struct{ URL string }
	json.Unmarshal(start.Body.Bytes(), &response)
	destination, err := url.Parse(response.URL)
	if err != nil || destination.Host != "www.facebook.com" || destination.Query().Get("config_id") != "unified-config" || destination.Query().Get("prompt") != "login" || destination.Query().Get("scope") != "" || destination.Query().Get("redirect_uri") != a.origin+socialCallback("instagram") {
		t.Fatalf("incorrect Unified login URL: %s", response.URL)
	}
	cookie := start.Result().Cookies()[0]
	callbackURL := socialCallback("instagram") + "?" + url.Values{"state": {destination.Query().Get("state")}, "code": {"code"}}.Encode()
	for _, valid := range []bool{false, true, true} {
		request := httptest.NewRequest(http.MethodGet, callbackURL, nil)
		if valid {
			request.AddCookie(cookie)
		}
		reply := httptest.NewRecorder()
		a.routes().ServeHTTP(reply, request)
		if reply.Code != http.StatusSeeOther {
			t.Fatal("callback did not redirect")
		}
	}
	if exchanges != 1 {
		t.Fatalf("intent reuse: %d", exchanges)
	}
	accounts, err := a.connections(ctx, "owner", "")
	if err != nil || len(accounts) != 2 {
		t.Fatalf("account discovery: %v %v", accounts, err)
	}
	var first, second string
	for _, account := range accounts {
		if account.Label == "@first" {
			first = account.ID
		} else {
			second = account.ID
		}
	}
	if first == "" || second == "" {
		t.Fatal("missing accounts")
	}
	if _, err = a.db.ExecContext(ctx, `INSERT INTO agent_grants VALUES ($1,$2,$3)`, "owner", first, "agent"); err != nil {
		t.Fatal(err)
	}
	principal := principal{owner: "owner", client: "agent"}
	_, _, credential, err := a.socialAccess(ctx, principal, "instagram", first)
	if err != nil || credential.ClientBusinessID != "123" || credential.ConfigID != "unified-config" || credential.LoginMode != "unified" || !credential.ExpiresAt.IsZero() {
		t.Fatalf("metadata missing: %v", err)
	}
	posts, err := a.listSocialPosts(ctx, principal, "instagram", provider, socialPostsInput{ConnectionID: first})
	data, _ := json.Marshal(posts)
	if err != nil || !strings.Contains(string(data), "hello") || strings.Contains(string(data), "system-token") {
		t.Fatal("invalid posts or credential leak")
	}
	if _, err = a.listSocialPosts(ctx, principal, "instagram", provider, socialPostsInput{ConnectionID: second}); err == nil || reads != 1 {
		t.Fatal("ungranted account read")
	}
	credential.ExpiresAt = time.Now().Add(-time.Second)
	if _, err = a.refreshInstagram(ctx, principal, first, provider, nil, credential); !errors.Is(err, errSocialReauth) {
		t.Fatal("expired system-user token must reconnect")
	}
}

func TestUnifiedConfigurationRequiresMetaCredentials(t *testing.T) {
	t.Setenv("INSTAGRAM_LOGIN_CONFIG_ID", "config")
	t.Setenv("INSTAGRAM_CLIENT_ID", "legacy")
	t.Setenv("INSTAGRAM_CLIENT_SECRET", "legacy-secret")
	t.Setenv("FACEBOOK_CLIENT_ID", "")
	t.Setenv("FACEBOOK_CLIENT_SECRET", "")
	if _, ok := configureSocial()["instagram"]; ok {
		t.Fatal("must not use legacy credentials for Unified login")
	}
}
