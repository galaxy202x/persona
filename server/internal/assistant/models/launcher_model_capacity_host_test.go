package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGYCapacityCooldownIsShortModelScopedAndDoesNotPoisonHealthOrQuota(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	useHostL2(s, f)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	ctx := context.Background()
	t0 := time.Now().UTC()

	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	// Bounded exponential backoff: 30s -> 60s -> 2m -> 4m -> 5m -> 5m.
	for i, want := range []time.Duration{
		30 * time.Second,
		60 * time.Second,
		2 * time.Minute,
		4 * time.Minute,
		5 * time.Minute,
		5 * time.Minute,
	} {
		turnAt := t0.Add(time.Duration(i) * time.Second)
		until, ok := s.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, turnAt, turnAt)
		if !ok {
			t.Fatalf("failure %d: cooldown not recorded", i+1)
		}
		if got := until.Sub(turnAt); got != want {
			t.Fatalf("failure %d: cooldown = %s, want %s", i+1, got, want)
		}
		// Re-observing the exact same turn must not escalate the backoff.
		dupUntil, dupOK := s.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-4-neon-high", "s1", errText, turnAt, turnAt.Add(time.Second))
		if !dupOK || !dupUntil.Equal(until) {
			t.Fatalf("duplicate observation escalated cooldown: got (%v, %v), want (%v, true)", dupUntil, dupOK, until)
		}
	}

	// Capacity cooldown never marks launcher health as failing or hard ErrKindUsageLimit.
	if h, ok := s.LauncherHealth(ctx, "l4", "agy"); ok && h.State != HealthOK {
		t.Fatalf("capacity cooldown poisoned launcher health: %+v", h)
	}
	if _, bad := s.LauncherUnusable(ctx, "l4", "agy"); bad {
		t.Fatal("capacity cooldown disabled whole agy launcher")
	}

	// Cooldown is strictly per-model: sibling model remains available.
	avail := s.AvailabilityOn("l4")
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-neon-high"); got.Available || got.Reset.IsZero() {
		t.Fatalf("cooling model was admitted: %+v", got)
	}
	if got := avail.CheckQuota(ctx, "agy", "gemini-4-carbon"); !got.Available {
		t.Fatalf("sibling healthy model blocked by another model's capacity cooldown: %+v", got)
	}

	// Cooldown auto-expires without needing a probe once its deadline passes.
	if _, cooling := s.ModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", t0.Add(10*time.Minute)); cooling {
		t.Fatal("capacity cooldown did not expire automatically")
	}

	// A real successful settled reply clears the model's capacity cooldown without wiping a separate model's hard quota limit.
	reset := time.Now().Add(2 * time.Hour)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent: "agy", Model: "gemini-4-carbon", Kind: ErrKindUsageLimit,
		Err: "Individual quota reached. Resets in 2h.", ResetsAt: &reset, Source: HealthSourceSession,
	})
	d := newFleetDevsT5()
	d.add("l4", "l4")
	f.setDevsT5(d)
	d.setSessions("l4", []proto.Session{{
		SessionID: "neon-ok", Launcher: "agy", Agent: "agy", Model: "gemini-4-neon-high",
		Status: proto.StatusDone, LastText: "Completed", UpdatedAt: t0.Add(20 * time.Second),
	}})
	s.LauncherLimitTurnSettled(ctx, "l4", "neon-ok")
	if _, cooling := s.ModelCapacityCooldown(ctx, "l4", "agy", "", "gemini-4-neon-high", t0.Add(21*time.Second)); cooling {
		t.Fatal("successful settled turn did not clear model capacity cooldown")
	}
	if h := healthState(s, "l4", "agy"); h.Kind != ErrKindUsageLimit {
		t.Fatalf("clearing capacity cooldown disturbed hard quota record: %+v", h)
	} else if _, blocked := h.AgyModelQuota("gemini-4-carbon"); !blocked {
		t.Fatalf("clearing capacity cooldown erased unrelated hard quota on gemini-4-carbon: %+v", h)
	}
}

func TestAGYCapacityFailoverAcrossAccountsCandidatesAndHighWatermarkContinuation(t *testing.T) {
	ctx := context.Background()
	s, f := pickerServiceL2(t, map[string]ModelTier{
		"high": {
			Candidates: []TierCandidate{
				{Launcher: "agy", Model: "gemini-4-neon-high"},
				{Launcher: "agy-backup", Model: "gemini-4-neon-high"},
				{Launcher: "agy", Model: "gemini-4-carbon"},
			},
			CandidatePolicy: CandidatePolicyOrdered,
		},
	})
	f.launcherList = []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "agy", QuotaScope: proto.RuntimeQuotaScope("agy", "agy")},
		{Name: "agy-backup", Agent: "agy"},
	}
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	now := time.Now().UTC()

	// 1. Primary AGY hits 503 No capacity on gemini-4-neon-high -> picks agy-backup with capacity detour note.
	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	s.RecordModelCapacityCooldownAt(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-neon-high", "s1", errText, now, now)
	pick, err := s.PickTierCandidate(ctx, "high", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate: %v", err)
	}
	if pick.Tier.Launcher != "agy-backup" || pick.Tier.Model != "gemini-4-neon-high" {
		t.Fatalf("expected failover to agy-backup/gemini-4-neon-high, got %s/%s", pick.Tier.Launcher, pick.Tier.Model)
	}
	if pick.QuotaBlocked || !strings.Contains(pick.QuotaNote, "agy-backup") || !strings.Contains(pick.QuotaNote, "agy") {
		t.Fatalf("unexpected capacity detour note: blocked=%v note=%q", pick.QuotaBlocked, pick.QuotaNote)
	}
	if switched, _ := pick.Args["capacity_switched"].(bool); !switched {
		t.Fatalf("expected capacity_switched=true in args, got %+v", pick.Args)
	}

	// 2. Secondary AGY also hits 503 on gemini-4-neon-high -> falls over to sibling model gemini-4-carbon on agy.
	s.RecordModelCapacityCooldownAt(ctx, "server", "agy-backup", "", "gemini-4-neon-high", "s2", errText, now, now)
	pick, err = s.PickTierCandidate(ctx, "high", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate sibling model: %v", err)
	}
	if pick.Tier.Launcher != "agy" || pick.Tier.Model != "gemini-4-carbon" {
		t.Fatalf("expected failover to agy/gemini-4-carbon, got %s/%s", pick.Tier.Launcher, pick.Tier.Model)
	}

	// 3. All candidates in capacity cooldown -> surfaces capacity-queued block with earliest retry ETA.
	s.RecordModelCapacityCooldownAt(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-carbon", "s3", errText, now, now)
	pick, err = s.PickTierCandidate(ctx, "high", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate all cooling: %v", err)
	}
	if !pick.QuotaBlocked {
		t.Fatalf("expected QuotaBlocked when all candidates are cooling down: %+v", pick)
	}
	if queued, _ := pick.Args["capacity_queued"].(bool); !queued {
		t.Fatalf("expected capacity_queued=true in args, got %+v", pick.Args)
	}
	if note, blocked := pick.QuotaExplanation(i18n.En, now); !blocked || !strings.Contains(note, "Queued for capacity") {
		t.Fatalf("unexpected all-cooling English note: blocked=%v note=%q", blocked, note)
	}

	// 4. Clear capacity cooldowns; simulate usage/windows.json 5h Gemini window at 90.3% used (reset in 1h < 2h)
	// on primary agy while agy-backup has fresh Gemini capacity -> continuation rotates to agy-backup!
	s.ClearModelCapacityCooldown(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-neon-high", time.Time{})
	s.ClearModelCapacityCooldown(ctx, "server", "agy-backup", "", "gemini-4-neon-high", time.Time{})
	s.ClearModelCapacityCooldown(ctx, "server", "agy", proto.RuntimeQuotaScope("agy", "agy"), "gemini-4-carbon", time.Time{})
	d.accounts = []proto.UsageAccount{
		{
			Provider: "antigravity", Local: true, Origin: "server/source/runtime:agy:primary", CodexAccountKey: "primary", SampledAt: now,
			Windows: []proto.UsageWindow{
				paceAt(now, "5h", 300, time.Hour, 90.3, "Gemini models"),
			},
		},
		{
			Provider: "antigravity", Local: true, Origin: "server/source/" + proto.AgyLauncherUsageSource("agy-backup"), SampledAt: now,
			Windows: []proto.UsageWindow{
				paceAt(now, "5h", 300, 4*time.Hour, 10.0, "Gemini models"),
			},
		},
	}
	contPick, err := s.PickTierCandidate(ctx, "high", TierFacts{
		Machine: "server", TaskDispatch: true,
		Keep: &TierKeep{
			Prev: TaskDispatch{Tier: "high", Candidate: 0, Launcher: "agy", Model: "gemini-4-neon-high"},
		},
	})
	if err != nil {
		t.Fatalf("continuation PickTierCandidate: %v", err)
	}
	if contPick.Tier.Launcher != "agy-backup" || contPick.Reason != DispatchSwitched {
		t.Fatalf("expected high-watermark continuation to switch to agy-backup, got launcher=%s reason=%s args=%+v", contPick.Tier.Launcher, contPick.Reason, contPick.Args)
	}
	if hw, _ := contPick.Args["high_watermark"].(bool); !hw {
		t.Fatalf("expected high_watermark=true in switch args, got %+v", contPick.Args)
	}
}

func TestOtherHealthyModelSkipsCoolingOutOfQuotaAndCustomModels(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	useHostL2(s, f)
	f.launcherList = append(f.launcherList, agyRuntimeLauncher)
	f.agentModels = map[string][]proto.AgentModel{
		"agy": {
			{ID: "gemini-pro-high", Aliases: []string{"gemini-pro"}},
			{ID: "gemini-flash", Default: true},
			{ID: "claude-sonnet"},
			{ID: "typed-custom", Custom: true},
		},
	}
	ctx := context.Background()
	now := time.Now().UTC()

	// Default healthy model is preferred first.
	if got := s.OtherHealthyModel(ctx, "l4", "agy", "", "gemini-pro", now); got != "gemini-flash" {
		t.Fatalf("OtherHealthyModel initial = %q, want gemini-flash", got)
	}
	// Capacity cooldown excludes gemini-flash -> falls back to claude-sonnet.
	s.RecordModelCapacityCooldownAt(ctx, "l4", "agy", "", "gemini-flash", "s1",
		"HTTP 503: No capacity available for model gemini-flash", now, now)
	if got := s.OtherHealthyModel(ctx, "l4", "agy", "", "gemini-pro-high", now); got != "claude-sonnet" {
		t.Fatalf("OtherHealthyModel after cooldown = %q, want claude-sonnet", got)
	}
	// Hard quota exhaustion excludes claude-sonnet too -> custom row is never selected, returns "".
	reset := now.Add(time.Hour)
	s.RecordHealth(ctx, "l4", "agy", HealthResult{
		Agent: "agy", Model: "claude-sonnet", Kind: ErrKindUsageLimit,
		Err: "Individual quota reached. Resets in 1h.", ResetsAt: &reset, Source: HealthSourceSession,
	})
	if got := s.OtherHealthyModel(ctx, "l4", "agy", "", "gemini-pro-high", now); got != "" {
		t.Fatalf("OtherHealthyModel with no healthy alternative = %q, want empty", got)
	}
}

func TestFullPath503NoAccountAnd529OverloadedFailoverAndHealthObservability(t *testing.T) {
	ctx := context.Background()
	s, f, now, clockMu := newLauncherBackupTestHub(t)

	// Add two gateway launchers on server: gateway-a (default vendor/claude-opus-5-5) and gateway-b.
	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"],
		proto.Launcher{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5", QuotaScope: "scope-gw-a"},
		proto.Launcher{Name: "gateway-b", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
	)
	f.launcherList = f.zshrc["server"]
	f.mu.Unlock()
	_ = s.ZshrcLaunchers(ctx, true)

	// Configure purposes with backups:
	// - review.code: explicit bare model ("claude-opus-5-5") -> backup gateway-b
	// - agent.new: empty model ("") relying on DefaultLauncherModel/launcher default -> backup gateway-b
	// - assistant: explicit prefixed model -> sibling healthy model on SAME gateway-a
	if res := modelRequest(s, http.MethodPut, PurposeReviewCode,
		`{"revision":0,"provider":"launcher.gateway-a","model":"claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-b","model":"claude-opus-5-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT review.code: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPut, "agent.new",
		`{"revision":0,"provider":"launcher.gateway-a","fallbacks":[{"provider":"launcher.gateway-b"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPut, "assistant",
		`{"revision":0,"provider":"launcher.gateway-a","model":"vendor/claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-a","model":"vendor/claude-sonnet-5-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
	}

	getHealth := func(path string) (int, []byte) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Persona-Role", "full")
		f.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}

	// 1. Zero-cooldown backward compatibility: health endpoints omit "capacity_cooldowns" when empty.
	for _, ep := range []string{"/api/v1/launchers/health", "/api/v1/execution/health", "/api/v1/model-config/health"} {
		code, body := getHealth(ep)
		if code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", ep, code, body)
		}
		if strings.Contains(string(body), `"capacity_cooldowns"`) {
			t.Fatalf("GET %s should omit capacity_cooldowns when empty: %s", ep, body)
		}
	}

	// 2. Turn 1 non-inbox 503 no_account with empty Model + RequestedModel only, observed via BOTH
	// ObserveFleetSessionTurn AND LauncherLimitTurnSettled -> strictly deduplicated to Failures == 1.
	t0 := *now
	turn1Sess := proto.Session{
		MachineID:      "server",
		SessionID:      "s-turn1-noacc",
		Launcher:       "gateway-a",
		Agent:          "claude",
		Model:          "",
		RequestedModel: strPtr("vendor/claude-opus-5-5"),
		Status:         proto.StatusDone,
		TurnError:      `API Error: 503 no eligible upstream account is currently available {"secret":"sk-secret-do-not-leak"}`,
		TurnErrorKind:  proto.TurnErrorTransient,
		TurnErrorCode:  proto.TurnErrorUpstreamUnavailable,
		UpdatedAt:      t0,
	}
	turn1Sess.SetQuotaScope("scope-gw-a")
	if IsCapacityUnavailableSession(turn1Sess, turn1Sess.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must remain false for 503 no_account")
	}
	f.setSessions("server", turn1Sess)

	s.ObserveFleetSessionTurn(ctx, "server", turn1Sess, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0)
	s.LauncherLimitTurnSettled(ctx, "server", turn1Sess.SessionID)

	// Whole gateway-a launcher must NOT be poisoned in LauncherHealth; sibling sonnet stays healthy.
	if _, bad := s.LauncherUnusable(ctx, "server", "gateway-a"); bad {
		t.Fatal("non-inbox 503 no_account poisoned whole gateway-a LauncherHealth")
	}
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-a", "scope-gw-a", "vendor/claude-sonnet-5-5", t0.Add(time.Second)); cooling {
		t.Fatal("sibling model vendor/claude-sonnet-5-5 must not cool down")
	}
	for _, alias := range []string{"vendor/claude-opus-5-5", "claude-opus-5-5", "claude-opus-5-5[1m]"} {
		if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-a", "scope-gw-a", alias, t0.Add(time.Second)); !cooling {
			t.Fatalf("expected cooldown active for alias %q", alias)
		}
	}

	// 3. ApplyModel fails over across explicit-model, empty-model, and same-launcher sibling purposes.
	pReview := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, PurposeReviewCode, pReview); err != nil {
		t.Fatal(err)
	}
	if pReview["launcher"] != "gateway-b" || pReview["model"] != "claude-opus-5-5" {
		t.Fatalf("review.code expected failover to gateway-b/claude-opus-5-5, got %v", pReview)
	}

	pAgentNew := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, "agent.new", pAgentNew); err != nil {
		t.Fatal(err)
	}
	if pAgentNew["launcher"] != "gateway-b" {
		t.Fatalf("empty-model agent.new expected failover to gateway-b, got %v", pAgentNew)
	}

	pAssistant := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, "assistant", pAssistant); err != nil {
		t.Fatal(err)
	}
	if pAssistant["launcher"] != "gateway-a" || pAssistant["model"] != "vendor/claude-sonnet-5-5" {
		t.Fatalf("assistant expected same-launcher failover to healthy sibling sonnet, got %v", pAssistant)
	}

	// 4. Health APIs surface sanitized active capacity_cooldowns with Failures == 1 and zero secret leak.
	for _, ep := range []string{
		"/api/v1/launchers/health",
		"/api/v1/launchers/health?state=failing",
		"/api/v1/execution/health",
		"/api/v1/execution/health?machine=server&channel=gateway-a",
	} {
		code, body := getHealth(ep)
		if code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", ep, code, body)
		}
		if strings.Contains(string(body), "sk-secret-do-not-leak") {
			t.Fatalf("GET %s leaked raw secret: %s", ep, body)
		}
		var resp executionHealthResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode %s: %v", ep, err)
		}
		if len(resp.CapacityCooldowns) != 1 {
			t.Fatalf("GET %s capacity_cooldowns len=%d, want 1: %+v", ep, len(resp.CapacityCooldowns), resp.CapacityCooldowns)
		}
		cd := resp.CapacityCooldowns[0]
		if cd.Machine != "server" || cd.Launcher != "gateway-a" || cd.Scope != "scope-gw-a" ||
			cd.Model != "vendor/claude-opus-5-5" || cd.Kind != assistantwire.LauncherErrorUpstream ||
			cd.Failures != 1 || !cd.Until.Equal(t0.Add(30*time.Second)) ||
			cd.Detail != "503 no_account: no eligible upstream account" {
			t.Fatalf("GET %s unexpected cooldown entry: %+v", ep, cd)
		}
	}
	for _, ep := range []string{
		"/api/v1/launchers/health?state=ok",
		"/api/v1/launchers/health?state=blocked",
		"/api/v1/launchers/health?state=repairing",
		"/api/v1/execution/health?state=not_logged_in",
		"/api/v1/execution/health?state=blocked",
		"/api/v1/execution/health?state=repairing",
		"/api/v1/execution/health?channel=gateway-b",
		"/api/v1/execution/health?channel=native:gateway-a",
	} {
		code, body := getHealth(ep)
		if code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", ep, code, body)
		}
		if strings.Contains(string(body), `"capacity_cooldowns"`) {
			t.Fatalf("GET %s should exclude unrelated/filtered capacity_cooldowns: %s", ep, body)
		}
	}

	// GET /api/v1/model-config/health (unfiltered and ?purpose=review.code) surfaces cooldown;
	// registered API purposes (kb, inbox.triage) omit launcher cooldowns.
	for _, ep := range []string{"/api/v1/model-config/health", "/api/v1/model-config/health?purpose=review.code"} {
		code, body := getHealth(ep)
		if code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", ep, code, body)
		}
		if strings.Contains(string(body), "sk-secret-do-not-leak") {
			t.Fatalf("GET %s leaked raw secret: %s", ep, body)
		}
		var resp assistantwire.PurposeHealthResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("decode %s: %v", ep, err)
		}
		if len(resp.CapacityCooldowns) != 1 || resp.CapacityCooldowns[0].Model != "vendor/claude-opus-5-5" || resp.CapacityCooldowns[0].Kind != assistantwire.LauncherErrorUpstream {
			t.Fatalf("GET %s unexpected capacity_cooldowns: %+v", ep, resp.CapacityCooldowns)
		}
	}
	for _, apiPurpose := range []string{"kb", "inbox.triage"} {
		if code, body := getHealth("/api/v1/model-config/health?purpose=" + apiPurpose); code != http.StatusOK || strings.Contains(string(body), `"capacity_cooldowns"`) {
			t.Fatalf("registered API purpose %q filter should omit launcher cooldowns: code=%d body=%s", apiPurpose, code, body)
		}
	}

	// 5. After cooldown expiry (T+31s), ApplyModel recovers cleanly to gateway-a and health APIs omit capacity_cooldowns.
	clockMu.Lock()
	*now = t0.Add(31 * time.Second)
	t31 := *now
	clockMu.Unlock()

	pRecovered := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, PurposeReviewCode, pRecovered); err != nil {
		t.Fatal(err)
	}
	if pRecovered["launcher"] != "gateway-a" {
		t.Fatalf("review.code did not recover to gateway-a after expiry: %v", pRecovered)
	}
	pAgentRec := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, "agent.new", pAgentRec); err != nil {
		t.Fatal(err)
	}
	if pAgentRec["launcher"] != "gateway-a" {
		t.Fatalf("agent.new did not recover to gateway-a after expiry: %v", pAgentRec)
	}
	if _, body := getHealth("/api/v1/launchers/health"); strings.Contains(string(body), `"capacity_cooldowns"`) {
		t.Fatalf("expired cooldown still appeared in /api/v1/launchers/health: %s", body)
	}

	// 6. Non-inbox 529 overloaded via LauncherLimitTurnSettled (Model=="" + RequestedModel) arms sanitized cooldown
	// without poisoning LauncherHealth or altering IsCapacityUnavailableSession.
	sess529 := proto.Session{
		MachineID:      "server",
		SessionID:      "s-noninbox-529",
		Launcher:       "gateway-b",
		Agent:          "claude",
		Model:          "",
		RequestedModel: strPtr("vendor/claude-opus-5-5"),
		Status:         proto.StatusDone,
		TurnError:      `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded token=secret-529"}}`,
		TurnErrorKind:  proto.TurnErrorTransient,
		UpdatedAt:      t31,
	}
	if IsCapacityUnavailableSession(sess529, sess529.TurnError) {
		t.Fatal("IsCapacityUnavailableSession must stay false for 529 overloaded")
	}
	f.setSessions("server", sess529)
	s.LauncherLimitTurnSettled(ctx, "server", sess529.SessionID)

	if _, bad := s.LauncherUnusable(ctx, "server", "gateway-b"); bad {
		t.Fatal("529 overloaded must never poison gateway-b LauncherHealth")
	}
	if cds := s.ActiveModelCapacityCooldowns(ctx, "server", "gateway-b", t31.Add(time.Second)); len(cds) != 1 ||
		cds[0].Detail != "529 overloaded: upstream model service overloaded" || strings.Contains(string(cds[0].Detail), "secret-529") {
		t.Fatalf("unexpected 529 cooldown snapshot: %+v", cds)
	}

	// 7. Clean reply with RequestedModel only via LauncherLimitTurnSettled clears the 529 cooldown and tombstones stale replays.
	clockMu.Lock()
	*now = t31.Add(5 * time.Second)
	t36 := *now
	clockMu.Unlock()
	clean529 := proto.Session{
		MachineID:      "server",
		SessionID:      "s-noninbox-529-ok",
		Launcher:       "gateway-b",
		Agent:          "claude",
		Model:          "",
		RequestedModel: strPtr("vendor/claude-opus-5-5"),
		Status:         proto.StatusDone,
		LastText:       "Recovered cleanly",
		UpdatedAt:      t36,
	}
	f.setSessions("server", clean529)
	s.LauncherLimitTurnSettled(ctx, "server", clean529.SessionID)
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-b", "", "vendor/claude-opus-5-5", t36.Add(time.Second)); cooling {
		t.Fatal("RequestedModel-only clean settled turn did not clear 529 cooldown")
	}
	// Stale replay of sess529 (t31 <= t36) must stay tombstoned.
	f.setSessions("server", sess529)
	s.LauncherLimitTurnSettled(ctx, "server", sess529.SessionID)
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-b", "", "vendor/claude-opus-5-5", t36.Add(2*time.Second)); cooling {
		t.Fatal("stale 529 replay bypassed tombstone after RequestedModel-only recovery")
	}
}

func TestTierCandidateAndInboxNoAccountShareCapacityCooldownVisibility(t *testing.T) {
	ctx := context.Background()
	s, f := pickerServiceL2(t, map[string]ModelTier{
		"high": {
			Candidates: []TierCandidate{
				{Launcher: "gateway-a", Model: "claude-opus-5-5"},
				{Launcher: "gateway-a", Model: "vendor/claude-sonnet-5-5"},
				{Launcher: "gateway-b", Model: "claude-opus-5-5"},
			},
			CandidatePolicy: CandidatePolicyOrdered,
		},
	})
	f.launcherList = []proto.Launcher{
		{Name: "gateway-a", Agent: "claude", Model: "vendor/claude-opus-5-5"},
		{Name: "gateway-b", Agent: "claude", Model: "claude-opus-5-5"},
	}
	d := newFleetDevsT5()
	d.add("server", "server")
	f.setDevsT5(d)
	t0 := time.Now().UTC().Truncate(time.Second)

	// 1. Non-inbox Turn 1 503 no_account on gateway-a/vendor/claude-opus-5-5 (Model=="" + RequestedModel)
	// makes PickTierCandidate skip candidate 0 (spelled "claude-opus-5-5") and select healthy sibling sonnet on gateway-a!
	turn1 := proto.Session{
		MachineID:      "server",
		SessionID:      "s-tier-503",
		Launcher:       "gateway-a",
		Agent:          "claude",
		Model:          "",
		RequestedModel: strPtr("vendor/claude-opus-5-5"),
		Status:         proto.StatusDone,
		TurnError:      "API Error: 503 no eligible upstream account is currently available",
		TurnErrorKind:  proto.TurnErrorTransient,
		TurnErrorCode:  proto.TurnErrorUpstreamUnavailable,
		UpdatedAt:      t0,
	}
	s.ObserveFleetSessionTurn(ctx, "server", turn1, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0)

	pick, err := s.PickTierCandidate(ctx, "high", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate: %v", err)
	}
	if pick.Tier.Launcher != "gateway-a" || pick.Tier.Model != "vendor/claude-sonnet-5-5" {
		t.Fatalf("expected failover to healthy sibling gateway-a/vendor/claude-sonnet-5-5, got %s/%s", pick.Tier.Launcher, pick.Tier.Model)
	}

	// 2. RecordInboxSessionUpstreamFailure(503 no_account) on gateway-b/claude-opus-5-5 writes BOTH
	// LauncherHealth(ErrKindUpstream) AND CapacityCooldowns visible to tier.candidates and health snapshots.
	s.RecordInboxSessionUpstreamFailure(ctx, "server", proto.Session{
		MachineID: "server",
		SessionID: "s-inbox-503",
		Assistant: true,
		Agent:     "claude",
		Launcher:  "gateway-b",
		Model:     "claude-opus-5-5",
		TurnError: "API Error: 503 no_account",
		UpdatedAt: t0,
	}, t0)
	if lh, ok := s.LauncherHealth(ctx, "server", "gateway-b"); !ok || lh.Kind != ErrKindUpstream {
		t.Fatalf("inbox 503 no_account must preserve LauncherHealth ErrKindUpstream, got ok=%v rec=%+v", ok, lh)
	}
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "gateway-b", "", "claude-opus-5-5", t0.Add(time.Second)); !cooling {
		t.Fatal("inbox 503 no_account must also record per-model CapacityCooldown")
	}
	cds := s.ActiveModelCapacityCooldowns(ctx, "server", "", t0.Add(time.Second))
	if len(cds) != 2 || cds[0].Launcher != "gateway-a" || cds[1].Launcher != "gateway-b" || cds[1].Kind != assistantwire.LauncherErrorUpstream {
		t.Fatalf("ActiveModelCapacityCooldowns after non-inbox + inbox 503 = %+v", cds)
	}

	// Also verify empty-model tier candidate skips when its default model is cooling.
	s2, f2 := pickerServiceL2(t, map[string]ModelTier{
		"default": {
			Candidates: []TierCandidate{
				{Launcher: "gateway-a", Model: ""},
				{Launcher: "gateway-b", Model: ""},
			},
			CandidatePolicy: CandidatePolicyOrdered,
		},
	})
	f2.launcherList = []proto.Launcher{
		{Name: "gateway-a", Agent: "claude", Model: "vendor/claude-opus-5-5"},
		{Name: "gateway-b", Agent: "claude", Model: "claude-sonnet-5-5"},
	}
	d2 := newFleetDevsT5()
	d2.add("server", "server")
	f2.setDevsT5(d2)
	s2.ObserveFleetSessionTurn(ctx, "server", turn1, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0)
	pickEmpty, err := s2.PickTierCandidate(ctx, "default", TierFacts{Machine: "server", TaskDispatch: true})
	if err != nil {
		t.Fatalf("PickTierCandidate(empty model): %v", err)
	}
	if pickEmpty.Tier.Launcher != "gateway-b" {
		t.Fatalf("empty-model tier candidate expected failover to gateway-b, got %s", pickEmpty.Tier.Launcher)
	}
}

func TestPurposeHealthZeroRPCMachineIsolationFallbackVisibilityAndEmptyBackupFailover(t *testing.T) {
	ctx := context.Background()
	s, f, now, _ := newLauncherBackupTestHub(t)

	// First discover gateway-a without an explicit default model so PUT assistant allows an
	// empty-model backup on gateway-a (simulating a launcher whose default model later points to opus).
	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"],
		proto.Launcher{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, QuotaScope: "scope-gw-a"},
		proto.Launcher{Name: "gateway-b", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
	)
	f.zshrc["box-b"] = append(f.zshrc["box-b"],
		proto.Launcher{Name: "gateway-a", Agent: "claude", Source: "zshrc", Assistant: true, Model: "vendor/claude-opus-5-5"},
	)
	f.launcherList = f.zshrc["server"]
	f.mu.Unlock()
	_ = s.ZshrcLaunchers(ctx, true)

	// Configure:
	// - assistant (machine-pinned to "server"): primary gateway-a/opus -> backup1 gateway-a/"" (same concrete default!) -> backup2 gateway-b/""
	// - agent.new (multi-machine, empty model on gateway-a whose default is vendor/claude-opus-5-5)
	// - review.code (primary gateway-a/opus -> backup gateway-b/opus)
	if res := modelRequest(s, http.MethodPut, "assistant",
		`{"revision":0,"provider":"launcher.gateway-a","model":"vendor/claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-a"},{"provider":"launcher.gateway-b"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT assistant: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPut, "agent.new",
		`{"revision":0,"provider":"launcher.gateway-a","fallbacks":[{"provider":"launcher.gateway-b"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT agent.new: %d %s", res.Code, res.Body.String())
	}
	if res := modelRequest(s, http.MethodPut, PurposeReviewCode,
		`{"revision":0,"provider":"launcher.gateway-a","model":"claude-opus-5-5","fallbacks":[{"provider":"launcher.gateway-b","model":"claude-opus-5-5"}]}`); res.Code != http.StatusOK {
		t.Fatalf("PUT review.code: %d %s", res.Code, res.Body.String())
	}

	// Now update server's gateway-a default model to vendor/claude-opus-5-5 and refresh zshrc snapshot.
	f.mu.Lock()
	for i := range f.zshrc["server"] {
		if f.zshrc["server"][i].Name == "gateway-a" {
			f.zshrc["server"][i].Model = "vendor/claude-opus-5-5"
		}
	}
	f.launcherList = f.zshrc["server"]
	f.mu.Unlock()
	_ = s.ZshrcLaunchers(ctx, true)

	t0 := *now
	// 1. P1-3: Primary {gateway-a, opus} cooling -> empty-model backup {gateway-a, ""} has concrete default opus,
	// so ApplyModel MUST skip BOTH and fail over to {gateway-b, ""}!
	s.recordModelCapacityCooldownAtWithKind(ctx, "server", "gateway-a", "scope-gw-a", "vendor/claude-opus-5-5", "s-opus", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)
	pAsst := map[string]any{"machine_id": "server"}
	if err := s.ApplyModel(ctx, "assistant", pAsst); err != nil {
		t.Fatal(err)
	}
	if pAsst["launcher"] != "gateway-b" {
		t.Fatalf("empty-model backup sharing cooling concrete default must be skipped in favor of gateway-b, got %v", pAsst)
	}

	// 2. Cold-cache zshrc default isolation + machine-pin isolation + fallback visibility + ZERO node RPCs!
	// Clear server's opus cooldown, then record:
	// - box-b gateway-a/opus (different machine from assistant's pinned "server")
	// - server gateway-a/sonnet (unrelated sibling model on gateway-a whose zshrc default is opus)
	// - server gateway-b/opus (backup candidate of review.code)
	s.ClearModelCapacityCooldown(ctx, "server", "gateway-a", "scope-gw-a", "vendor/claude-opus-5-5", time.Time{})
	s.recordModelCapacityCooldownAtWithKind(ctx, "box-b", "gateway-a", "", "vendor/claude-opus-5-5", "s-boxb", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)
	s.recordModelCapacityCooldownAtWithKind(ctx, "server", "gateway-a", "scope-gw-a", "vendor/claude-sonnet-5-5", "s-sonnet", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)
	s.recordModelCapacityCooldownAtWithKind(ctx, "server", "gateway-b", "", "claude-opus-5-5", "s-backup", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", t0, t0)

	// Record baseline of hub calls so we can prove GET /api/v1/model-config/health?purpose=... issues ZERO node RPCs!
	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()

	getPurposeHealth := func(purpose string) assistantwire.PurposeHealthResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose="+purpose, nil)
		req.Header.Set("X-Persona-Role", "full")
		f.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/model-config/health?purpose=%s: status=%d body=%s", purpose, rec.Code, rec.Body.String())
		}
		var out assistantwire.PurposeHealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}

	// assistant is pinned to "server": must see server/gateway-b/opus (backup) ONLY —
	// NOT box-b/gateway-a/opus (wrong machine) and NOT server/gateway-a/sonnet (wrong model)!
	asstHealth := getPurposeHealth("assistant")
	if len(asstHealth.CapacityCooldowns) != 1 || asstHealth.CapacityCooldowns[0].Machine != "server" || asstHealth.CapacityCooldowns[0].Launcher != "gateway-b" {
		t.Fatalf("?purpose=assistant leaked wrong machine or sibling model: %+v", asstHealth.CapacityCooldowns)
	}

	// agent.new (multi-machine, empty model on gateway-a whose zshrc default is opus):
	// must see box-b/gateway-a/opus and server/gateway-b/opus, and MUST NOT leak server/gateway-a/sonnet!
	agentNewHealth := getPurposeHealth("agent.new")
	if len(agentNewHealth.CapacityCooldowns) != 2 {
		t.Fatalf("?purpose=agent.new expected 2 opus cooldowns (box-b/gw-a + server/gw-b), got %+v", agentNewHealth.CapacityCooldowns)
	}
	for _, cd := range agentNewHealth.CapacityCooldowns {
		if strings.Contains(cd.Model, "sonnet") {
			t.Fatalf("?purpose=agent.new leaked unrelated sibling sonnet cooldown: %+v", agentNewHealth.CapacityCooldowns)
		}
	}

	// review.code surfaces backup gateway-b/opus cooldown as well as box-b/gateway-a/opus.
	reviewHealth := getPurposeHealth(PurposeReviewCode)
	foundBackup := false
	for _, cd := range reviewHealth.CapacityCooldowns {
		if cd.Launcher == "gateway-b" && cd.Model == "claude-opus-5-5" {
			foundBackup = true
		}
	}
	if !foundBackup {
		t.Fatalf("?purpose=review.code did not surface backup gateway-b cooldown: %+v", reviewHealth.CapacityCooldowns)
	}

	f.mu.Lock()
	var nodeRPCs []assistantwire.DeviceCall
	for _, call := range f.calls[callsBefore:] {
		if call.Device != assistantwire.DeviceAll {
			nodeRPCs = append(nodeRPCs, call)
		}
	}
	f.mu.Unlock()
	if len(nodeRPCs) != 0 {
		t.Fatalf("GET /api/v1/model-config/health?purpose=... triggered %d live node RPC(s): %+v", len(nodeRPCs), nodeRPCs)
	}
}

func TestInboxAndFleetZeroUpdatedAtDedupAndPartialLimitRecordHealthClear(t *testing.T) {
	ctx := context.Background()
	s, _ := launcherHealthHubL2(t)
	t0 := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)

	// 1. Order A: Fleet -> Inbox with UpdatedAt.IsZero() keeps Failures == 1 (never 2).
	sessA := proto.Session{
		MachineID: "server", SessionID: "s-zero-a", Assistant: true,
		Agent: "claude", Launcher: "gateway-a", Model: "claude-opus-5-5",
		Status: proto.StatusDone, TurnError: "API Error: 503 no_account",
	}
	s.ObserveFleetSessionTurn(ctx, "server", sessA, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0)
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessA, t0.Add(time.Second))
	if cds := s.ActiveModelCapacityCooldowns(ctx, "server", "gateway-a", t0.Add(2*time.Second)); len(cds) != 1 || cds[0].Failures != 1 {
		t.Fatalf("Fleet->Inbox zero-UpdatedAt double-counted: %+v", cds)
	}

	// 2. Order B: Inbox -> Fleet with UpdatedAt.IsZero() keeps Failures == 1 (never 2).
	sessB := proto.Session{
		MachineID: "server", SessionID: "s-zero-b", Assistant: true,
		Agent: "claude", Launcher: "gateway-b", Model: "claude-opus-5-5",
		Status: proto.StatusDone, TurnError: "API Error: 529 overloaded_error",
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessB, t0)
	s.ObserveFleetSessionTurn(ctx, "server", sessB, SessionTurnOutcome{}, assistantwire.TriageConfig{}, t0.Add(time.Second))
	if cds := s.ActiveModelCapacityCooldowns(ctx, "server", "gateway-b", t0.Add(2*time.Second)); len(cds) != 1 || cds[0].Failures != 1 {
		t.Fatalf("Inbox->Fleet zero-UpdatedAt double-counted: %+v", cds)
	}

	// 3. P3-2: RecordHealth(Ok: true, Model: sonnet) clears sonnet's capacity cooldown even when
	// another family (opus) still holds an active usage_limit on the same launcher (limited && !didRecover).
	reset := time.Now().Add(2 * time.Hour)
	s.RecordHealth(ctx, "server", "claude", HealthResult{
		Agent: "claude", Model: "claude-opus-5-5", Kind: ErrKindUsageLimit,
		Err: "You've hit your Opus limit", ResetsAt: &reset, Source: HealthSourceSession,
	})
	now := time.Now().UTC()
	s.recordModelCapacityCooldownAtWithKind(ctx, "server", "claude", "", "claude-sonnet-5-5", "s-son", assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", now.Add(-5*time.Second), now.Add(-5*time.Second))
	s.RecordHealth(ctx, "server", "claude", HealthResult{
		Ok: true, Agent: "claude", Model: "claude-sonnet-5-5", Source: HealthSourceCheck, At: now,
	})
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "claude", "", "claude-sonnet-5-5", now.Add(time.Second)); cooling {
		t.Fatal("RecordHealth(Ok: true, Model: sonnet) did not clear sonnet capacity cooldown while opus held usage_limit")
	}
}

func TestCapacityCooldownConcurrentObserveClearAndHealthReadsRace(t *testing.T) {
	ctx := context.Background()
	s, f, now, _ := newLauncherBackupTestHub(t)
	base := *now
	req := "vendor/claude-opus-5-5"

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 25 {
				ts := base.Add(time.Duration(i) * time.Millisecond)
				switch worker % 3 {
				case 0:
					s.ObserveSessionTurn(ctx, "server", proto.Session{
						SessionID:      "s-race",
						Launcher:       "claude",
						Model:          "",
						RequestedModel: &req,
						Status:         proto.StatusDone,
						TurnError:      "API Error: 503 no eligible upstream account is currently available",
						TurnErrorKind:  proto.TurnErrorTransient,
						UpdatedAt:      ts,
					}, "API Error: 503 no eligible upstream account is currently available", assistantwire.TriageConfig{}, ts)
				case 1:
					s.ClearModelCapacityCooldown(ctx, "server", "claude", "", "claude-opus-5-5", ts)
				default:
					_ = s.ActiveModelCapacityCooldowns(ctx, "server", "", ts)
					rec := httptest.NewRecorder()
					r := httptest.NewRequest(http.MethodGet, "/api/v1/launchers/health", nil)
					f.ServeHTTP(rec, r)
					rec2 := httptest.NewRecorder()
					r2 := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=assistant", nil)
					r2.Header.Set("X-Persona-Role", "full")
					f.ServeHTTP(rec2, r2)
				}
			}
		}(g)
	}
	wg.Wait()
}
