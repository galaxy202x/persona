package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// U8 rapid property tests over the real to-do projection (View, Views, VisitRows, Counts). Randomized task sets
// cover owner asks, quiet tasks, Can wait decisions (the pinned server count drift), supervised and unsupervised
// failed starts and interruptions, superseded/dismissed/deferred/resolved rows, and parent-child part_of graphs
// (waiting parents and canonical parked parents). The properties assert conservation, no double counting,
// suppressed-zero (with the can_wait drift explicit), and parent-child once.

type u8RapidKind int

const (
	u8RapidActiveAsk u8RapidKind = iota
	u8RapidQuietAsk
	u8RapidCanWait
	u8RapidSupervisedFailedStart
	u8RapidUnsupervisedFailedStart
	u8RapidSupervisedInterrupted
	u8RapidSuperseded
	u8RapidDismissed
	u8RapidDeferred
	u8RapidResolved
	u8RapidParked
	u8RapidHeldCard
)

var u8RapidKinds = []u8RapidKind{
	u8RapidActiveAsk, u8RapidQuietAsk, u8RapidCanWait, u8RapidSupervisedFailedStart,
	u8RapidUnsupervisedFailedStart, u8RapidSupervisedInterrupted, u8RapidSuperseded,
	u8RapidDismissed, u8RapidDeferred, u8RapidResolved, u8RapidParked, u8RapidHeldCard,
}

// u8RapidKindName is the branch label for one generated task kind.
func u8RapidKindName(kind u8RapidKind) string {
	switch kind {
	case u8RapidActiveAsk:
		return "active_ask"
	case u8RapidQuietAsk:
		return "quiet_ask"
	case u8RapidCanWait:
		return "can_wait"
	case u8RapidSupervisedFailedStart:
		return "supervised_failed_start"
	case u8RapidUnsupervisedFailedStart:
		return "unsupervised_failed_start"
	case u8RapidSupervisedInterrupted:
		return "supervised_interrupted"
	case u8RapidSuperseded:
		return "superseded"
	case u8RapidDismissed:
		return "dismissed"
	case u8RapidDeferred:
		return "deferred"
	case u8RapidResolved:
		return "resolved"
	case u8RapidParked:
		return "parked"
	case u8RapidHeldCard:
		return "held_card"
	}
	return "unknown"
}

// u8RapidRequireBranchHits fails closed when a rapid generator collapsed and never reached a required branch. Only
// -short returns early so repeated short runs stay stable; no witness is injected outside rapid.Check.
func u8RapidRequireBranchHits(t *testing.T, genHits map[string]int, required []string) {
	t.Helper()
	if testing.Short() {
		return
	}
	for _, branch := range required {
		if genHits[branch] == 0 {
			t.Fatalf("rapid generator never hit branch %q (hits=%v)", branch, genHits)
		}
	}
}

type u8RapidTask struct {
	id            string
	kind          u8RapidKind
	partOf        string
	canonical     bool // canonical parked parent
	parentIs      bool // has an attached child
	childAsk      bool // the child has an active owner ask
	heldEscalated bool // held card escalated to the owner instead of staying held
}

func u8RapidFacts(task u8RapidTask, now time.Time) Facts {
	recent := now.Add(-5 * time.Minute)
	f := Facts{ID: task.id, Title: task.id, CreatedAt: recent, UpdatedAt: recent, PartOf: task.partOf}
	if task.kind == u8RapidQuietAsk {
		f.Quiet = true
	}
	ask := func(forBriefing bool) *Ask {
		return &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: recent, Question: "Choose", ForBriefing: forBriefing}
	}
	sup := func(state string) *Supervision {
		sv := &Supervision{Supervisor: "conv_main", State: state, UpdatedAt: recent}
		if state == reviewNeedsUser {
			sv.Reviews = []Review{{At: recent, Verdict: reviewNeedsUser, Reason: "Pick"}}
		}
		return sv
	}
	switch task.kind {
	case u8RapidActiveAsk:
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = ask(false)
	case u8RapidQuietAsk:
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = ask(false)
	case u8RapidCanWait:
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = ask(true)
	case u8RapidSupervisedFailedStart:
		f.Supervision = sup("")
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
	case u8RapidUnsupervisedFailedStart:
		f.Origin = "conv_main"
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
	case u8RapidSupervisedInterrupted:
		f.Supervision = sup("")
		f.Agents = []Agent{{MachineID: "mac", SessionID: "s-" + task.id, LinkedAt: &recent}}
		f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-" + task.id, Title: task.id, State: proto.StateIdle,
			StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503", TurnErrorKind: proto.TurnErrorTransient}}
	case u8RapidSuperseded:
		f.Origin = "conv_main"
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
		f.Superseded = true
		f.SupersededBy = "replacement"
	case u8RapidDismissed:
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = ask(false)
		f.DecisionReview = &DecisionReview{ReviewAt: recent, DismissalID: "dismiss-1"}
	case u8RapidDeferred:
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = ask(false)
		f.DecisionLaterUntil = now.Add(2 * time.Hour)
	case u8RapidResolved:
		f.Supervision = sup("")
	case u8RapidParked:
		f.Supervision = &Supervision{
			Supervisor: "conv_main", State: reviewParked, UpdatedAt: recent,
			Parked:  &Parked{Reason: "Waiting", Until: now.Add(2 * time.Hour), WaitingOn: parkExternalEvent},
			Reviews: []Review{{At: recent, Verdict: reviewParked, Reason: "Waiting"}},
		}
		if task.canonical {
			f.Canonical = &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}
		}
	case u8RapidHeldCard:
		sid := "s-" + task.id
		f.Supervision = sup("")
		f.Agents = []Agent{{MachineID: "mac", SessionID: sid, Title: task.id, LinkedAt: &recent}}
		f.Sessions = []proto.Session{{MachineID: "mac", SessionID: sid, Title: task.id, Status: proto.StatusBlocked,
			State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1}}
		f.Interactions = []proto.Interaction{{ID: "ix-" + task.id, MachineID: "mac", SessionID: sid, Kind: proto.IxPermission,
			ToolName: "Bash", Delegating: !task.heldEscalated, CreatedAt: recent}}
	}
	if task.parentIs {
		// A parent's own facts carry no ask; its waiting child's ask is attached by relate.
		if task.kind != u8RapidParked {
			f.Ask = ask(false)
			f.Supervision = sup(reviewNeedsUser)
		}
	}
	return f
}

func TestU8RapidProjectionConservationAndNoDoubleCount(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		n := rapid.IntRange(1, 8).Draw(t, "tasks")
		tasks := make([]u8RapidTask, 0, n)
		for i := range n {
			kind := u8RapidKinds[rapid.IntRange(0, len(u8RapidKinds)-1).Draw(t, "kind")]
			genHits["kind:"+u8RapidKindName(kind)]++
			task := u8RapidTask{id: "t" + string(rune('a'+i)), kind: kind}
			if kind == u8RapidHeldCard {
				task.heldEscalated = rapid.Bool().Draw(t, "heldEscalated")
				if task.heldEscalated {
					genHits["held_card:escalated"]++
				} else {
					genHits["held_card:held"]++
				}
			}
			tasks = append(tasks, task)
		}
		// Optionally attach one child to a waiting or parked parent (acyclic: the child is later in the list). The
		// parent-child variant is drawn explicitly so waiting, canonical parked and legacy parked parents are all
		// reachable from the generator.
		childOf := -1
		if n >= 2 && rapid.Bool().Draw(t, "attachChild") {
			parentIdx := rapid.IntRange(0, n-2).Draw(t, "parentIdx")
			parent := &tasks[parentIdx]
			switch rapid.SampledFrom([]string{"waiting", "parked_canonical", "parked_legacy"}).Draw(t, "rollup") {
			case "waiting":
				parent.kind = u8RapidActiveAsk
				parent.canonical = false
				genHits["rollup:waiting_parent"]++
			case "parked_canonical":
				parent.kind = u8RapidParked
				parent.canonical = true
				genHits["rollup:parked_canonical"]++
			default:
				parent.kind = u8RapidParked
				parent.canonical = false
				genHits["rollup:parked_legacy"]++
			}
			parent.parentIs = true
			parent.childAsk = rapid.Bool().Draw(t, "childAsk")
			if parent.childAsk {
				genHits["child:ask"]++
			} else {
				genHits["child:no_ask"]++
			}
			childIdx := rapid.IntRange(parentIdx+1, n-1).Draw(t, "childIdx")
			child := &tasks[childIdx]
			child.partOf = parent.id
			if parent.childAsk {
				child.kind = u8RapidActiveAsk
			} else {
				child.kind = u8RapidResolved
			}
			childOf = childIdx
		} else {
			genHits["rollup:none"]++
		}
		list := make([]Facts, len(tasks))
		for i := range tasks {
			list[i] = u8RapidFacts(tasks[i], now)
		}
		views := Views(list, now)
		carried := carried(list, views)
		counts := Counts(list, views)
		visited := make([]assistantwire.TodoSummary, len(list))
		VisitRows(list, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, _ string, _ assistantwire.TodoBlockerID) {
			visited[i] = v
		})
		for i := range list {
			if visited[i].Phase != views[i].Phase || visited[i].Section != views[i].Section || visited[i].Reason != views[i].Reason {
				t.Fatalf("row %s: VisitRows %s/%s/%s != Views %s/%s/%s", list[i].ID,
					visited[i].Phase, visited[i].Section, visited[i].Reason, views[i].Phase, views[i].Section, views[i].Reason)
			}
		}
		// Oracle: a row counts iff it is in Needs you, not quiet, and not carried by an open parent.
		counted := make([]bool, len(list))
		total, listedNeedsYou := 0, 0
		for i := range list {
			if views[i].Section == assistantwire.TodoListSectionNeedsYou && !carried[i] {
				listedNeedsYou++
			}
			counted[i] = views[i].Section == assistantwire.TodoListSectionNeedsYou && !list[i].Quiet && !carried[i]
			if counted[i] {
				total++
			}
		}
		if counts.NeedsYou != total {
			t.Fatalf("Counts.NeedsYou = %d, oracle = %d (views=%v)", counts.NeedsYou, total, u8RapidViews(views))
		}
		if counts.Sections.Of(assistantwire.TodoListSectionNeedsYou) != listedNeedsYou {
			t.Fatalf("Sections.NeedsYou = %d, oracle = %d (listed rows, quiet included)", counts.Sections.Of(assistantwire.TodoListSectionNeedsYou), listedNeedsYou)
		}
		// No double counting: at most one count per row.
		if total > len(list) {
			t.Fatalf("counted %d rows out of %d", total, len(list))
		}
		// Quiet tasks: listed in Needs you, never counted.
		// Can wait drift: the server counts Can wait decisions (pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT).
		canWaitRows, canWaitCounted := 0, 0
		for i := range list {
			if views[i].Reason == assistantwire.TodoReasonCanWait && views[i].Section == assistantwire.TodoListSectionNeedsYou {
				canWaitRows++
				genHits["can_wait:row"]++
				if counted[i] {
					canWaitCounted++
					genHits["can_wait:counted"]++
				}
			}
			if list[i].Quiet {
				if views[i].Section == assistantwire.TodoListSectionNeedsYou {
					genHits["quiet:listed"]++
				}
				if counted[i] {
					t.Fatalf("quiet row %s was counted", list[i].ID)
				}
				if views[i].Section == assistantwire.TodoListSectionNeedsYou && carried[i] {
					t.Fatalf("quiet row %s is both listed and carried", list[i].ID)
				}
			}
			// Suppressed-zero: supervised failed starts, supervised interruptions, superseded, dismissed, deferred and
			// resolved rows count nowhere unless they are a parent lifted by a carried waiting child.
			kind := tasks[i].kind
			liftedParent := tasks[i].parentIs && tasks[i].childAsk && !tasks[i].canonical
			switch kind {
			case u8RapidSupervisedFailedStart, u8RapidSupervisedInterrupted, u8RapidSuperseded,
				u8RapidDismissed, u8RapidDeferred, u8RapidResolved:
				if !liftedParent && (counted[i] || views[i].Section == assistantwire.TodoListSectionNeedsYou) {
					t.Fatalf("suppressed row %s (kind %d) counts or lists in needs_you: view=%s/%s counted=%v", list[i].ID, kind, views[i].Section, views[i].Reason, counted[i])
				}
			}
			// Held cards: a card delegated to the supervisor stays working/persona_working and uncounted; the
			// escalated variant (Delegating=false) surfaces in Needs you and counts once.
			if kind == u8RapidHeldCard {
				if tasks[i].heldEscalated {
					if !counted[i] || views[i].Section != assistantwire.TodoListSectionNeedsYou {
						t.Fatalf("escalated held card %s: view=%s/%s counted=%v, want needs_you counted", list[i].ID, views[i].Section, views[i].Reason, counted[i])
					}
				} else if counted[i] || views[i].Section == assistantwire.TodoListSectionNeedsYou ||
					views[i].Section != assistantwire.TodoListSectionWorking || views[i].Reason != assistantwire.TodoReasonPersonaWorking {
					t.Fatalf("held card %s: view=%s/%s counted=%v, want working/persona_working uncounted", list[i].ID, views[i].Section, views[i].Reason, counted[i])
				}
			}
			// Conservation for active owner requests: an active non-quiet ask is counted unless carried by a counted parent.
			if kind == u8RapidActiveAsk && !list[i].Quiet {
				if !counted[i] {
					// It must be a carried child of a counted parent.
					if !carried[i] {
						t.Fatalf("active ask %s is neither counted nor carried (conservation)", list[i].ID)
					}
					parentCounted := false
					for j := range list {
						if list[j].ID == list[i].PartOf {
							parentCounted = counted[j]
						}
					}
					if !parentCounted {
						t.Fatalf("carried child %s has no counted parent (conservation)", list[i].ID)
					}
				}
			}
			// Suppressed phases with an active ask (dismissed, deferred) never count even when not lifted.
			if (kind == u8RapidDismissed || kind == u8RapidDeferred) && counted[i] {
				t.Fatalf("dismissed/deferred row %s was counted", list[i].ID)
			}
		}
		// Can wait decisions that are neither quiet nor carried are counted today (the pinned drift).
		expectedCanWaitCounted := 0
		for i := range list {
			if views[i].Reason == assistantwire.TodoReasonCanWait && views[i].Section == assistantwire.TodoListSectionNeedsYou && !list[i].Quiet && !carried[i] {
				expectedCanWaitCounted++
			}
		}
		if canWaitCounted != expectedCanWaitCounted || canWaitRows < expectedCanWaitCounted {
			t.Fatalf("can_wait rows=%d counted=%d, want %d counted (pinned drift)", canWaitRows, canWaitCounted, expectedCanWaitCounted)
		}
		// Parent-child once: for every attached pair whose child has an active ask, the pair counts exactly once.
		if childOf >= 0 {
			parentIdx := -1
			for i := range list {
				if list[i].ID == tasks[childOf].partOf {
					parentIdx = i
				}
			}
			if parentIdx >= 0 && tasks[childOf].kind == u8RapidActiveAsk {
				pair := 0
				if counted[parentIdx] {
					pair++
				}
				if counted[childOf] {
					pair++
				}
				if pair > 1 {
					t.Fatalf("parent %s and child %s counted %d times (parent-child once)", list[parentIdx].ID, list[childOf].ID, pair)
				}
				if tasks[parentIdx].childAsk {
					if pair != 1 {
						t.Fatalf("waiting pair %s/%s counted %d times, want 1 (canonical=%v)", list[parentIdx].ID, list[childOf].ID, pair, tasks[parentIdx].canonical)
					}
					if tasks[parentIdx].canonical {
						if carried[childOf] || counted[parentIdx] || !counted[childOf] {
							t.Fatalf("canonical parked parent %s: carried=%v parentCounted=%v childCounted=%v, want child only",
								list[parentIdx].ID, carried[childOf], counted[parentIdx], counted[childOf])
						}
					} else if !carried[childOf] || !counted[parentIdx] || counted[childOf] {
						t.Fatalf("waiting parent %s: carried=%v parentCounted=%v childCounted=%v, want parent carries child",
							list[parentIdx].ID, carried[childOf], counted[parentIdx], counted[childOf])
					}
				}
			}
		}
	})
	u8RapidRequireBranchHits(t, genHits, []string{
		"kind:active_ask", "kind:quiet_ask", "kind:can_wait", "kind:supervised_failed_start",
		"kind:unsupervised_failed_start", "kind:supervised_interrupted", "kind:superseded",
		"kind:dismissed", "kind:deferred", "kind:resolved", "kind:parked", "kind:held_card",
		"rollup:none", "rollup:waiting_parent", "rollup:parked_canonical", "rollup:parked_legacy",
		"child:ask", "child:no_ask",
		"held_card:held", "held_card:escalated",
		"can_wait:row", "can_wait:counted",
		"quiet:listed",
	})
}

func u8RapidViews(views []assistantwire.TodoSummary) []string {
	out := make([]string, len(views))
	for i, v := range views {
		out[i] = string(v.Section) + "/" + string(v.Reason)
	}
	return out
}

// TestU8RapidProjectionViewIsPureAndStepRollup pins View's agreement with Views on standalone rows and that a
// parent's waiting child rolls its asks onto the parent while the child is carried.
func TestU8RapidProjectionViewIsPure(t *testing.T) {
	genHits := map[string]int{}
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		n := rapid.IntRange(1, 6).Draw(t, "rows")
		list := make([]Facts, 0, n)
		for i := range n {
			kind := u8RapidKinds[rapid.IntRange(0, len(u8RapidKinds)-1).Draw(t, "kind")]
			genHits["kind:"+u8RapidKindName(kind)]++
			task := u8RapidTask{id: "s" + string(rune('a'+i)), kind: kind}
			if kind == u8RapidHeldCard {
				task.heldEscalated = rapid.Bool().Draw(t, "heldEscalated")
				if task.heldEscalated {
					genHits["held_card:escalated"]++
				} else {
					genHits["held_card:held"]++
				}
			}
			list = append(list, u8RapidFacts(task, now))
		}
		views := Views(list, now)
		for i := range list {
			single := View(list[i], now)
			if single.Phase != views[i].Phase || single.Section != views[i].Section || single.Reason != views[i].Reason ||
				single.CanWait != views[i].CanWait || len(single.Asks) != len(views[i].Asks) {
				t.Fatalf("View(%s) = %s/%s/%s asks=%d, Views = %s/%s/%s asks=%d", list[i].ID,
					single.Phase, single.Section, single.Reason, len(single.Asks),
					views[i].Phase, views[i].Section, views[i].Reason, len(views[i].Asks))
			}
			// Determinism: a second projection reads the same.
			again := Views(list, now)[i]
			if again.Phase != views[i].Phase || again.Section != views[i].Section || again.Reason != views[i].Reason {
				t.Fatalf("row %s not deterministic across projections", list[i].ID)
			}
		}
	})
	u8RapidRequireBranchHits(t, genHits, []string{
		"kind:active_ask", "kind:quiet_ask", "kind:can_wait", "kind:supervised_failed_start",
		"kind:unsupervised_failed_start", "kind:supervised_interrupted", "kind:superseded",
		"kind:dismissed", "kind:deferred", "kind:resolved", "kind:parked", "kind:held_card",
		"held_card:held", "held_card:escalated",
	})
}
