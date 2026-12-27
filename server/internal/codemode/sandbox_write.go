package codemode

import (
	"fmt"
	"strings"

	"github.com/dop251/goja"
)

func (r *sandboxRun) writeAPI(vm *goja.Runtime, builtins *pristineBuiltins, toJS func(any) goja.Value) (func(goja.FunctionCall) goja.Value, *goja.Object) {
	halt := func(result any, err error) goja.Value {
		r.stopped, r.stopResult, r.stopError = true, result, err
		vm.Interrupt("write operation stopped the script")
		return goja.Undefined()
	}
	fail := func(tool string, err error) goja.Value {
		code, message := sanitizeError(err)
		r.recordError(tool, code, message)
		return halt(nil, err)
	}
	complete := func(result map[string]any, code, message string) goja.Value {
		if message != "" {
			if r.exec.writeHook == nil && r.exec.planHook == nil {
				panic(newJSError(vm, code, message))
			}
			return halt(nil, NewCodedError(code, message))
		}
		if result["pending"] == true {
			return halt(result, nil)
		}
		return toJS(result)
	}
	textArg := func(v goja.Value, label string, required bool) (string, error) {
		if !required && (goja.IsUndefined(v) || goja.IsNull(v)) {
			return "", nil
		}
		value, err := exportBounded(vm, v, 0, newExportBudget(r.ctx, builtins))
		s, ok := value.(string)
		s = strings.TrimSpace(s)
		if err != nil || !ok || required && s == "" {
			return "", NewCodedError("invalid_params", label+" must be a string")
		}
		return s, nil
	}
	intent := func(fn string, call goja.FunctionCall) (string, map[string]any, string, error) {
		if len(call.Arguments) > 3 {
			return "", nil, "", NewCodedError("invalid_params", fn+" accepts a tool, an arguments object and an optional reason")
		}
		tool, err := textArg(call.Argument(0), "tool name", true)
		if err != nil {
			return "", nil, "", err
		}
		params, err := extractObjectParams(r.ctx, vm, builtins, tool, []goja.Value{call.Argument(1)})
		if err != nil {
			return tool, nil, "", err
		}
		reason, err := textArg(call.Argument(2), "reason", false)
		return tool, params, truncateUTF8(reason, 240), err
	}
	requestWrite := func(call goja.FunctionCall) goja.Value {
		tool, params, reason, err := intent("requestWrite", call)
		if err != nil {
			return fail(tool, err)
		}
		return complete(r.invokeWrite(tool, params, reason))
	}
	plan := vm.NewObject()
	_ = plan.Set("add", func(call goja.FunctionCall) goja.Value {
		if r.exec.planHook == nil || r.maxWrites <= 0 {
			return fail("plan.add", NewCodedError("plan_not_allowed", "write plans are not enabled for this session"))
		}
		tool, params, reason, err := intent("plan.add", call)
		if err != nil {
			return fail(tool, err)
		}
		if r.exec.isBlocked(tool) {
			return fail(tool, NewCodedError("recursion_blocked", fmt.Sprintf("tool %q cannot run inside code execution", tool)))
		}
		spec, found := r.exec.catalog[tool]
		if !found {
			return fail(tool, NewCodedError("unknown_tool", unknownToolMessage(tool, r.exec.catalogToolMap())))
		}
		if reason := r.exec.planUnsupportedReason(tool); reason != "" {
			return fail(tool, NewCodedError("write_not_allowed", reason))
		}
		if spec.Access() != AccessWrite {
			return fail(tool, NewCodedError("invalid_write_target", fmt.Sprintf("tool %q is not classified as write in this session", tool)))
		}
		raw, err := marshalArgsObject(params)
		if err != nil {
			return fail(tool, NewCodedError("invalid_params", "failed to encode plan arguments"))
		}
		return complete(r.addPlanItem(NewWriteRequest(tool, raw, reason, spec.Access())))
	})
	_ = plan.Set("prepare", func(call goja.FunctionCall) goja.Value {
		summary, err := textArg(call.Argument(0), "summary", false)
		if err != nil || len(call.Arguments) > 1 {
			return fail("plan.prepare", NewCodedError("invalid_params", "plan.prepare accepts one optional summary string"))
		}
		return complete(r.preparePlan(truncateUTF8(summary, 240)))
	})
	_ = plan.Set("status", func(call goja.FunctionCall) goja.Value {
		hook, ok := r.exec.planHook.(PlanStatusHook)
		if !ok {
			return fail("plan.status", NewCodedError("plan_not_allowed", "plan status is not available in this session"))
		}
		id, err := textArg(call.Argument(0), "plan ID", true)
		if err != nil || len(id) > 64 || len(call.Arguments) != 1 {
			return fail("plan.status", NewCodedError("invalid_params", "plan.status requires a plan ID"))
		}
		if err := r.acquireCallSlot(); err != nil {
			return fail("plan.status", err)
		}
		payload, err := hook.HandlePlanStatus(r.ctx, id)
		if err != nil {
			return fail("plan.status", err)
		}
		data, code, message := r.decodeToolPayload("plan.status", payload)
		if message != "" {
			return halt(nil, NewCodedError(code, message))
		}
		return toJS(data)
	})
	return requestWrite, plan
}
