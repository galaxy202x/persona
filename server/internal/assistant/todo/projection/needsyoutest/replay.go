package needsyoutest

import (
	"encoding/json"
	"slices"
	"testing"
)

type pendingRead struct {
	generation int
	payload    map[string]string
}

// Replay is a scenario after some of its events: what the server holds, and the client's view of it.
type Replay struct {
	Reqs      map[string]*Request
	Order     []string
	Rollup    string
	gen       int
	applied   int
	client    map[string]string
	pending   []pendingRead
	snapshots map[int]map[string]string
	fenced    map[string]bool
}

func newReplay(c Case) *Replay {
	r := &Replay{
		Reqs:      map[string]*Request{},
		Rollup:    c.Initial.Rollup,
		gen:       c.Initial.Generation,
		applied:   c.Initial.AppliedGeneration,
		client:    map[string]string{},
		snapshots: map[int]map[string]string{},
		fenced:    map[string]bool{},
	}
	for _, req := range c.Initial.Requests {
		cp := req
		r.Reqs[req.ID] = &cp
		r.Order = append(r.Order, req.ID)
		r.client[req.ID] = c.Initial.ClientView[req.ID]
		r.fenced[req.ID] = c.Initial.Fenced[req.ID]
	}
	r.snapshots[r.gen] = r.phases()
	for _, gen := range c.Initial.PendingReads {
		r.pending = append(r.pending, pendingRead{generation: gen, payload: r.phases()})
	}
	return r
}

func (r *Replay) phases() map[string]string {
	out := map[string]string{}
	for id, req := range r.Reqs {
		out[id] = req.Phase
	}
	return out
}

func (r *Replay) bump() {
	r.gen++
	r.snapshots[r.gen] = r.phases()
}

func (r *Replay) converged() bool {
	if r.applied != r.gen || len(r.pending) > 0 {
		return false
	}
	for id, req := range r.Reqs {
		if r.client[id] != req.Phase {
			return false
		}
	}
	return true
}

var actionTargets = map[string]string{
	"answer":             "resolved",
	"dismiss":            "dismissed",
	"later":              "deferred",
	"supervisor_handoff": "supervisor_held",
	"supersede":          "superseded",
	"escalate":           "active",
	"release_briefing":   "active",
}

func (r *Replay) apply(t *testing.T, ev Event) {
	t.Helper()
	switch ev.Type {
	case "server_update":
		req := r.Reqs[ev.Request]
		if req == nil {
			t.Fatalf("server_update names unknown request %q", ev.Request)
		}
		var str string
		var b bool
		switch ev.Field {
		case "phase", "visibility", "slot":
			if err := json.Unmarshal(ev.Value, &str); err != nil {
				t.Fatal(err)
			}
		case "cardless", "bot_home", "quiet_task", "server_known":
			if err := json.Unmarshal(ev.Value, &b); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatalf("server_update unknown field %q", ev.Field)
		}
		switch ev.Field {
		case "phase":
			req.Phase = str
		case "visibility":
			req.Visibility = str
		case "slot":
			req.Slot = str
		case "cardless":
			req.Cardless = b
		case "bot_home":
			req.BotHome = b
		case "quiet_task":
			req.QuietTask = b
		case "server_known":
			req.ServerKnown = b
		}
		r.bump()
	case "local_action":
		req := r.Reqs[ev.Request]
		if req == nil {
			t.Fatalf("local_action names unknown request %q", ev.Request)
		}
		target, ok := actionTargets[ev.Action]
		if !ok {
			t.Fatalf("unknown local action %q", ev.Action)
		}
		req.Phase = target
		r.client[ev.Request] = target
		r.fenced[ev.Request] = target != "active"
		r.bump()
		r.applied = r.gen
	case "rollup_action":
		switch ev.Action {
		case "attach":
			r.Rollup = "parent_waiting"
			r.bump()
		case "park_parent":
			r.Rollup = "parent_parked"
			r.Reqs["r1"].Phase = "parked"
			r.client["r1"] = "parked"
			r.bump()
			r.applied = r.gen
		case "escalate_parent":
			r.Rollup = "parent_waiting"
			r.Reqs["r1"].Phase = "active"
			r.client["r1"] = "active"
			r.fenced["r1"] = false
			r.bump()
			r.applied = r.gen
		case "detach":
			r.Rollup = "none"
			r.bump()
		default:
			t.Fatalf("unknown rollup action %q", ev.Action)
		}
	case "start_read":
		r.pending = append(r.pending, pendingRead{generation: r.gen, payload: r.phases()})
	case "deliver_snapshot":
		idx := -1
		for i, p := range r.pending {
			if p.generation == ev.Generation {
				idx = i
				break
			}
		}
		if idx < 0 {
			t.Fatalf("deliver_snapshot generation %d is not in flight", ev.Generation)
		}
		read := r.pending[idx]
		r.pending = slices.Delete(r.pending, idx, idx+1)
		if ev.Generation >= r.applied {
			for id, phase := range read.payload {
				r.client[id] = phase
			}
			r.applied = ev.Generation
		}
	case "push_snapshot":
		snap, ok := r.snapshots[ev.Generation]
		if !ok {
			t.Fatalf("push_snapshot generation %d was never produced", ev.Generation)
		}
		if ev.Generation >= r.applied {
			for id, phase := range snap {
				r.client[id] = phase
			}
			r.applied = ev.Generation
		}
	default:
		t.Fatalf("unknown event type %q", ev.Type)
	}
}

func replayAt(t *testing.T, c Case, upto int) *Replay {
	t.Helper()
	r := newReplay(c)
	for i := 0; i <= upto && i < len(c.Events); i++ {
		r.apply(t, c.Events[i])
	}
	return r
}

// Kind is what a request is seeded as.
type Kind int

const (
	KindTodo Kind = iota
	KindPipeline
	KindBadgeMuted
	KindBadgeHeld
)

// Classify says what req of case c is seeded as.
func Classify(c Case, req *Request) Kind {
	switch {
	case req.Phase == "briefing_held":
		return KindBadgeHeld
	case req.Visibility == "muted":
		return KindBadgeMuted
	case req.Cardless || req.Slot == "dock":
		return KindPipeline
	default:
		return KindTodo
	}
}

// SeedsAskOnActive says whether an active request is modeled as an open owner ask. The server-state scenarios
// model r1 as a failed start, supervised interruption, archived run or bot Home Chat instead; r2 stays an active
// owner ask in every case.
func (c Case) SeedsAskOnActive(id string) bool {
	if id != "r1" {
		return true
	}
	switch c.Name {
	case "supervised_failed_start_suppressed", "supervised_interruption_handoff_suppressed",
		"unsupervised_failed_start_counted", "superseded_replacement_suppressed",
		"archived_suppressed_not_listed", "bot_home_listed_and_counted":
		return false
	}
	return true
}
