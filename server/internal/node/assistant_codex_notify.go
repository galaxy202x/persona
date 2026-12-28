package node

import (
	"cmp"
	"encoding/json"
	"io"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// read handles everything the app-server writes: responses, notifications, and requests to us (approvals…).
func (c *codexConn) read(r io.Reader) {
	c.readWithLimit(r, nodeassistant.DefaultCodexLineMax)
}

func (c *codexConn) readWithLimit(r io.Reader, maxLine int) {
	err := nodeassistant.ScanCodexJSONLines(r, maxLine, func(line []byte) {
		var m codexMessage
		if json.Unmarshal(line, &m) != nil {
			return
		}
		c.receive(m)
	})
	nodeassistant.StopUnreadAssistant(c.p.ownerOr(c.n).logger, "codex "+c.key, err, w123StartProc{c.p}) // the exit goroutine in spawnCodex cleans up
}

func (c *codexConn) receive(m codexMessage) {
	if m.Method == "" && len(m.ID) > 0 {
		var id int64
		if json.Unmarshal(m.ID, &id) != nil {
			return
		}
		c.mu.Lock()
		ch := c.pending[id]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- codexReply{Result: m.Result, Err: m.Error}:
			default:
			}
		}
		return
	}
	// Replies and protocol notices, including deprecationNotice from a watchdog thread/read, leave the turn quiet.
	if nodeassistant.CodexMethodNotesActivity(m.Method, len(m.ID) > 0) && c.p != nil {
		c.mu.Lock()
		c.p.reading.Add(1)
		if len(m.ID) > 0 {
			var request codexRequest
			if json.Unmarshal(m.Params, &request) == nil {
				c.noteTurnActivityLocked(request.ThreadID, request.TurnID)
			}
		}
		c.mu.Unlock()
		defer c.p.reading.Add(-1)
	}
	if c.onMessage != nil {
		c.onMessage(m)
		return
	}
	if m.Method != "" && len(m.ID) > 0 {
		c.serve(m)
	} else if m.Method != "" {
		c.notification(m.Method, m.Params)
	}
}

func (c *codexConn) notification(method string, params json.RawMessage) {
	if method == "deprecationNotice" {
		return
	}
	c.startup.Observe(method, params)
	n, p := c.p.ownerOr(c.n), c.p
	ev, ok := nodeassistant.ParseW123CodexNotification(params)
	if !ok {
		return
	}
	c.mu.Lock()
	thread := c.threadID
	c.noteTurnActivityLocked(ev.ThreadID(), nodeassistant.CodexNotificationActivityTurn(method, ev))
	c.mu.Unlock()
	if !nodeassistant.CodexThreadMatches(ev.ThreadID(), thread) {
		return // a subagent's thread: its items are in the main rollout's events anyway
	}
	switch method {
	case "thread/queue/changed":
		// The persistent queue changed out of band (TUI, another client, auto-drain). Refresh the
		// projection cache so the next session list shows the new queue without a wire read on it.
		if ev.ThreadID() == "" || ev.ThreadID() == thread {
			n.refreshAssistantCodexQueue(c, thread)
		}
	case "turn/plan/updated":
		c.mu.Lock()
		applied := ev.ThreadID() != "" && ev.ThreadID() == c.threadID &&
			codexChecklistTurn(ev.TurnID(), c.turnID, c.endedTurnID) && c.checklist.update(params)
		c.mu.Unlock()
		if applied {
			n.notifyCodex()
		}
	case "thread/reverted":
		c.mu.Lock()
		c.checklist = codexChecklist{}
		c.mu.Unlock()
		n.notifyCodex()
	case "thread/closed", "thread/archived":
		c.mu.Lock()
		if ev.ThreadID() != "" && ev.ThreadID() == c.threadID {
			c.policy = nodekit.CodexPolicy{}
			c.permissions.Invalidate()
		}
		c.mu.Unlock()
		n.notifyCodex()
	case "thread/settings/updated":
		c.mu.Lock()
		// An out-of-band policy change invalidates the thread acknowledgement.
		if ev.Settings().HasPolicy() {
			c.policy = nodekit.CodexPolicy{}
			if ev.ThreadID() != "" && ev.ThreadID() == c.threadID {
				c.permissions.ApplySettings(ev.Settings())
				c.configuredEffort = ev.Settings().Effort()
			}
		}
		c.speedModel = ev.Settings().ModelOr(c.speedModel)
		if tier := codexServiceTier(ev.Settings().ServiceTier()); tier != "" {
			c.serviceTier = tier
			c.serviceTierRevision++
		}
		c.mu.Unlock()
		n.notifyCodex()
	case "turn/started":
		c.mu.Lock()
		ended := nodeassistant.CodexTurnStartedRevivesEnded(ev.TurnObjectID(), c.endedTurnID)
		if !ended {
			c.turnID = ev.TurnObjectID()
			c.loop = codexCompactionLoop{}
			c.noteTurnActivityLocked(ev.ThreadID(), ev.TurnObjectID())
		}
		c.mu.Unlock()
		if ended {
			return // a duplicate notification after turn/completed cannot make the same turn active again
		}
		n.ttft.armIfUnarmed(p.id, time.Now(), ev.TurnObjectID())
		p.mu.Lock()
		had := p.partial.Len() > 0
		p.partial.Reset()
		p.turnInterrupted = false
		p.turnError = ""
		p.turnErrorKind = ""
		resumed := !p.busy
		p.busy = true
		p.lastActive = time.Now()
		p.mu.Unlock()
		n.clearExitErrorBy(p)
		if resumed {
			n.notifySessions()
		}
		if had {
			n.emitLive(p, "")
		}
	case "item/started":
		if ev.ItemType() == "fileChange" {
			c.mu.Lock()
			c.files[ev.ItemID()] = ev.ItemChangePaths()
			c.mu.Unlock()
		}
		if ev.ItemType() != "agentMessage" {
			return
		}
		// A new message: the last one is in the rollout by now; clear the live copy so it is not shown twice.
		p.mu.Lock()
		had := p.partial.Len() > 0
		p.partial.Reset()
		p.lastActive = time.Now()
		p.mu.Unlock()
		if had {
			n.emitLive(p, "")
		}
	case "item/agentMessage/delta":
		if ev.Delta() != "" {
			n.ttft.firstToken(p.id, time.Now(), ev.TurnID())
		}
		p.mu.Lock()
		text := n.appendDeltaLocked(p, ev.Delta())
		p.lastActive = time.Now()
		p.mu.Unlock()
		if text != "" {
			n.emitLive(p, text)
		}
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		if ev.Delta() != "" {
			n.ttft.firstToken(p.id, time.Now(), ev.TurnID())
		}
	case "thread/tokenUsage/updated":
		c.noteRequest(ev.InputTokens(), ev.ContextWindow(), c.turnModel())
	case "thread/compacted":
		if !n.successorCompacts(p) {
			c.compacted()
		}
	case "item/completed":
		c.mu.Lock()
		delete(c.files, ev.ItemID())
		delete(c.boundaryApprovals, ev.ItemID())
		c.mu.Unlock()
		if ev.ItemType() == "commandExecution" {
			c.requestTaskSync()
		}
		if ev.ItemType() == "contextCompaction" && !n.successorCompacts(p) {
			c.compacted()
		}
		if ev.ItemType() == "agentMessage" {
			p.mu.Lock()
			p.deltaSent = cmp.Or(ev.ItemText(), p.deltaSent)
			p.mu.Unlock()
			n.emitLive(p, ev.ItemText()) // until the item arrives from the rollout
		}
		if f, err := n.file(p.id); err == nil {
			n.refresh(p.id, f)
		}
	case "turn/completed":
		n.ttft.clearPending(p.id)
		c.mu.Lock()
		if ev.TurnObjectID() != "" {
			c.endedTurnID = ev.TurnObjectID()
		}
		if c.turnID == ev.TurnObjectID() {
			c.turnID = ""
			c.policy.EndTurn()
		}
		c.mu.Unlock()
		var failure, failureKind string
		modelServiceFailure := false
		failure, failureKind, modelServiceFailure = nodeassistant.W123CodexTurnFailure(ev.TurnStatus(), ev.TurnError())
		if stop, model := c.endTurnLoop(); stop != "" {
			// The loop's interrupt (assistant_codex_compaction_loop.go): the user's to act on, never a "Continue".
			if failure == "" {
				failure, failureKind, modelServiceFailure = stop, proto.TurnErrorUser, false
			}
			n.leaveLoopingFallback(p.id, model)
		}
		if failure != "" {
			n.logger.Printf("assistant codex %s: turn %s: %s", short(p.id), ev.TurnStatus(), failure)
		}
		failureKinds, failureKind := nodeassistant.W123CodexFailureKinds(failureKind, modelServiceFailure, assistantModelServiceFailure)
		recovering := n.recoverAssistantResult(p, failure != "", failure, failureKinds...)
		if !recovering {
			n.clearAssistantRecovery(p, failure == "")
			if failure != "" {
				n.handleModelRouteFailure(p, failure)
			}
		}
		p.mu.Lock()
		if !recovering {
			p.finishTurnLocked()
		}
		p.supervisionDecisions.Finish(ev.TurnStatus() == "completed" && failure == "" && !recovering && !p.turnInterrupted)
		p.turnError = failure
		p.turnErrorKind = failureKind
		p.turnInterrupted = false
		p.lastActive = time.Now()
		p.partial.Reset()
		manual := p.manual
		p.manual, p.compacting = false, false
		p.mu.Unlock()
		n.clearExitErrorBy(p)
		if manual && !n.successorCompacts(p) { // the turn the compaction ran in ended before its item came: done, unless it failed
			n.compactionEnded(p.id, snippet(failure))
		}
		if f, err := n.file(p.id); err == nil {
			n.refresh(p.id, f)
		}
		n.emitLive(p, "")
		if !recovering {
			n.notifySessions()
			if p.retiring.Load() {
				n.settleSoon(p)
			}
		}
		c.requestTaskSync()
	case "error":
		if !ev.WillRetry() {
			n.logger.Printf("assistant codex %s: %s", short(p.id), ev.ErrorMessage())
		}
	case "serverRequest/resolved":
		// Answered some other way (the turn was interrupted): drop the phone's question.
		c.mu.Lock()
		cancel := c.asks[string(ev.RequestID())]
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

func (c *codexConn) noteTurnActivityLocked(thread, turn string) {
	if thread != "" && thread == c.threadID && turn != "" && turn == c.turnID {
		c.p.printed()
	}
}
