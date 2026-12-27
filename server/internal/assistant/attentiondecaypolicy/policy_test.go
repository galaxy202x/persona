package attentiondecaypolicy_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecaypolicy"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

var testNow = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)

func testConfig(t *testing.T, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type testStats struct {
	stats []w.AttentionDecayStats
	reads int
	err   error
}

func (s *testStats) Stats(context.Context) ([]w.AttentionDecayStats, error) {
	s.reads++
	return s.stats, s.err
}

type testAudits struct {
	audits        []w.AttentionDecayAudit
	restored      map[string]w.AttentionDecayRestore
	restoredReads int
	appendErr     error
	restoreErr    error
}

func restoreKey(source w.AttentionDecaySourceKey, kind w.NotificationKind) string {
	return string(source) + "/" + string(kind)
}

func (s *testAudits) Append(_ context.Context, audit w.AttentionDecayAudit) error {
	if s.appendErr != nil {
		return s.appendErr
	}
	s.audits = append(s.audits, audit)
	return nil
}

func (s *testAudits) Restored(_ context.Context, source w.AttentionDecaySourceKey, kind w.NotificationKind) (bool, error) {
	s.restoredReads++
	_, found := s.restored[restoreKey(source, kind)]
	return found, nil
}

func (s *testAudits) Restore(_ context.Context, id w.AttentionDecayAuditID, at time.Time) (w.AttentionDecayRestore, error) {
	if s.restoreErr != nil {
		return w.AttentionDecayRestore{}, s.restoreErr
	}
	for _, audit := range s.audits {
		if audit.ID != id {
			continue
		}
		restore := w.AttentionDecayRestore{
			AuditID: id, SourceKey: audit.SourceKey, Kind: audit.Kind, OriginalLevel: audit.OriginalLevel, RestoredAt: at,
		}
		if s.restored == nil {
			s.restored = map[string]w.AttentionDecayRestore{}
		}
		s.restored[restoreKey(audit.SourceKey, audit.Kind)] = restore
		return restore, nil
	}
	return w.AttentionDecayRestore{}, errors.New("audit not found")
}

func highStats() []w.AttentionDecayStats {
	rate := 1.0
	return []w.AttentionDecayStats{{
		SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
		Presented: 4, Dismissed: 4, IgnoreRate: &rate,
	}}
}

func ordinaryNotice() w.AttentionDecayNotice {
	return w.AttentionDecayNotice{
		SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser, Level: w.LevelP1,
	}
}

func TestPolicyFixtures(t *testing.T) {
	data, err := os.ReadFile("../../../../spec/fixtures/attention-decay-policy/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name           string                       `json:"name"`
		Config         json.RawMessage              `json:"config"`
		Notice         w.AttentionDecayNotice       `json:"notice"`
		Stats          []w.AttentionDecayStats      `json:"stats"`
		WantAction     w.AttentionDecayPolicyAction `json:"want_action"`
		WantSuggestion bool                         `json:"want_suggestion"`
		WantReads      int                          `json:"want_reads"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 11 {
		t.Fatalf("fixture has %d cases, want full switch, threshold and exemption coverage", len(cases))
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		if tc.WantAction == w.AttentionDecayPolicyActionSuggest {
			covered["suggest"] = true
		}
		if tc.Notice.Level == w.LevelP0 && tc.WantAction == w.AttentionDecayPolicyNone {
			covered["P0"] = true
		}
		if tc.Notice.System && tc.WantAction == w.AttentionDecayPolicyNone {
			covered["system"] = true
		}
		if tc.Notice.Urgent && tc.WantAction == w.AttentionDecayPolicyNone {
			covered["urgent"] = true
		}
		for _, stat := range tc.Stats {
			if stat.IgnoreRate != nil && *stat.IgnoreRate < attentiondecaypolicy.DefaultIgnoreThreshold &&
				stat.Acted+stat.Dismissed+stat.Timeout >= attentiondecaypolicy.DefaultMinResolved && tc.WantAction == w.AttentionDecayPolicyNone {
				covered["low"] = true
			}
		}
		t.Run(tc.Name, func(t *testing.T) {
			stats := &testStats{stats: tc.Stats}
			audits := &testAudits{}
			a, err := attentiondecaypolicy.Open(testConfig(t, tc.Config), stats, audits, func() time.Time { return testNow })
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.Evaluate(t.Context(), tc.Notice)
			if err != nil {
				t.Fatal(err)
			}
			if got.Action != tc.WantAction || (got.Suggestion != nil) != tc.WantSuggestion || stats.reads != tc.WantReads {
				t.Fatalf("Evaluate = %+v, stats reads = %d; want action %q suggestion %v reads %d",
					got, stats.reads, tc.WantAction, tc.WantSuggestion, tc.WantReads)
			}
			wantAudits := 0
			if got.Action == w.AttentionDecayPolicyHeld || got.Action == w.AttentionDecayPolicySilent {
				wantAudits = 1
				if got.Audit == nil || got.Audit.ID == "" || got.Audit.OriginalLevel != tc.Notice.Level ||
					got.Audit.Action != got.Action || !got.Audit.At.Equal(testNow) {
					t.Fatalf("downgrade audit = %+v, want complete restore data", got.Audit)
				}
			} else if got.Audit != nil {
				t.Fatalf("non-downgrade returned an audit: %+v", got.Audit)
			}
			if len(audits.audits) != wantAudits {
				t.Fatalf("audit writes = %d, want %d", len(audits.audits), wantAudits)
			}
			if got.Action == w.AttentionDecayPolicyActionSuggest && (audits.restoredReads != 0 || got.Suggestion.Resolved < attentiondecaypolicy.DefaultMinResolved) {
				t.Fatalf("suggest touched audit state or used too few facts: %+v", got)
			}
		})
	}
	for _, name := range []string{"suggest", "low", "P0", "system", "urgent"} {
		if !covered[name] {
			t.Errorf("fixture lacks required %s coverage", name)
		}
	}
}

func TestOpenDefaultsAndValidation(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "manager.json")
	a, err := attentiondecaypolicy.Open(missing, nil, nil, nil)
	if err != nil || a.CanChangeDelivery() {
		t.Fatalf("missing config = %+v, %v; want disabled suggest", a, err)
	}
	if got, err := a.Evaluate(t.Context(), ordinaryNotice()); err != nil || got.Action != w.AttentionDecayPolicyNone {
		t.Fatalf("disabled Evaluate = %+v, %v", got, err)
	}
	if _, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":true}}`)), nil, nil, nil); err == nil {
		t.Fatal("enabled policy accepted no statistics source")
	}
	apply := []byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_mode":"apply"}}`)
	if _, err := attentiondecaypolicy.Open(testConfig(t, apply), &testStats{}, nil, nil); err == nil {
		t.Fatal("apply accepted no audit store")
	}
	for _, raw := range [][]byte{
		[]byte(`{"assistant":{"attention_decay_apply":1}}`),
		[]byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_mode":"unknown"}}`),
		[]byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_delivery":"ring"}}`),
	} {
		if _, err := attentiondecaypolicy.Open(testConfig(t, raw), &testStats{}, &testAudits{}, nil); err == nil {
			t.Errorf("invalid config was accepted: %s", raw)
		}
	}
	for _, raw := range [][]byte{
		[]byte(`{"assistant":{"attention_decay_apply":"apply"}}`),
		[]byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_mode":"apply"}}`),
	} {
		a, err := attentiondecaypolicy.Open(testConfig(t, raw), &testStats{}, &testAudits{}, nil)
		if err != nil || !a.CanChangeDelivery() {
			t.Errorf("explicit apply config = %s: %v", raw, err)
		}
	}
}

func TestRestoreReturnsCategoryToBaselineWithoutQuota(t *testing.T) {
	stats := &testStats{stats: highStats()}
	audits := &testAudits{}
	config := testConfig(t, []byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_mode":"apply"}}`))
	a, err := attentiondecaypolicy.Open(config, stats, audits, func() time.Time { return testNow })
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.Evaluate(t.Context(), ordinaryNotice())
	if err != nil || first.Action != w.AttentionDecayPolicyHeld {
		t.Fatalf("first Evaluate = %+v, %v", first, err)
	}
	second, err := a.Evaluate(t.Context(), ordinaryNotice())
	if err != nil || second.Action != w.AttentionDecayPolicyHeld || first.Audit.ID == second.Audit.ID || len(audits.audits) != 2 {
		t.Fatalf("policy imposed a count quota or lost an audit: first=%+v second=%+v err=%v", first, second, err)
	}
	restore, err := a.Restore(t.Context(), first.Audit.ID)
	if err != nil || restore.OriginalLevel != w.LevelP1 || !restore.RestoredAt.Equal(testNow) {
		t.Fatalf("Restore = %+v, %v", restore, err)
	}
	after, err := a.Evaluate(t.Context(), ordinaryNotice())
	if err != nil || after.Action != w.AttentionDecayPolicyNone || len(audits.audits) != 2 {
		t.Fatalf("restored category = %+v, %v; audits=%d", after, err, len(audits.audits))
	}
	if _, err := a.Restore(t.Context(), "missing"); err == nil {
		t.Fatal("restore accepted an unknown audit")
	}

	disabled, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{}`)), nil, audits, func() time.Time { return testNow.Add(time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := disabled.Restore(t.Context(), second.Audit.ID); err != nil {
		t.Fatalf("restore stopped working when the switch was disabled: %v", err)
	}
}

func TestFailuresNeverProduceDowngrade(t *testing.T) {
	failure := errors.New("store unavailable")
	stats := &testStats{err: failure}
	a, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":true,"attention_decay_mode":"apply"}}`)), stats, &testAudits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.Evaluate(t.Context(), ordinaryNotice()); !errors.Is(err, failure) || got.Action != w.AttentionDecayPolicyNone {
		t.Fatalf("statistics failure = %+v, %v", got, err)
	}

	stats = &testStats{stats: highStats()}
	audits := &testAudits{appendErr: failure}
	a, err = attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":"apply"}}`)), stats, audits, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.Evaluate(t.Context(), ordinaryNotice()); !errors.Is(err, failure) || got.Action != w.AttentionDecayPolicyNone || got.Audit != nil || len(audits.audits) != 0 {
		t.Fatalf("audit failure = %+v, %v; stored audits=%d", got, err, len(audits.audits))
	}
}

func TestInvalidRatesAndLevelsFailClosed(t *testing.T) {
	for _, rate := range []float64{-0.1, 1.1, math.NaN(), math.Inf(1)} {
		stats := &testStats{stats: []w.AttentionDecayStats{{
			SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
			Dismissed: 4, IgnoreRate: &rate,
		}}}
		audits := &testAudits{}
		a, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":"apply"}}`)), stats, audits, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := a.Evaluate(t.Context(), ordinaryNotice()); err != nil || got.Action != w.AttentionDecayPolicyNone || len(audits.audits) != 0 {
			t.Errorf("rate %v = %+v, %v", rate, got, err)
		}
	}
	for _, level := range []string{w.LevelP2, "unknown"} {
		stats := &testStats{stats: highStats()}
		a, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":"apply"}}`)), stats, &testAudits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		notice := ordinaryNotice()
		notice.Level = level
		if got, err := a.Evaluate(t.Context(), notice); err != nil || got.Action != w.AttentionDecayPolicyNone || stats.reads != 0 {
			t.Errorf("level %q = %+v, %v; reads=%d", level, got, err, stats.reads)
		}
	}
}

func TestEvaluateMatchesNonNilIgnoreRateStatWithoutPanic(t *testing.T) {
	rate := 0.8
	stats := &testStats{stats: []w.AttentionDecayStats{
		{
			SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
			Presented: 2, IgnoreRate: nil,
		},
		{
			SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
			Presented: 5, Acted: 1, Dismissed: 4, IgnoreRate: &rate,
		},
	}}
	audits := &testAudits{}
	a, err := attentiondecaypolicy.Open(testConfig(t, []byte(`{"assistant":{"attention_decay_apply":"apply"}}`)), stats, audits, func() time.Time { return testNow })
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Evaluate(t.Context(), ordinaryNotice())
	if err != nil {
		t.Fatalf("Evaluate returned error: %v", err)
	}
	if got.Action != w.AttentionDecayPolicyHeld || got.Audit == nil {
		t.Fatalf("Evaluate = %+v, want held with audit", got)
	}
	if got.Audit.Resolved != 5 || got.Audit.IgnoreRate != rate {
		t.Fatalf("audit = (Resolved=%d, IgnoreRate=%v), want (5, %v)", got.Audit.Resolved, got.Audit.IgnoreRate, rate)
	}
}

func TestSettingsActionDefaultsAndValidation(t *testing.T) {
	rate := 0.9
	high := w.AttentionDecayStats{
		SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
		Acted: 1, Dismissed: 9, IgnoreRate: &rate,
	}

	if got := (attentiondecaypolicy.Settings{}).WithEnabled(true).Action(high); got != w.AttentionDecayPolicyActionSuggest {
		t.Fatalf("enabled with empty mode = %q, want %q", got, w.AttentionDecayPolicyActionSuggest)
	}
	if got := (attentiondecaypolicy.Settings{}).WithEnabled(true).WithMode(w.AttentionDecayPolicyModeApply).Action(high); got != w.AttentionDecayPolicyHeld {
		t.Fatalf("apply with empty delivery = %q, want %q", got, w.AttentionDecayPolicyHeld)
	}
	if got := (attentiondecaypolicy.Settings{}).WithEnabled(true).WithMode("bogus").Action(high); got != w.AttentionDecayPolicyNone {
		t.Fatalf("invalid mode = %q, want %q", got, w.AttentionDecayPolicyNone)
	}
	if got := (attentiondecaypolicy.Settings{}).WithEnabled(true).WithMode(w.AttentionDecayPolicyModeApply).WithDelivery("bogus").Action(high); got != w.AttentionDecayPolicyNone {
		t.Fatalf("invalid delivery = %q, want %q", got, w.AttentionDecayPolicyNone)
	}

	negCount := w.AttentionDecayStats{
		SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser,
		Acted: -5, Dismissed: 10, IgnoreRate: &rate,
	}
	if got := (attentiondecaypolicy.Settings{}).WithEnabled(true).Action(negCount); got != w.AttentionDecayPolicyNone {
		t.Fatalf("negative outcome count = %q, want %q", got, w.AttentionDecayPolicyNone)
	}
}

func TestRapidEvaluateAndSettingsActionInvariants(t *testing.T) {
	modes := []w.AttentionDecayPolicyMode{"", w.AttentionDecayPolicyModeSuggest, w.AttentionDecayPolicyModeApply, "invalid"}
	deliveries := []w.AttentionDecayPolicyAction{"", w.AttentionDecayPolicyHeld, w.AttentionDecayPolicySilent, w.AttentionDecayPolicyNone, "invalid"}
	rates := []float64{-0.2, 0.0, 0.5, 0.79, 0.8, 0.95, 1.0, 1.2, math.NaN(), math.Inf(1), math.Inf(-1)}

	cfgPath := testConfig(t, []byte(`{"assistant":{"attention_decay_apply":"apply"}}`))

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "stat_count")
		rows := make([]w.AttentionDecayStats, n)
		for i := range rows {
			var ratePtr *float64
			if rapid.Bool().Draw(rt, "has_rate") {
				r := rapid.SampledFrom(rates).Draw(rt, "rate")
				ratePtr = &r
			}
			rows[i] = w.AttentionDecayStats{
				SourceKey:  w.AttentionDecaySourceAssistant,
				Kind:       w.NotificationKindNotifyUser,
				Acted:      rapid.IntRange(-2, 6).Draw(rt, "acted"),
				Dismissed:  rapid.IntRange(-2, 6).Draw(rt, "dismissed"),
				Timeout:    rapid.IntRange(-2, 6).Draw(rt, "timeout"),
				IgnoreRate: ratePtr,
			}
		}

		// Evaluate in apply mode must never panic and must produce an audit matching a valid row.
		audits := &testAudits{}
		a, err := attentiondecaypolicy.Open(cfgPath, &testStats{stats: rows}, audits, func() time.Time { return testNow })
		if err != nil {
			rt.Fatalf("Open: %v", err)
		}
		res, err := a.Evaluate(context.Background(), ordinaryNotice())
		if err != nil {
			rt.Fatalf("Evaluate: %v", err)
		}
		switch res.Action {
		case w.AttentionDecayPolicyNone:
			if res.Audit != nil || len(audits.audits) != 0 {
				rt.Fatalf("none action unexpectedly recorded audit: %+v", res)
			}
		case w.AttentionDecayPolicyHeld, w.AttentionDecayPolicySilent:
			if res.Audit == nil || len(audits.audits) != 1 {
				rt.Fatalf("downgrade %q missing audit: %+v", res.Action, res)
			}
			if res.Audit.Resolved < attentiondecaypolicy.DefaultMinResolved ||
				res.Audit.IgnoreRate < attentiondecaypolicy.DefaultIgnoreThreshold || res.Audit.IgnoreRate > 1 {
				rt.Fatalf("audit violates thresholds: %+v", res.Audit)
			}
		default:
			rt.Fatalf("unexpected Evaluate action %q", res.Action)
		}

		// Settings.Action must always return a valid action for any combination of enabled/mode/delivery/stat.
		s := (attentiondecaypolicy.Settings{}).
			WithEnabled(rapid.Bool().Draw(rt, "enabled")).
			WithMode(rapid.SampledFrom(modes).Draw(rt, "mode")).
			WithDelivery(rapid.SampledFrom(deliveries).Draw(rt, "delivery"))
		for _, row := range rows {
			act := s.Action(row)
			switch act {
			case w.AttentionDecayPolicyNone, w.AttentionDecayPolicyActionSuggest, w.AttentionDecayPolicyHeld, w.AttentionDecayPolicySilent:
			default:
				rt.Fatalf("Settings.Action returned invalid action %q for settings=%+v row=%+v", act, s, row)
			}
		}
	})
}
