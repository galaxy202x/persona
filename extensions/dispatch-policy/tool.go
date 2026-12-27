package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/dispatch-policy/policy"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ToolName is the unique read-only MCP tool id fixed by contract batch 6.
// The extension id is dispatch-policy, whose hub prefix is dispatchpolicy_.
// The logical method name dispatch.decide is the hub adapter's binding; the
// MCP contribution name stays dispatchpolicy_decide. There is no alias.
const ToolName = "dispatchpolicy_decide"

// maxRequestBytes bounds a single decision request. Snapshots are small
// structured objects; anything larger is a malformed hub request and falls
// back to keep rather than being parsed unbounded.
const maxRequestBytes = 1 << 20

// maxEnvelopeBytes bounds the outer mcp_tools.call JSON envelope before any
// JSON decoding runs, leaving headroom for MCPToolCallParams metadata around
// a maxRequestBytes args payload.
const maxEnvelopeBytes = maxRequestBytes + 64<<10

// maxJSONDepth bounds recursive JSON container validation so deeply nested
// unknown fields fail closed without excessive stack or CPU usage.
const maxJSONDepth = 64

var (
	errMalformedJSON = errors.New("malformed json")
	errNullField     = errors.New("unexpected null value")
)

var knownCallParamFields = map[string]struct{}{
	"contribution":     {},
	"args":             {},
	"review_ticket":    {},
	"categories":       {},
	"conversation_id":  {},
	"origin_device_id": {},
}

var knownRequestFields = map[string]struct{}{
	"schema_version":       {},
	"todo_id":              {},
	"revision":             {},
	"attempt_id":           {},
	"requirements_version": {},
	"policy_version":       {},
	"action_key":           {},
	"phase":                {},
	"task_type":            {},
	"signal":               {},
	"allowed_routes":       {},
	"current_route":        {},
	"locked":               {},
	"quality_failures":     {},
	"stall_confirmed":      {},
	"trigger_id":           {},
	"failure_id":           {},
}

// decideTool implements mcp_tools.call for the single read-only decision tool.
// It never returns a routing-changing error: every failure mode is encoded as
// a keep proposal (or a coded error only for protocol-level misuse such as an
// unknown contribution). The hub treats keep exactly like its original path.
type decideTool struct{}

func (decideTool) call(ctx context.Context, raw json.RawMessage) (any, error) {
	if len(raw) > maxEnvelopeBytes {
		return keepText(policy.Keep(policy.Request{}, policy.ReasonBadRequestFallback)), nil
	}
	params, argsPresent, err := decodeCallParams(raw)
	if err != nil {
		// A corrupt or ambiguous envelope cannot safely name a contribution;
		// answer a keep proposal rather than a routing-changing result.
		return keepText(policy.Keep(policy.Request{}, policy.ReasonBadRequestFallback)), nil
	}
	if params.Contribution != ToolName {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown dispatch policy tool"}
	}
	if len(params.Args) > maxRequestBytes {
		return keepText(policy.Keep(policy.Request{}, policy.ReasonBadRequestFallback)), nil
	}

	req, err := decodeRequest(params.Args, argsPresent)
	if err != nil {
		fallback := policy.Keep(extractEcho(params.Args), policy.ReasonBadRequestFallback)
		return keepText(fallback), nil
	}

	resp := decideSafe(ctx, req)
	return keepText(resp), nil
}

// decodeCallParams parses the outer mcp_tools.call envelope strictly: it
// requires one JSON object, rejects duplicate or case-folded collisions on
// known MCPToolCallParams fields, and defers deep validation of args to
// decodeRequest so partial correlation echo still works on malformed args.
func decodeCallParams(raw json.RawMessage) (wire.MCPToolCallParams, bool, error) {
	var params wire.MCPToolCallParams
	fields, err := decodeStrictObject(raw, knownCallParamFields, "args")
	if err != nil {
		return params, false, err
	}
	if err := decodeStringInto(fields, "contribution", (*string)(&params.Contribution)); err != nil {
		return params, false, err
	}
	if err := decodeStringInto(fields, "review_ticket", (*string)(&params.ReviewTicket)); err != nil {
		return params, false, err
	}
	if err := decodeStringInto(fields, "conversation_id", (*string)(&params.ConversationID)); err != nil {
		return params, false, err
	}
	if err := decodeStringInto(fields, "origin_device_id", (*string)(&params.OriginDeviceID)); err != nil {
		return params, false, err
	}
	if v, ok := fields["categories"]; ok {
		list, err := decodeNullableStringSlice(v)
		if err != nil {
			return params, false, err
		}
		params.Categories = list
	}
	if v, ok := fields["args"]; ok {
		params.Args = wire.MCPToolArguments(v)
		return params, true, nil
	}
	return params, false, nil
}

// decodeRequest parses the contract request strictly. Unknown fields are
// ignored on purpose for forward compatibility with future contract batches,
// but duplicate keys at any depth, case/Unicode-folded variants of known
// schema fields, explicit null on non-nullable fields, and non-object args
// fail closed.
func decodeRequest(args wire.MCPToolArguments, argsPresent bool) (policy.Request, error) {
	var req policy.Request
	if !argsPresent || len(args) == 0 {
		// The conformance harness calls with {}; omitted args produce zero
		// values that fail the schema-version check into a keep response.
		return req, nil
	}
	fields, err := decodeStrictObject(args, knownRequestFields, "")
	if err != nil {
		return req, err
	}
	strTargets := map[string]*string{
		"todo_id":              &req.TodoID,
		"revision":             &req.Revision,
		"attempt_id":           &req.AttemptID,
		"requirements_version": &req.RequirementsVersion,
		"policy_version":       &req.PolicyVersion,
		"action_key":           &req.ActionKey,
		"phase":                &req.Phase,
		"task_type":            &req.TaskType,
		"signal":               &req.Signal,
		"current_route":        &req.CurrentRoute,
		"trigger_id":           &req.TriggerID,
		"failure_id":           &req.FailureID,
	}
	for k, raw := range fields {
		if dst, ok := strTargets[k]; ok {
			v, err := decodeNonNullString(raw)
			if err != nil {
				return req, err
			}
			*dst = v
			continue
		}
		switch k {
		case "schema_version":
			v, err := decodeNonNullInt(raw)
			if err != nil {
				return req, err
			}
			req.SchemaVersion = v
		case "allowed_routes":
			v, err := decodeNullableStringSlice(raw)
			if err != nil {
				return req, err
			}
			req.AllowedRoutes = v
		case "locked":
			v, err := decodeNonNullBool(raw)
			if err != nil {
				return req, err
			}
			req.Locked = v
		case "quality_failures":
			v, err := decodeNullableIntPtr(raw)
			if err != nil {
				return req, err
			}
			req.QualityFailures = v
		case "stall_confirmed":
			v, err := decodeNonNullBool(raw)
			if err != nil {
				return req, err
			}
			req.StallConfirmed = v
		}
	}
	return req, nil
}

func decodeStringInto(fields map[string]json.RawMessage, key string, dst *string) error {
	raw, ok := fields[key]
	if !ok {
		return nil
	}
	v, err := decodeNonNullString(raw)
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

// decodeStrictObject parses one top-level JSON object with no trailing data.
// It rejects duplicate keys at any object depth, rejects any top-level key
// that folds (case or Unicode EqualFold) onto a known canonical field without
// exact equality, and enforces maxJSONDepth. Values for knownFields are
// returned as RawMessage; genuinely unknown fields are validated and skipped.
// If deferKey is non-empty, deep validation of that key's value is skipped so
// the caller can validate it separately.
func decodeStrictObject(data []byte, knownFields map[string]struct{}, deferKey string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errMalformedJSON
	}
	seen := make(map[string]struct{})
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return nil, errMalformedJSON
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, errMalformedJSON
		}
		if _, dup := seen[key]; dup {
			return nil, errMalformedJSON
		}
		seen[key] = struct{}{}

		if _, known := knownFields[key]; known {
			var rawVal json.RawMessage
			if err := dec.Decode(&rawVal); err != nil {
				return nil, errMalformedJSON
			}
			if key != deferKey {
				if err := validateRawJSON(rawVal, 1); err != nil {
					return nil, err
				}
			}
			fields[key] = rawVal
			continue
		}
		if matchesAnyFold(key, knownFields) {
			return nil, errMalformedJSON
		}
		if err := walkJSONValue(dec, 1, true); err != nil {
			return nil, err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, errMalformedJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errMalformedJSON
	}
	return fields, nil
}

func matchesAnyFold(key string, known map[string]struct{}) bool {
	for k := range known {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

func validateRawJSON(raw json.RawMessage, depth int) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := walkJSONValue(dec, depth, true); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errMalformedJSON
	}
	return nil
}

func walkJSONValue(dec *json.Decoder, depth int, rejectDuplicateKeys bool) error {
	if depth > maxJSONDepth {
		return errMalformedJSON
	}
	tok, err := dec.Token()
	if err != nil {
		return errMalformedJSON
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		var seen map[string]struct{}
		if rejectDuplicateKeys {
			seen = make(map[string]struct{})
		}
		for dec.More() {
			ktok, err := dec.Token()
			if err != nil {
				return errMalformedJSON
			}
			key, ok := ktok.(string)
			if !ok {
				return errMalformedJSON
			}
			if rejectDuplicateKeys {
				if _, dup := seen[key]; dup {
					return errMalformedJSON
				}
				seen[key] = struct{}{}
			}
			if err := walkJSONValue(dec, depth+1, rejectDuplicateKeys); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errMalformedJSON
		}
	case '[':
		for dec.More() {
			if err := walkJSONValue(dec, depth+1, rejectDuplicateKeys); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errMalformedJSON
		}
	default:
		return errMalformedJSON
	}
	return nil
}

// extractEcho recovers unambiguous exact-case correlation fields from a
// syntactically valid JSON object whose full Request decode failed. Any
// duplicate, case-folded, or non-string correlation field is cleared so a
// malformed payload cannot spoof echoed metadata.
func extractEcho(args wire.MCPToolArguments) policy.Request {
	if len(args) == 0 {
		return policy.Request{}
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return policy.Request{}
	}
	type echoField struct {
		val     string
		seen    bool
		tainted bool
	}
	var ak, rev, pv echoField
	handle := func(f *echoField, exact bool, raw json.RawMessage) {
		if !exact || f.seen || f.tainted {
			f.tainted = true
			f.seen = true
			f.val = ""
			return
		}
		f.seen = true
		s, err := decodeNonNullString(raw)
		if err != nil {
			f.tainted = true
			f.val = ""
			return
		}
		f.val = s
	}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return policy.Request{}
		}
		key, ok := ktok.(string)
		if !ok {
			return policy.Request{}
		}
		switch {
		case strings.EqualFold(key, "action_key"):
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return policy.Request{}
			}
			handle(&ak, key == "action_key", raw)
		case strings.EqualFold(key, "revision"):
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return policy.Request{}
			}
			handle(&rev, key == "revision", raw)
		case strings.EqualFold(key, "policy_version"):
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return policy.Request{}
			}
			handle(&pv, key == "policy_version", raw)
		default:
			if err := walkJSONValue(dec, 1, false); err != nil {
				return policy.Request{}
			}
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return policy.Request{}
	}
	if _, err := dec.Token(); err != io.EOF {
		return policy.Request{}
	}
	var out policy.Request
	if ak.seen && !ak.tainted {
		out.ActionKey = ak.val
	}
	if rev.seen && !rev.tainted {
		out.Revision = rev.val
	}
	if pv.seen && !pv.tainted {
		out.PolicyVersion = pv.val
	}
	return out
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeNonNullString(raw json.RawMessage) (string, error) {
	if isJSONNull(raw) {
		return "", errNullField
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	return v, nil
}

func decodeNonNullInt(raw json.RawMessage) (int, error) {
	if isJSONNull(raw) {
		return 0, errNullField
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, err
	}
	return v, nil
}

func decodeNullableIntPtr(raw json.RawMessage) (*int, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func decodeNonNullBool(raw json.RawMessage) (bool, error) {
	if isJSONNull(raw) {
		return false, errNullField
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, err
	}
	return v, nil
}

func decodeNullableStringSlice(raw json.RawMessage) ([]string, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, err := decodeNonNullString(item)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

// decideSafe applies a panic guard around the pure judgement; cancellation and
// timeout are handled inside policy.DecideContext. Both are part of the
// fallback contract: the hub must receive a keep proposal and continue with its
// original dispatch.
func decideSafe(ctx context.Context, req policy.Request) (out policy.Response) {
	defer func() {
		if r := recover(); r != nil {
			out = policy.Keep(req, policy.ReasonPanicFallback)
			_ = r
		}
	}()
	return policy.DecideContext(ctx, req)
}

func keepText(resp policy.Response) wire.MCPToolCallResult {
	b, err := json.Marshal(resp)
	if err != nil {
		// Response is a flat struct of strings/int; marshalling cannot fail,
		// but stay safe with a minimal keep document.
		b = []byte(fmt.Sprintf(`{"schema_version":1,"action":"keep","reason":%q}`, policy.ReasonPanicFallback))
	}
	return wire.MCPToolCallResult{Text: string(b)}
}
