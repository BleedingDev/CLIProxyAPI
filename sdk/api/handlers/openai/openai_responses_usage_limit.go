package openai

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// responsesMaxRetryAfter is the longest pool recovery a Responses client is
// told to wait for. Codex sleeps on Retry-After without telling the user, so a
// quota reset hours away left turns hanging silently until someone noticed.
// Anything longer is reported as Codex's terminal usage_limit_reached instead.
const responsesMaxRetryAfter = time.Minute

// WriteErrorResponse reports a credential pool that recovers only after
// responsesMaxRetryAfter as a terminal 429 usage_limit_reached carrying the
// reset time, with no Retry-After. Every other error keeps the base behavior.
func (h *OpenAIResponsesAPIHandler) WriteErrorResponse(c *gin.Context, msg *interfaces.ErrorMessage) {
	if resetIn := responsesPoolRecovery(msg); resetIn > responsesMaxRetryAfter && !c.Writer.Written() {
		writeResponsesUsageLimit(c, msg, resetIn, time.Now())
		return
	}
	h.BaseAPIHandler.WriteErrorResponse(c, msg)
}

func responsesPoolRecovery(msg *interfaces.ErrorMessage) time.Duration {
	if msg == nil || msg.Error == nil {
		return 0
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(coreauth.SafeResponseHeaders(msg.Error).Get("Retry-After")), 10, 64)
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func writeResponsesUsageLimit(c *gin.Context, msg *interfaces.ErrorMessage, resetIn time.Duration, now time.Time) {
	seconds := int64(resetIn / time.Second)
	body, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"type":              "usage_limit_reached",
			"code":              "usage_limit_reached",
			"message":           strings.TrimSpace(msg.Error.Error()),
			"resets_in_seconds": seconds,
			"resets_at":         now.Unix() + seconds,
		},
	})
	c.Writer.Header().Del("Retry-After")
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Status(http.StatusTooManyRequests)
	_, _ = c.Writer.Write(body)
}
