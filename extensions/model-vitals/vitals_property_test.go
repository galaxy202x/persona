package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMultiEnginePipelineInvariantsAcrossSeeds runs a 16-seed bounded property suite over
// Codex, Claude Code, and Antigravity JSONL streams, verifying counter validity, logical
// ratio bounds, cross-file deduplication, idempotent rescan, multi-machine merge conservation,
// DST/fixed-offset timezone bucketing, and privacy boundaries.
func TestMultiEnginePipelineInvariantsAcrossSeeds(t *testing.T) {
	const numSeeds = 16

	baseTimes := []time.Time{
		time.Date(2026, 3, 9, 4, 30, 0, 0, time.UTC),   // across US spring-forward DST
		time.Date(2026, 11, 2, 5, 30, 0, 0, time.UTC),  // across US fall-back DST
		time.Date(2026, 12, 27, 7, 30, 0, 0, time.UTC), // near midnight in UTC-08:00
		time.Date(2026, 7, 15, 23, 55, 0, 0, time.UTC), // near midnight in UTC and UTC+05:30
	}
	zones := []string{"UTC", "UTC-08:00", "UTC+05:30"}
	for _, iana := range []string{"America/New_York", "Asia/Tokyo"} {
		if _, err := time.LoadLocation(iana); err == nil {
			zones = append(zones, iana)
		}
	}
	models := []string{"gpt-5-codex", "claude-sonnet-4", "gemini-pro", "claude@20261220", "sk-canary-secret999", "canary@example.org"}
	efforts := []string{"low", "medium", "high", "xhigh", "max", "invalid-effort"}

	// Post-invocation anti-vacuity counters asserted at the end of all seeds.
	var (
		seedsRun          int
		codexSteps        int64
		claudeSteps       int64
		agySteps          int64
		badLinesObserved  int64
		dedupChecks       int
		toolOverlapHits   int64
		reasoningActive   int64
		estimateSamples   int64
		multiMachineRows  int
		distinctTimezones = map[string]bool{}
	)

	const (
		canaryPrompt  = "CANARY_SECRET_PROMPT_NEVER_LEAK"
		canarySecret  = "sk-canary-secret999"
		canaryEmail   = "canary@example.org"
		canarySession = "raw-canary-session-identifier"
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+17))
		now := baseTimes[int(seed-1)%len(baseTimes)]
		tz := zones[int(seed-1)%len(zones)]
		loc, resolvedZone := resolveLocationAt(tz, now)
		distinctTimezones[resolvedZone] = true

		homeA := t.TempDir()
		homeB := t.TempDir()
		stateA := filepath.Join(t.TempDir(), "state-a")
		stateB := filepath.Join(t.TempDir(), "state-b")

		writeMachineTraces := func(home, machineTag string) {
			// --- Codex trace ---
			codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "27")
			if err := os.MkdirAll(codexDir, 0o700); err != nil {
				t.Fatalf("seed %d mkdir codex: %v", seed, err)
			}
			var codexBuf bytes.Buffer
			useNumericID := rng.IntN(2) == 0
			var sessID any = fmt.Sprintf("%s-%s-%d", canarySession, machineTag, seed)
			if useNumericID {
				sessID = int64(seed*1000 + uint64(len(machineTag)))
			}
			writeJSONL(&codexBuf, map[string]any{
				"type":      "session_meta",
				"timestamp": now.Add(-2 * time.Hour).Format(time.RFC3339Nano),
				"payload":   map[string]any{"id": sessID, "session_id": sessID},
			})

			var cumOut, cumReason, cumIn int64
			codexCount := 3 + rng.IntN(4)
			for i := 0; i < codexCount; i++ {
				evTime := now.Add(-time.Duration(90-i*10) * time.Minute)
				model := models[rng.IntN(len(models))]
				effort := efforts[rng.IntN(len(efforts))]
				var turnID any = fmt.Sprintf("turn-%s-%d-%d", machineTag, seed, i)
				if useNumericID {
					turnID = int64(100 + i)
				}
				writeJSONL(&codexBuf, map[string]any{
					"type":      "turn_context",
					"timestamp": evTime.Format(time.RFC3339Nano),
					"payload":   map[string]any{"turn_id": turnID, "model": model, "effort": effort},
				})
				writeJSONL(&codexBuf, map[string]any{
					"type":      "event_msg",
					"timestamp": evTime.Add(-3 * time.Second).Format(time.RFC3339Nano),
					"payload":   map[string]any{"type": "task_started", "turn_id": turnID},
				})

				// Emit 0..3 tool calls including deliberate overlap and duplicate item_completed.
				nTools := rng.IntN(4)
				if i == 0 {
					nTools = 2 // guarantee overlapping multi-tool coverage
				}
				baseToolMs := evTime.Add(-2 * time.Second).UnixMilli()
				for ti := 0; ti < nTools; ti++ {
					var itemID any = fmt.Sprintf("item-%d-%d", i, ti)
					if useNumericID {
						itemID = int64(i*10 + ti + 1)
					}
					startMs := baseToolMs + int64(ti*100)
					endMs := startMs + 400
					rec := map[string]any{
						"type":      "event_msg",
						"timestamp": evTime.Add(-1 * time.Second).Format(time.RFC3339Nano),
						"payload": map[string]any{
							"type":            "item_completed",
							"turn_id":         turnID,
							"started_at_ms":   startMs,
							"completed_at_ms": endMs,
							"item":            map[string]any{"type": "CommandExecution", "id": itemID, "prompt": canaryPrompt},
						},
					}
					writeJSONL(&codexBuf, rec)
					if ti == 0 {
						// Duplicate item_completed must be deduplicated.
						writeJSONL(&codexBuf, rec)
					}
				}

				outTok := int64(20 + rng.IntN(500))
				reasonTok := int64(0)
				if i == 0 || rng.IntN(2) == 0 {
					reasonTok = int64(100 + rng.IntN(9000))
				}
				cumIn += 100
				cumOut += outTok
				cumReason += reasonTok
				tokRec := map[string]any{
					"type":      "event_msg",
					"timestamp": evTime.Format(time.RFC3339Nano),
					"payload": map[string]any{
						"type":    "token_count",
						"turn_id": turnID,
						"info": map[string]any{
							"last_token_usage": map[string]any{
								"input_tokens":            100,
								"output_tokens":           outTok,
								"reasoning_output_tokens": reasonTok,
								"total_tokens":            100 + outTok,
							},
							"total_token_usage": map[string]any{
								"input_tokens":            cumIn,
								"output_tokens":           cumOut,
								"reasoning_output_tokens": cumReason,
								"total_tokens":            cumIn + cumOut,
							},
						},
					},
				}
				writeJSONL(&codexBuf, tokRec)
				// Duplicate refresh must be deduplicated.
				writeJSONL(&codexBuf, tokRec)

				// Inject adversarial malformed JSON, non-UTF-8 bytes, and negative/overflow tokens.
				if i == 1 {
					codexBuf.WriteString("{malformed-\xff\xfe-json\n")
					writeJSONL(&codexBuf, map[string]any{
						"type":      "event_msg",
						"timestamp": evTime.Format(time.RFC3339Nano),
						"payload": map[string]any{
							"type": "token_count",
							"info": map[string]any{
								"last_token_usage":  map[string]any{"output_tokens": -42, "reasoning_output_tokens": -7},
								"total_token_usage": map[string]any{"output_tokens": cumOut + 1},
							},
						},
					})
					writeJSONL(&codexBuf, map[string]any{
						"type":      "event_msg",
						"timestamp": evTime.Format(time.RFC3339Nano),
						"payload": map[string]any{
							"type":                   "task_complete",
							"turn_id":                turnID,
							"time_to_first_token_ms": int64(MaxCounterVal + 999),
						},
					})
				}

				if i == 0 || rng.IntN(2) == 0 {
					writeJSONL(&codexBuf, map[string]any{
						"type":      "event_msg",
						"timestamp": evTime.Add(500 * time.Millisecond).Format(time.RFC3339Nano),
						"payload": map[string]any{
							"type":                   "task_complete",
							"turn_id":                turnID,
							"time_to_first_token_ms": int64(250 + rng.IntN(2000)),
						},
					})
				}
			}
			// Trailing incomplete line without newline must remain unread without error.
			codexBuf.WriteString(`{"type":"event_msg","partial":true`)

			codexFile := filepath.Join(codexDir, "rollout-"+machineTag+".jsonl")
			if err := os.WriteFile(codexFile, codexBuf.Bytes(), 0o600); err != nil {
				t.Fatalf("seed %d write codex: %v", seed, err)
			}
			_ = os.Chtimes(codexFile, now, now)
			// Handoff copy in archived_sessions with the same events must dedup cleanly.
			archDir := filepath.Join(home, ".codex", "archived_sessions")
			if err := os.MkdirAll(archDir, 0o700); err != nil {
				t.Fatalf("seed %d mkdir archived: %v", seed, err)
			}
			archFile := filepath.Join(archDir, "handoff-"+machineTag+".jsonl")
			if err := os.WriteFile(archFile, codexBuf.Bytes(), 0o600); err != nil {
				t.Fatalf("seed %d write archived: %v", seed, err)
			}
			_ = os.Chtimes(archFile, now, now)

			// --- Claude Code trace ---
			claudeDir := filepath.Join(home, ".claude", "projects", "proj-"+machineTag)
			if err := os.MkdirAll(claudeDir, 0o700); err != nil {
				t.Fatalf("seed %d mkdir claude: %v", seed, err)
			}
			var claudeBuf bytes.Buffer
			claudeCount := 2 + rng.IntN(3)
			for i := 0; i < claudeCount; i++ {
				evTime := now.Add(-time.Duration(60-i*12) * time.Minute)
				reqID := fmt.Sprintf("req-%s-%d-%d", machineTag, seed, i)
				msgID := fmt.Sprintf("msg-%s-%d-%d", machineTag, seed, i)
				sess := fmt.Sprintf("%s-claude-%s-%d", canarySession, machineTag, seed)
				model := models[rng.IntN(len(models))]
				effort := efforts[rng.IntN(len(efforts))]

				writeJSONL(&claudeBuf, map[string]any{
					"type":      "api-request",
					"sessionId": sess,
					"id":        reqID,
					"timestamp": evTime.Format(time.RFC3339Nano),
					"params": map[string]any{
						"model":         model,
						"output_config": map[string]any{"effort": effort},
					},
				})
				// First turn uses 0ms delta on fragment 0 then 2s on fragment 1 with recovered thinking_tokens.
				frag0Time := evTime
				if i > 0 {
					frag0Time = evTime.Add(time.Duration(rng.IntN(3)) * time.Second)
				}
				writeJSONL(&claudeBuf, map[string]any{
					"type":       "assistant",
					"sessionId":  sess,
					"requestRef": reqID,
					"timestamp":  frag0Time.Format(time.RFC3339Nano),
					"message": map[string]any{
						"id":    msgID,
						"model": model,
						"content": []any{
							map[string]any{"type": "thinking", "thinking": canaryPrompt},
						},
						"usage": map[string]any{
							"output_tokens":         50 + rng.IntN(200),
							"output_tokens_details": map[string]any{"thinking_tokens": 0},
						},
					},
				})
				if i == 0 {
					// Recover reasoning tokens on second fragment.
					writeJSONL(&claudeBuf, map[string]any{
						"type":       "assistant",
						"sessionId":  sess,
						"requestRef": reqID,
						"timestamp":  evTime.Add(2 * time.Second).Format(time.RFC3339Nano),
						"message": map[string]any{
							"id":          msgID,
							"model":       model,
							"stop_reason": "end_turn",
							"content":     []any{map[string]any{"type": "text", "text": canaryPrompt}},
							"usage": map[string]any{
								"output_tokens":         4500,
								"output_tokens_details": map[string]any{"thinking_tokens": 4100},
							},
						},
					})
				}
				// Inject negative output_tokens and synthetic record (must never poison or crash).
				writeJSONL(&claudeBuf, map[string]any{
					"type":       "assistant",
					"sessionId":  sess,
					"requestRef": reqID,
					"timestamp":  evTime.Add(3 * time.Second).Format(time.RFC3339Nano),
					"message": map[string]any{
						"id":      msgID,
						"model":   model,
						"content": []any{},
						"usage":   map[string]any{"output_tokens": -99, "output_tokens_details": map[string]any{"thinking_tokens": -1}},
					},
				})
				writeJSONL(&claudeBuf, map[string]any{
					"type":      "assistant",
					"sessionId": sess,
					"timestamp": evTime.Format(time.RFC3339Nano),
					"message":   map[string]any{"id": "synth", "model": "<synthetic>", "content": []any{}},
				})
			}
			claudeFile := filepath.Join(claudeDir, "session.jsonl")
			if err := os.WriteFile(claudeFile, claudeBuf.Bytes(), 0o600); err != nil {
				t.Fatalf("seed %d write claude: %v", seed, err)
			}
			_ = os.Chtimes(claudeFile, now, now)

			// --- Antigravity trace ---
			agyDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-"+machineTag, ".system_generated", "logs")
			if err := os.MkdirAll(agyDir, 0o700); err != nil {
				t.Fatalf("seed %d mkdir agy: %v", seed, err)
			}
			var agyBuf bytes.Buffer
			agyCount := 2 + rng.IntN(3)
			for i := 0; i < agyCount; i++ {
				evTime := now.Add(-time.Duration(40-i*8) * time.Minute)
				model := "gemini-pro-" + []string{"low", "medium", "high", "xhigh"}[rng.IntN(4)]
				stepType := "PLANNER_RESPONSE"
				status := "DONE"
				if i%2 == 1 {
					stepType = "CORTEX_STEP_TYPE_PLANNER_RESPONSE"
					status = "CORTEX_STEP_STATUS_FINISHED"
				}
				rec := map[string]any{
					"type":       stepType,
					"status":     status,
					"step_index": i + 1,
					"model":      model,
					"thinking":   canaryPrompt,
					"tool_calls": []any{map[string]any{"name": "Read"}, map[string]any{"name": "Edit"}},
				}
				if i == 0 {
					rec["updated_at"] = evTime.Format(time.RFC3339Nano)
					rec["output_tokens"] = nil
					rec["usage"] = map[string]any{"output_tokens": 120 + rng.IntN(300)}
				} else {
					rec["created_at"] = evTime.UnixMilli()
					rec["output_tokens"] = 80 + rng.IntN(300)
				}
				writeJSONL(&agyBuf, rec)
				writeJSONL(&agyBuf, map[string]any{
					"type":       "GENERIC",
					"status":     "DONE",
					"created_at": evTime.Add(3 * time.Second).Format(time.RFC3339Nano),
				})
				// Non-terminal running record must be ignored.
				writeJSONL(&agyBuf, map[string]any{
					"type":          "CORTEX_STEP_TYPE_PLANNER_RESPONSE",
					"status":        "CORTEX_STEP_STATUS_RUNNING",
					"step_index":    100 + i,
					"created_at":    evTime.Add(4 * time.Second).Format(time.RFC3339Nano),
					"model":         model,
					"output_tokens": 999,
				})
			}
			agyFile := filepath.Join(agyDir, "transcript.jsonl")
			if err := os.WriteFile(agyFile, agyBuf.Bytes(), 0o600); err != nil {
				t.Fatalf("seed %d write agy: %v", seed, err)
			}
			_ = os.Chtimes(agyFile, now, now)
		}

		writeMachineTraces(homeA, "a")
		writeMachineTraces(homeB, "b")

		sumA1, err := RunLocalScan(homeA, stateA, DefaultParsers(), now, tz, DefaultChunk)
		if err != nil {
			t.Fatalf("seed %d scan A1: %v", seed, err)
		}
		// Idempotent second scan with no file changes must read 0 bytes and keep identical rows.
		sumA2, err := RunLocalScan(homeA, stateA, DefaultParsers(), now, tz, DefaultChunk)
		if err != nil {
			t.Fatalf("seed %d scan A2: %v", seed, err)
		}
		if sumA2.Bytes != 0 {
			t.Fatalf("seed %d idempotent rescan read %d bytes, want 0", seed, sumA2.Bytes)
		}
		if sumA1.Steps != sumA2.Steps || len(sumA1.Snapshot.Rows) != len(sumA2.Snapshot.Rows) {
			t.Fatalf("seed %d idempotent rescan diverged: %+v vs %+v", seed, sumA1, sumA2)
		}
		dedupChecks++

		sumB, err := RunLocalScan(homeB, stateB, DefaultParsers(), now, tz, DefaultChunk)
		if err != nil {
			t.Fatalf("seed %d scan B: %v", seed, err)
		}

		// Privacy checks on state.gob and node snapshots.
		for _, checkPath := range []string{filepath.Join(stateA, "state.gob"), filepath.Join(stateB, "state.gob")} {
			rawGob, err := os.ReadFile(checkPath)
			if err != nil {
				t.Fatalf("seed %d read state.gob: %v", seed, err)
			}
			for _, secret := range []string{canaryPrompt, canarySecret, canaryEmail, canarySession} {
				if bytes.Contains(rawGob, []byte(secret)) {
					t.Fatalf("seed %d privacy leak in state.gob: found %q", seed, secret)
				}
			}
		}

		records := map[string]machineRecord{
			"m-a": {ID: "m-a", Name: "Machine A", SyncedAt: now, Snapshot: sumA1.Snapshot},
			"m-b": {ID: "m-b", Name: "Machine B", SyncedAt: now, Snapshot: sumB.Snapshot},
		}
		merged := mergeMachineSnapshots([]string{"m-a", "m-b"}, map[string]hubMachine{
			"m-a": {ID: "m-a", Name: "Machine A", Online: true},
			"m-b": {ID: "m-b", Name: "Machine B", Online: true},
		}, records, now, loc, resolvedZone)

		mergedJSON, err := json.Marshal(merged)
		if err != nil {
			t.Fatalf("seed %d marshal merged: %v", seed, err)
		}
		for _, secret := range []string{canaryPrompt, canarySecret, canaryEmail, canarySession} {
			if bytes.Contains(mergedJSON, []byte(secret)) {
				t.Fatalf("seed %d privacy leak in merged snapshot: found %q", seed, secret)
			}
		}

		// Verify all row invariants across per-node and merged snapshots.
		for _, snap := range []Snapshot{sumA1.Snapshot, sumB.Snapshot, merged} {
			assertSnapshotInvariants(t, seed, snap)
		}

		// Verify multi-machine conservation: additive sums and max Peak match sumA1 + sumB.
		expected := map[aggKey]Counters{}
		for _, snap := range []Snapshot{sumA1.Snapshot, sumB.Snapshot} {
			for _, r := range snap.Rows {
				k := aggKey{Date: r.Date, Runtime: r.Runtime, Model: r.Model, Effort: r.Effort}
				acc := expected[k]
				acc.Add(r.Counters)
				expected[k] = acc
			}
		}
		if len(merged.Rows) != len(expected) {
			t.Fatalf("seed %d merged row count %d != expected %d", seed, len(merged.Rows), len(expected))
		}
		for _, r := range merged.Rows {
			k := aggKey{Date: r.Date, Runtime: r.Runtime, Model: r.Model, Effort: r.Effort}
			want := expected[k]
			wantRow := AggRow{Date: k.Date, Runtime: k.Runtime, Model: k.Model, Effort: k.Effort, Counters: want}
			applyClaudePlaceholderGuard(&wantRow)
			if r.Counters != wantRow.Counters {
				t.Fatalf("seed %d merge conservation failed for %+v:\ngot:  %+v\nwant: %+v", seed, k, r.Counters, wantRow.Counters)
			}
			multiMachineRows++
			switch r.Runtime {
			case RuntimeCodex:
				codexSteps += r.Steps
			case RuntimeClaudeCode:
				claudeSteps += r.Steps
			case RuntimeAntigravity:
				agySteps += r.Steps
			}
			toolOverlapHits += r.Overlap
			reasoningActive += r.Active
			estimateSamples += r.EstimateN
		}
		badLinesObserved += merged.Errors
		seedsRun++
	}

	// Strict post-invocation anti-vacuity gates.
	if seedsRun != numSeeds {
		t.Fatalf("anti-vacuity: seedsRun=%d, want %d", seedsRun, numSeeds)
	}
	if len(distinctTimezones) < len(zones) {
		t.Fatalf("anti-vacuity: covered only %d timezones, want %d", len(distinctTimezones), len(zones))
	}
	if codexSteps == 0 || claudeSteps == 0 || agySteps == 0 {
		t.Fatalf("anti-vacuity: missing runtime coverage codex=%d claude=%d agy=%d", codexSteps, claudeSteps, agySteps)
	}
	if badLinesObserved == 0 || dedupChecks != numSeeds || toolOverlapHits == 0 || reasoningActive == 0 || estimateSamples == 0 || multiMachineRows == 0 {
		t.Fatalf("anti-vacuity: insufficient signal coverage bad=%d dedup=%d overlap=%d reasonActive=%d est=%d mergedRows=%d",
			badLinesObserved, dedupChecks, toolOverlapHits, reasoningActive, estimateSamples, multiMachineRows)
	}
	t.Logf("property coverage: seeds=%d zones=%d codexSteps=%d claudeSteps=%d agySteps=%d badLines=%d dedupChecks=%d overlaps=%d reasonActive=%d estSamples=%d mergedRows=%d",
		seedsRun, len(distinctTimezones), codexSteps, claudeSteps, agySteps, badLinesObserved, dedupChecks, toolOverlapHits, reasoningActive, estimateSamples, multiMachineRows)
}

func writeJSONL(buf *bytes.Buffer, obj map[string]any) {
	b, err := json.Marshal(obj)
	if err != nil {
		panic("marshal test record: " + err.Error())
	}
	buf.Write(b)
	buf.WriteByte('\n')
}

func assertSnapshotInvariants(t *testing.T, seed uint64, snap Snapshot) {
	t.Helper()
	if !isValidYMD(snap.Today) {
		t.Fatalf("seed %d invalid snapshot today %q", seed, snap.Today)
	}
	if strings.TrimSpace(snap.Zone) == "" {
		t.Fatalf("seed %d empty snapshot zone", seed)
	}
	if snap.Errors < 0 {
		t.Fatalf("seed %d negative errors %d", seed, snap.Errors)
	}
	for _, r := range snap.Rows {
		if !isValidYMD(r.Date) || r.Date > snap.Today {
			t.Fatalf("seed %d row date %q out of range (today=%q)", seed, r.Date, snap.Today)
		}
		c := r.Counters
		if !c.Valid() {
			t.Fatalf("seed %d invalid counters: %+v", seed, c)
		}
		if c.OutN > c.Steps {
			t.Fatalf("seed %d out_n=%d > steps=%d", seed, c.OutN, c.Steps)
		}
		if c.ReasonN > c.Steps || c.Active > c.ReasonN || c.Long4 > c.Active || c.Long8 > c.Long4 {
			t.Fatalf("seed %d reasoning invariant violated: %+v", seed, c)
		}
		if c.VisibleN > c.Steps || c.Visible > c.VisibleN {
			t.Fatalf("seed %d visible invariant violated: %+v", seed, c)
		}
		if c.ToolN > c.Steps || c.ToolSteps > c.ToolN || c.Multi > c.ToolSteps || c.TimedMulti > c.Multi || c.Overlap > c.TimedMulti || c.Peak > c.Tools {
			t.Fatalf("seed %d tool invariant violated: %+v", seed, c)
		}
		if c.EstimateN > 0 && c.EstimateMs <= 0 {
			t.Fatalf("seed %d estimate_n=%d with non-positive estimate_ms=%d", seed, c.EstimateN, c.EstimateMs)
		}
		if c.TTFTN > 0 && c.TTFTMs <= 0 {
			t.Fatalf("seed %d ttft_n=%d with non-positive ttft_ms=%d", seed, c.TTFTN, c.TTFTMs)
		}
		if r.Model != SafeLabel(r.Model, false) {
			t.Fatalf("seed %d unsanitized model label %q", seed, r.Model)
		}
		if r.Effort != SafeLabel(r.Effort, true) {
			t.Fatalf("seed %d unsanitized effort label %q", seed, r.Effort)
		}
		if _, err := strconv.Atoi(r.Date[:4]); err != nil {
			t.Fatalf("seed %d non-numeric year in %q", seed, r.Date)
		}
	}
}
