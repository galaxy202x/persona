package node

// Permission/plan/question/elicitation bridging for Persona's Claude Code
// plugin. The typed request id validation, interaction-id salt, and argv
// persona-hook matcher live in node/agentexec/claude/peer; the session
// registry state machine and the process-long resident.PermLedger are wired
// through ccplugin.go. This file keeps the Node HTTP/ask orchestration.
import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Permission, plan, question, and elicitation bridging for Persona's Claude Code plugin
// (integrations/claude-code-plugin, ccplugin.go).
//
// Outside Claude sessions (Claude Desktop, external terminals without a tmux pane, background sessions)
// do not run Persona's managed persona-hooks. When the session loads Persona's plugin with the
// "permissions" capability and passes ccPluginServesPermissions, the plugin bridges classic.PermissionRequest
// over POST /claude-plugin/v1/permission using renewable long polls (each <= 25 s under Claude Code's 30 s
// fetch limit) keyed by (session_id, pid, req_id). Each distinct request spawns one background goroutine
// reusing hooks.go's card builders, hookdecided.go dedup, and n.ask(ctx, ix), naturally supporting concurrent
// "Also waiting" prompts. Computer-side completions (classic.PostToolUse, classic.PermissionDenied,
// turn.complete, or a slower local hook winning the race) call POST /claude-plugin/v1/permission-done to
// cancel n.ask and withdraw the phone card immediately (recording answered_by: "terminal" for verified
// PostToolUse approvals).

// ccPluginServesPermissions reports whether claude c should bridge interactive permissions through the
// Persona plugin: it must be served by the plugin, not an assistant session, and not managed by persona-hooks.
func (n *Node) ccPluginServesPermissions(c claudeProc) bool {
	if !n.ccPluginServes(c) {
		return false
	}
	if n.isAssistantSession(c.SessionID) || n.hasPersonaHooks(c) {
		return false
	}
	return true
}

func (n *Node) hasPersonaHooks(c claudeProc) bool {
	if n.ccPlugins.HasPersonaHook(c.SessionID, c.pid, time.Now()) {
		return true
	}
	return n.claudeArgvHasPersonaHooks(c.pid)
}

func (n *Node) claudeArgvHasPersonaHooks(pid int) bool {
	if pid <= 0 {
		return false
	}
	args, err := processArgv(pid)
	if err != nil || len(args) == 0 {
		return false
	}
	baseDir := n.dir
	if baseDir == "" && n.home != "" {
		baseDir = filepath.Join(n.home, ".persona")
	}
	return peer.ArgvHasPersonaHooks(args, baseDir, sameDir)
}

// ccPluginPermission handles /permission and /elicitation: idempotently starts one card ask per
// (session_id, pid, req_id) and holds the HTTP request up to wait_ms (<= 25 s), returning decide, passthrough, or renew.
func (n *Node) ccPluginPermission(ctx context.Context, pid int, claude claudeProc, body []byte, event string) (int, any) {
	var req ccPluginPermRequest
	if json.Unmarshal(body, &req) != nil || !validID(string(req.SessionID)) || !peer.ValidReqID(req.ReqID) ||
		(event == "PermissionRequest" && req.ToolName == "") {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	sid := string(req.SessionID)
	if !n.ccPluginServesPermissions(claude) || n.peer == nil || n.ccPlugins.ClassicPassedOver(sid, pid, time.Now()) {
		return http.StatusOK, map[string]any{"action": "passthrough"}
	}
	if sess := n.claudeProcHerdrSession(claude); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.keptSessions()[sid] {
		n.noteHerdrSessionID(sid, sess)
		return http.StatusOK, map[string]any{"action": "passthrough"}
	}
	cwd := cmp.Or(req.Cwd, claude.Cwd)
	if n.sessionBlocked(sid, cwd) {
		return http.StatusOK, map[string]any{"action": "passthrough"}
	}
	wait := peer.ClampPollWait(req.WaitMS)

	in := req.hookInput
	in.HookEventName, in.Cwd = event, cwd
	if len(in.ToolInput) == 0 {
		in.ToolInput = hookwire.Payload("{}")
	}
	var permKey string
	if event == "PermissionRequest" {
		permKey = hooks.PermissionKey(in)
	}

	entry, startAsk, alreadyDone := n.ccPlugins.acquirePerm(req, pid, permKey)
	if alreadyDone {
		return http.StatusOK, map[string]any{"action": "passthrough"}
	}
	if startAsk {
		n.rememberTranscript(in)
		go n.runCCPluginPermission(entry, claude, in)
	}

	entry.EnterWait()
	defer entry.LeaveWait()

	ready := entry.Ready()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ready:
		action, decision, _ := entry.Outcome()
		if action == "retry" {
			// The owning Connection generation vanished without an answer. The
			// shared ledger keeps the same entry/interaction id; the plugin's
			// transient-error retry re-enters Acquire and the current Node arms
			// the replacement ask. Fail closed: never answer allow here.
			return http.StatusServiceUnavailable, map[string]any{"error": "node_restarting"}
		}
		if action == "decide" && decision != nil {
			return http.StatusOK, map[string]any{"action": "decide", "decision": decision}
		}
		return http.StatusOK, map[string]any{"action": "passthrough"}
	case <-t.C:
		return http.StatusOK, map[string]any{"action": "renew"}
	case <-ctx.Done():
		return http.StatusOK, map[string]any{"action": "renew"}
	}
}
func (n *Node) runCCPluginPermission(entry *resident.Perm, claude claudeProc, in hookInput) {
	sid := entry.SessionID()
	defer n.hookFlights.enter(sid)()

	permTTL := nodeclient.HookTimeout
	baseCtx := context.WithValue(context.Background(), terminalDecidedKey{}, entry.Decided())
	askCtx, cancel := context.WithTimeout(baseCtx, permTTL)
	defer cancel()
	if !entry.AttachCancel(cancel) {
		return // already cancelled before goroutine started
	}
	watchCtx, stopWatch := n.watchAgent(askCtx, sockRequest{
		AgentPID:   claude.pid,
		AgentStart: claudeFileStart(claude.ProcStart),
	})
	defer stopWatch()

	ix := proto.Interaction{
		ID:              hooks.InteractionID(in, peer.PermAttempt(entry.PID(), entry.ReqID())),
		SessionID:       sid,
		Agent:           "claude",
		Cwd:             in.Cwd,
		CreatedAt:       entry.CreatedAt().UTC(),
		ExpiresAt:       time.Now().Add(permTTL).UTC(),
		ToolName:        in.ToolName,
		ToolUseID:       string(in.ToolUseID),
		ToolInput:       json.RawMessage(in.ToolInput),
		Resumable:       true,
		AgentID:         string(in.AgentID),
		AgentType:       string(in.AgentType),
		MCPServerName:   in.MCPServerName,
		MCPConfigSource: in.MCPConfigSource,
		ContextText:     approvalContextText(in.LastAssistantMessage),
	}
	if in.MCPServer != nil {
		ix.MCPServerName, ix.MCPConfigSource = in.MCPServer.Name, in.MCPServer.Source
	}
	if p := n.transcriptPath(sid); p != "" {
		if st, err := os.Stat(p); err == nil {
			m := n.meta(p, st)
			ix.SessionTitle = m.title
			if ix.Cwd == "" {
				ix.Cwd = m.cwd
			}
		}
	}
	if ix.SessionTitle == "" && claude.NameSource != "derived" {
		ix.SessionTitle = claude.Name
	}
	if ix.SessionTitle == "" && ix.Cwd != "" {
		ix.SessionTitle = filepath.Base(ix.Cwd)
	}

	decision, retry := n.askCCPluginPermission(watchCtx, claude, in, ix)
	if retry {
		// The Connection generation vanished. Keep the entry open under the
		// same interaction id and let the next renewal poll re-arm it on the
		// current Node; never settle an allow/deny here.
		entry.FinishRetry()
		return
	}
	if decision != nil {
		entry.Finish("decide", decision)
		return
	}
	entry.Finish("passthrough", nil)
}

func (n *Node) askCCPluginPermission(ctx context.Context, claude claudeProc, in hookInput, ix proto.Interaction) (decision map[string]any, retry bool) {
	sid := string(in.SessionID)
	if in.HookEventName == "Elicitation" {
		if !elicitationInteraction(in, &ix) {
			return nil, false
		}
		res, ok, err := n.ask(ctx, ix)
		if err != nil || !ok {
			return nil, errors.Is(err, errNodeGone)
		}
		output, _ := elicitationOutput(ix, res).(map[string]any)
		return output, false
	}
	switch in.ToolName {
	case "ExitPlanMode":
		n.prepareExitPlan(sid, in.ToolInput, &ix)
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, false
		}
		res, ok, err := n.ask(ctx, ix)
		if errors.Is(err, errNodeGone) {
			return nil, true
		}
		if answered() || err != nil || !ok || res.Approve == nil {
			return nil, false
		}
		if !*res.Approve {
			return map[string]any{"behavior": "deny", "message": secgate.PlanDenyMessage(res)}, false
		}
		mode := n.resolvePlanApproval(sid, in.PermissionMode, ix, res, desktopEntrypoint(claude.Entrypoint))
		return secgate.PlanAllowDecision(in.ToolInput, mode), false

	case askTool:
		if !hooks.QuestionInteraction(in, &ix) {
			return nil, false
		}
		if proto.HasDuplicateQuestionText(ix.Questions) {
			return map[string]any{"behavior": "deny", "message": duplicateQuestionReason}, false
		}
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, false
		}
		// If a fallback clq_ card is already published for this session, withdraw it synchronously before
		// publishing the replacement ix_ card so each pending question has only one home on the hub.
		if n.cx.hasOutsideAsk(sid) {
			n.syncCodexCards(ctx)
		}
		res, ok, err := n.ask(ctx, ix)
		if errors.Is(err, errNodeGone) {
			return nil, true
		}
		if answered() {
			return nil, false
		}
		if res.Dismiss {
			// Remember the owner's hand-back so subsequent scans do not resurrect a fallback clq_ card
			// while the computer still displays the same question.
			n.dismissOutsideAskFor(sid, string(in.ToolUseID))
			return nil, false
		}
		if err == nil && ok && res.Cancel {
			n.holdOutsideAskFor(sid, string(in.ToolUseID))
			return map[string]any{"behavior": "deny", "message": prompts.RenderQuestionCancelled()}, false
		}
		if err != nil || !ok || len(res.Answers) == 0 {
			return nil, false
		}
		n.holdOutsideAskFor(sid, string(in.ToolUseID))
		var input map[string]any
		_ = json.Unmarshal(in.ToolInput, &input)
		if input == nil {
			input = map[string]any{}
		}
		input["answers"] = res.Answers
		return map[string]any{"behavior": "allow", "updatedInput": input}, false

	default:
		ix.Kind, ix.Summary = proto.IxPermission, toolSummary(in.ToolName, json.RawMessage(in.ToolInput))
		ctx, answered, stop := n.decided.Watch(ctx, in)
		defer stop()
		if n.decided.Grace(ctx, answered) {
			return nil, false
		}
		res, ok, err := n.ask(ctx, ix)
		if errors.Is(err, errNodeGone) {
			return nil, true
		}
		if answered() || err != nil || !ok || res.Allow == nil {
			return nil, false
		}
		if !*res.Allow {
			msg := res.ReceiptMessage
			if msg == "" {
				msg = res.Message
				if msg == "" {
					msg = "用户在手机上拒绝了这次调用。"
				}
			}
			return map[string]any{"behavior": "deny", "message": msg}, false
		}
		// Omit updatedInput for unmodified ordinary tool allows: echoing tool_input back
		// causes Claude Code 2.1.353+ to re-run safetyCheck/dangerousRemoval and reject
		// the approved call (#43204).
		d := map[string]any{"behavior": "allow"}
		if res.Always {
			d["updatedPermissions"] = []any{map[string]any{
				"type":        "addRules",
				"rules":       []any{map[string]any{"toolName": in.ToolName}},
				"behavior":    "allow",
				"destination": "session",
			}}
		}
		return d, false
	}
}

// ccPluginPermissionDone handles POST /claude-plugin/v1/permission-Done: cancels matching pending
// plugin permission asks by (session_id, pid, req_id), tool_use_id, turn, or unambiguous tool input key
// so the phone card withdraws immediately and any waiting renewal poll exits with passthrough.
// Verified computer-side approvals (reason "post_tool_use") withdraw with interaction.dismiss so history
// preserves answered_by: "terminal".
func (n *Node) ccPluginPermissionDone(pid int, claude claudeProc, body []byte) (int, any) {
	var req ccPluginPermDoneRequest
	if json.Unmarshal(body, &req) != nil || !validID(req.SessionID) {
		return http.StatusBadRequest, map[string]any{"error": "invalid"}
	}
	terminal := req.Reason == "post_tool_use"
	cancelled := n.ccPlugins.completePerm(req, pid)
	for _, p := range cancelled {
		p.CancelWithReason(terminal)
	}
	return http.StatusOK, map[string]any{"ok": true}
}

func (n *Node) outsideAskIDFor(sessionID, toolUseID string) string {
	if toolUseID == "" {
		if c, ok := n.outsideClaude(sessionID); ok {
			if call := n.pendingOutsideAsk(c); call != nil {
				toolUseID = call.ToolUseID
			}
		}
	}
	if toolUseID == "" {
		return ""
	}
	return outsideAskPrefix + shortHash(sessionID+"\x00"+toolUseID)
}

func (n *Node) dismissOutsideAskFor(sessionID, toolUseID string) {
	if id := n.outsideAskIDFor(sessionID, toolUseID); id != "" {
		n.cx.dismiss(sessionID, id)
	}
}

func (n *Node) holdOutsideAskFor(sessionID, toolUseID string) {
	if id := n.outsideAskIDFor(sessionID, toolUseID); id != "" {
		n.cx.hold(sessionID, id)
	}
}
