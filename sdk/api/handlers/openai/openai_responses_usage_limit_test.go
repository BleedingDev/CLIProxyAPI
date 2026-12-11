package openai

import (
	"net/http"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Codex sleeps silently on Retry-After, so an exhausted quota pool must come
// back as a terminal usage limit with its reset time, never a long Retry-After.
func TestResponsesExhaustedPoolIsTerminalUsageLimit(t *testing.T) {
	h, recorder, c, _ := newResponsesStreamTestHandler(t)
	h.WriteErrorResponse(c, &interfaces.ErrorMessage{
		StatusCode: http.StatusServiceUnavailable,
		Error:      coreauth.NewModelCooldownError("gpt-6.2-sol", "codex", 8*time.Hour),
	})

	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After = %q, want none", got)
	}
	body := recorder.Body.Bytes()
	if typ := ojson.GetBytes(body, "error.type").String(); typ != "usage_limit_reached" {
		t.Fatalf("error.type = %q, body %s", typ, body)
	}
	if reset := ojson.GetBytes(body, "error.resets_in_seconds").Int(); reset < 8*3600-1 || reset > 8*3600 {
		t.Fatalf("resets_in_seconds = %d", reset)
	}
}

func TestResponsesShortCooldownKeepsRetryAfter(t *testing.T) {
	h, recorder, c, _ := newResponsesStreamTestHandler(t)
	h.WriteErrorResponse(c, &interfaces.ErrorMessage{
		StatusCode: http.StatusTooManyRequests,
		Error:      coreauth.NewModelCooldownError("gpt-6.2-sol", "codex", 20*time.Second),
	})

	if recorder.Header().Get("Retry-After") != "20" {
		t.Fatalf("Retry-After = %q, want 20", recorder.Header().Get("Retry-After"))
	}
	if typ := ojson.GetBytes(recorder.Body.Bytes(), "error.type").String(); typ == "usage_limit_reached" {
		t.Fatal("short cooldown reported as a usage limit")
	}
}
