// Package panes holds which session runs in which terminal pane, and what is known of a Codex in one before its thread
// is. It is a package of its own so that nothing else, the rest of sessionexec included, can reach this state except
// through PaneBook's operations.
//
//persona:layer library
package panes

import (
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// PaneGrants is what the pane book needs of the grants bound to panes. A grant is good for one pane and the session in
// it, so it ends, or moves on, together with the binding.
type PaneGrants interface {
	// Bind gives token to session in pane; waiting: the pane's Codex has no thread yet.
	Bind(token, pane, session string, waiting bool) bool
	// RebindPane moves the pane's grant from oldSession to newSession.
	RebindPane(pane, oldSession, newSession string)
	// RevokePane ends the pane's grants.
	RevokePane(pane string)
}

// attachedFor is how long requests that still name a waiting row reach its thread: a page open on the row follows the
// pane to the thread within seconds.
const attachedFor = time.Hour

// PaneBook is which session runs in which terminal pane, with the waiting rows, starts and claims of the Codex in them,
// and the only writer of it. The operations that end a binding take the grants and end those of the pane in the same
// call. It has no lock of its own: the caller holds the one that guards it (the node's) for the whole call, so nobody
// sees a new binding with an old grant. The zero value is empty.
type PaneBook struct {
	rows     map[string]paneRow  // by pane; an empty row is not kept
	attached map[string]attached // waiting row's id → the thread it became
	claims   map[string]string   // thread → the pane whose start has claimed it but not bound it yet
	starts   map[*Start]struct{} // the Codex starts under way

	agents    map[string]host.Agent // session id → the live agent the last scan committed
	onList    map[string]bool       // parked sessions shown on Claude's agents list
	lastPanes map[string]string     // session id → last pane it was seen in
	aliases   map[string]Alias      // fallback row id → the session its pane turned out to run
}

// Start is one Codex start's hold on the pane it opens. Two starts can be in one pane, and each ends only its own.
type Start struct{ pane string }

// paneRow is what the book has of one pane. Each column ends by its own operation: ending the binding leaves the others
// to the flow that wrote them.
type paneRow struct {
	session string // bound to the pane
	wait    *Wait  // its Codex has no known thread yet
	manual  string // the thread attached to a Codex the user opened, only while that Codex still runs in the pane
}

type attached struct {
	thread string
	at     time.Time
}

func (b *PaneBook) put(pane string, r paneRow) {
	if r == (paneRow{}) {
		delete(b.rows, pane)
		return
	}
	if b.rows == nil {
		b.rows = map[string]paneRow{}
	}
	b.rows[pane] = r
}

func (b *PaneBook) set(pane, session string) {
	r := b.rows[pane]
	r.session = session
	b.put(pane, r)
}

// Session is the session bound to pane, "" for none.
func (b *PaneBook) Session(pane string) string { return b.rows[pane].session }

// PaneOf is the pane bound to session, "" for none. Of several (Relabel) it is first if that is one, else the lowest.
func (b *PaneBook) PaneOf(session, first string) (pane string) {
	for p, r := range b.rows {
		if session != "" && r.session == session && (p == first || pane == "" || pane != first && p < pane) {
			pane = p
		}
	}
	return pane
}

// All goes through the bindings, pane and session. The caller holds the lock until it is done.
func (b *PaneBook) All() iter.Seq2[string, string] {
	return func(yield func(pane, session string) bool) {
		for pane, r := range b.rows {
			if r.session != "" && !yield(pane, r.session) {
				return
			}
		}
	}
}

// Bind records that session runs in pane, as its start or one of its hooks said, and returns the session bound there
// before. The session leaves any other pane. Every hook comes through here: an unchanged binding keeps its grant.
func (b *PaneBook) Bind(grants PaneGrants, pane, session string) (previous string) {
	previous = b.Session(pane)
	if previous != session {
		grants.RevokePane(pane)
	}
	for other, bound := range b.All() {
		if other != pane && bound == session {
			b.Forget(grants, other)
		}
	}
	b.set(pane, session)
	return previous
}

// BindGrant gives token to session if pane is still bound to it. A start without a token has no grant to give.
func (b *PaneBook) BindGrant(grants PaneGrants, token, pane, session string) {
	if r := b.rows[pane]; token != "" && session != "" && r.session == session {
		grants.Bind(token, pane, session, r.wait != nil)
	}
}

// Forget drops whatever pane was bound to. A waiting row, a manual thread or a start of the pane stays.
func (b *PaneBook) Forget(grants PaneGrants, pane string) {
	b.set(pane, "")
	grants.RevokePane(pane)
}

// Evict ends what pane was bound to together with the row that waits there, for the pane itself is gone: a Codex seen
// under its id later is another one. It returns the row it ended, nil for none. A manual thread stays for the next scan,
// which ends it when the pane does not run it, and the mark of a start stays for that start to end.
func (b *PaneBook) Evict(grants PaneGrants, pane string) (ended *Wait) {
	r := b.rows[pane]
	ended = r.wait
	r.session, r.wait = "", nil
	b.put(pane, r)
	grants.RevokePane(pane)
	return ended
}

// ReleaseIf drops the binding of pane if it is still session's; another session's stays, with its grant.
func (b *PaneBook) ReleaseIf(grants PaneGrants, pane, session string) {
	if b.Session(pane) == session {
		b.Forget(grants, pane)
	}
}

// ClearPane ends session, its waiting row too, in a pane whose agent has quit for a fresh one. A session bound there
// since keeps the binding, but no grant given before the agent quit outlives it.
func (b *PaneBook) ClearPane(grants PaneGrants, pane, session string) {
	r := b.rows[pane]
	if r.session == session {
		r.session = ""
	}
	if r.wait != nil && r.wait.id == session {
		r.wait = nil
	}
	b.put(pane, r)
	grants.RevokePane(pane)
}

// RestoreMissing takes the saved bindings of the panes that have none. What a hook or a start said since is newer, so it
// stays, and no grant ends.
func (b *PaneBook) RestoreMissing(saved map[string]string) {
	for pane, session := range saved {
		if b.Session(pane) == "" {
			b.set(pane, session)
		}
	}
}

// Wait is the waiting row of pane, nil for none.
func (b *PaneBook) Wait(pane string) *Wait { return b.rows[pane].wait }

// WaitByID is the waiting row that has id now, nil for none. Compare it with the row in hand to know that one still
// waits.
func (b *PaneBook) WaitByID(id string) *Wait {
	for _, r := range b.rows {
		if r.wait != nil && r.wait.id == id {
			return r.wait
		}
	}
	return nil
}

// Waits are the rows waiting now, in no order.
func (b *PaneBook) Waits() []*Wait {
	var waits []*Wait
	for _, r := range b.rows {
		if r.wait != nil {
			waits = append(waits, r.wait)
		}
	}
	return waits
}

// Counts are how many panes have a waiting row, and how many starts are under way.
func (b *PaneBook) Counts() (waiting, starting int) {
	for _, r := range b.rows {
		if r.wait != nil {
			waiting++
		}
	}
	return waiting, len(b.starts)
}

// AddWait gives w's pane to w, a Codex Persona just started in it, and the start's token to the row; any prior grant on
// the pane ends when the start has no token or the token is not bound, and w's id leaves any other pane. It returns the
// row that waited there before, nil for none.
func (b *PaneBook) AddWait(grants PaneGrants, w *Wait, token string) (previous *Wait) {
	previous = b.Wait(w.pane)
	for other, r := range b.rows {
		if other == w.pane {
			continue
		}
		if r.session == w.id {
			b.Forget(grants, other)
		}
		if r.wait != nil && r.wait.id == w.id {
			cur := b.rows[other]
			cur.wait = nil
			b.put(other, cur)
		}
	}
	b.addWait(w)
	if token == "" || !grants.Bind(token, w.pane, w.id, true) {
		grants.RevokePane(w.pane)
	}
	return previous
}

// AddManualWait gives w's pane to w, a Codex the user opened. The scan that found it saw no session bound to the pane,
// so there is no grant to end.
func (b *PaneBook) AddManualWait(w *Wait) { b.addWait(w) }

func (b *PaneBook) addWait(w *Wait) {
	r := b.rows[w.pane]
	r.session, r.wait = w.id, w
	b.put(w.pane, r)
}

// RestoreWait has w wait again in a pane still bound to its id, after a restart kept only the binding. A row that waits
// there already stays.
func (b *PaneBook) RestoreWait(w *Wait) {
	if r := b.rows[w.pane]; r.session == w.id && r.wait == nil {
		r.wait = w
		b.put(w.pane, r)
	}
}

// DropWait ends w, whose Codex left the pane before it had a thread, with the pane's binding to its id and the grant. It
// returns whether it did: when w does not wait any more nothing changes, for the binding to its id is then another
// row's, made again after a restart or a clear that failed.
func (b *PaneBook) DropWait(grants PaneGrants, w *Wait) bool {
	r := b.rows[w.pane]
	if r.wait != w {
		return false
	}
	r.wait = nil
	b.put(w.pane, r)
	b.ReleaseIf(grants, w.pane, w.id)
	return true
}

// Promote gives w's pane to the thread its Codex turned out to run, and the row's grant with it; requests that name the
// row reach the thread from now on. runsIn is the pane where the last scan saw the thread run, "" for none.
//
// It returns whether it did, and changes nothing unless this very row still waits, its pane is still bound to it, and no
// other pane has the thread. That is the pane it runs in or a start's claim, and for a manual row another manual pane
// too. The bindings do not count, as they do for Claim: one can be a closed tab's, kept for its restore, and would shut
// out the pane that runs the thread now.
func (b *PaneBook) Promote(grants PaneGrants, w *Wait, thread, runsIn string, now time.Time) bool {
	r := b.rows[w.pane]
	if r.wait != w || r.session != w.id || runsIn != "" && runsIn != w.pane || b.claimedElsewhere(w.pane, thread) ||
		w.manual && elsewhere(b.Manuals(), w.pane, thread) {
		return false
	}
	r.session, r.wait = thread, nil
	if w.manual {
		r.manual = thread
	}
	b.put(w.pane, r)
	grants.RebindPane(w.pane, w.id, thread)
	b.MoveWaitingRowToThread(w.id, thread, w.pane)
	for id, a := range b.attached {
		if now.Sub(a.at) > attachedFor {
			delete(b.attached, id)
		}
	}
	if b.attached == nil {
		b.attached = map[string]attached{}
	}
	b.attached[w.id] = attached{thread: thread, at: now}
	return true
}

// Attached is the thread the waiting row id became, "" while it waits and for any other id.
func (b *PaneBook) Attached(id string) string { return b.attached[id].thread }

// Manuals goes through the threads attached to a Codex the user opened, pane and thread. The caller holds the lock until
// it is done, and may DropManual on the way.
func (b *PaneBook) Manuals() iter.Seq2[string, string] {
	return func(yield func(pane, thread string) bool) {
		for pane, r := range b.rows {
			if r.manual != "" && !yield(pane, r.manual) {
				return
			}
		}
	}
}

// DropManual ends the manual thread of a pane that does not run it any more, and its binding if that is still the
// thread's.
func (b *PaneBook) DropManual(grants PaneGrants, pane string) {
	r := b.rows[pane]
	thread := r.manual
	if thread == "" {
		return
	}
	r.manual = ""
	b.put(pane, r)
	b.ReleaseIf(grants, pane, thread)
}

// MarkStarting says that a Codex start is opening pane, so no thread is guessed for it until that start ends.
func (b *PaneBook) MarkStarting(pane string) *Start {
	s := &Start{pane: pane}
	if b.starts == nil {
		b.starts = map[*Start]struct{}{}
	}
	b.starts[s] = struct{}{}
	return s
}

// EndStarting ends s alone: the pane is still being opened while another start of it is under way.
func (b *PaneBook) EndStarting(s *Start) { delete(b.starts, s) }

// Starting says whether a Codex start is opening pane.
func (b *PaneBook) Starting(pane string) bool {
	for s := range b.starts {
		if s.pane == pane {
			return true
		}
	}
	return false
}

// Claim reserves thread for the start in pane until it is bound, and says whether it could: no other pane is bound to
// the thread or has claimed it.
func (b *PaneBook) Claim(pane, thread string) bool {
	if elsewhere(b.All(), pane, thread) || b.claimedElsewhere(pane, thread) {
		return false
	}
	if b.claims == nil {
		b.claims = map[string]string{}
	}
	b.claims[thread] = pane
	return true
}

// Unclaim ends the claim of thread.
func (b *PaneBook) Unclaim(thread string) { delete(b.claims, thread) }

// Claimed says whether a start has claimed thread.
func (b *PaneBook) Claimed(thread string) bool { _, claimed := b.claims[thread]; return claimed }

func (b *PaneBook) claimedElsewhere(pane, thread string) bool {
	owner, claimed := b.claims[thread]
	return claimed && owner != pane
}

// elsewhere says whether another pane than pane has thread.
func elsewhere(threads iter.Seq2[string, string], pane, thread string) bool {
	for other, held := range threads {
		if other != pane && held == thread {
			return true
		}
	}
	return false
}
