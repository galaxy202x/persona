package projection

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// U8 needs-you cross-surface conservation corpus (spec/fixtures/needs-you/u8/README.md), driven through the real
// Core task projection: SummaryAt and ApplyPipelineAttention. The cardless role_pipeline owner action is folded into
// Core TaskSummary's needs_you phase here while the legacy direction tree misses it (the pinned
// U8-P1-2-DIRECTION-TREE drift), and the Can wait decision is counted as needs_you (pinned
// U8-P1-4-SERVER-COUNTS-CAN-WAIT).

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
	Requests map[string]u8ExpectedRequest `json:"requests"`
}

type u8ExpectedRequest struct {
	Phase            string         `json:"phase"`
	Listed           bool           `json:"listed"`
	ListedNotCounted bool           `json:"listed_not_counted"`
	Counts           map[string]int `json:"counts"`
	TotalCount       int            `json:"total_count"`
	Reported         any            `json:"reported"`
	Suppressed       bool           `json:"suppressed"`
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

func TestU8TaskProjectionCorpusShape(t *testing.T) {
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

func u8Facts(t *testing.T, c u8Case, id string, req *u8Request, rollup string, now time.Time) todoview.Facts {
	t.Helper()
	recent := now.Add(-5 * time.Minute)
	f := todoview.Facts{ID: "todo_" + id, Title: "Request " + id, CreatedAt: recent, UpdatedAt: recent}
	if req.QuietTask {
		f.Quiet = true
	}
	if c.Name == "superseded_replacement_suppressed" {
		f.Title = "Release the candidate"
	}
	if rollup != "none" && id == "r2" {
		f.PartOf = "todo_r1"
	}
	sup := func(state string) *todoview.Supervision {
		sv := &todoview.Supervision{Supervisor: "conv_main", State: state, UpdatedAt: recent}
		if state == "needs_user" {
			sv.Reviews = []todoview.Review{{At: recent, Verdict: "needs_user", Reason: "Pick one"}}
		}
		return sv
	}
	ask := func(forBriefing bool) *todoview.Ask {
		return &todoview.Ask{Outcome: "decide", Verdict: "needs_user", AskedAt: recent, Question: "Choose one", ForBriefing: forBriefing}
	}
	if req.Cardless || req.Slot == "dock" {
		// Cardless role_pipeline owner action: an ordinary task until ApplyPipelineAttention folds it in.
		f.Supervision = sup("")
		return f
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
			f.Agents = []todoview.Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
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
			f.Agents = []todoview.Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
			f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-r1", Title: "Worker", State: proto.StateIdle,
				StateSince: recent, UpdatedAt: recent, TurnError: "API Error: 503 Service Unavailable", TurnErrorKind: proto.TurnErrorTransient, Archived: true}}
			return f
		}
	case "bot_home_listed_and_counted":
		if id == "r1" {
			f.Supervision = sup("")
			f.Agents = []todoview.Agent{{MachineID: "mac", SessionID: "s-r1", LinkedAt: &recent}}
			f.Sessions = []proto.Session{{MachineID: "mac", SessionID: "s-r1", Title: "Bot", State: proto.StateNeedsYou,
				StateSince: recent, UpdatedAt: recent, PendingInteractions: 1}}
			f.Interactions = []proto.Interaction{{ID: "ix-r1", MachineID: "mac", SessionID: "s-r1", Kind: proto.IxPermission, ToolName: "Bash", CreatedAt: recent}}
			return f
		}
	}
	switch req.Phase {
	case "active":
		f.Supervision = sup("needs_user")
		f.Ask = ask(false)
	case "can_wait":
		f.Supervision = sup("needs_user")
		f.Ask = ask(true)
	case "supervisor_held":
		f.Supervision = sup("")
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
	case "parked":
		f.Supervision = &todoview.Supervision{
			Supervisor: "conv_main", State: "parked", UpdatedAt: recent,
			Parked:  &todoview.Parked{Reason: "Waiting on upstream", Until: now.Add(2 * time.Hour), WaitingOn: "external_event"},
			Reviews: []todoview.Review{{At: recent, Verdict: "parked", Reason: "Waiting on upstream"}},
		}
		if c.Name == "parent_parked_child_action_visible" && id == "r1" {
			f.Canonical = &assistantwire.TodoDisplayState{Section: "waiting", Lifecycle: "open", ExecutionState: "waiting_external"}
		}
	case "dismissed":
		f.Supervision = sup("needs_user")
		f.Ask = ask(false)
		f.DecisionReview = &todoview.DecisionReview{ReviewAt: recent, DismissalID: "dismiss-1"}
	case "deferred":
		f.Supervision = sup("needs_user")
		f.Ask = ask(false)
		f.DecisionLaterUntil = now.Add(2 * time.Hour)
	case "superseded":
		f.Origin = "conv_main"
		f.StartError = "Worker failed to boot"
		f.DoneAt = &recent
		f.Superseded = true
		f.SupersededBy = "todo_r2"
	case "resolved":
		f.Supervision = sup("")
	default:
		t.Fatalf("%s: unhandled phase %q", c.Name, req.Phase)
	}
	return f
}

func u8PipelineSummary() *assistantwire.RolePipelineSummary {
	yes := true
	return &assistantwire.RolePipelineSummary{
		State:               assistantwire.RolePipelineNeedsUser,
		EffectiveState:      assistantwire.RolePipelineEffectiveStateNeedsUser,
		OwnerActionRequired: &yes,
		VisibleInDock:       &yes,
	}
}

// TestU8TaskProjectionContractTable drives all 24 U8 scenarios through SummaryAt and ApplyPipelineAttention and
// checks the Core TaskSummary's owner-attention phase against the corpus, including the two pinned drift sources.
func TestU8TaskProjectionContractTable(t *testing.T) {
	doc := readU8Corpus(t)
	if len(doc.Cases) != 24 {
		t.Fatalf("corpus has %d cases, want 24", len(doc.Cases))
	}
	manager := assistantwire.TaskManagerID("assistant")
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			reqs, rollup := u8FinalState(t, c)
			now := time.Now().UTC().Truncate(time.Second)
			var order []string
			for _, r := range c.Initial.Requests {
				order = append(order, r.ID)
			}
			var list []todoview.Facts
			index := map[string]int{}
			var toDo []string
			for _, id := range order {
				req := reqs[id]
				if req.Phase == "briefing_held" || req.Visibility == "muted" {
					continue // Agents badge surface, not a Core task row
				}
				index[id] = len(list)
				toDo = append(toDo, id)
				list = append(list, u8Facts(t, c, id, req, rollup, now))
			}
			views, waits := todoview.ViewsAndWaits(list, now)
			var taskCounts assistantwire.TaskListCounts
			for _, id := range toDo {
				req := reqs[id]
				idx := index[id]
				facts := &list[idx]
				view := views[idx]
				summary := SummaryAt(manager, facts, view, waits[idx], false, now)
				needsBefore := summary.Phase == assistantwire.CoreTaskPhaseNeedsYou
				if req.Cardless || req.Slot == "dock" {
					// Before ApplyPipelineAttention the plain task is not needs_you; the pipeline folds it in.
					if needsBefore {
						t.Errorf("%s %s: plain cardless pipeline task already reads needs_you before ApplyPipelineAttention", c.Name, id)
					}
					ApplyPipelineAttention(&summary, u8PipelineSummary())
					if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou || summary.Needs == nil || summary.Needs.Kind != assistantwire.CoreTaskNeedsKindDecision {
						t.Errorf("%s %s: ApplyPipelineAttention did not fold the pipeline into needs_you/decision: %+v", c.Name, id, summary)
					}
					if c.Expected.Requests[id].TotalCount != 1 {
						t.Errorf("%s %s: corpus expects the cardless pipeline counted once", c.Name, id)
					}
				} else {
					switch c.Name {
					case "supervised_failed_start_suppressed", "quiet_task_supervisor_routing":
						if id == "r1" && req.Phase == "supervisor_held" {
							if summary.Phase == assistantwire.CoreTaskPhaseNeedsYou {
								t.Errorf("%s %s: supervised failed start reads needs_you in Core TaskSummary: %+v", c.Name, id, summary)
							}
							if summary.Phase != assistantwire.CoreTaskPhaseIdle || summary.Idle == nil || summary.Idle.Reason != assistantwire.CoreTaskIdleReasonStartFailed {
								t.Errorf("%s %s: supervised failed start Core phase = %s idle=%+v, want idle/start_failed", c.Name, id, summary.Phase, summary.Idle)
							}
						}
					case "supervised_interruption_handoff_suppressed":
						if id == "r1" {
							if summary.Phase == assistantwire.CoreTaskPhaseNeedsYou {
								t.Errorf("%s %s: supervised interruption reads needs_you in Core TaskSummary", c.Name, id)
							}
							if summary.Phase != assistantwire.CoreTaskPhaseWorking {
								t.Errorf("%s %s: supervised interruption Core phase = %s, want working", c.Name, id, summary.Phase)
							}
						}
					case "unsupervised_failed_start_counted":
						if id == "r1" {
							if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou || summary.Needs == nil || summary.Needs.Kind != assistantwire.CoreTaskNeedsKindRetry {
								t.Errorf("%s %s: unsupervised failed start Core = %+v, want needs_you/retry", c.Name, id, summary)
							}
						}
					case "superseded_replacement_suppressed":
						if id == "r1" {
							if summary.Phase != assistantwire.CoreTaskPhaseDone || summary.FailedStartSuperseded != assistantwire.FailedStartSupersededTrue {
								t.Errorf("%s %s: superseded failed start Core = %+v, want done/superseded", c.Name, id, summary)
							}
						}
					case "parent_parked_child_action_visible":
						if id == "r1" {
							if summary.Phase != assistantwire.CoreTaskPhaseWaiting {
								t.Errorf("%s r1: parked parent Core phase = %s, want waiting", c.Name, summary.Phase)
							}
						} else if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou {
							t.Errorf("%s r2: child of parked parent Core phase = %s, want needs_you", c.Name, summary.Phase)
						}
					case "parent_waiting_child_action_once":
						if id == "r1" && summary.Phase != assistantwire.CoreTaskPhaseNeedsYou {
							t.Errorf("%s r1: waiting parent Core phase = %s, want needs_you", c.Name, summary.Phase)
						}
					case "can_wait_suppressed":
						if id == "r1" {
							// Pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT: the server's canonical projections count the Can wait
							// decision; the corpus target keeps it listed-not-counted.
							if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou {
								t.Errorf("%s r1: can_wait Core phase = %s, want needs_you (pinned drift)", c.Name, summary.Phase)
							}
							if exp := c.Expected.Requests[id]; exp.TotalCount != 0 || !exp.ListedNotCounted {
								t.Errorf("%s r1: corpus target changed: %+v", c.Name, exp)
							}
						}
					case "archived_suppressed_not_listed":
						if id == "r1" && summary.Phase == assistantwire.CoreTaskPhaseNeedsYou {
							t.Errorf("%s r1: archived run must not read needs_you: %+v", c.Name, summary)
						}
					case "dismissed_decision_suppressed", "later_deferred_suppressed":
						if id == "r1" && summary.Phase == assistantwire.CoreTaskPhaseNeedsYou {
							t.Errorf("%s r1: %s decision must not read needs_you: %+v", c.Name, req.Phase, summary)
						}
					}
					// Generic owner-attention expectations by phase.
					exp := c.Expected.Requests[id]
					if req.QuietTask && req.Phase == "active" {
						if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou || !summary.Quiet {
							t.Errorf("%s: quiet task Core summary = %+v, want needs_you with Quiet=true", c.Name, summary)
						}
					}
					if req.Phase == "active" && !exp.Suppressed && req.Visibility != "archived" && req.Visibility != "muted" {
						if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou {
							t.Errorf("%s %s: active owner request Core phase = %s, want needs_you", c.Name, id, summary.Phase)
						}
					}
					if exp.Suppressed && c.Name != "can_wait_suppressed" && summary.Phase == assistantwire.CoreTaskPhaseNeedsYou {
						t.Errorf("%s %s: suppressed phase %s reads needs_you in Core TaskSummary", c.Name, id, req.Phase)
					}
				}
				Count(&taskCounts, summary.Phase)
				if summary.PartOf != "" && rollup != "none" && id == "r2" {
					if string(summary.PartOf) != "todo_r1" {
						t.Errorf("%s: child PartOf = %q, want todo_r1", c.Name, summary.PartOf)
					}
				}
			}
			// Core list count conservation: every row lands in exactly one of open/closed, and needs_you counts the
			// needs_you and pending_review phases.
			if taskCounts.Open+taskCounts.Closed != len(toDo) {
				t.Errorf("%s: Core counts open+closed = %d, rows = %d", c.Name, taskCounts.Open+taskCounts.Closed, len(toDo))
			}
		})
	}
}

// TestU8ApplyPipelineAttentionCharacterization pins ApplyPipelineAttention's rules: an owner_action_required
// pipeline folds an open non-needs_you task into needs_you (decision, or retry for failed/interrupted), leaves
// done/cancelled and already-needs_you rows alone, and ignores a pipeline without the owner flag.
func TestU8ApplyPipelineAttentionCharacterization(t *testing.T) {
	yes, no := true, false
	base := assistantwire.TaskSummary{ID: "t", Phase: assistantwire.CoreTaskPhaseIdle}
	cases := []struct {
		name string
		task assistantwire.TaskSummary
		rp   *assistantwire.RolePipelineSummary
		want assistantwire.CoreTaskPhase
		kind assistantwire.CoreTaskNeedsKind
	}{
		{"nil pipeline", base, nil, assistantwire.CoreTaskPhaseIdle, ""},
		{"owner action false", base, &assistantwire.RolePipelineSummary{OwnerActionRequired: &no}, assistantwire.CoreTaskPhaseIdle, ""},
		{"needs_user decision", base, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateNeedsUser}, assistantwire.CoreTaskPhaseNeedsYou, assistantwire.CoreTaskNeedsKindDecision},
		{"blocked decision", base, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateBlocked}, assistantwire.CoreTaskPhaseNeedsYou, assistantwire.CoreTaskNeedsKindDecision},
		{"failed retry", base, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateFailed}, assistantwire.CoreTaskPhaseNeedsYou, assistantwire.CoreTaskNeedsKindRetry},
		{"interrupted retry", base, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateInterrupted}, assistantwire.CoreTaskPhaseNeedsYou, assistantwire.CoreTaskNeedsKindRetry},
		{"done stays done", assistantwire.TaskSummary{ID: "t", Phase: assistantwire.CoreTaskPhaseDone}, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateNeedsUser}, assistantwire.CoreTaskPhaseDone, ""},
		{"cancelled stays cancelled", assistantwire.TaskSummary{ID: "t", Phase: assistantwire.CoreTaskPhaseCancelled}, &assistantwire.RolePipelineSummary{OwnerActionRequired: &yes, EffectiveState: assistantwire.RolePipelineEffectiveStateNeedsUser}, assistantwire.CoreTaskPhaseCancelled, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := tc.task
			ApplyPipelineAttention(&task, tc.rp)
			if task.Phase != tc.want {
				t.Errorf("phase = %s, want %s", task.Phase, tc.want)
			}
			if tc.kind != "" {
				if task.Needs == nil || task.Needs.Kind != tc.kind {
					t.Errorf("needs = %+v, want kind %s", task.Needs, tc.kind)
				}
			}
		})
	}
}
