package roundbind

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// LedgerInterruptedProof reports whether a persisted interrupted turn ledger entry matches c at
// its current row revision/timestamp, allowing RoundProofs to recognize an interrupted idle session
// even across a manager restart before any new transcript read occurs.
func LedgerInterruptedProof(
	hasTurn bool, turnState, interruptedState, turnMachine, turnSession, turnKey string,
	turnRev int64, turnSeen time.Time, c proto.Session,
) (bool, string) {
	if !hasTurn || turnState != interruptedState || turnMachine != c.MachineID || !proto.SessionNamesID(c, turnSession) {
		return false, ""
	}
	if turnRev != 0 && turnRev == c.Rev || turnRev == 0 && !c.UpdatedAt.After(turnSeen) {
		return true, turnKey
	}
	return false, ""
}

// ProveStoppedRound verifies uncached node-proven stopped rows against their transcripts, relinks
// round baselines when a held aborted child is present, and when another worker has already closed
// cleanly within the round, checks idle peers so an interrupted idle predecessor is ranked behind
// the worker that finished the round.
func ProveStoppedRound(
	listed []proto.Session,
	p RoundProofs,
	machineFresh func(string) bool,
	proofEpoch func(string) (uint64, time.Time),
	openCached func(proto.Session, time.Time, uint64) bool,
	readItems func(proto.Session) ([]proto.Item, bool),
	turnClosed func(proto.Session, []proto.Item) bool,
	noteOpen func(proto.Session, time.Time, uint64),
	noteProof func(proto.Session, time.Time, uint64, bool, string),
	markAndRelink func() RoundLink,
	settledIdle func([]proto.Session, proto.Session) bool,
) ([]proto.Session, RoundProofs) {
	held := false
	for _, c := range p.SettledRows(listed) {
		if !taskapp.ProvenStoppedRow(c) || !machineFresh(c.MachineID) {
			continue
		}
		gen, conn := proofEpoch(c.MachineID)
		if held = held || p.Aborted(c); openCached(c, conn, gen) || p.Aborted(c) {
			continue
		}
		items, read := readItems(c)
		if !read {
			continue
		}
		closed := turnClosed(c, items)
		interrupted, end := closed && taskapp.TurnEndInterrupted(items), RoundEnd(items)
		if !closed || interrupted && !p.Releasable(c) {
			noteOpen(c, conn, gen)
			continue
		}
		noteProof(c, conn, gen, interrupted, end)
		held = p.Saw(c, interrupted, end) || held
	}
	if held {
		p = p.Relink(markAndRelink())
	}
	if len(listed) > 1 && p.Clean() {
		for _, c := range listed {
			if taskapp.ProvenStoppedRow(c) || !machineFresh(c.MachineID) || p.Interrupted(c) || p.CleanFor(c) || !settledIdle(listed, c) {
				continue
			}
			gen, conn := proofEpoch(c.MachineID)
			items, read := readItems(c)
			if !read {
				continue
			}
			if turnClosed(c, items) && taskapp.TurnEndInterrupted(items) {
				end := RoundEnd(items)
				noteProof(c, conn, gen, true, end)
				p.Saw(c, true, end)
			}
		}
	}
	return p.SettledRows(listed), p
}

// SettledRoundAgents resolves supersession (ignoring stale rows on unreachable machines and
// allowing a newer proven clean-in-round worker to supersede unreachable/stopped predecessors),
// proves stopped rows, and reports whether every unsuperseded active link was reached.
func SettledRoundAgents(
	agentCount int,
	agentAt func(int) (machine, sid string, active, sub bool, linkedAt time.Time),
	raw []proto.Session,
	reached bool,
	fresh func(string) bool,
	stoppedHistory func([]proto.Session, map[[2]string]bool) []proto.Session,
	prove func([]proto.Session) ([]proto.Session, RoundProofs),
) (curRaw, agents []proto.Session, proofs RoundProofs, gone map[[2]string]bool, ok bool) {
	gone = taskapp.SupersededAgentsWith(agentCount, agentAt, raw, fresh, nil)
	curRaw = stoppedHistory(taskapp.CurrentTaskAgents(raw, gone), gone)
	agents, proofs = prove(curRaw)
	if g2 := taskapp.SupersededAgentsWith(agentCount, agentAt, WithRows(curRaw, raw), fresh, proofs.CleanFor); len(g2) > len(gone) {
		gone = g2
		curRaw, agents = taskapp.CurrentTaskAgents(curRaw, gone), taskapp.CurrentTaskAgents(agents, gone)
	}
	ok = taskapp.CurrentAgentsReached(reached, agentCount, func(i int) (string, string, bool) {
		m, sid, active, _, _ := agentAt(i)
		return m, sid, active
	}, curRaw, gone, fresh)
	return curRaw, agents, proofs, gone, ok
}

// SelectUninterruptedTurn advances past a live interrupted representative when another settled
// worker has a clean non-earlier turn that can stand for the round (for example when cross-machine
// clock skew makes an older idle interrupted session sort ahead of a newer clean worker). If no
// peer qualifies, the original interrupted representative and its items are returned unchanged.
func SelectUninterruptedTurn(
	agents []proto.Session,
	proofs *RoundProofs,
	last proto.Session,
	items []proto.Item,
	read, skip bool,
	provenStopped map[[2]string]bool,
	proofEpoch func(string) (uint64, time.Time),
	noteProof func(proto.Session, time.Time, uint64, bool, string),
	readItems func(proto.Session) ([]proto.Item, bool),
	endKeyOf func(proto.Session, []proto.Item) string,
) (proto.Session, []proto.Item, bool) {
	if skip || len(agents) <= 1 || !read || !taskapp.TurnEndInterrupted(items) || provenStopped[[2]string{last.MachineID, last.SessionID}] {
		return last, items, read
	}
	origLast, origItems, origRead := last, items, read
	origSub := proofs.IsSubagent(origLast)
	origKey := [2]string{origLast.MachineID, origLast.SessionID}
	seen := map[[2]string]bool{origKey: true}
	gen, conn := proofEpoch(origLast.MachineID)
	endKey := endKeyOf(origLast, origItems)
	noteProof(origLast, conn, gen, true, endKey)
	proofs.Saw(origLast, true, endKey)
	for {
		var remaining []proto.Session
		for _, c := range agents {
			if !seen[[2]string{c.MachineID, c.SessionID}] {
				remaining = append(remaining, c)
			}
		}
		next, ok := SelectRankedSession(remaining, proofs.Rank)
		if !ok {
			return origLast, origItems, origRead
		}
		nextKey := [2]string{next.MachineID, next.SessionID}
		seen[nextKey] = true
		if !origSub && proofs.IsSubagent(next) {
			continue
		}
		nextItems, nextRead := readItems(next)
		if !nextRead {
			continue
		}
		nextEnd := endKeyOf(next, nextItems)
		if taskapp.TurnEndInterrupted(nextItems) {
			if !provenStopped[nextKey] {
				g, c := proofEpoch(next.MachineID)
				noteProof(next, c, g, true, nextEnd)
				proofs.Saw(next, true, nextEnd)
			}
			continue
		}
		if taskapp.TaskTurnAwaitingAnswer(nextItems) || nextEnd == "" && taskapp.RequiresNativeTurnEnd(next) || proofs.EarlierFor(next, nextEnd) {
			continue
		}
		return next, nextItems, true
	}
}

// CollectReplacedAgents collects the earlier active agent records that ReplacedRoundAgents marks
// as no longer responsible once last finishes the round cleanly.
func CollectReplacedAgents[A any](
	agents []A,
	meta func(A) (machine, sid string, active, sub bool, linkedAt time.Time),
	last proto.Session,
	gone map[[2]string]bool,
	interrupted func(string, string) bool,
) []A {
	idxs := taskapp.ReplacedRoundAgents(len(agents), func(i int) (string, string, bool, bool, time.Time) {
		return meta(agents[i])
	}, last, gone, interrupted)
	if len(idxs) == 0 {
		return nil
	}
	out := make([]A, len(idxs))
	for i, idx := range idxs {
		out[i] = agents[idx]
	}
	return out
}

// WatchSuperseded refines supersession for watchTurn using tentative clean-stopped probes so an
// unproved fresh stopped worker on another computer can be inspected even while an older
// predecessor's computer is offline.
func WatchSuperseded(
	agentCount int,
	agentAt func(int) (machine, sid string, active, sub bool, linkedAt time.Time),
	raw, current []proto.Session,
	gone map[[2]string]bool,
	fresh func(string) bool,
	probeClean func(proto.Session) bool,
) ([]proto.Session, map[[2]string]bool) {
	if g2 := taskapp.SupersededAgentsWith(agentCount, agentAt, raw, fresh, probeClean); len(g2) > len(gone) {
		return taskapp.CurrentTaskAgents(current, g2), g2
	}
	return current, gone
}

// WatchProbeAgents refines watchTurn supersession using tentative clean-stopped probes and builds
// the probe rows, allFresh, and limit-waiting flags for the remaining unsuperseded agents.
func WatchProbeAgents(
	agentCount int,
	agentAt func(int) (machine, sid string, active, sub bool, linkedAt time.Time),
	raw, current []proto.Session,
	gone map[[2]string]bool,
	p RoundProofs,
	proofs *ProofCache,
	actNow time.Time,
	fresh func(string) bool,
	epoch func(string) (uint64, time.Time),
	limitWaiting func(proto.Session) bool,
) (agents, probe []proto.Session, outGone map[[2]string]bool, allFresh, waiting bool) {
	agents, outGone = WatchSuperseded(agentCount, agentAt, raw, current, gone, fresh, func(c proto.Session) bool {
		gen, conn := epoch(c.MachineID)
		return p.CleanFor(c) || taskapp.ProvenStoppedRow(c) && !proofs.OpenCached(c, conn, gen, actNow) && !proofs.Aborted(c, conn, gen)
	})
	probe, allFresh = make([]proto.Session, len(agents)), true
	for i, c := range agents {
		probe[i] = c
		f := fresh(c.MachineID)
		allFresh = allFresh && f
		gen, conn := epoch(c.MachineID)
		if f && (c.Status == proto.StatusUnknown ||
			taskapp.ProvenStoppedRow(c) && (!proofs.OpenCached(c, conn, gen, actNow) || p.Releasable(c) && proofs.Aborted(c, conn, gen))) {
			probe[i].Status = proto.StatusIdle
		}
		waiting = waiting || limitWaiting(c)
	}
	return agents, probe, outGone, allFresh, waiting
}

// MissingPendingTurnAgent returns a synthetic read-only session descriptor for an active linked
// agent whose pending turnDone ledger entry is absent from agents.
func MissingPendingTurnAgent(
	eligible bool,
	machine, sid string,
	rev int64,
	at, seen time.Time,
	agents []proto.Session,
	linkCount int,
	linkAt func(int) (m, s string, active, sub bool, linkedAt time.Time),
) (proto.Session, bool) {
	if !eligible {
		return proto.Session{}, false
	}
	for _, c := range agents {
		if c.MachineID == machine && proto.SessionNamesID(c, sid) {
			return proto.Session{}, false
		}
	}
	for i := range linkCount {
		m, s, active, _, linkedAt := linkAt(i)
		if m == machine && s == sid && active && !linkedAt.After(at) {
			return proto.Session{MachineID: machine, SessionID: sid, Rev: rev, UpdatedAt: seen, Status: proto.StatusDone}, true
		}
	}
	return proto.Session{}, false
}
