package agentexec

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// NativeLoginOps supplies the node-side reads a native sign-in precheck needs.
// Each op is the existing node implementation; the family-specific decision
// (which local credential is authoritative and when to fail closed) lives
// with the selected driver's rules here rather than in the root check flow.
type NativeLoginOps struct {
	ClaudeStatus func(context.Context) (proto.ClaudeAuthStatus, error)
	// CodexLogin returns the login status and whether the OpenAI login status
	// is authoritative for the selected provider. A provider with its own
	// auth configuration reports authoritative=false so the check fails open.
	CodexLogin   func(context.Context) (state proto.OwnServiceState, missing, authoritative bool)
	AgyAbsent    func() bool
	CursorAbsent func(context.Context) bool
}

// NativeLoginPrecheck performs the zero-model-request sign-in check for a
// canonical native launcher name. The boolean reports that a definitive
// "not logged in" conclusion was reached; unknown or ambiguous state returns
// false so the normal probe fails open.
func NativeLoginPrecheck(ctx context.Context, name string, ops NativeLoginOps) (proto.LauncherCheck, bool) {
	switch Family(name) {
	case FamilyClaude:
		st, err := ops.ClaudeStatus(ctx)
		if err == nil && st.State == proto.ClaudeNotLoggedIn {
			return proto.LauncherCheck{OK: false, Agent: string(FamilyClaude), NotLoggedIn: true, Error: "not logged in"}, true
		}
	case FamilyCodex:
		// The node reads the provider config and reports whether `codex login
		// status` is authoritative; a provider with its own credentials fails
		// open here (Codex 0.177, #32720).
		st, missing, authoritative := ops.CodexLogin(ctx)
		if authoritative && st.Known && !st.Own && !missing {
			return proto.LauncherCheck{OK: false, Agent: string(FamilyCodex), NotLoggedIn: true, Error: "not logged in"}, true
		}
	case FamilyAgy:
		if ops.AgyAbsent() {
			return proto.LauncherCheck{OK: false, Agent: string(FamilyAgy), NotLoggedIn: true, Error: "not logged in"}, true
		}
	case FamilyCursor:
		if ops.CursorAbsent(ctx) {
			return proto.LauncherCheck{OK: false, Agent: string(FamilyCursor), NotLoggedIn: true, Error: "not logged in"}, true
		}
	}
	return proto.LauncherCheck{}, false
}
