package projection

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// U8 needs-you cross-surface conservation corpus (spec/fixtures/needs-you/u8/README.md), driven through the real
// to-do projection: View, Views, VisitRows and Counts. The corpus' server known_differences are pinned here where
// the to-do projection is their source: the Can wait decision is placed in NeedsYou and counted by Counts
// (U8-P1-4-SERVER-COUNTS-CAN-WAIT), and the cardless role_pipeline owner action is not counted by the projection
// itself (U8-P1-2-DIRECTION-TREE; Core TaskSummary folds it in, asserted in the assistant and task/projection tests).

const u8CasesFile = "../../../../../spec/fixtures/needs-you/u8/cases.json"

type u8Document struct {
	Version int      `json:"version"`
	Cases   []u8Case `json:"cases"`
}

type u8Case struct {
	Name             string        `json:"name"`
	Initial          u8Initial     `json:"initial"`
	Events           []u8Event     `json:"events"`
	Expected         u8Expected    `json:"expected"`
	KnownDifferences []u8KnownDiff `json:"known_differences"`
}

type u8Initial struct {
	Requests []u8Request `json:"requests"`
	Rollup   string      `json:"rollup"`
}

type u8Request struct {
	ID          string `json:"id"`
	Owner       string `json:"owner"`
	Phase       string `json:"phase"`
	Visibility  string `json:"visibility"`
	Slot        string `json:"slot"`
	Cardless    bool   `json:"cardless"`
	BotHome     bool   `json:"bot_home"`
	QuietTask   bool   `json:"quiet_task"`
	ServerKnown bool   `json:"server_known"`
}

type u8Event struct {
	Type    string          `json:"type"`
	Request string          `json:"request"`
	Field   string          `json:"field"`
	Value   json.RawMessage `json:"value"`
	Action  string          `json:"action"`
}

type u8Expected struct {
	Requests      map[string]u8ExpectedRequest `json:"requests"`
	SurfaceTotals map[string]int               `json:"surface_totals"`
	Totals        map[string]int               `json:"totals"`
	CountsView    *u8CountsViewExpected        `json:"counts_view"`
}

type u8ExpectedRequest struct {
	Phase            string         `json:"phase"`
	Listed           bool           `json:"listed"`
	ListedNotCounted bool           `json:"listed_not_counted"`
	Counts           map[string]int `json:"counts"`
	TotalCount       int            `json:"total_count"`
	HeaderCount      int            `json:"header_count"`
	Reported         any            `json:"reported"`
	Suppressed       bool           `json:"suppressed"`
}

type u8CountsViewExpected struct {
	Available   map[string]int `json:"available"`
	Unavailable []string       `json:"unavailable"`
}

type u8KnownDiff struct {
	Client   string         `json:"client"`
	Decision string         `json:"decision"`
	Replace  map[string]any `json:"replace"`
}

var u8RequiredCases = []string{
	"supervised_failed_start_suppressed",
	"supervised_interruption_handoff_suppressed",
	"unsupervised_failed_start_counted",
	"superseded_replacement_suppressed",
	"cardless_pipeline_owner_action_dock_view",
	"cardless_pipeline_owns_dock_slot",
	"parent_waiting_child_action_once",
	"parent_parked_child_action_visible",
	"briefing_held_suppressed",
	"can_wait_suppressed",
	"dismissed_decision_suppressed",
	"later_deferred_suppressed",
	"stale_snapshot_generation_fenced",
	"push_snapshot_converges",
	"stale_push_generation_fenced",
	"overflow_visibility_header_not_counted",
	"muted_listed_not_counted",
	"archived_suppressed_not_listed",
	"bot_home_listed_and_counted",
	"main_tray_and_badge_scope_partition",
	"main_and_direction_scope_disjoint",
	"quiet_task_supervisor_routing",
	"unknown_count_remains_unknown",
	"optional_field_absent_counts_stay_available",
}

func readU8Corpus(t *testing.T) u8Document {
	t.Helper()
	raw, err := os.ReadFile(u8CasesFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc u8Document
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", u8CasesFile, err)
	}
	return doc
}

func TestU8ProjectionCorpusShape(t *testing.T) {
	doc := readU8Corpus(t)
	if doc.Version != 1 || len(doc.Cases) != 24 {
		t.Fatalf("corpus version=%d cases=%d, want 1/24", doc.Version, len(doc.Cases))
	}
	var names []string
	server := map[string][]string{}
	for _, c := range doc.Cases {
		names = append(names, c.Name)
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				server[c.Name] = append(server[c.Name], mark.Decision)
			}
		}
	}
	slices.Sort(names)
	want := slices.Clone(u8RequiredCases)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("scenario names = %v, want %v", names, want)
	}
	if len(server) != 3 || !slices.Equal(server["cardless_pipeline_owner_action_dock_view"], []string{"U8-P1-2-DIRECTION-TREE"}) ||
		!slices.Equal(server["cardless_pipeline_owns_dock_slot"], []string{"U8-P1-2-DIRECTION-TREE"}) ||
		!slices.Equal(server["can_wait_suppressed"], []string{"U8-P1-4-SERVER-COUNTS-CAN-WAIT"}) {
		t.Fatalf("server known differences = %v", server)
	}
}

// u8FinalState replays the corpus events to the final request fields (phase, visibility, slot, cardless, bot_home,
// quiet_task, server_known) and rollup.
func u8FinalState(t *testing.T, c u8Case) (map[string]*u8Request, string) {
	t.Helper()
	reqs := map[string]*u8Request{}
	var order []string
	for _, r := range c.Initial.Requests {
		cp := r
		reqs[r.ID] = &cp
		order = append(order, r.ID)
	}
	rollup := c.Initial.Rollup
	actionTargets := map[string]string{
		"answer": "resolved", "dismiss": "dismissed", "later": "deferred",
		"supervisor_handoff": "supervisor_held", "supersede": "superseded",
		"escalate": "active", "release_briefing": "active",
	}
	for _, ev := range c.Events {
		switch ev.Type {
		case "server_update":
			req := reqs[ev.Request]
			if req == nil {
				t.Fatalf("server_update unknown request %q", ev.Request)
			}
			switch ev.Field {
			case "phase", "visibility", "slot":
				var s string
				if err := json.Unmarshal(ev.Value, &s); err != nil {
					t.Fatal(err)
				}
				switch ev.Field {
				case "phase":
					req.Phase = s
				case "visibility":
					req.Visibility = s
				case "slot":
					req.Slot = s
				}
			case "cardless", "bot_home", "quiet_task", "server_known":
				var b bool
				if err := json.Unmarshal(ev.Value, &b); err != nil {
					t.Fatal(err)
				}
				switch ev.Field {
				case "cardless":
					req.Cardless = b
				case "bot_home":
					req.BotHome = b
				case "quiet_task":
					req.QuietTask = b
				case "server_known":
					req.ServerKnown = b
				}
			}
		case "local_action":
			if req := reqs[ev.Request]; req != nil {
				req.Phase = actionTargets[ev.Action]
			}
		case "rollup_action":
			switch ev.Action {
			case "attach":
				rollup = "parent_waiting"
			case "park_parent":
				rollup = "parent_parked"
				reqs["r1"].Phase = "parked"
			case "escalate_parent":
				rollup = "parent_waiting"
				reqs["r1"].Phase = "active"
			case "detach":
				rollup = "none"
			}
		}
	}
	return reqs, rollup
}

// u8Kind is how a corpus request is modeled on the server for the to-do projection.
type u8Kind int

const (
	u8Todo u8Kind = iota
	u8Pipeline
	u8BadgeMuted
	u8BadgeHeld
)

func u8RequestKind(req *u8Request) u8Kind {
	switch {
	case req.Phase == "briefing_held":
		return u8BadgeHeld
	case req.Visibility == "muted":
		return u8BadgeMuted
	case req.Cardless || req.Slot == "dock":
		return u8Pipeline
	default:
		return u8Todo
	}
}

func u8Ask(outcome string, askedAt time.Time, forBriefing bool) *Ask {
	return &Ask{Outcome: outcome, Verdict: reviewNeedsUser, AskedAt: askedAt, Question: "Choose one", ForBriefing: forBriefing}
}

// u8Facts builds the projection facts for one corpus request at the final state.
func u8Facts(t *testing.T, c u8Case, id string, req *u8Request, reqs map[string]*u8Request, rollup string, now time.Time) Facts {
	t.Helper()
	recent := now.Add(-5 * time.Minute)
	f := Facts{ID: "todo_" + id, Title: "Request " + id, CreatedAt: recent, UpdatedAt: recent}
	if req.QuietTask {
		f.Quiet = true
	}
	if req.Cardless || req.Slot == "dock" {
		// A cardless role_pipeline owner action: the todo projection itself places it as an ordinary task; the
		// pipeline attention is folded into the Core TaskSummary by task/projection.ApplyPipelineAttention.
		f.Supervision = &Supervision{Supervisor: "conv_main", UpdatedAt: recent}
		return f
	}
	if c.Name == "superseded_replacement_suppressed" {
		f.Title = "Release the candidate"
	}
	if rollup != "none" && id == "r2" {
		f.PartOf = "todo_r1"
	}
	sup := func(state string) *Supervision {
		sv := &Supervision{Supervisor: "conv_main", State: state, UpdatedAt: recent}
		if state == reviewNeedsUser {
			sv.Reviews = []Review{{At: recent, Verdict: reviewNeedsUser, Reason: "Pick one"}}
		}
		return sv
	}
	switch c.Name {
	case "supervised_failed_start_suppressed", "quiet_task_supervisor_routing":
		if id == "r1" && req.Phase == "supervisor_held" {
			f.Supervision = sup("")
			f.StartError = "Worker failed to boot"
			f.DoneAt = &recent
			return f
		}
	case "supervised_interruption_handoff_suppressed":
		if id == "r1" {
			f.Supervision = sup("")
			f.Agents = []Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
			f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-r1", Title: "Worker", State: proto.StateIdle,
				StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient}}
			return f
		}
	case "unsupervised_failed_start_counted":
		if id == "r1" {
			f.Origin = "conv_main"
			f.StartError = "Worker failed to boot"
			f.DoneAt = &recent
			return f
		}
	case "superseded_replacement_suppressed":
		if id == "r1" {
			f.Origin = "conv_main"
			f.StartError = "Worker failed to boot"
			f.DoneAt = &recent
			f.Superseded = true
			f.SupersededBy = "todo_r2"
			return f
		}
	case "archived_suppressed_not_listed":
		if id == "r1" {
			f.Supervision = sup("")
			f.Agents = []Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
			f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-r1", Title: "Worker", State: proto.StateIdle,
				StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient, Archived: true}}
			return f
		}
	case "bot_home_listed_and_counted":
		if id == "r1" {
			f.Supervision = sup("")
			f.Agents = []Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
			f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-r1", Title: "Bot", State: proto.StateNeedsYou,
				StateSince: recent, UpdatedAt: recent, PendingInteractions: 1}}
			f.Interactions = []proto.Interaction{{ID: "ix-r1", MachineID: "mac", SessionID: "s-r1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: recent}}
			return f
		}
	}
	switch req.Phase {
	case "active":
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = u8Ask(outcomeDecide, recent, false)
	case "can_wait":
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = u8Ask(outcomeDecide, recent, true)
	case "supervisor_held":
		f.Supervision = sup("")
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
	case "parked":
		f.Supervision = &Supervision{
			Supervisor: "conv_main", State: reviewParked, UpdatedAt: recent,
			Parked:  &Parked{Reason: "Waiting on upstream", Until: now.Add(2 * time.Hour), WaitingOn: parkExternalEvent},
			Reviews: []Review{{At: recent, Verdict: reviewParked, Reason: "Waiting on upstream"}},
		}
		if c.Name == "parent_parked_child_action_visible" && id == "r1" {
			f.Canonical = &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}
		}
	case "dismissed":
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = u8Ask(outcomeDecide, recent, false)
		f.DecisionReview = &DecisionReview{ReviewAt: recent, DismissalID: "dismiss-1"}
	case "deferred":
		f.Supervision = sup(reviewNeedsUser)
		f.Ask = u8Ask(outcomeDecide, recent, false)
		f.DecisionLaterUntil = now.Add(2 * time.Hour)
	case "superseded":
		f.Origin = "conv_main"
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
		f.Superseded = true
		f.SupersededBy = "todo_r2"
	case "resolved":
		// An answered request: no open ask.
	default:
		t.Fatalf("%s: unhandled phase %q", c.Name, req.Phase)
	}
	return f
}

// TestU8ProjectionContractTable drives all 24 U8 scenarios through the real to-do projection and checks the
// server-applicable clauses: conservation, exclusivity (one count per request), suppressed-zero (accounting for
// the pinned can_wait drift), parent-child once, scope disjointness, and the two pinned projection drift sources.
func TestU8ProjectionContractTable(t *testing.T) {
	doc := readU8Corpus(t)
	if len(doc.Cases) != 24 {
		t.Fatalf("corpus has %d cases, want 24", len(doc.Cases))
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			reqs, rollup := u8FinalState(t, c)
			now := time.Now().UTC().Truncate(time.Second)
			var order []string
			for _, r := range c.Initial.Requests {
				order = append(order, r.ID)
			}
			var list []Facts
			kinds := map[string]u8Kind{}
			index := map[string]int{}
			for _, id := range order {
				req := reqs[id]
				kind := u8RequestKind(req)
				kinds[id] = kind
				if kind == u8BadgeMuted || kind == u8BadgeHeld {
					continue // Agents badge surface, not a to-do projection row (asserted in the assistant harness)
				}
				f := u8Facts(t, c, id, req, reqs, rollup, now)
				index[id] = len(list)
				list = append(list, f)
			}
			views := Views(list, now)
			counts := Counts(list, views)
			// VisitRows must agree with Views row for row.
			visited := make([]assistantwire.TodoSummary, len(list))
			VisitRows(list, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, _ string, _ assistantwire.TodoBlockerID) {
				visited[i] = v
			})
			for i := range list {
				views[i].Rank = 0
				if visited[i].Phase != views[i].Phase || visited[i].Section != views[i].Section || visited[i].Reason != views[i].Reason {
					t.Errorf("%s row %s: VisitRows=%s/%s/%s, Views=%s/%s/%s", c.Name, list[i].ID,
						visited[i].Phase, visited[i].Section, visited[i].Reason, views[i].Phase, views[i].Section, views[i].Reason)
				}
			}
			carried := carried(list, views)
			serverCounted := map[string]bool{}
			projectedTotal := 0
			for _, id := range order {
				idx, ok := index[id]
				if !ok {
					continue
				}
				req := reqs[id]
				view := views[idx]
				projCounted := view.Section == assistantwire.TodoListSectionNeedsYou && !list[idx].Quiet && !carried[idx]
				if projCounted {
					projectedTotal++
				}
				counted := projCounted && req.ServerKnown
				serverCounted[id] = counted
				exp := c.Expected.Requests[id]
				// Suppressed-zero: every suppressed phase counts nowhere, except the pinned can_wait drift.
				if exp.Suppressed && c.Name != "can_wait_suppressed" && counted {
					t.Errorf("%s: suppressed phase %s is counted by the projection", c.Name, req.Phase)
				}
				// The projection places active and can_wait owner decisions in Needs you; hidden phases fall out.
				switch req.Phase {
				case "active", "can_wait":
					if req.Visibility != "archived" && !req.Cardless && req.Slot != "dock" && view.Section != assistantwire.TodoListSectionNeedsYou {
						t.Errorf("%s %s: view section = %s, want needs_you", c.Name, id, view.Section)
					}
				case "dismissed", "deferred":
					if view.Section == assistantwire.TodoListSectionNeedsYou {
						t.Errorf("%s %s: hidden decision listed in needs_you: %+v", c.Name, id, view)
					}
				}
				// The projection's listed-not-counted rule: quiet tasks stay listed and are not counted.
				if req.QuietTask && req.Phase == "active" {
					if view.Section != assistantwire.TodoListSectionNeedsYou || counted {
						t.Errorf("%s: quiet task must be listed in needs_you and uncounted: view=%+v counted=%v", c.Name, view, counted)
					}
				}
				// Compare the projection's count on the request's slot with the corpus expectation, except the two
				// pinned server drift classes.
				switch c.Name {
				case "cardless_pipeline_owner_action_dock_view", "cardless_pipeline_owns_dock_slot":
					if id == "r1" {
						if counted {
							t.Errorf("%s: cardless pipeline is counted by the todo projection; the U8-P1-2-DIRECTION-TREE pin is stale", c.Name)
						}
						if exp.TotalCount != 1 {
							t.Errorf("%s: corpus expects the cardless pipeline counted once", c.Name)
						}
					}
				case "can_wait_suppressed":
					if id == "r1" {
						// Pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT: the server counts the Can wait decision.
						if !counted || view.Reason != assistantwire.TodoReasonCanWait || !view.CanWait {
							t.Errorf("can_wait decision: counted=%v reason=%s canWait=%v, want counted can_wait (pinned drift)", counted, view.Reason, view.CanWait)
						}
						if exp.TotalCount != 0 || exp.ListedNotCounted != true {
							t.Errorf("corpus target for can_wait changed: %+v", exp)
						}
					}
				case "unknown_count_remains_unknown":
					if id == "r1" {
						if exp.Reported != "unknown" {
							t.Errorf("corpus expected r1 reported = %v, want unknown", exp.Reported)
						}
						// The canonical projection knows the row; the counts view is what stays unknown.
						if view.Section != assistantwire.TodoListSectionNeedsYou {
							t.Errorf("unknown request must stay listed in the canonical projection: %+v", view)
						}
					}
				default:
					wantCount := 0
					if exp.Counts != nil {
						wantCount = exp.Counts[req.Slot]
					}
					got := 0
					if counted {
						got = 1
					}
					if got != wantCount {
						t.Errorf("%s %s: projection counted=%d on slot %s, corpus expected %d (view=%s/%s)", c.Name, id, got, req.Slot, wantCount, view.Section, view.Reason)
					}
				}
				// Scope disjointness: a main-owner request never counts on d1 surfaces and vice versa; the slot must
				// belong to the owner's scope.
				if req.Slot == "d1_tree" && req.Owner != "d1" {
					t.Errorf("%s %s: slot d1_tree outside owner %s", c.Name, id, req.Owner)
				}
				if (req.Slot == "main_tray" || req.Slot == "main_badge") && req.Owner != "main" {
					t.Errorf("%s %s: slot %s outside owner %s", c.Name, id, req.Slot, req.Owner)
				}
			}
			if counts.NeedsYou != projectedTotal {
				t.Errorf("%s: Counts.NeedsYou = %d, want %d", c.Name, counts.NeedsYou, projectedTotal)
			}
			// No double counting: every counted request contributes exactly one count.
			if projectedTotal > len(list) {
				t.Errorf("%s: counted %d requests out of %d rows", c.Name, projectedTotal, len(list))
			}
			// Parent-child once: a carried child counts nowhere and the pair counts at most once.
			if rollup != "none" {
				r1, r2 := serverCounted["r1"], serverCounted["r2"]
				switch rollup {
				case "parent_waiting":
					if !r1 || r2 {
						t.Errorf("%s: parent_waiting counted parent=%v child=%v, want parent once and child carried", c.Name, r1, r2)
					}
					if !carried[index["r2"]] {
						t.Errorf("%s: parent_waiting child is not carried by the projection", c.Name)
					}
				case "parent_parked":
					if r1 || !r2 {
						t.Errorf("%s: parent_parked counted parent=%v child=%v, want parked parent 0 and child once", c.Name, r1, r2)
					}
				}
				total := 0
				if r1 {
					total++
				}
				if r2 {
					total++
				}
				if total != 1 {
					t.Errorf("%s: parent-child pair counted %d times, want 1", c.Name, total)
				}
			}
			// Conservation at convergence: every countable active request (visible/folded/overflow, known, not quiet,
			// not carried, not cardless) is counted once by the canonical projection, except the cardless pipeline
			// (Core summary owns it) and the suppressed phases.
			for _, id := range order {
				req := reqs[id]
				if kinds[id] == u8BadgeMuted || kinds[id] == u8BadgeHeld {
					continue
				}
				carriedChild := rollup == "parent_waiting" && id == "r2"
				countable := req.Phase == "active" && req.Visibility != "muted" && req.Visibility != "archived" &&
					!req.QuietTask && req.ServerKnown && !carriedChild && !req.Cardless && req.Slot != "dock"
				if countable && !serverCounted[id] {
					t.Errorf("%s %s: countable active request is not counted by the projection (conservation)", c.Name, id)
				}
			}
			// The to-do projection's NeedsYou count feeds the counts view's todos_needs_you; the corpus' expected
			// totals for the to-do surface must agree except the pinned drift.
			if c.Name == "can_wait_suppressed" && counts.NeedsYou != 2 {
				t.Errorf("can_wait_suppressed: projection NeedsYou = %d, want 2 (pinned drift: r1 and r2)", counts.NeedsYou)
			}
			if c.Name == "parent_waiting_child_action_once" && counts.NeedsYou != 1 {
				t.Errorf("parent_waiting: projection NeedsYou = %d, want 1", counts.NeedsYou)
			}
			if c.Name == "parent_parked_child_action_visible" && counts.NeedsYou != 1 {
				t.Errorf("parent_parked: projection NeedsYou = %d, want 1", counts.NeedsYou)
			}
		})
	}
}

// TestU8ProjectionParentParkedCharacterization pins the canonical parked-parent projection: the parent reads as
// waiting (not needs_you) and its active child surfaces on its own row and counts once; the legacy rollup lifts the
// parked parent instead and carries the child.
func TestU8ProjectionParentParkedCharacterization(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-5 * time.Minute)
	parent := Facts{ID: "p", Title: "Parent", CreatedAt: recent, UpdatedAt: recent,
		Supervision: &Supervision{Supervisor: "conv_main", State: reviewParked, UpdatedAt: recent,
			Parked:  &Parked{Reason: "Waiting", Until: now.Add(2 * time.Hour), WaitingOn: parkExternalEvent},
			Reviews: []Review{{At: recent, Verdict: reviewParked, Reason: "Waiting"}}},
		Canonical: &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}}
	child := Facts{ID: "c", Title: "Child", CreatedAt: recent, UpdatedAt: recent, PartOf: "p",
		Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: recent, Question: "Choose one"}}
	views := Views([]Facts{parent, child}, now)
	isCarried := carried([]Facts{parent, child}, views)
	if views[0].Section != assistantwire.TodoListSectionWaiting || views[0].Phase != assistantwire.TodoPhaseWaiting {
		t.Errorf("canonical parked parent view = %s/%s, want waiting/waiting", views[0].Phase, views[0].Section)
	}
	if views[1].Section != assistantwire.TodoListSectionNeedsYou || isCarried[1] {
		t.Errorf("child of parked parent: view=%s carried=%v, want needs_you and not carried", views[1].Section, isCarried[1])
	}
	if c := Counts([]Facts{parent, child}, views); c.NeedsYou != 1 {
		t.Errorf("parent+child NeedsYou = %d, want 1 (child only)", c.NeedsYou)
	}
	// Legacy (no canonical parent state): the parked parent is lifted by the child step and the child is carried.
	legacy := parent
	legacy.Canonical = nil
	lviews := Views([]Facts{legacy, child}, now)
	lcarried := carried([]Facts{legacy, child}, lviews)
	if lviews[0].Section != assistantwire.TodoListSectionNeedsYou || !lcarried[1] {
		t.Errorf("legacy parked parent: parent=%s child carried=%v, want parent needs_you, child carried", lviews[0].Section, lcarried[1])
	}
	if c := Counts([]Facts{legacy, child}, lviews); c.NeedsYou != 1 {
		t.Errorf("legacy parent+child NeedsYou = %d, want 1 (pair counts once)", c.NeedsYou)
	}
}

// TestU8ProjectionCanWaitKnownDifferencePin pins U8-P1-4-SERVER-COUNTS-CAN-WAIT at the projection API: View puts a
// Can wait decision in NeedsYou with Reason can_wait and Counts counts it; the corpus target keeps it
// listed-not-counted.
func TestU8ProjectionCanWaitKnownDifferencePin(t *testing.T) {
	c := u8CaseByName(t, "can_wait_suppressed")
	replace := map[string]any{}
	for _, mark := range c.KnownDifferences {
		if mark.Client == "server" {
			for k, v := range mark.Replace {
				replace[k] = v
			}
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	f := Facts{ID: "todo_r1", Title: "Can wait decision", CreatedAt: recent, UpdatedAt: recent,
		Supervision: &Supervision{Supervisor: "conv_main", State: reviewNeedsUser, UpdatedAt: recent, Reviews: []Review{{At: recent, Verdict: reviewNeedsUser, Reason: "Pick one"}}},
		Ask:         &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: recent, Question: "Which?", ForBriefing: true}}
	v := View(f, now)
	if v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonCanWait || !v.CanWait {
		t.Fatalf("can_wait view = %s/%s canWait=%v, want needs_you/can_wait canWait=true", v.Section, v.Reason, v.CanWait)
	}
	counts := Counts([]Facts{f}, []assistantwire.TodoSummary{v})
	if counts.NeedsYou != 1 {
		t.Fatalf("Counts.NeedsYou = %d, want 1 (pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT)", counts.NeedsYou)
	}
	if got, ok := replace["requests.r1.total_count"]; !ok || u8IntOf(got) != counts.NeedsYou {
		t.Fatalf("server total_count %d != corpus replace %v", counts.NeedsYou, replace["requests.r1.total_count"])
	}
	exp := c.Expected.Requests["r1"]
	if exp.TotalCount == counts.NeedsYou || !exp.ListedNotCounted {
		t.Fatalf("corpus target for r1 = %+v; the server pin is stale", exp)
	}
}

func u8CaseByName(t *testing.T, name string) u8Case {
	t.Helper()
	for _, c := range readU8Corpus(t).Cases {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no U8 case %q", name)
	return u8Case{}
}

func u8IntOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}
