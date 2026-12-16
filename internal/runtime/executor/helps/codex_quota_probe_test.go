package helps

import (
	"testing"
)

func TestParseCodexUsageProbeSignals(t *testing.T) {
	payload := []byte(`{
		"plan_type":"plus",
		"rate_limit":{
			"allowed":true,
			"limit_reached":false,
			"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":8205,"reset_at":1797439340},
			"secondary_window":{"used_percent":13,"limit_window_seconds":604800,"reset_after_seconds":544563,"reset_at":1797975699}
		},
		"additional_rate_limits":null,
		"model_usage":{"gpt-6-astra":{"available":true,"available_at":null}},
		"spend_control":{"reached":false}
	}`)
	signals := ParseCodexUsageProbeSignals(payload)
	if signals == nil {
		t.Fatal("ParseCodexUsageProbeSignals returned nil")
	}
	want := map[string]string{
		CodexQuotaProbeMarker:                   CodexQuotaProbeWhamUsage,
		"X-Codex-Plan-Type":                     "plus",
		CodexQuotaProbeAllowed:                  "true",
		CodexQuotaProbeLimitReached:             "false",
		"X-Codex-Primary-Used-Percent":          "0",
		"X-Codex-Primary-Window-Minutes":        "300",
		"X-Codex-Primary-Reset-After-Seconds":   "8205",
		"X-Codex-Primary-Reset-At":              "1797439340",
		"X-Codex-Secondary-Used-Percent":        "13",
		"X-Codex-Secondary-Window-Minutes":      "10080",
		"X-Codex-Secondary-Reset-After-Seconds": "544563",
		"X-Codex-Secondary-Reset-At":            "1797975699",
		CodexQuotaProbeSpendReached:             "false",
	}
	for key, value := range want {
		if got := signals[key]; got != value {
			t.Errorf("signal %s = %q, want %q", key, got, value)
		}
	}
	if _, ok := signals[CodexQuotaProbeAdditionalLimits]; ok {
		t.Fatal("null additional_rate_limits must not emit a signal")
	}
	if signals[CodexQuotaProbeModelUsage] == "" {
		t.Fatal("model_usage signal missing")
	}
}

func TestParseCodexUsageProbeSignalsRejectsInvalidPayload(t *testing.T) {
	if got := ParseCodexUsageProbeSignals(nil); got != nil {
		t.Fatalf("nil payload signals = %#v, want nil", got)
	}
	if got := ParseCodexUsageProbeSignals([]byte(`not-json`)); got != nil {
		t.Fatalf("invalid payload signals = %#v, want nil", got)
	}
}
