package node

import (
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- staying on the fallback that answered (#3788) ----
//
// A refusal sticks to a conversation: the refused turn stays in its transcript, so a resend carries it again (on one
// install 43 of 67 refused turns came in runs, #3204). The main conversation and a scheduled task's ask for the
// configured model with every message (the manager's sendModel), so a fallback that answered would last one turn: the
// next message restarts the process on the refused model, is refused, retried, and moved back again, each restart
// writing the whole prompt cache anew. After a model switch answered, the conversation stays on it for a while, and a
// refusal soon after skips the same-model retry.
//
// The timing/identity decision itself is the node-free assistantrecovery.ClassifyHold core, now sunk into
// internal/node/assistant behind the HoldDeps port; this file keeps the assistantFallback record (it carries the
// richer modelExecution), the map/lock and the thin node adapters.

const (
	// assistantFallbackHold: how long messages asking for the model a recovery moved away from stay on its fallback.
	// A compaction ends it sooner (the refused turns are summarized away), and so does any other model picked.
	assistantFallbackHold = assistantrecovery.HoldDuration
	// assistantRefusalSticky: a conversation refused again this soon after its last fallback answered skips the
	// same-model retry and goes on to the next model at once.
	assistantRefusalSticky = assistantrecovery.RefusalSticky
)

// assistantFallback is a conversation's last model switch that answered: on launcher, away from what it was asked
// to run (from) to the model that answered (to), at at; until ends the hold (zero once over).
type assistantFallback struct {
	launcher string
	from, to modelExecution
	at       time.Time
	until    time.Time
}

// w12FallbackDeps adapts the node's fallback maps and session state to the
// assistant subpackage's HoldDeps port.
type w12FallbackDeps struct{ n *Node }

func (d w12FallbackDeps) Lock()   { d.n.mu.Lock() }
func (d w12FallbackDeps) Unlock() { d.n.mu.Unlock() }

func (d w12FallbackDeps) Hold(id string) (nodeassistant.HoldRecord, bool) {
	f := d.n.fallbacks[id]
	if f == nil {
		return nodeassistant.HoldRecord{}, false
	}
	return nodeassistant.NewHoldRecord(f.launcher, f.from.Execution, f.to.Execution, f.at, f.until), true
}

func (d w12FallbackDeps) PutHold(id string, rec nodeassistant.HoldRecord) {
	if f := d.n.fallbacks[id]; f != nil {
		// Commit only moves the existing record's deadline; keep the rich
		// modelExecution values and the test-visible pointer intact.
		f.until = rec.Until()
		return
	}
	d.n.fallbacks[id] = &assistantFallback{
		launcher: rec.Launcher(),
		from:     modelExecution{Execution: rec.From()},
		to:       modelExecution{Execution: rec.To()},
		at:       rec.At(),
		until:    rec.Until(),
	}
}

func (d w12FallbackDeps) DeleteHold(id string) { delete(d.n.fallbacks, id) }

func (d w12FallbackDeps) RecoveryMark(id string) *proto.ModelRecovery { return d.n.recoveryMarks[id] }

func (d w12FallbackDeps) ColdState(id string) (launcher, model, effort, fingerprint string, marker *proto.ModelRecovery, ok bool) {
	if d.n.state == nil {
		return "", "", "", "", nil, false
	}
	s, ok := d.n.state.get(id)
	return s.Launcher, s.Model, s.ModelEffort, s.ModelFingerprint, s.ModelRecovery, ok
}

func (d w12FallbackDeps) ClearModelRecovery(id string) { d.n.clearModelRecovery(id) }
func (d w12FallbackDeps) Unavailable() map[string]time.Time {
	return d.n.unavailable
}
func (d w12FallbackDeps) OneMillionSuffix() string { return oneMillionSuffix }

// sameModelChoice: two requests for the same model, whatever the message around them.
func sameModelChoice(a, b modelExecution) bool {
	return nodeassistant.SameChoice(a.Execution, b.Execution)
}

// holdFallback starts conversation id's hold on to, after a recovery's switch away from from answered there. n.mu is
// held.
func (n *Node) holdFallback(id, launcher string, from, to modelExecution) {
	if n.fallbacks == nil {
		n.fallbacks = map[string]*assistantFallback{}
	}
	now := time.Now()
	n.fallbacks[id] = &assistantFallback{launcher: launcher, from: from, to: to, at: now, until: now.Add(assistantFallbackHold)}
}

// heldFallback is the execution conversation id's message runs on: its fallback while the hold lasts and the message
// asks for the model the switch moved away from, else what it asks for. Another model asked for ends the hold.
func (n *Node) heldFallback(id, launcher string, asked modelExecution) modelExecution {
	execution, _ := n.heldFallbackWithExpiry(id, launcher, asked)
	return execution
}

// heldFallbackWithExpiry also reports whether an existing hold for this exact request expired naturally. A missing
// hold after a restart is not expiry, and another model choice is not expiry either. Classification leaves the old
// chain untouched for a new choice; commitModelChoice ends it only once that choice's input is delivered.
func (n *Node) heldFallbackWithExpiry(id, launcher string, asked modelExecution) (modelExecution, bool) {
	var heldTo modelExecution
	exec, expired, heldRecord := nodeassistant.HeldExecution(w12FallbackDeps{n}, id, launcher, asked.Execution, func() {
		if f := n.fallbacks[id]; f != nil {
			heldTo = f.to
		}
	})
	if heldRecord {
		heldTo.Execution = exec
		return heldTo, expired
	}
	asked.Execution = exec
	return asked, expired
}

// commitModelChoice ends the old recovery chain after the new choice's input was actually delivered. A rejected
// preflight or an active process that retains its old execution never reaches this commit.
func (n *Node) commitModelChoice(id string, execution modelExecution) {
	nodeassistant.CommitChoice(w12FallbackDeps{n}, id, execution.Execution)
}

// recentFallback: conversation id's last fallback answered within assistantRefusalSticky, and what the conversation
// was asked to run before it (the model a hold keeps it away from). n.mu is held.
func (n *Node) recentFallback(id string) (from modelExecution, launcher string, ok bool) {
	f := n.fallbacks[id]
	if f == nil || time.Since(f.at) >= assistantRefusalSticky {
		return modelExecution{}, "", false
	}
	return f.from, f.launcher, true
}

// noteUnavailable records that launcher's model is unavailable, so later chains skip it. n.mu is held.
func (n *Node) noteUnavailable(launcher, model string) {
	if model == "" {
		return
	}
	if n.unavailable == nil {
		n.unavailable = map[string]time.Time{}
	}
	n.unavailable[launcher+"\x00"+model] = time.Now().Add(assistantrecovery.UnavailableDuration)
}

// isModelUnavailable reports whether model was recently found unavailable on launcher and has not expired.
func (n *Node) isModelUnavailable(launcher, model string) bool {
	return nodeassistant.IsUnavailable(w12FallbackDeps{n}, launcher, model)
}

// markUnavailableUsed marks every model of launcher found unavailable, and not expired, as used by chain r. n.mu is
// held.
func (n *Node) markUnavailableUsed(launcher string, used map[string]bool) {
	nodeassistant.MarkUnavailableUsed(w12FallbackDeps{n}, launcher, used)
}

// forgetFallback ends conversation id's hold and its sticky window: it compacted, so the refused turns are gone.
func (n *Node) forgetFallback(id string) {
	n.mu.Lock()
	delete(n.fallbacks, id)
	n.mu.Unlock()
}
