package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

type responsesMixedPoolExecutor struct {
	initialFailureStreamExecutor
	calls int
}

func (*responsesMixedPoolExecutor) Identifier() string { return "codex" }

func (e *responsesMixedPoolExecutor) Execute(_ context.Context, _ *coreauth.Auth, _ coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	e.calls++
	return coreexecutor.Response{Payload: []byte(`{"id":"resp-recovered","object":"response","status":"completed"}`)}, nil
}

// Reproduce the actual Codex Responses route without network, credentials or sleeps.
func TestResponsesMixedPoolOverloadIsNotUsageLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	manager := coreauth.NewManager(nil, &coreauth.RoundRobinSelector{}, nil)
	manager.SetRetryConfig(0, 0, 0)
	exec := &responsesMixedPoolExecutor{}
	manager.RegisterExecutor(exec)
	const model = "codex-mixed-overload-regression"
	now := time.Now()

	register := func(id string, delay time.Duration, quota bool) {
		t.Helper()
		state := &coreauth.ModelState{Status: coreauth.StatusActive, Unavailable: true, NextRetryAfter: now.Add(delay)}
		if quota {
			state.Quota = coreauth.QuotaState{Exceeded: true, NextRecoverAt: now.Add(delay)}
			state.LastError = &coreauth.Error{Code: "usage_limit_reached", HTTPStatus: http.StatusTooManyRequests, Message: "quota exhausted"}
		} else {
			state.LastError = &coreauth.Error{Code: "server_is_overloaded", HTTPStatus: http.StatusServiceUnavailable, Message: "upstream overloaded"}
		}
		candidate := &coreauth.Auth{ID: id, Provider: "codex", Status: coreauth.StatusActive, ModelStates: map[string]*coreauth.ModelState{model: state}}
		registry.GetGlobalRegistry().RegisterClient(id, candidate.Provider, []*registry.ModelInfo{{ID: model}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
		if _, err := manager.Register(ctx, candidate); err != nil {
			t.Fatal(err)
		}
	}
	register("codex-mixed-test-overload", 6*time.Minute, false)
	register("codex-mixed-test-quota-a", 120*time.Hour, true)
	register("codex-mixed-test-quota-b", 121*time.Hour, true)

	router := gin.New()
	handler := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager))
	router.POST("/v1/responses", handler.Responses)
	request := func(stream bool) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"model":%q,"input":"fixture","stream":%t}`, model, stream)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Codex-Window-Id", "mixed-pool-test")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	for _, stream := range []bool{false, true, false} {
		got := request(stream)
		if got.Code != http.StatusServiceUnavailable {
			t.Fatalf("stream=%t: status=%d body=%s, want 503", stream, got.Code, got.Body.String())
		}
		if seconds, err := strconv.Atoi(got.Header().Get("Retry-After")); err != nil || seconds < 355 || seconds > 360 {
			t.Fatalf("stream=%t: Retry-After=%q, want near 360s", stream, got.Header().Get("Retry-After"))
		}
		var body struct {
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error.Type == "usage_limit_reached" || body.Error.Code == "usage_limit_reached" {
			t.Fatalf("stream=%t: transient pool mislabeled quota: %s", stream, got.Body.String())
		}
	}
	if exec.calls != 0 {
		t.Fatalf("provider called %d times during cooldown", exec.calls)
	}

	// Simulate availability after cooldown without sleeping or touching the other credentials.
	recovered := &coreauth.Auth{ID: "codex-mixed-test-overload", Provider: "codex", Status: coreauth.StatusActive,
		ModelStates: map[string]*coreauth.ModelState{model: {Status: coreauth.StatusActive}},
	}
	if _, err := manager.Update(ctx, recovered); err != nil {
		t.Fatal(err)
	}
	got := request(false)
	if got.Code != http.StatusOK || exec.calls != 1 || !strings.Contains(got.Body.String(), "resp-recovered") {
		t.Fatalf("after recovery: status=%d calls=%d body=%s", got.Code, exec.calls, got.Body.String())
	}
}
