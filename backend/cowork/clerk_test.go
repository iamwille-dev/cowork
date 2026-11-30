package cowork

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/clerk/clerk-sdk-go/v2"
	"github.com/clerk/clerk-sdk-go/v2/jwks"
	clerkSessions "github.com/clerk/clerk-sdk-go/v2/session"
	"github.com/clerk/clerk-sdk-go/v2/user"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestClerkOnboarding(t *testing.T) {
	useTestPostgres(t)
	const issuer, origin = "https://clerk.cowork.test", "https://cowork.test"
	t.Setenv("COWORK_AUTH", "clerk")
	t.Setenv("COWORK_PUBLIC_URL", origin)
	t.Setenv("COWORK_CLERK_ISSUER", issuer)
	t.Setenv("CLERK_SECRET_KEY", "test")
	t.Setenv("CLERK_PUBLISHABLE_KEY", "fixture-public-key")
	cookieDigest := sha1.Sum([]byte("fixture-public-key"))
	cookieName := "__session_" + base64.RawURLEncoding.EncodeToString(cookieDigest[:6])
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	verificationKey := jose.JSONWebKey{Key: &private.PublicKey, KeyID: "cowork-clerk-test", Algorithm: "RS256", Use: "sig"}
	revoked := false
	otherRevoked := false
	sessionLookupStatus := http.StatusOK
	secondFactor := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/sessions" {
			json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"id": "sess_user_new", "user_id": "user_new", "status": "active"}, {"id": "sess_other", "user_id": "user_new", "status": "active"}}, "total_count": 2})
			return
		}
		if r.URL.Path == "/sessions/sess_other/revoke" && r.Method == "POST" {
			otherRevoked = true
			w.Write([]byte(`{"id":"sess_other","user_id":"user_new","status":"revoked"}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/sessions/sess_") {
			if sessionLookupStatus != http.StatusOK {
				w.WriteHeader(sessionLookupStatus)
				w.Write([]byte(`{"errors":[{"code":"test_session_lookup_error","message":"Session lookup failed"}]}`))
				return
			}
			status := "active"
			if revoked || (r.URL.Path == "/sessions/sess_other" && otherRevoked) {
				status = "revoked"
			}
			subject := strings.TrimPrefix(r.URL.Path, "/sessions/sess_")
			if subject == "other" {
				subject = "user_new"
			}
			json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/sessions/"), "user_id": subject, "status": status, "expire_at": time.Now().Add(time.Hour).UnixMilli()})
			return
		}
		switch r.URL.Path {
		case "/jwks":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{verificationKey}})
		case "/users/user_new":
			w.Write([]byte(`{"id":"user_new","first_name":"Nora","primary_email_address_id":"ev1","email_addresses":[{"id":"ev1","email_address":"nora@example.test","verification":{"status":"verified"}}]}`))
		case "/users/user_existing":
			w.Write([]byte(`{"id":"user_existing","first_name":"Kim","primary_email_address_id":"ev2","email_addresses":[{"id":"ev2","email_address":"kim@example.test","verification":{"status":"verified"}}]}`))
		case "/users/user_invited":
			w.Write([]byte(`{"id":"user_invited","first_name":"Lina","primary_email_address_id":"ev3","email_addresses":[{"id":"ev3","email_address":"lina@example.test","verification":{"status":"verified"}}]}`))
		case "/users/user_unverified":
			w.Write([]byte(`{"id":"user_unverified","first_name":"Lina","primary_email_address_id":"ev3","email_addresses":[{"id":"ev3","email_address":"lina@example.test","verification":{"status":"unverified"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)
	config := &clerk.ClientConfig{BackendConfig: clerk.BackendConfig{URL: &mock.URL, HTTPClient: mock.Client()}}
	previous := clerkBackend
	clerkBackend = func() clerkClients {
		return clerkClients{jwks.NewClient(config), user.NewClient(config), clerkSessions.NewClient(config)}
	}
	t.Cleanup(func() { clerkBackend = previous })
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: private}, (&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), verificationKey.KeyID))
	if err != nil {
		t.Fatal(err)
	}
	token := func(subject, party string, sessionOverride ...string) string {
		t.Helper()
		now := time.Now()
		sid := "sess_" + subject
		if len(sessionOverride) > 0 {
			sid = sessionOverride[0]
		}
		value, err := jwt.Signed(signer).Claims(map[string]any{
			"sub": subject, "iss": issuer, "sid": sid, "azp": party,
			"iat": now.Unix(), "fva": []int{0, secondFactor}, "exp": now.Add(time.Minute).Unix(), "nbf": now.Add(-time.Second).Unix(),
		}).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	request := func(method, path, body, session string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: cookieName, Value: session})
		result := httptest.NewRecorder()
		API(result, r)
		if result.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, result.Code, want, result.Body.String())
		}
		return result
	}
	session := token("user_new", origin)
	request("GET", "/api/workspace", "", token("user_new", "https://wrong.test"), http.StatusUnauthorized)
	request("GET", "/api/workspace", "", session, http.StatusPreconditionRequired)
	request("GET", "/api/onboarding", "", session, http.StatusOK)
	request("POST", "/api/onboarding", `{"Agents":[{"ID":"not-an-agent"}]}`, session, http.StatusBadRequest)
	created := request("POST", "/api/onboarding", `{"Agents":[{"ID":"developer","Role":"invalid","Name":"Sammy"},{"ID":"sales-lead","Name":"Taylor"}]}`, session, http.StatusOK)
	if !strings.Contains(created.Body.String(), `"OnboardingStep":"tools"`) {
		t.Fatal(created.Body.String())
	}
	request("POST", "/api/agent/add", `{"ID":"social-media"}`, session, http.StatusConflict)
	request("POST", "/api/agent/update", `{"ID":"developer","Name":"Ada"}`, session, http.StatusConflict)
	request("POST", "/api/agent-grants", `{"Grants":{"developer":["abcdefghijklmnopqrstuvwxyz0123456789"]}}`, session, http.StatusOK)
	request("POST", "/api/onboarding", `{"Step":"channels"}`, session, http.StatusOK)
	request("POST", "/api/onboarding", `{"Step":"complete","Channel":"cowork"}`, session, http.StatusOK)
	request("POST", "/api/thread", `{"Text":"Follow-ups","AgentID":"sales-lead"}`, session, http.StatusOK)
	request("POST", "/api/thread", `{"Text":"Invalid","AgentID":"other"}`, session, http.StatusBadRequest)

	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	newAccount := d.Accounts["nora@example.test"]
	space := d.Workspaces[newAccount.Workspace]
	if len(space.Agents) != 2 || space.Agents[0].Role != "Developer" || space.Agents[0].Name != "Sammy" ||
		len(space.Agents[0].ConnectionIDs) != 1 || space.OnboardingStep != "" || space.threadAgent(space.Threads[0].ID).Name != "Taylor" {
		t.Fatalf("unexpected workspace: %#v", space)
	}
	request("POST", "/api/agent/add", `{"ID":"social-media"}`, session, http.StatusOK)
	request("POST", "/api/agent/update", `{"ID":"developer","Name":"Ada","Channel":"slack"}`, session, http.StatusOK)
	d, err = load()
	if err != nil {
		t.Fatal(err)
	}
	space = d.Workspaces[newAccount.Workspace]
	if len(space.Agents) != 3 || space.Agents[2].Name != "Social Media" || space.Agents[2].Channel != "cowork" ||
		space.OnboardingStep != "" || len(space.Agents[0].ConnectionIDs) != 1 || space.Agents[0].Name != "Ada" || space.Agents[0].Channel != "slack" {
		t.Fatalf("unexpected workspace after managing agents: %#v", space)
	}
	old := Account{ID: key(), Name: "Kim", Email: "kim@example.test", Salt: "fixture", Workspace: key()}
	old.Password = digest("test password", old.Salt)
	d.Accounts[old.Email] = old
	d.Workspaces[old.Workspace] = &Workspace{ID: old.Workspace, Owner: old.ID, Role: "Developer"}
	if err := save(d); err != nil {
		t.Fatal(err)
	}
	existing := token("user_existing", origin)
	response := request("GET", "/api/onboarding", "", existing, http.StatusOK)
	if !strings.Contains(response.Body.String(), `"LinkRequired":true`) {
		t.Fatal(response.Body.String())
	}
	request("POST", "/api/onboarding", `{"Password":"wrong password"}`, existing, http.StatusForbidden)
	request("POST", "/api/onboarding", `{"Password":"test password"}`, existing, http.StatusOK)
	linked := request("GET", "/api/workspace", "", existing, http.StatusOK)
	if !strings.Contains(linked.Body.String(), old.Workspace) || !strings.Contains(linked.Body.String(), old.ID) {
		t.Fatal("legacy account did not retain its workspace and account IDs")
	}
	invitation := request("POST", "/api/team/invite", `{"Email":"lina@example.test","Role":"Member"}`, session, http.StatusCreated)
	var grant struct{ Token string }
	if err := json.Unmarshal(invitation.Body.Bytes(), &grant); err != nil {
		t.Fatal(err)
	}
	join := `{"Invite":"` + grant.Token + `"}`
	request("POST", "/api/onboarding", join, existing, http.StatusConflict)
	request("POST", "/api/onboarding", join, token("user_unverified", origin), http.StatusForbidden)
	invited := token("user_invited", origin)
	joined := request("POST", "/api/onboarding", join, invited, http.StatusOK)
	if !strings.Contains(joined.Body.String(), newAccount.Workspace) || !strings.Contains(joined.Body.String(), `"admin":false`) {
		t.Fatal("invited Clerk user should join the original workspace as a member")
	}
	if joined.Header().Get("X-Cowork-Team-Inviter") != base64.RawURLEncoding.EncodeToString([]byte("nora@example.test")) {
		t.Fatal("the inviter should be notified when the Clerk user joins")
	}
	request("POST", "/api/team/invite", `{}`, invited, http.StatusForbidden)
	t.Setenv("COWORK_REQUIRE_ADMIN_MFA", "1")
	secondFactor = -1
	request("POST", "/api/agent-grants", `{"Grants":{}}`, token("user_new", origin), http.StatusForbidden)
	secondFactor = 0
	request("POST", "/api/agent-grants", `{"Grants":{}}`, token("user_new", origin), http.StatusOK)
	other := token("user_new", origin, "sess_other")
	request("GET", "/api/workspace", "", other, http.StatusOK)
	request("POST", "/api/security/revoke-other-sessions", `{}`, session, http.StatusOK)
	request("GET", "/api/workspace", "", other, http.StatusUnauthorized)
	request("GET", "/api/workspace", "", session, http.StatusOK)
	sessionLookupStatus = http.StatusTooManyRequests
	request("GET", "/api/workspace", "", session, http.StatusServiceUnavailable)
	sessionLookupStatus = http.StatusBadGateway
	request("GET", "/api/workspace", "", session, http.StatusServiceUnavailable)
	sessionLookupStatus = http.StatusNotFound
	request("GET", "/api/workspace", "", session, http.StatusUnauthorized)
	sessionLookupStatus = http.StatusOK
	request("GET", "/api/workspace", "", session, http.StatusOK)
	// Reuse the exact still-unexpired cookie after provider-side logout.
	revoked = true
	request("GET", "/api/workspace", "", session, http.StatusUnauthorized)

}
