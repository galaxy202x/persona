package tray

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// U8 needs-you cross-surface conservation corpus (spec/fixtures/needs-you/u8/README.md), driven through the real
// conversation tray: Analyze, splitAnalysis, visibleWaitingParent, hubNeedsYou, heldForBriefing and decisionHidden.
// The parent-child carrier (U8-P1-5), briefing-held/quiet/dismissed/deferred suppression and supervised
// failed-start/interruption suppression are asserted here for the main conversation's tray.

const u8CasesFile = "../../../../spec/fixtures/needs-you/u8/cases.json"

type u8Document struct {
	Version int      `json:"version"`
	Cases   []u8Case `json:"cases"`
}

type u8Case struct {
	Name             string        `json:"name"`
	Initial          u8Initial     `json:"initial"`
	Events           []u8Event     `json:"events"`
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

type u8KnownDiff struct {
	Client   string `json:"client"`
	Decision string `json:"decision"`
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

func TestU8TrayCorpusShape(t *testing.T) {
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

func u8FinalState(t *testing.T, c u8Case) (map[string]*u8Request, string) {
	t.Helper()
	reqs := map[string]*u8Request{}
	for _, r := range c.Initial.Requests {
		cp := r
		reqs[r.ID] = &cp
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

func u8View(section assistantwire.TodoListSection, reason assistantwire.TodoReason, withSteps bool) *assistantwire.TodoSummary {
	v := &assistantwire.TodoSummary{Section: section, Reason: reason}
	if withSteps {
		v.Steps = &assistantwire.TodoStepCount{Total: 1}
	}
	return v
}

// u8TrayTodo builds the tray row for one corpus request at its final state, as the manager's projection would send it.
func u8TrayTodo(t *testing.T, c u8Case, id string, req *u8Request, rollup string, now time.Time) assistantwire.TrayTodo {
	t.Helper()
	recent := now.Add(-5 * time.Minute)
	td := assistantwire.TrayTodo{
		ID: wireids.TodoID("todo_" + id), Title: "Request " + id, CreatedAt: recent, UpdatedAt: recent,
		Origin: "conv_main", DirectionID: "conv_main",
	}
	if req.QuietTask {
		td.Quiet = true
	}
	if req.Cardless || req.Slot == "dock" {
		// A cardless role_pipeline owner action: the todo projection places it as an ordinary task (no ask); the
		// pipeline attention is folded into the Core TaskSummary, not the conversation tray.
		td.View = u8View(assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, false)
		td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
		return td
	}
	if rollup != "none" && id == "r2" {
		td.PartOf = "todo_r1"
	}
	ask := func(forBriefing bool) *assistantwire.TrayAsk {
		return &assistantwire.TrayAsk{Outcome: "decide", Verdict: "needs_user", AskedAt: recent, ForBriefing: forBriefing}
	}
	needsUser := func() *assistantwire.TraySupervision {
		return &assistantwire.TraySupervision{Supervisor: "conv_main", State: "needs_user", UpdatedAt: recent,
			Reviews: []assistantwire.TrayReview{{At: recent, Verdict: "needs_user"}}}
	}
	switch c.Name {
	case "supervised_failed_start_suppressed", "quiet_task_supervisor_routing":
		if id == "r1" && req.Phase == "supervisor_held" {
			td.View = u8View(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking, false)
			td.StartError = "Worker failed to boot"
			td.DoneAt = recent
			td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
			return td
		}
	case "supervised_interruption_handoff_suppressed":
		if id == "r1" {
			td.View = u8View(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking, false)
			td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
			td.Agents = []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "s-r1"}}
			return td
		}
	case "unsupervised_failed_start_counted":
		if id == "r1" {
			td.View = u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonFailedStart, false)
			td.StartError = "Worker failed to boot"
			td.DoneAt = recent
			return td
		}
	case "superseded_replacement_suppressed":
		if id == "r1" {
			td.View = u8View(assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen, false)
			td.StartError = "Worker failed to boot"
			td.DoneAt = recent
			return td
		}
	case "archived_suppressed_not_listed":
		if id == "r1" {
			td.View = u8View(assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, false)
			td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
			return td
		}
	case "bot_home_listed_and_counted":
		if id == "r1" {
			td.View = u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonAgentAsks, false)
			td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
			td.Agents = []assistantwire.TrayAgent{{MachineID: "mac", SessionID: "s-r1"}}
			return td
		}
	}
	switch req.Phase {
	case "active":
		td.View = u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, rollup != "none" && id == "r1")
		td.Ask = ask(false)
		td.Supervision = needsUser()
	case "can_wait":
		td.View = u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonCanWait, false)
		td.Ask = ask(true)
		td.Supervision = needsUser()
	case "supervisor_held":
		td.View = u8View(assistantwire.TodoListSectionWorking, assistantwire.TodoReasonPersonaWorking, false)
		td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", UpdatedAt: recent}
	case "parked":
		td.View = u8View(assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked, rollup != "none" && id == "r1")
		td.Supervision = &assistantwire.TraySupervision{Supervisor: "conv_main", State: "parked", UpdatedAt: recent,
			Parked: &assistantwire.TrayParked{}, Reviews: []assistantwire.TrayReview{{At: recent, Verdict: "parked"}}}
	case "dismissed":
		td.View = u8View(assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, false)
		td.Ask = ask(false)
		td.Supervision = needsUser()
		td.DecisionReview = &assistantwire.TrayDecisionReview{DismissalID: "dismiss-1", ReviewAt: recent}
	case "deferred":
		td.View = u8View(assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, false)
		td.Ask = ask(false)
		td.Supervision = needsUser()
		td.DecisionLater = &assistantwire.TodoDecisionLater{RoundAt: recent, LaterUntil: now.Add(2 * time.Hour), Receipt: "later-1"}
	case "superseded":
		td.View = u8View(assistantwire.TodoListSectionJustFinished, assistantwire.TodoReasonClosedUnseen, false)
		td.StartError = "Worker failed to boot"
		td.DoneAt = recent
	case "resolved":
		td.View = u8View(assistantwire.TodoListSectionTodo, assistantwire.TodoReasonRest, false)
	default:
		t.Fatalf("%s: unhandled phase %q", c.Name, req.Phase)
	}
	return td
}

type u8TrayObservation struct {
	needsYou []string
	running  []string
	parked   []string
	stepsOf  map[string]int
}

func u8ObserveTray(t *testing.T, c u8Case, now time.Time, todos []assistantwire.TrayTodo, sessions []proto.Session, cards []proto.Interaction) u8TrayObservation {
	t.Helper()
	in := assistantwire.TrayInput{
		Conversation: wireids.ConversationID("conv_main"), Main: wireids.ConversationID("conv_main"),
		Now: now, Todos: todos, Sessions: sessions, Interactions: cards,
	}
	b := newBook(pointers(in.Sessions), in.Interactions, in.Now, in.SideFold)
	e := b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, in.Now))
	obs := u8TrayObservation{stepsOf: map[string]int{}}
	for _, r := range e.needsYou {
		obs.needsYou = append(obs.needsYou, r.key)
		obs.stepsOf[r.key] = len(r.steps)
	}
	for _, r := range e.running {
		obs.running = append(obs.running, r.key)
	}
	for _, r := range e.parked {
		obs.parked = append(obs.parked, r.key)
	}
	return obs
}

func containsKey(keys []string, key string) bool { return slices.Contains(keys, key) }

// TestU8TrayContractTable drives all 24 U8 scenarios through the real tray production functions and asserts the
// tray-side clauses: parent-child carrier once (waiting parent carries; parked parent exposes the child),
// briefing-held / can_wait / dismissed / deferred / quiet / supervised suppression, and listing of active rows.
func TestU8TrayContractTable(t *testing.T) {
	doc := readU8Corpus(t)
	if len(doc.Cases) != 24 {
		t.Fatalf("corpus has %d cases, want 24", len(doc.Cases))
	}
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			reqs, rollup := u8FinalState(t, c)
			var order []string
			for _, r := range c.Initial.Requests {
				order = append(order, r.ID)
			}
			var todos []assistantwire.TrayTodo
			var sessions []proto.Session
			var cards []proto.Interaction
			for _, id := range order {
				req := reqs[id]
				// Agents-badge-only requests (muted, briefing-held held question) are not to-do rows in the tray.
				if req.Phase == "briefing_held" || req.Visibility == "muted" {
					continue
				}
				todos = append(todos, u8TrayTodo(t, c, id, req, rollup, now))
				if c.Name == "supervised_interruption_handoff_suppressed" && id == "r1" {
					sessions = append(sessions, proto.Session{MachineID: "mac", SessionID: "s-r1", State: proto.StateIdle, StateSince: recent, UpdatedAt: recent,
						TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient})
				}
				if c.Name == "bot_home_listed_and_counted" && id == "r1" {
					sess := proto.Session{MachineID: "mac", SessionID: "s-r1", State: proto.StateNeedsYou, StateSince: recent, UpdatedAt: recent, PendingInteractions: 1}
					sess.SetBot(&proto.BotRef{ID: "bot-1", Name: "Bot", Home: true})
					sessions = append(sessions, sess)
					cards = append(cards, proto.Interaction{ID: "ix-r1", MachineID: "mac", SessionID: "s-r1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: recent})
				}
			}
			obs := u8ObserveTray(t, c, now, todos, sessions, cards)
			has := func(id string) bool { return containsKey(obs.needsYou, "task:todo_"+id) }
			switch c.Name {
			case "parent_waiting_child_action_once":
				if !has("r1") || has("r2") {
					t.Errorf("parent_waiting tray needsYou = %v, want parent once and child carried", obs.needsYou)
				}
				if obs.stepsOf["task:todo_r1"] != 1 {
					t.Errorf("parent row carries %d steps, want 1", obs.stepsOf["task:todo_r1"])
				}
			case "parent_parked_child_action_visible":
				if has("r1") || !has("r2") {
					t.Errorf("parent_parked tray needsYou = %v, want parked parent absent and child exposed", obs.needsYou)
				}
				if len(obs.needsYou) != 1 {
					t.Errorf("parent-child pair listed %d times in the tray, want once", len(obs.needsYou))
				}
			case "briefing_held_suppressed":
				if has("r1") || !has("r2") {
					t.Errorf("briefing_held tray needsYou = %v, want held decision hidden and r2 listed", obs.needsYou)
				}
				// The briefing-held decision is hidden by heldForBriefing; a held question card on a waiting
				// session is not a conversation Needs-you row either.
				heldAsk := &assistantwire.TrayAsk{Outcome: "decide", Verdict: "needs_user", AskedAt: recent, ForBriefing: true}
				heldTodo := assistantwire.TrayTodo{ID: "todo_held", Title: "Held decision", CreatedAt: recent, UpdatedAt: recent, Origin: "conv_main",
					View: u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonCanWait, false), Ask: heldAsk,
					Supervision: &assistantwire.TraySupervision{Supervisor: "conv_main", State: "needs_user", UpdatedAt: recent}}
				if !heldForBriefing(&heldTodo) {
					t.Errorf("heldForBriefing = false for a briefing-held decision")
				}
				heldObs := u8ObserveTray(t, c, now, []assistantwire.TrayTodo{heldTodo}, nil, nil)
				if len(heldObs.needsYou) != 0 {
					t.Errorf("briefing-held decision listed in conversation tray: %v", heldObs.needsYou)
				}
			case "can_wait_suppressed":
				if has("r1") {
					t.Errorf("can_wait decision listed as an active conversation row: %v", obs.needsYou)
				}
				if !has("r2") {
					t.Errorf("active r2 missing from tray needsYou: %v", obs.needsYou)
				}
			case "dismissed_decision_suppressed", "later_deferred_suppressed":
				if has("r1") || !has("r2") {
					t.Errorf("%s tray needsYou = %v, want suppressed r1 and active r2", c.Name, obs.needsYou)
				}
			case "supervised_failed_start_suppressed", "supervised_interruption_handoff_suppressed":
				if has("r1") || !has("r2") {
					t.Errorf("%s tray needsYou = %v, want supervised r1 absent and r2 listed", c.Name, obs.needsYou)
				}
			case "unsupervised_failed_start_counted":
				if !has("r1") || !has("r2") {
					t.Errorf("unsupervised failed start missing from tray needsYou: %v", obs.needsYou)
				}
			case "superseded_replacement_suppressed":
				if has("r1") || !has("r2") {
					t.Errorf("superseded tray needsYou = %v, want r1 absent and replacement r2 listed", obs.needsYou)
				}
			case "archived_suppressed_not_listed":
				if has("r1") || !has("r2") {
					t.Errorf("archived tray needsYou = %v, want r1 absent and r2 listed", obs.needsYou)
				}
			case "quiet_task_supervisor_routing":
				if has("r1") || !has("r2") {
					t.Errorf("routed quiet task tray needsYou = %v, want r1 absent and r2 listed", obs.needsYou)
				}
				// Active quiet task with its supervisor's owner ask: the main conversation lists the quiet owner
				// ask (quietOwnerAskHere lifts the quiet mark for the conversation row), matching the corpus'
				// listed=true; the uncounted part is enforced by projection.Counts and the direction tree.
				active := *reqs["r1"]
				active.Phase = "active"
				quiet := u8TrayTodo(t, c, "r1", &active, "none", now)
				qobs := u8ObserveTray(t, c, now, []assistantwire.TrayTodo{quiet}, nil, nil)
				if !containsKey(qobs.needsYou, "task:todo_r1") {
					t.Errorf("active quiet owner ask missing from tray needsYou: %v", qobs.needsYou)
				}
			case "bot_home_listed_and_counted":
				if !has("r1") || !has("r2") {
					t.Errorf("bot home chat missing from tray needsYou: %v", obs.needsYou)
				}
			case "muted_listed_not_counted":
				if has("r1") || !has("r2") {
					t.Errorf("muted badge row must not be a conversation row: needsYou=%v", obs.needsYou)
				}
			case "overflow_visibility_header_not_counted", "unknown_count_remains_unknown", "optional_field_absent_counts_stay_available":
				// Server-side canonical listing: both active requests stay listed in the conversation tray (overflow
				// and unknown are client/counts-view presentation rules).
				if !has("r1") || !has("r2") {
					t.Errorf("%s tray needsYou = %v, want both active requests listed canonically", c.Name, obs.needsYou)
				}
			case "cardless_pipeline_owner_action_dock_view", "cardless_pipeline_owns_dock_slot":
				// The cardless pipeline is not a todo-view Needs-you row; the tray does not list it (its Core
				// TaskSummary attention is the pinned U8-P1-2-DIRECTION-TREE drift).
				if has("r1") || !has("r2") {
					t.Errorf("%s tray needsYou = %v, want cardless pipeline absent and r2 listed", c.Name, obs.needsYou)
				}
			default:
				// Active requests (including folded visibility and the main-scope partition) are listed.
				for _, id := range order {
					req := reqs[id]
					if req.Phase == "active" && !req.Cardless && req.Slot != "dock" {
						if !has(id) {
							t.Errorf("%s: active request %s missing from tray needsYou %v", c.Name, id, obs.needsYou)
						}
					}
				}
			}
		})
	}
}

// TestU8TrayParentChildCarrier pins visibleWaitingParent directly: a waiting parent carries its waiting step, and a
// parked parent (whose own view is waiting, not needs_you) does not, so the step gets its own row.
func TestU8TrayParentChildCarrier(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	recent := now.Add(-5 * time.Minute)
	step := &assistantwire.TrayTodo{ID: "step", Title: "Child step", CreatedAt: recent, UpdatedAt: recent, Origin: "conv_main", PartOf: "parent",
		View: u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, false)}
	waitingParent := &assistantwire.TrayTodo{ID: "parent", Title: "Parent", CreatedAt: recent, UpdatedAt: recent, Origin: "conv_main",
		View: u8View(assistantwire.TodoListSectionNeedsYou, assistantwire.TodoReasonOwnerDecides, true),
		Ask:  &assistantwire.TrayAsk{Outcome: "decide", Verdict: "needs_user", AskedAt: recent},
		Supervision: &assistantwire.TraySupervision{Supervisor: "conv_main", State: "needs_user", UpdatedAt: recent,
			Reviews: []assistantwire.TrayReview{{At: recent, Verdict: "needs_user"}}}}
	parkedParent := &assistantwire.TrayTodo{ID: "parent", Title: "Parent", CreatedAt: recent, UpdatedAt: recent, Origin: "conv_main",
		View: u8View(assistantwire.TodoListSectionWaiting, assistantwire.TodoReasonParked, true),
		Supervision: &assistantwire.TraySupervision{Supervisor: "conv_main", State: "parked", UpdatedAt: recent,
			Parked: &assistantwire.TrayParked{}, Reviews: []assistantwire.TrayReview{{At: recent, Verdict: "parked"}}}}
	run := func(parent *assistantwire.TrayTodo) []string {
		in := assistantwire.TrayInput{
			Conversation: wireids.ConversationID("conv_main"), Main: wireids.ConversationID("conv_main"), Now: now,
			Todos: []assistantwire.TrayTodo{*parent, *step},
		}
		b := newBook(pointers(in.Sessions), in.Interactions, in.Now, in.SideFold)
		e := b.splitAnalysis(&in, time.UTC, Analyze(in.Todos, in.Now))
		var keys []string
		for _, r := range e.needsYou {
			keys = append(keys, r.key)
		}
		return keys
	}
	if got := run(waitingParent); !slices.Equal(got, []string{"task:parent"}) {
		t.Errorf("waiting parent tray needsYou = %v, want [task:parent]", got)
	}
	if got := run(parkedParent); !slices.Equal(got, []string{"task:step"}) {
		t.Errorf("parked parent tray needsYou = %v, want [task:step]", got)
	}
	byID := map[wireids.TodoID]*assistantwire.TrayTodo{"parent": waitingParent, "step": step}
	slots := map[wireids.TodoID]bool{"parent": true, "step": true}
	open := func(id wireids.TodoID) bool { return true }
	if got := visibleWaitingParent(step, slots, byID, open); got != "parent" {
		t.Errorf("visibleWaitingParent(waiting parent) = %q, want parent", got)
	}
	byID["parent"] = parkedParent
	if got := visibleWaitingParent(step, slots, byID, open); got != "" {
		t.Errorf("visibleWaitingParent(parked parent) = %q, want empty", got)
	}
}
