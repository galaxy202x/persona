// Package memoryrpc provides pure request validation, budget clamping and wire
// response parsing for optional read-only and feedback memory extension RPCs.
//
//persona:layer library
package memoryrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	DefaultTimeout   = 4500 * time.Millisecond
	MaxTimeout       = 8000 * time.Millisecond
	MaxResponseBytes = 32 << 10

	BriefDefaultMaxBytes = 1536
	BriefMinMaxBytes     = 512
	BriefMaxMaxBytes     = 1536
	BriefProbeFork       = "capability probe"

	RecallDefaultMaxBytes    = 1400
	RecallPhaseShiftMaxBytes = 600
	RecallMissRetryMaxBytes  = 600
	RecallToolErrorMaxBytes  = 256
	RecallMinMaxBytes        = 128
	RecallMaxMaxBytes        = 1400

	RecallDefaultTimeout   = 250 * time.Millisecond
	RecallToolErrorTimeout = 150 * time.Millisecond

	RecallSessionIDBytesMost   = 128
	RecallQueryBytesMost       = 1024
	RecallCallerSceneBytesMost = 64
	RecallAuthorizedTiersMost  = 8
	RecallToolScopesMost       = 8
	RecallKindsMost            = 8
	RecallItemIDsMost          = 16
	RecallExcludeIDsMost       = 64

	SourceRefsMost     = 3
	SourceRefBytesMost = 128
	FeedbackEventsMost = 32
)

// Stable transport validation errors re-exported by extmgr so callers match
// with errors.Is without inspecting message text.
var (
	ErrMethodUnknown    = errors.New("unknown_method")
	ErrResponseTooLarge = errors.New("response_too_large")
	ErrResponseInvalid  = errors.New("response_invalid")
	ErrRequestInvalid   = errors.New("request_invalid")
)

// MethodTimeout clamps a caller budget in milliseconds to the generic memory
// method timeout bounds.
func MethodTimeout(budgetMS int) time.Duration {
	timeout := DefaultTimeout
	if budgetMS > 0 {
		timeout = time.Duration(budgetMS) * time.Millisecond
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	if timeout < time.Millisecond {
		timeout = time.Millisecond
	}
	return timeout
}

// RecallTimeout clamps a memory.recall caller budget so first-token and hook
// paths stay tightly bounded.
func RecallTimeout(trigger wire.MemoryRecallTrigger, budgetMS int) time.Duration {
	timeout := RecallDefaultTimeout
	if trigger == wire.MemoryRecallTriggerToolError {
		timeout = RecallToolErrorTimeout
	}
	if budgetMS > 0 {
		timeout = time.Duration(budgetMS) * time.Millisecond
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	if timeout < time.Millisecond {
		timeout = time.Millisecond
	}
	return timeout
}

// MethodRemainingMS reports the remaining milliseconds on ctx's deadline, or
// fallback if ctx carries no deadline.
func MethodRemainingMS(ctx context.Context, fallback time.Duration) int {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < time.Millisecond {
			return 1
		}
		return int(remaining / time.Millisecond)
	}
	if fallback < time.Millisecond {
		return 1
	}
	return int(fallback / time.Millisecond)
}

// BriefMaxBytes clamps a tension-brief response byte budget to protocol bounds.
func BriefMaxBytes(value int) int {
	if value == 0 {
		return BriefDefaultMaxBytes
	}
	if value < BriefMinMaxBytes {
		return BriefMinMaxBytes
	}
	if value > BriefMaxMaxBytes {
		return BriefMaxMaxBytes
	}
	return value
}

// BriefProbe builds the non-sensitive probe payload used for undeclared
// tension-brief capability detection.
func BriefProbe(contribution string, timeout time.Duration) wire.MemoryTensionBriefParams {
	return wire.MemoryTensionBriefParams{
		Contribution: contribution,
		Trigger:      "topic_open",
		Domain:       "general",
		CurrentFork:  BriefProbeFork,
		MaxBytes:     BriefMinMaxBytes,
		BudgetMs:     int(timeout / time.Millisecond),
	}
}

// RecallMaxBytes returns the effective byte ceiling for a recall trigger.
func RecallMaxBytes(trigger wire.MemoryRecallTrigger, requested int) int {
	limit := RecallDefaultMaxBytes
	switch trigger {
	case wire.MemoryRecallTriggerPhaseShift:
		limit = RecallPhaseShiftMaxBytes
	case wire.MemoryRecallTriggerMissRetry:
		limit = RecallMissRetryMaxBytes
	case wire.MemoryRecallTriggerToolError:
		limit = RecallToolErrorMaxBytes
	}
	if requested > 0 {
		limit = requested
	}
	if limit < RecallMinMaxBytes {
		return RecallMinMaxBytes
	}
	if limit > RecallMaxMaxBytes {
		return RecallMaxMaxBytes
	}
	return limit
}

// NormalizeCallerScene canonicalizes raw into one of the eight closed
// wire.MemoryCallerScene values. Empty or unrecognized scenes fail closed to
// wire.MemoryCallerSceneWorkSpace so scene-scoped RPCs never travel with an
// empty or unknown caller_scene.
func NormalizeCallerScene(raw wire.MemoryCallerScene) wire.MemoryCallerScene {
	s := wire.MemoryCallerScene(strings.ToLower(strings.TrimSpace(string(raw))))
	if s.Valid() {
		return s
	}
	return wire.MemoryCallerSceneWorkSpace
}

// NormalizeAuthorizedTiers returns deduplicated, lowercase authorized tiers
// ("life", "health") when scene is third_party_ext (capped at
// RecallAuthorizedTiersMost), and nil for every other scene.
func NormalizeAuthorizedTiers(scene wire.MemoryCallerScene, tiers []string) []string {
	if NormalizeCallerScene(scene) != wire.MemoryCallerSceneThirdPartyExt || len(tiers) == 0 {
		return nil
	}
	var out []string
	for _, raw := range tiers {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t != "life" && t != "health" {
			continue
		}
		if slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
		if len(out) >= RecallAuthorizedTiersMost {
			break
		}
	}
	return out
}

// PrepareSceneParams fills the verified contribution and fail-closed caller
// scene metadata on a scene-scoped memory.entries request.
func PrepareSceneParams(p *wire.MemoryEntriesParams, contribution string) {
	p.Contribution = contribution
	p.CallerScene = NormalizeCallerScene(p.CallerScene)
	p.AuthorizedTiers = NormalizeAuthorizedTiers(p.CallerScene, p.AuthorizedTiers)
}

// PrepareRecallParams fills the verified contribution, fail-closed caller scene
// metadata, and clamped byte/time budgets on a memory.recall request.
func PrepareRecallParams(p *wire.MemoryRecallParams, contribution string, callCtx context.Context, timeout time.Duration) {
	p.Contribution = contribution
	p.CallerScene = NormalizeCallerScene(p.CallerScene)
	p.AuthorizedTiers = NormalizeAuthorizedTiers(p.CallerScene, p.AuthorizedTiers)
	p.MaxBytes = RecallMaxBytes(p.Trigger, p.MaxBytes)
	p.BudgetMs = MethodRemainingMS(callCtx, timeout)
}

// ValidateRecallParams checks protocol bounds before any extension RPC is made.
func ValidateRecallParams(params wire.MemoryRecallParams) error {
	trigger := wire.MemoryRecallTrigger(strings.TrimSpace(string(params.Trigger)))
	if !trigger.Valid() {
		return fmt.Errorf("%w: trigger must be turn_open, phase_shift, tool_error, or miss_retry", ErrRequestInvalid)
	}
	if len(params.SessionID) > RecallSessionIDBytesMost {
		return fmt.Errorf("%w: session_id exceeds %d bytes", ErrRequestInvalid, RecallSessionIDBytesMost)
	}
	if len(params.Query) > RecallQueryBytesMost {
		return fmt.Errorf("%w: query exceeds %d bytes", ErrRequestInvalid, RecallQueryBytesMost)
	}
	if len(params.CallerScene) > RecallCallerSceneBytesMost {
		return fmt.Errorf("%w: caller_scene exceeds %d bytes", ErrRequestInvalid, RecallCallerSceneBytesMost)
	}
	if len(params.AuthorizedTiers) > RecallAuthorizedTiersMost {
		return fmt.Errorf("%w: authorized_tiers exceeds %d items", ErrRequestInvalid, RecallAuthorizedTiersMost)
	}
	if len(params.ToolScopes) > RecallToolScopesMost {
		return fmt.Errorf("%w: tool_scopes exceeds %d items", ErrRequestInvalid, RecallToolScopesMost)
	}
	if len(params.Kinds) > RecallKindsMost {
		return fmt.Errorf("%w: kinds exceeds %d items", ErrRequestInvalid, RecallKindsMost)
	}
	if len(params.ItemIds) > RecallItemIDsMost {
		return fmt.Errorf("%w: item_ids exceeds %d items", ErrRequestInvalid, RecallItemIDsMost)
	}
	if len(params.ExcludeIds) > RecallExcludeIDsMost {
		return fmt.Errorf("%w: exclude_ids exceeds %d items", ErrRequestInvalid, RecallExcludeIDsMost)
	}
	if params.MaxBytes != 0 && (params.MaxBytes < RecallMinMaxBytes || params.MaxBytes > RecallMaxMaxBytes) {
		return fmt.Errorf("%w: max_bytes must be between %d and %d", ErrRequestInvalid, RecallMinMaxBytes, RecallMaxMaxBytes)
	}
	return nil
}

// ValidateLedgerFeedbackParams checks ledger_feedback batch bounds before any extension RPC.
func ValidateLedgerFeedbackParams(params wire.MemoryLedgerFeedbackParams) error {
	if len(params.BatchID) < 8 || len(params.BatchID) > 128 {
		return fmt.Errorf("%w: batch_id must be 8 to 128 bytes", ErrRequestInvalid)
	}
	if len(params.Events) == 0 || len(params.Events) > FeedbackEventsMost {
		return fmt.Errorf("%w: events must contain 1 to %d items", ErrRequestInvalid, FeedbackEventsMost)
	}
	return nil
}

// WrapCallError classifies raw memory method transport errors into stable sentinels.
func WrapCallError(ctxErr, callCtxErr, err error, isUnknown bool, extension string, timeout time.Duration) error {
	switch {
	case isUnknown:
		return fmt.Errorf("%w: %s: %v", ErrMethodUnknown, extension, err)
	case errors.Is(ctxErr, context.DeadlineExceeded), errors.Is(callCtxErr, context.DeadlineExceeded):
		return fmt.Errorf("memory method timeout after %s: %w", timeout, context.DeadlineExceeded)
	case ctxErr != nil:
		return fmt.Errorf("memory method canceled: %w", ctxErr)
	default:
		return fmt.Errorf("memory method call: %w", err)
	}
}

// DecodeObject strictly decodes a single JSON object and rejects trailing data.
func DecodeObject(raw []byte, out any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("%w: expected one JSON object", ErrResponseInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %v", ErrResponseInvalid, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing JSON value", ErrResponseInvalid)
	}
	return nil
}

// ParseTensionBrief validates a raw memory.tension_brief response payload.
func ParseTensionBrief(raw []byte, maxBytes int) (wire.MemoryTensionBriefResult, error) {
	var result wire.MemoryTensionBriefResult
	if len(raw) > maxBytes {
		return result, fmt.Errorf("%w: %d bytes over max_bytes %d", ErrResponseTooLarge, len(raw), maxBytes)
	}
	if err := DecodeObject(raw, &result); err != nil {
		return result, err
	}
	if result.Analogies == nil {
		return result, fmt.Errorf("%w: analogies array is required", ErrResponseInvalid)
	}
	for i, analogy := range result.Analogies {
		if len(analogy.SourceRefs) > SourceRefsMost {
			return result, fmt.Errorf("%w: analogies[%d].source_refs has more than %d items", ErrResponseInvalid, i, SourceRefsMost)
		}
		for _, ref := range analogy.SourceRefs {
			if len(ref) > SourceRefBytesMost {
				return result, fmt.Errorf("%w: analogies[%d].source_refs exceeds %d UTF-8 bytes", ErrResponseInvalid, i, SourceRefBytesMost)
			}
		}
	}
	return result, nil
}

// ParseLedgerFeedback validates a raw memory.ledger_feedback receipt.
func ParseLedgerFeedback(raw []byte, batchID wire.MemoryBatchID) (wire.MemoryLedgerFeedbackResult, error) {
	var result wire.MemoryLedgerFeedbackResult
	if err := DecodeObject(raw, &result); err != nil {
		return result, err
	}
	if result.BatchID == "" || result.BatchID != batchID {
		return result, fmt.Errorf("%w: receipt batch_id does not match the request", ErrResponseInvalid)
	}
	if result.Accepted < 0 || result.Deduped < 0 {
		return result, fmt.Errorf("%w: negative receipt count", ErrResponseInvalid)
	}
	return result, nil
}

// ParseRecall validates a raw memory.recall response payload.
func ParseRecall(raw []byte) (wire.MemoryRecallResult, error) {
	var result wire.MemoryRecallResult
	if len(raw) > MaxResponseBytes {
		return result, fmt.Errorf("%w: %d bytes over %d", ErrResponseTooLarge, len(raw), MaxResponseBytes)
	}
	if err := DecodeObject(raw, &result); err != nil {
		return result, err
	}
	if result.Items == nil {
		return result, fmt.Errorf("%w: items array is required", ErrResponseInvalid)
	}
	if result.TotalBytes < 0 {
		return result, fmt.Errorf("%w: negative total_bytes", ErrResponseInvalid)
	}
	return result, nil
}
