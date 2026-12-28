package node

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Codex ASK protocol types, amendment validation, typed decision/card
// builders, the call to the hub and what became of an answer live in
// agentexec/codex/codexask; (*codexRemote).request stays in this file.

// Shared-server observers answer only when the manager returns an explicit decision. Codex waits for as long as it has
// none, so whatever keeps one from it is noted. An answer that cannot go to it brings the card back, once: second.
func (c *codexRemote) request(m codexMessage, second bool) {
	r, readable := codexask.ParseRemote(m.Method, m.Params)
	unanswered := func(why string) {
		c.n.logf("codex %s: %s %s left unanswered: %s", r.ThreadID, m.Method, m.ID, why)
	}
	key := codexRequestKey(m.ID)
	if key == "" || !readable {
		unanswered("it cannot be read")
		return
	}
	c.mu.Lock()
	t, ok := c.threads[r.ThreadID]
	if known := c.finished[key] || c.asks[key] != nil; !codexask.CanStartClaim(c.ready, ok, t.joined, c.finished[key], c.asks[key] != nil) {
		c.mu.Unlock()
		if !known {
			unanswered("this connection has not joined the thread") // joining it makes Codex ask again
		}
		return
	}
	paths := append([]string(nil), t.files[r.ItemID]...)
	c.mu.Unlock()
	c.n.mu.Lock()
	machineID := c.n.machineID
	c.n.mu.Unlock()
	now := time.Now().UTC()
	ix := proto.Interaction{ID: remoteInteractionID(machineID, c.spec.ID, c.generation, r.ThreadID, m.ID), SessionID: t.publicID, Cwd: firstNonEmpty(r.Cwd, t.cwd), SessionTitle: t.title, CreatedAt: now, ExpiresAt: now.Add(codexask.RemoteAskWait).UTC(), ToolUseID: r.ItemID,
		Agent: "codex", Reason: strings.TrimSpace(r.Reason)}
	if c.n.sessionBlocked(ix.SessionID, ix.Cwd) {
		unanswered("its folder is blocked")
		return // a blocked Agent folder (agentdirs.go): no card; an observer never answers, Codex's own client decides
	}
	plan, ok := codexask.PlanRemoteAsk(codexask.NewRemoteAskInput(
		m.Method,
		r,
		ix,
		paths,
		c.spec.Home,
		codexask.NewRemoteAskPorts(shellQuote, unwrapShell, i18n.From(c.ctx)),
	))
	if !ok {
		unanswered("there is no card for it")
		return
	}
	if ix = plan.Interaction(); second {
		ix = codexask.CardAgain(ix, i18n.From(c.ctx))
	}
	response := plan.Respond()
	commandOrFileApproval := plan.CommandOrFileApproval()
	ctx, cancel := context.WithCancel(c.ctx)
	ask := &remoteAsk{cancel: cancel, thread: r.ThreadID, interaction: ix.ID}
	c.mu.Lock()
	if !codexask.CanRegisterClaim(c.ready, c.finished[key], c.asks[key] != nil) {
		c.mu.Unlock()
		cancel()
		return
	}
	c.asks[key] = ask
	c.mu.Unlock()
	if ix.ToolName == "Bash" {
		c.noteChildApproval(codexApprovalRequest{thread: r.ThreadID, id: key}, ix.Summary)
	}
	go func() {
		var why string // why Codex is left without an answer
		var again bool // its owner can give another
		defer func() {
			c.mu.Lock()
			if c.asks[key] == ask {
				delete(c.asks, key)
			}
			c.mu.Unlock()
			if why != "" && ctx.Err() == nil { // else Codex took the question back, or the connection ended
				unanswered(why)
				if again && !second {
					defer c.request(m, true)
				}
			}
			cancel()
		}()
		parentSession := ""
		if commandOrFileApproval {
			parentSession = c.approvalParentSession(t)
		}
		supervisorAnswers, supervisorDecline := r.SupervisorDecisionPolicy(m.Method)
		supervisorAnswers = commandOrFileApproval && supervisorAnswers
		res, given := c.n.codices.kept.Answer(r, key, m.Params) // the last connection went before Codex had it
		if !given {
			if res, why, again = c.askRemote(ctx, ix, parentSession, supervisorAnswers, supervisorDecline); why != "" {
				return
			}
		}
		c.mu.Lock()
		waitReady := c.threads[r.ThreadID].ready
		c.mu.Unlock()
		codexask.WaitReady(ctx, waitReady)
		result, valid := response(res)
		if !valid {
			why, again = "Codex does not offer that answer", true
			return
		}
		if commandOrFileApproval && !given {
			c.n.codices.kept.Keep(r, key, m.Params, res)
		}
		// Whichever other connection lists the thread too, this one was asked and has the question open.
		c.mu.Lock()
		cur := c.threads[r.ThreadID]
		if !codexask.CanDeliver(c.asks[key] == ask, c.finished[key], c.ready, cur.joined, cur.provisional, ctx.Err() != nil) {
			if !c.finished[key] {
				unanswered("the connection is gone; Codex is told when it asks again")
			}
			c.mu.Unlock()
			return
		}
		c.finished[key] = true
		delete(c.asks, key)
		c.mu.Unlock()
		if err := c.wire.reply(m.ID, result); err != nil {
			unanswered("the connection broke; Codex is told when it asks again")
			return
		}
		// Legacy denials carry their own feedback.
		if codexask.RefusedFollowUp(m.Method, ix, res) {
			said, owners := codexask.RefusalWords(res)
			if unsaid, err := codexask.TellTurn(c.ctx, c.wire.call, r, said, owners); unsaid {
				c.sendDecision(t.publicID, said)
			} else if err != nil {
				c.n.logf("codex %s: the refusal may have gone without its reason: %v", t.publicID, err)
			}
		}
	}()
}

// approvalParentSession resolves the parent in this app-server's Codex home. The app-server's parent-managed
// status alone names no thread. The registered rollout can supply ancestry when the server omits the parent ID.
func (c *codexRemote) approvalParentSession(t remoteThread) string {
	src, ok := c.n.codexSource(t.publicID)
	if !ok || src.home != c.spec.Home || src.thread != t.id {
		return ""
	}
	parent := t.parent
	if !rolloutUUID(parent) {
		if !codexhome.AssistantRolloutIn(src.home, src.path) || rolloutThreadID(src.home, src.path) != src.thread {
			return ""
		}
		origin := readCodexOrigin(src.path)
		if origin.guardian {
			return ""
		}
		parent = origin.parent
	}
	if !rolloutUUID(parent) || parent == t.id {
		return ""
	}
	return c.n.registerCanonicalCodex(src.home, parent, "")
}

// The Codex observer forwards permission and elicitation cancellations as runtime decisions.
func (c *codexRemote) askRemote(ctx context.Context, ix proto.Interaction, parentSession string, supervisorAnswers, supervisorDecline bool) (res proto.Resolution, why string, helps bool) {
	n := c.n
	if n.peer == nil || ctx.Err() != nil {
		return res, "no hub", false
	}
	defer n.enterActiveAsk(ctx, ix)()
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	return codexask.AskHub(ctx, n.peer, n.logf, ix, n.assistantOrigin(ix.SessionID), parentSession, supervisorAnswers, supervisorDecline)
}

// confirmPlan waits off the app-server read loop.
func (c *codexRemote) confirmPlan(ctx context.Context, t remoteThread, plan *remotePlan) {
	defer func() {
		plan.cancel()
		c.mu.Lock()
		if current := c.threads[t.id]; current.plan == plan {
			current.plan = nil
			c.threads[t.id] = current
		}
		c.mu.Unlock()
	}()
	if ctx.Err() != nil || c.n.sessionBlocked(t.publicID, t.cwd) {
		return
	}
	now := time.Now().UTC()
	afterMode := firstNonEmpty(proto.PlanAfterMode(c.n.planThen(t.publicID)), "default")
	ix := proto.Interaction{ID: codexInteractionID(t.publicID, "plan", plan.item, "", ""), SessionID: t.publicID,
		Cwd: t.cwd, SessionTitle: t.title, Kind: proto.IxPlan, Agent: "codex", ToolName: "ExitPlanMode", ToolUseID: plan.item,
		Plan: plan.text, PlanThen: afterMode, CreatedAt: now, ExpiresAt: now.Add(nodeclient.HookTimeout)}
	res, why, _ := c.askRemote(ctx, ix, "", false, false)
	if why != "" || res.Cancel || res.Approve == nil {
		return
	}
	ctx, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	err := c.continuePlan(ctx, t, plan, res, afterMode)
	if err == nil || errors.Is(err, errCodexPlanSuperseded) || errors.Is(err, context.Canceled) {
		return
	}
	c.n.logf("codex %s: continue plan: %v", t.publicID, err)
	c.mu.Lock()
	current, loaded := c.threads[t.id]
	if loaded && current.ended == plan.turn && current.turn == "" && !current.startingPersonaTurn &&
		(current.plan == plan || current.plan == nil) {
		current.failure = err.Error()
		current.failureKind = ""
		current.revision++
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	c.n.notifyCodex()
}

func (c *codexRemote) continuePlan(ctx context.Context, t remoteThread, plan *remotePlan, res proto.Resolution, afterMode string) error {
	var next struct{ Prompt string }
	decision := codexPlanDecision{owner: c, plan: plan}
	if *res.Approve {
		decision.afterMode = afterMode
		if _, err := c.verifyPlan(ctx, t, plan); err != nil {
			return fmt.Errorf("verify approved plan: %w", err)
		}
		params := map[string]string{"threadId": t.id, "markdown": plan.text}
		// Fresh-thread prep can reject a plan that is already in this thread's history.
		if err := c.wire.call(ctx, "thread/prepareApprovedPlan", params, &next); err != nil || strings.TrimSpace(next.Prompt) == "" {
			next.Prompt = "Implement the plan."
		}
	} else if feedback := strings.TrimSpace(res.Feedback); feedback != "" {
		next.Prompt = prompts.RenderRefused(feedback)
	}
	if next.Prompt != "" {
		unlock, err := c.n.inputTurn(ctx, t.publicID)
		if err != nil {
			return err
		}
		defer unlock()
		return c.n.sendCodex(context.WithValue(ctx, codexPlanDecisionKey{}, decision), t.publicID, next.Prompt, nil)
	}
	return nil
}

var errCodexPlanSuperseded = codexdaemon.ErrPlanSuperseded

// The caller holds c.mu.
func (c *codexRemote) planCurrent(t remoteThread, plan *remotePlan) bool {
	return c.ready && t.joined && !t.provisional && t.plan == plan && t.ended == plan.turn &&
		t.turn == "" && !t.startingPersonaTurn && (t.status == proto.StatusDone || t.status == proto.StatusIdle)
}

func (c *codexRemote) verifyPlan(ctx context.Context, t remoteThread, plan *remotePlan) (remoteThreadData, error) {
	owner, _, err := c.n.codexOwner(t.publicID)
	if err != nil || owner != c {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	c.mu.Lock()
	current := c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	var reply struct{ Thread remoteThreadData }
	params := map[string]any{"threadId": t.id, "includeTurns": true}
	err = c.wire.call(ctx, "thread/read", params, &reply)
	if codexMethodMissing(err) {
		// Paginated history may require reading turns through its own endpoint.
		params["includeTurns"] = false
		err = c.wire.call(ctx, "thread/read", params, &reply)
	}
	if err != nil {
		return remoteThreadData{}, err
	}
	d := reply.Thread
	if d.ID != t.id || d.Status.Type != "idle" {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	var latestID, latestStatus string
	if len(d.Turns) != 0 {
		latest := d.Turns[len(d.Turns)-1]
		latestID, latestStatus = latest.ID, latest.Status
	} else if d.HistoryMode == "paginated" {
		if latestID, latestStatus, err = codex.LatestTurn(ctx, c.wire.call, t.id); err != nil {
			return remoteThreadData{}, err
		}
	}
	c.mu.Lock()
	current = c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil || latestID != plan.turn || latestStatus != "completed" {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	return d, nil
}

func (c *codexRemote) sendDecision(id, text string) {
	ctx, stop := context.WithTimeout(c.ctx, 20*time.Second)
	defer stop()
	if err := c.n.sendCodex(ctx, id, text, nil); err != nil {
		c.n.logf("codex %s: send decision follow-up: %v", id, err)
	}
}
