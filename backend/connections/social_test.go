package connections

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSocialConnectionsOAuthAndMCP(t *testing.T) {
	ctx := context.Background()
	const owner, client = "owner", "social-agent"
	const bearer = agentPrefix + "social-fixture"
	t.Setenv("FACEBOOK_CLIENT_ID", "fb-app")
	t.Setenv("FACEBOOK_CLIENT_SECRET", "fb-secret")
	t.Setenv("FACEBOOK_LOGIN_CONFIG_ID", "fb-config")
	t.Setenv("INSTAGRAM_CLIENT_ID", "ig-app")
	t.Setenv("INSTAGRAM_CLIENT_SECRET", "ig-secret")
	a := &app{
		db: testGatewayDB(t), key: testGatewayKey(t), social: configureSocial(),
		testers: map[string]bool{owner: true}, origin: "https://cowork.example.test", resource: "https://cowork.example.test/mcp",
	}
	var readCount, exchanged int
	a.httpClient = &http.Client{Transport: testGitHubTransport(func(r *http.Request) (*http.Response, error) {
		query := r.URL.Query()
		auth := r.Header.Get("Authorization")
		var body string
		switch r.URL.Host + strings.TrimPrefix(r.URL.Path, "/"+metaGraphVersion) {
		case "api.instagram.com/oauth/access_token":
			exchanged++
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost ||
				r.Form.Get("redirect_uri") != a.origin+socialCallback("instagram") || r.Form.Get("client_secret") != "ig-secret" {
				t.Fatalf("invalid Instagram exchange")
			}
			body = `{"data":[{"access_token":"ig-short"}]}`
		case "graph.instagram.com/access_token":
			if query.Get("access_token") != "ig-short" || query.Get("grant_type") != "ig_exchange_token" {
				t.Fatal("missing short-lived Instagram token")
			}
			body = `{"access_token":"ig-long","expires_in":100000}`
		case "graph.instagram.com/me":
			if auth != "Bearer ig-long" || query.Get("fields") != "user_id,username" {
				t.Fatal("invalid Instagram identity lookup")
			}
			body = `{"user_id":101,"username":"example"}`
		case "graph.instagram.com/refresh_access_token":
			if query.Get("access_token") != "ig-long" || query.Get("grant_type") != "ig_refresh_token" {
				t.Fatal("invalid Instagram refresh")
			}
			body = `{"access_token":"ig-refreshed","expires_in":5184000}`
		case "graph.instagram.com/101/media":
			readCount++
			if auth != "Bearer ig-refreshed" || query.Get("limit") != "10" {
				t.Fatal("Instagram media request did not use the refreshed token")
			}
			body = `{"data":[{"id":"222","caption":"Launch recap","access_token":"ig-refreshed"}]}`
		case "graph.facebook.com/oauth/access_token":
			if query.Get("grant_type") == "fb_exchange_token" {
				if query.Get("fb_exchange_token") != "fb-short" {
					t.Fatal("missing short-lived Facebook token")
				}
				body = `{"access_token":"fb-long"}`
			} else {
				exchanged++
				if r.Method != http.MethodGet || query.Get("redirect_uri") != a.origin+socialCallback("facebook") {
					t.Fatal("invalid Facebook exchange")
				}
				body = `{"access_token":"fb-short"}`
			}
		case "graph.facebook.com/me/permissions":
			body = `{"data":[{"permission":"pages_show_list","status":"granted"},{"permission":"pages_read_engagement","status":"granted"}]}`
		case "graph.facebook.com/me/accounts":
			if auth != "Bearer fb-long" || query.Get("appsecret_proof") == "" {
				t.Fatal("invalid Facebook Page discovery")
			}
			if query.Get("after") == "accounts-next" {
				body = `{"data":[{"id":"102","name":"Second Page","access_token":"second-page-token"}]}`
			} else {
				body = `{"data":[{"id":"101","name":"Example Page","access_token":"fb-page-token"}],"paging":{"next":"https://unused.test","cursors":{"after":"accounts-next"}}}`
			}
		case "graph.facebook.com/101/published_posts":
			readCount++
			if auth != "Bearer fb-page-token" || query.Get("appsecret_proof") == "" || query.Get("after") != "previous-cursor" {
				t.Fatal("Facebook did not use the selected Page credential and cursor")
			}
			body = `{"data":[{"id":"333","message":"Release announcement"}],"paging":{"next":"https://example.test/?access_token=fb-page-token","cursors":{"after":"next-cursor"}}}`
		default:
			t.Fatalf("unexpected Meta endpoint %s%s", r.URL.Host, r.URL.Path)
		}
		recorder := httptest.NewRecorder()
		recorder.Body.WriteString(body)
		return recorder.Result(), nil
	})}

	handler := a.routes()
	connect := func(kind string) {
		t.Helper()
		start := httptest.NewRecorder()
		a.startSocial(kind)(start, httptest.NewRequest(http.MethodPost, "/", nil), owner, "session")
		var response struct{ URL string }
		if err := json.Unmarshal(start.Body.Bytes(), &response); start.Code != http.StatusOK || err != nil {
			t.Fatalf("could not start %s connection: %d", kind, start.Code)
		}
		destination, err := url.Parse(response.URL)
		if err != nil || destination.Query().Get("redirect_uri") != a.origin+socialCallback(kind) {
			t.Fatal("unexpected OAuth redirect URI")
		}
		if kind == "facebook" && destination.Query().Get("config_id") != "fb-config" {
			t.Fatal("Facebook Login for Business configuration was omitted")
		}
		cookie := start.Result().Cookies()[0]
		if !cookie.HttpOnly || !cookie.Secure || cookie.Path != socialCallback(kind) || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatal("missing OAuth browser binding protections")
		}
		params := url.Values{"state": {destination.Query().Get("state")}, "code": {"fixture-code"}}
		callback := func(binding *http.Cookie) string {
			request := httptest.NewRequest(http.MethodGet, socialCallback(kind)+"?"+params.Encode(), nil)
			if binding != nil {
				request.AddCookie(binding)
			}
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, request)
			if reply.Code != http.StatusSeeOther {
				t.Fatalf("unexpected %s callback response: %d", kind, reply.Code)
			}
			return reply.Header().Get("Location")
		}
		for _, expectation := range []struct {
			cookie *http.Cookie
			status string
		}{{nil, "failed"}, {cookie, "connected"}, {cookie, "failed"}} {
			if location := callback(expectation.cookie); !strings.HasSuffix(location, "&"+kind+"="+expectation.status) {
				t.Fatalf("unexpected %s callback location %s", kind, location)
			}
		}
	}
	connect("instagram")
	connect("facebook")
	accounts, err := a.connections(ctx, owner, "")
	if err != nil || len(accounts) != 3 {
		t.Fatalf("expected three connections, got %v %v", accounts, err)
	}
	ids := map[string]string{}
	for _, account := range accounts {
		ids[account.Label] = account.ID
	}
	igID, fbID := ids["@example"], ids["Example Page"]
	if igID == "" || fbID == "" || igID == fbID || ids["Second Page"] == "" {
		t.Fatalf("missing distinct labeled connections: %v", accounts)
	}
	for _, id := range []string{igID, fbID} {
		if _, err := a.db.ExecContext(ctx, `INSERT INTO agent_grants VALUES ($1,$2,$3)`, owner, id, client); err != nil {
			t.Fatal(err)
		}
	}
	hash := sha256.Sum256([]byte(bearer))
	if _, err := a.db.ExecContext(ctx, `INSERT INTO agent_credentials (owner_id,connection_id,client_id,name,credential_hash)
		VALUES ($1,$2,$3,'Social Media',$4)`, owner, fbID, client, hash[:]); err != nil {
		t.Fatal(err)
	}
	connect("facebook")
	if exchanged != 3 {
		t.Fatalf("expected each OAuth intent to be usable once, got %d exchanges", exchanged)
	}

	call := func(kind, id, after string) string {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+kind+`_list_posts","arguments":{"connection_id":"`+id+`","after":"`+after+`"}}}`))
		request.Header.Set("Authorization", "Bearer "+bearer)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, request)
		if reply.Code != http.StatusOK {
			t.Fatalf("unexpected MCP status %d: %s", reply.Code, reply.Body.String())
		}
		return reply.Body.String()
	}
	for _, check := range []struct{ name, id, after, want, secret string }{
		{"facebook", igID, "", "CONNECTION_UNAVAILABLE", "Launch recap"},
		{"facebook", ids["Second Page"], "", "CONNECTION_UNAVAILABLE", "second-page-token"},
		{"facebook", fbID, "previous-cursor", "next-cursor", "fb-page-token"},
		{"instagram", igID, "", "Launch recap", "ig-refreshed"},
	} {
		if got := call(check.name, check.id, check.after); !strings.Contains(got, check.want) || strings.Contains(got, check.secret) {
			t.Fatalf("unexpected %s tool output: %s", check.name, got)
		}
	}
	if readCount != 2 {
		t.Fatalf("expected only two allowed reads, got %d", readCount)
	}
	_, _, credential, err := a.socialAccess(ctx, principal{owner: owner, client: client}, "instagram", igID)
	if err != nil || credential.Token != "ig-refreshed" {
		t.Fatal("Instagram token refresh was not persisted")
	}
}

func TestMigratedMetaAccountCannotBeRecreatedByLegacyOAuth(t *testing.T) {
	db := testGatewayDB(t)
	a := &app{db: db, key: testGatewayKey(t)}
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO cowork_social_migrations(owner_id,kind,social_subject,legacy_connection_id,cowork_account_id)
		VALUES('owner','instagram','101','retired','new-resource')`); err != nil {
		t.Fatal(err)
	}
	migrated := socialAccount{subject: "101", label: "Retired account", credential: socialCredential{Token: "fixture"}}
	other := socialAccount{subject: "102", label: "Other account", credential: socialCredential{Token: "fixture"}}
	if err := a.saveSocialAccounts(ctx, "instagram", "owner", []socialAccount{migrated}); err == nil {
		t.Fatal("Legacy OAuth reactivated a migrated account")
	}
	if err := a.saveSocialAccounts(ctx, "instagram", "owner", []socialAccount{migrated, other}); err != nil {
		t.Fatal(err)
	}
	if err := a.saveSocialAccounts(ctx, "instagram", "different-owner", []socialAccount{migrated}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM connections WHERE owner_id='owner' AND kind='instagram' AND social_subject='101'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("Migrated row returned", count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM connections`).Scan(&count); err != nil || count != 2 {
		t.Fatal("Other accounts were affected", count, err)
	}
}
