package auth

import (
	"testing"
	"time"
)

func codexProbeSignalsForTest(modelUsage string) map[string]string {
	signals := map[string]string{
		codexQuotaProbeMarkerKey:       codexQuotaProbeMarkerValue,
		codexQuotaProbeAllowedKey:      "true",
		codexQuotaProbeLimitReachedKey: "false",
		codexQuotaProbeSpendReachedKey: "false",
	}
	if modelUsage != "" {
		signals[codexQuotaProbeModelUsageKey] = modelUsage
	}
	return signals
}

func TestCodexQuotaRevalidationScheduleForActiveCooldown(t *testing.T) {
	now := time.Unix(1000, 0)
	auth := &Auth{
		Provider:        "codex",
		LastRefreshedAt: now.Add(-30 * time.Minute),
		ModelStates: map[string]*ModelState{
			"gpt-6.3-astra": {
				Status:      StatusError,
				Unavailable: true,
				Quota:       QuotaState{Exceeded: true, Reason: "quota", NextRecoverAt: now.Add(48 * time.Hour)},
			},
		},
	}
	if !CodexQuotaRevalidationNeeded(auth, now) {
		t.Fatal("expected active model quota cooldown to need revalidation")
	}
	next, due := codexQuotaRevalidateAt(auth, now)
	if !due {
		t.Fatal("expected quota revalidation schedule")
	}
	want := auth.LastRefreshedAt.Add(codexQuotaRevalidateInterval)
	if !next.Equal(want) {
		t.Fatalf("next revalidation = %v, want %v", next, want)
	}
	auth.LastRefreshedAt = time.Time{}
	auth.Quota.ObservedAt = time.Time{}
	next, due = codexQuotaRevalidateAt(auth, now)
	if !due || !next.Equal(now) {
		t.Fatalf("unscheduled cooldown = (%v, %v), want immediate", next, due)
	}
	auth.ModelStates["gpt-6.3-astra"].Quota.NextRecoverAt = now.Add(-time.Minute)
	if CodexQuotaRevalidationNeeded(auth, now) || func() bool { _, ok := codexQuotaRevalidateAt(auth, now); return ok }() {
		t.Fatal("expired cooldown must not schedule revalidation")
	}
}

func TestApplyCodexQuotaRestorationModelScoped(t *testing.T) {
	now := time.Unix(2000, 0)
	baseTime := now.Add(-time.Hour)
	existing := &Auth{
		Provider: "codex",
		ModelStates: map[string]*ModelState{
			"gpt-6.3-astra": {
				Status:         StatusError,
				Unavailable:    true,
				StatusMessage:  "quota",
				NextRetryAfter: now.Add(24 * time.Hour),
				UpdatedAt:      baseTime,
				Quota: QuotaState{
					Exceeded:      true,
					Reason:        "quota",
					NextRecoverAt: now.Add(24 * time.Hour),
					ObservedAt:    baseTime,
				},
			},
			"gpt-5.3-codex-spark": {
				Status:         StatusError,
				Unavailable:    true,
				NextRetryAfter: now.Add(24 * time.Hour),
				UpdatedAt:      baseTime,
				Quota: QuotaState{
					Exceeded:      true,
					Reason:        "quota",
					NextRecoverAt: now.Add(24 * time.Hour),
					ObservedAt:    baseTime,
				},
			},
		},
	}
	updated := existing.Clone()
	updated.Quota.ObservedAt = now
	updated.Quota.Signals = codexProbeSignalsForTest(`{"gpt-6-astra":{"available":true,"available_at":null},"gpt-5.3-codex-spark":{"available":false,"available_at":2050}}`)
	if !applyCodexQuotaRestoration(updated, existing, now) {
		t.Fatal("expected Astra cooldown to restore from fresh usage probe")
	}
	astra := updated.ModelStates["gpt-6.3-astra"]
	if astra.Quota.Exceeded || !astra.NextRetryAfter.IsZero() || astra.Unavailable || astra.Status != StatusActive {
		t.Fatalf("Astra state was not restored: %+v", astra)
	}
	spark := updated.ModelStates["gpt-5.3-codex-spark"]
	if !spark.Quota.Exceeded || spark.NextRetryAfter.IsZero() {
		t.Fatalf("unavailable Spark state was cleared: %+v", spark)
	}
}

func TestApplyCodexQuotaRestorationRejectsStaleOrUnavailableProbe(t *testing.T) {
	now := time.Unix(3000, 0)
	cooldownAt := now.Add(-10 * time.Minute)
	existing := &Auth{
		Provider: "codex",
		ModelStates: map[string]*ModelState{
			"gpt-6.3-astra": {
				Status:         StatusError,
				Unavailable:    true,
				UpdatedAt:      cooldownAt,
				NextRetryAfter: now.Add(time.Hour),
				Quota: QuotaState{
					Exceeded:      true,
					Reason:        "quota",
					NextRecoverAt: now.Add(time.Hour),
					ObservedAt:    cooldownAt,
				},
			},
		},
	}
	fresh := existing.Clone()
	fresh.Quota.ObservedAt = now
	fresh.Quota.Signals = codexProbeSignalsForTest(`{"gpt-6-astra":{"available":false,"available_at":3100}}`)
	if applyCodexQuotaRestoration(fresh, existing, now) {
		t.Fatal("unavailable model probe must not restore cooldown")
	}
	stale := existing.Clone()
	stale.Quota.ObservedAt = cooldownAt.Add(-time.Minute)
	stale.Quota.Signals = codexProbeSignalsForTest(`{"gpt-6-astra":{"available":true}}`)
	if applyCodexQuotaRestoration(stale, existing, now) {
		t.Fatal("stale probe must not restore cooldown")
	}
	limitReached := existing.Clone()
	limitReached.Quota.ObservedAt = now
	signals := codexProbeSignalsForTest(`{"gpt-6-astra":{"available":true}}`)
	signals[codexQuotaProbeLimitReachedKey] = "true"
	limitReached.Quota.Signals = signals
	if applyCodexQuotaRestoration(limitReached, existing, now) {
		t.Fatal("limit_reached probe must not restore cooldown")
	}
}

func TestApplyCodexQuotaRestorationCredentialQuota(t *testing.T) {
	now := time.Unix(4000, 0)
	cooldownAt := now.Add(-time.Hour)
	existing := &Auth{
		Provider:  "codex",
		UpdatedAt: cooldownAt,
		Quota: QuotaState{
			Exceeded:      true,
			Reason:        "credential_quota",
			NextRecoverAt: now.Add(72 * time.Hour),
			ObservedAt:    cooldownAt,
		},
		ModelStates: map[string]*ModelState{
			"gpt-6.3-astra": {
				Status:                    StatusError,
				Unavailable:               true,
				UpdatedAt:                 cooldownAt,
				NextRetryAfter:            now.Add(72 * time.Hour),
				credentialQuotaPropagated: true,
				Quota: QuotaState{
					Exceeded:      true,
					Reason:        "credential_quota",
					NextRecoverAt: now.Add(72 * time.Hour),
				},
			},
		},
	}
	updated := existing.Clone()
	updated.Quota.ObservedAt = now
	updated.Quota.Signals = codexProbeSignalsForTest(`{"gpt-6-astra":{"available":true}}`)
	if !applyCodexQuotaRestoration(updated, existing, now) {
		t.Fatal("expected credential quota cooldown to restore from fresh allowed probe")
	}
	if updated.Quota.Exceeded || updated.Unavailable {
		t.Fatalf("credential quota remained active: %+v", updated.Quota)
	}
	state := updated.ModelStates["gpt-6.3-astra"]
	if state.Quota.Exceeded || state.credentialQuotaPropagated || state.Unavailable {
		t.Fatalf("propagated model quota remained active: %+v", state)
	}
}
