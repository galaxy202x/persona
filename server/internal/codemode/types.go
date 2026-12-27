package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// Access classification values matching Persona's tool access taxonomy.
const (
	AccessRead  = "read"
	AccessWrite = "write"
)

// Caller executes one permitted tool call on behalf of the current session.
// Implementations (such as personad mcp's callNode bridge) attach the session's
// real identity and fresh op_id and route through the manager's full security
// and approval chain.
//
// The returned payload should be the tool's raw output before head/tail output
// shaping so JSON structure stays intact inside the sandbox; Execute enforces
// the per-call input byte budget before materializing it in the VM.
type Caller interface {
	Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)
}

// CallerFunc adapts an ordinary function to Caller.
type CallerFunc func(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)

// Call invokes f.
func (f CallerFunc) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	return f(ctx, name, args)
}

// CodedError is an optional interface that errors returned by Caller or WriteHook
// may implement to surface a controlled, sanitized error code and message to the
// script. Unknown Go/transport errors are masked so internal URLs or stack details
// never leak into the sandbox.
type CodedError interface {
	error
	Code() string
}

type codedErr struct {
	code string
	msg  string
}

func (e *codedErr) Error() string { return e.msg }
func (e *codedErr) Code() string  { return e.code }

// NewCodedError returns an error carrying a sanitized code and message.
func NewCodedError(code, msg string) error {
	return &codedErr{code: code, msg: msg}
}

// ToolSpec describes one tool available in the current session's directory.
type ToolSpec struct {
	name        string
	access      string
	description string
	group       string
	inputSchema json.RawMessage
}

// NewToolSpec constructs a ToolSpec with its name, access tag ("read", "write",
// or empty/unknown, which is treated fail-closed as non-read), and description.
func NewToolSpec(name, access, description string) ToolSpec {
	return ToolSpec{
		name:        strings.TrimSpace(name),
		access:      strings.ToLower(strings.TrimSpace(access)),
		description: strings.TrimSpace(description),
	}
}

// WithGroup returns a copy of s with the navigation group set.
func (s ToolSpec) WithGroup(group string) ToolSpec {
	s.group = strings.TrimSpace(group)
	return s
}

// WithInputSchema returns a copy of s with the JSON schema attached.
func (s ToolSpec) WithInputSchema(schema json.RawMessage) ToolSpec {
	if len(schema) > 0 {
		s.inputSchema = append(json.RawMessage(nil), schema...)
	} else {
		s.inputSchema = nil
	}
	return s
}

// Name returns the tool name.
func (s ToolSpec) Name() string { return s.name }

// Access returns the normalized access tag.
func (s ToolSpec) Access() string { return s.access }

// IsReadOnly reports whether s is explicitly classified as read-only.
func (s ToolSpec) IsReadOnly() bool { return s.access == AccessRead }

// Description returns the tool description.
func (s ToolSpec) Description() string { return s.description }

// Group returns the optional navigation group.
func (s ToolSpec) Group() string { return s.group }

// InputSchema returns a copy of the optional JSON input schema.
func (s ToolSpec) InputSchema() json.RawMessage {
	if len(s.inputSchema) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), s.inputSchema...)
}

// WriteRequest describes a single write operation requested by a sandbox script
// through requestWrite / tools.requestWrite.
type WriteRequest struct {
	tool   string
	args   json.RawMessage
	reason string
	access string
}

// NewWriteRequest constructs a validated host-facing write intent.
func NewWriteRequest(tool string, args json.RawMessage, reason, access string) WriteRequest {
	return WriteRequest{tool: strings.TrimSpace(tool), args: cloneRaw(args), reason: strings.TrimSpace(reason), access: strings.ToLower(strings.TrimSpace(access))}
}

// Tool returns the target tool name.
func (w WriteRequest) Tool() string { return w.tool }

// Args returns a copy of the JSON arguments for the write call.
func (w WriteRequest) Args() json.RawMessage {
	if len(w.args) == 0 {
		return json.RawMessage("{}")
	}
	return append(json.RawMessage(nil), w.args...)
}

// Reason returns the optional human-readable rationale provided by the script.
func (w WriteRequest) Reason() string { return w.reason }

// Access returns the tool's catalog access classification.
func (w WriteRequest) Access() string { return w.access }

const (
	writeKindDenied   = 0
	writeKindExecuted = 1
	writeKindPending  = 2
)

// WriteResult is the outcome returned by a WriteHook.
type WriteResult struct {
	kind    int
	status  string
	code    string
	message string
	payload json.RawMessage
}

// WriteExecuted constructs a WriteResult for an approved and completed write call.
func WriteExecuted(payload json.RawMessage) WriteResult {
	var cp json.RawMessage
	if len(payload) > 0 {
		cp = append(json.RawMessage(nil), payload...)
	}
	return WriteResult{kind: writeKindExecuted, payload: cp}
}

// WritePending constructs a WriteResult for a write that is awaiting user approval
// or clarification (e.g. an outward write card). The sandbox surfaces a non-error
// pending envelope so the script knows to finish the turn rather than retry.
func WritePending(status, message string, payload json.RawMessage) WriteResult {
	var cp json.RawMessage
	if len(payload) > 0 {
		cp = append(json.RawMessage(nil), payload...)
	}
	return WriteResult{
		kind:    writeKindPending,
		status:  strings.TrimSpace(status),
		message: strings.TrimSpace(message),
		payload: cp,
	}
}

// WriteDenied constructs a WriteResult for a declined or policy-blocked write.
func WriteDenied(code, message string) WriteResult {
	return WriteResult{
		kind:    writeKindDenied,
		code:    strings.TrimSpace(code),
		message: strings.TrimSpace(message),
	}
}

// WriteHook intercepts explicit single-write requests from a sandbox script so a
// host can route them through its approval chain. When nil (the default), all
// write requests are rejected with code "write_not_allowed".
type WriteHook interface {
	HandleWrite(ctx context.Context, req WriteRequest) (WriteResult, error)
}

// WriteHookFunc adapts an ordinary function to WriteHook.
type WriteHookFunc func(ctx context.Context, req WriteRequest) (WriteResult, error)

// HandleWrite invokes f.
func (f WriteHookFunc) HandleWrite(ctx context.Context, req WriteRequest) (WriteResult, error) {
	return f(ctx, req)
}

// Request is the input to Executor.Execute.
type Request struct {
	code           string
	args           map[string]any
	argsRaw        json.RawMessage
	hasArgsRaw     bool
	timeoutMS      int
	maxCalls       int
	maxOutputBytes int
}

// NewRequest constructs an execution request for the given JavaScript body.
func NewRequest(code string) Request {
	return Request{code: code}
}

// ParseRequest decodes a JSON payload (such as MCP tool arguments for code_exec)
// into a Request.
func ParseRequest(raw json.RawMessage) (Request, error) {
	if len(raw) == 0 {
		return Request{}, errors.New("request payload is empty")
	}
	var wireReq struct {
		Code           string          `json:"code"`
		Args           json.RawMessage `json:"args,omitempty"`
		TimeoutMS      int             `json:"timeout_ms,omitempty"`
		MaxCalls       int             `json:"max_calls,omitempty"`
		MaxOutputBytes int             `json:"max_output_bytes,omitempty"`
	}
	if err := json.Unmarshal(raw, &wireReq); err != nil {
		return Request{}, err
	}
	req := Request{
		code:           wireReq.Code,
		timeoutMS:      wireReq.TimeoutMS,
		maxCalls:       wireReq.MaxCalls,
		maxOutputBytes: wireReq.MaxOutputBytes,
	}
	if len(wireReq.Args) > 0 && string(wireReq.Args) != "null" {
		req.argsRaw = append(json.RawMessage(nil), wireReq.Args...)
		req.hasArgsRaw = true
	}
	return req, nil
}

// WithArgs returns a copy of r with the given JSON-serializable arguments map.
func (r Request) WithArgs(args map[string]any) Request {
	r.args = args
	r.argsRaw = nil
	r.hasArgsRaw = false
	return r
}

// WithArgsJSON returns a copy of r with raw JSON object arguments.
func (r Request) WithArgsJSON(raw json.RawMessage) Request {
	r.args = nil
	r.argsRaw = append(json.RawMessage(nil), raw...)
	r.hasArgsRaw = true
	return r
}

// WithTimeoutMS returns a copy of r with a timeout override in milliseconds.
func (r Request) WithTimeoutMS(ms int) Request {
	r.timeoutMS = ms
	return r
}

// WithMaxCalls returns a copy of r with a sub-call budget override.
func (r Request) WithMaxCalls(n int) Request {
	r.maxCalls = n
	return r
}

// WithMaxOutputBytes returns a copy of r with an output byte budget override.
func (r Request) WithMaxOutputBytes(n int) Request {
	r.maxOutputBytes = n
	return r
}

// Outcome is the result of Executor.Execute.
type Outcome struct {
	raw         []byte
	ok          bool
	errMsg      string
	calls       int
	failedCalls int
	writeCalls  int
	durationMS  int64
	outputBytes int
	truncated   bool
}

// JSON returns a copy of the bounded, valid JSON response envelope.
func (o Outcome) JSON() []byte { return append([]byte(nil), o.raw...) }

// OK reports whether script execution succeeded.
func (o Outcome) OK() bool { return o.ok }

// Error returns the top-level error message when OK is false.
func (o Outcome) Error() string { return o.errMsg }

// Calls returns the total number of sub-calls (read and write) counted against the budget.
func (o Outcome) Calls() int { return o.calls }

// FailedCalls returns the number of failed or rejected sub-calls.
func (o Outcome) FailedCalls() int { return o.failedCalls }

// WriteCalls returns the number of single-write hook invocations attempted.
func (o Outcome) WriteCalls() int { return o.writeCalls }

// DurationMS returns total execution duration in milliseconds.
func (o Outcome) DurationMS() int64 { return o.durationMS }

// OutputBytes returns the exact UTF-8 byte length of JSON().
func (o Outcome) OutputBytes() int { return o.outputBytes }

// Truncated reports whether the output envelope was structurally trimmed to fit the budget.
func (o Outcome) Truncated() bool { return o.truncated }

type config struct {
	writeHook       WriteHook
	planHook        PlanHook
	maxWrites       int
	maxWritesSet    bool
	maxInputBytes   int
	extraBlocked    map[string]struct{}
	writeTargets    targetSet
	planTargets     targetSet
	defaultMaxCalls int
}

// Option configures an Executor.
type Option func(*config)

// WithWriteHook installs a single-write interception hook (P2 approval passthrough).
// By default maxWrites is 1 when a non-nil write or plan hook is installed; use WithMaxWrites to override.
func WithWriteHook(hook WriteHook) Option {
	return func(c *config) {
		c.writeHook = hook
	}
}

// WithPlanHook installs the host's exact-card plan preparation boundary.
// By default maxWrites is 1 when a non-nil write or plan hook is installed; use WithMaxWrites to override.
func WithPlanHook(hook PlanHook) Option {
	return func(c *config) { c.planHook = hook }
}

// WithMaxWrites overrides the maximum number of write/plan requests allowed per Execute call
// when a WriteHook or PlanHook is installed (clamped to [0, MaxWritesCap]).
func WithMaxWrites(n int) Option {
	return func(c *config) {
		if n < 0 {
			n = 0
		}
		if n > MaxWritesCap {
			n = MaxWritesCap
		}
		c.maxWrites = n
		c.maxWritesSet = true
	}
}

// WithMaxInputResultBytes overrides the per-sub-call raw payload byte limit before a
// tool result is materialized into the VM (clamped to [MinInputResultBytes, MaxInputResultBytesCap]).
func WithMaxInputResultBytes(n int) Option {
	return func(c *config) {
		c.maxInputBytes = normalizeInt(n, DefaultMaxInputResultBytes, MinInputResultBytes, MaxInputResultBytesCap)
	}
}

// WithWriteTargets sets the closed set of tools the host supports through
// requestWrite. Static write intents outside this set fail before the script
// runs. Without it, the host keeps the runtime-only hook check.
func WithWriteTargets(names ...string) Option {
	return func(c *config) { c.writeTargets = newTargetSet(names) }
}

// WithPlanTargets sets the closed set of tools the host can put in a plan. It is
// separate from WithWriteTargets because a host may accept a tool as a single
// write and still be unable to prepare it as a plan item.
func WithPlanTargets(names ...string) Option {
	return func(c *config) { c.planTargets = newTargetSet(names) }
}

// targetSet is a list of tool names a host announced. The zero value means the
// host announced nothing, which differs from announcing an empty list.
type targetSet struct {
	known bool
	names []string
}

func newTargetSet(names []string) targetSet {
	clean := make([]string, 0, len(names))
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			clean = append(clean, name)
		}
	}
	slices.Sort(clean)
	return targetSet{known: true, names: slices.Compact(clean)}
}

func (t targetSet) has(name string) bool {
	_, found := slices.BinarySearch(t.names, name)
	return found
}

// WithBlockedTools adds extra tool names that must never be invoked from inside the sandbox.
func WithBlockedTools(names ...string) Option {
	return func(c *config) {
		if c.extraBlocked == nil {
			c.extraBlocked = make(map[string]struct{}, len(names))
		}
		for _, n := range names {
			k := normalizeToolName(n)
			if k != "" {
				c.extraBlocked[k] = struct{}{}
			}
		}
	}
}

// WithDefaultMaxCalls overrides the default sub-call budget when Request does not specify one.
func WithDefaultMaxCalls(n int) Option {
	return func(c *config) {
		c.defaultMaxCalls = normalizeInt(n, DefaultMaxCalls, 1, MaxCallsCap)
	}
}

var builtinMetaTools = map[string]struct{}{
	"code_exec":            {},
	"code_search":          {},
	"codemode_exec":        {},
	"codemode_search":      {},
	"persona_tool_call":    {},
	"persona_tools_search": {},
	"persona_call":         {},
	"persona_work_search":  {},
	"owner_action_prepare": {},
	"owner_action_batch":   {},
}

func normalizeToolName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// IsMetaTool reports whether name is a built-in meta or recursive code-execution tool
// that must never be invoked from inside a sandbox script.
func IsMetaTool(name string) bool {
	_, ok := builtinMetaTools[normalizeToolName(name)]
	return ok
}
