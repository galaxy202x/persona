package inboxreconcile

// Rapid independent-oracle property tests for the inboxreconcile group state
// machine, cursor advancement, write-rollback boundaries, ownership and
// handoff gates (Refs #40625).
//
// Deterministic witnesses run outside rapid.Check and only touch witnessHits.
// Inside rapid.Check, genHits is incremented only after the real production
// branch result has been checked against the independent oracle. Each test
// owns its hit maps locally; no package-level state is shared and there are no
// skips or sleeps.

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type inboxRapidTB interface {
	Fatalf(format string, args ...any)
	Fatal(args ...any)
}

func inboxRapidRequireHits(t *testing.T, witnessHits, genHits map[string]int, names []string) {
	t.Helper()
	var missingWitness []string
	for _, name := range names {
		if witnessHits[name] == 0 {
			missingWitness = append(missingWitness, name)
		}
	}
	if len(missingWitness) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missingWitness, witnessHits)
	}
	if testing.Short() {
		return
	}
	var missingGen []string
	for _, name := range names {
		if genHits[name] == 0 {
			missingGen = append(missingGen, name)
		}
	}
	if len(missingGen) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missingGen, genHits)
	}
}

// ---------------------------------------------------------------------------
// Group state decisions and conservation
// ---------------------------------------------------------------------------

type inboxRapidReadCase struct {
	name                          string
	own, sugg, active, conv, twin bool
	follow, wake                  bool
	tier                          string
}

var inboxRapidReadDeck = []inboxRapidReadCase{
	{"own_action", true, false, false, true, true, false, false, "action"},
	{"suggestion_action", false, true, false, true, true, false, false, "action"},
	{"active_action", false, false, true, true, true, false, false, "action"},
	{"fyi_plain", false, false, false, true, true, false, false, "fyi"},
	{"noise_plain", false, false, false, true, true, false, false, "noise"},
	{"action_wake", false, false, false, true, true, false, false, "action"},
	{"untriaged_wake", false, false, false, true, true, false, false, ""},
	{"fyi_with_follow", false, false, false, true, true, true, false, "fyi"},
	{"noise_with_wake", false, false, false, true, true, false, true, "noise"},
	{"action_no_conv", false, false, false, false, true, false, false, "action"},
	{"unknown_tier", false, false, false, true, true, false, false, "unknown"},
}

func inboxRapidReadOracle(tc inboxRapidReadCase) string {
	switch {
	case tc.own || tc.sugg || tc.active:
		return "record_only"
	case (tc.tier == "fyi" || tc.tier == "noise") && !tc.follow && !tc.wake:
		return "file"
	case tc.conv && tc.twin && (tc.tier == "action" || tc.tier == ""):
		return "wake"
	default:
		return "record_only"
	}
}

func inboxRapidReadCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidReadCase) {
	want := inboxRapidReadOracle(tc)
	got := DecideGroupReadAction(tc.own, tc.sugg, tc.active, tc.conv, tc.twin, tc.follow, tc.wake, tc.tier).String()
	if got != want {
		tb.Fatalf("%s: DecideGroupReadAction = %q, want %q", tc.name, got, want)
	}
	switch {
	case tc.own:
		hits["read_own_or_self_replied"]++
	case tc.sugg:
		hits["read_pending_suggestion"]++
	case tc.active:
		hits["read_handling_active"]++
	case (tc.tier == "fyi" || tc.tier == "noise") && !tc.follow && !tc.wake:
		hits["read_file_fyi_noise"]++
	case tc.conv && tc.twin && (tc.tier == "action" || tc.tier == ""):
		hits["read_wake_action_untriaged"]++
	default:
		hits["read_fallback_record_only"]++
	}
	if (tc.tier == "fyi" || tc.tier == "noise") && tc.follow {
		hits["read_follow_guard"]++
	}
	if (tc.tier == "fyi" || tc.tier == "noise") && tc.wake {
		hits["read_pending_wake_guard"]++
	}
}

type inboxRapidRepliedCase struct {
	name                                     string
	hasSugg, replaceable, fyi, legacy, agent bool
}

var inboxRapidRepliedDeck = []inboxRapidRepliedCase{
	{"replaceable_reply_done", true, true, false, false, false},
	{"replaceable_reply_agent", true, true, false, false, true},
	{"no_suggestion_done", false, false, false, false, false},
	{"non_replaceable_done", true, false, false, false, false},
	{"non_replaceable_agent", true, false, false, false, true},
	{"fyi_conclusion_done", true, false, true, false, false},
	{"fyi_conclusion_agent", true, false, true, false, true},
	{"legacy_draft_done", false, false, false, true, false},
}

func inboxRapidRepliedCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidRepliedCase) {
	replaceable := !tc.hasSugg || tc.replaceable || tc.fyi || tc.legacy
	wantClear, wantFollow := replaceable, replaceable
	wantWaiting := replaceable && !tc.agent
	wantKeep := tc.agent
	wantDisarm := !replaceable
	got := DecideGroupRepliedAction(tc.hasSugg, tc.replaceable, tc.fyi, tc.legacy, tc.agent)
	if got.ClearSuggestion() != wantClear || got.SynthesizeFollow() != wantFollow ||
		got.SetWaiting() != wantWaiting || got.KeepAgent() != wantKeep ||
		got.DisarmAutoStart() != wantDisarm {
		tb.Fatalf("%s: DecideGroupRepliedAction = {clear:%v follow:%v waiting:%v keep:%v disarm:%v}, want {%v %v %v %v %v}",
			tc.name, got.ClearSuggestion(), got.SynthesizeFollow(), got.SetWaiting(),
			got.KeepAgent(), got.DisarmAutoStart(),
			wantClear, wantFollow, wantWaiting, wantKeep, wantDisarm)
	}
	switch {
	case !replaceable:
		hits["replied_non_replaceable_disarms"]++
	case tc.agent:
		hits["replied_replaceable_agent_keeps"]++
	default:
		hits["replied_replaceable_clears_waiting"]++
	}
	if tc.fyi {
		hits["replied_fyi_conclusion_clears"]++
	}
	if tc.legacy {
		hits["replied_legacy_draft_clears"]++
	}
}

type inboxRapidFollowCase struct {
	name          string
	manager       bool
	kind, outcome string
	handback      bool
	target        assistantwire.InboxFollowTargetKind
}

var inboxRapidFollowDeck = []inboxRapidFollowCase{
	{"empty_kind_keeps", true, "", "", false, ""},
	{"conclusion_fyi_clears", true, "conclusion", "fyi", false, ""},
	{"conclusion_done_clears", true, "conclusion", "done", false, assistantwire.FollowTargetCounterparty},
	{"todo_clears_default", true, "todo", "", false, ""},
	{"todo_preserves_task", true, "todo", "", false, assistantwire.FollowTargetTask},
	{"handoff_preserves_task", true, "handoff", "", false, assistantwire.FollowTargetTask},
	{"reply_handback_preserves", true, "reply", "", true, ""},
	{"handoff_turn_conclusion_fyi_keeps", false, "conclusion", "fyi", false, assistantwire.FollowTargetCounterparty},
	{"handoff_turn_conclusion_done_clears", false, "conclusion", "done", false, assistantwire.FollowTargetCounterparty},
}

func inboxRapidFollowOracle(tc inboxRapidFollowCase) bool {
	if tc.kind == "conclusion" && tc.outcome == "done" {
		return true
	}
	if !tc.manager {
		return false
	}
	if tc.kind == "conclusion" {
		return true
	}
	if tc.kind == "" || tc.handback {
		return false
	}
	return tc.target == "" || tc.target == assistantwire.FollowTargetCounterparty
}

func inboxRapidFollowCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidFollowCase) {
	want := inboxRapidFollowOracle(tc)
	if got := ShouldClearFollowOnSuggest(tc.manager, tc.kind, tc.outcome, tc.handback, tc.target); got != want {
		tb.Fatalf("%s: ShouldClearFollowOnSuggest = %v, want %v", tc.name, got, want)
	}
	switch {
	case tc.kind == "conclusion" && tc.outcome == "done":
		hits["follow_conclusion_done_clears"]++
	case !tc.manager:
		hits["follow_keeps_nonmanager"]++
	case tc.kind == "conclusion":
		hits["follow_manager_conclusion_clears"]++
	case tc.kind == "":
		hits["follow_keeps_empty_kind"]++
	case tc.handback:
		hits["follow_keeps_handback"]++
	case tc.target == assistantwire.FollowTargetTask:
		hits["follow_keeps_task_target"]++
	default:
		hits["follow_clears_default_or_counterparty"]++
	}
}

type inboxRapidSuggestCase struct {
	name     string
	kind     string
	handback bool
}

var inboxRapidSuggestDeck = []inboxRapidSuggestCase{
	{"empty_kind_keeps", "", false},
	{"reply_non_handback_kept", "reply", false},
	{"reply_handback_kept", "reply", true},
	{"todo_cleared", "todo", false},
	{"todo_handback_kept", "todo", true},
	{"handoff_cleared", "handoff", false},
	{"agent_cleared", "agent", false},
	{"conclusion_fyi_cleared", "conclusion", false},
	{"conclusion_handback_kept", "conclusion", true},
}

func inboxRapidSuggestCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidSuggestCase) {
	want := tc.kind != "" && tc.kind != "reply" && !tc.handback
	if got := ShouldClearSuggestionOnFollow(tc.kind, tc.handback); got != want {
		tb.Fatalf("%s: ShouldClearSuggestionOnFollow = %v, want %v", tc.name, got, want)
	}
	switch {
	case want:
		hits["suggest_clears_non_reply_non_handback"]++
	case tc.kind == "":
		hits["suggest_keeps_empty"]++
	case tc.kind == "reply":
		hits["suggest_keeps_reply"]++
	default:
		hits["suggest_keeps_handback"]++
	}
}

type inboxRapidSelfReplyCase struct {
	name                   string
	settled, replied, last string
	chain                  []string
}

var inboxRapidSelfReplyDeck = []inboxRapidSelfReplyCase{
	{"settled_match", "m10", "", "m10", nil},
	{"replied_match", "", "m10", "m10", nil},
	{"chain_match", "", "", "m10", []string{"m10"}},
	{"unmatched", "", "m09", "m10", []string{"m09"}},
}

func inboxRapidSelfReplyCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidSelfReplyCase) {
	posAfter := func(a, b string) bool { return a > b }
	hasChain := func(s string) bool { return s == "m10" }
	settledMatch := posAfter(tc.settled, "-1") && !posAfter(tc.last, tc.settled)
	repliedMatch := tc.replied != "" && tc.replied == tc.last
	chainMatch := false
	for _, s := range tc.chain {
		if hasChain(s) {
			chainMatch = true
			break
		}
	}
	want := settledMatch || repliedMatch || chainMatch
	if got := GroupStateHasSelfReply(tc.settled, tc.replied, tc.last, tc.chain, posAfter, hasChain); got != want {
		tb.Fatalf("%s: GroupStateHasSelfReply = %v, want %v", tc.name, got, want)
	}
	switch {
	case settledMatch:
		hits["selfreply_settled"]++
	case repliedMatch:
		hits["selfreply_replied"]++
	case chainMatch:
		hits["selfreply_chain"]++
	default:
		hits["selfreply_unmatched"]++
	}
}

func inboxRapidPartitionCheck(tb inboxRapidTB, hits map[string]int, items []string) {
	before := slices.Clone(items)
	rest, states := PartitionGroupStates(items, func(s string) bool {
		return len(s) >= 6 && s[:6] == "state-"
	})
	if !reflect.DeepEqual(items, before) {
		tb.Fatalf("PartitionGroupStates mutated input: %v -> %v", before, items)
	}
	var wantRest, wantStates []string
	for _, s := range items {
		if len(s) >= 6 && s[:6] == "state-" {
			wantStates = append(wantStates, s)
		} else {
			wantRest = append(wantRest, s)
		}
	}
	if !slices.Equal(rest, wantRest) || !slices.Equal(states, wantStates) {
		tb.Fatalf("PartitionGroupStates = (%v, %v), want (%v, %v)", rest, states, wantRest, wantStates)
	}
	if len(rest)+len(states) != len(items) {
		tb.Fatalf("PartitionGroupStates lost items: %d + %d != %d", len(rest), len(states), len(items))
	}
	switch {
	case len(items) == 0:
		hits["partition_empty"]++
	case len(states) == 0:
		hits["partition_all_rest"]++
	case len(rest) == 0:
		hits["partition_all_states"]++
	default:
		hits["partition_mixed"]++
	}
}

func inboxRapidBudgetOracle(fresh, candidates int) int {
	n := fresh
	if candidates+GroupNewMax < n {
		n = candidates + GroupNewMax
	}
	v := 256 + 48*fresh + 160*n
	if v < 1024 {
		return 1024
	}
	if v > 4096 {
		return 4096
	}
	return v
}

func inboxRapidBudgetCheck(tb inboxRapidTB, hits map[string]int, fresh, candidates int) {
	want := inboxRapidBudgetOracle(fresh, candidates)
	got := GroupOutputBudget(fresh, candidates)
	if got != want {
		tb.Fatalf("GroupOutputBudget(%d,%d) = %d, want %d", fresh, candidates, got, want)
	}
	if got < 1024 || got > 4096 {
		tb.Fatalf("GroupOutputBudget(%d,%d) = %d outside [1024,4096]", fresh, candidates, got)
	}
	switch got {
	case 1024:
		hits["budget_floor"]++
	case 4096:
		hits["budget_ceiling"]++
	default:
		hits["budget_mid"]++
	}
}

func TestRapidGroupStateConservationAndDecisions(t *testing.T) {
	required := []string{
		"read_own_or_self_replied", "read_pending_suggestion", "read_handling_active",
		"read_file_fyi_noise", "read_wake_action_untriaged", "read_fallback_record_only",
		"read_follow_guard", "read_pending_wake_guard",
		"replied_replaceable_clears_waiting", "replied_replaceable_agent_keeps",
		"replied_non_replaceable_disarms", "replied_fyi_conclusion_clears",
		"replied_legacy_draft_clears",
		"follow_conclusion_done_clears", "follow_manager_conclusion_clears",
		"follow_keeps_handback", "follow_keeps_nonmanager", "follow_keeps_empty_kind",
		"follow_keeps_task_target", "follow_clears_default_or_counterparty",
		"suggest_clears_non_reply_non_handback", "suggest_keeps_reply",
		"suggest_keeps_handback", "suggest_keeps_empty",
		"selfreply_settled", "selfreply_replied", "selfreply_chain", "selfreply_unmatched",
		"partition_empty", "partition_all_rest", "partition_all_states", "partition_mixed",
		"budget_floor", "budget_mid", "budget_ceiling",
	}
	witnessHits := map[string]int{}
	for _, tc := range inboxRapidReadDeck {
		inboxRapidReadCheck(t, witnessHits, tc)
	}
	for _, tc := range inboxRapidRepliedDeck {
		inboxRapidRepliedCheck(t, witnessHits, tc)
	}
	for _, tc := range inboxRapidFollowDeck {
		inboxRapidFollowCheck(t, witnessHits, tc)
	}
	for _, tc := range inboxRapidSuggestDeck {
		inboxRapidSuggestCheck(t, witnessHits, tc)
	}
	for _, tc := range inboxRapidSelfReplyDeck {
		inboxRapidSelfReplyCheck(t, witnessHits, tc)
	}
	inboxRapidPartitionCheck(t, witnessHits, nil)
	inboxRapidPartitionCheck(t, witnessHits, []string{"item-a", "item-b"})
	inboxRapidPartitionCheck(t, witnessHits, []string{"state-a", "state-b"})
	inboxRapidPartitionCheck(t, witnessHits, []string{"batch", "state-1", "ordinary", "state-2"})
	inboxRapidBudgetCheck(t, witnessHits, 0, 0)
	inboxRapidBudgetCheck(t, witnessHits, 8, 2)
	inboxRapidBudgetCheck(t, witnessHits, 100, 100)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(inboxRapidReadDeck)-1).Draw(rt, "readOffset")
		for i := range inboxRapidReadDeck {
			inboxRapidReadCheck(rt, genHits, inboxRapidReadDeck[(i+offset)%len(inboxRapidReadDeck)])
		}
		own := rapid.Bool().Draw(rt, "own")
		sugg := rapid.Bool().Draw(rt, "sugg")
		active := rapid.Bool().Draw(rt, "active")
		conv := rapid.Bool().Draw(rt, "conv")
		twin := rapid.Bool().Draw(rt, "twin")
		follow := rapid.Bool().Draw(rt, "follow")
		wake := rapid.Bool().Draw(rt, "wake")
		tier := rapid.SampledFrom([]string{"", "action", "fyi", "noise", "unknown"}).Draw(rt, "tier")
		inboxRapidReadCheck(rt, genHits, inboxRapidReadCase{
			name: "random_read", own: own, sugg: sugg, active: active,
			conv: conv, twin: twin, follow: follow, wake: wake, tier: tier,
		})

		offset = rapid.IntRange(0, len(inboxRapidRepliedDeck)-1).Draw(rt, "repliedOffset")
		for i := range inboxRapidRepliedDeck {
			inboxRapidRepliedCheck(rt, genHits, inboxRapidRepliedDeck[(i+offset)%len(inboxRapidRepliedDeck)])
		}
		inboxRapidRepliedCheck(rt, genHits, inboxRapidRepliedCase{
			name:        "random_replied",
			hasSugg:     rapid.Bool().Draw(rt, "hasSugg"),
			replaceable: rapid.Bool().Draw(rt, "replaceable"),
			fyi:         rapid.Bool().Draw(rt, "fyi"),
			legacy:      rapid.Bool().Draw(rt, "legacy"),
			agent:       rapid.Bool().Draw(rt, "agent"),
		})

		offset = rapid.IntRange(0, len(inboxRapidFollowDeck)-1).Draw(rt, "followOffset")
		for i := range inboxRapidFollowDeck {
			inboxRapidFollowCheck(rt, genHits, inboxRapidFollowDeck[(i+offset)%len(inboxRapidFollowDeck)])
		}
		inboxRapidFollowCheck(rt, genHits, inboxRapidFollowCase{
			name:     "random_follow",
			manager:  rapid.Bool().Draw(rt, "manager"),
			kind:     rapid.SampledFrom([]string{"", "conclusion", "todo", "handoff", "agent", "reply"}).Draw(rt, "kind"),
			outcome:  rapid.SampledFrom([]string{"", "done", "fyi"}).Draw(rt, "outcome"),
			handback: rapid.Bool().Draw(rt, "handback"),
			target: rapid.SampledFrom([]assistantwire.InboxFollowTargetKind{
				"", assistantwire.FollowTargetCounterparty,
				assistantwire.FollowTargetTask, assistantwire.FollowTargetExternalEntity,
			}).Draw(rt, "target"),
		})

		offset = rapid.IntRange(0, len(inboxRapidSuggestDeck)-1).Draw(rt, "suggestOffset")
		for i := range inboxRapidSuggestDeck {
			inboxRapidSuggestCheck(rt, genHits, inboxRapidSuggestDeck[(i+offset)%len(inboxRapidSuggestDeck)])
		}
		inboxRapidSuggestCheck(rt, genHits, inboxRapidSuggestCase{
			name:     "random_suggest",
			kind:     rapid.SampledFrom([]string{"", "reply", "todo", "handoff", "agent", "conclusion"}).Draw(rt, "suggestKind"),
			handback: rapid.Bool().Draw(rt, "suggestHandback"),
		})

		offset = rapid.IntRange(0, len(inboxRapidSelfReplyDeck)-1).Draw(rt, "selfOffset")
		for i := range inboxRapidSelfReplyDeck {
			inboxRapidSelfReplyCheck(rt, genHits, inboxRapidSelfReplyDeck[(i+offset)%len(inboxRapidSelfReplyDeck)])
		}
		inboxRapidSelfReplyCheck(rt, genHits, inboxRapidSelfReplyCase{
			name:    "random_selfreply",
			settled: rapid.SampledFrom([]string{"", "m10"}).Draw(rt, "settled"),
			replied: rapid.SampledFrom([]string{"", "m09", "m10"}).Draw(rt, "replied"),
			last:    rapid.SampledFrom([]string{"", "m09", "m10"}).Draw(rt, "last"),
			chain:   rapid.SliceOfN(rapid.SampledFrom([]string{"m09", "m10"}), 0, 2).Draw(rt, "chain"),
		})

		n := rapid.IntRange(0, 8).Draw(rt, "partitionLen")
		items := make([]string, n)
		for i := range items {
			if rapid.Bool().Draw(rt, "isState") {
				items[i] = "state-" + string(rune('a'+i))
			} else {
				items[i] = "item-" + string(rune('a'+i))
			}
		}
		inboxRapidPartitionCheck(rt, genHits, items)

		inboxRapidBudgetCheck(rt, genHits,
			rapid.IntRange(0, 120).Draw(rt, "fresh"),
			rapid.IntRange(0, 120).Draw(rt, "candidates"))
	})
	inboxRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Cursor advancement and review matching
// ---------------------------------------------------------------------------

var inboxRapidCursorTokens = []string{"", "legacy", "built-in", "new", "other"}

type inboxRapidHoldsCase struct {
	name, last, alias, cursor string
}

var inboxRapidHoldsDeck = []inboxRapidHoldsCase{
	{"equal", "legacy", "built-in", "legacy"},
	{"alias_match", "legacy", "built-in", "built-in"},
	{"mismatch", "legacy", "built-in", "new"},
	{"empty_cursor", "legacy", "built-in", ""},
	{"empty_both", "", "built-in", ""},
	{"alias_empty_cursor", "legacy", "", ""},
}

func inboxRapidHoldsOracle(last, alias, cursor string) bool {
	return last == cursor || (cursor != "" && alias == cursor)
}

func inboxRapidHoldsCheck(tb inboxRapidTB, hits map[string]int, last, alias, cursor string) {
	want := inboxRapidHoldsOracle(last, alias, cursor)
	if got := HoldsLast(last, alias, cursor); got != want {
		tb.Fatalf("HoldsLast(%q,%q,%q) = %v, want %v", last, alias, cursor, got, want)
	}
	switch {
	case last == cursor:
		if last == "" {
			hits["holds_empty_both"]++
		} else {
			hits["holds_equal"]++
		}
	case cursor == "":
		hits["holds_empty_cursor"]++
	case alias == cursor:
		hits["holds_alias"]++
	default:
		hits["holds_mismatch"]++
	}
}

type inboxRapidAliasStep struct {
	name                string
	legacy, thingLast   string
	alias, done         string
	atOffset, updOffset time.Duration
	scoped, merged      bool
}

var inboxRapidAliasDeck = []inboxRapidAliasStep{
	{"valid_same", "legacy", "new", "built-in", "", 0, 0, false, false},
	{"valid_older", "legacy", "new", "built-in", "", -time.Hour, 0, false, false},
	{"valid_tick_one", "legacy", "new", "built-in", "", 0, 0, false, false},
	{"newer_at", "legacy", "new", "built-in", "", time.Hour, 0, false, false},
	{"zero_at", "legacy", "new", "built-in", "", -100 * time.Hour, 0, false, false},
	{"missing_legacy", "", "new", "built-in", "", 0, 0, false, false},
	{"other_legacy", "other", "new", "built-in", "", 0, 0, false, false},
	{"missing_last", "legacy", "", "built-in", "", 0, 0, false, false},
	{"same_last", "legacy", "legacy", "built-in", "", 0, 0, false, false},
	{"existing_alias", "legacy", "new", "new", "", 0, 0, false, false},
	{"done_set", "legacy", "new", "built-in", "done", 0, 0, false, false},
	{"scoped", "legacy", "new", "built-in", "", 0, 0, true, false},
	{"merged", "legacy", "new", "built-in", "", 0, 0, false, true},
}

func inboxRapidAliasOracle(last, alias string, thing connectorwire.InboxThing, updated time.Time, scoped, merged bool) bool {
	if scoped || merged || thing.Done != "" || thing.LegacyLast == "" || last != thing.LegacyLast ||
		thing.Last == "" || last == thing.Last || (thing.Last != "" && alias == thing.Last) ||
		thing.At.IsZero() || thing.At.After(updated) {
		return false
	}
	return true
}

func inboxRapidAliasRun(tb inboxRapidTB, hits map[string]int, step inboxRapidAliasStep, startLast, startAlias string, base time.Time) (string, string) {
	at := base.Add(step.atOffset)
	if step.atOffset < -50*time.Hour {
		at = time.Time{}
	}
	updated := base.Add(step.updOffset)
	thing := connectorwire.InboxThing{
		At: at, Last: step.thingLast, LegacyLast: step.legacy, Done: step.done,
	}
	last, alias := startLast, startAlias
	want := inboxRapidAliasOracle(last, alias, thing, updated, step.scoped, step.merged)
	got := CanAliasLast(thing, last, alias, updated, step.scoped, step.merged)
	if got != want {
		tb.Fatalf("%s: CanAliasLast = %v, want %v", step.name, got, want)
	}
	switch {
	case got:
		oldLast, oldAlias := last, alias
		alias = last
		last = thing.Last
		if last == oldLast || last == oldAlias {
			tb.Fatalf("%s: alias did not advance to a distinct move (old=%q/%q new=%q)", step.name, oldLast, oldAlias, last)
		}
		if last == alias {
			tb.Fatalf("%s: alias and last coincide after apply", step.name)
		}
		if thing.At.IsZero() || thing.At.After(updated) || step.scoped || step.merged || thing.Done != "" {
			tb.Fatalf("%s: accepted alias violated its safety guards", step.name)
		}
		hits["alias_valid"]++
		hits["alias_applied_advance"]++
	case step.scoped:
		hits["alias_scoped"]++
	case step.merged:
		hits["alias_merged"]++
	case thing.Done != "":
		hits["alias_done"]++
	case thing.LegacyLast == "" || last != thing.LegacyLast:
		hits["alias_legacy_mismatch"]++
	case thing.Last == "":
		hits["alias_last_missing"]++
	case HoldsLast(last, alias, thing.Last):
		hits["alias_already_held"]++
	case thing.At.IsZero():
		hits["alias_zero_at"]++
	case thing.At.After(updated):
		hits["alias_at_after_updated"]++
	default:
		hits["alias_valid"]++
	}
	return last, alias
}

type inboxRapidReviewCase struct {
	name           string
	nilReview      bool
	event, cursor  string
	gen            uint64
	deadlineOffset time.Duration
	nowOffset      time.Duration
}

var inboxRapidReviewDeck = []inboxRapidReviewCase{
	{"ok", false, "ev1", "c1", 2, time.Hour, 0},
	{"nil_review", true, "ev1", "c1", 2, time.Hour, 0},
	{"empty_event", false, "", "c1", 2, time.Hour, 0},
	{"event_mismatch", false, "ev2", "c1", 2, time.Hour, 0},
	{"cursor_mismatch", false, "ev1", "c2", 2, time.Hour, 0},
	{"gen_mismatch", false, "ev1", "c1", 3, time.Hour, 0},
	{"expired", false, "ev1", "c1", 2, -time.Hour, 0},
	{"deadline_exact", false, "ev1", "c1", 2, 0, 0},
}

func inboxRapidReviewCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidReviewCase, now time.Time) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	deadline := base.Add(tc.deadlineOffset)
	checkNow := base.Add(tc.nowOffset)
	var review *assistantwire.InboxExternalReview
	if !tc.nilReview {
		review = &assistantwire.InboxExternalReview{
			EventKey: "ev1", SourceCursor: "c1", Generation: 2, DeadlineAt: deadline,
		}
	}
	want := review != nil && tc.event != "" && review.EventKey == tc.event &&
		review.SourceCursor == tc.cursor && review.Generation == tc.gen &&
		checkNow.Before(review.DeadlineAt)
	if got := MatchesReview(review, tc.event, tc.cursor, tc.gen, checkNow); got != want {
		tb.Fatalf("%s: MatchesReview = %v, want %v", tc.name, got, want)
	}
	switch {
	case tc.nilReview:
		hits["review_nil"]++
	case tc.event == "":
		hits["review_empty_event"]++
	case tc.event != "ev1":
		hits["review_event_mismatch"]++
	case tc.cursor != "c1":
		hits["review_cursor_mismatch"]++
	case tc.gen != 2:
		hits["review_gen_mismatch"]++
	case !checkNow.Before(deadline):
		if checkNow.Equal(deadline) {
			hits["review_deadline_exact"]++
		} else {
			hits["review_expired"]++
		}
	default:
		hits["review_match_ok"]++
	}
}

func TestRapidCursorMonotonicity(t *testing.T) {
	required := []string{
		"holds_equal", "holds_alias", "holds_mismatch", "holds_empty_cursor",
		"holds_empty_both",
		"alias_valid", "alias_scoped", "alias_merged", "alias_done",
		"alias_legacy_mismatch", "alias_last_missing", "alias_already_held",
		"alias_zero_at", "alias_at_after_updated", "alias_applied_advance",
		"review_match_ok", "review_nil", "review_empty_event",
		"review_event_mismatch", "review_cursor_mismatch", "review_gen_mismatch",
		"review_expired", "review_deadline_exact",
	}
	witnessHits := map[string]int{}
	for _, tc := range inboxRapidHoldsDeck {
		inboxRapidHoldsCheck(t, witnessHits, tc.last, tc.alias, tc.cursor)
	}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, step := range inboxRapidAliasDeck {
		inboxRapidAliasRun(t, witnessHits, step, "legacy", "built-in", base)
	}
	for _, tc := range inboxRapidReviewDeck {
		inboxRapidReviewCheck(t, witnessHits, tc, base)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(inboxRapidHoldsDeck)-1).Draw(rt, "holdsOffset")
		for i := range inboxRapidHoldsDeck {
			tc := inboxRapidHoldsDeck[(i+offset)%len(inboxRapidHoldsDeck)]
			inboxRapidHoldsCheck(rt, genHits, tc.last, tc.alias, tc.cursor)
		}
		last := rapid.SampledFrom(inboxRapidCursorTokens).Draw(rt, "last")
		alias := rapid.SampledFrom(inboxRapidCursorTokens).Draw(rt, "alias")
		cursor := rapid.SampledFrom(inboxRapidCursorTokens).Draw(rt, "cursor")
		inboxRapidHoldsCheck(rt, genHits, last, alias, cursor)

		offset = rapid.IntRange(0, len(inboxRapidAliasDeck)-1).Draw(rt, "aliasOffset")
		for i := range inboxRapidAliasDeck {
			step := inboxRapidAliasDeck[(i+offset)%len(inboxRapidAliasDeck)]
			inboxRapidAliasRun(rt, genHits, step, "legacy", "built-in", base)
		}
		step := inboxRapidAliasStep{
			name:      "random_alias",
			legacy:    rapid.SampledFrom([]string{"", "legacy", "other"}).Draw(rt, "legacy"),
			thingLast: rapid.SampledFrom([]string{"", "legacy", "built-in", "new"}).Draw(rt, "thingLast"),
			alias:     rapid.SampledFrom([]string{"", "built-in", "new"}).Draw(rt, "alias"),
			done:      rapid.SampledFrom([]string{"", "done"}).Draw(rt, "done"),
			atOffset:  time.Duration(rapid.IntRange(-2, 2).Draw(rt, "atOffset")) * time.Hour,
			updOffset: 0,
			scoped:    rapid.Bool().Draw(rt, "scoped"),
			merged:    rapid.Bool().Draw(rt, "merged"),
		}
		inboxRapidAliasRun(rt, genHits, step, "legacy", "built-in", base)

		offset = rapid.IntRange(0, len(inboxRapidReviewDeck)-1).Draw(rt, "reviewOffset")
		for i := range inboxRapidReviewDeck {
			tc := inboxRapidReviewDeck[(i+offset)%len(inboxRapidReviewDeck)]
			inboxRapidReviewCheck(rt, genHits, tc, base)
		}
		inboxRapidReviewCheck(rt, genHits, inboxRapidReviewCase{
			name:           "random_review",
			nilReview:      rapid.Bool().Draw(rt, "nilReview"),
			event:          rapid.SampledFrom([]string{"", "ev1", "ev2"}).Draw(rt, "event"),
			cursor:         rapid.SampledFrom([]string{"", "c1", "c2"}).Draw(rt, "reviewCursor"),
			gen:            rapid.SampledFrom([]uint64{0, 2, 3}).Draw(rt, "gen"),
			deadlineOffset: time.Duration(rapid.IntRange(-1, 1).Draw(rt, "deadline")) * time.Hour,
			nowOffset:      0,
		}, base)
	})
	inboxRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Rollback atomicity: PutRows, PutReview, RestoreChain, Stages.Attempt
// ---------------------------------------------------------------------------

type inboxRapidRowStore struct {
	db             map[string]string
	prev           map[string]string
	wasNew         map[string]bool
	failID         string
	batchCalls     int
	postCalls      int
	singleCalls    []string
	restored       int
	failedSeen     bool
	wroteAfterFail bool
}

func newInboxRapidRowStore(prev map[string]string) *inboxRapidRowStore {
	db := make(map[string]string, len(prev))
	for id, data := range prev {
		db[id] = data
	}
	return &inboxRapidRowStore{db: db, prev: prev, wasNew: map[string]bool{}}
}

func (s *inboxRapidRowStore) PutInboxItem(_ context.Context, id string, data []byte, _ time.Time, _ *time.Time) error {
	s.singleCalls = append(s.singleCalls, id)
	val := string(data)
	if s.failedSeen && val != s.prev[id] {
		s.wroteAfterFail = true
	}
	if id == s.failID {
		s.failedSeen = true
		return errors.New("injected single row failure")
	}
	if val != s.prev[id] {
		s.wasNew[id] = true
	} else if s.wasNew[id] {
		s.restored++
		s.wasNew[id] = false
	}
	s.db[id] = val
	return nil
}

type inboxRapidBatchStore struct {
	*inboxRapidRowStore
	batchErr error
}

func (s *inboxRapidBatchStore) PutInboxItems(_ context.Context, rows []db.InboxRow) error {
	s.batchCalls++
	if s.batchErr != nil {
		s.failedSeen = true
		return s.batchErr
	}
	for _, r := range rows {
		val := string(r.Data)
		if val != s.prev[r.ID] {
			s.wasNew[r.ID] = true
		}
		s.db[r.ID] = val
	}
	return nil
}

type inboxRapidPostStore struct {
	*inboxRapidRowStore
	postErr error
}

func (s *inboxRapidPostStore) PutConversationInboxItems(_ context.Context, _, _ string, rows []db.InboxRow) error {
	s.postCalls++
	if s.postErr != nil {
		s.failedSeen = true
		return s.postErr
	}
	for _, r := range rows {
		s.db[r.ID] = string(r.Data)
	}
	return nil
}

type inboxRapidRowsCase struct {
	name       string
	storeKind  string
	n, failAt  int
	rollback   bool
	post       bool
	failStore  bool
	wantFailed int
}

var inboxRapidRowsDeck = []inboxRapidRowsCase{
	{"batch_ok", "batch", 2, 0, true, false, false, 0},
	{"batch_fail", "batch", 2, 0, true, false, true, 2},
	{"single_ok", "single", 2, 0, true, false, false, 0},
	{"single_fail_at_0", "single", 3, 0, true, false, true, 3},
	{"single_fail_at_1", "single", 3, 1, true, false, true, 3},
	{"single_fail_at_2", "single", 3, 2, true, false, true, 3},
	{"post_fail", "post", 1, 0, true, true, true, 1},
	{"no_rollback_partial", "single", 3, 2, false, false, true, 1},
}

func inboxRapidRowsCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidRowsCase) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	prevMap := map[string]string{}
	var prev, rows []db.InboxRow
	for i := 0; i < tc.n; i++ {
		id := "row-" + string(rune('0'+i))
		prev = append(prev, db.InboxRow{ID: id, Data: []byte("prev-" + id), UpdatedAt: now})
		rows = append(rows, db.InboxRow{ID: id, Data: []byte("new-" + id), UpdatedAt: now})
		prevMap[id] = "prev-" + id
	}
	base := newInboxRapidRowStore(prevMap)
	var st rowWriter
	var store *inboxRapidRowStore = base
	switch tc.storeKind {
	case "batch":
		b := &inboxRapidBatchStore{inboxRapidRowStore: base}
		if tc.failStore {
			b.batchErr = errors.New("injected batch rejection")
		}
		st = b
	case "post":
		p := &inboxRapidPostStore{inboxRapidRowStore: base}
		if tc.failStore {
			p.postErr = errors.New("injected post rejection")
		}
		st = p
	default:
		if tc.failStore {
			base.failID = rows[tc.failAt].ID
		}
		st = base
	}
	var rb []db.InboxRow
	if tc.rollback {
		rb = prev
	}
	source := [2]string{}
	if tc.post {
		source = [2]string{"m", "s"}
	}
	failed := PutRows(context.Background(), st, nil, source, tc.post,
		func(string, ...any) {}, rb, rows, nil, now)
	if len(failed) != tc.wantFailed {
		tb.Fatalf("%s: failed = %v, want %d ids", tc.name, failed, tc.wantFailed)
	}
	if tc.wantFailed == tc.n {
		for _, r := range rows {
			if !failed[r.ID] {
				tb.Fatalf("%s: failed missing %s", tc.name, r.ID)
			}
		}
	} else if tc.wantFailed == 1 {
		if !failed[rows[tc.failAt].ID] {
			tb.Fatalf("%s: failed missing %s", tc.name, rows[tc.failAt].ID)
		}
		for i, r := range rows {
			if i != tc.failAt && failed[r.ID] {
				tb.Fatalf("%s: failed unexpectedly contains %s", tc.name, r.ID)
			}
		}
	}
	if tc.wantFailed == 0 {
		for _, r := range rows {
			if store.db[r.ID] != string(r.Data) {
				tb.Fatalf("%s: row %s not persisted", tc.name, r.ID)
			}
		}
	} else if tc.rollback {
		for _, r := range rows {
			if store.db[r.ID] != prevMap[r.ID] {
				tb.Fatalf("%s: rollback left %s at %q, want %q", tc.name, r.ID, store.db[r.ID], prevMap[r.ID])
			}
		}
	} else {
		for i, r := range rows {
			if i == tc.failAt {
				if store.db[r.ID] != prevMap[r.ID] {
					tb.Fatalf("%s: non-rollback partial changed failed %s", tc.name, r.ID)
				}
			} else if store.db[r.ID] != string(r.Data) {
				tb.Fatalf("%s: non-rollback partial did not persist %s", tc.name, r.ID)
			}
		}
	}
	if (tc.rollback || tc.post) && store.wroteAfterFail {
		tb.Fatalf("%s: rollback PutRows wrote new data after a failure", tc.name)
	}
	if tc.storeKind == "batch" && len(store.singleCalls) != 0 {
		tb.Fatalf("%s: batch path downgraded to single writes: %v", tc.name, store.singleCalls)
	}
	if tc.rollback && tc.storeKind == "single" && tc.wantFailed > 0 && store.restored != tc.failAt {
		tb.Fatalf("%s: restored %d rows, want %d", tc.name, store.restored, tc.failAt)
	}
	switch tc.name {
	case "batch_ok":
		hits["putrows_batch_ok"]++
	case "batch_fail":
		hits["putrows_batch_fail_atomic"]++
	case "single_ok":
		hits["putrows_single_ok"]++
	case "post_fail":
		hits["putrows_post_fail"]++
	case "no_rollback_partial":
		hits["putrows_no_rollback_partial"]++
	default:
		hits["putrows_single_fail_restored"]++
	}
}

type inboxRapidReviewStore struct {
	current []byte
	mode    string
}

func (s *inboxRapidReviewStore) CompareAndSwapInboxReview(
	_ context.Context, _ db.InboxRow, compare func([]byte) bool,
) ([]byte, bool, error) {
	switch s.mode {
	case "error":
		return nil, false, errors.New("injected review store error")
	case "conflict":
		return append([]byte(nil), s.current...), false, nil
	default:
		if compare(s.current) {
			return nil, true, nil
		}
		return append([]byte(nil), s.current...), false, nil
	}
}

type inboxRapidReviewValue struct {
	V string `json:"v"`
}

func inboxRapidReviewLabel(raw []byte) string {
	switch string(raw) {
	case `{"v":"b0"}`:
		return "b0"
	case `{"v":"b1"}`:
		return "b1"
	}
	return "invalid"
}

func inboxRapidPutReviewCheck(tb inboxRapidTB, hits map[string]int, name, mode, current string) {
	normalize := func(v *inboxRapidReviewValue) []byte {
		raw, _ := json.Marshal(v)
		return raw
	}
	store := &inboxRapidReviewStore{current: []byte(current), mode: mode}
	before := []byte(`{"v":"b0"}`)
	next := db.InboxRow{ID: "item1", Data: []byte(`{"v":"next"}`)}
	failed, superseded := PutReview[inboxRapidReviewValue](
		context.Background(), store, next, &before, normalize, func(string, ...any) {},
	)
	beforeLabel := inboxRapidReviewLabel(before)
	switch name {
	case "save_ok":
		if len(failed) != 0 || superseded || beforeLabel != "b0" {
			tb.Fatalf("save_ok: failed=%v superseded=%v before=%q", failed, superseded, before)
		}
		hits["putreview_save"]++
	case "conflict":
		if len(failed) != 1 || !superseded || beforeLabel != "b1" {
			tb.Fatalf("conflict: failed=%v superseded=%v before=%q", failed, superseded, before)
		}
		hits["putreview_conflict"]++
	default:
		if len(failed) != 1 || superseded || beforeLabel != "b0" {
			tb.Fatalf("db_error: failed=%v superseded=%v before=%q", failed, superseded, before)
		}
		hits["putreview_error"]++
	}
}

type inboxRapidChainEntry struct {
	ID string
	V  int
}

func inboxRapidRestoreChainOracle(prev, applied, live []inboxRapidChainEntry, limit int) []inboxRapidChainEntry {
	old := map[string]bool{}
	for _, e := range prev {
		old[e.ID] = true
	}
	added := map[string]bool{}
	for _, e := range applied {
		if !old[e.ID] {
			added[e.ID] = true
		}
	}
	current := map[string]inboxRapidChainEntry{}
	for _, e := range live {
		current[e.ID] = e
	}
	chain := slices.Clone(prev)
	for i, e := range chain {
		if c, ok := current[e.ID]; ok {
			chain[i] = c
		}
	}
	for _, e := range live {
		if !old[e.ID] && !added[e.ID] {
			chain = append(chain, e)
		}
	}
	start := len(chain) - limit
	if start < 0 {
		start = 0
	}
	return chain[start:]
}

func inboxRapidRestoreChainCheck(tb inboxRapidTB, hits map[string]int, prev, applied, live []inboxRapidChainEntry, limit int) {
	want := inboxRapidRestoreChainOracle(prev, applied, live, limit)
	got := RestoreChain(prev, applied, live, limit, func(e inboxRapidChainEntry) string { return e.ID })
	if !reflect.DeepEqual(got, want) {
		tb.Fatalf("RestoreChain(prev=%v, applied=%v, live=%v, limit=%d) = %v, want %v",
			prev, applied, live, limit, got, want)
	}
	if limit > 0 && len(got) > limit {
		tb.Fatalf("RestoreChain exceeded limit %d: %v", limit, got)
	}
	old := map[string]bool{}
	for _, e := range prev {
		old[e.ID] = true
	}
	added := map[string]bool{}
	for _, e := range applied {
		if !old[e.ID] {
			added[e.ID] = true
		}
	}
	liveNew := map[string]bool{}
	for _, e := range live {
		if !old[e.ID] && !added[e.ID] {
			liveNew[e.ID] = true
		}
	}
	hasConcurrent := false
	removedAddition := false
	for _, e := range got {
		if liveNew[e.ID] {
			hasConcurrent = true
		}
		if added[e.ID] && !liveNew[e.ID] {
			tb.Fatalf("RestoreChain kept failed-filing addition %q", e.ID)
		}
	}
	for _, e := range applied {
		if added[e.ID] && !liveNew[e.ID] {
			removedAddition = true
		}
	}
	if len(liveNew) > 0 && limit >= len(prev)+len(liveNew) && !hasConcurrent {
		tb.Fatalf("RestoreChain dropped concurrent live entries %v", live)
	}
	switch {
	case len(prev) == 0:
		hits["restore_chain_no_prev"]++
	case limit > 0 && len(prev)+len(liveNew) > limit:
		hits["restore_chain_caps_tail"]++
	case len(liveNew) > 0:
		hits["restore_chain_keeps_concurrent"]++
	case removedAddition:
		hits["restore_chain_removes_failed_additions"]++
	default:
		hits["restore_chain_updates_live"]++
	}
}

func inboxRapidStagesCheck(tb inboxRapidTB, hits map[string]int, mode string) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	switch mode {
	case "unobserved":
		var s Stages
		s.Triaged("m1", base)
		s.Queue("m1", false)
		s.Unobserved("m1")
		if s.last != "m1" || !s.syntheticArrival || !s.triage.IsZero() || !s.sorted.IsZero() ||
			!s.queued.IsZero() || !s.ready.IsZero() || s.turn != nil {
			tb.Fatalf("Stages.Unobserved left %+v", s)
		}
		hits["stages_unobserved_resets"]++
	case "commit_stale":
		var live Stages
		live.Triaged("m1", base)
		attempt, turn := live.Prepare("m1", "m1", base.Add(-time.Minute), true, 1)
		if turn == "" || attempt.Sample() == nil {
			tb.Fatalf("Prepare(open) = turn %q sample %v", turn, attempt.Sample())
		}
		live.Triaged("m2", base.Add(time.Second))
		before := live
		if attempt.Commit(context.Background(), &live) {
			tb.Fatal("Commit applied after a concurrent stage change")
		}
		if live != before {
			tb.Fatal("Commit mutated live state after rejecting")
		}
		hits["attempt_commit_stale_rejected"]++
	case "commit_cancelled":
		var live Stages
		live.Triaged("m1", base)
		attempt, _ := live.Prepare("m1", "m1", base.Add(-time.Minute), true, 1)
		before := live
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if attempt.Commit(ctx, &live) {
			tb.Fatal("Commit applied with a cancelled context")
		}
		if live != before {
			tb.Fatal("Commit mutated live state when cancelled")
		}
		hits["attempt_commit_ctx_cancelled"]++
	default:
		var live Stages
		live.Triaged("m1", base)
		live.Queue("m1", false)
		attempt, turn := live.Prepare("m1", "m1", base.Add(-time.Minute), true, 1)
		if turn == "" || attempt.Sample() == nil {
			tb.Fatalf("Prepare(open) = turn %q sample %v", turn, attempt.Sample())
		}
		before := live
		if !attempt.Commit(context.Background(), &live) {
			tb.Fatal("Commit rejected an unchanged live state")
		}
		if live == before {
			tb.Fatal("Commit applied without changing live state")
		}
		if live != attempt.next {
			tb.Fatal("Commit did not install the prepared next state")
		}
		hits["attempt_commit_applied"]++
	}
}

func TestRapidRollbackAtomicity(t *testing.T) {
	required := []string{
		"putrows_batch_ok", "putrows_batch_fail_atomic", "putrows_single_ok",
		"putrows_single_fail_restored", "putrows_post_fail",
		"putrows_no_rollback_partial",
		"putreview_save", "putreview_conflict", "putreview_error",
		"restore_chain_removes_failed_additions", "restore_chain_keeps_concurrent",
		"restore_chain_caps_tail", "restore_chain_no_prev",
		"attempt_commit_applied", "attempt_commit_stale_rejected",
		"attempt_commit_ctx_cancelled", "stages_unobserved_resets",
	}
	witnessHits := map[string]int{}
	for _, tc := range inboxRapidRowsDeck {
		inboxRapidRowsCheck(t, witnessHits, tc)
	}
	inboxRapidPutReviewCheck(t, witnessHits, "save_ok", "save", `{"v":"b0"}`)
	inboxRapidPutReviewCheck(t, witnessHits, "conflict", "conflict", `{"v":"b1"}`)
	inboxRapidPutReviewCheck(t, witnessHits, "db_error", "error", `{"v":"b1"}`)

	prev := []inboxRapidChainEntry{{ID: "a", V: 1}, {ID: "b", V: 1}}
	applied := []inboxRapidChainEntry{{ID: "a", V: 2}, {ID: "b", V: 1}, {ID: "c", V: 1}}
	live := []inboxRapidChainEntry{{ID: "b", V: 3}, {ID: "d", V: 1}}
	inboxRapidRestoreChainCheck(t, witnessHits, prev, applied, live, 10)
	inboxRapidRestoreChainCheck(t, witnessHits, prev, applied, live, 2)
	inboxRapidRestoreChainCheck(t, witnessHits, nil, applied, live, 10)
	inboxRapidRestoreChainCheck(t, witnessHits, prev, []inboxRapidChainEntry{{ID: "a", V: 2}}, []inboxRapidChainEntry{{ID: "a", V: 3}}, 10)
	inboxRapidRestoreChainCheck(t, witnessHits, prev,
		[]inboxRapidChainEntry{{ID: "a", V: 2}, {ID: "c", V: 1}},
		[]inboxRapidChainEntry{{ID: "a", V: 3}}, 10)

	inboxRapidStagesCheck(t, witnessHits, "applied")
	inboxRapidStagesCheck(t, witnessHits, "commit_stale")
	inboxRapidStagesCheck(t, witnessHits, "commit_cancelled")
	inboxRapidStagesCheck(t, witnessHits, "unobserved")

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(inboxRapidRowsDeck)-1).Draw(rt, "rowsOffset")
		for i := range inboxRapidRowsDeck {
			inboxRapidRowsCheck(rt, genHits, inboxRapidRowsDeck[(i+offset)%len(inboxRapidRowsDeck)])
		}
		storeKind := rapid.SampledFrom([]string{"batch", "single", "post"}).Draw(rt, "storeKind")
		n := rapid.IntRange(1, 3).Draw(rt, "n")
		failAt := rapid.IntRange(0, n-1).Draw(rt, "failAt")
		rollback := rapid.Bool().Draw(rt, "rollback")
		post := storeKind == "post"
		failStore := rapid.Bool().Draw(rt, "failStore")
		if storeKind == "post" || storeKind == "batch" {
			rollback = true
		}
		inboxRapidRowsCheck(rt, genHits, inboxRapidRowsCase{
			name: "random_rows", storeKind: storeKind, n: n, failAt: failAt,
			rollback: rollback, post: post, failStore: failStore,
			wantFailed: func() int {
				if !failStore {
					return 0
				}
				if rollback || post {
					return n
				}
				return 1
			}(),
		})

		mode := rapid.SampledFrom([]string{"save", "conflict", "error"}).Draw(rt, "reviewMode")
		current := rapid.SampledFrom([]string{`{"v":"b0"}`, `{"v":"b1"}`}).Draw(rt, "reviewCurrent")
		switch mode {
		case "save":
			inboxRapidPutReviewCheck(rt, genHits, "save_ok", "save", `{"v":"b0"}`)
		case "conflict":
			inboxRapidPutReviewCheck(rt, genHits, "conflict", "conflict", `{"v":"b1"}`)
		default:
			inboxRapidPutReviewCheck(rt, genHits, "db_error", "error", current)
		}

		ids := []string{"a", "b", "c", "d"}
		makeEntries := func(n int) []inboxRapidChainEntry {
			out := make([]inboxRapidChainEntry, n)
			for i := range out {
				out[i] = inboxRapidChainEntry{
					ID: ids[rapid.IntRange(0, len(ids)-1).Draw(rt, "chainID")],
					V:  rapid.IntRange(0, 4).Draw(rt, "chainV"),
				}
			}
			return out
		}
		prev := makeEntries(rapid.IntRange(0, 3).Draw(rt, "prevLen"))
		applied := makeEntries(rapid.IntRange(0, 4).Draw(rt, "appliedLen"))
		live := makeEntries(rapid.IntRange(0, 3).Draw(rt, "liveLen"))
		limit := rapid.IntRange(0, 6).Draw(rt, "limit")
		inboxRapidRestoreChainCheck(rt, genHits, prev, applied, live, limit)

		for _, mode := range []string{"applied", "commit_stale", "commit_cancelled", "unobserved"} {
			inboxRapidStagesCheck(rt, genHits, mode)
		}
	})
	inboxRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Ownership and handoff invariants
// ---------------------------------------------------------------------------

type inboxRapidOwnershipCase struct {
	name                                            string
	id, ref, sid                                    string
	open, hasAgent                                  bool
	agentSession, agentMachine, agentState          string
	agentWake, agentLost                            bool
	hasHandling                                     bool
	handlingSession, handlingMachine, handlingState string
	handoffs                                        []assistantwire.InboxHandoff
}

var inboxRapidOwnershipDeck = []inboxRapidOwnershipCase{
	{"open_attached", "item-1", "item-2", "s-1", true, true, "s-1", "box", "running", false, false, true, "s-1", "box", "looking", nil},
	{"open_failed", "item-1", "item-2", "s-1", true, true, "s-1", "box", "failed", false, false, true, "s-1", "box", "failed", nil},
	{"open_handling_waiting", "item-1", "item-2", "s-1", true, false, "", "", "", false, false, true, "s-1", "box", "waiting", nil},
	{"open_wake", "item-1", "item-2", "s-1", true, true, "s-1", "box", "waiting", true, false, true, "s-1", "box", "waiting", nil},
	{"pending_handoff", "item-1", "item-2", "s-draft", true, false, "", "", "", false, false, false, "", "", "", []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: true}}},
	{"resolved_handoff", "item-1", "item-2", "s-draft", true, false, "", "", "", false, false, false, "", "", "", []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft"}}},
	{"closed_handoff", "item-1", "item-2", "s-draft", false, false, "", "", "", false, false, false, "", "", "", []assistantwire.InboxHandoff{{MachineID: "box", SessionID: "s-draft", PendingSuggestion: true}}},
	{"id_ref", "item-1", "item-1", "s-other", true, false, "", "", "", false, false, false, "", "", "", nil},
	{"agent_lost", "item-1", "item-2", "s-1", true, true, "s-old", "box", "running", false, true, false, "", "", "", nil},
	{"handling_other_machine", "item-1", "item-2", "s-1", true, false, "", "", "", false, false, true, "s-1", "other", "looking", nil},
	{"none", "item-1", "item-2", "s-other", true, false, "", "", "", false, false, false, "", "", "", nil},
}

func inboxRapidOwnershipOracle(tc inboxRapidOwnershipCase, sameMachine func(string) bool) (bool, bool, bool, bool, bool) {
	agentAttached := tc.hasAgent && tc.agentSession == tc.sid && sameMachine(tc.agentMachine)
	handlingAttached := (!tc.hasAgent || (tc.agentSession == "" && !tc.agentLost)) &&
		tc.hasHandling && tc.handlingSession == tc.sid && sameMachine(tc.handlingMachine)
	if tc.open && (agentAttached || handlingAttached) {
		looking := (tc.hasHandling && tc.handlingState == "looking") ||
			(!tc.hasHandling && tc.hasAgent && tc.agentState == "running") ||
			(tc.hasAgent && tc.agentWake)
		failed := (tc.hasHandling && tc.handlingState == "failed") ||
			(!tc.hasHandling && tc.hasAgent && tc.agentState == "failed")
		return true, looking, failed, false, false
	}
	anyHandoff := false
	for _, ho := range tc.handoffs {
		if ho.SessionID == tc.sid && sameMachine(ho.MachineID) {
			anyHandoff = true
			if tc.open && ho.PendingSuggestion {
				return false, false, false, true, false
			}
		}
	}
	detached := tc.id == tc.ref || anyHandoff || agentAttached || tc.agentLost ||
		(tc.hasHandling && tc.handlingSession == tc.sid && sameMachine(tc.handlingMachine))
	return false, false, false, false, detached
}

func inboxRapidOwnershipCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidOwnershipCase) {
	same := func(m string) bool { return m == "" || m == "box" }
	open, looking, failed, pending, old := ItemSessionOwnership(
		tc.id, tc.open,
		tc.hasAgent, tc.agentSession, tc.agentMachine, tc.agentState, tc.agentWake, tc.agentLost,
		tc.hasHandling, tc.handlingSession, tc.handlingMachine, tc.handlingState,
		tc.handoffs, tc.sid, tc.ref, same,
	)
	wantOpen, wantLooking, wantFailed, wantPending, wantOld := inboxRapidOwnershipOracle(tc, same)
	if open != wantOpen || looking != wantLooking || failed != wantFailed ||
		pending != wantPending || old != wantOld {
		tb.Fatalf("%s: ownership = (%v,%v,%v,%v,%v), want (%v,%v,%v,%v,%v)",
			tc.name, open, looking, failed, pending, old,
			wantOpen, wantLooking, wantFailed, wantPending, wantOld)
	}
	if (looking || failed) && !open {
		tb.Fatalf("%s: looking/failed without open", tc.name)
	}
	if open && (pending || old) || pending && old {
		tb.Fatalf("%s: ownership outputs not exclusive: (%v,%v,%v)", tc.name, open, pending, old)
	}
	if pending && !tc.open {
		tb.Fatalf("%s: pending handoff on a closed item", tc.name)
	}
	switch {
	case open && looking:
		hits["own_open_looking"]++
	case open && failed:
		hits["own_open_failed"]++
	case open:
		hits["own_open"]++
	case pending:
		hits["own_pending_handoff"]++
	case old:
		hits["own_detached"]++
	default:
		hits["own_none"]++
	}
	if tc.hasHandling && tc.handlingMachine != "" && tc.handlingMachine != "box" {
		hits["own_handling_other_machine"]++
	}
	if tc.agentLost {
		hits["own_agent_lost"]++
	}
	if tc.id == tc.ref {
		hits["own_id_ref"]++
	}
}

type inboxRapidHandoffCase struct {
	name            string
	row, raw        proto.Session
	hasDevs, listed bool
	guest, filed    bool
}

var inboxRapidHandoffDeck = []inboxRapidHandoffCase{
	{"send_ok", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, true, true, false, false},
	{"archived_filed", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, true, true, false, true},
	{"archived_row", proto.Session{Assistant: true, SessionID: "s1", Archived: true}, proto.Session{Assistant: true, SessionID: "s1", Archived: true}, true, true, false, false},
	{"stopped", proto.Session{Assistant: true, SessionID: "s1", TurnErrorKind: proto.TurnErrorStopped}, proto.Session{Assistant: true, SessionID: "s1", TurnErrorKind: proto.TurnErrorStopped}, true, true, false, false},
	{"read_only", proto.Session{Assistant: true, SessionID: "s1", ReadOnlyReason: "agent_read_only"}, proto.Session{Assistant: true, SessionID: "s1", ReadOnlyReason: "agent_read_only"}, true, true, false, false},
	{"guest", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, true, true, true, false},
	{"not_assistant", proto.Session{SessionID: "s1"}, proto.Session{SessionID: "s1"}, true, true, false, false},
	{"unreadable", proto.Session{Assistant: true, SessionID: "s1", LogicalPlaceholder: true}, proto.Session{Assistant: true, SessionID: "s1", LogicalPlaceholder: true}, true, true, false, false},
	{"meeting_room", proto.Session{Assistant: true, SessionID: "s1", Cwd: "/tmp/guest-meeting/room"}, proto.Session{Assistant: true, SessionID: "s1", Cwd: "/tmp/guest-meeting/room"}, true, true, false, false},
	{"origin_aside", proto.Session{Assistant: true, SessionID: "s1", Origin: "aside"}, proto.Session{Assistant: true, SessionID: "s1", Origin: "aside"}, true, true, false, false},
	{"offline_resumable", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work"}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work"}, true, true, false, false},
	{"offline_pane", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work", PaneID: "p1"}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work", PaneID: "p1"}, true, true, false, false},
	{"offline_wake_denied", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work", Starting: true}, proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusOffline, Cwd: "/work", Starting: true}, true, true, false, false},
	{"raw_missing", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, proto.Session{}, true, false, false, false},
	{"raw_unreadable", proto.Session{Assistant: true, SessionID: "s1", Status: proto.StatusIdle}, proto.Session{Assistant: true, SessionID: "s1", LogicalPlaceholder: true}, true, true, false, false},
}

func inboxRapidReadable(row proto.Session) bool {
	if row.SessionID == "" || row.LogicalPlaceholder || row.IsAgentIntroduced() || row.IsSubagent || row.IsDeleted() || row.HiddenByDirectory() {
		return false
	}
	if row.Capabilities == nil {
		return row.SourceKind == ""
	}
	return row.Capabilities.Read
}

func inboxRapidStopped(row proto.Session) bool {
	return row.TurnErrorKind == proto.TurnErrorStopped || row.ReadOnlyReason == "stopped" ||
		row.ReadOnlyReason == proto.CodeAgentStopped
}

func inboxRapidCanSend(row proto.Session) bool {
	return row.Capabilities == nil && row.SourceKind == "" || row.Capabilities != nil && row.Capabilities.Send
}

func inboxRapidWakeAllowed(row proto.Session) bool {
	return row.Assistant && row.Status == proto.StatusOffline && !row.Starting &&
		row.QueuedRelayed == 0 && len(proto.WaitingQueued(row)) == 0 &&
		inboxRapidCanSend(row) && !inboxRapidStopped(row)
}

func inboxRapidStatusOracle(tc inboxRapidHandoffCase) (bool, string) {
	row := tc.row
	if !row.Assistant || !inboxRapidReadable(row) || isMeetingRoomCwdForTest(row.Cwd) {
		return false, ""
	}
	switch row.Origin {
	case "aside", "meeting", "subagent", "weekly_review", "inbox":
		return false, ""
	}
	if tc.guest {
		return false, ""
	}
	raw := row
	if tc.hasDevs {
		if !tc.listed || !inboxRapidReadable(tc.raw) {
			return false, ""
		}
		raw = tc.raw
	}
	if tc.filed || row.Archived || raw.Archived {
		return false, "archived"
	}
	if inboxRapidStopped(row) || inboxRapidStopped(raw) {
		return false, "stopped"
	}
	if row.ReadOnlyReason != "" || raw.ReadOnlyReason != "" ||
		!inboxRapidCanSend(row) || !inboxRapidCanSend(raw) {
		return false, "read_only"
	}
	if row.Status == proto.StatusOffline || (row.State == proto.StateOffline && row.Status != proto.StatusInterrupted) {
		return row.Cwd != "" && row.PaneID == "" && inboxRapidWakeAllowed(row), ""
	}
	return true, ""
}

func isMeetingRoomCwdForTest(cwd string) bool {
	if cwd == "" {
		return false
	}
	clean := cwd
	for len(clean) > 1 && clean[len(clean)-1] == '/' {
		clean = clean[:len(clean)-1]
	}
	parts := splitPath(clean)
	if len(parts) < 2 {
		return false
	}
	parent := parts[len(parts)-2]
	name := parts[len(parts)-1]
	return parent == "guest-meeting" && name != "" && name != "." && name != "/"
}

func splitPath(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

type inboxRapidDevices struct {
	ports.Devices
	rows map[[2]string]proto.Session
}

func (f *inboxRapidDevices) Session(machine, session string) (proto.Session, bool) {
	r, ok := f.rows[[2]string{machine, session}]
	return r, ok
}

func inboxRapidHandoffCheck(tb inboxRapidTB, hits map[string]int, tc inboxRapidHandoffCase) {
	var view HandoffView
	if tc.hasDevs {
		devs := &inboxRapidDevices{rows: map[[2]string]proto.Session{}}
		if tc.listed {
			devs.rows[[2]string{"m1", "s1"}] = tc.raw
		}
		view = HandoffView{
			devs:         devs,
			archived:     map[string]string{},
			archiveKnown: true,
			guestOf: func(context.Context, string, string) ([]string, bool, error) {
				return nil, tc.guest, nil
			},
			excluded: func(string) func(*proto.Session) bool {
				return func(*proto.Session) bool { return false }
			},
		}
	} else {
		view = HandoffView{
			archived:     map[string]string{},
			archiveKnown: true,
			guestOf: func(context.Context, string, string) ([]string, bool, error) {
				return nil, tc.guest, nil
			},
			excluded: func(string) func(*proto.Session) bool {
				return func(*proto.Session) bool { return false }
			},
		}
	}
	row := tc.row
	row.MachineID = "m1"
	row.SessionID = "s1"
	raw := tc.raw
	raw.MachineID = "m1"
	raw.SessionID = "s1"
	if tc.hasDevs {
		view.devs.(*inboxRapidDevices).rows[[2]string{"m1", "s1"}] = raw
		if !tc.listed {
			delete(view.devs.(*inboxRapidDevices).rows, [2]string{"m1", "s1"})
		}
	}
	gotSend, gotReason := view.status(context.Background(), row, tc.filed)
	wantSend, wantReason := inboxRapidStatusOracle(tc)
	if gotSend != wantSend || gotReason != wantReason {
		tb.Fatalf("%s: status = (%v,%q), want (%v,%q)", tc.name, gotSend, gotReason, wantSend, wantReason)
	}
	if gotSend {
		if gotReason != "" || !row.Assistant || !inboxRapidReadable(row) || tc.guest || tc.filed ||
			row.Archived || inboxRapidStopped(row) || row.ReadOnlyReason != "" || !inboxRapidCanSend(row) {
			tb.Fatalf("%s: send=true with failed gate", tc.name)
		}
		if row.Status == proto.StatusOffline && (row.Cwd == "" || row.PaneID != "" || !inboxRapidWakeAllowed(row)) {
			tb.Fatalf("%s: offline send=true without resumable conditions", tc.name)
		}
	}
	switch {
	case gotSend:
		hits["handoff_status_send"]++
	case gotReason == "archived":
		hits["handoff_status_archived"]++
	case gotReason == "stopped":
		hits["handoff_status_stopped"]++
	case gotReason == "read_only":
		hits["handoff_status_read_only"]++
	case tc.guest:
		hits["handoff_status_guest"]++
	case tc.hasDevs && !tc.listed:
		hits["handoff_status_raw_missing"]++
	case row.Status == proto.StatusOffline || (row.State == proto.StateOffline && row.Status != proto.StatusInterrupted):
		hits["handoff_status_offline_denied"]++
	default:
		hits["handoff_status_other_excluded"]++
	}
}

func TestRapidOwnershipAndHandoff(t *testing.T) {
	required := []string{
		"own_open_looking", "own_open_failed", "own_open", "own_pending_handoff",
		"own_detached", "own_none", "own_handling_other_machine",
		"own_agent_lost", "own_id_ref",
		"handoff_status_send", "handoff_status_archived", "handoff_status_stopped",
		"handoff_status_read_only", "handoff_status_guest",
		"handoff_status_raw_missing", "handoff_status_offline_denied",
		"handoff_status_other_excluded",
	}
	witnessHits := map[string]int{}
	for _, tc := range inboxRapidOwnershipDeck {
		inboxRapidOwnershipCheck(t, witnessHits, tc)
	}
	for _, tc := range inboxRapidHandoffDeck {
		inboxRapidHandoffCheck(t, witnessHits, tc)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(inboxRapidOwnershipDeck)-1).Draw(rt, "ownOffset")
		for i := range inboxRapidOwnershipDeck {
			inboxRapidOwnershipCheck(rt, genHits, inboxRapidOwnershipDeck[(i+offset)%len(inboxRapidOwnershipDeck)])
		}
		session := func() string {
			return rapid.SampledFrom([]string{"", "s-1", "s-draft", "s-old"}).Draw(rt, "session")
		}
		machine := func() string {
			return rapid.SampledFrom([]string{"", "box", "other"}).Draw(rt, "machine")
		}
		handoffSession := rapid.SampledFrom([]string{"", "s-1", "s-draft"}).Draw(rt, "handoffSession")
		pending := rapid.Bool().Draw(rt, "pending")
		var handoffs []assistantwire.InboxHandoff
		if rapid.Bool().Draw(rt, "hasHandoff") {
			handoffs = []assistantwire.InboxHandoff{{
				MachineID: machine(), SessionID: handoffSession, PendingSuggestion: pending,
			}}
		}
		inboxRapidOwnershipCheck(rt, genHits, inboxRapidOwnershipCase{
			name: "random_ownership",
			id:   rapid.SampledFrom([]string{"item-1", "item-2"}).Draw(rt, "id"),
			ref:  rapid.SampledFrom([]string{"item-1", "item-2"}).Draw(rt, "ref"),
			sid:  session(), open: rapid.Bool().Draw(rt, "open"),
			hasAgent:     rapid.Bool().Draw(rt, "hasAgent"),
			agentSession: session(), agentMachine: machine(),
			agentState: rapid.SampledFrom([]string{"", "running", "failed", "waiting"}).Draw(rt, "agentState"),
			agentWake:  rapid.Bool().Draw(rt, "agentWake"), agentLost: rapid.Bool().Draw(rt, "agentLost"),
			hasHandling:     rapid.Bool().Draw(rt, "hasHandling"),
			handlingSession: session(), handlingMachine: machine(),
			handlingState: rapid.SampledFrom([]string{"", "looking", "waiting", "failed"}).Draw(rt, "handlingState"),
			handoffs:      handoffs,
		})

		offset = rapid.IntRange(0, len(inboxRapidHandoffDeck)-1).Draw(rt, "handoffOffset")
		for i := range inboxRapidHandoffDeck {
			inboxRapidHandoffCheck(rt, genHits, inboxRapidHandoffDeck[(i+offset)%len(inboxRapidHandoffDeck)])
		}
		row := proto.Session{
			Assistant:          rapid.Bool().Draw(rt, "assistant"),
			SessionID:          "s1",
			Status:             rapid.SampledFrom([]string{proto.StatusIdle, proto.StatusWorking, proto.StatusOffline}).Draw(rt, "status"),
			State:              rapid.SampledFrom([]string{"", proto.StateOffline}).Draw(rt, "state"),
			Archived:           rapid.Bool().Draw(rt, "archived"),
			Origin:             rapid.SampledFrom([]string{"", "aside", "meeting", "subagent", "weekly_review", "inbox"}).Draw(rt, "origin"),
			Cwd:                rapid.SampledFrom([]string{"", "/work", "/tmp/guest-meeting/room"}).Draw(rt, "cwd"),
			PaneID:             rapid.SampledFrom([]string{"", "p1"}).Draw(rt, "pane"),
			Starting:           rapid.Bool().Draw(rt, "starting"),
			LogicalPlaceholder: rapid.Bool().Draw(rt, "placeholder"),
			ReadOnlyReason:     rapid.SampledFrom([]string{"", "agent_read_only"}).Draw(rt, "readOnly"),
			TurnErrorKind:      rapid.SampledFrom([]string{"", proto.TurnErrorStopped}).Draw(rt, "turnErr"),
		}
		raw := row
		if rapid.Bool().Draw(rt, "rawDiff") {
			raw.Archived = rapid.Bool().Draw(rt, "rawArchived")
			raw.ReadOnlyReason = rapid.SampledFrom([]string{"", "agent_read_only"}).Draw(rt, "rawReadOnly")
		}
		inboxRapidHandoffCheck(rt, genHits, inboxRapidHandoffCase{
			name: "random_handoff",
			row:  row, raw: raw,
			hasDevs: rapid.Bool().Draw(rt, "hasDevs"),
			listed:  rapid.Bool().Draw(rt, "listed"),
			guest:   rapid.Bool().Draw(rt, "guest"),
			filed:   rapid.Bool().Draw(rt, "filed"),
		})
	})
	inboxRapidRequireHits(t, witnessHits, genHits, required)
}
