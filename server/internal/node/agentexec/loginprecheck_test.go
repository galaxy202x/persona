package agentexec_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNativeLoginPrecheckConclusions(t *testing.T) {
	ctx := context.Background()
	ops := agentexec.NativeLoginOps{
		ClaudeStatus: func(context.Context) (proto.ClaudeAuthStatus, error) {
			return proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, nil
		},
		CodexLogin: func(context.Context) (proto.OwnServiceState, bool, bool) {
			return proto.OwnServiceState{Known: true, Own: false}, false, true
		},
		AgyAbsent:    func() bool { return true },
		CursorAbsent: func(context.Context) bool { return true },
	}
	if pre, done := agentexec.NativeLoginPrecheck(ctx, "claude", ops); !done || !pre.NotLoggedIn || pre.Agent != "claude" {
		t.Fatalf("claude precheck = %+v %v", pre, done)
	}
	if pre, done := agentexec.NativeLoginPrecheck(ctx, "codex", ops); !done || !pre.NotLoggedIn {
		t.Fatalf("codex precheck = %+v %v", pre, done)
	}
	if pre, done := agentexec.NativeLoginPrecheck(ctx, "agy", ops); !done || pre.Agent != "agy" {
		t.Fatalf("agy precheck = %+v %v", pre, done)
	}
	if pre, done := agentexec.NativeLoginPrecheck(ctx, "cursor", ops); !done || pre.Agent != "cursor" {
		t.Fatalf("cursor precheck = %+v %v", pre, done)
	}
	if _, done := agentexec.NativeLoginPrecheck(ctx, "pi", ops); done {
		t.Fatal("families without a native precheck must not conclude")
	}

	// A custom provider that does not require OpenAI auth reports the status
	// as non-authoritative, so the check fails open.
	ops.CodexLogin = func(context.Context) (proto.OwnServiceState, bool, bool) {
		return proto.OwnServiceState{Known: true, Own: false}, false, false
	}
	if _, done := agentexec.NativeLoginPrecheck(ctx, "codex", ops); done {
		t.Fatal("custom provider without requires_openai_auth must fail open")
	}
}
