package needsyoutest

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// The U8 needs-you cross-surface conservation contract (spec/fixtures/needs-you/u8/README.md) is the shared
// cross-client corpus. This harness drives the real server production paths for all 24 scenarios:
//
//   - todo/projection: the to-do list's canonical View/Views/Counts/VisitRows, reached through the manager's
//     listedTodos + todoProjectionOf read path;
//   - task/projection: the flat Core TaskSummary (SummaryAt) and ApplyPipelineAttention for cardless pipelines;
//   - direction_tree: the legacy direction tree built by Service.directionTree, including its carried-child rollup;
//   - counts_view: the counts view (fleetcountadapt.Fleet.View, tray teller CountsTracker) and its generation fence.
//
// The server has three documented known_differences in the corpus: two U8-P1-2-DIRECTION-TREE marks (cardless
// pipelines folded into Core TaskSummary but missed by the direction tree) and one U8-P1-4-SERVER-COUNTS-CAN-WAIT
// mark (the to-do projection counts a Can wait decision). Those three are asserted to equal the corpus' `replace`
// values and to differ from the corpus target, so a later server fix flips them cleanly. Every other scenario is
// asserted against the corpus expectation (with derived aggregates recomputed from the server counts); the
// client-only presentation cases (Web sidebar overflow, optional inbox field, unknown counts view) assert the
// server-side portion of the contract explicitly and never skip.

// Server seeds a server with case c as its events left it (state) and reads it back.
type Server func(t *testing.T, c Case, state *Replay) Reading

// ServerContract drives every one of the 24 shared U8 scenarios through the real server
// production functions and asserts the corpus expectation with the documented server known differences pinned.
func ServerContract(t *testing.T, path string, server Server) {
	doc := readCorpus(t, path)
	if len(doc.Cases) != 24 {
		t.Fatalf("corpus has %d cases, want 24", len(doc.Cases))
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			// Checkpoints in event order, then the final state.
			for i, ev := range c.Events {
				if ev.Checkpoint == "" {
					continue
				}
				cp, ok := c.Expected.Checkpoints[ev.Checkpoint]
				if !ok {
					t.Fatalf("no expected checkpoint %q", ev.Checkpoint)
				}
				state := replayAt(t, c, i)
				w := server(t, c, state)
				obs := observe(t, c, state, w)
				want := checkpointDocument(t, c, cp, state)
				compareCheckpoint(t, c.Name, c.Name+" checkpoint "+ev.Checkpoint, obs, want)
			}
			state := replayAt(t, c, len(c.Events)-1)
			if state.converged() != c.Expected.Converged {
				t.Fatalf("%s: replay converged=%v, want %v", c.Name, state.converged(), c.Expected.Converged)
			}
			w := server(t, c, state)
			obs := observe(t, c, state, w)
			if obs.Converged != c.Expected.Converged {
				t.Errorf("%s: observed converged=%v, want %v", c.Name, obs.Converged, c.Expected.Converged)
			}
			want := expectedDocument(t, c, state)
			compareObservedToExpected(t, c.Name, c.Name, obs, want)
			assertCaseClauses(t, c, state, w, obs, server)
		})
	}
}

// KnownDifferencePins pins all three server known_differences against the real server outputs:
// each replace value must equal what the server produces today and differ from the corpus target.
func KnownDifferencePins(t *testing.T, path string, server Server) {
	doc := readCorpus(t, path)
	pinned := 0
	for _, c := range doc.Cases {
		replaced := serverReplace(c)
		if len(replaced) == 0 {
			continue
		}
		pinned++
		state := replayAt(t, c, len(c.Events)-1)
		w := server(t, c, state)
		obs := observe(t, c, state, w)
		raw := toMap(t, c.Expected)
		for path, want := range replaced {
			got := observedPath(obs, path)
			if !jsonEqual(got, want) {
				t.Errorf("%s %s: server produces %v, corpus replace %v", c.Name, path, got, want)
			}
			target := getPath(raw, path)
			if target == nil {
				t.Errorf("%s %s: replace path missing from expected", c.Name, path)
				continue
			}
			if jsonEqual(target, want) {
				t.Errorf("%s %s: replace %v equals the corpus target; the mark changes nothing", c.Name, path, want)
			}
		}
		for _, mark := range c.KnownDifferences {
			if mark.Client != "server" {
				continue
			}
			switch mark.Decision {
			case "U8-P1-2-DIRECTION-TREE":
				r1 := obs.Requests["r1"]
				if r1.CorePhase != string(assistantwire.CoreTaskPhaseNeedsYou) {
					t.Errorf("%s: U8-P1-2-DIRECTION-TREE expects Core TaskSummary needs_you, got %s", c.Name, r1.CorePhase)
				}
				if r1.TreeState == treeNeedsYou {
					t.Errorf("%s: direction tree now counts the cardless pipeline; flip the mark", c.Name)
				}
			case "U8-P1-4-SERVER-COUNTS-CAN-WAIT":
				r1 := obs.Requests["r1"]
				if r1.ViewReason != string(assistantwire.TodoReasonCanWait) || r1.ViewSection != string(assistantwire.TodoListSectionNeedsYou) {
					t.Errorf("%s: can_wait row = %s/%s", c.Name, r1.ViewSection, r1.ViewReason)
				}
				if r1.TotalCount != 1 {
					t.Errorf("%s: can_wait count = %d, want 1 (pinned drift)", c.Name, r1.TotalCount)
				}
			default:
				t.Errorf("%s: unhandled server known difference decision %q", c.Name, mark.Decision)
			}
		}
	}
	if pinned != 3 {
		t.Fatalf("pinned %d server known-difference cases, want 3", pinned)
	}
}

// ClientOnlyCases explicitly asserts the server-side portion of the client-only U8 scenarios
// without t.Skip: Web sidebar overflow, Apple optional inbox field, and unknown counts view.
func ClientOnlyCases(t *testing.T, path string, server Server) {
	for _, name := range []string{
		"overflow_visibility_header_not_counted",
		"unknown_count_remains_unknown",
		"optional_field_absent_counts_stay_available",
	} {
		t.Run(name, func(t *testing.T) {
			c := caseByName(t, path, name)
			for _, mark := range c.KnownDifferences {
				if mark.Client == "server" {
					t.Fatalf("%s carries an unexpected server known difference %q", name, mark.Decision)
				}
			}
			state := replayAt(t, c, len(c.Events)-1)
			w := server(t, c, state)
			obs := observe(t, c, state, w)
			if !obs.Converged {
				t.Errorf("%s: replay did not converge", name)
			}
			// The server canonical projection counts every active owner request (conservation), independent of the
			// client-only presentation rules.
			switch name {
			case "overflow_visibility_header_not_counted":
				if obs.Requests["r1"].ServerCount != true || obs.Requests["r2"].ServerCount != true {
					t.Errorf("server canonical counts: r1=%v r2=%v, want both counted", obs.Requests["r1"].ServerCount, obs.Requests["r2"].ServerCount)
				}
				if obs.LegacyTree != 2 {
					t.Errorf("server direction tree total = %d, want 2", obs.LegacyTree)
				}
			case "unknown_count_remains_unknown":
				view := w.badgeView(t, opt.None[assistantwire.TodoCounts]())
				if view.Counts.TodosNeedsYou != nil {
					t.Errorf("todos_needs_you must stay unknown (absent): %+v", view.Counts.TodosNeedsYou)
				}
				if view.Counts.AgentsNeedsYou == nil {
					t.Errorf("agents_needs_you must stay available when todos_needs_you is unknown")
				}
			case "optional_field_absent_counts_stay_available":
				view := w.optionalCountsView(t)
				if view.Counts.AgentsNeedsYou == nil || view.Counts.AgentsNeedsYou.N != 2 {
					t.Errorf("required agents_needs_you = %+v, want n=2", view.Counts.AgentsNeedsYou)
				}
				raw, _ := json.Marshal(view)
				if strings.Contains(string(raw), "inbox_unread") {
					t.Errorf("optional inbox_unread unexpectedly present: %s", raw)
				}
				if view.Counts.TodosNeedsYou != nil {
					t.Errorf("todos_needs_you must stay absent until counted")
				}
			}
		})
	}
}

// assertDirectionTree reads the real Service.directionTree TreeByDir counts for every scenario and compares them
// with the corpus d1_tree target (with any pinned server replacement applied). The parent_parked scenario has an
// un-marked legacy todoCarriedByParent drift and is asserted explicitly.
func assertDirectionTree(t *testing.T, c Case, state *Replay, obs observed) {
	t.Helper()
	rawReqs := toMap(t, c.Expected)["requests"].(map[string]any)
	replace := serverReplace(c)
	wantD1 := 0
	for id, req := range state.Reqs {
		r := rawReqs[id].(map[string]any)
		want := intOf(r["counts"].(map[string]any)["d1_tree"])
		if v, ok := replace["requests."+id+".counts.d1_tree"]; ok {
			want = intOf(v)
		}
		if req.Owner == "d1" {
			wantD1 += want
		} else if want != 0 {
			t.Errorf("%s: main-scoped request %s expects d1_tree %d, want 0", c.Name, id, want)
		}
	}
	if c.Name == "parent_parked_child_action_visible" {
		// Un-marked legacy todoCarriedByParent parked-parent drift characterization (for PR 3 to converge): the
		// real direction tree still carries the child under the canonical parked parent, so both directions and
		// the legacy tree total read 0, while the real to-do projection counts the child once and cases.json
		// expects d1_tree == 1 for r2 with no server known_differences mark yet.
		if obs.TreeByDir["conv_lead_a"] != 0 || obs.TreeByDir["conv_main"] != 0 || obs.LegacyTree != 0 {
			t.Errorf("%s: real direction tree TreeByDir=%v legacyTotal=%d, want conv_lead_a=0 conv_main=0 legacy=0 (legacy todoCarriedByParent parked-parent drift)",
				c.Name, obs.TreeByDir, obs.LegacyTree)
		}
		if wantD1 != 1 {
			t.Errorf("%s: cases.json d1_tree target = %d, want 1", c.Name, wantD1)
		}
		if obs.ProjectionNeedsYou != 1 {
			t.Errorf("%s: real todo/projection Counts.NeedsYou = %d, want 1", c.Name, obs.ProjectionNeedsYou)
		}
		if r2 := obs.Requests["r2"]; r2.ViewSection != string(assistantwire.TodoListSectionNeedsYou) || !r2.ServerCount || r2.TotalCount != 1 || r2.Carried {
			t.Errorf("%s: real todo/projection child row = %+v, want needs_you counted once and not carried", c.Name, r2)
		}
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				t.Errorf("%s: parent_parked carries server known difference %q; the drift is un-marked for PR 3", c.Name, mark.Decision)
			}
		}
		return
	}
	if got := obs.TreeByDir["conv_lead_a"]; got != wantD1 {
		t.Errorf("%s: real direction tree TreeByDir[conv_lead_a] = %d, cases.json d1_tree target = %d", c.Name, got, wantD1)
	}
}

// assertCaseClauses adds the explicit server-side clause assertions for each scenario on top of the summary
// comparison, including the three pinned known differences and the client-only cases' server portions.
func assertCaseClauses(t *testing.T, c Case, state *Replay, w Reading, obs observed, server Server) {
	t.Helper()
	replace := serverReplace(c)
	raw := toMap(t, c.Expected)
	assertDirectionTree(t, c, state, obs)
	switch c.Name {
	case "supervised_failed_start_suppressed":
		r1 := obs.Requests["r1"]
		if r1.ViewSection != string(assistantwire.TodoListSectionWorking) || r1.ViewReason != string(assistantwire.TodoReasonPersonaWorking) {
			t.Errorf("supervised failed start view = %s/%s, want working/persona_working", r1.ViewSection, r1.ViewReason)
		}
		if r1.CorePhase == string(assistantwire.CoreTaskPhaseNeedsYou) || r1.TotalCount != 0 || r1.Listed {
			t.Errorf("supervised failed start must count nowhere: %+v", r1)
		}
	case "supervised_interruption_handoff_suppressed":
		r1 := obs.Requests["r1"]
		if r1.ViewSection != string(assistantwire.TodoListSectionWorking) || r1.ViewReason != string(assistantwire.TodoReasonPersonaWorking) {
			t.Errorf("supervised interruption view = %s/%s, want working/persona_working", r1.ViewSection, r1.ViewReason)
		}
		if r1.TotalCount != 0 || r1.Listed || !r1.Suppressed {
			t.Errorf("supervised interruption handoff must be suppressed: %+v", r1)
		}
	case "unsupervised_failed_start_counted":
		r1 := obs.Requests["r1"]
		if r1.ViewSection != string(assistantwire.TodoListSectionNeedsYou) || r1.ViewReason != string(assistantwire.TodoReasonFailedStart) {
			t.Errorf("unsupervised failed start view = %s/%s, want needs_you/failed_start", r1.ViewSection, r1.ViewReason)
		}
		if r1.TotalCount != 1 || !r1.Listed {
			t.Errorf("unsupervised failed start must count once: %+v", r1)
		}
	case "superseded_replacement_suppressed":
		r1 := obs.Requests["r1"]
		if r1.ViewPhase != string(assistantwire.TodoPhaseDone) || r1.TotalCount != 0 || r1.Listed {
			t.Errorf("superseded failed start must be closed and uncounted: %+v", r1)
		}
		if r2 := obs.Requests["r2"]; r2.TotalCount != 1 || !r2.Listed {
			t.Errorf("active replacement must count once: %+v", r2)
		}
	case "cardless_pipeline_owner_action_dock_view", "cardless_pipeline_owns_dock_slot":
		// Pinned U8-P1-2-DIRECTION-TREE: Core TaskSummary folds the cardless pipeline into needs_you, while the
		// legacy direction tree (the visible section header) reads only the todo view's NeedsYou section and misses it.
		r1 := obs.Requests["r1"]
		if r1.CorePhase != string(assistantwire.CoreTaskPhaseNeedsYou) {
			t.Errorf("Core TaskSummary phase = %s, want needs_you after ApplyPipelineAttention", r1.CorePhase)
		}
		if r1.TreeState == treeNeedsYou {
			t.Errorf("direction tree counted the cardless pipeline task as needs_you; the pinned U8-P1-2-DIRECTION-TREE drift is gone")
		}
		if obs.SurfaceTotals["section_header"] != 1 {
			t.Errorf("direction tree total = %d, want 1 (the corpus replace value)", obs.SurfaceTotals["section_header"])
		}
		if want := intOf(raw["surface_totals"].(map[string]any)["section_header"]); obs.SurfaceTotals["section_header"] == want {
			t.Errorf("server section_header = %d equals the corpus target %d; the U8-P1-2-DIRECTION-TREE pin is stale", obs.SurfaceTotals["section_header"], want)
		}
		if v, ok := replace["surface_totals.section_header"]; !ok || intOf(v) != obs.SurfaceTotals["section_header"] {
			t.Errorf("server section_header = %d, replace = %v", obs.SurfaceTotals["section_header"], replace["surface_totals.section_header"])
		}
		// The pipeline dock owns or views the same slot; the dock is never additive.
		if c.Name == "cardless_pipeline_owns_dock_slot" {
			if r1.Counts["dock"] != 1 || r1.Counts["main_tray"] != 0 || r1.Counts["main_badge"] != 0 {
				t.Errorf("dock-owning pipeline counts = %v, want dock=1 only", r1.Counts)
			}
		} else {
			if r1.Counts["main_tray"] != 1 || r1.Counts["dock"] != 0 {
				t.Errorf("dock-view pipeline counts = %v, want main_tray=1, dock=0", r1.Counts)
			}
		}
	case "parent_waiting_child_action_once":
		r1, r2 := obs.Requests["r1"], obs.Requests["r2"]
		if r1.TotalCount != 1 || !r1.Listed || r2.TotalCount != 0 || r2.Listed {
			t.Errorf("parent_waiting: parent=%+v child=%+v, want parent once, child carried", r1, r2)
		}
		if r1.TreeState != treeNeedsYou || r2.TreeState == treeNeedsYou {
			t.Errorf("parent_waiting tree states: parent=%s child=%s, want parent needs_you, child carried", r1.TreeState, r2.TreeState)
		}
		if !r2.Carried || r1.StepsTotal == 0 {
			t.Errorf("parent_waiting production carry: child carried=%v parent steps=%d, want carried with parent step rollup", r2.Carried, r1.StepsTotal)
		}
	case "parent_parked_child_action_visible":
		r1, r2 := obs.Requests["r1"], obs.Requests["r2"]
		if r1.ViewPhase != string(assistantwire.TodoPhaseWaiting) || r1.TotalCount != 0 || r1.Listed {
			t.Errorf("parked parent must be waiting and uncounted: %+v", r1)
		}
		if r1.CorePhase != string(assistantwire.CoreTaskPhaseWaiting) {
			t.Errorf("parked parent Core phase = %s, want waiting", r1.CorePhase)
		}
		if r2.ViewSection != string(assistantwire.TodoListSectionNeedsYou) || r2.TotalCount != 1 || !r2.Listed {
			t.Errorf("parked parent's child action must surface on its own row: %+v", r2)
		}
		if r2.CorePhase != string(assistantwire.CoreTaskPhaseNeedsYou) {
			t.Errorf("child Core phase = %s, want needs_you", r2.CorePhase)
		}
		if obs.Totals["counted"] != 1 {
			t.Errorf("parent-child pair counted %d times, want once", obs.Totals["counted"])
		}
		if r2.Carried || r1.StepsTotal == 0 {
			t.Errorf("parent_parked production carry: child carried=%v parent steps=%d, want not carried with parent step rollup", r2.Carried, r1.StepsTotal)
		}
		// Characterization of the legacy direction tree: its todoCarriedByParent does not mirror the canonical
		// exception of projection.Counts' carried(), so it still carries the child under the parked parent (0).
		// The corpus carries no server mark for this; recorded here so PR 3 can align the tree if desired.
		if obs.LegacyTree != 0 {
			t.Errorf("legacy direction tree total = %d, want 0 (characterized carried-child gap)", obs.LegacyTree)
		}
		if got := obs.TreeByDir["conv_main"]; got != 0 {
			t.Errorf("parked parent's direction needs_you = %d, want 0", got)
		}
		if got := obs.TreeByDir["conv_lead_a"]; got != 0 {
			t.Errorf("parked child's direction needs_you = %d, want 0 (un-marked legacy todoCarriedByParent drift)", got)
		}
	case "briefing_held_suppressed":
		r1 := obs.Requests["r1"]
		if !r1.Listed || !r1.ListedNotCounted || r1.TotalCount != 0 || !r1.Suppressed {
			t.Errorf("briefing-held row must be listed-not-counted: %+v", r1)
		}
		if why := obs.BadgeHeld["agent:mac/"+w.Sessions["r1"]]; why != "held" {
			t.Errorf("briefing-held question badge reason = %q, want held", why)
		}
	case "can_wait_suppressed":
		// Pinned U8-P1-4-SERVER-COUNTS-CAN-WAIT: the to-do projection places the Can wait decision in NeedsYou
		// and Counts adds every NeedsYou row as counted.
		r1 := obs.Requests["r1"]
		if r1.ViewSection != string(assistantwire.TodoListSectionNeedsYou) || r1.ViewReason != string(assistantwire.TodoReasonCanWait) {
			t.Errorf("can_wait view = %s/%s, want needs_you/can_wait", r1.ViewSection, r1.ViewReason)
		}
		if r1.TotalCount != 1 || r1.Counts["main_tray"] != 1 || r1.ListedNotCounted {
			t.Errorf("can_wait server count = %+v, want counted once (pinned drift)", r1)
		}
		if obs.SurfaceTotals["section_header"] != 2 || obs.Totals["listed_not_counted"] != 0 {
			t.Errorf("can_wait server totals: section_header=%d listed_not_counted=%d, want 2/0 (pinned drift)", obs.SurfaceTotals["section_header"], obs.Totals["listed_not_counted"])
		}
		if want := intOf(raw["requests"].(map[string]any)["r1"].(map[string]any)["total_count"]); r1.TotalCount == want {
			t.Errorf("server can_wait total_count = %d equals the corpus target %d; the U8-P1-4-SERVER-COUNTS-CAN-WAIT pin is stale", r1.TotalCount, want)
		}
	case "dismissed_decision_suppressed", "later_deferred_suppressed":
		r1 := obs.Requests["r1"]
		if r1.Listed || r1.TotalCount != 0 || !r1.Suppressed {
			t.Errorf("%s: suppressed decision must not list or count: %+v", c.Name, r1)
		}
	case "overflow_visibility_header_not_counted":
		// Client-only (Web sidebar overflow): the canonical server projection still counts the overflow-hidden
		// request once, while the visible header excludes it.
		r1 := obs.Requests["r1"]
		if !r1.ServerCount || r1.ViewSection != string(assistantwire.TodoListSectionNeedsYou) {
			t.Errorf("overflow request must stay canonically counted by the server projection: %+v", r1)
		}
		if obs.LegacyTree != 2 {
			t.Errorf("server direction tree total = %d, want 2 (both active requests remain canonical)", obs.LegacyTree)
		}
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				t.Errorf("overflow case must carry no server known difference, found %q", mark.Decision)
			}
		}
	case "muted_listed_not_counted":
		r1 := obs.Requests["r1"]
		if !r1.Listed || !r1.ListedNotCounted || r1.TotalCount != 0 {
			t.Errorf("muted row must be listed-not-counted: %+v", r1)
		}
		if why := obs.BadgeHeld["agent:mac/"+w.Sessions["r1"]]; why != "muted" {
			t.Errorf("muted badge reason = %q, want muted", why)
		}
	case "archived_suppressed_not_listed":
		r1 := obs.Requests["r1"]
		if r1.Listed || r1.TotalCount != 0 || r1.ViewSection != string(assistantwire.TodoListSectionTodo) {
			t.Errorf("archived request must be unlisted and uncounted (archived run skipped): %+v", r1)
		}
	case "bot_home_listed_and_counted":
		r1 := obs.Requests["r1"]
		if !r1.Listed || r1.TotalCount != 1 || !r1.BotHome {
			t.Errorf("bot Home Chat must stay listed and counted once: %+v", r1)
		}
		if obs.BadgeBotHomes != 1 || obs.Totals["bot_homes"] != 1 {
			t.Errorf("bot_homes tally: badge=%d totals=%d, want 1/1", obs.BadgeBotHomes, obs.Totals["bot_homes"])
		}
	case "main_tray_and_badge_scope_partition":
		r1, r2 := obs.Requests["r1"], obs.Requests["r2"]
		if r1.Counts["main_tray"] != 1 || r1.Counts["main_badge"] != 0 || r2.Counts["main_badge"] != 1 || r2.Counts["main_tray"] != 0 {
			t.Errorf("main scope partition: r1=%v r2=%v, want one per slot", r1.Counts, r2.Counts)
		}
	case "main_and_direction_scope_disjoint":
		r1, r2 := obs.Requests["r1"], obs.Requests["r2"]
		if r1.Counts["main_tray"] != 1 || r1.Counts["d1_tree"] != 0 || r2.Counts["d1_tree"] != 1 || r2.Counts["main_tray"] != 0 {
			t.Errorf("scope disjointness: r1=%v r2=%v", r1.Counts, r2.Counts)
		}
		if obs.TreeByDir["conv_main"] != 1 || obs.TreeByDir["conv_lead_a"] != 1 {
			t.Errorf("direction tree by scope = %v, want main=1 d1=1", obs.TreeByDir)
		}
	case "quiet_task_supervisor_routing":
		r1 := obs.Requests["r1"]
		if r1.Listed || r1.TotalCount != 0 || !r1.Suppressed {
			t.Errorf("routed quiet task must be suppressed: %+v", r1)
		}
		if r1.ViewSection != string(assistantwire.TodoListSectionWorking) {
			t.Errorf("routed quiet task view section = %s, want working", r1.ViewSection)
		}
		// The active quiet checkpoint (before routing) is listed but uncounted.
		active := replayAt(t, c, 0)
		if active.Reqs["r1"].Phase != "active" {
			t.Fatalf("fixture: r1 phase at first checkpoint = %s, want active", active.Reqs["r1"].Phase)
		}
		aobs := observe(t, c, active, server(t, c, active))
		ar1 := aobs.Requests["r1"]
		if !ar1.Listed || !ar1.ListedNotCounted || ar1.TotalCount != 0 {
			t.Errorf("active quiet task must be listed-not-counted: %+v", ar1)
		}
	case "unknown_count_remains_unknown":
		// Client/counts-view availability: the manager's counts view leaves todos_needs_you out (unknown) until the
		// to-dos are counted, never 0, while the to-do projection still lists the row.
		r1 := obs.Requests["r1"]
		if r1.Listed != true || r1.Reported != "unknown" || r1.TotalCount != 0 {
			t.Errorf("unknown request: %+v, want listed with reported=unknown", r1)
		}
		var tracker traytell.CountsTracker
		if !tracker.Kept().IsNone() {
			t.Errorf("counts tracker reports a kept to-do count before the first count")
		}
		view := w.badgeView(t, opt.None[assistantwire.TodoCounts]())
		if view.Counts.TodosNeedsYou != nil || view.Totals.TodosNeedsYou != nil {
			t.Errorf("counts view has todos_needs_you before counting: %+v", view.Counts.TodosNeedsYou)
		}
		raw, _ := json.Marshal(view)
		if strings.Contains(string(raw), "todos_needs_you") {
			t.Errorf("unknown todos_needs_you must be absent, not collapsed to 0: %s", raw)
		}
		if w.Kinds["r1"] != KindTodo {
			t.Errorf("fixture: r1 must be a to-do request")
		}
		if !r1.ServerCount {
			t.Errorf("the to-do projection still canonically counts r1; only the counts view is unknown")
		}
	case "optional_field_absent_counts_stay_available":
		// Client-only counts-view availability: the required agents_needs_you stays available while the optional
		// inbox_unread is absent (the server has no Inbox count in the view yet).
		for _, mark := range c.KnownDifferences {
			if mark.Client == "server" {
				t.Errorf("optional-field case must carry no server known difference, found %q", mark.Decision)
			}
		}
		view := w.optionalCountsView(t)
		if view.Counts.AgentsNeedsYou == nil || view.Counts.AgentsNeedsYou.N != 2 || view.Totals == nil || view.Totals.AgentsNeedsYou == nil || *view.Totals.AgentsNeedsYou != 2 {
			t.Errorf("required agents_needs_you missing or wrong: %+v", view.Counts.AgentsNeedsYou)
		}
		raw, _ := json.Marshal(view)
		if strings.Contains(string(raw), "inbox_unread") {
			t.Errorf("optional inbox_unread must be absent from the server counts view: %s", raw)
		}
		wantCV := c.Expected.CountsView
		if wantCV == nil || wantCV.Available["agents_needs_you"] != 2 || !slices.Equal(wantCV.Unavailable, []string{"inbox_unread"}) {
			t.Errorf("corpus counts_view expectation changed: %+v", wantCV)
		}
	case "stale_snapshot_generation_fenced", "stale_push_generation_fenced":
		r1 := obs.Requests["r1"]
		if r1.Phase != "dismissed" || r1.ClientView != "dismissed" || r1.TotalCount != 0 {
			t.Errorf("%s: stale snapshot/push resurrected r1: %+v", c.Name, r1)
		}
		if !obs.Converged {
			t.Errorf("%s: expected convergence after fencing", c.Name)
		}
	case "push_snapshot_converges":
		if !obs.Converged || obs.Requests["r1"].ClientView != "active" {
			t.Errorf("fresh push did not converge: %+v", obs.Requests["r1"])
		}
	}
}
