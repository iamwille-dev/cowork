package connections

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSocialDiagnosticsExcludeCredentials(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	a := &app{httpClient: &http.Client{Transport: testGitHubTransport(func(r *http.Request) (*http.Response, error) {
		reply := httptest.NewRecorder()
		reply.WriteHeader(http.StatusBadRequest)
		reply.Body.WriteString(`{"error":{"code":190,"error_subcode":123,"message":"secret-token secret-code secret-app"}}`)
		return reply.Result(), nil
	})}}
	err := a.socialRequest(context.Background(), http.MethodGet, "https://graph.facebook.com/v27.0/oauth/access_token", url.Values{"client_secret": {"secret-app"}, "code": {"secret-code"}}, "secret-token", &socialToken{})
	if !errors.Is(err, errSocialReauth) {
		t.Fatalf("unexpected error: %v", err)
	}
	output := logs.String()
	for _, want := range []string{"operation=oauth/access_token", "http_status=400", "code=190", "subcode=123"} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing diagnostic %s", want)
		}
	}
	for _, secret := range []string{"secret-token", "secret-code", "secret-app"} {
		if strings.Contains(output, secret) {
			t.Fatal("credential leaked in diagnostics")
		}
	}
}
