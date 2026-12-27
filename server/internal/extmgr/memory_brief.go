package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Generic transport for the optional memory methods. It deliberately knows no extension id and no vertical event
// semantics: provider selection, process-generation downgrades and wire bounds live here; request construction,
// provenance and source authorization stay with later callers.
const (
	memoryMethodCacheMost = 256
)

// Transport outcomes are stable English codes that callers can match with errors.Is. They never contain request or
// response content.
var (
	ErrMemoryProviderAmbiguous = errors.New("provider_ambiguous")
	ErrMemoryProviderMissing   = errors.New("provider_unavailable")
	ErrMemoryMethodUndeclared  = errors.New("method_undeclared")
	ErrMemoryMethodUnknown     = memoryrpc.ErrMethodUnknown
	ErrMemoryResponseTooLarge  = memoryrpc.ErrResponseTooLarge
	ErrMemoryResponseInvalid   = memoryrpc.ErrResponseInvalid
	ErrMemoryRequestInvalid    = memoryrpc.ErrRequestInvalid
)

type memoryMethodCacheKey struct {
	extension string
	method    string
}

type memoryMethodCacheState struct {
	runtime    *hubExtension
	generation uint64
	supported  bool
	unknown    bool
}

func (t *memorySourcesTracker) cachedMethod(runtime *hubExtension, extension, method string, generation uint64) memoryMethodCacheState {
	if generation == 0 {
		return memoryMethodCacheState{}
	}
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	state := t.methodCache[memoryMethodCacheKey{extension: extension, method: method}]
	if generation == 0 || state.runtime != runtime || state.generation != generation {
		return memoryMethodCacheState{}
	}
	return state
}

func (t *memorySourcesTracker) rememberMethod(target memoryMethodTarget, method string, supported, unknown bool) {
	if target.generation == 0 {
		return
	}
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	if t.methodCache == nil {
		t.methodCache = make(map[memoryMethodCacheKey]memoryMethodCacheState)
	}
	key := memoryMethodCacheKey{extension: target.extension, method: method}
	if _, exists := t.methodCache[key]; !exists && len(t.methodCache) >= memoryMethodCacheMost {
		// The cache is only a best-effort downgrade memo. Evict one arbitrary entry rather than
		// allowing process restarts or extension churn to grow it without bound.
		for oldKey := range t.methodCache {
			delete(t.methodCache, oldKey)
			break
		}
	}
	t.methodCache[key] = memoryMethodCacheState{
		runtime: target.runtime, generation: target.generation, supported: supported, unknown: unknown,
	}
}

// rememberCurrentMethod writes only while target still identifies the current runtime and process generation.
// Test callers without a hub runtime use the injected procGeneration function and a nil runtime on both sides.
func (ps *extensions) rememberCurrentMethod(target memoryMethodTarget, method string, supported, unknown bool) {
	if ps.get(target.extension) != target.runtime {
		return
	}
	if ps.memory.procGeneration(target.runtime) != target.generation {
		return
	}
	ps.memory.rememberMethod(target, method, supported, unknown)
}

func (t *memorySourcesTracker) dropMethods(ids ...string) {
	t.methodMu.Lock()
	defer t.methodMu.Unlock()
	for key := range t.methodCache {
		if slices.Contains(ids, key.extension) {
			delete(t.methodCache, key)
		}
	}
}

type memoryMethodTarget struct {
	extension    string
	contribution string
	declared     bool
	runtime      *hubExtension
	generation   uint64
	caller       memoryCaller
}

// memoryMethodTargets lists enabled, running contributions. src.On already covers enablement, installation health and
// the contribution switch; a non-nil caller adds the running-process requirement.
func (ps *extensions) memoryMethodTargets(provider, method string) ([]memoryMethodTarget, error) {
	if ps == nil || ps.reg == nil {
		return nil, ErrMemoryProviderMissing
	}
	var targets []memoryMethodTarget
	for _, src := range ps.reg.MemorySources() {
		if !src.On {
			continue
		}
		if provider != "" && src.Extension != provider {
			continue
		}
		hp := ps.get(src.Extension)
		var caller memoryCaller
		if ps.memory.caller != nil {
			caller = ps.memory.caller(src.Extension)
		} else if hp != nil && hp.proc != nil && hp.proc.Ready() {
			caller = hp.proc
		}
		if caller == nil {
			continue
		}
		targets = append(targets, memoryMethodTarget{
			extension: src.Extension, contribution: src.Contribution,
			declared: src.SupportsMethod(method), runtime: hp, generation: ps.memory.procGeneration(hp), caller: caller,
		})
	}
	if provider != "" && len(targets) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrMemoryProviderMissing, provider)
	}
	return targets, nil
}

// selectMemoryMethodTarget fail-closes when more than one running provider could receive data. For feedback, only
// explicit declarations are eligible. For the read-only brief, one declared provider wins; with none declared, a
// single running provider may be probed with non-sensitive content, while several candidates remain ambiguous.
func selectMemoryMethodTarget(targets []memoryMethodTarget, provider, method string, requireDeclared bool) (memoryMethodTarget, error) {
	if provider != "" {
		if len(targets) != 1 {
			return memoryMethodTarget{}, fmt.Errorf("%w: %d matching providers", ErrMemoryProviderAmbiguous, len(targets))
		}
		if requireDeclared && !targets[0].declared {
			return memoryMethodTarget{}, fmt.Errorf("%w: %s did not declare %s", ErrMemoryMethodUndeclared, targets[0].extension, method)
		}
		return targets[0], nil
	}
	var declared []memoryMethodTarget
	for _, target := range targets {
		if target.declared {
			declared = append(declared, target)
		}
	}
	if len(declared) > 1 {
		return memoryMethodTarget{}, fmt.Errorf("%w: %d declared providers", ErrMemoryProviderAmbiguous, len(declared))
	}
	if len(declared) == 1 {
		return declared[0], nil
	}
	if requireDeclared {
		return memoryMethodTarget{}, fmt.Errorf("%w: no provider declared %s", ErrMemoryMethodUndeclared, method)
	}
	if len(targets) > 1 {
		return memoryMethodTarget{}, fmt.Errorf("%w: %d undeclared providers", ErrMemoryProviderAmbiguous, len(targets))
	}
	if len(targets) == 1 {
		return targets[0], nil
	}
	return memoryMethodTarget{}, ErrMemoryProviderMissing
}

// MemoryRecall calls one explicitly declared memory source's read-only memory.recall method. Legacy providers that do
// not declare recall return ErrMemoryMethodUndeclared immediately with zero RPC overhead so callers can fall back to
// memory.entries. UnknownMethod is remembered for the current process generation and never retried within it.
func (h *Manager) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	result, _, err := h.MemoryRecallWithProvider(ctx, provider, params)
	return result, err
}

// MemoryRecallWithProvider invokes memory.recall like MemoryRecall and also returns the authenticated extension ID
// (target.extension) that answered so delivery journals attribute items to the verified provider rather than a display name.
func (h *Manager) MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	var zero wire.MemoryRecallResult
	if h == nil || h.extensions == nil {
		return zero, "", ErrMemoryProviderMissing
	}
	if err := memoryrpc.ValidateRecallParams(params); err != nil {
		return zero, "", err
	}
	targets, err := h.extensions.memoryMethodTargets(provider, extension.MemorySourceRecallMethod)
	if err != nil {
		return zero, "", err
	}
	target, err := selectMemoryMethodTarget(targets, provider, extension.MemorySourceRecallMethod, true)
	if err != nil {
		return zero, "", err
	}
	if h.extensions.memory.cachedMethod(target.runtime, target.extension, extwire.MethodMemoryRecall, target.generation).unknown {
		return zero, "", fmt.Errorf("%w: %s", ErrMemoryMethodUnknown, target.extension)
	}
	timeout := memoryrpc.RecallTimeout(params.Trigger, params.BudgetMs)
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	memoryrpc.PrepareRecallParams(&params, target.contribution, callCtx, timeout)
	raw, err := callMemoryMethodRaw(callCtx, target, extwire.MemoryRecallRawMethod, params, timeout)
	if err != nil {
		if errors.Is(err, ErrMemoryMethodUnknown) {
			h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryRecall, false, true)
		}
		return zero, "", err
	}
	result, err := memoryrpc.ParseRecall(raw)
	if err == nil {
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryRecall, true, false)
		return result, target.extension, nil
	}
	return result, "", err
}

// MemoryTensionBrief calls one selected memory source's read-only brief method. An undeclared provider first receives
// a generic request containing no session, space, project, fork, pole, constraint or evidence data. UnknownMethod is
// remembered for that process generation and never retried within it.
func (h *Manager) MemoryTensionBrief(ctx context.Context, provider string, params wire.MemoryTensionBriefParams) (wire.MemoryTensionBriefResult, error) {
	var zero wire.MemoryTensionBriefResult
	if h == nil || h.extensions == nil {
		return zero, ErrMemoryProviderMissing
	}
	targets, err := h.extensions.memoryMethodTargets(provider, extension.MemorySourceTensionBriefMethod)
	if err != nil {
		return zero, err
	}
	target, err := selectMemoryMethodTarget(targets, provider, extension.MemorySourceTensionBriefMethod, false)
	if err != nil {
		return zero, err
	}
	cached := h.extensions.memory.cachedMethod(target.runtime, target.extension, extwire.MethodMemoryTensionBrief, target.generation)
	if cached.unknown {
		return zero, fmt.Errorf("%w: %s", ErrMemoryMethodUnknown, target.extension)
	}
	timeout := memoryrpc.MethodTimeout(params.BudgetMs)
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	maxBytes := memoryrpc.BriefMaxBytes(params.MaxBytes)
	params.Contribution = target.contribution
	params.BudgetMs = memoryrpc.MethodRemainingMS(callCtx, memoryrpc.DefaultTimeout)
	params.MaxBytes = maxBytes

	if !target.declared && !cached.supported {
		probe := memoryrpc.BriefProbe(target.contribution, time.Duration(params.BudgetMs)*time.Millisecond)
		raw, callErr := callMemoryMethodRaw(callCtx, target, extwire.MemoryTensionBriefRawMethod, probe, timeout)
		if callErr != nil {
			if errors.Is(callErr, ErrMemoryMethodUnknown) {
				h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, false, true)
			}
			return zero, callErr
		}
		if _, parseErr := memoryrpc.ParseTensionBrief(raw, memoryrpc.BriefMinMaxBytes); parseErr != nil {
			return zero, parseErr
		}
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, true, false)
	}

	// The probe and real request share callCtx's single deadline. Report only the time left so the program never
	// plans around a fresh full budget after a slow probe.
	params.BudgetMs = memoryrpc.MethodRemainingMS(callCtx, memoryrpc.DefaultTimeout)
	raw, err := callMemoryMethodRaw(callCtx, target, extwire.MemoryTensionBriefRawMethod, params, timeout)
	if err != nil {
		if errors.Is(err, ErrMemoryMethodUnknown) {
			h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, false, true)
		}
		return zero, err
	}
	result, err := memoryrpc.ParseTensionBrief(raw, maxBytes)
	if err == nil {
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryTensionBrief, true, false)
	}
	return result, err
}

// MemoryLedgerFeedback sends one delayed batch only to a provider that explicitly declared ledger_feedback (or was
// previously confirmed for this process generation by a successful call). It performs no capability probe with real
// events and never retries a rejected batch here.
func (h *Manager) MemoryLedgerFeedback(ctx context.Context, provider string, params wire.MemoryLedgerFeedbackParams) (wire.MemoryLedgerFeedbackResult, error) {
	var zero wire.MemoryLedgerFeedbackResult
	if h == nil || h.extensions == nil {
		return zero, ErrMemoryProviderMissing
	}
	if err := memoryrpc.ValidateLedgerFeedbackParams(params); err != nil {
		return zero, err
	}
	targets, err := h.extensions.memoryMethodTargets(provider, extension.MemorySourceLedgerFeedbackMethod)
	if err != nil {
		return zero, err
	}
	target, err := selectMemoryMethodTarget(targets, provider, extension.MemorySourceLedgerFeedbackMethod, true)
	if err != nil {
		return zero, err
	}
	cached := h.extensions.memory.cachedMethod(target.runtime, target.extension, extwire.MethodMemoryLedgerFeedback, target.generation)
	if cached.unknown {
		return zero, fmt.Errorf("%w: %s", ErrMemoryMethodUnknown, target.extension)
	}
	if !target.declared && !cached.supported {
		return zero, fmt.Errorf("%w: %s did not declare ledger_feedback", ErrMemoryMethodUndeclared, target.extension)
	}
	params.Contribution = target.contribution
	raw, err := callMemoryMethodRaw(ctx, target, extwire.MemoryLedgerFeedbackRawMethod, params, memoryrpc.DefaultTimeout)
	if err != nil {
		if errors.Is(err, ErrMemoryMethodUnknown) {
			h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryLedgerFeedback, false, true)
		}
		return zero, err
	}
	result, err := memoryrpc.ParseLedgerFeedback(raw, params.BatchID)
	if err == nil {
		h.extensions.rememberCurrentMethod(target, extwire.MethodMemoryLedgerFeedback, true, false)
	}
	return result, err
}

func callMemoryMethodRaw[P any](ctx context.Context, target memoryMethodTarget, method buswire.Method[P, json.RawMessage], params P, timeout time.Duration) (json.RawMessage, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := buswire.Call(cctx, target.caller, method, params)
	if err != nil {
		return nil, memoryrpc.WrapCallError(ctx.Err(), cctx.Err(), err, buswire.IsUnknownMethodErr(err), target.extension, timeout)
	}
	if len(raw) > memoryrpc.MaxResponseBytes {
		return nil, fmt.Errorf("%w: %d bytes over %d", ErrMemoryResponseTooLarge, len(raw), memoryrpc.MaxResponseBytes)
	}
	return raw, nil
}
