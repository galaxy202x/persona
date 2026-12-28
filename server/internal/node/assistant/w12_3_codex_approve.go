// Wave 12-3 Codex app-server approval decision core. The node root keeps the
// codexConn locks, phone-answer wiring, write-boundary policy stores and the
// Codex request type; this package holds the method-by-method decision and the
// wire payloads the connection replies with.
package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexApproveDeps is the node state the approval decision reads. The root
// adapter closes over the codexConn/Node and keeps every lock in root code.
type CodexApproveDeps interface {
	SessionID() string
	ProcCwd() string
	Visitor() bool
	InboxOrigin() bool
	WriteBoundaryPolicy() proto.AssistantWriteBoundary
	ModelRouter() bool
	Mode() string
	Title(cwd string) string

	BoundaryApplies(ctx context.Context, policy proto.AssistantWriteBoundary) bool
	WriteBoundaryMain() bool
	VouchWriteBoundary(ctx context.Context) context.Context
	HasBoundaryApprovals() bool
	TakeCommandBoundary(ctx context.Context, itemID, turnID, cwd, command string) bool
	TakeFileBoundary(ctx context.Context, itemID, turnID, cwd string, paths []string) bool
	ResolveFileBoundary(ctx context.Context, cwd string, ix proto.Interaction, targets []string) (handled, allow bool, message string, boundaryAllow bool)

	LarkCheck(ctx context.Context, sessionID, cwd, command string, ix proto.Interaction) (decision string, refusal proto.Resolution, err error)
	TellModel(refusal proto.Resolution)
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error)
	AskResumable(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error)
	Files(itemID string) []string
	ReadOnlyMemory(command, cwd string) bool
	AllUnderMemory(paths []string, cwd string) bool
	TouchSharedMemory(paths []string, grantRoot, cwd string) bool
	MemoryWriteRefusal() string
}

// w123Rule is why a refusal that no person gave was given (codexask.RefusalWords): what it says is Persona's.
const w123Rule = "gate_rule"

// GateRefusal is a gated command's refusal: the owner's words when they wrote some on its card (note), else the gate's sentence,
// which says that they refused but is no word of theirs.
func GateRefusal(note, reason string) proto.Resolution {
	if note != "" {
		return proto.Resolution{Message: note}
	}
	return proto.Resolution{Reason: w123Rule, Message: reason}
}

// CodexDecide works out the JSON-RPC result for one app-server request. The
// result is returned as its JSON encoding so no generic map crosses the
// package boundary; the root decodes it for its white-box callers.
func CodexDecide(ctx context.Context, d CodexApproveDeps, method string, raw json.RawMessage) (json.RawMessage, error) {
	if !d.WriteBoundaryPolicy().IsZero() {
		ctx = d.VouchWriteBoundary(ctx) // started with the write boundary: checked as the main conversation's
	}
	var r nodekit.CodexRequest
	_ = json.Unmarshal(raw, &r)
	if d.ModelRouter() {
		if res, denyMsg, handled := nodekit.CodexRouterApproval(method, r.ServerName, r.Meta.Kind); handled {
			d.TellModel(proto.Resolution{Reason: w123Rule, Message: denyMsg})
			return W123CodexRaw(res), nil
		}
	}
	mode := d.Mode()
	cwd := w123CodexFirstNonEmpty(r.Cwd, d.ProcCwd()) // where the request runs: what the gate and the memory checks go by
	// The card is the conversation's: placed in its directory, where it started, not a subfolder the request runs in
	// (identity.CardCwd, #2368).
	ix := proto.Interaction{
		ID:        nodekit.CodexInteractionID(d.SessionID(), method, r.ItemID, r.ApprovalID, r.ServerName),
		SessionID: d.SessionID(), Cwd: identity.CardCwd(d.ProcCwd(), cwd),
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolUseID: r.ItemID,
		SessionTitle: d.Title(w123CodexFirstNonEmpty(d.ProcCwd(), r.Cwd)),
	}
	switch method {
	case "item/commandExecution/requestApproval":
		if d.Visitor() {
			return W123CodexRaw(map[string]any{"decision": "decline"}), nil
		}
		command := r.Command
		if d.HasBoundaryApprovals() && !codex.ModeIsReadOnly(mode) {
			if d.TakeCommandBoundary(ctx, r.ItemID, r.TurnID, cwd, command) {
				return W123CodexRaw(map[string]any{"decision": "accept"}), nil
			}
		}
		ix.ToolName = "Bash"
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		decision, refusal, err := d.LarkCheck(ctx, d.SessionID(), cwd, command, ix)
		if err != nil {
			return W123CodexRaw(map[string]any{"decision": "cancel"}), nil
		}
		switch decision {
		case "allow":
			return W123CodexRaw(map[string]any{"decision": "accept"}), nil
		case "deny":
			d.TellModel(refusal)
			return W123CodexRaw(map[string]any{"decision": "decline"}), nil
		}
		command = nodekit.UnwrapShell(command) // display and ordinary permission keys only, after the shared gate
		if mode == proto.ModeBypass || d.ReadOnlyMemory(command, cwd) {
			return W123CodexRaw(map[string]any{"decision": "accept"}), nil // Claude reads its auto-memory unasked too
		}
		ix.Kind, ix.Summary = proto.IxPermission, W123CodexWithReason(command, r.Reason)
		ix.AlwaysKeys = []string{"codex-command:" + command} // keep the legacy command scope
		// The hub remembers Always; accepting once keeps the next request revocable.
		decision = W123CodexAskPhoneDecision(ctx, d, ix, "accept", "accept", "decline")
		return W123CodexRaw(map[string]any{"decision": decision}), nil

	case "item/fileChange/requestApproval":
		if d.Visitor() {
			return W123CodexRaw(map[string]any{"decision": "decline"}), nil
		}
		paths := d.Files(r.ItemID)
		if d.InboxOrigin() && d.TouchSharedMemory(paths, r.GrantRoot, cwd) {
			d.TellModel(proto.Resolution{Reason: w123Rule, Message: d.MemoryWriteRefusal()})
			return W123CodexRaw(map[string]any{"decision": "decline"}), nil
		}
		ix.ToolName = "Edit"
		targets := paths
		if r.GrantRoot != "" {
			targets = append(targets, r.GrantRoot)
		}
		ix.ToolInput, _ = json.Marshal(map[string]any{"paths": targets})
		if r.GrantRoot == "" && !codex.ModeIsReadOnly(mode) && d.HasBoundaryApprovals() {
			if d.TakeFileBoundary(ctx, r.ItemID, r.TurnID, cwd, targets) {
				return W123CodexRaw(map[string]any{"decision": "accept"}), nil
			}
		}
		handled, allow, message, boundaryAllow := d.ResolveFileBoundary(ctx, cwd, ix, targets)
		if handled {
			if allow && !codex.ModeIsReadOnly(mode) {
				return W123CodexRaw(map[string]any{"decision": "accept"}), nil
			}
			d.TellModel(proto.Resolution{Reason: w123Rule, Message: message})
			return W123CodexRaw(map[string]any{"decision": "decline"}), nil
		}
		if boundaryAllow && !codex.ModeIsReadOnly(mode) && r.GrantRoot == "" {
			return W123CodexRaw(map[string]any{"decision": "accept"}), nil
		}
		// Writing its memory is unasked, like Claude's auto-memory (not in read-only/plan mode, which writes nothing).
		if mode == proto.ModeBypass || mode == "acceptEdits" || (!codex.ModeIsReadOnly(mode) && r.GrantRoot == "" && d.AllUnderMemory(paths, cwd)) {
			return W123CodexRaw(map[string]any{"decision": "accept"}), nil
		}
		ix.ToolName = "Edit"
		file := w123CodexFirstNonEmpty(append(paths, r.GrantRoot)...)
		ix.ToolInput, _ = json.Marshal(map[string]any{"file_path": file})
		ix.Kind, ix.Summary = proto.IxPermission, W123CodexWithReason(strings.Join(paths, "\n"), r.Reason)
		if ix.Summary == "" {
			ix.Summary = "\u4fee\u6539\u6587\u4ef6"
		}
		for _, p := range paths {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-edit:"+p)
		}
		if r.GrantRoot != "" {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-root:"+r.GrantRoot)
		}
		decision := W123CodexAskPhoneDecision(ctx, d, ix, "accept", "accept", "decline")
		return W123CodexRaw(map[string]any{"decision": decision}), nil

	case "mcpServer/elicitation/request":
		if r.Meta.Kind != "mcp_tool_call" || d.Visitor() && !compat.IsMCPServer(r.ServerName) {
			return W123CodexRaw(map[string]any{"action": "decline", "content": nil, "_meta": nil}), nil // forms: nobody to fill them in
		}
		accept := map[string]any{"action": "accept", "content": map[string]any{}, "_meta": nil}
		if compat.IsMCPServer(r.ServerName) || mode == proto.ModeBypass {
			return W123CodexRaw(accept), nil
		}
		ix.ToolName = "mcp__" + r.ServerName
		ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		ix.Kind, ix.Summary = proto.IxPermission, r.Message
		res, ok, err := d.Ask(ctx, ix)
		if err != nil || !ok || res.Allow == nil || !*res.Allow {
			if ok && res.Message != "" {
				d.TellModel(res)
			}
			return W123CodexRaw(map[string]any{"action": "decline", "content": nil, "_meta": nil}), nil
		}
		return W123CodexRaw(accept), nil

	case "item/permissions/requestApproval":
		deny := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		if d.Visitor() {
			return W123CodexRaw(deny), nil
		}
		policy := d.WriteBoundaryPolicy()
		if (d.WriteBoundaryMain() || !policy.IsZero()) && d.BoundaryApplies(ctx, policy) {
			return W123CodexRaw(deny), nil
		}
		var granted map[string]any
		_ = json.Unmarshal(r.Permissions, &granted)
		for k, v := range granted {
			if v == nil {
				delete(granted, k)
			}
		}
		if granted == nil {
			granted = map[string]any{}
		}
		if mode != proto.ModeBypass {
			ix.ToolName = "\u6743\u9650"
			ix.ToolInput = r.Permissions
			b, _ := json.Marshal(granted)
			ix.Kind, ix.Summary = proto.IxPermission, W123CodexWithReason("Codex \u8981\u66f4\u591a\u6743\u9650\uff1a"+string(b), r.Reason)
			ix.AlwaysKeys = []string{"codex-permissions:" + string(b)}
			res, ok, err := d.Ask(ctx, ix)
			if err != nil || !ok || res.Allow == nil || !*res.Allow {
				return W123CodexRaw(deny), nil
			}
			// The hub remembers Always; a runtime session grant would bypass a later revocation.
		}
		return W123CodexRaw(map[string]any{"permissions": granted, "scope": "turn"}), nil

	case "item/tool/requestUserInput":
		ix.Kind, ix.ToolName, ix.CanCancel = proto.IxQuestion, "request_user_input", true
		for _, q := range r.Questions {
			qq := proto.Question{Question: q.Question, Header: q.Header}
			for _, o := range q.Options {
				qq.Options = append(qq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
			}
			ix.Questions = append(ix.Questions, qq)
		}
		answers := map[string]any{}
		res, ok, err := d.Ask(ctx, ix)
		if err == nil && ok && !res.Cancel {
			for _, q := range r.Questions {
				if a, ok := res.Answers[q.Question]; ok {
					answers[q.ID] = map[string]any{"answers": []string{a}}
				}
			}
		}
		return W123CodexRaw(map[string]any{"answers": answers}), nil
	}
	return nil, fmt.Errorf("persona does not handle %s", method)
}

// AskPhoneDecision maps a phone card resolution to Codex's decision names.
// The root connection supplies its resumable ask and refusal channel.
func W123CodexAskPhoneDecision(ctx context.Context, d CodexApproveDeps, ix proto.Interaction, accept, always, decline string) string {
	res, ok, err := d.AskResumable(ctx, ix)
	if err != nil || !ok || res.Allow == nil {
		return "cancel"
	}
	if !*res.Allow {
		if res.Message != "" {
			d.TellModel(res)
		}
		return decline
	}
	if res.Always {
		return always
	}
	return accept
}

// W123CodexRaw encodes a response payload the way the root reply would.
func W123CodexRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func w123CodexFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// W123CodexWithReason appends the card's user reason to the scope text.
func W123CodexWithReason(s, reason string) string {
	if reason = strings.TrimSpace(reason); reason != "" && s != "" {
		return s + "\n\n" + reason
	}
	return w123CodexFirstNonEmpty(s, reason)
}
