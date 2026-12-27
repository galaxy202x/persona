package codemode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dop251/goja"
	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
	"github.com/dop251/goja/token"
)

// Hard guardrails enforced by Executor.
const (
	DefaultTimeout             = 25 * time.Second
	MinTimeout                 = 100 * time.Millisecond
	MaxTimeout                 = 60 * time.Second
	DefaultMaxCalls            = 32
	MaxCallsCap                = 32
	MaxBatchTasks              = 32
	MaxConcurrency             = 6
	MaxWritesCap               = 8
	DefaultMaxInputResultBytes = 256 * 1024
	MinInputResultBytes        = 1024
	MaxInputResultBytesCap     = 256 * 1024
	DefaultMaxOutputBytes      = 8192
	MinOutputBytes             = 512
	MaxOutputBytesCap          = 8192
	MaxCodeBytes               = 64 * 1024
	MaxArgsBytes               = 64 * 1024
	MaxCallStackSize           = 256

	// Bounded JS-to-Go export limits to prevent sparse-array allocation or
	// unbounded object traversal inside the in-process VM.
	MaxExportDepth       = 16
	MaxExportElements    = 2000
	MaxExportTotalNodes  = 10000
	MaxExportStringBytes = 256 * 1024
	MaxExportTotalBytes  = 1024 * 1024
)

var (
	errExecTimeout = errors.New("execution timed out or cancelled")
	byteSliceType  = reflect.TypeOf([]byte(nil))
	timeType       = reflect.TypeOf(time.Time{})

	reservedToolsProps = map[string]struct{}{
		"call":         {},
		"list":         {},
		"batch":        {},
		"parallel":     {},
		"async":        {},
		"requestWrite": {},
		"plan":         {},
		"writeTargets": {},
		"__proto__":    {},
		"constructor":  {},
		"prototype":    {},
		"toString":     {},
		"valueOf":      {},
	}
)

// Executor runs bounded JavaScript scripts against a fixed session tool catalog.
// An Executor is safe for concurrent use by multiple goroutines; each Execute
// call creates a fresh goja VM and isolated call budget.
type Executor struct {
	caller          Caller
	catalog         map[string]ToolSpec
	readTools       []ToolSpec
	blocked         map[string]struct{}
	writeTargets    targetSet
	planTargets     targetSet
	writeHook       WriteHook
	planHook        PlanHook
	maxWrites       int
	maxInputBytes   int
	defaultMaxCalls int
}

// NewExecutor builds an Executor for one session's tool catalog.
func NewExecutor(caller Caller, catalog []ToolSpec, opts ...Option) *Executor {
	cfg := config{
		maxInputBytes:   DefaultMaxInputResultBytes,
		defaultMaxCalls: DefaultMaxCalls,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	blocked := make(map[string]struct{}, len(builtinMetaTools)+len(cfg.extraBlocked))
	for k := range builtinMetaTools {
		blocked[k] = struct{}{}
	}
	for k := range cfg.extraBlocked {
		blocked[k] = struct{}{}
	}

	byName := make(map[string]ToolSpec, len(catalog))
	readList := make([]ToolSpec, 0, len(catalog))
	for _, spec := range catalog {
		if spec.name == "" {
			continue
		}
		byName[spec.name] = spec
	}
	for _, spec := range byName {
		if _, isBlocked := blocked[normalizeToolName(spec.name)]; isBlocked {
			continue
		}
		if spec.IsReadOnly() {
			readList = append(readList, spec)
		}
	}
	sort.Slice(readList, func(i, j int) bool {
		return readList[i].name < readList[j].name
	})

	maxWrites := 0
	if cfg.writeHook != nil || cfg.planHook != nil {
		if cfg.maxWritesSet {
			maxWrites = cfg.maxWrites
		} else {
			maxWrites = 1
		}
	}

	return &Executor{
		caller:          caller,
		catalog:         byName,
		readTools:       readList,
		blocked:         blocked,
		writeTargets:    cfg.writeTargets,
		planTargets:     cfg.planTargets,
		writeHook:       cfg.writeHook,
		planHook:        cfg.planHook,
		maxWrites:       maxWrites,
		maxInputBytes:   cfg.maxInputBytes,
		defaultMaxCalls: cfg.defaultMaxCalls,
	}
}

// ReadTools returns a sorted copy of the read-only tools exposed inside the sandbox.
func (e *Executor) ReadTools() []ToolSpec {
	out := make([]ToolSpec, len(e.readTools))
	copy(out, e.readTools)
	return out
}

func (e *Executor) readToolNames() []string {
	names := make([]string, 0, len(e.readTools))
	for _, spec := range e.readTools {
		names = append(names, spec.name)
	}
	return names
}

func (e *Executor) readToolMap() map[string]ToolSpec {
	out := make(map[string]ToolSpec, len(e.readTools))
	for _, spec := range e.readTools {
		out[spec.name] = spec
	}
	return out
}

func (e *Executor) catalogToolMap() map[string]ToolSpec {
	out := make(map[string]ToolSpec, len(e.catalog))
	for name, spec := range e.catalog {
		out[name] = spec
	}
	return out
}

func (e *Executor) isBlocked(name string) bool {
	_, ok := e.blocked[normalizeToolName(name)]
	return ok
}

type batchTask struct {
	Tool   string         `json:"tool,omitempty"`
	Name   string         `json:"name,omitempty"`
	API    string         `json:"api,omitempty"`
	Params map[string]any `json:"params,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
}

func (t batchTask) targetName() string {
	for _, s := range []string{t.Tool, t.Name, t.API} {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (t batchTask) targetParams() map[string]any {
	if t.Params != nil {
		return t.Params
	}
	return t.Args
}

type batchItemResult struct {
	OK    bool   `json:"ok"`
	Tool  string `json:"tool"`
	Data  any    `json:"data,omitempty"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

type sandboxRun struct {
	ctx           context.Context
	exec          *Executor
	maxCalls      int
	maxWrites     int
	maxInputBytes int
	planMu        sync.Mutex
	planItems     []WriteRequest
	planBytes     int
	planPrepared  bool
	writeMu       sync.Mutex
	writeIntents  map[string]struct{}
	stopped       bool
	stopResult    any
	stopError     error

	callsUsed   atomic.Int64
	failedCalls atomic.Int64
	writesUsed  atomic.Int64

	errMu  sync.Mutex
	errors []callError
}

func (r *sandboxRun) addPlanItem(req WriteRequest) (map[string]any, string, string) {
	r.planMu.Lock()
	defer r.planMu.Unlock()
	if r.planPrepared {
		code, msg := "plan_already_prepared", "the write plan has already been prepared"
		r.recordError(req.Tool(), code, msg)
		return nil, code, msg
	}
	if len(r.planItems) >= MaxPlanItems {
		code, msg := "plan_limit_exceeded", fmt.Sprintf("write plan item limit exceeded (limit: %d)", MaxPlanItems)
		r.recordError(req.Tool(), code, msg)
		return nil, code, msg
	}
	for _, item := range r.planItems {
		if item.Tool() == req.Tool() && bytes.Equal(item.Args(), req.Args()) {
			code, msg := "duplicate_plan_item", "the same write already exists in this plan"
			r.recordError(req.Tool(), code, msg)
			return nil, code, msg
		}
	}
	itemBytes := len(req.Tool()) + len(req.Args()) + len(req.Reason())
	if r.planBytes+itemBytes > MaxPlanBytes {
		code, msg := "plan_size_exceeded", fmt.Sprintf("write plan exceeds maximum size (%d bytes)", MaxPlanBytes)
		r.recordError(req.Tool(), code, msg)
		return nil, code, msg
	}
	r.planItems = append(r.planItems, req)
	r.planBytes += itemBytes
	return map[string]any{"ok": true, "index": len(r.planItems) - 1, "tool": req.Tool()}, "", ""
}

func (r *sandboxRun) preparePlan(summary string) (map[string]any, string, string) {
	if r.exec.planHook == nil || r.maxWrites <= 0 {
		code, msg := "plan_not_allowed", "write plans are not enabled for this session"
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
	r.planMu.Lock()
	if r.planPrepared {
		r.planMu.Unlock()
		code, msg := "plan_already_prepared", "the write plan has already been prepared"
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
	if len(r.planItems) == 0 {
		r.planMu.Unlock()
		code, msg := "plan_empty", "add at least one write before preparing the plan"
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
	if err := r.acquireWriteAndCallSlots(); err != nil {
		r.planMu.Unlock()
		code, msg := sanitizeError(err)
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
	r.planPrepared = true
	items := append([]WriteRequest(nil), r.planItems...)
	r.planMu.Unlock()
	result, err := r.exec.planHook.HandlePlan(r.ctx, NewPlanRequest(summary, items))
	if err != nil {
		code, msg := sanitizeError(err)
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
	switch result.kind {
	case planKindPrepared:
		data, code, msg := r.decodeToolPayload("plan.prepare", result.payload)
		if msg != "" {
			return nil, code, msg
		}
		return map[string]any{"ok": true, "pending": false, "items": len(items), "data": data}, "", ""
	case planKindPending:
		out := map[string]any{
			"ok": false, "pending": true, "items": len(items),
			"status":  sanitizePublicText(result.status, "waiting_approval", 64),
			"message": sanitizePublicText(result.message, "write plan is awaiting approval", 200),
		}
		if len(bytes.TrimSpace(result.payload)) > 0 {
			data, code, msg := r.decodeToolPayload("plan.prepare", result.payload)
			if msg != "" {
				return nil, code, msg
			}
			out["data"] = data
		}
		return out, "", ""
	default:
		code := sanitizePublicText(result.code, "plan_denied", 64)
		msg := sanitizePublicText(result.message, "write plan denied", 200)
		r.recordError("plan.prepare", code, msg)
		return nil, code, msg
	}
}

func (r *sandboxRun) recordError(tool, code, msg string) {
	if msg == "" {
		return
	}
	r.failedCalls.Add(1)
	r.errMu.Lock()
	defer r.errMu.Unlock()
	if len(r.errors) < 64 {
		r.errors = append(r.errors, callError{Tool: truncateUTF8(tool, maxShownNameRunes), Code: code, Error: msg})
	}
}

func (r *sandboxRun) acquireCallSlot() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	for {
		cur := r.callsUsed.Load()
		if int(cur) >= r.maxCalls {
			return NewCodedError("budget_exceeded", fmt.Sprintf("tool call budget exceeded (limit: %d)", r.maxCalls))
		}
		if r.callsUsed.CompareAndSwap(cur, cur+1) {
			return nil
		}
	}
}

func (r *sandboxRun) acquireWriteSlot() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	for {
		cur := r.writesUsed.Load()
		if int(cur) >= r.maxWrites {
			return NewCodedError("write_limit_exceeded", fmt.Sprintf("write request limit exceeded (limit: %d)", r.maxWrites))
		}
		if r.writesUsed.CompareAndSwap(cur, cur+1) {
			return nil
		}
	}
}

func (r *sandboxRun) acquireWriteAndCallSlots() error {
	if err := r.acquireWriteSlot(); err != nil {
		return err
	}
	if err := r.acquireCallSlot(); err != nil {
		r.writesUsed.Add(-1)
		return err
	}
	return nil
}

func sanitizePublicText(s, fallback string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "://") || strings.Contains(s, "\n") || strings.Contains(s, "\r") {
		return fallback
	}
	return truncateUTF8(s, maxRunes)
}

// sanitizeError maps caller/transport errors to controlled codes and messages.
// Unknown Go/network/URL errors never leak raw err.Error() strings.
func sanitizeError(err error) (code, msg string) {
	if err == nil {
		return "", ""
	}
	var ce CodedError
	if errors.As(err, &ce) {
		c := sanitizePublicText(ce.Code(), "tool_error", 64)
		m := sanitizePublicText(ce.Error(), c, 200)
		return c, m
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", "request timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled", "request cancelled"
	}
	return "tool_call_error", "tool call failed"
}

func newJSError(vm *goja.Runtime, code, msg string) *goja.Object {
	if ctor, ok := goja.AssertConstructor(vm.Get("Error")); ok {
		if obj, err := ctor(nil, vm.ToValue(msg)); err == nil && obj != nil {
			_ = obj.Set("code", code)
			return obj
		}
	}
	obj := vm.NewObject()
	_ = obj.Set("name", "Error")
	_ = obj.Set("message", msg)
	_ = obj.Set("code", code)
	return obj
}

func (r *sandboxRun) decodeToolPayload(tool string, raw json.RawMessage) (any, string, string) {
	if len(raw) > r.maxInputBytes {
		code := "result_too_large"
		msg := fmt.Sprintf("tool %q result (%d bytes) exceeds per-call input budget (%d bytes); add filters or pagination", tool, len(raw), r.maxInputBytes)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, "", ""
	}
	var out any
	if err := json.Unmarshal(trimmed, &out); err != nil {
		// Non-JSON plain text payload (already bounded to maxInputBytes).
		return string(trimmed), "", ""
	}
	return out, "", ""
}

func (r *sandboxRun) invokeRead(name string, params map[string]any) (any, string, string) {
	tool := strings.TrimSpace(name)
	if tool == "" {
		code, msg := "invalid_params", "tool name is required"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.isBlocked(tool) {
		code, msg := "recursion_blocked", fmt.Sprintf("tool %q cannot be invoked from inside code execution", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	spec, ok := r.exec.catalog[tool]
	if !ok {
		code, msg := "unknown_tool", unknownToolMessage(tool, r.exec.readToolMap())
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if !spec.IsReadOnly() {
		code, msg := "write_not_allowed", fmt.Sprintf("tool %q is not read-only (access=%q)", tool, spec.access)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.caller == nil {
		code, msg := "unavailable", "tool caller is unavailable"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	argsJSON, err := marshalArgsObject(params)
	if err != nil {
		code, msg := "invalid_params", "failed to encode tool arguments"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if err := r.acquireCallSlot(); err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	raw, err := r.exec.caller.Call(r.ctx, tool, argsJSON)
	if err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	return r.decodeToolPayload(tool, raw)
}

func (r *sandboxRun) invokeWrite(name string, params map[string]any, reason string) (map[string]any, string, string) {
	tool := strings.TrimSpace(name)
	if tool == "" {
		code, msg := "invalid_params", "tool name is required"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.isBlocked(tool) {
		code, msg := "recursion_blocked", fmt.Sprintf("tool %q cannot be invoked from inside code execution", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	spec, ok := r.exec.catalog[tool]
	if !ok {
		code, msg := "unknown_tool", unknownToolMessage(tool, r.exec.catalogToolMap())
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if spec.Access() != AccessWrite {
		code, msg := "invalid_write_target", fmt.Sprintf("tool %q is not classified as write", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if reason := r.exec.writeUnsupportedReason(tool); reason != "" {
		code, msg := "write_not_allowed", reason
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.exec.writeHook == nil || r.maxWrites <= 0 {
		code, msg := "write_not_allowed", fmt.Sprintf("write requests are not enabled for tool %q; this session is read-only or write approval is unavailable", tool)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()

	argsJSON, err := marshalArgsObject(params)
	if err != nil {
		code, msg := "invalid_params", "failed to encode write arguments"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if len(argsJSON) > MaxArgsBytes {
		code, msg := "invalid_params", "write arguments exceed the size limit"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	key := tool + "\x00" + string(argsJSON)
	if _, seen := r.writeIntents[key]; seen {
		code, msg := "duplicate_write", "the write has already been requested in this script"
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if err := r.acquireWriteAndCallSlots(); err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
	if r.writeIntents == nil {
		r.writeIntents = make(map[string]struct{})
	}
	r.writeIntents[key] = struct{}{}

	wreq := WriteRequest{
		tool:   tool,
		args:   argsJSON,
		reason: truncateUTF8(strings.TrimSpace(reason), 240),
		access: spec.access,
	}
	wres, err := r.exec.writeHook.HandleWrite(r.ctx, wreq)
	if err != nil {
		code, msg := sanitizeError(err)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}

	switch wres.kind {
	case writeKindExecuted:
		data, code, msg := r.decodeToolPayload(tool, wres.payload)
		if msg != "" {
			return nil, code, msg
		}
		return map[string]any{
			"ok":      true,
			"pending": false,
			"tool":    tool,
			"data":    data,
		}, "", ""

	case writeKindPending:
		out := map[string]any{
			"ok":      false,
			"pending": true,
			"tool":    tool,
			"status":  sanitizePublicText(wres.status, "waiting_approval", 64),
			"message": sanitizePublicText(wres.message, "write request is awaiting approval", 200),
		}
		if len(bytes.TrimSpace(wres.payload)) > 0 {
			data, code, msg := r.decodeToolPayload(tool, wres.payload)
			if msg != "" {
				return nil, code, msg
			}
			out["data"] = data
		}
		return out, "", ""

	default:
		code := sanitizePublicText(wres.code, "write_denied", 64)
		msg := sanitizePublicText(wres.message, "write request denied", 200)
		r.recordError(tool, code, msg)
		return nil, code, msg
	}
}

func marshalArgsObject(params map[string]any) (json.RawMessage, error) {
	if len(params) == 0 {
		return json.RawMessage("{}"), nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func mustMarshalArgs(params map[string]any) json.RawMessage {
	raw, err := marshalArgsObject(params)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// runBatch executes up to MaxBatchTasks read-only calls using a fixed worker
// pool of at most MaxConcurrency goroutines. Workers stop pulling new tasks
// as soon as ctx is cancelled or the call budget is exhausted.
func (r *sandboxRun) runBatch(tasks []batchTask) []batchItemResult {
	n := len(tasks)
	results := make([]batchItemResult, n)
	if n == 0 {
		return results
	}

	var next atomic.Int64
	workers := min(n, MaxConcurrency)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if err := r.ctx.Err(); err != nil {
					return
				}
				if int(r.callsUsed.Load()) >= r.maxCalls {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= n {
					return
				}
				t := tasks[idx]
				tool := t.targetName()
				data, code, errMsg := r.invokeRead(tool, t.targetParams())
				if errMsg != "" {
					results[idx] = batchItemResult{OK: false, Tool: tool, Code: code, Error: errMsg}
				} else {
					results[idx] = batchItemResult{OK: true, Tool: tool, Data: data}
				}
			}
		}()
	}
	wg.Wait()

	for i := range results {
		if results[i].Tool != "" || results[i].OK || results[i].Error != "" {
			continue
		}
		tool := tasks[i].targetName()
		if err := r.ctx.Err(); err != nil {
			code, msg := sanitizeError(err)
			r.recordError(tool, code, msg)
			results[i] = batchItemResult{OK: false, Tool: tool, Code: code, Error: msg}
			continue
		}
		code := "budget_exceeded"
		msg := fmt.Sprintf("tool call budget exceeded (limit: %d)", r.maxCalls)
		r.recordError(tool, code, msg)
		results[i] = batchItemResult{OK: false, Tool: tool, Code: code, Error: msg}
	}
	return results
}

type pristineBuiltins struct {
	jsonParse     goja.Callable
	getOwnDesc    goja.Callable
	hasOwn        goja.Callable
	errorNames    map[*goja.Object]string
	setProto      *goja.Object
	setSizeGetter goja.Callable
	setForEach    goja.Callable
	mapProto      *goja.Object
	mapSizeGetter goja.Callable
	mapForEach    goja.Callable
	byteLenGetter goja.Callable
}

func capturePristineBuiltins(vm *goja.Runtime) *pristineBuiltins {
	b := &pristineBuiltins{}
	if vm == nil {
		return b
	}
	if jsonObj := vm.Get("JSON"); jsonObj != nil && !goja.IsUndefined(jsonObj) && !goja.IsNull(jsonObj) {
		b.jsonParse, _ = goja.AssertFunction(jsonObj.ToObject(vm).Get("parse"))
	}
	if objCtor, ok := vm.Get("Object").(*goja.Object); ok {
		b.getOwnDesc, _ = goja.AssertFunction(objCtor.Get("getOwnPropertyDescriptor"))
		b.hasOwn, _ = goja.AssertFunction(objCtor.Get("hasOwn"))
	}
	getProto := func(name string) *goja.Object {
		ctor := vm.Get(name)
		if ctor == nil || goja.IsUndefined(ctor) || goja.IsNull(ctor) {
			return nil
		}
		p := ctor.ToObject(vm).Get("prototype")
		if p == nil || goja.IsUndefined(p) || goja.IsNull(p) {
			return nil
		}
		obj, _ := p.(*goja.Object)
		return obj
	}
	getPropGetter := func(proto *goja.Object, prop string) goja.Callable {
		if proto == nil || b.getOwnDesc == nil {
			return nil
		}
		desc, err := b.getOwnDesc(goja.Undefined(), proto, vm.ToValue(prop))
		if err != nil || desc == nil || goja.IsUndefined(desc) || goja.IsNull(desc) {
			return nil
		}
		fn, _ := goja.AssertFunction(desc.ToObject(vm).Get("get"))
		return fn
	}

	b.errorNames = make(map[*goja.Object]string)
	for _, name := range []string{"Error", "AggregateError", "EvalError", "RangeError", "ReferenceError", "SyntaxError", "TypeError", "URIError"} {
		if proto := getProto(name); proto != nil {
			b.errorNames[proto] = name
		}
	}
	b.setProto = getProto("Set")
	if b.setProto != nil {
		b.setSizeGetter = getPropGetter(b.setProto, "size")
		b.setForEach, _ = goja.AssertFunction(b.setProto.Get("forEach"))
	}
	b.mapProto = getProto("Map")
	if b.mapProto != nil {
		b.mapSizeGetter = getPropGetter(b.mapProto, "size")
		b.mapForEach, _ = goja.AssertFunction(b.mapProto.Get("forEach"))
	}
	if u8Proto := getProto("Uint8Array"); u8Proto != nil {
		if typedArrayProto := u8Proto.Prototype(); typedArrayProto != nil {
			b.byteLenGetter = getPropGetter(typedArrayProto, "byteLength")
		}
	}
	return b
}

func (b *pristineBuiltins) parseJSON(vm *goja.Runtime, v any) (goja.Value, error) {
	if v == nil {
		return goja.Null(), nil
	}
	raw, err := marshalJSONCompact(v)
	if err != nil {
		return nil, err
	}
	if b != nil && b.jsonParse != nil {
		return b.jsonParse(goja.Undefined(), vm.ToValue(string(raw)))
	}
	return vm.ToValue(v), nil
}

func hasPrototype(obj, target *goja.Object) bool {
	if obj == nil || target == nil {
		return false
	}
	for p, depth := obj.Prototype(), 0; p != nil && depth < MaxExportDepth; p, depth = p.Prototype(), depth+1 {
		if p == target {
			return true
		}
	}
	return false
}

type exportBudget struct {
	ctx        context.Context
	nodes      int
	totalBytes int
	visited    map[*goja.Object]bool
	builtins   *pristineBuiltins
	// truncate allows a recovery envelope in place of an oversized collection.
	// Only a script's final result may set it: in call arguments the envelope
	// would be data the script never wrote.
	truncate bool
}

// checkLength refuses an oversized collection unless the budget may truncate it.
func (b *exportBudget) checkLength(kind string, n int) error {
	if b.truncate || n <= MaxExportElements {
		return nil
	}
	return fmt.Errorf("%s has %d entries, over the limit of %d for call arguments; this call was not sent, split it into smaller ones", kind, n, MaxExportElements)
}

func newExportBudget(ctx context.Context, builtins *pristineBuiltins) *exportBudget {
	return &exportBudget{
		ctx:      ctx,
		visited:  map[*goja.Object]bool{},
		builtins: builtins,
	}
}

// exportBounded converts a goja.Value into plain JSON-safe Go values under
// strict depth, container-length, node-count, and byte-size limits without
// calling goja's unbounded Object.Export on arbitrary objects or arrays.
func exportBounded(vm *goja.Runtime, v goja.Value, depth int, b *exportBudget) (any, error) {
	if b.ctx != nil {
		if err := b.ctx.Err(); err != nil {
			return nil, err
		}
	}
	if depth > MaxExportDepth {
		return nil, fmt.Errorf("result nesting exceeds maximum depth (%d)", MaxExportDepth)
	}
	b.nodes++
	if b.nodes > MaxExportTotalNodes {
		return nil, fmt.Errorf("result exceeds maximum node count (%d)", MaxExportTotalNodes)
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, nil
	}

	switch x := v.(type) {
	case *goja.Object:
		if b.visited[x] {
			return nil, errors.New("result contains a circular reference")
		}
		b.visited[x] = true
		defer delete(b.visited, x)

		switch {
		case x.ClassName() == "Array":
			lenVal := x.Get("length")
			if lenVal == nil || goja.IsUndefined(lenVal) {
				return []any{}, nil
			}
			n := lenVal.ToInteger()
			if n < 0 {
				return nil, errors.New("invalid array length in result")
			}
			if err := b.checkLength("array", int(n)); err != nil {
				return nil, err
			}
			if n > MaxExportElements {
				ownNames := x.GetOwnPropertyNames()
				indexed := 0
				for _, key := range ownNames {
					if isArrayIndexKey(key) {
						indexed++
					}
				}
				if missing := int(n) - indexed; missing > MaxExportElements {
					return nil, fmt.Errorf("sparse array length %d has %d missing indices; export a compact array or object", n, missing)
				}
			}
			limit := minInt(int(n), MaxExportElements)
			out := make([]any, limit)
			for i := int64(0); i < int64(limit); i++ {
				if b.ctx != nil {
					if err := b.ctx.Err(); err != nil {
						return nil, err
					}
				}
				elem, err := exportBounded(vm, x.Get(strconv.FormatInt(i, 10)), depth+1, b)
				if err != nil {
					return nil, err
				}
				out[i] = elem
			}
			if n > MaxExportElements {
				return truncatedCollection(int(n), out, "items"), nil
			}
			return out, nil

		case x.ExportType() == timeType:
			if t, ok := x.Export().(time.Time); ok {
				if t.IsZero() {
					return nil, nil
				}
				s := t.Format(time.RFC3339Nano)
				b.totalBytes += len(s)
				if b.totalBytes > MaxExportTotalBytes {
					return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
				}
				return s, nil
			}
			return nil, errors.New("invalid Date value in result")

		case b.builtins != nil && hasPrototype(x, b.builtins.setProto) && b.builtins.setSizeGetter != nil && b.builtins.setForEach != nil:
			sizeVal, err := b.builtins.setSizeGetter(x)
			if err == nil && sizeVal != nil && !goja.IsUndefined(sizeVal) {
				size := sizeVal.ToInteger()
				if size < 0 {
					return nil, errors.New("invalid Set size in result")
				}
				if err := b.checkLength("Set", int(size)); err != nil {
					return nil, err
				}
				out := make([]any, 0, minInt(int(size), MaxExportElements))
				var iterErr error
				cb := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					if iterErr != nil {
						return goja.Undefined()
					}
					if len(out) >= MaxExportElements {
						return goja.Undefined()
					}
					var elemVal goja.Value
					if len(call.Arguments) > 0 {
						elemVal = call.Arguments[0]
					}
					elem, err := exportBounded(vm, elemVal, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					out = append(out, elem)
					return goja.Undefined()
				})
				if _, err := b.builtins.setForEach(x, cb); err != nil {
					return nil, err
				}
				if iterErr != nil {
					return nil, iterErr
				}
				if size > MaxExportElements {
					return truncatedCollection(int(size), out, "items"), nil
				}
				return out, nil
			}

		case b.builtins != nil && hasPrototype(x, b.builtins.mapProto) && b.builtins.mapSizeGetter != nil && b.builtins.mapForEach != nil:
			sizeVal, err := b.builtins.mapSizeGetter(x)
			if err == nil && sizeVal != nil && !goja.IsUndefined(sizeVal) {
				size := sizeVal.ToInteger()
				if size < 0 {
					return nil, errors.New("invalid Map size in result")
				}
				if err := b.checkLength("Map", int(size)); err != nil {
					return nil, err
				}
				out := make([]any, 0, minInt(int(size), MaxExportElements))
				var iterErr error
				cb := vm.ToValue(func(call goja.FunctionCall) goja.Value {
					if iterErr != nil {
						return goja.Undefined()
					}
					if len(out) >= MaxExportElements {
						return goja.Undefined()
					}
					var valArg, keyArg goja.Value
					if len(call.Arguments) > 0 {
						valArg = call.Arguments[0]
					}
					if len(call.Arguments) > 1 {
						keyArg = call.Arguments[1]
					}
					ek, err := exportBounded(vm, keyArg, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					ev, err := exportBounded(vm, valArg, depth+1, b)
					if err != nil {
						iterErr = err
						return goja.Undefined()
					}
					out = append(out, []any{ek, ev})
					return goja.Undefined()
				})
				if _, err := b.builtins.mapForEach(x, cb); err != nil {
					return nil, err
				}
				if iterErr != nil {
					return nil, iterErr
				}
				if size > MaxExportElements {
					return truncatedCollection(int(size), out, "items"), nil
				}
				return out, nil
			}

		case x.ExportType() == byteSliceType:
			return exportUint8Array(x, b)
		}

		keys := x.Keys()
		if err := b.checkLength("object", len(keys)); err != nil {
			return nil, err
		}
		keyLimit := minInt(len(keys), MaxExportElements)
		out := make(map[string]any, keyLimit)
		for _, k := range keys[:keyLimit] {
			if b.ctx != nil {
				if err := b.ctx.Err(); err != nil {
					return nil, err
				}
			}
			b.totalBytes += len(k)
			if b.totalBytes > MaxExportTotalBytes {
				return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
			}
			val, err := exportBounded(vm, x.Get(k), depth+1, b)
			if err != nil {
				return nil, err
			}
			out[k] = val
		}
		if len(keys) > MaxExportElements {
			return map[string]any{
				"_truncated": true,
				"total":      len(keys),
				"returned":   keyLimit,
				"object":     out,
			}, nil
		}
		return out, nil

	default:
		exp := v.Export()
		switch prim := exp.(type) {
		case nil, bool:
			return prim, nil
		case int64:
			return prim, nil
		case float64:
			if math.IsNaN(prim) || math.IsInf(prim, 0) {
				return nil, errors.New("result contains non-finite number (NaN/Infinity)")
			}
			return prim, nil
		case string:
			if len(prim) > MaxExportStringBytes {
				return nil, fmt.Errorf("string length %d exceeds maximum (%d bytes)", len(prim), MaxExportStringBytes)
			}
			b.totalBytes += len(prim)
			if b.totalBytes > MaxExportTotalBytes {
				return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
			}
			return prim, nil
		default:
			return nil, fmt.Errorf("unsupported value type %T in result", exp)
		}
	}
}

func truncatedCollection(total int, items []any, key string) map[string]any {
	return map[string]any{
		"_truncated": true,
		"total":      total,
		"returned":   len(items),
		key:          items,
	}
}

func exportUint8Array(x *goja.Object, b *exportBudget) (any, error) {
	if b.builtins == nil || b.builtins.byteLenGetter == nil {
		return nil, errors.New("Uint8Array byteLength getter unavailable")
	}
	lenVal, err := b.builtins.byteLenGetter(x)
	if err != nil || lenVal == nil || goja.IsUndefined(lenVal) {
		return nil, errors.New("invalid Uint8Array in result")
	}
	byteLen := lenVal.ToInteger()
	if byteLen < 0 || byteLen > MaxExportStringBytes || base64.StdEncoding.EncodedLen(int(byteLen)) > MaxExportStringBytes {
		return nil, fmt.Errorf("Uint8Array base64 length exceeds maximum (%d bytes)", MaxExportStringBytes)
	}
	raw, ok := x.Export().([]byte)
	if !ok {
		return nil, errors.New("invalid Uint8Array backing buffer")
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	b.totalBytes += len(encoded)
	if b.totalBytes > MaxExportTotalBytes {
		return nil, fmt.Errorf("result exceeds maximum export size (%d bytes)", MaxExportTotalBytes)
	}
	return encoded, nil
}

var legacyNamespaces = map[string]string{
	"persona": "persona tool names are exposed directly under tools (for example tools.task_update); use tools.list() to see this session's tools",
	"kb":      "knowledge tools are exposed directly under tools (for example tools.kb_search); use tools.list() to see this session's tools",
	"todos":   "task tools are exposed directly under tools (for example tools.task_list); use tools.list() to see this session's tools",
	"todo":    "task tools are exposed directly under tools (for example tools.task_list); use tools.list() to see this session's tools",
}

func explainRejection(vm *goja.Runtime, b *pristineBuiltins, v goja.Value, names []string) string {
	msg := safeRejectionMessage(vm, b, v)
	if strings.HasPrefix(msg, "ReferenceError: ") {
		name := strings.TrimPrefix(msg, "ReferenceError: ")
		name = strings.TrimSuffix(name, " is not defined")
		if _, ok := legacyNamespaces[name]; ok {
			return msg + "; " + legacyNamespaceHint(name, names)
		}
	}
	if strings.HasPrefix(msg, "TypeError: Object has no member '") {
		member := strings.TrimPrefix(msg, "TypeError: Object has no member '")
		member = strings.TrimSuffix(member, "'")
		if suggestion := closestToolName(member, names); suggestion != "" {
			return msg + "; did you mean tools." + suggestion + "? Call tools.list() for available names"
		}
		return msg + "; call tools.list() for available names"
	}
	return msg
}

func legacyNamespaceHint(name string, names []string) string {
	var matches []string
	for _, candidate := range names {
		lower := normalizeToolName(candidate)
		switch name {
		case "kb":
			if strings.Contains(lower, "kb") {
				matches = append(matches, candidate)
			}
		case "persona", "todo", "todos":
			if name == "persona" {
				if strings.Contains(lower, "task") || strings.Contains(lower, "todo") {
					matches = append(matches, candidate)
				}
			} else if strings.Contains(lower, "todo") || strings.Contains(lower, "task") {
				matches = append(matches, candidate)
			}
		}
		if len(matches) >= 3 {
			break
		}
	}
	if len(matches) > 0 {
		return "expose these tools directly under tools (for example tools." + matches[0] + "); call tools.list() for the full list"
	}
	return "expose tools directly under tools; call tools.list() for available names"
}

func catalogNames(catalog map[string]ToolSpec) []string {
	names := make([]string, 0, len(catalog))
	for name := range catalog {
		if !IsMetaTool(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func unknownToolMessage(tool string, catalog map[string]ToolSpec) string {
	suggestion := closestToolName(tool, catalogNames(catalog))
	tool = truncateUTF8(tool, maxShownNameRunes)
	if suggestion != "" {
		return fmt.Sprintf("tool %q is not in this session's catalog; did you mean %q? Call tools.list() for available names", tool, suggestion)
	}
	return fmt.Sprintf("tool %q is not in this session's catalog; call tools.list() for available names", tool)
}

const (
	// maxNameTypos is how far a mistyped name may be from the one suggested for it.
	maxNameTypos = 3
	// maxSuggestNameBytes is well above any real tool name. The comparison runs in
	// Go, where the script timeout cannot interrupt it, so its input is bounded.
	maxSuggestNameBytes = 256
	// maxShownNameRunes keeps a script-made name from filling the error message.
	maxShownNameRunes = 64
)

func closestToolName(tool string, names []string) string {
	if tool == "" || len(tool) > maxSuggestNameBytes {
		return ""
	}
	needle := normalizeToolName(tool)
	needleRunes := utf8.RuneCountInString(needle)
	best, bestDistance := "", maxNameTypos+1
	for _, candidate := range names {
		normalized := normalizeToolName(candidate)
		// The distance is never below the difference in length.
		if gap := utf8.RuneCountInString(normalized) - needleRunes; gap > maxNameTypos || gap < -maxNameTypos {
			continue
		}
		distance := levenshtein(needle, normalized)
		if distance < bestDistance {
			best, bestDistance = candidate, distance
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = minInt(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func minInt(values ...int) int {
	best := values[0]
	for _, v := range values[1:] {
		if v < best {
			best = v
		}
	}
	return best
}

func isArrayIndexKey(key string) bool {
	if key == "" {
		return false
	}
	n, err := strconv.ParseUint(key, 10, 32)
	if err != nil || n >= uint64(^uint32(0)) {
		return false
	}
	return strconv.FormatUint(n, 10) == key
}

func validateWriteIntents(code string, run *sandboxRun) error {
	// The VM wraps the source in an async function; parse it in the same shape so
	// top-level await is accepted before the scan.
	wrapped := "(async function() {\n" + code + "\n})()"
	program, err := parser.ParseFile(nil, "code_exec.js", wrapped, 0)
	if err != nil {
		// Syntax errors are reported by the VM with its existing parser message.
		return nil
	}

	// The parsed program is the wrapper IIFE. Validate only the wrapper's
	// direct statements; the function itself executes immediately, while nested
	// function bodies may be deferred. Calls inside branches, loops, handlers,
	// ternaries, or short-circuit expressions are checked when reached by the
	// runtime write gate.
	body := program.Body
	if expression, ok := firstExpression(program.Body); ok {
		if call, ok := expression.(*ast.CallExpression); ok {
			if function, ok := call.Callee.(*ast.FunctionLiteral); ok && function.Body != nil {
				body = function.Body.List
			}
		}
	}
	_, err = preflightStatements(body, run)
	return err
}

// Return true when an explicit exit can skip the remaining statements.
// Within conditional paths only look for exits. Never enter nested functions.
func preflightStatements(body []ast.Statement, run *sandboxRun) (bool, error) {
	for _, statement := range body {
		if block, ok := statement.(*ast.BlockStatement); ok {
			if exits, err := preflightStatements(block.List, run); exits || err != nil {
				return exits, err
			}
			continue
		}
		if err := checkInevitableWriteStatement(statement, run); err != nil {
			return false, err
		}
		if mayExitScript(statement) {
			return true, nil
		}
	}
	return false, nil
}

func mayExitScript(statement ast.Statement) bool {
	switch s := statement.(type) {
	case *ast.ReturnStatement, *ast.ThrowStatement:
		return true
	case *ast.BlockStatement:
		for _, child := range s.List {
			if mayExitScript(child) {
				return true
			}
		}
	case *ast.IfStatement:
		return mayExitScript(s.Consequent) || mayExitScript(s.Alternate)
	case *ast.WhileStatement:
		return mayExitScript(s.Body)
	case *ast.DoWhileStatement:
		return mayExitScript(s.Body)
	case *ast.ForStatement:
		return mayExitScript(s.Body)
	case *ast.ForInStatement:
		return mayExitScript(s.Body)
	case *ast.ForOfStatement:
		return mayExitScript(s.Body)
	case *ast.WithStatement:
		return mayExitScript(s.Body)
	case *ast.LabelledStatement:
		return mayExitScript(s.Statement)
	case *ast.SwitchStatement:
		for _, clause := range s.Body {
			for _, child := range clause.Consequent {
				if mayExitScript(child) {
					return true
				}
			}
		}
	case *ast.TryStatement:
		return mayExitScript(s.Body) || s.Catch != nil && mayExitScript(s.Catch.Body) ||
			s.Finally != nil && mayExitScript(s.Finally)
	}
	return false
}

func firstExpression(statements []ast.Statement) (ast.Expression, bool) {
	if len(statements) != 1 {
		return nil, false
	}
	expression, ok := statements[0].(*ast.ExpressionStatement)
	if !ok {
		return nil, false
	}
	return expression.Expression, true
}

func checkInevitableWriteStatement(statement ast.Statement, run *sandboxRun) error {
	switch s := statement.(type) {
	case *ast.ExpressionStatement:
		return checkInevitableWriteExpression(s.Expression, run)
	case *ast.ReturnStatement:
		return checkInevitableWriteExpression(s.Argument, run)
	case *ast.ThrowStatement:
		return checkInevitableWriteExpression(s.Argument, run)
	case *ast.VariableStatement:
		for _, binding := range s.List {
			if err := checkInevitableWriteExpression(binding.Initializer, run); err != nil {
				return err
			}
		}
	case *ast.LexicalDeclaration:
		for _, binding := range s.List {
			if err := checkInevitableWriteExpression(binding.Initializer, run); err != nil {
				return err
			}
		}
	case *ast.EmptyStatement:
		// Nothing to execute.
	case *ast.IfStatement, *ast.WhileStatement, *ast.DoWhileStatement,
		*ast.ForStatement, *ast.ForInStatement, *ast.ForOfStatement,
		*ast.SwitchStatement, *ast.TryStatement, *ast.WithStatement,
		*ast.LabelledStatement, *ast.FunctionDeclaration, *ast.ClassDeclaration:
		// Control flow and deferred function/class bodies are not guaranteed to
		// run. The runtime gate validates their write calls when reached.
	default:
		// Keep syntax we do not model conservative: do not preflight possible
		// writes inside an unknown statement shape.
	}
	return nil
}

func checkInevitableWriteExpression(expr ast.Expression, run *sandboxRun) error {
	if expr == nil {
		return nil
	}

	switch e := expr.(type) {
	case *ast.CallExpression:
		if err := checkWriteCall(e, run); err != nil {
			return err
		}
		if err := checkInevitableWriteExpression(e.Callee, run); err != nil {
			return err
		}
		for _, arg := range e.ArgumentList {
			if err := checkInevitableWriteExpression(arg, run); err != nil {
				return err
			}
		}
	case *ast.NewExpression:
		return checkInevitableWriteExpression(e.Callee, run)
	case *ast.AwaitExpression:
		return checkInevitableWriteExpression(e.Argument, run)
	case *ast.YieldExpression:
		return checkInevitableWriteExpression(e.Argument, run)
	case *ast.UnaryExpression:
		return checkInevitableWriteExpression(e.Operand, run)
	case *ast.AssignExpression:
		return checkWriteOperands(e.Operator, e.Left, e.Right, run)
	case *ast.BinaryExpression:
		return checkWriteOperands(e.Operator, e.Left, e.Right, run)
	case *ast.ConditionalExpression:
		return checkInevitableWriteExpression(e.Test, run)
	case *ast.SequenceExpression:
		for _, child := range e.Sequence {
			if err := checkInevitableWriteExpression(child, run); err != nil {
				return err
			}
		}
	case *ast.DotExpression:
		return checkInevitableWriteExpression(e.Left, run)
	case *ast.BracketExpression:
		if err := checkInevitableWriteExpression(e.Left, run); err != nil {
			return err
		}
		return checkInevitableWriteExpression(e.Member, run)
	case *ast.ObjectLiteral:
		for _, property := range e.Value {
			if err := checkInevitableWriteExpression(property, run); err != nil {
				return err
			}
		}
	case *ast.PropertyShort:
		return checkInevitableWriteExpression(e.Initializer, run)
	case *ast.PropertyKeyed:
		if err := checkInevitableWriteExpression(e.Key, run); err != nil {
			return err
		}
		return checkInevitableWriteExpression(e.Value, run)
	case *ast.ArrayLiteral:
		for _, child := range e.Value {
			if err := checkInevitableWriteExpression(child, run); err != nil {
				return err
			}
		}
	case *ast.SpreadElement:
		return checkInevitableWriteExpression(e.Expression, run)
	case *ast.TemplateLiteral:
		for _, child := range e.Expressions {
			if err := checkInevitableWriteExpression(child, run); err != nil {
				return err
			}
		}
	case *ast.FunctionLiteral, *ast.ArrowFunctionLiteral:
		// Deferred; runtime gate handles calls when invoked.
	default:
		// Identifiers and literals contain no calls. Unknown expression shapes
		// are not preflighted rather than guessed.
	}
	return nil
}

func checkWriteOperands(op token.Token, left, right ast.Expression, run *sandboxRun) error {
	if err := checkInevitableWriteExpression(left, run); err != nil {
		return err
	}
	// Goja normalizes logical assignments to the same tokens as &&, || and ??.
	switch op {
	case token.LOGICAL_AND, token.LOGICAL_OR, token.COALESCE:
		return nil
	}
	return checkInevitableWriteExpression(right, run)
}

func checkWriteCall(call *ast.CallExpression, run *sandboxRun) error {
	fn, ok := writeCallName(call.Callee)
	if !ok || len(call.ArgumentList) == 0 {
		return nil
	}
	literal, ok := call.ArgumentList[0].(*ast.StringLiteral)
	if !ok {
		return nil
	}
	// requestWrite and plan.add trim the name too.
	tool := strings.TrimSpace(literal.Value.String())
	reason := run.exec.writeUnsupportedReason(tool)
	if fn == "plan.add" {
		reason = run.exec.planUnsupportedReason(tool)
	}
	if reason != "" {
		run.recordError(tool, "write_not_allowed", reason)
		return NewCodedError("write_not_allowed", reason)
	}
	return nil
}

func writeCallName(expr ast.Expression) (string, bool) {
	switch e := expr.(type) {
	case *ast.Identifier:
		if e.Name.String() == "requestWrite" {
			return "requestWrite", true
		}
	case *ast.DotExpression:
		if e.Identifier.Name.String() == "requestWrite" {
			if left, ok := e.Left.(*ast.Identifier); ok && left.Name.String() == "tools" {
				return "requestWrite", true
			}
		}
		if e.Identifier.Name.String() == "add" {
			if left, ok := e.Left.(*ast.Identifier); ok && left.Name.String() == "plan" {
				return "plan.add", true
			}
			if left, ok := e.Left.(*ast.DotExpression); ok &&
				left.Identifier.Name.String() == "plan" {
				if root, ok := left.Left.(*ast.Identifier); ok && root.Name.String() == "tools" {
					return "plan.add", true
				}
			}
		}
	}
	return "", false
}

// writeUnsupportedReason says why requestWrite cannot take tool, or "" when it
// can or when the host announced no list and decides at run time.
func (e *Executor) writeUnsupportedReason(tool string) string {
	if !e.writeTargets.known || e.writeTargets.has(tool) {
		return ""
	}
	if _, ok := e.catalog[tool]; !ok {
		return unknownToolMessage(tool, e.catalog)
	}
	return fmt.Sprintf("tool %q is not supported for code_exec writes; use the normal tool outside code_exec or the offered dispatch tool. Accepted code_exec write tools: %s", tool, strings.Join(e.writeTargets.names, ", "))
}

// planUnsupportedReason is writeUnsupportedReason for plan.add. An explicit
// plan target list decides first, while a host that announced only its write
// list still falls back to that check.
func (e *Executor) planUnsupportedReason(tool string) string {
	if e.planTargets.known {
		if e.planTargets.has(tool) {
			return ""
		}
		if reason := e.writeUnsupportedReason(tool); reason != "" {
			return reason
		}
		if _, ok := e.catalog[tool]; !ok {
			return unknownToolMessage(tool, e.catalog)
		}
		return fmt.Sprintf("tool %q cannot go in a plan; send it with requestWrite in its own script. plan.add accepts: %s", tool, strings.Join(e.planTargets.names, ", "))
	}
	return e.writeUnsupportedReason(tool)
}

// describeWriteTargets answers tools.writeTargets(). A nil list becomes null:
// the host did not announce it, which is not the same as accepting nothing.
func (e *Executor) describeWriteTargets() map[string]any {
	out := map[string]any{}
	describe := func(key string, enabled bool, targets targetSet) {
		switch {
		case !enabled:
			out[key] = []string{}
		case targets.known:
			out[key] = targets.names
		default:
			out[key] = nil
		}
	}
	canWrite, canPlan := e.writeHook != nil && e.maxWrites > 0, e.planHook != nil && e.maxWrites > 0
	describe("request_write", canWrite, e.writeTargets)
	describe("plan_add", canPlan, e.planTargets)
	switch {
	case !canWrite && !canPlan:
		out["note"] = "writes are not enabled in this session"
	case out["request_write"] == nil || out["plan_add"] == nil:
		out["note"] = "null means unknown: this Persona version does not announce that list, and the call itself reports an unsupported tool"
	}
	return out
}

func (b *pristineBuiltins) errorMessage(vm *goja.Runtime, obj *goja.Object) string {
	if obj.ExportType() == reflect.TypeFor[goja.Proxy]() {
		return "promise rejected"
	}
	className := obj.ClassName()
	if className == "Error" {
		name := b.errorNames[obj.Prototype()]
		if name == "" {
			name = "Error"
		}
		message := b.ownString(vm, obj, "message")
		code := b.ownString(vm, obj, "code")
		if code != "" {
			if message != "" {
				return name + " [" + code + "]: " + message
			}
			return name + " [" + code + "]"
		}
		if message != "" {
			return name + ": " + message
		}
		return name
	}
	if className == "Object" {
		// A script-supplied rejection object is untrusted: surface only an
		// explicitly safe code, never its message or other properties.
		if code := b.ownString(vm, obj, "code"); code != "" {
			return code
		}
	}
	return "promise rejected"
}

func (b *pristineBuiltins) ownString(vm *goja.Runtime, obj *goja.Object, propName string) string {
	if b.getOwnDesc == nil || b.hasOwn == nil {
		return ""
	}
	descriptor, err := b.getOwnDesc(goja.Undefined(), obj, vm.ToValue(propName))
	prop, ok := descriptor.(*goja.Object)
	if err != nil || !ok {
		return ""
	}
	own, err := b.hasOwn(goja.Undefined(), prop, vm.ToValue("value"))
	if err != nil || !own.ToBoolean() {
		return ""
	}
	value, ok := prop.Get("value").(goja.String)
	if !ok || value.Length() > 512 {
		return ""
	}
	return sanitizePublicText(value.String(), "", 200)
}

// safeRejectionMessage extracts bounded text without coercing JS objects.
func safeRejectionMessage(vm *goja.Runtime, b *pristineBuiltins, v goja.Value) string {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return "unknown error"
	}
	if obj, isObj := v.(*goja.Object); isObj {
		return b.errorMessage(vm, obj)
	}
	if _, isSym := v.(*goja.Symbol); isSym {
		return "promise rejected (symbol)"
	}
	if goja.IsBigInt(v) {
		return "promise rejected (bigint)"
	}
	if s, ok := v.(goja.String); ok {
		if s.Length() > 512 {
			return "promise rejected (string exceeds 512 chars)"
		}
		return truncateUTF8(s.String(), 240)
	}
	switch exp := v.Export().(type) {
	case bool, int64, float64:
		return fmt.Sprintf("%v", exp)
	}
	return "promise rejected"
}

// Execute runs req inside a fresh in-process goja runtime and returns an Outcome
// whose JSON() is guaranteed to be valid UTF-8 JSON within the configured output budget.
func (e *Executor) Execute(ctx context.Context, req Request) (Outcome, error) {
	start := time.Now()
	maxCalls := normalizeInt(req.maxCalls, e.defaultMaxCalls, 1, MaxCallsCap)
	maxOut := normalizeInt(req.maxOutputBytes, DefaultMaxOutputBytes, MinOutputBytes, MaxOutputBytesCap)
	timeout := normalizeTimeout(req.timeoutMS)

	failFast := func(msg string) (Outcome, error) {
		resp := execResponse{
			OK:    false,
			Error: msg,
			Stats: execStats{
				MaxCalls:       maxCalls,
				MaxOutputBytes: maxOut,
				DurationMS:     time.Since(start).Milliseconds(),
			},
		}
		return finalizeOutcome(resp, maxOut)
	}

	if strings.TrimSpace(req.code) == "" {
		return failFast("code is required")
	}
	if len(req.code) > MaxCodeBytes {
		return failFast(fmt.Sprintf("code exceeds maximum size of %d bytes", MaxCodeBytes))
	}

	argsJSON := "{}"
	switch {
	case req.hasArgsRaw:
		trimmed := bytes.TrimSpace(req.argsRaw)
		if len(trimmed) > MaxArgsBytes {
			return failFast(fmt.Sprintf("args exceed maximum size of %d bytes", MaxArgsBytes))
		}
		if len(trimmed) > 0 {
			var probe map[string]any
			if err := json.Unmarshal(trimmed, &probe); err != nil {
				return failFast("args must be a valid JSON object")
			}
			argsJSON = string(trimmed)
		}
	case req.args != nil:
		rawArgs, err := json.Marshal(req.args)
		if err != nil {
			return failFast("args must be valid JSON")
		}
		if len(rawArgs) > MaxArgsBytes {
			return failFast(fmt.Sprintf("args exceed maximum size of %d bytes", MaxArgsBytes))
		}
		argsJSON = string(rawArgs)
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	run := &sandboxRun{
		ctx:           execCtx,
		exec:          e,
		maxCalls:      maxCalls,
		maxWrites:     e.maxWrites,
		maxInputBytes: e.maxInputBytes,
	}

	if e.writeTargets.known || e.planTargets.known {
		if err := validateWriteIntents(req.code, run); err != nil {
			resp := execResponse{
				OK:    false,
				Error: err.Error(),
				Stats: execStats{
					FailedCalls:    int(run.failedCalls.Load()),
					MaxCalls:       maxCalls,
					MaxOutputBytes: maxOut,
					DurationMS:     time.Since(start).Milliseconds(),
				},
			}
			return finalizeOutcome(resp, maxOut)
		}
	}

	resultVal, execErr := runInVM(execCtx, run, argsJSON, req.code)

	resp := execResponse{
		OK: execErr == nil,
		Stats: execStats{
			Calls:          int(run.callsUsed.Load()),
			FailedCalls:    int(run.failedCalls.Load()),
			WriteCalls:     int(run.writesUsed.Load()),
			DurationMS:     time.Since(start).Milliseconds(),
			MaxCalls:       maxCalls,
			MaxOutputBytes: maxOut,
		},
	}

	run.errMu.Lock()
	if len(run.errors) > 0 {
		resp.Errors = append([]callError(nil), run.errors...)
	}
	run.errMu.Unlock()

	if execErr != nil {
		resp.Error = execErr.Error()
		return finalizeOutcome(resp, maxOut)
	}
	resp.Result = resultVal
	return finalizeOutcome(resp, maxOut)
}

func finalizeOutcome(resp execResponse, maxOut int) (Outcome, error) {
	raw, truncated, err := marshalBounded(resp, maxOut)
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{
		raw:         raw,
		ok:          resp.OK,
		errMsg:      resp.Error,
		calls:       resp.Stats.Calls,
		failedCalls: resp.Stats.FailedCalls,
		writeCalls:  resp.Stats.WriteCalls,
		durationMS:  resp.Stats.DurationMS,
		outputBytes: len(raw),
		truncated:   truncated,
	}, nil
}

// runInVM creates a fresh goja VM, keeps the cooperative timeout watchdog and
// panic recovery active across script execution, Promise resolution, error
// extraction, and bounded result export, and stops the watchdog only after the
// last VM touch completes. The recover() path never invokes any user JS code.
func runInVM(execCtx context.Context, run *sandboxRun, argsJSON string, code string) (result any, retErr error) {
	vm := goja.New()
	vm.SetMaxCallStackSize(MaxCallStackSize)

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-execCtx.Done():
			vm.Interrupt(errExecTimeout)
		case <-done:
		}
	}()

	// Never invoke any JS accessor, Error(), String(), or Export() on recovered
	// values: classify strictly by Go context/type and return a fixed Go message.
	defer func() {
		r := recover()
		if run.stopped {
			result, retErr = run.stopResult, run.stopError
			return
		}
		if r != nil {
			if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
				retErr = errors.New("execution timed out")
				return
			}
			if errors.Is(execCtx.Err(), context.Canceled) {
				retErr = errors.New("execution cancelled")
				return
			}
			if _, ok := r.(*goja.InterruptedError); ok {
				retErr = errors.New("execution interrupted")
				return
			}
			if _, ok := r.(*goja.Exception); ok {
				retErr = errors.New("script threw an exception")
				return
			}
			retErr = errors.New("script execution panic recovered")
		}
	}()

	builtins := capturePristineBuiltins(vm)
	if builtins.jsonParse == nil {
		return nil, errors.New("JSON.parse unavailable in VM")
	}
	formatErr := func(err error) error {
		return errors.New(formatRunError(err, execCtx, vm, builtins, run.exec.catalog))
	}

	argsJS, err := builtins.jsonParse(goja.Undefined(), vm.ToValue(argsJSON))
	if err != nil {
		return nil, formatErr(err)
	}
	_ = vm.GlobalObject().DefineDataProperty("args", argsJS, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)
	if _, err := vm.RunString(`(function deepFreeze(o) {
		if (o && typeof o === "object" && !Object.isFrozen(o)) {
			Object.freeze(o);
			for (const k of Object.keys(o)) { deepFreeze(o[k]); }
		}
	})(args);`); err != nil {
		return nil, formatErr(err)
	}

	toJSValue := func(v any) goja.Value {
		jsVal, err := builtins.parseJSON(vm, v)
		if err != nil {
			panic(newJSError(vm, "encode_error", "failed to materialize tool result"))
		}
		return jsVal
	}

	invokeDirect := func(toolName string, argVals []goja.Value) goja.Value {
		params, err := extractObjectParams(execCtx, vm, builtins, toolName, argVals)
		if err != nil {
			code, msg := sanitizeError(err)
			run.recordError(toolName, code, msg)
			panic(newJSError(vm, code, msg))
		}
		res, errCode, errMsg := run.invokeRead(toolName, params)
		if errMsg != "" {
			panic(newJSError(vm, errCode, errMsg))
		}
		return toJSValue(res)
	}

	callFn := func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(newJSError(vm, "invalid_params", "call requires a tool name"))
		}
		nameVal, err := exportBounded(vm, call.Arguments[0], 0, newExportBudget(execCtx, builtins))
		if err != nil {
			code, msg := sanitizeError(NewCodedError("invalid_params", err.Error()))
			panic(newJSError(vm, code, msg))
		}
		toolName, ok := nameVal.(string)
		if !ok || strings.TrimSpace(toolName) == "" {
			panic(newJSError(vm, "invalid_params", "call requires a non-empty string tool name"))
		}
		var rest []goja.Value
		if len(call.Arguments) > 1 {
			rest = call.Arguments[1:]
		}
		return invokeDirect(toolName, rest)
	}

	listFn := func(goja.FunctionCall) goja.Value {
		items := make([]map[string]any, 0, len(run.exec.readTools))
		for _, spec := range run.exec.readTools {
			entry := map[string]any{
				"name":        spec.name,
				"description": spec.description,
			}
			if spec.group != "" {
				entry["group"] = spec.group
			}
			items = append(items, entry)
		}
		jsItems := toJSValue(items)
		if arr, ok := jsItems.(*goja.Object); ok && arr.ClassName() == "Array" {
			for i := 0; i < len(items); i++ {
				item := arr.Get(strconv.Itoa(i))
				if obj, ok := item.(*goja.Object); ok {
					name := items[i]["name"].(string)
					_ = obj.DefineDataProperty("toString", vm.ToValue(func(goja.FunctionCall) goja.Value {
						return vm.ToValue(name)
					}), goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)
				}
			}
		}
		return jsItems
	}

	requestWriteFn, planObj := run.writeAPI(vm, builtins, toJSValue)

	batchFn := func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 || goja.IsUndefined(call.Arguments[0]) || goja.IsNull(call.Arguments[0]) {
			return toJSValue([]any{})
		}
		tasks, err := decodeBatchTasks(execCtx, vm, builtins, call.Arguments[0])
		if err != nil {
			code, msg := sanitizeError(err)
			panic(newJSError(vm, code, msg))
		}
		res := run.runBatch(tasks)
		return toJSValue(res)
	}

	toolsObj := vm.NewObject()
	asyncToolsObj := vm.NewObject()
	_ = asyncToolsObj.SetPrototype(nil)
	_ = toolsObj.Set("call", callFn)
	_ = toolsObj.Set("list", listFn)
	_ = toolsObj.Set("requestWrite", requestWriteFn)
	_ = toolsObj.Set("plan", planObj)
	_ = toolsObj.Set("writeTargets", func(goja.FunctionCall) goja.Value { return toJSValue(run.exec.describeWriteTargets()) })
	_ = toolsObj.Set("batch", batchFn)
	_ = toolsObj.Set("parallel", batchFn)

	// The async function settles a native Promise on the VM thread.
	factory, err := vm.RunString(`read => async args => read(args)`)
	if err != nil {
		return nil, formatErr(err)
	}
	wrapAsync, _ := goja.AssertFunction(factory)
	for _, spec := range run.exec.readTools {
		if !isSafeJSIdentifier(spec.name) {
			continue
		}
		if _, reserved := reservedToolsProps[spec.name]; reserved {
			continue
		}
		toolName := spec.name
		read := vm.ToValue(func(call goja.FunctionCall) goja.Value {
			return invokeDirect(toolName, call.Arguments)
		})
		asyncRead, err := wrapAsync(goja.Undefined(), read)
		if err != nil {
			return nil, formatErr(err)
		}
		_ = toolsObj.Set(toolName, read)
		_ = asyncToolsObj.Set(toolName, asyncRead)
	}
	_ = toolsObj.Set("async", asyncToolsObj)

	_ = vm.GlobalObject().DefineDataProperty("tools", toolsObj, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE)
	_ = vm.Set("call", callFn)
	_ = vm.Set("batch", batchFn)
	_ = vm.Set("parallel", batchFn)
	_ = vm.Set("requestWrite", requestWriteFn)
	_ = vm.Set("plan", planObj)
	if _, err := vm.RunString(`Object.freeze(tools.async); Object.freeze(tools);`); err != nil {
		return nil, formatErr(err)
	}

	wrapped := "(async function() {\n\"use strict\";\n" + code + "\n})()"
	val, runErr := vm.RunString(wrapped)
	if runErr != nil {
		return nil, formatErr(runErr)
	}

	targetVal := val
	if val != nil && !goja.IsUndefined(val) && !goja.IsNull(val) {
		if p, ok := val.Export().(*goja.Promise); ok {
			switch p.State() {
			case goja.PromiseStateFulfilled:
				targetVal = p.Result()
			case goja.PromiseStateRejected:
				return nil, fmt.Errorf("script rejected: %s", explainRejection(vm, builtins, p.Result(), run.exec.readToolNames()))
			default:
				return nil, errors.New("script returned an unsettled promise")
			}
		}
	}

	budget := newExportBudget(execCtx, builtins)
	budget.truncate = true
	exported, err := exportBounded(vm, targetVal, 0, budget)
	if err != nil {
		return nil, formatErr(err)
	}
	return exported, nil
}

func isSafeJSIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(unicode.IsLetter(r) || r == '_' || r == '$') {
				return false
			}
			continue
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$') {
			return false
		}
	}
	return true
}

func formatRunError(err error, execCtx context.Context, vm *goja.Runtime, builtins *pristineBuiltins, catalog map[string]ToolSpec) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		return "execution timed out"
	}
	if errors.Is(err, context.Canceled) || errors.Is(execCtx.Err(), context.Canceled) {
		return "execution cancelled"
	}
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		return "execution interrupted"
	}
	var jsEx *goja.Exception
	if errors.As(err, &jsEx) {
		return explainRejection(vm, builtins, jsEx.Value(), catalogNames(catalog))
	}
	return truncateUTF8(err.Error(), 240)
}

func extractObjectParams(ctx context.Context, vm *goja.Runtime, builtins *pristineBuiltins, tool string, args []goja.Value) (map[string]any, error) {
	if len(args) == 0 || goja.IsUndefined(args[0]) || goja.IsNull(args[0]) {
		return map[string]any{}, nil
	}
	exp, err := exportBounded(vm, args[0], 0, newExportBudget(ctx, builtins))
	if err != nil {
		return nil, NewCodedError("invalid_params", err.Error())
	}
	m, ok := exp.(map[string]any)
	if !ok {
		return nil, NewCodedError("invalid_params", fmt.Sprintf("%s expects an object parameter", tool))
	}
	return m, nil
}

func decodeBatchTasks(ctx context.Context, vm *goja.Runtime, builtins *pristineBuiltins, v goja.Value) ([]batchTask, error) {
	obj, ok := v.(*goja.Object)
	if !ok || obj.ClassName() != "Array" {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	lenVal := obj.Get("length")
	if lenVal == nil || goja.IsUndefined(lenVal) {
		return []batchTask{}, nil
	}
	n := lenVal.ToInteger()
	if n < 0 || n > MaxBatchTasks {
		return nil, NewCodedError("batch_limit_exceeded", fmt.Sprintf("batch length %d exceeds maximum (%d)", n, MaxBatchTasks))
	}
	exp, err := exportBounded(vm, v, 0, newExportBudget(ctx, builtins))
	if err != nil {
		return nil, NewCodedError("invalid_params", err.Error())
	}
	raw, err := json.Marshal(exp)
	if err != nil {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	var tasks []batchTask
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return nil, NewCodedError("invalid_params", "batch tasks must be an array of {tool, params}")
	}
	return tasks, nil
}

func normalizeInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		return def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func normalizeTimeout(ms int) time.Duration {
	if ms <= 0 {
		return DefaultTimeout
	}
	d := time.Duration(ms) * time.Millisecond
	if d < MinTimeout {
		return MinTimeout
	}
	if d > MaxTimeout {
		return MaxTimeout
	}
	return d
}
