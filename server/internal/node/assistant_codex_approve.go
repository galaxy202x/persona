package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// serve registers a request before the reader advances, then answers it independently of the next frames.
func (c *codexConn) serve(m codexMessage) {
	ctx, cancel := context.WithCancel(context.Background())
	key := string(m.ID)
	c.mu.Lock()
	if c.refuseAsks {
		// The process was atomically detached for a role-change restart: this ask
		// arrived too late to be answered, so refuse it outright rather than
		// registering a phone question that the stopping process would abandon.
		c.mu.Unlock()
		c.replyError(m.ID, -32000, "codex app-server is stopping")
		cancel()
		return
	}
	c.asks[key] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.asks, key)
			c.mu.Unlock()
			cancel()
		}()
		result, err := c.decide(ctx, m.Method, m.Params)
		if err != nil {
			c.replyError(m.ID, -32601, err.Error())
			return
		}
		c.reply(m.ID, result)
	}()
}

// detachAssistantForRestart checks the process, its work and any required inventory revision at removal.
func (n *Node) detachAssistantForRestart(p *assistantProc, tasksRevision *uint64, recovering bool) (detached bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	defer func() { n.retireAuthority(detached, p, true) }() // replacement: retire session only, keep the chain for the successor rebind (#33387 P1); runs after p unlock, while n is held (#33387)
	p.mu.Lock()
	defer p.mu.Unlock()
	if n.processes.Session(p.id) != p || p.compacting || p.manual || p.releaseCompaction || slices.ContainsFunc(p.written, p.holdsLocked) ||
		tasksRevision != nil && (p.tasksRevision != *tasksRevision || !p.tasksEmptyLocked()) {
		return false
	}
	c := p.cx
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.asks) > 0 || p.reading.Load() > 0 || !recovering && (c.turnID != "" || p.busy) {
			return false
		}
		c.refuseAsks = true
	}
	p.invalidateUpdateTasksLocked()
	n.takeAssistantLocked(p.id)
	return true
}

type codexRequest = nodekit.CodexRequest

// decide works out the answer to one app-server request.
func (c *codexConn) decide(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	ctx = context.WithValue(ctx, codexApprovalOwner{}, c)
	out, err := nodeassistant.CodexDecide(ctx, w123CodexApproveDeps{c: c}, method, raw)
	if err != nil {
		return nil, err
	}
	var result any
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// askPhone asks about a command / file change and maps the answer to Codex's decision names.
func (c *codexConn) askPhone(ctx context.Context, ix proto.Interaction, accept, always, decline string) map[string]any {
	decision := nodeassistant.W123CodexAskPhoneDecision(ctx, w123CodexApproveDeps{c: c}, ix, accept, always, decline)
	return map[string]any{"decision": decision}
}

// tellModel passes why something was refused (the user's words on the phone, the gate's reason as Persona's) into the
// running turn: Codex's "decline" carries no message, unlike a Claude hook's deny.
func (c *codexConn) tellModel(refusal proto.Resolution) {
	if strings.TrimSpace(refusal.Message) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c.mu.Lock()
		thread, turn := c.threadID, c.turnID
		c.mu.Unlock()
		if turn == "" {
			return
		}
		if err := c.call(ctx, "turn/steer", codexask.RefusalSteer(thread, turn, "", refusal), nil); err != nil {
			c.p.ownerOr(c.n).logger.Printf("assistant codex %s: pass the refusal on: %v", short(thread), err)
		}
	}()
}

func unwrapShell(cmd string) string { return nodekit.UnwrapShell(cmd) }

func codexInteractionID(session, method, item, approval, server string) string {
	return nodekit.CodexInteractionID(session, method, item, approval, server)
}

func (n *Node) assistantTitle(id, cwd string) string {
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			if t := n.meta(p, st).title; t != "" {
				return t
			}
		}
	}
	return filepath.Base(cwd)
}

type w123CodexApproveDeps struct{ c *codexConn }

func (d w123CodexApproveDeps) node() *Node { return d.c.p.ownerOr(d.c.n) }

func (d w123CodexApproveDeps) SessionID() string { return d.c.p.id }
func (d w123CodexApproveDeps) ProcCwd() string   { return d.c.p.cwd }
func (d w123CodexApproveDeps) Visitor() bool     { return d.c.p.visitor }

func (d w123CodexApproveDeps) InboxOrigin() bool {
	return d.c.p.origin == originInbox || d.node().assistantOrigin(d.c.p.id) == originInbox
}

func (d w123CodexApproveDeps) WriteBoundaryPolicy() proto.AssistantWriteBoundary {
	return d.c.p.writeLaunchPolicy
}

func (d w123CodexApproveDeps) ModelRouter() bool { return d.c.p.model.IsRouter() }

func (d w123CodexApproveDeps) Mode() string {
	mode, _ := d.node().modesOf(d.c.p.id)
	return mode
}

func (d w123CodexApproveDeps) Title(cwd string) string {
	return d.node().assistantTitle(d.c.p.id, cwd)
}

func (d w123CodexApproveDeps) BoundaryApplies(ctx context.Context, policy proto.AssistantWriteBoundary) bool {
	return d.node().codexBoundaryApplies(ctx, policy)
}

func (d w123CodexApproveDeps) WriteBoundaryMain() bool {
	_, main := d.node().writeBoundaryMain(d.c.p.id)
	return main
}

func (d w123CodexApproveDeps) VouchWriteBoundary(ctx context.Context) context.Context {
	return withWriteBoundaryVouched(ctx)
}

func (d w123CodexApproveDeps) HasBoundaryApprovals() bool {
	return d.c.hasBoundaryApprovals()
}

func (d w123CodexApproveDeps) TakeCommandBoundary(ctx context.Context, itemID, turnID, cwd, command string) bool {
	policy, generation, known := d.node().currentWritePolicy(ctx)
	if !known {
		return false
	}
	return d.c.takeBoundaryApproval(itemID, turnID, cwd, unwrapShell(command), nil, policy, generation)
}

func (d w123CodexApproveDeps) TakeFileBoundary(ctx context.Context, itemID, turnID, cwd string, paths []string) bool {
	policy, generation, known := d.node().currentWritePolicy(ctx)
	if !known {
		return false
	}
	return d.c.takeBoundaryApproval(itemID, turnID, cwd, "", paths, policy, generation)
}

func (d w123CodexApproveDeps) ResolveFileBoundary(ctx context.Context, cwd string, ix proto.Interaction, targets []string) (bool, bool, string, bool) {
	n := d.node()
	boundary := n.fileBoundaryDecision(ctx, d.c.p.id, cwd, ix.ToolName, ix.ToolInput, targets)
	res, handled, _ := n.resolveWriteBoundary(ctx, ix, boundary)
	allow := res.Allow != nil && *res.Allow
	return handled, allow, res.Message, boundary.Action() == writeboundary.Allow
}

func (d w123CodexApproveDeps) LarkCheck(ctx context.Context, sessionID, cwd, command string, ix proto.Interaction) (string, proto.Resolution, error) {
	out, err := d.node().larkCheckOutcome(ctx, sessionID, cwd, command, ix)
	return out.decision, nodeassistant.GateRefusal(out.userNote, out.reason), err
}

func (d w123CodexApproveDeps) TellModel(refusal proto.Resolution) { d.c.tellModel(refusal) }

func (d w123CodexApproveDeps) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return d.node().ask(ctx, ix)
}

func (d w123CodexApproveDeps) AskResumable(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return d.c.askResumable(ctx, ix)
}

func (d w123CodexApproveDeps) Files(itemID string) []string {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	return append([]string{}, d.c.files[itemID]...)
}

func (d w123CodexApproveDeps) ReadOnlyMemory(command, cwd string) bool {
	return readsOnlyMemory(command, cwd, d.c.memDir)
}

func (d w123CodexApproveDeps) AllUnderMemory(paths []string, cwd string) bool {
	return sessionassistant.UnderMemory(paths, cwd, d.c.memDir)
}

func (d w123CodexApproveDeps) TouchSharedMemory(paths []string, grantRoot, cwd string) bool {
	return d.node().codexPathsTouchSharedMemory(paths, grantRoot, cwd, d.c.p.cwd)
}

func (d w123CodexApproveDeps) MemoryWriteRefusal() string { return inboxMemoryWriteRefusal }
