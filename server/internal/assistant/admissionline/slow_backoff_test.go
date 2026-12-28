package admissionline

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestValidateSlowCandidateBackoff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     *assistantwire.SlowCandidateBackoffConfig
		wantErr bool
	}{
		{"nil default off", nil, false},
		{"zero value", &assistantwire.SlowCandidateBackoffConfig{}, false},
		{"enabled defaults", &assistantwire.SlowCandidateBackoffConfig{Enabled: true}, false},
		{"valid bounds", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, ProbeTimeoutMS: 8000, CooldownSeconds: 600, MaxCandidates: 32}, false},
		{"negative probe timeout", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, ProbeTimeoutMS: -1}, true},
		{"probe timeout above 8s", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, ProbeTimeoutMS: 8001}, true},
		{"negative cooldown", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, CooldownSeconds: -1}, true},
		{"excessive cooldown", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, CooldownSeconds: 601}, true},
		{"negative max candidates", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, MaxCandidates: -1}, true},
		{"excessive max candidates", &assistantwire.SlowCandidateBackoffConfig{Enabled: true, MaxCandidates: 33}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSettings(assistantwire.AdmissionSettings{SlowCandidateBackoff: tc.cfg})
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateSettings(%+v) err=%v, wantErr=%v", tc.cfg, err, tc.wantErr)
			}
		})
	}
}

func TestDecodeAdmissionSettingsSlowBackoffStrictAndOuterCompat(t *testing.T) {
	for _, tc := range []struct {
		name        string
		raw         string
		wantErr     bool
		wantEnabled bool
		wantProbe   int
	}{
		{
			name: "omitted with unknown legacy outer field stays compatible",
			raw:  `{"max_claude_procs":4,"legacy_unknown_outer":"kept"}`,
		},
		{
			name: "null slow_candidate_backoff accepted",
			raw:  `{"slow_candidate_backoff":null}`,
		},
		{
			name:        "valid sub-object with unknown outer field accepted",
			raw:         `{"legacy_outer":true,"slow_candidate_backoff":{"enabled":true,"probe_timeout_ms":1500,"cooldown_seconds":20,"max_candidates":4}}`,
			wantEnabled: true,
			wantProbe:   1500,
		},
		{
			name:    "unknown field inside slow_candidate_backoff rejected",
			raw:     `{"slow_candidate_backoff":{"enabeld":true}}`,
			wantErr: true,
		},
		{
			name:    "unknown unit suffix inside slow_candidate_backoff rejected",
			raw:     `{"slow_candidate_backoff":{"enabled":true,"probe_timeout_sec":2}}`,
			wantErr: true,
		},
		{
			name:    "wrong type for slow_candidate_backoff rejected",
			raw:     `{"slow_candidate_backoff":true}`,
			wantErr: true,
		},
		{
			name:    "wrong field type inside slow_candidate_backoff rejected",
			raw:     `{"slow_candidate_backoff":{"enabled":"yes"}}`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeAdmissionSettings(json.RawMessage(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("DecodeAdmissionSettings(%s) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tc.wantEnabled {
				if got.SlowCandidateBackoff == nil || !got.SlowCandidateBackoff.Enabled || got.SlowCandidateBackoff.ProbeTimeoutMS != tc.wantProbe {
					t.Fatalf("decoded SlowCandidateBackoff = %+v", got.SlowCandidateBackoff)
				}
			}
		})
	}
}

func TestAdmissionChangeCardSlowCandidateBackoff(t *testing.T) {
	const sameLines = "No line changes its value; only the way the setting is written does"

	// Changing only slow_candidate_backoff.enabled must never collapse into same_lines.
	onlyEnable := NamedChangeCard(i18n.En,
		assistantwire.AdmissionSettings{},
		assistantwire.AdmissionSettings{SlowCandidateBackoff: &assistantwire.SlowCandidateBackoffConfig{Enabled: true}},
		"", nil, nil, nil)
	if strings.Contains(onlyEnable, sameLines) {
		t.Fatalf("enabled-only slow_candidate_backoff proposal collapsed into same_lines:\n%s", onlyEnable)
	}
	for _, want := range []string{"Slow-candidate placement backoff", "off", "on", "2500 ms", "45s", "32"} {
		if !strings.Contains(onlyEnable, want) {
			t.Fatalf("approval card missing %q:\n%s", want, onlyEnable)
		}
	}

	// Changing the three parameters shows old and new values clearly.
	before := assistantwire.AdmissionSettings{
		SlowCandidateBackoff: &assistantwire.SlowCandidateBackoffConfig{Enabled: true, ProbeTimeoutMS: 2500, CooldownSeconds: 45, MaxCandidates: 8},
	}
	after := assistantwire.AdmissionSettings{
		SlowCandidateBackoff: &assistantwire.SlowCandidateBackoffConfig{Enabled: true, ProbeTimeoutMS: 1200, CooldownSeconds: 20, MaxCandidates: 3},
	}
	paramDiff := NamedChangeCard(i18n.En, before, after, "", nil, nil, nil)
	for _, want := range []string{"2500 ms", "45s", "8", "1200 ms", "20s", "3"} {
		if !strings.Contains(paramDiff, want) {
			t.Fatalf("parameter diff card missing %q:\n%s", want, paramDiff)
		}
	}

	// Unchanged slow_candidate_backoff produces no backoff diff line.
	unchanged := NamedChangeCard(i18n.En, after, after, "", nil, nil, nil)
	if strings.Contains(unchanged, "Slow-candidate placement backoff") {
		t.Fatalf("unchanged slow_candidate_backoff rendered as diff:\n%s", unchanged)
	}

	// All three locales render cleanly without placeholders, key leaks, or underscores.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		card := NamedChangeCard(lang, assistantwire.AdmissionSettings{}, after, "", nil, nil, nil)
		if strings.ContainsAny(card, "{}") || strings.Contains(card, "assistant-settings_tool.") || strings.Contains(card, "_") {
			t.Fatalf("locale %s has unfinished slow-backoff card:\n%s", lang, card)
		}
		for _, num := range []string{"1200", "20", "3"} {
			if !strings.Contains(card, num) {
				t.Fatalf("locale %s card missing %q:\n%s", lang, num, card)
			}
		}
	}
}
