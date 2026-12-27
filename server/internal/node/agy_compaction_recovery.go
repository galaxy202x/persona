package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

type agyCompactionCursor = agy.CompactionCursor

func localAgyCompactionRuntime(h *runtimeConn) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return agy.IsLocalCompactionRuntime(h.hello.Agent, h.hello.Runtime, h.daemon, h.hello.Caps.RemoteAgent)
}

func (n *Node) refreshAgyCompactions(id string, assistant bool, pass *codexListPass) {
	if n.state == nil {
		return
	}
	st, ok := n.state.get(id)
	h := n.runtimes.ownerOf(id)
	if !ok || !agy.CompactionSessionEligible(st.RemoteAgent, assistant, st.RuntimeAssistant, st.TaskExecution, st.IsMain) || !localAgyCompactionRuntime(h) {
		return
	}
	if unlock, ok := n.execution().Writes().TryTake(id); ok {
		defer unlock()
		n.observeAgyCompactionsLockedFor(h, id, false, pass)
	}
}

func (n *Node) observeAgyCompactionsLocked(h *runtimeConn, id string, startedNew bool) *agyCompactionCursor {
	return n.observeAgyCompactionsLockedFor(h, id, startedNew, nil)
}

func (n *Node) observeAgyCompactionsLockedIn(id string, startedNew bool, pass *codexListPass) *agyCompactionCursor {
	return n.observeAgyCompactionsLockedFor(nil, id, startedNew, pass)
}

func (n *Node) observeAgyCompactionsLockedFor(h *runtimeConn, id string, startedNew bool, pass *codexListPass) *agyCompactionCursor {
	if h == nil {
		h = n.runtimes.ownerOf(id)
	}
	var conversation, dir string
	var ok bool
	if localAgyCompactionRuntime(h) {
		dir = h.agyDataDir()
		n.rememberAgyRoot(dir)
		conversation, _, ok = n.agyRuntimeConversation(h, id)
	} else {
		conversation, ok = agy.CompactionConversationID(id, validID)
	}
	if !ok {
		return nil
	}
	dir = agy.ResolveCompactionRoot(dir, conversation, n.agyRootKnownFor)
	u, readable := n.agyTranscriptMetaIn(dir, conversation, time.Now().UTC(), agyTranscriptPath)
	pass.rememberAgyMeta(conversation, u, readable)
	cursor, compacted := agy.ObserveCompaction(&n.mu, &n.agyCompactions, id, startedNew, readable, u.Checkpoints(), u.LastInput())
	if compacted {
		n.contextCompacted(id)
	}
	return cursor
}

func (n *Node) explicitRuntimeContextCompacted(id string, cursor *agyCompactionCursor) {
	cursor.MarkExplicitPending()
	n.contextCompacted(id)
}
