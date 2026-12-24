package node

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexAssistantClient = "persona"

var errCodexAssistantThreadUnresolved = errors.New("cannot resolve the Codex assistant's raw thread ID")

type codexThreadOptions struct {
	mode          string
	compactLimit  int
	compactPrompt string
	routine       string
}

func (e modelExecution) codexRoutineScope(mode string) string {
	return nodekit.CodexRoutineScope(codexModeIsReadOnly(mode), e.Strict, e.Source.Role, e.Source.Routine)
}

func (n *Node) codexAssistantConfig(key string, servers []string, opts codexThreadOptions) map[string]any {
	return nodekit.CodexAssistantConfig(nodekit.CodexThreadConfig(opts.compactLimit, opts.compactPrompt),
		servers, n.bin, nodekit.AssistantMCPEnv(key, n.dir), codexToolTimeout, opts.routine)
}

// start does the handshake and opens the thread: thread/start for a new conversation (Codex picks the id),
// thread/resume for an existing one.
func (c *codexConn) start(ctx context.Context, id, cwd string, resume bool, startup ...codexThreadOptions) error {
	n := c.p.ownerOr(c.n)
	var init struct {
		CodexHome string `json:"codexHome"`
	}
	clientName := codexAssistantClient
	if err := c.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": clientName, "title": "Persona", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true, "requestAttestation": false},
	}, &init); err != nil {
		return err
	}
	home := canonicalCodexHome(init.CodexHome, n.home)
	if c.resumeSource.home != "" && home != c.resumeSource.home {
		return errors.New("Codex did not attest the expected home")
	}
	if c.p.agent == "codex" && !resume && n.codices != nil &&
		(home == "" || n.sessionScope != nil && !sameScopePath(home, n.sessionScope.codex)) {
		return errors.New("Codex did not attest an eligible home")
	}
	if err := c.send(map[string]any{"jsonrpc": "2.0", "method": "initialized"}); err != nil {
		return err
	}
	if c.p.agent == "codex" && c.p.model.Model == "" && (c.p.launcher == "" || c.p.launcher == "codex") {
		if err := validateCodexConfigModel(firstNonEmpty(init.CodexHome, n.codexHome())); err != nil {
			return err
		}
	}
	if !c.p.visitor {
		// The extensions' skills are installed for Claude under .claude/skills (assistantLarkEnv); Codex reads the same format.
		if err := c.call(ctx, "skills/extraRoots/set", map[string]any{"extraRoots": []string{filepath.Join(cwd, ".claude", "skills")}}, nil); err != nil {
			n.logger.Printf("assistant codex: skills root: %v", err)
		}
	}
	var opts codexThreadOptions
	if len(startup) > 0 {
		opts = startup[0]
	}
	mode := firstNonEmpty(opts.mode, n.codexPermissionMode(id))
	if c.p.visitor {
		mode = proto.ModePlan
	}
	params := map[string]any{"cwd": cwd}
	if c.p.model.IsRouter() {
		approval, sandbox, _ := nodekit.CodexRouterSandbox()
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	} else if mode != "" {
		approval, sandbox := codexPolicy(mode)
		params["approvalPolicy"], params["sandbox"] = approval, sandbox
	}
	mainCodex := !c.p.visitor && c.p.agent == "codex" && c.p.model.IsMain && c.p.origin != originInbox
	writeBoundary := mainCodex && n.codexBoundaryApplies(ctx, c.p.writeLaunchPolicy)
	if c.p.agent == "codex" {
		var config map[string]any
		if c.p.visitor {
			config = n.codexAssistantConfig(firstNonEmpty(c.visitorID, id, c.key), nodekit.CodexAssistantServers(true), codexThreadOptions{})
			config["shell_environment_policy.inherit"] = "none"
			config["shell_environment_policy.ignore_default_excludes"] = false
			config["project_doc_max_bytes"] = 0
			others, err := codex.InheritedServers(ctx, c.call, cwd)
			if err != nil {
				return err
			}
			for _, name := range others {
				config["mcp_servers."+name+".enabled"] = false
			}
		} else {
			opts.routine = c.p.codexRoutine
			config = n.codexAssistantConfig(c.key, nodekit.CodexAssistantServers(c.p.personaMCPOnly), opts)
		}
		if writeBoundary {
			if err := c.trustBoundaryHook(ctx, cwd, config); err != nil {
				return err
			}
		}
		if mainCodex {
			nodekit.DefaultMainToolOutput(ctx, cwd, config, c.call)
		}
		params["config"] = config
		c.startup.Arm(mcpcatalog.RequiresSpaceTools(identity.InSpace(c.p.cwd), c.p.origin == originInbox, c.p.guest || c.p.visitor, c.p.codexRoutine+c.p.model.Source.Routine, c.p.toolSet), n.logf)
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		roots, err := n.codexBoundaryRoots(ctx, true, cwd, c.p.writeLaunchPolicy)
		if err != nil {
			return err
		}
		if len(roots) > 0 && !codexModeIsReadOnly(mode) {
			params["approvalPolicy"], params["sandbox"] = "on-request", "workspace-write"
		}
	}
	if c.p.model.Model != "" {
		params["model"] = c.p.model.Model
	}
	if !c.p.visitor {
		// AGENTS.md supplies the bounded entry. Codex has no native .agents/rules loader, so the exact remainder
		// travels on both start and resume through its authoritative developer-instruction channel.
		remainder, err := assistantInstructionRemainder(cwd, true)
		if err != nil {
			return err
		}
		memoryPrompt := ""
		if c.p.origin != originInbox && n.assistantOrigin(id) != originInbox && !(oneMemory(cwd) && n.assistantLark(ctx).AutoMemoryOff) {
			memoryPrompt = codexMemoryPrompt(c.memDir)
		}
		system := c.p.model.systemLayer()
		if c.p.agent == "codex" && c.p.origin != originInbox {
			system = n.localSystemLayer(cwd, c.p.model)
		}
		if dev := prompts.RenderCodexInstructions(memoryPrompt, joinInstructionRemainderAndPolicy(remainder, system)); dev != "" {
			params["developerInstructions"] = dev
		}
	}
	res := codex.OpenAssistantReply()
	method := "thread/start"
	rawID := id
	if resume {
		method = "thread/resume"
		if c.resumeSource.thread != "" {
			if err := n.checkAssistantDir(c.p.cwd, n.assistantManagerID.Load()); err != nil {
				return err
			}
			rawID = c.resumeSource.thread
		} else if c.p.agent == "codex" && strings.HasPrefix(id, "c0de-") {
			return errCodexAssistantThreadUnresolved
		}
		params["threadId"] = rawID
		params["excludeTurns"] = true
	}
	before := n.sessionsBefore(c.p.visitor && !resume)
	if before != nil && n.codices != nil {
		n.codices.mu.Lock()
		for sid, src := range n.codices.threads {
			before[sid], before[src.thread] = true, true
		}
		n.codices.mu.Unlock()
	}
	if err := c.openAssistantThread(ctx, method, params, res); err != nil {
		if resume && nodekit.IsCodexArchivedError(err) {
			n.logger.Printf("assistant codex %s: thread is archived, unarchiving once and retrying resume", short(id))
			if unarchiveErr := c.call(ctx, "thread/unarchive", map[string]any{"threadId": rawID}, nil); unarchiveErr != nil {
				return fmt.Errorf("codex thread %s is archived and could not be unarchived: %w", short(id), unarchiveErr)
			}
			if retryErr := c.openAssistantThread(ctx, method, params, res); retryErr != nil {
				return retryErr
			}
		} else {
			return err
		}
	}
	if writeBoundary {
		if res.Thread().ID == "" {
			return errors.New("Codex did not return a thread id for the main conversation write hook")
		}
		if err := c.attestBoundaryHook(ctx, res.Thread().ID); err != nil {
			return err
		}
	}
	if writeBoundary && !codexModeIsReadOnly(mode) {
		if err := res.CheckBoundary(params["sandbox"] == "workspace-write"); err != nil {
			return err
		}
	}
	if res.Thread().ID == "" {
		return errors.New("no thread id")
	}
	if c.p.visitor && (!res.VisitorReadOnly() || before[res.Thread().ID]) {
		return nodekit.ErrVisitorMismatch
	}
	threadPath := stripWinExtendedPath(res.Thread().Path)
	sessionID := res.Thread().ID
	if c.p.agent == "codex" && !resume && n.codices != nil {
		sessionID = n.registerCodexAssistant(home, res.Thread().ID, threadPath)
		if sessionID == "" {
			return errCodexAssistantThreadUnresolved
		}
	} else if rawID != id {
		sessionID = id
	}
	if resume && res.Thread().ID != rawID {
		if c.p.visitor {
			return nodekit.ErrVisitorMismatch
		}
		if st, ok := n.state.get(id); ok && st.SegmentOperation != "" && st.AwaitingFirstMessage {
			return missingSegmentGeneration(ctx)
		}
		if c.resumeSource.home != "" {
			return errors.New("Codex returned a different thread on resume")
		}
	}
	if c.p.runner != nil && sessionID != id {
		if err := runnerSlots.bindSession(c.p.runner, appServerRunnerSlot(n.dir, sessionID)); err != nil {
			return err
		}
	}
	if c.p.visitor && !resume && (before[sessionID] || !n.state.claimVisitorThread(sessionID, c.p.cwd, c.p.launcher)) {
		return nodekit.ErrVisitorMismatch
	}
	var permissions codex.ThreadPermissions
	res.Observe(&permissions)
	if (!resume || rawID == res.Thread().ID) && c.p.agent == "codex" && !c.p.guest && !c.p.visitor && c.p.origin != originInbox && !writeBoundary && permissions.Probe(ctx, c.call, res.Thread().ID) {
		permissions.Enable()
	}
	c.mu.Lock()
	c.permissions = permissions
	c.configuredEffort = res.Effort()
	c.threadID = res.Thread().ID
	if !resume && c.p.agent == "codex" {
		c.title = nodekit.NewCodexThreadTitle(c.threadID, c.call)
	}
	// A new mode needs thread/start or thread/resume to confirm it. Turn replies do not echo policy.
	c.policy = nodekit.CodexPolicy{}
	if !resume || rawID == res.Thread().ID {
		approval, kind := codex.TurnPolicy(mode)
		c.policy = nodekit.ConfirmThread(sessionID, c.threadID, mode, approval, kind, res.ApprovalPolicy(), res.SandboxType())
	}
	c.speedModel = res.Model()
	c.serviceTier = codexServiceTier(res.ServiceTier())
	c.mu.Unlock()
	n.mu.Lock()
	c.p.mu.Lock()
	c.p.id = sessionID
	c.p.mu.Unlock()
	if threadPath != "" {
		n.paths[sessionID] = threadPath // Codex said so (CODEX_HOME may not be ~/.codex)
		if n.pathsAt == nil {
			n.pathsAt = map[string]time.Time{}
		}
		n.pathsAt[sessionID] = time.Now()
	}
	n.mu.Unlock()
	if c.p.agent == "codex" {
		c.loadSpeedModels(ctx)
	}
	if c.nameGates != nil { // larkCheck records what it confirmed under this id (p.id): the addresses stand for it from now on
		c.nameGates(sessionID)
	}
	return nil
}

// openAssistantThread gives a writer outside this node's runner table a brief chance to exit.
// A retry here only opens the thread. The assistant has not sent any user input.
func (c *codexConn) openAssistantThread(ctx context.Context, method string, params map[string]any, out any) error {
	err := c.call(ctx, method, params, out)
	if method != "thread/resume" || c.p.agent != "codex" {
		return err
	}
	return nodekit.RetryCodexResume(ctx, err, codexWriterConflict, func(retry context.Context) error {
		return c.call(retry, method, params, out)
	})
}

// codexPermissionMode returns only a mode selected for this conversation, including a manager default.
// The transcript describes Codex's effective policy, which must not become an explicit Persona override:
// projecting a configured workspace policy onto "auto", for example, would disable its network access.
func (n *Node) codexPermissionMode(id string) string {
	n.mu.Lock()
	mode := n.modes[id].Mode
	n.mu.Unlock()
	if mode != "" {
		return mode
	}
	if n.state != nil {
		if st, ok := n.state.get(id); ok {
			return st.AppMode
		}
	}
	return ""
}

func codexPolicy(mode string) (approval, sandbox string) {
	return codex.ThreadPolicy(mode)
}

// The legacy turn builder and its source-permission attestor consume the same
// parameter map. Only this boundary converts the typed native sandbox.
func codexTurnPayload(policy codex.Turn) (string, map[string]any) {
	approval, s := policy.ProjectTurn()
	sandbox := map[string]any{"type": s.Type}
	if s.NetworkAccess != nil {
		sandbox["networkAccess"] = *s.NetworkAccess
	}
	if s.WritableRoots != nil {
		sandbox["writableRoots"] = *s.WritableRoots
		sandbox["excludeSlashTmp"] = *s.ExcludeSlashTmp
		sandbox["excludeTmpdirEnvVar"] = *s.ExcludeTmpdirEnvVar
	}
	return approval, sandbox
}

func applyCodexTurn(params map[string]any, policy codex.Turn) {
	if approval, sandbox := codexTurnPayload(policy); approval != "" {
		params["approvalPolicy"], params["sandboxPolicy"] = approval, sandbox
	}
}

// Validate the live Codex model, not the launcher's name or the model of
// the previous rollout. A stopped conversation is checked again at delivery.
func (n *Node) checkCodexAssistantPick(ctx context.Context, id, mode, effort string) error {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	st, _ := n.state.get(id)
	if mode != "" && (st.DispatchReadonly || st.IsSubagent || st.Guest != nil || st.Visitor || st.Origin == originInbox || n.isRouterSession(id) || mode == proto.ModeBypass && codexModeIsReadOnly(st.AppMode)) {
		return codexPermissionUnavailable(ctx)
	}
	if p == nil || p.agent != "codex" || p.cx == nil || !p.alive() {
		if mode == proto.ModeBypass || mode == proto.ModeDefault {
			return codexPermissionUnavailable(ctx)
		}
		return nil
	}
	p.mu.Lock()
	execution := p.model
	p.mu.Unlock()
	if mode != "" && (p.guest || p.visitor || p.origin == originInbox || execution.IsRouter() || (execution.IsMain || st.IsMain) && n.codexBoundaryApplies(ctx, p.writeLaunchPolicy)) {
		return codexPermissionUnavailable(ctx)
	}
	if err := p.cx.checkModelEffort(execution.Model, effort); err != nil {
		return err
	}
	if mode == proto.ModeBypass || mode == proto.ModeDefault || mode == "" && effort != "" {
		return p.cx.setAssistantPermission(ctx, mode, effort, execution.Model)
	}
	return nil
}

// A native queue can start the next turn without a Persona turn/start.
// Set its policy before recording a pick, never by steering or answering a card.
func (c *codexConn) setAssistantPermission(ctx context.Context, mode, effort, model string) error {
	c.mu.Lock()
	thread, prior := c.threadID, c.permissions
	active := c.turnID != "" || len(c.asks) > 0
	closed := c.closed
	c.mu.Unlock()
	if closed || prior.Uncertain() && mode != proto.ModeDefault {
		return codexPermissionUnavailable(ctx)
	}
	if !prior.Supported() {
		// Only an idle process before its first handshake can receive launch settings.
		if mode != "" && (prior.Revision() != 0 || active) {
			return codexPermissionUnavailable(ctx)
		}
		return nil
	}
	if thread == "" || prior.Mode() == "" || effort == effortAuto {
		return codexPermissionUnavailable(ctx)
	}
	if mode != "" && !codex.UnmanagedPermissions(ctx, c.call) {
		c.mu.Lock()
		c.permissions.Disable()
		c.mu.Unlock()
		return codexPermissionUnavailable(ctx)
	}
	c.mu.Lock()
	if c.closed || c.threadID != thread {
		c.mu.Unlock()
		return codexPermissionUnavailable(ctx)
	}
	change, ok := c.permissions.Begin(prior, mode, codex.EffortChange(model, effort), c.speedModel, c.configuredEffort, true)
	c.mu.Unlock()
	if !ok {
		return codexPermissionUnavailable(ctx)
	}
	if !change.Needed() {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, codexEffortTimeout)
	defer cancel()
	err := change.Update(call, c.call, thread, c.p.exited)
	c.mu.Lock()
	defer c.mu.Unlock()
	var rejected *codexError
	refused := errors.As(err, &rejected)
	confirmed := c.permissions.Finish(change, c.threadID == thread && !c.closed, err, refused, c.speedModel, c.configuredEffort)
	if refused && !c.permissions.Uncertain() {
		if rejected.Code == -32601 {
			c.permissions.Disable()
		}
		return refusal("codex_refused", rejected.Error(), nil)
	}
	if !confirmed {
		return codexSettingsUnknown(ctx)
	}
	return nil
}

func (c *codexConn) checkModelEffort(model, effort string) error {
	if effort == "" || effort == effortAuto {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	model = firstNonEmpty(model, c.speedModel)
	if c.models[model].levels == nil {
		return codex.EffortRefusal(codexEffortLevels, effort)
	}
	return checkCodexStartEffort(c.models, model, effort)
}

// deliver starts an idle thread or sends a follow-up to the active thread.
// live is the optional <persona-context> block (assistant_context.go).
func (c *codexConn) deliver(ctx context.Context, live, text string, images []proto.Image, skills ...assistantskills.Entry) error {
	n := c.p.ownerOr(c.n)
	input := []map[string]any{}
	for _, skill := range skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	if live != "" {
		input = append(input, map[string]any{"type": "text", "text": live, "text_elements": []any{}})
	}
	if strings.TrimSpace(text) != "" || len(images) == 0 {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	// Local files: the rollout records their paths, which the app shows as thumbnails (transcript/codex.go).
	paths, err := n.saveImages(images)
	if err != nil {
		return err
	}
	for _, p := range paths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	if c.p.agent == "codex" {
		c.p.settingsMu.Lock()
		defer c.p.settingsMu.Unlock()
	}
	c.p.mu.Lock()
	sessionID := c.p.id
	execution := c.p.model
	model := c.p.model.Model
	isMain := c.p.model.IsMain
	useEffort, modelEffort := c.p.model.UseEffort, c.p.model.Effort
	c.p.mu.Unlock()
	c.mu.Lock()
	thread, turn := c.threadID, c.turnID
	waiting := len(c.asks) != 0
	permissions := c.permissions
	c.mu.Unlock()
	mode := n.codexPermissionMode(sessionID)
	if c.p.visitor {
		mode = proto.ModePlan
	}
	if !permissions.AllowsTurn(mode) {
		return codexSettingsUnknown(ctx)
	}
	if c.p.agent == "codex" && n.isDispatchReadonly(sessionID) && !codexModeIsReadOnly(mode) {
		return codexPermissionUnavailable(ctx)
	}
	if c.p.agent == "codex" && c.p.codexRoutine != execution.codexRoutineScope(mode) {
		return errAssistantOriginBusy
	}
	_, main := n.writeBoundaryMain(sessionID)
	writeBoundary := c.p.agent == "codex" && (main || isMain) && c.p.origin != originInbox && n.codexBoundaryApplies(ctx, c.p.writeLaunchPolicy)
	if writeBoundary {
		if err := c.attestBoundaryHook(ctx, thread); err != nil {
			return err
		}
	}
	if turn != "" {
		// Older Assistant sends omit the choice and merge into the live turn.
		if explicitQueue(ctx) || waiting || c.p.compactionInProgress() || n.steerBlocked(sessionID) {
			if err := c.queueInput(ctx, thread, input); err != nil {
				return err
			}
			// Optimistic projection until the thread/queue/changed refresh lands: the list must
			// show the queued message immediately (#40262). Keep the full wire text (context
			// included) so Send-now planning matches; projection strips the context block.
			n.appendCodexQueueText(thread, assistantCodexInputText(input))
			n.refreshAssistantCodexQueue(c, thread)
			return nil
		}
		err := c.call(ctx, "turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turn}, nil)
		if err == nil {
			if c.p != nil {
				c.p.printed()
			}
			return nil
		}
		if !codexNoActiveTurn(err) {
			return codexSendError(err)
		}
	}
	_, effort := n.modesOf(sessionID)
	if useEffort {
		effort = modelEffort
	}
	params := map[string]any{"threadId": thread, "input": input}
	if c.p.model.IsRouter() {
		nodekit.ApplyCodexRouterTurn(params)
	} else {
		applyCodexTurn(params, permissions.ForTurn(mode, c.memDir))
	}
	if writeBoundary && !codexModeIsReadOnly(mode) { // a read-only turn writes nothing: no roots to look up
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		roots, err := n.codexBoundaryRoots(ctx, true, c.p.cwd, c.p.writeLaunchPolicy)
		if err != nil {
			return err
		}
		if len(roots) > 0 {
			params["approvalPolicy"], params["sandboxPolicy"] = "on-request", codexBoundaryPolicy(roots)
		}
	}
	if model != "" {
		params["model"] = model
	}
	if c.p.agent == "codex" {
		if err := c.checkModelEffort(model, effort); err != nil {
			return err
		}
	}
	if effort != "" && effort != effortAuto { // auto: the model's own default, which is no effort at all for Codex
		params["effort"] = effort
	}
	var res struct {
		Turn struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
	}
	// No evidence from an earlier turn survives a failed or ambiguous start.
	c.mu.Lock()
	c.policy.EndTurn()
	c.mu.Unlock()
	sentAt, err := c.startup.StartTurn(ctx, thread, c.call, params, &res)
	if err != nil {
		return err
	}
	if c.p != nil {
		c.p.printed()
	}
	n.ttft.arm(sessionID, sentAt, res.Turn.ID)
	c.mu.Lock()
	if res.Turn.ID != "" && c.endedTurnID != res.Turn.ID {
		c.turnID = res.Turn.ID
		c.policy.StartTurn(thread, res.Turn.ID, res.Turn.Status, mode, params)
	}
	c.mu.Unlock()
	return nil
}

// interrupt stops the running turn; the process and its thread stay for the next message. The turn's commands go
// too: turn/interrupt leaves a running command behind as a background terminal (a `sleep 120` kept running), so
// they are cleaned up like Claude's are when its process is killed.
func (c *codexConn) interrupt(ctx context.Context) error {
	c.mu.Lock()
	thread, turn := c.threadID, c.turnID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	if turn != "" {
		if err := c.call(ctx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn}, nil); err != nil {
			return err
		}
	}
	return c.cleanBackgroundTerminals(ctx)
}

// cleanBackgroundTerminals asks Codex to stop PTY-hosted background terminals. The response acknowledges that
// Codex queued the operation. Discard lists from before or during the RPC and keep the previous inventory until
// a subsequent list observes what is running.
func (c *codexConn) cleanBackgroundTerminals(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	if thread == "" {
		return nil
	}
	p := c.p
	p.mu.Lock()
	p.tasksCleaning++
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	err := c.call(ctx, "thread/backgroundTerminals/clean", map[string]any{"threadId": thread}, nil)
	p.mu.Lock()
	p.tasksCleaning--
	p.invalidateUpdateTasksLocked()
	p.mu.Unlock()
	if err != nil {
		p.ownerOr(c.n).logger.Printf("assistant codex %s: clean background terminals: %v", short(thread), err)
	}
	return err
}

// compact asks Codex to compact the thread (the user's compaction, assistant_compact.go); it reports the end with
// thread/compacted or a contextCompaction item, or a turn that ends without one.
func (c *codexConn) compact(ctx context.Context) error {
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	return c.call(ctx, "thread/compact/start", map[string]any{"threadId": thread}, nil)
}

// compacted: Codex compacted the thread; the user's compaction, if one was running, is done.
func (c *codexConn) compacted() {
	c.p.ownerOr(c.n).contextCompacted(c.p.id) // the snapshots it had seen were summarized away (assistant_context.go)
	c.p.mu.Lock()
	manual := c.p.manual
	c.p.manual, c.p.compacting = false, false
	c.p.mu.Unlock()
	c.compactedInTurn(manual) // whether it made room, the next request says (assistant_codex_compaction_loop.go)
	if manual {
		c.p.ownerOr(c.n).compactionEnded(c.p.id, "")
	}
}

// readBackgroundTasks requires the app-server to return an explicit terminal inventory.
func (c *codexConn) readBackgroundTasks(ctx context.Context) ([]string, error) {
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	return nodekit.CodexBackgroundTasks(ctx, thread, c.call)
}

// refreshIdleCodexTasks refreshes a live, idle Codex process's cached background terminals.
// Codex app-server emits no push notification when a background terminal exits, so callers
// refresh before letting stale tasks block a restart.
func (p *assistantProc) refreshIdleCodexTasks(ctx context.Context, requireObservation bool) {
	p.mu.Lock()
	done := p.tasksSyncDone
	refresh := p.cx != nil && !p.busy && !p.compacting && (done != nil || len(p.tasks) > 0 || requireObservation && !p.tasksObserved)
	p.mu.Unlock()
	if refresh && p.alive() {
		if done != nil {
			p.cx.waitTaskSync(ctx, done)
		} else {
			p.cx.syncTasks(ctx)
		}
	}
}

// Only the creating connection of an adopted Codex thread owns its raw ID and last acknowledged name.
func (n *Node) codexAssistantTitle(id string) *nodekit.CodexThreadTitle {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || p.cx == nil || p.stopped.Load() {
		return nil
	}
	p.cx.mu.Lock()
	defer p.cx.mu.Unlock()
	return p.cx.title
}
