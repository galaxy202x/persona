// Package needsyoutest is the server's half of the U8 needs-you contract (spec/fixtures/needs-you/u8/README.md): the
// shared corpus and its replay, the documents it expects, and the assertions and random properties a server reading is
// held to. A test hands it a function that seeds a server and reads it back (Reading); the assistant root package's
// u8_contract_test.go does that over the whole Service.
//
//persona:layer testkit
package needsyoutest

import (
	"encoding/json"
	"os"
	"testing"
)

// Corpus is the shared corpus file.
type Corpus struct {
	Version int    `json:"version"`
	Cases   []Case `json:"cases"`
}

// Case is one scenario of the corpus.
type Case struct {
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Contract         []string    `json:"contract"`
	Initial          Initial     `json:"initial"`
	Events           []Event     `json:"events"`
	Expected         Expected    `json:"expected"`
	KnownDifferences []KnownDiff `json:"known_differences"`
	Source           []string    `json:"source"`
}

type Initial struct {
	Requests          []Request         `json:"requests"`
	Rollup            string            `json:"rollup"`
	Generation        int               `json:"generation"`
	AppliedGeneration int               `json:"applied_generation"`
	ClientView        map[string]string `json:"client_view"`
	PendingReads      []int             `json:"pending_reads"`
	Fenced            map[string]bool   `json:"fenced"`
	CountsView        *CountsViewInit   `json:"counts_view"`
}

// Request is one owner request of a scenario.
type Request struct {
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

type Event struct {
	Type       string          `json:"type"`
	Request    string          `json:"request"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	Action     string          `json:"action"`
	Generation int             `json:"generation"`
	Checkpoint string          `json:"checkpoint"`
}

type Expected struct {
	Converged     bool                       `json:"converged"`
	Requests      map[string]ExpectedRequest `json:"requests"`
	SurfaceTotals map[string]int             `json:"surface_totals"`
	Totals        map[string]int             `json:"totals"`
	Checkpoints   map[string]Checkpoint      `json:"checkpoints"`
	CountsView    *CountsViewExpected        `json:"counts_view"`
}

type ExpectedRequest struct {
	Phase            string         `json:"phase"`
	ClientView       string         `json:"client_view"`
	Listed           bool           `json:"listed"`
	ListedNotCounted bool           `json:"listed_not_counted"`
	Counts           map[string]int `json:"counts"`
	TotalCount       int            `json:"total_count"`
	HeaderCount      int            `json:"header_count"`
	Reported         any            `json:"reported"`
	Suppressed       bool           `json:"suppressed"`
	BotHome          bool           `json:"bot_home"`
}

type Checkpoint struct {
	Requests      map[string]map[string]any `json:"requests"`
	SurfaceTotals map[string]int            `json:"surface_totals"`
}

type CountsViewInit struct {
	Required []string       `json:"required"`
	Optional []string       `json:"optional"`
	Present  map[string]int `json:"present"`
}

type CountsViewExpected struct {
	Available   map[string]int `json:"available"`
	Unavailable []string       `json:"unavailable"`
}

type KnownDiff struct {
	Client   string         `json:"client"`
	Decision string         `json:"decision"`
	Why      string         `json:"why"`
	Source   []string       `json:"source"`
	Replace  map[string]any `json:"replace"`
}

var requiredCases = []string{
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

// The exact server known_differences in the shared corpus. PR 3 flips these when the server fixes land.
var serverKnownDifferences = map[string][]string{
	"cardless_pipeline_owner_action_dock_view": {"U8-P1-2-DIRECTION-TREE"},
	"cardless_pipeline_owns_dock_slot":         {"U8-P1-2-DIRECTION-TREE"},
	"can_wait_suppressed":                      {"U8-P1-4-SERVER-COUNTS-CAN-WAIT"},
}

func readCorpus(t *testing.T, path string) Corpus {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc Corpus
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc
}

func caseByName(t *testing.T, path, name string) Case {
	t.Helper()
	for _, c := range readCorpus(t, path).Cases {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("U8 corpus has no case %q", name)
	return Case{}
}
