package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestCodexExecutorRefreshQuotaProbePopulatesSignals(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-access-token" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Chatgpt-Account-Id") != "account-1" {
			t.Errorf("Chatgpt-Account-Id = %q", r.Header.Get("Chatgpt-Account-Id"))
		}
		if r.Header.Get("Originator") != codexOriginator {
			t.Errorf("Originator = %q", r.Header.Get("Originator"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary":{"used_percent":0,"window_minutes":300},"secondary":{"used_percent":13,"window_minutes":10080,"reset_at":1797975699}},"model_usage":{"gpt-6-astra":{"available":true,"available_at":null}},"additional_rate_limits":null}`))
	}))
	defer server.Close()
	previousURL := codexQuotaUsageURL
	codexQuotaUsageURL = server.URL
	t.Cleanup(func() { codexQuotaUsageURL = previousURL })

	now := time.Now()
	auth := &cliproxyauth.Auth{
		ID:       "codex-quota-probe-test",
		Provider: "codex",
		Metadata: map[string]any{
			"access_token": "test-access-token",
			"account_id":   "account-1",
		},
		ModelStates: map[string]*cliproxyauth.ModelState{
			"gpt-6.3-astra": {
				Status:      cliproxyauth.StatusError,
				Unavailable: true,
				UpdatedAt:   now.Add(-time.Hour),
				Quota: cliproxyauth.QuotaState{
					Exceeded:      true,
					Reason:        "quota",
					NextRecoverAt: now.Add(48 * time.Hour),
				},
			},
		},
	}
	updated, errRefresh := NewCodexExecutor(nil).Refresh(context.Background(), auth)
	if errRefresh != nil {
		t.Fatalf("Refresh() error = %v", errRefresh)
	}
	if updated == nil || updated.Quota.Signals["X-Codex-Quota-Probe"] != "wham-usage" {
		t.Fatalf("probe signals missing: %#v", updated)
	}
	if updated.Quota.Signals["X-Codex-Allowed"] != "true" || updated.Quota.Signals["X-Codex-Secondary-Used-Percent"] != "13" {
		t.Fatalf("unexpected probe signals: %#v", updated.Quota.Signals)
	}
	modelUsage := ojson.GetBytes([]byte(updated.Quota.Signals["X-Codex-Model-Usage"]), "gpt-6-astra.available")
	if modelUsage.Type != ojson.True {
		t.Fatalf("model usage availability = %#v", modelUsage)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("quota probe requests = %d, want 1", got)
	}
}

func TestCodexExecutorRefreshSkipsQuotaProbeWithoutActiveCooldown(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	previousURL := codexQuotaUsageURL
	codexQuotaUsageURL = server.URL
	t.Cleanup(func() { codexQuotaUsageURL = previousURL })

	auth := &cliproxyauth.Auth{
		ID:       "codex-quota-probe-healthy",
		Provider: "codex",
		Metadata: map[string]any{
			"access_token": "test-access-token",
			"account_id":   "account-1",
		},
	}
	if _, errRefresh := NewCodexExecutor(nil).Refresh(context.Background(), auth); errRefresh != nil {
		t.Fatalf("Refresh() error = %v", errRefresh)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("healthy auth quota probe requests = %d, want 0", got)
	}
}
