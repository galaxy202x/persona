package quotacli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestEvaluateHealthRecordMultiModelResets(t *testing.T) {
	now := fixedNow()
	past := now.Add(-5 * time.Minute)
	future := now.Add(45 * time.Minute)

	t.Run("partial_limit_resets_with_unknown_model_stays_unhealthy", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			Error:       "You've hit your Sonnet limit",
			LimitModels: []string{"opus", "sonnet"},
			LimitResets: map[string]time.Time{"opus": past},
			ResetsAt:    nil,
		}, now)
		if ev.Healthy || !ev.Cooldown {
			t.Fatalf("expected unhealthy cooldown when sonnet reset is unknown, got %+v", ev)
		}
		if ev.Summary == "ok (limit expired)" {
			t.Fatalf("must not report expired while sonnet has unknown reset: %+v", ev)
		}
	})

	t.Run("partial_limit_resets_with_stale_top_level_resets_at_still_fails_closed", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: []string{"opus", "sonnet"},
			LimitResets: map[string]time.Time{"opus": past},
			ResetsAt:    ptrTime(past),
		}, now)
		if ev.Healthy || !ev.Cooldown {
			t.Fatalf("expected unhealthy when LimitResets omits sonnet even if ResetsAt is past, got %+v", ev)
		}
	})

	t.Run("zero_timestamp_in_limit_resets_stays_unhealthy", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: []string{"opus", "sonnet"},
			LimitResets: map[string]time.Time{"opus": past, "sonnet": {}},
			ResetsAt:    nil,
		}, now)
		if ev.Healthy || !ev.Cooldown {
			t.Fatalf("expected unhealthy when sonnet has zero timestamp, got %+v", ev)
		}
	})

	t.Run("all_limit_models_known_and_expired_recovers", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: []string{"opus", "sonnet"},
			LimitResets: map[string]time.Time{"opus": past, "sonnet": now},
			ResetsAt:    ptrTime(now),
		}, now)
		if !ev.Healthy || ev.Cooldown || ev.Summary != "ok (limit expired)" {
			t.Fatalf("expected recovered ok (limit expired) when all models reset at/before now, got %+v", ev)
		}
	})

	t.Run("legacy_single_resets_at_without_limit_resets_recovers_when_past", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: []string{"opus", "sonnet"},
			ResetsAt:    ptrTime(past),
		}, now)
		if !ev.Healthy || ev.Cooldown || ev.Summary != "ok (limit expired)" {
			t.Fatalf("expected legacy single ResetsAt to expire all limit models, got %+v", ev)
		}
	})

	t.Run("future_resets_at_keeps_unhealthy_even_if_limit_resets_past", func(t *testing.T) {
		ev := evaluateHealthRecord(launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: []string{"opus"},
			LimitResets: map[string]time.Time{"opus": past},
			ResetsAt:    ptrTime(future),
		}, now)
		if ev.Healthy || !ev.Cooldown || !strings.Contains(ev.Summary, "resets in 45m") {
			t.Fatalf("expected future ResetsAt to keep cooldown active, got %+v", ev)
		}
	})
}

func TestCheckProviderAliasDoesNotLeakHealthAcrossSeats(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-seat-isolation")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "codex-seat-a",
						Provider: "codex",
						Name:     "Codex Seat A",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-a"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
					{
						ID:       "codex-seat-b",
						Provider: "codex",
						Name:     "Codex Seat B",
						MachineLaunchers: map[string][]string{
							"box-b": {"codex-b"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
					{
						ID:       "codex-seat-unlisted",
						Provider: "codex",
						Name:     "Codex Seat Unlisted",
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:     "box-b",
						Launcher:    "codex-b",
						Agent:       "codex",
						State:       "blocked",
						Kind:        "usage_limit",
						LimitModels: []string{"o3"},
						ResetsAt:    ptrTime(now.Add(30 * time.Minute)),
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	payload, err := runCheckJSON(t, []string{
		"check", "codex", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, deps)
	if err != nil {
		t.Fatalf("expected provider alias check to succeed with 2 usable seats, got err=%v payload=%+v", err, payload)
	}
	if len(payload.Results) != 3 {
		t.Fatalf("expected 3 codex seat results, got %+v", payload.Results)
	}
	byTarget := map[string]checkResult{}
	for _, r := range payload.Results {
		byTarget[r.Target] = r
	}
	if got := byTarget["codex(codex-a)"]; got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "unknown" {
		t.Fatalf("seat A was contaminated by seat B health: %+v", got)
	}
	if got := byTarget["codex(codex-b)"]; got.Verdict != verdictUnhealthy || got.Usable || got.HealthOK {
		t.Fatalf("seat B should remain UNHEALTHY: %+v", got)
	}
	if got := byTarget["codex(Codex Seat Unlisted)"]; got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "unknown" {
		t.Fatalf("unlisted seat was contaminated by explicit seat B health: %+v", got)
	}

	// Verify status and check agree on per-account health isolation.
	var statusOut bytes.Buffer
	if err := runWithDeps(t.Context(), []string{
		"status", "--provider", "codex", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, &statusOut, deps); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	var statusPayload struct {
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(statusOut.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	for _, acct := range statusPayload.Accounts {
		switch acct.ID {
		case "codex-seat-a", "codex-seat-unlisted":
			if len(acct.Health) != 0 {
				t.Fatalf("status unexpectedly attached health to %s: %+v", acct.ID, acct.Health)
			}
		case "codex-seat-b":
			if len(acct.Health) != 1 || acct.Health[0].Healthy {
				t.Fatalf("status expected blocked health on seat B: %+v", acct.Health)
			}
		}
	}
}

func TestCheckSingleAccountWithExplicitLauncherIgnoresUnrelatedBlockedLauncher(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-single-seat-isolation")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "codex-seat-a",
						Provider: "codex",
						Name:     "Codex Seat A",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-a"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:  "box-other",
						Launcher: "codex-orphan",
						Agent:    "codex",
						State:    "failing",
						Kind:     "auth",
						Error:    "signed out",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	payload, err := runCheckJSON(t, []string{
		"check", "codex", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, deps)
	if err != nil || len(payload.Results) != 1 {
		t.Fatalf("check codex: err=%v payload=%+v", err, payload)
	}
	if got := payload.Results[0]; got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "unknown" {
		t.Fatalf("explicit-launcher account was contaminated by unrelated codex-orphan health: %+v", got)
	}
}

func TestCheckUnlistedLauncherAccountStillUsesUnclaimedHealth(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-unclaimed-health")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "codex-default",
						Provider: "codex",
						Name:     "Codex Default",
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:  "box-a",
						Launcher: "codex-main",
						Agent:    "codex",
						State:    "blocked",
						Kind:     "usage_limit",
						ResetsAt: ptrTime(now.Add(30 * time.Minute)),
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	payload, err := runCheckJSON(t, []string{
		"check", "codex", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, deps)
	if err == nil || len(payload.Results) != 1 || payload.Results[0].Verdict != verdictUnhealthy || payload.Results[0].HealthOK {
		t.Fatalf("unlisted account should still inherit unclaimed provider health via associateAccountHealth: err=%v payload=%+v", err, payload)
	}
}

func TestEvaluateHealthRecordUsageLimitRapid(t *testing.T) {
	now := fixedNow()
	rapid.Check(t, func(rt *rapid.T) {
		allFamilies := []string{"opus", "sonnet", "haiku"}
		var limitModels []string
		for _, fam := range allFamilies {
			if rapid.Bool().Draw(rt, "limit_"+fam) {
				limitModels = append(limitModels, fam)
			}
		}

		// Draw optional LimitResets entries (missing, zero, past, at-now, or future).
		hasMap := rapid.Bool().Draw(rt, "has_limit_resets_map")
		var limitResets map[string]time.Time
		if hasMap {
			limitResets = map[string]time.Time{}
			for _, fam := range allFamilies {
				mode := rapid.SampledFrom([]string{"absent", "zero", "past", "now", "future"}).Draw(rt, "map_"+fam)
				switch mode {
				case "zero":
					limitResets[fam] = time.Time{}
				case "past":
					limitResets[fam] = now.Add(-10 * time.Minute)
				case "now":
					limitResets[fam] = now
				case "future":
					limitResets[fam] = now.Add(20 * time.Minute)
				}
			}
		}

		var resetsAt *time.Time
		switch rapid.SampledFrom([]string{"nil", "zero", "past", "now", "future"}).Draw(rt, "resets_at") {
		case "zero":
			z := time.Time{}
			resetsAt = &z
		case "past":
			resetsAt = ptrTime(now.Add(-5 * time.Minute))
		case "now":
			resetsAt = ptrTime(now)
		case "future":
			resetsAt = ptrTime(now.Add(30 * time.Minute))
		}

		rec := launcherHealthWire{
			Machine:     "box-a",
			Launcher:    "claude-main",
			Agent:       "claude",
			State:       "blocked",
			Kind:        "usage_limit",
			LimitModels: limitModels,
			LimitResets: limitResets,
			ResetsAt:    resetsAt,
		}
		ev := evaluateHealthRecord(rec, now)

		// Compute reference expectation matching models.LauncherHealth.limitResets/familiesReset:
		// 1. Any future non-zero timestamp (ResetsAt or LimitResets) keeps cooldown active.
		anyFuture := resetsAt != nil && !resetsAt.IsZero() && resetsAt.After(now)
		anyZeroInMap := false
		anyNonZeroInMap := false
		for _, ts := range limitResets {
			if ts.IsZero() {
				anyZeroInMap = true
				continue
			}
			anyNonZeroInMap = true
			if ts.After(now) {
				anyFuture = true
			}
		}

		// 2. Every limited model must have a known non-zero reset; ResetsAt only covers LimitModels when LimitResets is empty.
		allKnown := false
		switch {
		case anyZeroInMap:
			allKnown = false
		case len(limitModels) == 0:
			allKnown = (resetsAt != nil && !resetsAt.IsZero()) || anyNonZeroInMap
		case len(limitResets) == 0:
			allKnown = resetsAt != nil && !resetsAt.IsZero()
		default:
			allKnown = true
			for _, m := range limitModels {
				ts, ok := limitResets[m]
				if !ok || ts.IsZero() {
					allKnown = false
					break
				}
			}
		}

		wantHealthy := allKnown && !anyFuture
		if ev.Healthy != wantHealthy || ev.Cooldown == wantHealthy {
			rt.Fatalf("rec=(models=%v resets=%v resetsAt=%v) -> got (healthy=%v cooldown=%v summary=%q), want healthy=%v",
				limitModels, limitResets, resetsAt, ev.Healthy, ev.Cooldown, ev.Summary, wantHealthy)
		}
	})
}

func TestCheckSharedLauncherNameAcrossMachinesIsolatesHealth(t *testing.T) {
	now := fixedNow()
	past := now.Add(-5 * time.Minute)
	tokenFile := writeTempToken(t, "tok-shared-launcher-machines")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:        "codex-seat-a",
						Provider:  "codex",
						Name:      "Codex Seat A",
						Launchers: []string{"codex-main"},
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-main"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
					{
						ID:        "codex-seat-b",
						Provider:  "codex",
						Name:      "Codex Seat B",
						Launchers: []string{"codex-main"},
						MachineLaunchers: map[string][]string{
							"box-b": {"codex-main"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:     "box-b",
						Launcher:    "codex-main",
						Agent:       "codex",
						State:       "blocked",
						Kind:        "usage_limit",
						Error:       "You've hit your o3 limit",
						LimitModels: []string{"gpt-5", "o3"},
						LimitResets: map[string]time.Time{"gpt-5": past},
						ResetsAt:    nil,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)

	// 1. Provider alias (`check openai`) must keep box-a usable and mark only box-b UNHEALTHY.
	for _, targetArgs := range [][]string{
		{"check", "openai", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
		{"check", "codex-main", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
		{"check", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
	} {
		payload, err := runCheckJSON(t, targetArgs, deps)
		if err != nil {
			t.Fatalf("%v: expected exit 0 because box-a is usable, got err=%v payload=%+v", targetArgs[:2], err, payload)
		}
		if len(payload.Results) != 2 {
			t.Fatalf("%v: expected 2 seat results, got %+v", targetArgs[:2], payload.Results)
		}
		if got := payload.Results[0]; got.Account != "Codex Seat A" || got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "unknown" {
			t.Fatalf("%v: box-a seat was contaminated by box-b codex-main health: %+v", targetArgs[:2], got)
		}
		if got := payload.Results[1]; got.Account != "Codex Seat B" || got.Verdict != verdictUnhealthy || got.Usable || got.HealthOK {
			t.Fatalf("%v: box-b seat should remain UNHEALTHY: %+v", targetArgs[:2], got)
		}
	}

	// 2. status must match: box-a has no health record, box-b has the blocked record.
	var statusOut bytes.Buffer
	if err := runWithDeps(t.Context(), []string{
		"status", "--provider", "codex", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, &statusOut, deps); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	var statusPayload struct {
		Accounts []enrichedAccount `json:"accounts"`
	}
	if err := json.Unmarshal(statusOut.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if len(statusPayload.Accounts) != 2 || len(statusPayload.Accounts[0].Health) != 0 ||
		len(statusPayload.Accounts[1].Health) != 1 || statusPayload.Accounts[1].Health[0].Healthy {
		t.Fatalf("unexpected status health isolation across machines: %+v", statusPayload.Accounts)
	}
}

func TestCheckMixedExplicitAndInferredSeatsSharingLauncherName(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-mixed-explicit-inferred")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "codex-explicit-a",
						Provider: "codex",
						Name:     "Codex Explicit A",
						MachineLaunchers: map[string][]string{
							"box-a": {"codex-main"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 15, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
					{
						ID:       "codex-inferred-b",
						Provider: "codex",
						Name:     "Codex Inferred B",
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:  "box-a",
						Launcher: "codex-main",
						Agent:    "codex",
						State:    "blocked",
						Kind:     "usage_limit",
						ResetsAt: ptrTime(now.Add(30 * time.Minute)),
					},
					{
						Machine:  "box-b",
						Launcher: "codex-main",
						Agent:    "codex",
						State:    "ok",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)
	for _, args := range [][]string{
		{"check", "openai", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
		{"check", "codex-main", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
		{"check", "--hub", srv.URL, "--token-file", tokenFile, "--json"},
	} {
		payload, err := runCheckJSON(t, args, deps)
		if err != nil {
			t.Fatalf("%v: expected exit 0 because inferred box-b seat is healthy, got err=%v payload=%+v", args[:2], err, payload)
		}
		if len(payload.Results) != 2 {
			t.Fatalf("%v: expected 2 seat results, got %+v", args[:2], payload.Results)
		}
		if got := payload.Results[0]; got.Account != "Codex Explicit A" || got.Verdict != verdictUnhealthy || got.Usable || got.HealthOK {
			t.Fatalf("%v: explicit box-a seat should be UNHEALTHY: %+v", args[:2], got)
		}
		if got := payload.Results[1]; got.Account != "Codex Inferred B" || got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "ok" {
			t.Fatalf("%v: inferred box-b seat regained box-a's blocked health: %+v", args[:2], got)
		}
	}
}

func TestCheckTargetLauncherWithoutHealthDoesNotBorrowSiblingLauncherHealth(t *testing.T) {
	now := fixedNow()
	tokenFile := writeTempToken(t, "tok-sibling-launcher-isolation")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case usageWindowsPath:
			_ = json.NewEncoder(w).Encode(hubResponse{
				CheckedAt: ptrTime(now),
				Accounts: []usageAccountWire{
					{
						ID:       "agy-seat-a",
						Provider: "antigravity",
						Name:     "Antigravity Pro",
						MachineLaunchers: map[string][]string{
							"box-a": {"agy", "agy-acct-a"},
						},
						Windows: []proto.UsageWindow{
							{Label: "5h", WindowMinutes: 300, UsedPercent: 15, Model: "Gemini Models", ResetsAt: ptrTime(now.Add(2 * time.Hour))},
						},
					},
				},
			})
		case launchersHealthPath:
			_ = json.NewEncoder(w).Encode(healthResponse{
				Records: []launcherHealthWire{
					{
						Machine:  "box-a",
						Launcher: "agy-acct-a",
						Agent:    "antigravity",
						State:    "blocked",
						Kind:     "usage_limit",
						ResetsAt: ptrTime(now.Add(30 * time.Minute)),
					},
					{
						Machine:  "box-b",
						Launcher: "agy",
						Agent:    "antigravity",
						State:    "blocked",
						Kind:     "usage_limit",
						ResetsAt: ptrTime(now.Add(30 * time.Minute)),
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := testDeps(t.TempDir(), now, nil)

	// Checking `agy` (no health record on box-a) must stay OK with unknown health,
	// borrowing neither sibling `agy-acct-a` on box-a nor `agy` on box-b.
	payload, err := runCheckJSON(t, []string{
		"check", "agy", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, deps)
	if err != nil || len(payload.Results) != 1 {
		t.Fatalf("check agy: err=%v payload=%+v", err, payload)
	}
	if got := payload.Results[0]; got.Verdict != verdictOK || !got.Usable || !got.HealthOK || got.HealthSummary != "unknown" {
		t.Fatalf("check agy borrowed sibling or foreign-machine health: %+v", got)
	}

	// Checking `agy-acct-a` directly still reports its own blocked health.
	payload, err = runCheckJSON(t, []string{
		"check", "agy-acct-a", "--hub", srv.URL, "--token-file", tokenFile, "--json",
	}, deps)
	if err == nil || len(payload.Results) != 1 || payload.Results[0].Verdict != verdictUnhealthy || payload.Results[0].HealthOK {
		t.Fatalf("check agy-acct-a should remain UNHEALTHY: err=%v payload=%+v", err, payload)
	}
}

func TestResolveTargetProviderAliasSeatIsolationRapid(t *testing.T) {
	now := fixedNow()
	rapid.Check(t, func(rt *rapid.T) {
		nSeats := rapid.IntRange(1, 4).Draw(rt, "n_seats")
		accounts := make([]usageAccountWire, 0, nSeats)
		var healthRecs []launcherHealthWire
		seatMode := make([]string, nSeats) // "machine_bound", "global", "unlisted"
		seatLauncher := make([]string, nSeats)
		seatMachine := make([]string, nSeats)

		for i := range nSeats {
			mode := rapid.SampledFrom([]string{"machine_bound", "global", "unlisted"}).Draw(rt, fmt.Sprintf("seat_%d_mode", i))
			seatMode[i] = mode
			machine := fmt.Sprintf("box-%d", i)
			seatMachine[i] = machine
			acct := usageAccountWire{
				ID:       fmt.Sprintf("codex-%d", i),
				Provider: "codex",
				Name:     fmt.Sprintf("Codex Seat %d", i),
				Windows:  []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10, ResetsAt: ptrTime(now.Add(2 * time.Hour))}},
			}
			switch mode {
			case "machine_bound":
				// Intentionally draw from a small pool so multiple seats share launcher names across machines.
				lName := rapid.SampledFrom([]string{"codex-main", "codex-alt"}).Draw(rt, fmt.Sprintf("seat_%d_launcher", i))
				seatLauncher[i] = lName
				acct.MachineLaunchers = map[string][]string{machine: {lName}}
				if rapid.Bool().Draw(rt, fmt.Sprintf("seat_%d_include_flat_launchers", i)) {
					acct.Launchers = []string{lName}
				}
			case "global":
				lName := fmt.Sprintf("codex-global-%d", i)
				seatLauncher[i] = lName
				acct.Launchers = []string{lName}
			}
			accounts = append(accounts, acct)

			if mode != "unlisted" && rapid.Bool().Draw(rt, fmt.Sprintf("seat_%d_has_health", i)) {
				blocked := rapid.Bool().Draw(rt, fmt.Sprintf("seat_%d_blocked", i))
				state, kind := "ok", ""
				if blocked {
					state, kind = "blocked", "usage_limit"
				}
				healthRecs = append(healthRecs, launcherHealthWire{
					Machine:  machine,
					Launcher: seatLauncher[i],
					Agent:    "codex",
					State:    state,
					Kind:     kind,
				})
			}
		}

		// Optionally add an unclaimed launcher on a separate machine (ok or blocked, even reusing "codex-main").
		unclaimedMode := rapid.SampledFrom([]string{"none", "ok", "blocked"}).Draw(rt, "unclaimed_mode")
		unclaimedBlocked := unclaimedMode == "blocked"
		if unclaimedMode != "none" {
			unclaimedName := rapid.SampledFrom([]string{"codex-main", "codex-unclaimed"}).Draw(rt, "unclaimed_launcher")
			state, kind := "ok", ""
			if unclaimedBlocked {
				state, kind = "blocked", "usage_limit"
			}
			healthRecs = append(healthRecs, launcherHealthWire{
				Machine:  "box-unclaimed",
				Launcher: unclaimedName,
				Agent:    "codex",
				State:    state,
				Kind:     kind,
			})
		}

		snap := snapshot{
			source:          "hub",
			usage:           hubResponse{CheckedAt: ptrTime(now), Accounts: accounts},
			healthRecords:   healthRecs,
			healthAvailable: true,
			now:             now,
		}
		enriched, byLauncher := buildEnrichedAccounts(snap, commonOptions{lowThreshold: defaultLowThreshold})

		// Reference expectation per seat.
		isBlockedOn := func(machine, launcher string) bool {
			for _, h := range healthRecs {
				if h.Machine == machine && h.Launcher == launcher && h.State != "ok" {
					return true
				}
			}
			return false
		}
		wantByAccount := make(map[string]bool, nSeats)
		for i := range nSeats {
			wantHealthy := true
			switch seatMode[i] {
			case "machine_bound", "global":
				wantHealthy = !isBlockedOn(seatMachine[i], seatLauncher[i])
			case "unlisted":
				wantHealthy = !unclaimedBlocked
			}
			wantByAccount[fmt.Sprintf("Codex Seat %d", i)] = wantHealthy
		}

		// 1. Provider alias check ("openai") covers every seat without cross-seat leakage.
		aliasResults := evaluateCheckTargets(snap, enriched, byLauncher, []string{"openai"}, "", defaultLowThreshold)
		if len(aliasResults) != nSeats {
			rt.Fatalf("alias check got %d results, want %d", len(aliasResults), nSeats)
		}
		for _, res := range aliasResults {
			if want := wantByAccount[res.Account]; res.HealthOK != want {
				rt.Fatalf("alias check seat %s: HealthOK=%v, want %v (res=%+v)", res.Account, res.HealthOK, want, res)
			}
		}

		// 2. Default bare check (no targets) must match per-seat health isolation for every account row.
		defaultResults := evaluateCheckTargets(snap, enriched, byLauncher, nil, "", defaultLowThreshold)
		for _, res := range defaultResults {
			if want, ok := wantByAccount[res.Account]; ok && res.HealthOK != want {
				rt.Fatalf("default check seat %s: HealthOK=%v, want %v (res=%+v)", res.Account, res.HealthOK, want, res)
			}
		}

		// 3. Exact launcher target ("codex-main") must isolate every matched explicit/inferred seat that owns codex-main.
		ownsCodexMain := map[string]bool{}
		for _, acct := range enriched {
			for _, l := range acct.Launchers {
				if strings.EqualFold(l, "codex-main") {
					ownsCodexMain[acct.Name] = true
					break
				}
			}
		}
		exactResults := evaluateCheckTargets(snap, enriched, byLauncher, []string{"codex-main"}, "", defaultLowThreshold)
		for _, res := range exactResults {
			if ownsCodexMain[res.Account] {
				if want := wantByAccount[res.Account]; res.HealthOK != want {
					rt.Fatalf("exact codex-main check seat %s: HealthOK=%v, want %v (res=%+v)", res.Account, res.HealthOK, want, res)
				}
			}
		}
	})
}
