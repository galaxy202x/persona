package node

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Headless Assistant conversation rewind (#18238).
//
// Claude Code assistant sessions rewind conversation context using print-mode
// `claude -p --resume <id> --resume-session-at <anchor_uuid>` (verified on >= 2.1.322, roundMinClaude).
// Between rewind and the next user message, the anchor and cut UUID are persisted in sessionState so a
// node restart never resurrects truncated turns and never drops --resume-session-at. Rewinding before
// the first user message (no predecessor anchor) sets PendingRewindReset so the next send starts fresh
// under the same conversation ID if the manager did not rotate logical segments.

// rewindAssistant handles session.rewind for headless Assistant conversations. The caller holds n.execution().Writes().Take(id).
func (n *Node) rewindAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	if o.Restore != RestoreConversation {
		return nil, rewindError(rewindUnsupported, "Assistant conversations only support conversation-only rewind.")
	}
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		return nil, rewindError(rewindUnsupported, "Guest conversations cannot be rewound.")
	}
	if n.isVisitorSession(id) || st.Visitor {
		return nil, rewindError(rewindUnsupported, "Visitor conversations cannot be rewound.")
	}
	if n.assistantOrigin(id) == originInbox || st.Origin == originInbox {
		return nil, rewindError(rewindUnsupported, "Inbox conversations cannot be rewound.")
	}
	if st.SegmentRetired {
		return nil, rewindError(proto.CodeRewindRetiredSegment, "Messages from before switching engines or computers cannot be rewound.")
	}
	if n.runtimeAssistant(id) {
		return n.rewindRuntimeAssistant(ctx, id, o)
	}
	agent := n.assistantConversationAgent(ctx, id, st)
	switch agent {
	case "claude":
		return n.rewindClaudeAssistant(ctx, id, o)
	case "codex":
		return n.rewindCodexAssistant(ctx, id, o)
	default:
		return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
	}
}

func (n *Node) rewindRuntimeAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	s, h, ok := n.runtimes.rowOf(id)
	if !ok {
		var label string
		h, label, _ = n.runtimes.belongs(id)
		if h == nil {
			return nil, n.runtimeAway(ctx, label)
		}
	}
	h.mu.Lock()
	supported := h.hello.Caps.Rewind
	h.mu.Unlock()
	if !supported || s.IsSubagent || strings.Contains(id, subagentSep) ||
		(s.Capabilities != nil && s.Capabilities.Rewind != nil && !*s.Capabilities.Rewind) {
		return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding.")
	}
	// A connected runtime can load and rewind an at-rest (offline-listed) Assistant conversation on demand;
	// disconnected runtimes already returned runtimeAway above (#22457).
	if s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	if n.runtimes.activeCompaction(id) != nil {
		return nil, rewindError(rewindBusy, "Wait for compaction to finish before rewinding.")
	}
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	roGen, roCapGen := h.currentProfileGen(), h.currentCapGen()
	rewindRO, roErr := n.readonlyActionGate(ctx, h, id, roGen, roCapGen, false, false, nil, st.Launcher, false)
	if roErr != nil {
		return nil, roErr
	}
	cwd := n.runtimeAssistantCwd(id, "", st)
	params := o.runtimeParams(id, RestoreConversation)
	params["assistant"] = true
	if env := n.assistantEnvForRuntime(h, cwd, id); env != nil {
		params["env"] = env
	}
	cctx, cancel := context.WithTimeout(ctx, rewindTotalLimit)
	defer cancel()
	if rewindRO {
		if _, err := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, true, false, params, st.Launcher, true); err != nil {
			return nil, err
		}
	} else if err := n.applyAgySessionParams(cctx, h, id, st.Launcher, params, false, true); err != nil {
		return nil, err
	}
	if h.agent() == agyAgent && st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil {
		if err := n.applyRuntimeWriteProfile(cctx, h, id, cwd, st, params); err != nil {
			return nil, err
		}
	}
	var res map[string]any
	n.invalidateRuntimeReadFlights(id)
	defer n.invalidateRuntimeReadFlights(id)
	if _, lateErr := n.readonlyActionGate(cctx, h, id, roGen, roCapGen, rewindRO, true, nil, st.Launcher, false); lateErr != nil {
		return nil, lateErr
	}
	finishAgy := n.runtimes.agyWorkBegin(h, "session.rewind", id)
	err := h.peer.Call(cctx, "session.rewind", params, &res)
	finishAgy(err, false)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()
	return res, nil
}

func (n *Node) assistantConversationAgent(ctx context.Context, id string, st sessionState) string {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.agent != "" {
		return p.agent
	}
	if a := n.conversationAgent(id); a != "" {
		return a
	}
	if st.Launcher != "" {
		if a, err := n.assistantAgent(ctx, st.Launcher); err == nil && a != "" {
			return a
		}
	}
	return "claude"
}

func (n *Node) rewindClaudeAssistant(ctx context.Context, id string, o rewindOpts) (map[string]any, error) {
	if n.execution().LosesRewinds() { // as before any point could be chosen: a cut or a held message would not outlive this node
		o.Reason, o.Stop, o.ExpectedBoundary = proto.RewindReasonEdit, false, ""
	}
	defer n.assistantExec().Life().Take(id)()

	n.mu.Lock()
	p := n.processes.Session(id)
	_, recovering := n.recoveryReg().Get(id)
	n.mu.Unlock()
	if recovering {
		return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
	}
	version, alive, busy := "", p != nil && p.alive(), false
	if alive {
		p.mu.Lock()
		other := p.agent != "claude"
		busy = len(p.queuedLocked()) > 0
		version = p.claudeVersion
		p.mu.Unlock()
		if other {
			return nil, rewindError(rewindUnsupported, "This assistant launcher does not support rewinding yet.")
		}
		if busy = busy || n.occupied(p); busy && !o.Stop {
			return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
		}
	}

	f, err := n.file(id)
	if err != nil {
		return nil, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	if _, _, err := f.RefreshSpan(); err != nil {
		return nil, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
	}
	if version == "" {
		if tr, err := roundAnchor(f.Where()); err == nil {
			version = tr.version
		}
	}
	if version == "" { // a current one: the pending rewind saved below stays when Claude Code refuses its anchor
		version = n.claudeV.last.Fresh(ctx, claudeVersionOf)
	}
	if !versionAtLeast(version, roundMinClaude) {
		return nil, rewindError(rewindUnsupported, "Rewinding an assistant conversation requires Claude Code 2.1.322 or later.")
	}

	if o.ExpectedHistory != "" {
		if cur := f.End().History; cur != o.ExpectedHistory {
			return nil, rewindError(rewindMismatch, "The conversation changed before rewinding. Reload and try again.")
		}
	}

	plan, err := claudeRewindPlan(f, o, nil)
	if err != nil {
		return nil, err
	}

	// Stop the process only after all validations passed. It writes until it is stopped, so what is left out is planned again
	// once it is; no message goes in meanwhile, since every send waits for the locks held here.
	var held []assistantInput
	if alive {
		var waiting []assistantInput
		if busy || !n.stopSettled(ctx, p) {
			if !o.Stop {
				return nil, rewindError(rewindBusy, "Wait for the session to become idle before rewinding.")
			}
			if waiting, err = n.stopForRewind(ctx, id, p); err != nil {
				return nil, err
			}
		}
		n.clearTasks(id)
		shown := plan
		if _, _, err = f.RefreshSpan(); err != nil {
			err = rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		} else {
			plan, err = claudeRewindPlan(f, o, waiting)
		}
		// One that started after all goes in again too when it is cut: it was waiting when the owner confirmed.
		held = slices.DeleteFunc(waiting, func(w assistantInput) bool {
			return !w.back && (shown.Removes(w.id) || err != nil && plan.Removes(w.id))
		})
		if err != nil {
			n.state.update(id, func(st *sessionState) bool { return st.hold(held) })
			go n.sendHeld(context.WithoutCancel(ctx), id)
			return nil, err
		}
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	from, last, keep := plan.Cut()
	shown := f.Shown()
	if n.state != nil {
		cwd := ""
		if p != nil {
			cwd = p.cwd
		}
		if cwd == "" {
			cwd = n.assistantDirOfProject(filepath.Base(filepath.Dir(f.Where())))
		}
		n.state.updateOrCreate(id, sessionState{Cwd: cwd}, func(st *sessionState) bool {
			st.Cwd = cmp.Or(st.Cwd, cwd)
			st.PendingRewindCutUUID = plan.TargetUUID()
			st.PendingRewindReset = plan.FirstMessage()
			st.PendingRewindAnchor = ""
			if !st.PendingRewindReset {
				st.PendingRewindAnchor = plan.AnchorUUID()
			}
			if c := st.PendingRewindCut; c != nil && c.Keep { // an earlier rewind, with no message since: this one need not cover it
				st.RewindCuts = append(slices.Clone(st.RewindCuts), *c)
			}
			st.PendingRewindCut = nil
			if last != "" {
				st.PendingRewindCut = &assistantwire.RewindCut{From: from, Last: last, Keep: keep}
			}
			st.hold(held)
			return true
		})
		go n.sendHeld(context.WithoutCancel(ctx), id)
	}

	mu := n.pushLock(id)
	mu.Lock()
	var span transcript.Span
	var ok bool
	if last != "" {
		span, ok = f.RewoundFrom(from, last)
	} else {
		span, ok = f.RewoundAt(plan.TargetUUID())
	}
	if ok {
		n.applyRewound(id, f, span)
	}
	mu.Unlock()
	if !ok {
		span = f.End()
	}
	n.emitDelta(id, "")
	n.notifySessionsSoon()

	return transcript.CutOf(shown, f.Shown()).Report(o.ReportCut, func(items []proto.Item) { // as session.items has them
		_, _ = n.toolViews.attach(id, items, false, f), n.ttft.annotate(id, items, false)
	}, map[string]any{
		"prompt":         plan.Prompt(),
		"restore":        RestoreConversation,
		"code_restored":  false,
		"input_cleared":  true,
		"history":        span.History,
		"target_item_id": plan.TargetItemID(),
		"anchor_uuid":    plan.AnchorUUID(),
		"first_message":  plan.FirstMessage(),
		"moved":          plan.Moved(),
	}), nil
}

// claudeRewindPlan finds where to cut. Rewinding goes by the exact item, whoever wrote it. An edit replaces one of the owner's
// own messages, and a request that names its message by words (an older client) keeps counting only those. waiting: the messages
// that go in again after it, wherever they are by now.
func claudeRewindPlan(f *transcript.File, o rewindOpts, waiting []assistantInput) (plan transcript.RewindPlan, err error) {
	if o.Reason != proto.RewindReasonEdit && strings.TrimSpace(o.TargetItemID) != "" {
		if plan, err = f.PlanRewindPoint(o.TargetItemID); err != nil {
			return plan, rewindError(rewindFailed, "Could not read the conversation history: %v", err)
		}
	} else {
		plan = f.PlanRewind(o.TargetItemID, o.Prompt, o.Occurrence, o.PromptsAfter)
	}
	again := make([]string, len(waiting))
	for i, w := range waiting {
		again[i] = w.id
	}
	return plan, plan.Refusal(o.ExpectedBoundary, o.Stop, again)
}

// prepareClaudePendingRewind consumes any persisted pending rewind state before spawning a Claude assistant turn.
// Caller holds n.execution().Writes().Take(id) and n.assistantExec().Life().Take(id).
func (n *Node) prepareClaudePendingRewind(ctx context.Context, id string, p *assistantProc) (round spawnRound, forceFresh bool, backupPath, origPath string, err error) {
	if n.state == nil {
		return spawnRound{}, false, "", "", nil
	}
	st, ok := n.state.get(id)
	if !ok || (!st.PendingRewindReset && st.PendingRewindAnchor == "") {
		return spawnRound{}, false, "", "", nil
	}
	if p != nil && p.alive() {
		if !n.stopSettled(ctx, p) {
			return spawnRound{}, false, "", "", rewindError(rewindBusy, "Wait for the session to become idle before continuing.")
		}
		n.clearTasks(id)
	}
	n.forgetCacheWarm(id)
	n.mu.Lock()
	delete(n.ctxSent, id)
	n.mu.Unlock()

	if st.PendingRewindReset {
		origPath = n.transcriptPath(id)
		if origPath != "" {
			backupPath = transcript.ResetPath(origPath) // stays: the node lists the branch from it
			if renameErr := os.Rename(origPath, backupPath); renameErr != nil {
				if os.IsNotExist(renameErr) {
					backupPath = ""
				} else {
					return spawnRound{}, false, "", "", rewindError(rewindFailed, "Could not reset conversation transcript: %v", renameErr)
				}
			}
			n.mu.Lock()
			delete(n.paths, id)
			delete(n.pathsAt, id)
			delete(n.metas, origPath)
			delete(n.files, id)
			n.mu.Unlock()
			forgetOfflineScan()
		}
		return spawnRound{}, true, backupPath, origPath, nil
	}
	return spawnRound{anchor: st.PendingRewindAnchor, rewind: true}, false, "", "", nil
}

// clearRewind forgets the rewind st waited to go on from, whose first message has gone in.
func (st *sessionState) clearRewind() {
	switch {
	case st.PendingRewindReset: // a new file, which none of them is in
		st.RewindCuts = nil
	case st.PendingRewindCut != nil && st.PendingRewindCut.Keep:
		st.RewindCuts = append(slices.Clone(st.RewindCuts), *st.PendingRewindCut)
	}
	st.PendingRewindAnchor, st.PendingRewindCutUUID, st.PendingRewindReset, st.PendingRewindCut = "", "", false, nil
}

// restorePendingRewindReset restores the backed-up transcript file if starting the fresh replacement failed.
func (n *Node) restorePendingRewindReset(id, origPath, backupPath string) {
	if backupPath == "" || origPath == "" {
		return
	}
	if err := os.Rename(backupPath, origPath); err == nil {
		n.mu.Lock()
		delete(n.paths, id)
		delete(n.pathsAt, id)
		delete(n.files, id)
		n.mu.Unlock()
	}
}

// applyPersistedRewind reapplies a persisted PendingRewindCutUUID onto a freshly opened transcript.File so a node
// restart never resurrects truncated turns.
func (n *Node) applyPersistedRewind(id string, f *transcript.File) {
	if f == nil || id == "" || n.state == nil {
		return
	}
	st, ok := n.state.get(id)
	if !ok || !st.hasRewound() {
		return
	}
	_, _, _ = f.RefreshSpan()
	if st.restoreRewound(f) {
		path := f.Where()
		n.mu.Lock()
		m := n.metas[path]
		m.rewound = f.RewoundLines()
		m.mtime = time.Time{}
		m.readAt = time.Time{}
		n.metas[path] = m
		n.mu.Unlock()
	}
}

func (n *Node) guestRewindForbidden(id, cwd string, st sessionState, pass *codexListPass) bool {
	if st.Guest != nil || st.GuestKind != "" || n.roomStateIn(st, pass) {
		return true
	}
	isGuest, _, _, _, _ := n.guestSessionInfoLookup(id, cmp.Or(cwd, st.Cwd), false, pass)
	return isGuest
}

func (n *Node) assistantRewindForbidden(id, cwd string, st sessionState, pass *codexListPass) bool {
	if st.SegmentRetired || st.Origin == originInbox || n.assistantOrigin(id) == originInbox {
		return true
	}
	return n.guestRewindForbidden(id, cwd, st, pass)
}

// claudeAssistantRewindSupported reports whether a Claude assistant session row can advertise capabilities.rewind=true.
// Non-blocking: uses live process version, cached claudeV, or cached quickMeta version (never shells out during listing).
func (n *Node) claudeAssistantRewindSupported(id, cwd string, st sessionState, pass *codexListPass) bool {
	if n.assistantRewindForbidden(id, cwd, st, pass) {
		return false
	}
	version := ""
	n.mu.Lock()
	if p := n.processes.Session(id); p != nil && p.alive() {
		p.mu.Lock()
		if p.agent == "claude" {
			version = p.claudeVersion
		}
		p.mu.Unlock()
	}
	n.mu.Unlock()
	if version == "" {
		version = n.claudeV.cached()
	}
	if version == "" {
		if path := n.transcriptPathIn(id, pass); path != "" {
			n.mu.Lock()
			version = n.metas[path].version
			n.mu.Unlock()
		}
	}
	return versionAtLeast(version, roundMinClaude)
}

// assistantRewindCaps sets rewind/edit_in_place capabilities on headless Assistant rows during decorateIn (#18238).
func (n *Node) assistantRewindCaps(s *proto.Session, st sessionState, pass *codexListPass) {
	if s.PaneID != "" || s.SourceKind != "" || !n.isAssistantSessionIn(s.SessionID, pass) {
		return
	}
	if s.Capabilities == nil {
		s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
	}
	if s.Status == proto.StatusOffline || s.Status == proto.StatusInterrupted {
		s.Capabilities.StopCause = st.StopCause
	}
	s.Capabilities.RewindCode = proto.Bool(false)
	mode, effort, failed := n.assistantExec().PendingModes(s.SessionID)
	if mode != "" {
		s.SetPendingPermission(mode, failed)
	}
	if effort != "" {
		s.PendingEffort = &effort
		s.EffortChangeFailed = failed
	}
	agent := cmp.Or(s.Agent, "claude")
	if s.IsSubagent || s.Archived {
		s.Capabilities.Rewind = proto.Bool(false)
		s.Capabilities.EditInPlace, s.Capabilities.RewindAnyPoint = false, false
		return
	}
	var supported bool
	switch agent {
	case "claude":
		supported = n.claudeAssistantRewindSupported(s.SessionID, s.Cwd, st, pass)
	case "codex":
		supported = n.codexAssistantRewindSupported(s.SessionID, s.Cwd, st, pass)
	default:
		supported = false
	}
	s.Capabilities.Rewind = proto.Bool(supported)
	s.Capabilities.EditInPlace = supported
	s.Capabilities.RewindAnyPoint = supported && agent == "claude" && !n.execution().LosesRewinds()
}

// runtimeRewindCaps narrows rewind capabilities on runtime rows in sessions.go so listed capabilities
// match rewind/rewindAssistant rules without mutating shared capabilities pointers from normalizeRuntimeSessions.
func (n *Node) runtimeRewindCaps(s *proto.Session, st sessionState, isAssistant bool, pass *codexListPass) {
	if s == nil || s.Capabilities == nil {
		return
	}
	assistantRow := isAssistant || (st.RuntimeAssistant && st.Pane == "") || (identity.IsAssistantDir(s.Cwd) && !s.IsAssistantSubagent())
	disableRewind := false
	if assistantRow {
		disableRewind = s.IsSubagent || s.Archived || n.assistantRewindForbidden(s.SessionID, s.Cwd, st, pass)
	} else {
		disableRewind = n.guestRewindForbidden(s.SessionID, s.Cwd, st, pass)
	}
	s.Capabilities = runtimeextras.NarrowRewind(s.Capabilities, disableRewind, assistantRow)
}

// sessionBranches returns read-only Claude JSONL branch summaries for session id (session.branches RPC).
func (n *Node) sessionBranches(id string) ([]proto.BranchPoint, error) {
	return nodeassistant.SessionBranches(w12BranchDeps{n: n}, id)
}

// sessionBranchSubtree returns the items of one abandoned Claude JSONL subtree (session.branch_subtree RPC).
func (n *Node) sessionBranchSubtree(id, rootUUID string, foldWork bool) (map[string]any, error) {
	subtree, err := nodeassistant.BranchSubtree(w12BranchDeps{n: n}, id, rootUUID, foldWork)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"root_uuid": subtree.RootUUID(),
		"items":     subtree.Items(),
		"partial":   subtree.Partial(),
	}, nil
}

// persistedRewindLines returns rewound line UUIDs for a transcript path when a persisted rewind survived restart
// before n.file(id) was explicitly opened.
func (n *Node) persistedRewindLines(path string) []string {
	if n.state == nil {
		return nil
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if !validID(id) {
		return nil
	}
	st, ok := n.state.get(id)
	if !ok || !st.hasRewound() {
		return nil
	}
	f, err := n.transcriptFile(id)
	if err != nil {
		return nil
	}
	return f.RewoundLines()
}

// hasRewound says the node remembers a rewind the conversation's transcript has to be read with.
func (st *sessionState) hasRewound() bool {
	return st.PendingRewindCutUUID != "" || len(st.RewindCuts) > 0
}

// restoreRewound applies the remembered rewinds to f, just read; it says whether anything was left out.
func (st *sessionState) restoreRewound(f *transcript.File) bool {
	return f.RestoreRewinds(st.RewindCuts, st.PendingRewindCut, st.PendingRewindCutUUID)
}

// rewindPending says the conversation's next message goes on from a rewind.
func (n *Node) rewindPending(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.get(id)
	return ok && (st.PendingRewindReset || st.PendingRewindAnchor != "")
}

// rewindTakeBackWait bounds taking the waiting messages back from Claude Code before it is stopped.
const rewindTakeBackWait = 5 * time.Second

// occupied says stopping p would cut something off: a turn, a subagent, a hook or a request that waits for its answer.
func (n *Node) occupied(p *assistantProc) bool {
	subagent := n.hasRunningSubagent(p.id)
	n.mu.Lock()
	defer n.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	return subagent || n.hookFlights.active(p.id) || p.workingLocked() || len(p.controls) > 0
}

// stopForRewind stops conversation id's process p in the middle of its turn, as Stop does, and returns once it exited, with the
// messages Claude Code may still have held. They are taken back first, by its own cancel, which says for each whether it had
// started (back: it had not). The caller holds the conversation's typing and lifecycle locks, so none starts before the rewind
// is done. When p does not exit in time nothing is rewound, and p stays the conversation's process until it does.
func (n *Node) stopForRewind(ctx context.Context, id string, p *assistantProc) ([]assistantInput, error) {
	n.cancelAssistantRecovery(id)
	p.mu.Lock()
	waiting := slices.DeleteFunc(slices.Clone(p.written), func(w assistantInput) bool { return !p.holdsLocked(w) })
	p.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, rewindTakeBackWait)
	defer cancel()
	for i := range waiting {
		waiting[i].back, _ = p.cancelQueued(cctx, waiting[i].id) // no answer: whether it started is read off the transcript
	}
	n.mu.Lock()
	current := n.takeAssistantLocked(id)
	n.mu.Unlock()
	n.retireAuthority(true, current, false)
	if left := stopAndWait([]*assistantProc{p}); left > 0 {
		n.mu.Lock()
		if !n.processes.Has(id) {
			n.processes.Register(id, "", p)
		}
		n.mu.Unlock()
		waiting = slices.DeleteFunc(waiting, func(w assistantInput) bool { return !w.back })
		n.state.update(id, func(st *sessionState) bool { return st.hold(waiting) })
		go func() { <-p.exited; n.sendHeld(context.WithoutCancel(ctx), id) }()
		return nil, refusal(rewindBusy, "The running turn did not stop in time. Try again.", map[string]any{"reason": "not_stopped"})
	}
	p.forgetTaskInventory()
	n.logf("assistant %s: stopped its turn to rewind (%d message(s) waited)", short(id), len(waiting))
	return waiting, nil
}

// hold keeps the messages that go in again after a rewind, behind any that still wait for that.
func (st *sessionState) hold(held []assistantInput) bool {
	st.RewindHeld = slices.Clone(st.RewindHeld)
	for _, w := range held {
		st.RewindHeld = append(st.RewindHeld, w.turn.Hold(w.text, w.images, w.supervision, w.skillOwner))
	}
	return len(held) > 0
}

// sendHeld gives conversation id the messages a rewind took back, in order: the first starts it again from the rewind point, the
// others wait in Claude Code's queue as before. Every send comes through here first (assistantSend), so a newer message waits for
// them. It ends with n's connection, whatever ctx is. While any is left to send it says so, and tries them again by itself.
func (n *Node) sendHeld(ctx context.Context, id string) error {
	if st, _ := n.state.get(id); len(st.RewindHeld) == 0 || runtimeextras.SendingHeld(ctx) {
		return nil
	}
	return runtimeextras.HeldEdit(func(change func(*[]assistantwire.RewindHeld) bool) {
		n.state.update(id, func(st *sessionState) bool { return change(&st.RewindHeld) })
	}).Run(ctx, n.serveCtx, n.peer, n.execution(), id, n.logf, func(ctx context.Context, m assistantwire.RewindHeld) error {
		if transcript.WasSent(n.transcriptPath(id), string(m.ID)) { // this node, or the one before it, ended before it noted so
			n.inputAccepted(ctx, id, -1, true)
			return nil
		}
		launcher, execution, err := n.recoveryExecution(ctx, id)
		if err = cmp.Or(ctx.Err(), err); err != nil { // its time is up, or it cannot start now
			return err
		}
		ctx = context.WithValue(runtimeextras.WithInput(ctx, runtimeextras.HeldTurnInput(m), withClientMsgID), taskInputKey{}, true) // it may name files, as it did
		if m.Supervision {
			ctx = context.WithValue(ctx, supervisionDeliveryKey{}, true)
		}
		_, err = n.assistantSend(withSkillOwner(ctx, m.SkillOwner), id, "", launcher, m.Text, m.Images, "", "", execution)
		return err
	})
}

// beginInput is a message's turn at conversation id's input, behind the held ones (sendHeld).
func (n *Node) beginInput(ctx context.Context, id string) (func(), error) {
	ahead := func() (held []assistantwire.RewindHeld) {
		if st, _ := n.state.get(id); !st.SegmentRetired && !runtimeextras.SendingHeld(ctx) && !n.execution().LosesRewinds() {
			held = st.RewindHeld
		}
		return held
	}
	return runtimeextras.BeginBehindHeld(func() bool { return runtimeextras.HeldWaits(ahead()) }, func() error {
		if len(ahead()) == 0 {
			return nil
		}
		return n.sendHeld(ctx, id)
	}, func() (func(), error) { return n.execution().Begin(ctx, id, admissionFrom(ctx), nil) }, i18n.From(ctx))
}

// previewRewind answers session.rewind_preview. It is a method of its own, not a flag of session.rewind, so that a node
// that does not know it refuses instead of rewinding. It changes nothing and takes no lock.
func (n *Node) previewRewind(ctx context.Context, id, target string) (assistantwire.RewindPreview, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return assistantwire.RewindPreview{}, err
	}
	var st sessionState
	if n.state != nil {
		st, _ = n.state.get(id)
	}
	if n.execution().LosesRewinds() || !n.isAssistantSession(id) || n.runtimeAssistant(id) || n.isVisitorSession(id) || st.Visitor ||
		n.assistantRewindForbidden(id, st.Cwd, st, nil) || n.assistantConversationAgent(ctx, id, st) != "claude" {
		return assistantwire.RewindPreview{}, rewindError(rewindUnsupported, "This conversation does not support rewinding to this point.")
	}
	f, err := n.file(id)
	if err != nil {
		return assistantwire.RewindPreview{}, rewindError(rewindNothing, "There is no message to rewind to.")
	}
	n.refresh(id, f) // the lines it reads are pushed, not lost to the clients watching
	plan, err := claudeRewindPlan(f, rewindOpts{TargetItemID: target}, nil)
	if err != nil {
		return assistantwire.RewindPreview{}, err
	}
	out := plan.Preview()
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p != nil && p.alive() {
		out.Working = n.occupied(p)
		p.mu.Lock()
		for _, w := range p.written {
			if p.holdsLocked(w) {
				out.Waiting++
			}
		}
		p.mu.Unlock()
	}
	return out, nil
}

func init() {
	register(&nodeBindings, assistantwire.DeviceSessionRewindPreview, func(n *Node, t *Methods) {
		BindSession(t, assistantwire.DeviceSessionRewindPreview, func(ctx context.Context, a Admission, p assistantwire.RewindPreviewParams) (assistantwire.RewindPreview, error) {
			return n.previewRewind(ctx, a.SessionID(), string(p.TargetItemID))
		})
	})
}

// ---- W12-2 adapters merged from assistant_w12_2_rewind_forward.go ----

// Wave 12-2 adapter for the read-only rewind branch cores moved into
// internal/node/assistant. Transcript file lookup stays on the Node; the
// subpackage works with the returned transcript.File and typed proto items.

type w12BranchDeps struct{ n *Node }

func (d w12BranchDeps) OpenTranscript(id string) (*transcript.File, error) {
	return d.n.file(id)
}

var _ nodeassistant.BranchDeps = w12BranchDeps{}
