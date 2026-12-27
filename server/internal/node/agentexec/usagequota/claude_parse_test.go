package usagequota

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestParseClaudeGetUsageExpiredPrimaryDoesNotShadowLiveFallback(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	past := now.Add(-10 * time.Minute).Unix()
	future := now.Add(2 * time.Hour).Unix()

	// Expired five_hour and model_scoped Opus entries must not block live limits[] / seven_day_opus entries.
	body := fmt.Sprintf(`{
		"subscription_type": "max",
		"rate_limits_available": true,
		"rate_limits": {
			"five_hour": {"utilization": 95, "resets_at": %d},
			"model_scoped": [{"display_name": "Opus", "utilization": 88, "resets_at": %d}],
			"seven_day_opus": {"utilization": 22, "resets_at": %d},
			"limits": [
				{"kind": "session", "percent": 17, "resets_at": %d}
			]
		}
	}`, past, past, future, future)

	acct, avail, ok := ParseClaudeGetUsage([]byte(body), "", now)
	if !ok || !avail {
		t.Fatalf("ParseClaudeGetUsage = (%+v, avail=%v, ok=%v), want available", acct, avail, ok)
	}
	if len(acct.Windows) != 2 {
		t.Fatalf("len(Windows) = %d, want 2: %+v", len(acct.Windows), acct.Windows)
	}
	if acct.Windows[0].WindowMinutes != 300 || acct.Windows[0].UsedPercent != 17 || acct.Windows[0].Model != "" {
		t.Fatalf("session window = %+v, want 5h 17%%", acct.Windows[0])
	}
	if acct.Windows[1].WindowMinutes != 10080 || acct.Windows[1].UsedPercent != 22 || acct.Windows[1].Model != "Opus" {
		t.Fatalf("opus window = %+v, want 7d Opus 22%%", acct.Windows[1])
	}
}

func TestParseClaudeUsageTextExpiredShadowingAndUTF8OnlySuffix(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// An expired session line must not shadow a subsequent live session line.
	text := strings.Join([]string{
		"Current session: 95% used · resets 2026-12-27T11:30:00Z",
		"Current session: 14% used · resets 2026-12-27T15:00:00Z",
		"Current week (Opus only): 80% used · resets 2026-12-27T11:00:00Z",
		"Current week (Opus only): 21% used · resets 2026-12-30T12:00:00Z",
	}, "\n")
	acct, ok := parseClaudeUsageText(text, now)
	if !ok || len(acct.Windows) != 2 {
		t.Fatalf("parseClaudeUsageText = (%+v, %v), want 2 live windows", acct, ok)
	}
	if acct.Windows[0].WindowMinutes != 300 || acct.Windows[0].UsedPercent != 14 {
		t.Fatalf("session window = %+v, want 5h 14%%", acct.Windows[0])
	}
	if acct.Windows[1].WindowMinutes != 10080 || acct.Windows[1].Model != "Opus" || acct.Windows[1].UsedPercent != 21 {
		t.Fatalf("opus window = %+v, want 7d Opus 21%%", acct.Windows[1])
	}

	// Case-expanding UTF-8 runes (U+0130 'İ' expands from 2 bytes to 3 bytes under strings.ToLower)
	// before " only" must not panic or corrupt UTF-8 slicing.
	utf8Model := "İİİİİİ"
	utf8Text := fmt.Sprintf("Current week (%s ONLY): 33%% used · resets 2026-12-30T12:00:00Z", utf8Model)
	acctUTF8, ok := parseClaudeUsageText(utf8Text, now)
	if !ok || len(acctUTF8.Windows) != 1 || acctUTF8.Windows[0].Model != utf8Model || !utf8.ValidString(acctUTF8.Windows[0].Model) {
		t.Fatalf("utf8 model parse = (%+v, %v), want Model=%q", acctUTF8, ok, utf8Model)
	}
}

func TestParseClaudeRateLimitsPayloadExpiredDedupeProperty(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		primaryExpired := rapid.Bool().Draw(rt, "primaryExpired")
		fallbackExpired := rapid.Bool().Draw(rt, "fallbackExpired")
		primaryPct := float64(rapid.IntRange(0, 100).Draw(rt, "primaryPct"))
		fallbackPct := float64(rapid.IntRange(0, 100).Draw(rt, "fallbackPct"))

		resetJSON := func(expired bool) json.RawMessage {
			ts := now.Add(time.Hour).Unix()
			if expired {
				ts = now.Add(-time.Minute).Unix()
			}
			return json.RawMessage(fmt.Sprintf("%d", ts))
		}

		payload := &claudeRateLimitsPayload{
			FiveHour: &claudeRateLimitWindow{
				Utilization: &primaryPct,
				ResetsAt:    resetJSON(primaryExpired),
			},
			Limits: []claudeRateLimitRow{
				{
					Kind:     "session",
					Percent:  &fallbackPct,
					ResetsAt: resetJSON(fallbackExpired),
				},
			},
		}

		wins := parseClaudeRateLimitsPayload(payload, now)
		switch {
		case !primaryExpired:
			if len(wins) != 1 || wins[0].UsedPercent != primaryPct {
				rt.Fatalf("live primary should win: got %+v, want %.0f", wins, primaryPct)
			}
		case !fallbackExpired:
			if len(wins) != 1 || wins[0].UsedPercent != fallbackPct {
				rt.Fatalf("live fallback should survive expired primary: got %+v, want %.0f", wins, fallbackPct)
			}
		default:
			if len(wins) != 0 {
				rt.Fatalf("both expired should yield 0 windows, got %+v", wins)
			}
		}

		// Non-finite utilization must never claim a slot or corrupt output.
		nanVal := math.NaN()
		payloadNaN := &claudeRateLimitsPayload{
			FiveHour: &claudeRateLimitWindow{Utilization: &nanVal, ResetsAt: resetJSON(false)},
			Limits:   []claudeRateLimitRow{{Kind: "session", Percent: &fallbackPct, ResetsAt: resetJSON(false)}},
		}
		winsNaN := parseClaudeRateLimitsPayload(payloadNaN, now)
		if len(winsNaN) != 1 || winsNaN[0].UsedPercent != fallbackPct {
			rt.Fatalf("NaN primary should not shadow live fallback: got %+v, want %.0f", winsNaN, fallbackPct)
		}
	})
}

func TestParseClaudeUsageTextProperty(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		firstExpired := rapid.Bool().Draw(rt, "firstExpired")
		secondExpired := rapid.Bool().Draw(rt, "secondExpired")
		firstPct := rapid.IntRange(0, 100).Draw(rt, "firstPct")
		secondPct := rapid.IntRange(0, 100).Draw(rt, "secondPct")
		label := rapid.SampledFrom([]string{"Opus", "Sonnet", "İ", "İİİİİİ", "Haiku 4.5"}).Draw(rt, "label")
		suffix := rapid.SampledFrom([]string{"", " only", " ONLY", " Only"}).Draw(rt, "suffix")

		ts := func(expired bool) string {
			if expired {
				return now.Add(-5 * time.Minute).Format(time.RFC3339)
			}
			return now.Add(2 * time.Hour).Format(time.RFC3339)
		}
		text := fmt.Sprintf("Current week (%s%s): %d%% used · resets %s\nCurrent week (%s%s): %d%% used · resets %s",
			label, suffix, firstPct, ts(firstExpired),
			label, suffix, secondPct, ts(secondExpired),
		)

		acct, ok := parseClaudeUsageText(text, now)
		switch {
		case !firstExpired:
			if !ok || len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != float64(firstPct) || acct.Windows[0].Model != label {
				rt.Fatalf("live first line = (%+v, %v), want pct=%d model=%q", acct, ok, firstPct, label)
			}
		case !secondExpired:
			if !ok || len(acct.Windows) != 1 || acct.Windows[0].UsedPercent != float64(secondPct) || acct.Windows[0].Model != label {
				rt.Fatalf("live second line = (%+v, %v), want pct=%d model=%q", acct, ok, secondPct, label)
			}
		default:
			if ok || len(acct.Windows) != 0 {
				rt.Fatalf("both expired = (%+v, %v), want false", acct, ok)
			}
		}
	})
}
