package connections

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const metaGraphVersion = "v27.0"

var socialKinds = [...]string{"facebook", "instagram"}
var socialSubjectPattern = regexp.MustCompile(`^[0-9]{1,32}$`)

var (
	errSocialScope   = errors.New("SOCIAL_ACCESS_DENIED")
	errSocialReauth  = errors.New("SOCIAL_REAUTH_REQUIRED")
	errSocialRequest = errors.New("SOCIAL_UNAVAILABLE")
	errSocialLimit   = errors.New("SOCIAL_RATE_LIMITED")
)

type socialProvider struct {
	id, secret, authorizationURL, graphURL string
	configID                               string
}

type socialToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type socialCredential struct {
	Token            string    `json:"token"`
	ExpiresAt        time.Time `json:"expires_at,omitempty"`
	LoginMode        string    `json:"login_mode,omitempty"`
	ClientBusinessID string    `json:"client_business_id,omitempty"`
	ConfigID         string    `json:"config_id,omitempty"`
}

type socialAccount struct {
	subject, label string
	credential     socialCredential
}

type socialPage[T any] struct {
	Data   []T `json:"data"`
	Paging struct {
		Next    string `json:"next"`
		Cursors struct {
			After string `json:"after"`
		} `json:"cursors"`
	} `json:"paging"`
}

func (p socialPage[T]) nextCursor() string {
	if p.Paging.Next != "" {
		return p.Paging.Cursors.After
	}
	return ""
}

func configureSocial() map[string]socialProvider {
	providers := make(map[string]socialProvider)
	if id, secret := os.Getenv("FACEBOOK_CLIENT_ID"), os.Getenv("FACEBOOK_CLIENT_SECRET"); id != "" && secret != "" {
		providers["facebook"] = socialProvider{
			id: id, secret: secret, configID: os.Getenv("FACEBOOK_LOGIN_CONFIG_ID"),
			authorizationURL: "https://www.facebook.com/" + metaGraphVersion + "/dialog/oauth",
			graphURL:         "https://graph.facebook.com/" + metaGraphVersion,
		}
	}
	if id, secret := os.Getenv("INSTAGRAM_CLIENT_ID"), os.Getenv("INSTAGRAM_CLIENT_SECRET"); id != "" && secret != "" {
		providers["instagram"] = socialProvider{
			id: id, secret: secret,
			authorizationURL: "https://www.instagram.com/oauth/authorize",
			graphURL:         "https://graph.instagram.com",
		}
	}
	if configID := os.Getenv("INSTAGRAM_LOGIN_CONFIG_ID"); configID != "" {
		delete(providers, "instagram")
		if facebook, ok := providers["facebook"]; ok {
			facebook.configID = configID
			facebook.authorizationURL = "https://www.facebook.com/dialog/oauth"
			providers["instagram"] = facebook
		}
	}
	return providers
}

func socialCallback(kind string) string {
	return browserPrefix + "/" + kind + "/callback"
}

func (a *app) socialCookie(w http.ResponseWriter, kind, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: kind + "_connection", Value: value, Path: socialCallback(kind), MaxAge: maxAge,
		HttpOnly: true, Secure: strings.HasPrefix(a.origin, "https://"), SameSite: http.SameSiteLaxMode,
	})
}

func (a *app) startSocial(kind string) func(http.ResponseWriter, *http.Request, string, string) {
	return func(w http.ResponseWriter, r *http.Request, owner, session string) {
		provider, ok := a.social[kind]
		if !ok {
			http.Error(w, "This connection is not configured.", http.StatusServiceUnavailable)
			return
		}
		state, binding := randomID(), randomID()
		ctx := r.Context()
		_, err := a.db.ExecContext(ctx, `DELETE FROM social_intents WHERE expires_at <= now()`)
		if err == nil {
			_, err = a.db.ExecContext(ctx, `INSERT INTO social_intents(state,kind,owner_id,session_id,browser_binding)
				VALUES ($1,$2,$3,$4,$5) ON CONFLICT (owner_id,session_id,kind) DO UPDATE
				SET state=EXCLUDED.state, browser_binding=EXCLUDED.browser_binding, expires_at=EXCLUDED.expires_at`,
				state, kind, owner, session, binding)
		}
		if err != nil {
			http.Error(w, "Could not start the connection.", http.StatusInternalServerError)
			return
		}
		query := url.Values{
			"state": {state}, "client_id": {provider.id}, "response_type": {"code"},
			"redirect_uri": {a.origin + socialCallback(kind)},
		}
		if kind == "instagram" && provider.configID != "" {
			query.Set("config_id", provider.configID)
			query.Set("prompt", "login")
			query.Set("display", "popup")
			query.Set("override_default_response_type", "true")
		} else if kind == "instagram" {
			query.Set("scope", "instagram_business_basic")
			query.Set("enable_fb_login", "false")
			query.Set("force_reauth", "true")
		} else {
			if provider.configID == "" {
				query.Set("scope", "pages_show_list,pages_read_engagement")
			} else {
				query.Set("config_id", provider.configID)
			}
			query.Set("auth_type", "rerequest")
		}
		a.socialCookie(w, kind, binding, 600)
		writeJSON(w, map[string]string{"url": provider.authorizationURL + "?" + query.Encode()})
	}
}

func (a *app) finishSocial(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		status := "failed"
		stage := "validate_callback"
		defer func() {
			if status != "connected" {
				slog.Warn("Social connection failed", "provider", kind, "stage", stage, "result", status)
			}
			http.Redirect(w, r, a.origin+"/settings?section=agent-connection&"+kind+"="+status, http.StatusSeeOther)
		}()
		provider, configured := a.social[kind]
		cookie, err := r.Cookie(kind + "_connection")
		query := r.URL.Query()
		if !configured || err != nil || query.Get("state") == "" {
			return
		}
		stage = "validate_intent"
		ctx := r.Context()
		var owner string
		err = a.db.QueryRowContext(ctx, `DELETE FROM social_intents WHERE state=$1 AND kind=$2
			AND browser_binding=$3 AND expires_at>now() RETURNING owner_id`, query.Get("state"), kind, cookie.Value).Scan(&owner)
		if err != nil || !a.canUseOwner(owner) {
			return
		}
		a.socialCookie(w, kind, "", -1)
		stage = "authorization_code"
		code := query.Get("code")
		if code == "" {
			return
		}
		stage = "fetch_accounts"
		var accounts []socialAccount
		if kind == "facebook" {
			accounts, err = a.facebookAccounts(ctx, provider, code)
		} else {
			accounts, err = a.instagramAccount(ctx, provider, code)
		}
		switch {
		case errors.Is(err, errSocialScope):
			status = "scope"
		case err != nil:
			return
		case len(accounts) == 0:
			status = "no-accounts"
		default:
			stage = "save_accounts"
			if a.saveSocialAccounts(ctx, kind, owner, accounts) == nil {
				status = "connected"
			}
		}
	}
}

func (a *app) facebookAccounts(ctx context.Context, provider socialProvider, code string) ([]socialAccount, error) {
	endpoint := provider.graphURL + "/oauth/access_token"
	params := url.Values{
		"client_id": {provider.id}, "client_secret": {provider.secret},
		"redirect_uri": {a.origin + socialCallback("facebook")}, "code": {code},
	}
	var short, long socialToken
	if err := a.socialRequest(ctx, http.MethodGet, endpoint, params, "", &short); err != nil || short.AccessToken == "" {
		return nil, errSocialRequest
	}
	params.Del("code")
	params.Del("redirect_uri")
	params.Set("grant_type", "fb_exchange_token")
	params.Set("fb_exchange_token", short.AccessToken)
	if err := a.socialRequest(ctx, http.MethodGet, endpoint, params, "", &long); err != nil || long.AccessToken == "" {
		return nil, errSocialRequest
	}

	var permissions socialPage[struct {
		Permission string `json:"permission"`
		Status     string `json:"status"`
	}]
	if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/me/permissions",
		facebookParams(provider, long.AccessToken, url.Values{"limit": {"100"}}), long.AccessToken, &permissions); err != nil {
		return nil, err
	}
	granted := make(map[string]bool)
	for _, permission := range permissions.Data {
		granted[permission.Permission] = permission.Status == "granted"
	}
	if !granted["pages_show_list"] || !granted["pages_read_engagement"] {
		return nil, errSocialScope
	}

	type page struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		AccessToken string `json:"access_token"`
	}
	params = facebookParams(provider, long.AccessToken, url.Values{"fields": {"id,name,access_token"}, "limit": {"50"}})
	var accounts []socialAccount
	seen := make(map[string]bool)
	for {
		var result socialPage[page]
		if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/me/accounts", params, long.AccessToken, &result); err != nil {
			return nil, err
		}
		for _, page := range result.Data {
			if socialSubjectPattern.MatchString(page.ID) && page.Name != "" && page.AccessToken != "" {
				accounts = append(accounts, socialAccount{page.ID, page.Name, socialCredential{Token: page.AccessToken}})
			}
		}
		if result.Paging.Next == "" {
			return accounts, nil
		}
		next := result.nextCursor()
		if next == "" || seen[next] {
			return nil, errSocialRequest
		}
		seen[next] = true
		params.Set("after", next)
	}
}

func (a *app) instagramAccount(ctx context.Context, provider socialProvider, code string) ([]socialAccount, error) {
	if provider.configID != "" {
		return a.instagramUnifiedAccounts(ctx, provider, code)
	}
	var result struct {
		socialToken
		Data []socialToken `json:"data"`
	}
	params := url.Values{
		"client_id": {provider.id}, "client_secret": {provider.secret}, "grant_type": {"authorization_code"},
		"redirect_uri": {a.origin + socialCallback("instagram")}, "code": {code},
	}
	if err := a.socialRequest(ctx, http.MethodPost, "https://api.instagram.com/oauth/access_token", params, "", &result); err != nil {
		return nil, err
	}
	short := result.AccessToken
	if short == "" && len(result.Data) == 1 {
		short = result.Data[0].AccessToken
	}
	if short == "" {
		return nil, errSocialRequest
	}
	var long socialToken
	params = url.Values{"grant_type": {"ig_exchange_token"}, "client_secret": {provider.secret}, "access_token": {short}}
	if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/access_token", params, "", &long); err != nil {
		return nil, err
	}
	if long.AccessToken == "" || long.ExpiresIn <= 0 {
		return nil, errSocialRequest
	}
	type profile struct {
		UserID   json.Number `json:"user_id"`
		Username string      `json:"username"`
	}
	var identity struct {
		profile
		Data []profile `json:"data"`
	}
	params = url.Values{"fields": {"user_id,username"}}
	if err := a.socialRequest(ctx, http.MethodGet, instagramGraph(provider)+"/me", params, long.AccessToken, &identity); err != nil {
		return nil, err
	}
	account := identity.profile
	if account.UserID == "" && len(identity.Data) == 1 {
		account = identity.Data[0]
	}
	if !socialSubjectPattern.MatchString(account.UserID.String()) || account.Username == "" {
		return nil, errSocialRequest
	}
	return []socialAccount{{account.UserID.String(), "@" + account.Username, expiringSocialCredential(long)}}, nil
}

func instagramGraph(provider socialProvider) string {
	if provider.configID != "" {
		return provider.graphURL
	}
	return provider.graphURL + "/" + metaGraphVersion
}

func expiringSocialCredential(token socialToken) socialCredential {
	return socialCredential{Token: token.AccessToken, ExpiresAt: time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)}
}

func (a *app) saveSocialAccounts(ctx context.Context, kind, owner string, accounts []socialAccount) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, owner+":"+kind); err != nil {
		return err
	}
	saved := 0
	for _, account := range accounts {
		var migrated bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cowork_social_migrations WHERE owner_id=$1 AND kind=$2 AND social_subject=$3)`, owner, kind, account.subject).Scan(&migrated); err != nil {
			return err
		}
		if migrated {
			continue
		}
		digest := sha256.Sum256([]byte(owner + "\x00" + kind + "\x00" + account.subject))
		id := base64.RawURLEncoding.EncodeToString(digest[:])
		body, err := json.Marshal(account.credential)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO connections(id,owner_id,kind,social_subject,social_label,credential)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO UPDATE
			SET social_label=EXCLUDED.social_label, credential=EXCLUDED.credential`,
			id, owner, kind, account.subject, account.label, a.sealCredential(owner, id, string(body)))
		if err != nil {
			return err
		}
		saved++
	}
	if saved == 0 {
		return errors.New("These Meta accounts are managed through Cowork Composio.")
	}
	return tx.Commit()
}

func facebookParams(provider socialProvider, token string, params url.Values) url.Values {
	mac := hmac.New(sha256.New, []byte(provider.secret))
	mac.Write([]byte(token))
	params.Set("appsecret_proof", hex.EncodeToString(mac.Sum(nil)))
	return params
}

func (a *app) socialRequest(ctx context.Context, method, endpoint string, params url.Values, token string, output any) error {
	// Only log a fixed operation name and numeric provider error codes. Never log
	// request URLs, response messages, tokens, app secrets, or authorization codes.
	operation := "resource"
	parsed, _ := url.Parse(endpoint)
	if parsed != nil {
		for _, name := range []string{"oauth/access_token", "me", "me/assigned_instagram_accounts"} {
			if strings.HasSuffix(parsed.Path, "/"+name) {
				operation = name
			}
		}
	}
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(params.Encode())
	} else {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errSocialRequest
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := *a.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		slog.Warn("Social API request failed", "operation", operation, "reason", "transport")
		return errSocialRequest
	}
	defer resp.Body.Close()
	const maxBody = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return errSocialRequest
	}
	if resp.StatusCode == http.StatusOK {
		if json.Unmarshal(data, output) != nil {
			return errSocialRequest
		}
		return nil
	}
	var failure struct {
		Error struct {
			Code    int `json:"code"`
			Subcode int `json:"error_subcode"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &failure)
	slog.Warn("Social API request failed", "operation", operation, "http_status", resp.StatusCode, "code", failure.Error.Code, "subcode", failure.Error.Subcode)
	switch failure.Error.Code {
	case 190, 102:
		return errSocialReauth
	case 4, 17, 32, 613, 80001:
		return errSocialLimit
	case 10, 200, 283:
		return errSocialScope
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return errSocialReauth
	case http.StatusForbidden:
		return errSocialScope
	case http.StatusTooManyRequests:
		return errSocialLimit
	default:
		return errSocialRequest
	}
}

// Unified login's /me is a business integration system user, not an Instagram account.
func (a *app) instagramUnifiedAccounts(ctx context.Context, provider socialProvider, code string) ([]socialAccount, error) {
	var token socialToken
	params := url.Values{
		"client_id": {provider.id}, "client_secret": {provider.secret}, "code": {code},
		"redirect_uri": {a.origin + socialCallback("instagram")},
	}
	if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/oauth/access_token", params, "", &token); err != nil {
		return nil, err
	}
	if token.AccessToken == "" || token.ExpiresIn < 0 {
		return nil, errSocialRequest
	}
	var identity struct {
		ClientBusinessID string `json:"client_business_id"`
	}
	if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/me", facebookParams(provider, token.AccessToken, url.Values{"fields": {"client_business_id"}}), token.AccessToken, &identity); err != nil {
		return nil, err
	}
	if !socialSubjectPattern.MatchString(identity.ClientBusinessID) {
		return nil, errSocialRequest
	}
	credential := socialCredential{Token: token.AccessToken, LoginMode: "unified", ClientBusinessID: identity.ClientBusinessID, ConfigID: provider.configID}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	type profile struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	params = facebookParams(provider, token.AccessToken, url.Values{"fields": {"id,username"}, "limit": {"50"}})
	var accounts []socialAccount
	seen := make(map[string]bool)
	for {
		var result socialPage[profile]
		if err := a.socialRequest(ctx, http.MethodGet, provider.graphURL+"/me/assigned_instagram_accounts", params, token.AccessToken, &result); err != nil {
			return nil, err
		}
		if result.Data == nil {
			return nil, errSocialRequest
		}
		for _, profile := range result.Data {
			if !socialSubjectPattern.MatchString(profile.ID) || profile.Username == "" {
				return nil, errSocialRequest
			}
			accounts = append(accounts, socialAccount{profile.ID, "@" + profile.Username, credential})
		}
		if result.Paging.Next == "" {
			return accounts, nil
		}
		next := result.nextCursor()
		if next == "" || seen[next] {
			return nil, errSocialRequest
		}
		seen[next] = true
		params.Set("after", next)
	}
}
