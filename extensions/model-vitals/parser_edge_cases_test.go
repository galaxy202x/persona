package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustDecodeJSONLine(t *testing.T, raw string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := decodeJSONNumberMap([]byte(raw), &obj); err != nil {
		t.Fatalf("decodeJSONNumberMap(%s): %v", raw, err)
	}
	return obj
}

func TestCodexJSONNumberIDsDedupAndHandoff(t *testing.T) {
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-12-27T12:00:00Z","payload":{"id":9001,"session_id":9001}}`,
		`{"type":"turn_context","timestamp":"2026-12-27T12:00:00Z","payload":{"turn_id":101,"model":"gpt-test","effort":"high"}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:01Z","payload":{"type":"item_completed","turn_id":101,"started_at_ms":1000,"completed_at_ms":1500,"item":{"type":"CommandExecution","id":77}}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:01Z","payload":{"type":"item_completed","turn_id":101,"started_at_ms":1000,"completed_at_ms":1500,"item":{"type":"CommandExecution","id":77}}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:02Z","payload":{"type":"token_count","turn_id":101,"info":{"last_token_usage":{"input_tokens":10,"output_tokens":50,"reasoning_output_tokens":5,"total_tokens":60},"total_token_usage":{"input_tokens":10,"output_tokens":50,"reasoning_output_tokens":5,"total_tokens":60}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:03Z","payload":{"type":"task_complete","turn_id":101,"time_to_first_token_ms":420}}`,
		`{"type":"turn_context","timestamp":"2026-12-27T12:00:04Z","payload":{"turn_id":102,"model":"gpt-test","effort":"high"}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:05Z","payload":{"type":"task_complete","turn_id":102,"time_to_first_token_ms":580}}`,
	}

	runWithFile := func(fileRef string) *upsertSink {
		st := map[string]any{"file": fileRef}
		sink := newUpsertSink()
		for _, line := range lines {
			ParseCodex(mustDecodeJSONLine(t, line), st, sink.emit)
		}
		return sink
	}

	sinkA := runWithFile("file-a")
	sinkB := runWithFile("file-b")

	// Cross-file handoff must produce identical logical keys for numeric session_id and turn_id.
	if len(sinkA.keys) != 3 || len(sinkB.keys) != 3 {
		t.Fatalf("expected 3 emits (1 step + 2 distinct turn TTFTs), got %d / %d", len(sinkA.keys), len(sinkB.keys))
	}
	if len(sinkA.rows) != 3 {
		t.Fatalf("numeric turn_ids 101 and 102 collided; expected 3 distinct rows, got %d", len(sinkA.rows))
	}
	for i := range sinkA.keys {
		if sinkA.keys[i] != sinkB.keys[i] {
			t.Fatalf("handoff key[%d] diverged for numeric session_id: %q vs %q", i, sinkA.keys[i], sinkB.keys[i])
		}
	}

	// Duplicated item_completed with numeric item.id=77 must count once, not twice.
	stepRow := sinkA.orderedRows()[0]
	if stepRow.Counters.Tools != 1 {
		t.Fatalf("duplicated numeric item.id must dedup to 1 tool, got %d", stepRow.Counters.Tools)
	}

	// Also verify intToStr handles math.MinInt64 without losing digits.
	if got := intToStr(math.MinInt64); got != "-9223372036854775808" {
		t.Fatalf("intToStr(math.MinInt64) = %q, want -9223372036854775808", got)
	}
}

func TestStrictIntAndParseTSRejectOverflowValues(t *testing.T) {
	overflowInputs := []any{
		json.Number("9223372036854775808"),
		json.Number("-9223372036854775809"),
		json.Number("1e30"),
		json.Number("-1e30"),
		float64(1e30),
		float64(-1e30),
		float64(1 << 63),
	}
	for _, in := range overflowInputs {
		if v, ok := StrictInt(in); ok {
			t.Fatalf("StrictInt(%#v) unexpectedly succeeded with %d", in, v)
		}
	}

	// Valid boundary values still succeed.
	if v, ok := StrictInt(json.Number("9223372036854775807")); !ok || v != math.MaxInt64 {
		t.Fatalf("StrictInt(MaxInt64) = (%d, %v), want (%d, true)", v, ok, int64(math.MaxInt64))
	}
	if v, ok := StrictInt(json.Number("-9223372036854775808")); !ok || v != math.MinInt64 {
		t.Fatalf("StrictInt(MinInt64) = (%d, %v), want (%d, true)", v, ok, int64(math.MinInt64))
	}
	if v, ok := StrictInt(json.Number("42.0")); !ok || v != 42 {
		t.Fatalf("StrictInt(42.0) = (%d, %v), want (42, true)", v, ok)
	}

	for _, ts := range []any{json.Number("1e30"), "1e30", float64(1e30), math.MaxFloat64} {
		if got := ParseTS(ts); got != 0 {
			t.Fatalf("ParseTS(%#v) = %d, want 0", ts, got)
		}
	}
}

func TestScannerSurvivesNegativeAndOverflowTokensAcrossAllRuntimes(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

	// 1. Codex file: valid step, then negative output_tokens, then overflow ttft, then valid step.
	codexPath := filepath.Join(home, ".codex", "sessions", "2026", "12", "27", "mixed.jsonl")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatalf("mkdir codex: %v", err)
	}
	codexLines := strings.Join([]string{
		`{"type":"session_meta","timestamp":"2026-12-27T12:00:00Z","payload":{"id":"s-mix"}}`,
		`{"type":"turn_context","timestamp":"2026-12-27T12:00:00Z","payload":{"turn_id":"t1","model":"gpt-mix","effort":"high"}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:01Z","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":100,"reasoning_output_tokens":20},"total_token_usage":{"output_tokens":100,"reasoning_output_tokens":20}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:02Z","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":-5,"reasoning_output_tokens":-1},"total_token_usage":{"output_tokens":95,"reasoning_output_tokens":19}}}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:03Z","payload":{"type":"task_complete","turn_id":"t1","time_to_first_token_ms":9000000000000}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:04Z","payload":{"type":"token_count","info":{"last_token_usage":{"output_tokens":50,"reasoning_output_tokens":10},"total_token_usage":{"output_tokens":150,"reasoning_output_tokens":30}}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(codexPath, []byte(codexLines), 0o600); err != nil {
		t.Fatalf("write codex: %v", err)
	}
	_ = os.Chtimes(codexPath, now, now)

	// 2. Claude file: valid turn, then negative/overflow usage, then valid turn.
	claudePath := filepath.Join(home, ".claude", "projects", "proj-a", "sess.jsonl")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o700); err != nil {
		t.Fatalf("mkdir claude: %v", err)
	}
	claudeLines := strings.Join([]string{
		`{"type":"assistant","sessionId":"cs-1","requestId":"r1","timestamp":"2026-12-27T12:01:00Z","message":{"id":"m1","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"output_tokens":80}}}`,
		`{"type":"assistant","sessionId":"cs-1","requestId":"r2","timestamp":"2026-12-27T12:01:01Z","message":{"id":"m2","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"bad"}],"usage":{"output_tokens":-9,"output_tokens_details":{"thinking_tokens":9000000000000}}}}`,
		`{"type":"assistant","sessionId":"cs-1","requestId":"r3","timestamp":"2026-12-27T12:01:02Z","message":{"id":"m3","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"ok2"}],"usage":{"output_tokens":40}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(claudePath, []byte(claudeLines), 0o600); err != nil {
		t.Fatalf("write claude: %v", err)
	}
	_ = os.Chtimes(claudePath, now, now)

	// 3. Antigravity file: valid step, then negative output_tokens, then valid step.
	agyPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agyPath), 0o700); err != nil {
		t.Fatalf("mkdir agy: %v", err)
	}
	agyLines := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","status":"DONE","step_index":1,"created_at":"2026-12-27T12:02:00Z","model":"gemini-test-high","output_tokens":60}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","step_index":2,"created_at":"2026-12-27T12:02:01Z","model":"gemini-test-high","output_tokens":-12}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","step_index":3,"created_at":"2026-12-27T12:02:02Z","model":"gemini-test-high","output_tokens":30}`,
	}, "\n") + "\n"
	if err := os.WriteFile(agyPath, []byte(agyLines), 0o600); err != nil {
		t.Fatalf("write agy: %v", err)
	}
	_ = os.Chtimes(agyPath, now, now)

	res, err := RunLocalScan(home, stateDir, DefaultParsers(), now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("RunLocalScan: %v", err)
	}

	byRuntime := map[string]AggRow{}
	for _, r := range res.Snapshot.Rows {
		byRuntime[r.Runtime] = r
		if !r.Counters.Valid() {
			t.Fatalf("emitted row has invalid counters: %+v", r)
		}
	}
	if byRuntime[RuntimeCodex].Steps != 2 || byRuntime[RuntimeCodex].Out != 150 {
		t.Fatalf("Codex valid steps lost around bad token record: %+v", byRuntime[RuntimeCodex])
	}
	if byRuntime[RuntimeClaudeCode].Steps != 3 || byRuntime[RuntimeClaudeCode].Out != 120 {
		t.Fatalf("Claude valid steps/outputs lost around bad token record: %+v", byRuntime[RuntimeClaudeCode])
	}
	if byRuntime[RuntimeAntigravity].Steps != 3 || byRuntime[RuntimeAntigravity].Out != 90 {
		t.Fatalf("Antigravity valid steps/outputs lost around bad token record: %+v", byRuntime[RuntimeAntigravity])
	}

	// Also verify scanner itself skips an invalid-counter emission from any parser without wedging the file.
	home2 := t.TempDir()
	state2 := filepath.Join(home2, "state")
	p2 := filepath.Join(home2, ".codex", "sessions", "2026", "12", "27", "custom.jsonl")
	if err := os.MkdirAll(filepath.Dir(p2), 0o700); err != nil {
		t.Fatalf("mkdir custom: %v", err)
	}
	atMs := now.UnixMilli()
	customLines := strings.Join([]string{
		`{"id":1,"out":10}`,
		`{"id":2,"out":-5}`,
		`{"id":3,"out":20}`,
	}, "\n") + "\n"
	if err := os.WriteFile(p2, []byte(customLines), 0o600); err != nil {
		t.Fatalf("write custom: %v", err)
	}
	_ = os.Chtimes(p2, now, now)
	customParsers := map[string]ParserFunc{
		RuntimeCodex: func(rec map[string]any, _ map[string]any, emit EmitFunc) {
			id, _ := StrictInt(rec["id"])
			out, _ := StrictInt(rec["out"])
			emit(intToStr(id), atMs, "custom", "high", Counters{Steps: 1, OutN: 1, Out: out})
		},
	}
	res2, err := RunLocalScan(home2, state2, customParsers, now, "UTC", DefaultChunk)
	if err != nil {
		t.Fatalf("custom scan: %v", err)
	}
	if res2.Steps != 2 || res2.Errors != 1 {
		t.Fatalf("expected 2 valid steps and 1 bad-counter error without aborting file, got steps=%d errors=%d", res2.Steps, res2.Errors)
	}
}

func TestClaudeZeroMsIntervalAndStreamingReasoningRecovery(t *testing.T) {
	t.Run("zero-ms request interval does not corrupt estimate TPS", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeRequest("req-zero", 1), st, sink.emit)
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "text", "text": "fast"}}, 1, "req-zero", "msg-zero", "end_turn", "claude-test", "high", nil, 500), st, sink.emit)
		c := sink.orderedRows()[0].Counters
		if c.EstimateN != 0 || c.EstimateTokens != 0 || c.EstimateMs != 0 {
			t.Fatalf("0ms elapsed interval must not produce estimate sample: %+v", c)
		}
	})

	t.Run("streaming interim zero thinking_tokens recovers when final fragment reports real count", func(t *testing.T) {
		st := map[string]any{"file": "f"}
		sink := newUpsertSink()
		ParseClaude(claudeRequest("req-stream", 0), st, sink.emit)
		// Fragment 0: thinking block with interim streaming thinking_tokens=0.
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "thinking", "thinking": "step by step"}}, 1, "req-stream", "msg-stream", "", "claude-test", "high", 0, 10), st, sink.emit)
		// Fragment 1: final text block with real thinking_tokens=4500.
		ParseClaude(claudeAssistant(1, []any{map[string]any{"type": "text", "text": "answer"}}, 2, "req-stream", "msg-stream", "end_turn", "claude-test", "high", 4500, 4800), st, sink.emit)

		c := sink.orderedRows()[0].Counters
		if c.ReasonN != 1 || c.Active != 1 || c.Reason != 4500 || c.Long4 != 1 || c.VisibleN != 1 || c.Visible != 1 {
			t.Fatalf("final non-zero thinking_tokens must not stay suppressed by interim zero fragment: %+v", c)
		}
	})
}

func TestAntigravityNullOutputFallbackUpdatedAtAndNumericTimestampKeys(t *testing.T) {
	st := map[string]any{"file": "f"}
	sink := newUpsertSink()

	// Explicit null output_tokens should fall back to usage.output_tokens, and missing created_at falls back to updated_at.
	ParseAntigravity(map[string]any{
		"type":          "PLANNER_RESPONSE",
		"status":        "DONE",
		"step_index":    1,
		"updated_at":    isoSec(5, 0),
		"model":         "gemini-pro-high",
		"output_tokens": nil,
		"usage":         map[string]any{"output_tokens": 321},
	}, st, sink.emit)

	// Two steps without step_index using distinct numeric epoch timestamps must not collide on one anonymous key.
	ParseAntigravity(map[string]any{
		"type":          "PLANNER_RESPONSE",
		"status":        "DONE",
		"created_at":    json.Number("1767225610000"),
		"model":         "gemini-pro-high",
		"output_tokens": 100,
	}, st, sink.emit)
	ParseAntigravity(map[string]any{
		"type":          "PLANNER_RESPONSE",
		"status":        "DONE",
		"created_at":    json.Number("1767225620000"),
		"model":         "gemini-pro-high",
		"output_tokens": 200,
	}, st, sink.emit)

	rows := sink.orderedRows()
	if len(rows) != 3 {
		t.Fatalf("expected 3 distinct antigravity rows, got %d (%+v)", len(rows), rows)
	}
	if rows[0].At == 0 || rows[0].Counters.OutN != 1 || rows[0].Counters.Out != 321 {
		t.Fatalf("expected updated_at and usage.output_tokens fallback, got %+v", rows[0])
	}
	if rows[1].Counters.Out != 100 || rows[2].Counters.Out != 200 {
		t.Fatalf("numeric created_at steps collided: %+v", rows[1:])
	}
}

func TestOffsetLocationRejectsMalformedStringsAndNodeSnapshotRespectsTimezone(t *testing.T) {
	for _, bad := range []string{"UTC+8x", "UTC+-1", "UTC+08:-3", "UTC+01x2", "UTC++1:00", "+-01:00"} {
		if _, name, ok := offsetLocation(bad); ok {
			t.Fatalf("offsetLocation(%q) unexpectedly accepted as %q", bad, name)
		}
	}

	now := time.Date(2026, 12, 27, 1, 30, 0, 0, time.UTC)
	home := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "node-tz")
	writeCodexSample(t, home, "2026-12-27T01:00:00Z", "s-tz", "model-tz", "high", 100, 0, 500)

	w := newNodeWorker(home, dataDir, configSpec{Timezone: "UTC"})
	w.now = func() time.Time { return now }

	raw1, err := w.rpc(context.Background(), "sync", []byte(`{"timezone":"UTC"}`))
	if err != nil {
		t.Fatalf("sync UTC: %v", err)
	}
	snap1 := raw1.(*Snapshot)
	if snap1.Zone != "UTC" || snap1.Today != "2026-12-27" {
		t.Fatalf("unexpected UTC snapshot: zone=%q today=%q", snap1.Zone, snap1.Today)
	}

	raw2, err := w.rpc(context.Background(), "snapshot", []byte(`{"timezone":"UTC-08:00"}`))
	if err != nil {
		t.Fatalf("snapshot UTC-08:00: %v", err)
	}
	snap2 := raw2.(*Snapshot)
	if snap2.Zone != "UTC-08:00" || snap2.Today != "2026-12-26" {
		t.Fatalf("vitals.snapshot ignored requested timezone: zone=%q today=%q", snap2.Zone, snap2.Today)
	}
}

func TestDetectLocalIANANameRespectsExplicitTZ(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("FallbackProbe", -5*3600)
	defer func() { time.Local = oldLocal }()

	alwaysCases := []struct {
		name string
		tz   string
		want string
	}{
		{name: "bare UTC", tz: "UTC", want: "UTC"},
		{name: "colon UTC", tz: ":UTC", want: "UTC"},
		{name: "colon zoneinfo UTC", tz: ":/usr/share/zoneinfo/UTC", want: "UTC"},
		{name: "relative colon zoneinfo UTC", tz: ":zoneinfo/UTC", want: "UTC"},
		{name: "colon only", tz: ":", want: ""},
		{name: "bare Local", tz: "Local", want: ""},
		{name: "bare lowercase local", tz: "local", want: ""},
		{name: "colon Local", tz: ":Local", want: ""},
		{name: "colon lowercase local", tz: ":local", want: ""},
		{name: "colon zoneinfo Local", tz: ":/usr/share/zoneinfo/Local", want: ""},
		{name: "colon zoneinfo empty tail", tz: ":/usr/share/zoneinfo/", want: ""},
		{name: "colon nonexistent path", tz: ":/nonexistent", want: ""},
		{name: "colon invalid zone", tz: ":Invalid/Zone", want: ""},
		{name: "bare invalid zone", tz: "Invalid/Zone", want: ""},
		{name: "POSIX fixed offset", tz: "CST-8", want: ""},
		{name: "double colon UTC", tz: "::UTC", want: ""},
		{name: "colon space UTC", tz: ": UTC", want: ""},
	}
	for _, tc := range alwaysCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TZ", tc.tz)
			if got := detectLocalIANAName(); got != tc.want {
				t.Fatalf("detectLocalIANAName() with TZ=%q = %q, want %q", tc.tz, got, tc.want)
			}
		})
	}

	t.Run("resolveLocationAt handles colon UTC and invalid colon TZ", func(t *testing.T) {
		winterNow := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

		t.Setenv("TZ", ":UTC")
		if _, zone := resolveLocationAt("", winterNow); zone != "UTC" {
			t.Fatalf("resolveLocationAt with TZ=:UTC zone = %q, want UTC", zone)
		}

		t.Setenv("TZ", ":/nonexistent")
		if _, zone := resolveLocationAt("", winterNow); zone != "UTC-05:00" {
			t.Fatalf("resolveLocationAt with TZ=:/nonexistent zone = %q, want UTC-05:00", zone)
		}
	})

	t.Run("IANA colon and path forms", func(t *testing.T) {
		if _, err := time.LoadLocation("America/New_York"); err != nil {
			t.Skipf("America/New_York tzdata unavailable: %v", err)
		}
		if _, err := time.LoadLocation("Asia/Shanghai"); err != nil {
			t.Skipf("Asia/Shanghai tzdata unavailable: %v", err)
		}

		ianaCases := []struct {
			name string
			tz   string
			want string
		}{
			{name: "colon America/New_York", tz: ":America/New_York", want: "America/New_York"},
			{name: "bare America/New_York", tz: "America/New_York", want: "America/New_York"},
			{name: "colon zoneinfo America/New_York", tz: ":/usr/share/zoneinfo/America/New_York", want: "America/New_York"},
			{name: "relative colon zoneinfo America/New_York", tz: ":zoneinfo/America/New_York", want: "America/New_York"},
			{name: "colon zoneinfo Asia/Shanghai", tz: ":/usr/share/zoneinfo/Asia/Shanghai", want: "Asia/Shanghai"},
			{name: "colon Asia/Shanghai", tz: ":Asia/Shanghai", want: "Asia/Shanghai"},
			{name: "trimmed colon America/New_York", tz: "  :America/New_York  ", want: "America/New_York"},
			{name: "double colon America/New_York", tz: "::America/New_York", want: ""},
			{name: "leading slash without zoneinfo", tz: ":/America/New_York", want: ""},
			{name: "colon zoneinfo invalid zone", tz: ":/usr/share/zoneinfo/Invalid/Zone", want: ""},
		}
		for _, tc := range ianaCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("TZ", tc.tz)
				if got := detectLocalIANAName(); got != tc.want {
					t.Fatalf("detectLocalIANAName() with TZ=%q = %q, want %q", tc.tz, got, tc.want)
				}
			})
		}

		t.Run("resolveLocationAt preserves DST for colon-prefixed TZ", func(t *testing.T) {
			t.Setenv("TZ", ":America/New_York")
			winterNow := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
			loc, zone := resolveLocationAt("", winterNow)
			if zone != "America/New_York" {
				t.Fatalf("resolveLocationAt with TZ=:America/New_York zone = %q, want America/New_York", zone)
			}
			winterAt := time.Date(2026, 1, 15, 4, 30, 0, 0, time.UTC) // 2026-01-14 23:30 EST (-05:00)
			summerAt := time.Date(2026, 7, 15, 4, 30, 0, 0, time.UTC) // 2026-07-15 00:30 EDT (-04:00)
			if got := winterAt.In(loc).Format("2006-01-02"); got != "2026-01-14" {
				t.Fatalf("winter date in %s = %q, want 2026-01-14", zone, got)
			}
			if got := summerAt.In(loc).Format("2006-01-02"); got != "2026-07-15" {
				t.Fatalf("summer date in %s = %q, want 2026-07-15 (must not degrade to fixed offset)", zone, got)
			}
		})
	})
}

func TestCodexTaskCompleteInheritsCurrentTurnWhenTurnIDOmitted(t *testing.T) {
	lines := []string{
		`{"type":"session_meta","timestamp":"2026-12-27T12:00:00Z","payload":{"id":"s-turn"}}`,
		`{"type":"turn_context","timestamp":"2026-12-27T12:00:00Z","payload":{"turn_id":"t-alpha","model":"gpt-test","effort":"high"}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:01Z","payload":{"type":"task_complete","time_to_first_token_ms":300}}`,
		`{"type":"turn_context","timestamp":"2026-12-27T12:00:02Z","payload":{"turn_id":"t-beta","model":"gpt-test","effort":"high"}}`,
		`{"type":"event_msg","timestamp":"2026-12-27T12:00:03Z","payload":{"type":"task_complete","time_to_first_token_ms":700}}`,
	}
	st := map[string]any{"file": "f"}
	sink := newUpsertSink()
	for _, line := range lines {
		ParseCodex(mustDecodeJSONLine(t, line), st, sink.emit)
	}
	if len(sink.rows) != 2 {
		t.Fatalf("expected 2 distinct TTFT facts inheriting current turn, got %d", len(sink.rows))
	}
}

func TestWebBundleManifestHashesMatchFiles(t *testing.T) {
	var parsed struct {
		Contributes struct {
			UI []struct {
				ID        string `json:"id"`
				WebBundle *struct {
					Tier  string `json:"tier"`
					Files []struct {
						Path   string `json:"path"`
						SHA256 string `json:"sha256"`
						Bytes  int    `json:"bytes"`
					} `json:"files"`
				} `json:"web_bundle"`
			} `json:"ui"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	checked := 0
	for _, ui := range parsed.Contributes.UI {
		if ui.WebBundle == nil {
			continue
		}
		for _, f := range ui.WebBundle.Files {
			diskPath := filepath.Join("web", ui.WebBundle.Tier, ui.ID, filepath.FromSlash(f.Path))
			raw, err := os.ReadFile(diskPath)
			if err != nil {
				t.Fatalf("read %s: %v", diskPath, err)
			}
			sum := sha256.Sum256(raw)
			gotHash := hex.EncodeToString(sum[:])
			if gotHash != f.SHA256 || len(raw) != f.Bytes {
				t.Fatalf("manifest mismatch for %s: got (%s, %d bytes), manifest has (%s, %d bytes)",
					f.Path, gotHash, len(raw), f.SHA256, f.Bytes)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatalf("expected at least one web bundle file in manifest")
	}
}

func TestParserStateSanitizesSecretsAndEmailsBeforePersisting(t *testing.T) {
	secrets := []string{"sk-secret-token-123", "user@example.com", "0123456789abcdef0123456789"}

	// Codex parser state must never retain raw secret/email model or effort strings.
	stCodex := map[string]any{"file": "f"}
	sink := newUpsertSink()
	for _, s := range secrets {
		ParseCodex(codexSessionMeta("sess-sec"), stCodex, sink.emit)
		ParseCodex(codexTurnContext("t1", s, s), stCodex, sink.emit)
	}
	blobCodex, _ := json.Marshal(stCodex)
	for _, s := range secrets {
		if strings.Contains(string(blobCodex), s) {
			t.Fatalf("codex state leaked %q: %s", s, string(blobCodex))
		}
	}

	// Claude parser state must never retain raw secret/email model or effort strings.
	stClaude := map[string]any{"file": "f"}
	for i, s := range secrets {
		req := claudeRequest("r-"+intToStr(int64(i)), i)
		req["params"] = map[string]any{"model": s, "output_config": map[string]any{"effort": s}}
		ParseClaude(req, stClaude, sink.emit)
		ParseClaude(claudeAssistant(0, []any{map[string]any{"type": "text", "text": "ok"}}, i+1, "r-"+intToStr(int64(i)), "m-"+intToStr(int64(i)), "end_turn", s, s, nil, 10), stClaude, sink.emit)
	}
	blobClaude, _ := json.Marshal(stClaude)
	for _, s := range secrets {
		if strings.Contains(string(blobClaude), s) {
			t.Fatalf("claude state leaked %q: %s", s, string(blobClaude))
		}
	}

	// Antigravity pending state must never retain raw secret/email model strings.
	stAgy := map[string]any{"file": "f"}
	for i, s := range secrets {
		ParseAntigravity(map[string]any{
			"type":          "PLANNER_RESPONSE",
			"status":        "DONE",
			"step_index":    i + 1,
			"created_at":    isoSec(i+1, 0),
			"model":         s + "-high",
			"output_tokens": 10,
			"tool_calls":    []any{map[string]any{"name": "Tool"}},
		}, stAgy, sink.emit)
	}
	blobAgy, _ := json.Marshal(stAgy)
	for _, s := range secrets {
		if strings.Contains(string(blobAgy), s) {
			t.Fatalf("antigravity state leaked %q: %s", s, string(blobAgy))
		}
	}
}
