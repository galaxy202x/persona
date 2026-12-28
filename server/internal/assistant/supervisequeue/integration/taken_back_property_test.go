package integration_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// What may happen to a task whose agent's turn ended unfinished, one letter each.
const (
	stopOpStart   = 's' // a start is heard late: the list still says working for the turn that ended
	stopOpRest    = 'r' // the agent is seen at rest again, in the same turn
	stopOpPass    = 'p' // time passes: what gathers goes out
	stopOpBusy    = 'b' // the supervisor begins a turn, or ends the one it is in
	stopOpRestart = 'x' // the manager ends and another starts
	stopOpWork    = 'w' // the agent really works again: a new turn
	stopOpDirect  = 'd' // the supervisor sends the agent a directive
	stopOps       = "srpbxwd"
)

// stopModel is what the supervisor must have got of the turn's stop, worked out from what happened alone: it knows
// nothing of the manager's ledger, queue or deduplication history.
type stopModel struct {
	gathers bool      // the stop waits for its message
	due     time.Time // when that message goes out
	queued  bool      // the message waits in the queue of a supervisor that is in a turn
	back    bool      // taken back before anybody got it: owed when the judgment is put back
	got     int       // how many times the supervisor got it
	working bool      // a start was heard, and the agent was not seen at rest since
	fresh   bool      // the agent is in a new turn
	over    bool      // the supervisor dealt with the stop, or new work took its place: it is not told from here on
	busy    bool      // the supervisor is in a turn
}

// now brings the model to the present: a message whose time has come went out, to its supervisor or into its queue.
func (m *stopModel) now() {
	if m.gathers && !time.Now().Before(m.due) {
		m.gathers, m.queued = false, m.busy
		if !m.busy {
			m.got++
		}
	}
}

// heard is the manager hearing the computer's list: a supervisor at rest takes what its queue holds.
func (m *stopModel) heard() {
	if m.now(); m.queued && !m.busy {
		m.queued = false
		m.got++
	}
}

// withdrawn is what waited being taken away before anybody got it.
func (m *stopModel) withdrawn() (waited bool) {
	m.now()
	waited = m.gathers || m.queued
	m.gathers, m.queued = false, false
	return waited
}

// putBack is the judgment put back for a turn the agent is seen at rest in: a stop nobody got is raised again.
func (m *stopModel) putBack() {
	if m.working = false; m.back && !m.over {
		m.back, m.gathers, m.due = false, true, time.Now().Add(stopGather)
	}
}

// playStops lets ops happen to a stop that waits to be told and compares, after each, what the supervisor got with
// what the model says; at the end everything settles, and a stop that is still owed must have arrived.
func playStops(t *testing.T, ops string) (err error) {
	synctest.Test(t, func(t *testing.T) {
		restore := assistant.SetSuperviseTimings(stopGather, stopGather, stopGather)
		defer restore()
		w := newStopWorld(t)
		m := &stopModel{gathers: true, due: time.Now().Add(stopGather)}
		svc := w.begin()
		m.heard()
		defer func() { w.end() }()
		check := func(i int, op rune) error {
			if m.now(); w.stops() != m.got {
				return fmt.Errorf("after %q of %q (step %d): the supervisor got the stop %d times, want %d (model %+v, ledger %+v)", op, ops, i, w.stops(), m.got, *m, w.noted())
			}
			return nil
		}
		restart := func() {
			if m.working && !m.fresh {
				w.listed(proto.StatusIdle, 3) // the next manager finds the agent at rest
			}
			w.end()
			if m.working && !m.fresh {
				m.putBack()
			}
			svc = w.begin()
			m.heard()
		}
		play := func(op rune) {
			cost := map[rune]time.Duration{stopOpRest: 2 * stopStep, stopOpPass: stopPass}[op]
			if cost == 0 {
				cost = stopStep
			}
			if op != stopOpRestart && time.Since(w.born)+cost > stopLife {
				restart() // no manager lives past its first upkeep (stopLife)
			}
			switch op {
			case stopOpStart:
				if m.fresh {
					return
				}
				m.back = m.withdrawn() && !m.over || m.back
				m.working = true
				w.started(svc)
				m.heard()
			case stopOpRest:
				if !m.working || m.fresh {
					return
				}
				m.now()
				m.putBack()
				w.listed(proto.StatusIdle, 3)
				svc.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
				for range 2 {
					m.heard()
					w.lists(svc, 1)
				}
			case stopOpPass:
				w.spend(stopPass - stopStep)
				m.heard()
				w.lists(svc, 1)
			case stopOpBusy:
				m.now()
				m.busy = !m.busy
				w.busy(m.busy)
				m.heard()
				w.lists(svc, 1)
			case stopOpRestart:
				restart()
			case stopOpWork:
				if m.fresh {
					return
				}
				m.withdrawn()
				m.back, m.over, m.fresh, m.working = false, true, true, true
				w.hub.mu.Lock()
				w.hub.transcript[stopAgent] = append(w.hub.transcript[stopAgent], stopTurn("turn-2", "", time.Now().UTC(), time.Now().UTC())...)
				w.hub.mu.Unlock()
				w.listed(proto.StatusWorking, 5)
				svc.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: stopAgent})
				m.heard()
				w.lists(svc, 1)
			case stopOpDirect:
				if m.over {
					return
				}
				m.withdrawn()
				m.back, m.over = false, true
				w.directs(svc)
				m.heard()
				w.lists(svc, 1)
			}
		}
		for i, op := range ops {
			if play(op); err == nil {
				err = check(i, op)
			}
			if err != nil {
				return
			}
		}
		for i, op := range "rbppxp" { // everything settles: the agent at rest, the supervisor free, time, another manager
			if op == stopOpBusy && !m.busy {
				continue
			}
			if play(op); err == nil {
				err = check(len(ops)+i, op)
			}
			if err != nil {
				return
			}
		}
		if m.got > 1 || m.got == 0 && !m.over {
			err = fmt.Errorf("the model of %q is wrong: it has the stop told %d times (%+v)", ops, m.got, *m)
		}
	})
	return err
}

// Sequences in which the stop was once lost or told twice, and the ones the issue names (#42491).
func TestAStopIsToldOnceWhateverHappensToItKnownSequences(t *testing.T) {
	for _, ops := range []string{
		"",        // nothing happens: told
		"sr",      // taken back while it gathers, the judgment put back
		"bpsbr",   // taken back in the queue of a busy supervisor
		"bpsrb",   // the supervisor still busy when the judgment is put back
		"psr",     // the supervisor got it: a late start does not bring it again
		"pxsr",    // nor one the next manager hears
		"bpbxsr",  // nor after it went through the queue
		"srsr",    // taken back twice
		"ssr",     // two late starts before the agent is seen at rest (found by the property below)
		"srsx",    // taken back a second time, then the manager ends (found by the property below)
		"sxp",     // the manager that heard the start ends before the agent is seen at rest
		"sxsr",    // and a late start is heard by the next one
		"bpxsbr",  // queued, a restart, then taken back
		"sw",      // real new work after it was taken back
		"swxp",    // and a restart
		"w",       // real new work while it gathers
		"d",       // the supervisor's directive while it gathers
		"sdr",     // a directive after it was taken back
		"srdsr",   // a directive while it gathers again
		"bpdbsr",  // a directive while it is queued
		"pdsr",    // a directive after it was told
		"sbrpsbr", // put back into a busy supervisor's queue, taken back from there
	} {
		t.Run(strings.ReplaceAll(ops, "", " "), func(t *testing.T) {
			if err := playStops(t, ops); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Whatever happens to a stop that waits to be told (late starts, the agent at rest again, time, a busy supervisor,
// restarts, real new work, a supervisor's directive), its supervisor gets it at most once, and gets it unless the
// supervisor dealt with it or new work took its place.
func TestAStopIsToldOnceWhateverHappensToIt(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ops := rapid.StringOfN(rapid.RuneFrom([]rune(stopOps)), 1, 10, -1).Draw(rt, "ops")
		if err := playStops(t, ops); err != nil {
			rt.Fatal(err)
		}
	})
}
