// Package modelrunreg wires the three headless model.run families into the
// agentexec capability registry.
//
// The adapters are stateless: the process-level Registry is built once and read
// only afterwards, while the per-connection Node arrives on each request as
// agentexec.ModelRunHost. This keeps the registry shared across connections
// without storing a Node reference and keeps the concrete CLI implementations
// in the node package.
//
//persona:layer library
package modelrunreg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// TempDirPrefix is the prefix of the fresh isolated directory each claude/codex
// model.run uses. It must stay byte-identical to node.launcherCheckDir so the
// check/run directories keep their historical name and cleanup behaviour.
const TempDirPrefix = "persona-check-"

// NewTempDir creates one isolated model.run working directory.
func NewTempDir() (string, error) {
	return os.MkdirTemp("", TempDirPrefix)
}

// KeyForFamily maps a node launcher agent name to its model.run adapter key.
// Unknown families still produce a key; the registry lookup then fails closed
// with a typed not-found instead of selecting a default driver.
func KeyForFamily(family agentexec.Family) agentexec.AdapterKey {
	return agentexec.AdapterKey{Family: family, Protocol: agentexec.ProtocolHeadlessCLI}
}

type claudeInvoker struct{}

func (claudeInvoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	if req.Host == nil {
		return proto.ModelRunAnswer{}, errors.New("modelrunreg: model run host is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dir, err := NewTempDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)
	return req.Host.RunClaudeModel(ctx, req.Params, dir, req.Timeout)
}

type codexInvoker struct{}

func (codexInvoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	if req.Host == nil {
		return proto.ModelRunAnswer{}, errors.New("modelrunreg: model run host is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dir, err := NewTempDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)
	return req.Host.RunCodexModel(ctx, req.Params, dir, req.Timeout)
}

type agyInvoker struct{}

func (agyInvoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	if req.Host == nil {
		return proto.ModelRunAnswer{}, errors.New("modelrunreg: model run host is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return req.Host.RunAgyModel(ctx, req.Params, req.AgyBacked, req.Timeout)
}

// NewRegistry builds the read-only process-level ModelInvokers table with the
// claude, codex and agy adapters. Registration keys are fixed and unique, so a
// failure here is a programming error rather than a runtime condition.
func NewRegistry() *agentexec.Registry {
	r := &agentexec.Registry{}
	register := func(key agentexec.AdapterKey, invoker agentexec.ModelInvoker) {
		if err := r.ModelInvokers.Register(key, invoker); err != nil {
			panic("modelrunreg: " + err.Error())
		}
	}
	register(KeyForFamily(agentexec.FamilyClaude), claudeInvoker{})
	register(KeyForFamily(agentexec.FamilyCodex), codexInvoker{})
	register(KeyForFamily(agentexec.FamilyAgy), agyInvoker{})
	return r
}

var defaultRegistry = NewRegistry()

// Default is the built-in three-family table for a node constructed directly
// (unit tests and standalone use) without an injected process registry.
func Default() *agentexec.Registry { return defaultRegistry }

// Call builds the typed request for one resolved invoker and invokes it. It is
// the single place the cross-boundary payload is assembled.
func Call(ctx context.Context, invoker agentexec.ModelInvoker, key agentexec.AdapterKey, host agentexec.ModelRunHost, params proto.ModelRunParams, timeout error, agyBacked bool) (proto.ModelRunAnswer, error) {
	if invoker == nil {
		return proto.ModelRunAnswer{}, errors.New("modelrunreg: model invoker is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return invoker.Invoke(ctx, agentexec.ModelInvokeRequest{
		Plan:      agentexec.LaunchPlan{Adapter: key},
		Params:    params,
		Timeout:   timeout,
		AgyBacked: agyBacked,
		Host:      host,
	})
}

// CallDynamic dispatches one run only to a live, descriptor-verified driver.
// handled is false when no such driver exists, leaving the caller's existing
// built-in/runtime refusal unchanged. Once admitted, invalid effort and
// Orchestrator settings are terminal errors rather than fallback reasons.
func CallDynamic(ctx context.Context, registry *agentexec.Registry, runtimeID, family string, host agentexec.ModelRunHost, params proto.ModelRunParams, timeout error) (proto.ModelRunAnswer, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	invoker, desc, key, ok := agentexec.LookupDynamicModelInvoker(registry, runtimeID, family)
	if !ok {
		return proto.ModelRunAnswer{}, false, nil
	}
	if !params.Orchestrator.Empty() {
		return proto.ModelRunAnswer{}, true, errors.New("model.run: orchestrator settings require an Antigravity launcher")
	}
	if err := agentexec.ValidateDynamicModelEffort(desc, params.Effort); err != nil {
		return proto.ModelRunAnswer{}, true, fmt.Errorf("model.run: %s: %w", params.Launcher, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		params.TimeoutMS = max(1, time.Until(deadline).Milliseconds())
	}
	answer, err := Call(ctx, invoker, key, host, params, timeout, false)
	return answer, true, err
}
