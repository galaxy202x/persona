package codemode

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestValidationAndBudgetFailuresDoNotLeakSlots(t *testing.T) {
	okCaller := CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	})

	t.Run("invokeRead_nil_caller_does_not_consume_call_slot", func(t *testing.T) {
		exec := NewExecutor(nil, testCatalog())
		out, err := exec.Execute(t.Context(), NewRequest(`try { tools.kb_search({}); } catch (e) { return {code: e.code}; }`))
		if err != nil || !out.OK() {
			t.Fatalf("Execute: err=%v out=%s", err, out.JSON())
		}
		if out.Calls() != 0 {
			t.Fatalf("nil caller consumed %d call slots, want 0", out.Calls())
		}
	})

	t.Run("invokeRead_invalid_args_does_not_consume_call_slot", func(t *testing.T) {
		var hostReads atomic.Int64
		exec := NewExecutor(CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			hostReads.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		}), testCatalog())
		r := &sandboxRun{ctx: t.Context(), exec: exec, maxCalls: 1, maxWrites: 1, maxInputBytes: DefaultMaxInputResultBytes}
		if _, code, msg := r.invokeRead("kb_search", map[string]any{"bad": math.NaN()}); code != "invalid_params" || msg == "" {
			t.Fatalf("invalid args = (%q, %q), want invalid_params", code, msg)
		}
		if r.callsUsed.Load() != 0 {
			t.Fatalf("invalid read args consumed %d call slots, want 0", r.callsUsed.Load())
		}
		if _, code, msg := r.invokeRead("kb_search", map[string]any{"q": "ok"}); code != "" || msg != "" {
			t.Fatalf("subsequent valid read failed after invalid args: code=%q msg=%q", code, msg)
		}
		if r.callsUsed.Load() != 1 || hostReads.Load() != 1 {
			t.Fatalf("callsUsed=%d hostReads=%d, want 1/1", r.callsUsed.Load(), hostReads.Load())
		}
	})

	t.Run("invokeWrite_oversized_args_does_not_consume_slots", func(t *testing.T) {
		var hookCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(), WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
			hookCalls.Add(1)
			return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
		})))
		// 70 KiB string passes JS export (MaxExportStringBytes = 256 KiB) and exceeds MaxArgsBytes (64 KiB).
		out, err := exec.Execute(t.Context(), NewRequest(`return requestWrite("todo_create", {title: "x".repeat(70000)}, "too big");`))
		if err != nil || out.OK() || !strings.Contains(string(out.JSON()), "invalid_params") {
			t.Fatalf("expected invalid_params for oversized write args: err=%v out=%s", err, out.JSON())
		}
		if hookCalls.Load() != 0 || out.WriteCalls() != 0 || out.Calls() != 0 {
			t.Fatalf("oversized write consumed slots: hook=%d writes=%d calls=%d, want 0/0/0",
				hookCalls.Load(), out.WriteCalls(), out.Calls())
		}
	})

	t.Run("invokeWrite_duplicate_write_does_not_consume_slots", func(t *testing.T) {
		var hookCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(), WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
			hookCalls.Add(1)
			return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
		})), WithMaxWrites(2))
		req := NewRequest(`
			requestWrite("todo_create", {title: "same"}, "first");
			requestWrite("todo_create", {title: "same"}, "dup");
		`)
		out, err := exec.Execute(t.Context(), req)
		if err != nil || out.OK() || !strings.Contains(string(out.JSON()), "duplicate_write") {
			t.Fatalf("expected duplicate_write: err=%v out=%s", err, out.JSON())
		}
		if hookCalls.Load() != 1 || out.WriteCalls() != 1 || out.Calls() != 1 {
			t.Fatalf("duplicate write consumed slots: hook=%d writes=%d calls=%d, want 1/1/1",
				hookCalls.Load(), out.WriteCalls(), out.Calls())
		}
	})

	t.Run("invokeWrite_call_budget_exhausted_does_not_leak_write_slot", func(t *testing.T) {
		var hookCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(), WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
			hookCalls.Add(1)
			return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
		})))
		req := NewRequest(`
			tools.kb_search({});
			requestWrite("todo_create", {title: "blocked"}, "no call budget");
		`).WithMaxCalls(1)
		out, err := exec.Execute(t.Context(), req)
		if err != nil || out.OK() || !strings.Contains(string(out.JSON()), "budget_exceeded") {
			t.Fatalf("expected budget_exceeded: err=%v out=%s", err, out.JSON())
		}
		if hookCalls.Load() != 0 || out.WriteCalls() != 0 || out.Calls() != 1 {
			t.Fatalf("call-budget exhaustion leaked write slot: hook=%d writes=%d calls=%d, want 0/0/1",
				hookCalls.Load(), out.WriteCalls(), out.Calls())
		}
	})

	t.Run("preparePlan_failures_preserve_planPrepared_and_write_slots", func(t *testing.T) {
		// 1. Call budget exhausted via public Execute API must not leak write slot.
		var planCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(),
			WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
				return WriteExecuted(json.RawMessage(`{}`)), nil
			})),
			WithPlanHook(PlanHookFunc(func(context.Context, PlanRequest) (PlanResult, error) {
				planCalls.Add(1)
				return PlanPrepared(json.RawMessage(`{"ok":true}`)), nil
			})),
		)
		req := NewRequest(`
			tools.kb_search({});
			plan.add("task_update", {id: "1"}, "step");
			plan.prepare("summary");
		`).WithMaxCalls(1)
		out, err := exec.Execute(t.Context(), req)
		if err != nil || out.OK() || !strings.Contains(string(out.JSON()), "budget_exceeded") {
			t.Fatalf("expected budget_exceeded on plan.prepare: err=%v out=%s", err, out.JSON())
		}
		if planCalls.Load() != 0 || out.WriteCalls() != 0 || out.Calls() != 1 {
			t.Fatalf("exhausted call budget on plan.prepare leaked write slot: plans=%d writes=%d calls=%d, want 0/0/1",
				planCalls.Load(), out.WriteCalls(), out.Calls())
		}

		// 2. planHook == nil must not flip planPrepared or burn a write slot.
		noPlanExec := NewExecutor(okCaller, testCatalog())
		r := &sandboxRun{ctx: t.Context(), exec: noPlanExec, maxCalls: 2, maxWrites: 1}
		if _, code, msg := r.addPlanItem(NewWriteRequest("task_update", json.RawMessage(`{"id":"1"}`), "r", AccessWrite)); code != "" || msg != "" {
			t.Fatalf("addPlanItem: %q %q", code, msg)
		}
		if _, code, _ := r.preparePlan("s"); code != "plan_not_allowed" {
			t.Fatalf("preparePlan without hook = %q, want plan_not_allowed", code)
		}
		if r.planPrepared || r.writesUsed.Load() != 0 || r.callsUsed.Load() != 0 {
			t.Fatalf("plan_not_allowed mutated state: prepared=%v writes=%d calls=%d",
				r.planPrepared, r.writesUsed.Load(), r.callsUsed.Load())
		}

		// 3. Exhausted call budget directly on sandboxRun must leave planPrepared false and writesUsed 0.
		r2 := &sandboxRun{ctx: t.Context(), exec: exec, maxCalls: 1, maxWrites: 1}
		r2.callsUsed.Store(1)
		if _, code, msg := r2.addPlanItem(NewWriteRequest("task_update", json.RawMessage(`{"id":"1"}`), "r", AccessWrite)); code != "" || msg != "" {
			t.Fatalf("addPlanItem: %q %q", code, msg)
		}
		if _, code, _ := r2.preparePlan("s"); code != "budget_exceeded" {
			t.Fatalf("preparePlan at call cap = %q, want budget_exceeded", code)
		}
		if r2.planPrepared || r2.writesUsed.Load() != 0 {
			t.Fatalf("budget_exceeded mutated plan state: prepared=%v writes=%d", r2.planPrepared, r2.writesUsed.Load())
		}
	})
}

func TestSlotAccountingRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maxCalls := rapid.IntRange(1, 6).Draw(rt, "maxCalls")
		maxWrites := rapid.IntRange(1, 4).Draw(rt, "maxWrites")
		hasCaller := rapid.Bool().Draw(rt, "hasCaller")
		hasPlanHook := rapid.Bool().Draw(rt, "hasPlanHook")

		var dispatchedReads, dispatchedWrites, dispatchedPlans atomic.Int64
		var caller Caller
		if hasCaller {
			caller = CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				dispatchedReads.Add(1)
				return json.RawMessage(`{"ok":true}`), nil
			})
		}
		opts := []Option{
			WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
				dispatchedWrites.Add(1)
				return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
			})),
		}
		if hasPlanHook {
			opts = append(opts, WithPlanHook(PlanHookFunc(func(context.Context, PlanRequest) (PlanResult, error) {
				dispatchedPlans.Add(1)
				return PlanPrepared(json.RawMessage(`{"ok":true}`)), nil
			})))
		}
		exec := NewExecutor(caller, testCatalog(), opts...)
		r := &sandboxRun{ctx: t.Context(), exec: exec, maxCalls: maxCalls, maxWrites: maxWrites, maxInputBytes: DefaultMaxInputResultBytes}

		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 6).Draw(rt, "op")
			switch op {
			case 0: // valid read
				r.invokeRead("kb_search", map[string]any{"q": step})
			case 1: // invalid read args
				r.invokeRead("kb_search", map[string]any{"bad": math.NaN()})
			case 2: // valid write (possibly duplicate)
				tag := rapid.IntRange(0, 3).Draw(rt, "writeTag")
				r.invokeWrite("todo_create", map[string]any{"id": tag}, "r")
			case 3: // invalid write args
				r.invokeWrite("todo_create", map[string]any{"bad": math.NaN()}, "r")
			case 4: // oversized write args
				r.invokeWrite("todo_create", map[string]any{"blob": strings.Repeat("a", MaxArgsBytes+1)}, "r")
			case 5: // add plan item
				tag := rapid.IntRange(0, 3).Draw(rt, "planTag")
				r.addPlanItem(NewWriteRequest("task_update", json.RawMessage(`{"id":`+string(rune('0'+tag))+`}`), "r", AccessWrite))
			case 6: // prepare plan
				r.preparePlan("summary")
			}

			wantCalls := dispatchedReads.Load() + dispatchedWrites.Load() + dispatchedPlans.Load()
			wantWrites := dispatchedWrites.Load() + dispatchedPlans.Load()
			if got := r.callsUsed.Load(); got != wantCalls {
				rt.Fatalf("step %d: callsUsed=%d != dispatched=%d (reads=%d writes=%d plans=%d)",
					step, got, wantCalls, dispatchedReads.Load(), dispatchedWrites.Load(), dispatchedPlans.Load())
			}
			if got := r.writesUsed.Load(); got != wantWrites {
				rt.Fatalf("step %d: writesUsed=%d != dispatched=%d (writes=%d plans=%d)",
					step, got, wantWrites, dispatchedWrites.Load(), dispatchedPlans.Load())
			}
			if r.callsUsed.Load() > int64(maxCalls) || r.writesUsed.Load() > int64(maxWrites) {
				rt.Fatalf("step %d: budget exceeded calls=%d/%d writes=%d/%d",
					step, r.callsUsed.Load(), maxCalls, r.writesUsed.Load(), maxWrites)
			}
			if r.planPrepared != (dispatchedPlans.Load() == 1) {
				rt.Fatalf("step %d: planPrepared=%v != (dispatchedPlans=%d == 1)",
					step, r.planPrepared, dispatchedPlans.Load())
			}
		}
	})
}
