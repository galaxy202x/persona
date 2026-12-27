package node

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex-backed Persona conversations (assistant: true, agent: "codex") run a
// private `codex app-server` whose codexConn is p.cx. Their queued follow-ups
// live in that app-server's persistent thread queue (#40262), the same wire
// queue the shared app-server route path drives (codex_queue_sendnow.go), but
// the owner is the assistant process's own connection rather than a codexRemote
// in n.codices. These helpers drive p.cx directly and project the queue into
// the same short-TTL text cache (n.codexQueues) the session list reads.

// assistantCodexQueueEntry is the wire entry projection; its shape and text
// predicates live in node/assistant for the queue tests and Send-now planning.
type assistantCodexQueueEntry = nodeassistant.CodexQueueEntry

func assistantCodexQueueListAll(ctx context.Context, c *codexConn, threadID string) ([]assistantCodexQueueEntry, error) {
	entries, err := nodeassistant.ListCodexQueue(ctx, w123QueueCall(c), threadID)
	if errors.Is(err, nodeassistant.ErrCodexQueueTooManyPages) {
		return nil, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.", nil)
	}
	return entries, err
}

// assistantCodexTurnState resolves a running turn id and the paused-after-
// interruption flag from the app-server's thread/read, mirroring
// codexRemote.turnState for the assistant's private connection.
func assistantCodexTurnState(ctx context.Context, c *codexConn, threadID string) (turnID string, interrupted bool, ok bool) {
	return nodeassistant.CodexTurnState(ctx, w123QueueCall(c), threadID)
}

// w123QueueCall adapts the codexConn wire call to the raw-JSON seam the
// assistant package's queue reads use: the request document is decoded back
// to the legacy map at this boundary.
func w123QueueCall(c *codexConn) nodeassistant.CodexQueueCallFunc {
	return func(ctx context.Context, method string, raw json.RawMessage, out any) error {
		var params map[string]any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &params)
		}
		return c.call(ctx, method, params, out)
	}
}

// rememberAssistantCodexQueue replaces the cached projection with the wire
// queue's full texts. The cache keeps full wire text (context included) so
// Send-now planning matches exactly; display strips the context blocks.
func (n *Node) rememberAssistantCodexQueue(ctx context.Context, c *codexConn, threadID string) {
	if c == nil || threadID == "" {
		return
	}
	listCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	entries, err := assistantCodexQueueListAll(listCtx, c, threadID)
	if err != nil {
		return
	}
	n.codexQueues.Remember(threadID, nodeassistant.ListedCodexQueueTexts(entries), time.Now())
}

// refreshAssistantCodexQueue schedules a coalesced, generation-fenced wire
// refresh for a queue/changed notification. The shared WireCache is typed on
// *codexRemote; a carrier carrying only this connection's wire is enough for
// listCodexQueueSnapshot, which uses wire.call and a background context.
func (n *Node) refreshAssistantCodexQueue(c *codexConn, threadID string) {
	if c == nil || threadID == "" {
		return
	}
	carrier := &codexRemote{wire: c}
	n.codexQueues.Refresh(threadID, carrier, listCodexQueueSnapshot,
		func(_ *codexRemote, _ []string) { n.notifySessionsSoon() })
}

// assistantCodexSendNow delivers the first/unique queued message immediately.
// While a turn runs it steers the matching entry and removes it from the queue;
// on a paused/idle thread it starts the stored submission intact (#40262).
func (n *Node) assistantCodexSendNow(ctx context.Context, p *assistantProc) error {
	c := p.cx
	if c == nil {
		return refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	return nodeassistant.CodexSendNow(ctx, w123QueueCall(c), w123SendNowDeps{n: n, c: c, p: p})
}

// w123SendNowDeps adapts the node and its codex connection/proc to the Send-now
// port, copying state under the same locks the original code held.
type w123SendNowDeps struct {
	n *Node
	c *codexConn
	p *assistantProc
}

func (d w123SendNowDeps) ThreadSnapshot() (thread, turnID, endedTurn string) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	return d.c.threadID, d.c.turnID, d.c.endedTurnID
}

func (d w123SendNowDeps) SetTurn(id string) {
	d.c.mu.Lock()
	d.c.turnID = id
	d.c.endedTurnID = ""
	d.c.mu.Unlock()
}

func (d w123SendNowDeps) SetProcBusy() {
	d.p.mu.Lock()
	d.p.busy = true
	d.p.turnInterrupted = false
	d.p.lastActive = time.Now()
	d.p.mu.Unlock()
}

func (d w123SendNowDeps) CachedWant(thread string) ([]string, bool) {
	return d.n.codexCachedQueue(thread)
}

func (d w123SendNowDeps) RememberTexts(thread string, texts []string) {
	d.n.codexQueues.Remember(thread, texts, time.Now())
}

func (d w123SendNowDeps) RememberQueue(ctx context.Context, thread string) {
	d.n.rememberAssistantCodexQueue(ctx, d.c, thread)
}

func (d w123SendNowDeps) RefreshQueue(thread string) {
	d.n.refreshAssistantCodexQueue(d.c, thread)
}

func (d w123SendNowDeps) NotifySessions() { d.n.notifySessions() }

func (d w123SendNowDeps) SendNowDoubt(thread string) (submissionID, clientMsgID string, ok bool) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if doubt := d.c.sendNowDoubt; doubt != nil && d.c.threadID == thread {
		return doubt.submissionID, doubt.clientMsgID, true
	}
	return "", "", false
}

func (d w123SendNowDeps) MarkSendNowDoubt(thread, submissionID, clientMsgID string) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if d.c.threadID != thread {
		return
	}
	d.c.sendNowDoubt = &codexSendNowDoubt{submissionID: submissionID, clientMsgID: clientMsgID}
}

func (d w123SendNowDeps) ClearSendNowDoubt(thread string) {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if d.c.threadID == thread {
		d.c.sendNowDoubt = nil
	}
}

// assistantCodexEditQueue applies the same keep-index contract as
// assistantEditQueue against the Codex persistent queue: omitted entries are
// deleted, and a reorder deletes the moved suffix and re-adds the kept entries
// in the new order with their original inputs (#40262).
func (n *Node) assistantCodexEditQueue(ctx context.Context, p *assistantProc, keep []int, expected []string) (proto.QueueEdit, error) {
	c := p.cx
	if c == nil {
		return proto.QueueEdit{}, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	c.mu.Lock()
	thread := c.threadID
	c.mu.Unlock()
	if thread == "" {
		return proto.QueueEdit{}, refusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	return nodeassistant.CodexEditQueue(ctx, w123QueueCall(c), w123SendNowDeps{n: n, c: c, p: p}, thread, keep, expected, func() string { return newUUID() })
}
