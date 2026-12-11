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

// codexMaxRetryAfter is the longest wait a Codex client is told to sleep on.
// Codex honors Retry-After without telling the user, so a quota reset hours
// away left turns hanging silently until someone noticed.
const codexMaxRetryAfter = time.Minute

// WriteErrorResponse keeps Codex clients from sleeping on a long Retry-After.
// The proxy's own exhausted-pool error becomes Codex's terminal
// usage_limit_reached with the reset time. An explicit plugin or upstream body
// keeps its status and body and only loses the long Retry-After. Other clients
// get the base behavior.
func (h *OpenAIResponsesAPIHandler) WriteErrorResponse(c *gin.Context, msg *interfaces.ErrorMessage) {
	if !isCodexResponsesClientRequest(c) || c.Writer.Written() {
		h.BaseAPIHandler.WriteErrorResponse(c, msg)
		return
	}
	explicitBody := msg != nil && msg.DirectResponse && len(msg.Body) > 0
	if resetIn := responsesPoolRecovery(msg); resetIn > codexMaxRetryAfter && !explicitBody {
		writeResponsesUsageLimit(c, msg, resetIn, time.Now())
		return
	}
	writer := c.Writer
	c.Writer = &codexRetryAfterLimiter{ResponseWriter: writer}
	defer func() { c.Writer = writer }()
	h.BaseAPIHandler.WriteErrorResponse(c, msg)
}

func responsesPoolRecovery(msg *interfaces.ErrorMessage) time.Duration {
	if msg == nil || msg.Error == nil {
		return 0
	}
	return retryAfterSeconds(coreauth.SafeResponseHeaders(msg.Error).Get("Retry-After"))
}

func retryAfterSeconds(value string) time.Duration {
	seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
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

// codexRetryAfterLimiter drops a Retry-After longer than codexMaxRetryAfter
// just before the headers go out.
type codexRetryAfterLimiter struct {
	gin.ResponseWriter
}

func (w *codexRetryAfterLimiter) limit() {
	if !w.ResponseWriter.Written() && retryAfterSeconds(w.Header().Get("Retry-After")) > codexMaxRetryAfter {
		w.Header().Del("Retry-After")
		w.Header().Del("Retry-After-Ms")
	}
}

func (w *codexRetryAfterLimiter) WriteHeaderNow() {
	w.limit()
	w.ResponseWriter.WriteHeaderNow()
}

func (w *codexRetryAfterLimiter) Write(data []byte) (int, error) {
	w.limit()
	return w.ResponseWriter.Write(data)
}

func (w *codexRetryAfterLimiter) WriteString(s string) (int, error) {
	w.limit()
	return w.ResponseWriter.WriteString(s)
}
