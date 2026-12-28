package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// An upstream reset must lift a cooldown recorded while the refresh loop was
// already running, long before the access token is due for renewal.
func TestCodexQuotaCooldownClearsAfterUpstreamReset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"rate_limit":{"allowed":true,"limit_reached":false}}`))
	}))
	defer server.Close()
	previousURL := codexQuotaUsageURL
	codexQuotaUsageURL = server.URL
	t.Cleanup(func() { codexQuotaUsageURL = previousURL })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manager := cliproxyauth.NewManager(nil, nil, nil)
	manager.RegisterExecutor(NewCodexExecutor(nil))
	if _, err := manager.Register(ctx, &cliproxyauth.Auth{
		ID:       "codex-quota-recheck",
		Provider: "codex",
		Metadata: map[string]any{
			"access_token":  "test-access-token",
			"refresh_token": "test-refresh-token",
			"account_id":    "account-1",
			"expired":       time.Now().Add(10 * 24 * time.Hour).Format(time.RFC3339),
			"last_refresh":  time.Now().Add(-time.Hour).Format(time.RFC3339),
		},
	}); err != nil {
		t.Fatal(err)
	}
	manager.StartAutoRefresh(ctx, time.Second)
	defer manager.StopAutoRefresh()
	time.Sleep(200 * time.Millisecond)

	retryAfter := 5 * 24 * time.Hour
	manager.MarkResult(ctx, cliproxyauth.Result{
		AuthID: "codex-quota-recheck", Provider: "codex", Model: "gpt-6.3-astra", RetryAfter: &retryAfter,
		Error: &cliproxyauth.Error{HTTPStatus: http.StatusTooManyRequests, Message: "usage_limit_reached"},
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		auth, _ := manager.GetByID("codex-quota-recheck")
		state := auth.ModelStates["gpt-6.3-astra"]
		if state != nil && !state.Quota.Exceeded {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("cooldown still active after upstream reset: %#v", state)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
