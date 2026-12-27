package codemode

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestPlanOnlyExecutorAndOptionOrdering(t *testing.T) {
	okCaller := CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	})

	t.Run("plan_only_executor_default_max_writes_prepares_plan", func(t *testing.T) {
		var planCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(), WithPlanHook(PlanHookFunc(func(_ context.Context, req PlanRequest) (PlanResult, error) {
			planCalls.Add(1)
			return PlanPrepared(json.RawMessage(`{"items":` + string(rune('0'+len(req.Items()))) + `}`)), nil
		})))
		out := run(t, exec, NewRequest(`plan.add("task_update", {id: "1"}, "step"); return await plan.prepare("ship");`))
		if !out.OK() || planCalls.Load() != 1 || out.WriteCalls() != 1 {
			t.Fatalf("plan-only executor failed: ok=%v plans=%d writes=%d out=%s",
				out.OK(), planCalls.Load(), out.WriteCalls(), out.JSON())
		}
	})

	t.Run("plan_only_executor_explicit_max_writes_and_empty_write_targets", func(t *testing.T) {
		var planCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(),
			WithPlanHook(PlanHookFunc(func(context.Context, PlanRequest) (PlanResult, error) {
				planCalls.Add(1)
				return PlanPrepared(json.RawMessage(`{"ok":true}`)), nil
			})),
			WithMaxWrites(2),
			WithWriteTargets(),
			WithPlanTargets("task_update"),
		)
		out := run(t, exec, NewRequest(`plan.add("task_update", {id: "1"}, "step"); return await plan.prepare("ship");`))
		if !out.OK() || planCalls.Load() != 1 {
			t.Fatalf("plan-only executor with empty writeTargets and explicit planTargets failed: ok=%v plans=%d out=%s",
				out.OK(), planCalls.Load(), out.JSON())
		}
	})

	t.Run("with_max_writes_zero_before_write_hook_disables_writes", func(t *testing.T) {
		var writeCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(),
			WithMaxWrites(0),
			WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
				writeCalls.Add(1)
				return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
			})),
		)
		out := run(t, exec, NewRequest(`return await requestWrite("todo_create", {title: "blocked"}, "x");`))
		if out.OK() || writeCalls.Load() != 0 || !strings.Contains(string(out.JSON()), "write_not_allowed") {
			t.Fatalf("WithMaxWrites(0) before WithWriteHook allowed write: ok=%v writes=%d out=%s",
				out.OK(), writeCalls.Load(), out.JSON())
		}
	})

	t.Run("with_max_writes_zero_disables_plan_add_and_write_targets", func(t *testing.T) {
		var planCalls atomic.Int64
		exec := NewExecutor(okCaller, testCatalog(),
			WithPlanHook(PlanHookFunc(func(context.Context, PlanRequest) (PlanResult, error) {
				planCalls.Add(1)
				return PlanPrepared(json.RawMessage(`{"ok":true}`)), nil
			})),
			WithMaxWrites(0),
			WithPlanTargets("task_update"),
		)
		targets := exec.describeWriteTargets()
		if planList, ok := targets["plan_add"].([]string); !ok || len(planList) != 0 {
			t.Fatalf("describeWriteTargets with maxWrites=0 = %+v, want empty plan_add", targets)
		}
		out := run(t, exec, NewRequest(`plan.add("task_update", {id: "1"}, "step"); return "added";`))
		if out.OK() || planCalls.Load() != 0 || !strings.Contains(string(out.JSON()), "plan_not_allowed") {
			t.Fatalf("plan.add with maxWrites=0 should fail with plan_not_allowed: ok=%v plans=%d out=%s",
				out.OK(), planCalls.Load(), out.JSON())
		}
	})

	t.Run("preflight_ignores_unrelated_object_requestWrite_method", func(t *testing.T) {
		exec := NewExecutor(okCaller, testCatalog(),
			WithWriteHook(WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
				return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
			})),
			WithWriteTargets("task_update"),
		)
		out := run(t, exec, NewRequest(`
			const helper = { requestWrite(name) { return "local:" + name; } };
			return helper.requestWrite("draft_note");
		`))
		if !out.OK() || !strings.Contains(string(out.JSON()), `"local:draft_note"`) {
			t.Fatalf("helper.requestWrite was falsely rejected by preflight: ok=%v out=%s", out.OK(), out.JSON())
		}
	})
}

func TestWriteAndPlanOptionInvarianceRapid(t *testing.T) {
	okCaller := CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	})
	writeHook := WriteHookFunc(func(context.Context, WriteRequest) (WriteResult, error) {
		return WriteExecuted(json.RawMessage(`{"ok":true}`)), nil
	})
	planHook := PlanHookFunc(func(context.Context, PlanRequest) (PlanResult, error) {
		return PlanPrepared(json.RawMessage(`{"ok":true}`)), nil
	})

	rapid.Check(t, func(rt *rapid.T) {
		hasWrite := rapid.Bool().Draw(rt, "hasWrite")
		hasPlan := rapid.Bool().Draw(rt, "hasPlan")
		setMax := rapid.Bool().Draw(rt, "setMax")
		maxVal := rapid.IntRange(-1, MaxWritesCap+2).Draw(rt, "maxVal")
		maxFirst := rapid.Bool().Draw(rt, "maxFirst")

		var opts []Option
		if setMax && maxFirst {
			opts = append(opts, WithMaxWrites(maxVal))
		}
		if hasWrite {
			opts = append(opts, WithWriteHook(writeHook))
		}
		if hasPlan {
			opts = append(opts, WithPlanHook(planHook))
		}
		if setMax && !maxFirst {
			opts = append(opts, WithMaxWrites(maxVal))
		}

		exec := NewExecutor(okCaller, testCatalog(), opts...)
		wantMax := 0
		if hasWrite || hasPlan {
			wantMax = 1
			if setMax {
				wantMax = min(max(maxVal, 0), MaxWritesCap)
			}
		}
		if exec.maxWrites != wantMax {
			rt.Fatalf("maxWrites=%d want %d (hasWrite=%v hasPlan=%v setMax=%v maxVal=%d maxFirst=%v)",
				exec.maxWrites, wantMax, hasWrite, hasPlan, setMax, maxVal, maxFirst)
		}

		wantCanWrite := hasWrite && wantMax > 0
		wantCanPlan := hasPlan && wantMax > 0
		targets := exec.describeWriteTargets()
		gotCanWrite := targets["request_write"] == nil
		gotCanPlan := targets["plan_add"] == nil
		if gotCanWrite != wantCanWrite || gotCanPlan != wantCanPlan {
			rt.Fatalf("describeWriteTargets mismatch: got=(write:%v plan:%v) want=(write:%v plan:%v) targets=%+v",
				gotCanWrite, gotCanPlan, wantCanWrite, wantCanPlan, targets)
		}
	})
}
