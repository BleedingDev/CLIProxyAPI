package auth

import (
	"regexp"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
)

const (
	codexQuotaRevalidateInterval = 5 * time.Minute

	codexQuotaProbeMarkerKey           = "X-Codex-Quota-Probe"
	codexQuotaProbeMarkerValue         = "wham-usage"
	codexQuotaProbeAllowedKey          = "X-Codex-Allowed"
	codexQuotaProbeLimitReachedKey     = "X-Codex-Limit-Reached"
	codexQuotaProbeSpendReachedKey     = "X-Codex-Spend-Control-Reached"
	codexQuotaProbeReachedTypeKey      = "X-Codex-Rate-Limit-Reached-Type"
	codexQuotaProbeModelUsageKey       = "X-Codex-Model-Usage"
	codexQuotaProbeAdditionalLimitsKey = "X-Codex-Additional-Rate-Limits"
)

var codexQuotaMajorVersionPattern = regexp.MustCompile(`^(gpt-[0-9]+)\.[0-9]+(.*)$`)

func isCodexQuotaCooldownReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "quota", "credential_quota":
		return true
	default:
		return false
	}
}

func codexActiveQuotaCooldownRecoverAt(a *Auth, now time.Time) (time.Time, bool) {
	if a == nil || !strings.EqualFold(strings.TrimSpace(a.Provider), "codex") {
		return time.Time{}, false
	}
	var earliest time.Time
	consider := func(exceeded bool, reason string, recoverAt time.Time) {
		if !exceeded || !isCodexQuotaCooldownReason(reason) || !recoverAt.After(now) {
			return
		}
		if earliest.IsZero() || recoverAt.Before(earliest) {
			earliest = recoverAt
		}
	}
	consider(a.Quota.Exceeded, a.Quota.Reason, a.Quota.NextRecoverAt)
	for _, state := range a.ModelStates {
		if state == nil || state.Status == StatusDisabled {
			continue
		}
		consider(state.Quota.Exceeded, state.Quota.Reason, state.Quota.NextRecoverAt)
	}
	if earliest.IsZero() {
		return time.Time{}, false
	}
	return earliest, true
}

// CodexQuotaRevalidationNeeded reports whether a Codex credential has an active
// quota cooldown whose upstream availability should be revalidated before its
// stored reset deadline. Codex can reset quota or model-specific availability
// earlier than the deadline returned by a 429 response.
func CodexQuotaRevalidationNeeded(a *Auth, now time.Time) bool {
	if a == nil || strings.EqualFold(strings.TrimSpace(a.Provider), "codex") == false {
		return false
	}
	if a.Quota.Exceeded && isCodexQuotaCooldownReason(a.Quota.Reason) && a.Quota.NextRecoverAt.After(now) {
		return true
	}
	for _, state := range a.ModelStates {
		if state == nil || state.Status == StatusDisabled {
			continue
		}
		if state.Quota.Exceeded && isCodexQuotaCooldownReason(state.Quota.Reason) && state.Quota.NextRecoverAt.After(now) {
			return true
		}
	}
	return false
}

// codexQuotaRevalidateAt returns the next periodic quota revalidation instant for
// a Codex credential with active quota cooldowns, bounded by the earliest stored
// recovery deadline. Healthy credentials are never scheduled by this helper.
func codexQuotaRevalidateAt(a *Auth, now time.Time) (time.Time, bool) {
	recoverAt, due := codexActiveQuotaCooldownRecoverAt(a, now)
	if !due {
		return time.Time{}, false
	}
	since := a.LastRefreshedAt
	if since.IsZero() {
		since = a.Quota.ObservedAt
	}
	if since.IsZero() {
		return now, true
	}
	next := since.Add(codexQuotaRevalidateInterval)
	if next.After(recoverAt) {
		next = recoverAt
	}
	return next, true
}

func codexModelQuotaStateRestorable(state *ModelState, observedAt, now time.Time) bool {
	if state == nil || state.Status == StatusDisabled {
		return false
	}
	if !state.Quota.Exceeded || strings.TrimSpace(state.Quota.Reason) != "quota" || !state.Quota.NextRecoverAt.After(now) {
		return false
	}
	if !state.UpdatedAt.IsZero() && observedAt.Before(state.UpdatedAt) {
		return false
	}
	if !state.Quota.ObservedAt.IsZero() && observedAt.Before(state.Quota.ObservedAt) {
		return false
	}
	return true
}

// applyCodexQuotaRestoration clears Codex quota cooldowns early when a fresh
// /wham/usage probe shows the account limit is no longer reached and (for a
// model-scoped cooldown) that model is available again. It never clears
// unrelated auth force cooldowns, unauthorized failures, or independent sibling
// model cooldowns that the probe does not mark available.
func applyCodexQuotaRestoration(auth, existing *Auth, now time.Time) bool {
	if auth == nil || existing == nil || !strings.EqualFold(strings.TrimSpace(existing.Provider), "codex") {
		return false
	}
	if hasUnauthorizedAuthFailure(existing) {
		return false
	}
	if strings.TrimSpace(auth.Quota.Signals[codexQuotaProbeMarkerKey]) != codexQuotaProbeMarkerValue {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(auth.Quota.Signals[codexQuotaProbeAllowedKey]), "true") ||
		!strings.EqualFold(strings.TrimSpace(auth.Quota.Signals[codexQuotaProbeLimitReachedKey]), "false") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(auth.Quota.Signals[codexQuotaProbeSpendReachedKey]), "true") {
		return false
	}
	if reachedType := strings.TrimSpace(auth.Quota.Signals[codexQuotaProbeReachedTypeKey]); reachedType != "" && !strings.EqualFold(reachedType, "none") {
		return false
	}
	observedAt := auth.Quota.ObservedAt
	if observedAt.IsZero() || observedAt.After(now) {
		return false
	}
	if existing.Quota.Exceeded && isCodexQuotaCooldownReason(existing.Quota.Reason) && existing.Quota.NextRecoverAt.After(now) {
		if !existing.Quota.ObservedAt.IsZero() && observedAt.Before(existing.Quota.ObservedAt) {
			return false
		}
		if !existing.UpdatedAt.IsZero() && observedAt.Before(existing.UpdatedAt) {
			return false
		}
		releaseCredentialQuota(auth, existing, now, true)
		return true
	}
	released := false
	for model, state := range auth.ModelStates {
		if state == nil {
			continue
		}
		existingState := existing.ModelStates[model]
		if existingState == nil {
			existingState = state
		}
		if !codexModelQuotaStateRestorable(state, observedAt, now) || !codexModelQuotaStateRestorable(existingState, observedAt, now) {
			continue
		}
		if !codexProbeAllowsModel(auth.Quota.Signals, model, now) {
			continue
		}
		resetModelState(state, now)
		released = true
	}
	if !released {
		return false
	}
	applyCooldownFields(&auth.Quota, QuotaState{})
	updateAggregatedAvailability(auth, now)
	if !auth.Unavailable && auth.Status == StatusError {
		auth.Status = StatusActive
		auth.StatusMessage = ""
		auth.LastError = nil
	}
	return true
}

func codexProbeAllowsModel(signals map[string]string, model string, now time.Time) bool {
	if !strings.EqualFold(strings.TrimSpace(signals[codexQuotaProbeAllowedKey]), "true") ||
		!strings.EqualFold(strings.TrimSpace(signals[codexQuotaProbeLimitReachedKey]), "false") {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(signals[codexQuotaProbeSpendReachedKey]), "true") {
		return false
	}
	if reachedType := strings.TrimSpace(signals[codexQuotaProbeReachedTypeKey]); reachedType != "" && !strings.EqualFold(reachedType, "none") {
		return false
	}
	if raw := strings.TrimSpace(signals[codexQuotaProbeModelUsageKey]); raw != "" {
		root := ojson.ParseBytes([]byte(raw))
		if root.Exists() && root.IsObject() {
			matched := false
			allowed := true
			root.ForEach(func(key, value ojson.Result) bool {
				if !codexQuotaModelNameMatches(model, key.String()) {
					return true
				}
				matched = true
				if available := value.Get("available"); available.Exists() && available.Type != ojson.Null && available.Type != ojson.True {
					allowed = false
					return false
				}
				if availableAt := value.Get("available_at"); availableAt.Exists() && availableAt.Type == ojson.Number && availableAt.Int() > now.Unix() {
					allowed = false
					return false
				}
				return true
			})
			if matched {
				return allowed
			}
		}
	}
	if codexProbeAdditionalLimitBlocks(signals[codexQuotaProbeAdditionalLimitsKey], model) {
		return false
	}
	return true
}

func codexProbeAdditionalLimitBlocks(raw, model string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	root := ojson.ParseBytes([]byte(raw))
	if !root.Exists() {
		return false
	}
	blocked := false
	check := func(name string, value ojson.Result) {
		if blocked || !codexQuotaModelNameMatches(model, name) {
			return
		}
		if v := value.Get("limit_reached"); v.Exists() && v.Type == ojson.True {
			blocked = true
			return
		}
		if v := value.Get("rate_limit.limit_reached"); v.Exists() && v.Type == ojson.True {
			blocked = true
			return
		}
		if v := value.Get("rate_limit.allowed"); v.Exists() && v.Type == ojson.False {
			blocked = true
		}
	}
	if root.IsArray() {
		root.ForEach(func(_, value ojson.Result) bool {
			name := ""
			if valueName := value.Get("limit_name"); valueName.Type == ojson.String {
				name = valueName.String()
			} else if valueName := value.Get("limitName"); valueName.Type == ojson.String {
				name = valueName.String()
			} else if valueName := value.Get("name"); valueName.Type == ojson.String {
				name = valueName.String()
			}
			check(name, value)
			return !blocked
		})
		return blocked
	}
	if root.IsObject() {
		root.ForEach(func(key, value ojson.Result) bool {
			name := key.String()
			if valueName := value.Get("limit_name"); valueName.Type == ojson.String && strings.TrimSpace(valueName.String()) != "" {
				name = valueName.String()
			} else if valueName := value.Get("limitName"); valueName.Type == ojson.String && strings.TrimSpace(valueName.String()) != "" {
				name = valueName.String()
			}
			check(name, value)
			return !blocked
		})
	}
	return blocked
}

func codexQuotaModelNameMatches(model, usageModel string) bool {
	a := normalizeCodexQuotaModelName(model)
	b := normalizeCodexQuotaModelName(usageModel)
	return a != "" && a == b
}

func normalizeCodexQuotaModelName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if index := strings.LastIndex(s, "/"); index >= 0 {
		s = s[index+1:]
	}
	for _, suffix := range []string{"-xhigh", "-high", "-medium", "-low"} {
		if strings.HasSuffix(s, suffix) {
			s = strings.TrimSuffix(s, suffix)
			break
		}
	}
	if match := codexQuotaMajorVersionPattern.FindStringSubmatch(s); match != nil {
		s = match[1] + match[2]
	}
	return strings.TrimSpace(s)
}
