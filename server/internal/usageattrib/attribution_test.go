package usageattrib

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func at(hour int) time.Time {
	return time.Date(2026, 12, 16, hour, 0, 0, 0, time.UTC)
}

func rec(source, key string, start time.Time, t Tokens) Record {
	return Record{Source: source, DedupKey: key, Start: start, Tokens: t,
		MachineID: "m1", SessionID: "s1", RequestID: RequestID("req-" + key), Association: AssocRequest}
}

func TestDeduplicateMirrorAndHighestObservation(t *testing.T) {
	base := at(10)
	records := []Record{
		{Source: "transcript", DedupKey: "r1", Start: base, Tokens: Tokens{In: 100, Out: 10, CacheRead: 500, Requests: 1}},
		// Magpie mirror of r1 must be removed and never add tokens.
		{Source: "magpie_mirror", DedupKey: "m1", MirrorOf: "r1", Start: base, Tokens: Tokens{In: 100, Out: 10, CacheRead: 500, Requests: 1}},
		// Same key repeated with a higher observed counter wins.
		{Source: "transcript", DedupKey: "r2", Start: base.Add(time.Minute), Tokens: Tokens{In: 40, Out: 4, Requests: 1}},
		{Source: "transcript", DedupKey: "r2", Start: base.Add(time.Minute), Tokens: Tokens{In: 80, Out: 8, Requests: 1}},
	}
	got, stats := Deduplicate(records)
	if stats.Input != 4 || stats.Removed != 2 {
		t.Fatalf("stats = %+v, want removed 2 (mirror + weaker duplicate)", stats)
	}
	if stats.RemovedBySource["magpie_mirror"] != 1 || stats.RemovedBySource["transcript"] != 1 {
		t.Fatalf("RemovedBySource = %+v, want magpie_mirror=1 transcript=1", stats.RemovedBySource)
	}
	if len(got) != 2 {
		t.Fatalf("kept %d records, want 2: %+v", len(got), got)
	}
	var r2 *Record
	for i := range got {
		if got[i].DedupKey == "r2" {
			r2 = &got[i]
		}
	}
	if r2 == nil || r2.Tokens.In != 80 {
		t.Fatalf("r2 did not keep highest observation: %+v", r2)
	}
}

func TestDeduplicateOrphanMirrorCountsOnce(t *testing.T) {
	// An orphan mirror carries MirrorOf pointing at a missing canonical DedupKey.
	r := Record{Source: "magpie_mirror", DedupKey: "m9", MirrorOf: "r-missing", Start: at(9), Tokens: Tokens{In: 5, Requests: 1}}
	got, stats := Deduplicate([]Record{r})
	if stats.Removed != 0 || len(got) != 1 || got[0].DedupKey != "m9" || got[0].Tokens.In != 5 {
		t.Fatalf("orphan mirror must remain as sole evidence: %+v %+v", got, stats)
	}

	// Mirror appearing before its canonical record must still be dropped once the canonical exists.
	pair := []Record{
		{Source: "magpie_mirror", DedupKey: "m1", MirrorOf: "r1", Start: at(10), Tokens: Tokens{In: 100, Requests: 1}},
		{Source: "transcript", DedupKey: "r1", Start: at(10), Tokens: Tokens{In: 100, Requests: 1}},
	}
	gotPair, pairStats := Deduplicate(pair)
	if len(gotPair) != 1 || gotPair[0].Source != "transcript" || pairStats.Removed != 1 || pairStats.RemovedBySource["magpie_mirror"] != 1 {
		t.Fatalf("mirror before canonical: got=%+v stats=%+v", gotPair, pairStats)
	}
}

func TestAttributeUniqueAndReasons(t *testing.T) {
	start := at(10)
	bindings := []Binding{
		{TodoID: "t-parent", MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(2 * time.Hour)},
	}
	records := []Record{
		// Unique hit.
		rec("transcript", "a", start, Tokens{In: 10}),
		// Outside interval -> no binding.
		rec("transcript", "b", start.Add(3*time.Hour), Tokens{In: 20}),
		// Summary only -> summary_only even inside interval.
		{Source: "manager", DedupKey: "c", Start: start, Tokens: Tokens{In: 30}, SummaryOnly: true},
		// Explicit source verdict of absent correlation receipt -> missing_evidence.
		{Source: "native_agy", DedupKey: "d", Start: start, MachineID: "m1", SessionID: "s1", MissingEvidence: true, Tokens: Tokens{In: 40}},
		// Aggregated machine/time bucket without session identity -> weak machine_time attribution.
		{Source: "machine_usage", DedupKey: "e", Start: start, MachineID: "m1", Association: AssocMachineTime, Tokens: Tokens{In: 50}},
	}
	results := Attribute(records, bindings)
	byKey := map[string]Result{}
	for _, r := range results {
		byKey[r.Record.DedupKey] = r
	}
	if byKey["a"].Reason != ReasonAttributed || byKey["a"].TodoID != "t-parent" {
		t.Fatalf("a = %+v", byKey["a"])
	}
	if byKey["a"].MatchLevel != MatchRequest {
		t.Fatalf("a match level = %q, want request", byKey["a"].MatchLevel)
	}
	if byKey["b"].Reason != ReasonNoBinding {
		t.Fatalf("b = %+v", byKey["b"])
	}
	if byKey["c"].Reason != ReasonSummaryOnly {
		t.Fatalf("c = %+v", byKey["c"])
	}
	if byKey["d"].Reason != ReasonMissingEvidence {
		t.Fatalf("d = %+v", byKey["d"])
	}
	// An aggregated machine/time bucket with no session identity is never
	// deterministically attributed, even with exactly one covering binding:
	// another concurrent/unbound session could own it. It stays
	// missing_evidence with the sole candidate recorded.
	if byKey["e"].Reason != ReasonMissingEvidence || byKey["e"].MatchLevel != MatchMachineTime ||
		len(byKey["e"].Candidates) != 1 || byKey["e"].Candidates[0] != "t-parent" {
		t.Fatalf("e = %+v", byKey["e"])
	}
}

func TestAttributeMachineTimeNeverDeterministic(t *testing.T) {
	start := at(10)
	// Exactly one binding on the machine: still not attributable without a
	// session/request correlation receipt.
	bindings := []Binding{{TodoID: "t1", MachineID: "m1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)}}
	r := Record{Source: "machine_usage", DedupKey: "z", Start: start, MachineID: "m1"}
	res := Attribute([]Record{r}, bindings)[0]
	if res.Reason != ReasonMissingEvidence || res.TodoID != "" {
		t.Fatalf("res = %+v: machine-time-only must not attribute", res)
	}
}

func TestAttributeMachineTimeMultiBinding(t *testing.T) {
	start := at(10)
	bindings := []Binding{
		{TodoID: "t1", MachineID: "m1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
		{TodoID: "t2", MachineID: "m1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
	}
	// A sessionless bucket lacks session correlation evidence rather than
	// proving one session bound two tasks: it must land in missing_evidence
	// (with candidates and MatchMachineTime), never multi_binding.
	r := Record{Source: "machine_usage", DedupKey: "z", Start: start, MachineID: "m1"}
	res := Attribute([]Record{r}, bindings)[0]
	if res.Reason != ReasonMissingEvidence || res.MatchLevel != MatchMachineTime || len(res.Candidates) != 2 {
		t.Fatalf("res = %+v, want missing_evidence + machine_time + 2 candidates", res)
	}
}

func TestAttributeKnownSessionUnboundAndPartialMinuteOverlap(t *testing.T) {
	minute := at(10)
	bindings := []Binding{
		// Two concurrent tasks on OTHER sessions on the same machine.
		{TodoID: "t-other-1", MachineID: "m1", SessionID: "s-other-1", Start: minute.Add(-time.Hour), End: minute.Add(time.Hour)},
		{TodoID: "t-other-2", MachineID: "m1", SessionID: "s-other-2", Start: minute.Add(-time.Hour), End: minute.Add(time.Hour)},
		// Single mid-minute binding on s-partial (linked 20s into the minute).
		{TodoID: "t-partial", MachineID: "m1", SessionID: "s-partial", Start: minute.Add(20 * time.Second), End: minute.Add(time.Hour)},
		// Two distinct todos partially overlapping the same minute on s-multi.
		{TodoID: "t-m1", MachineID: "m1", SessionID: "s-multi", Start: minute.Add(-5 * time.Minute), End: minute.Add(25 * time.Second)},
		{TodoID: "t-m2", MachineID: "m1", SessionID: "s-multi", Start: minute.Add(35 * time.Second), End: minute.Add(5 * time.Minute)},
		// Adjacent non-overlapping bindings on s-adj: ends at minute start, starts at minute end.
		{TodoID: "t-prev", MachineID: "m1", SessionID: "s-adj", Start: minute.Add(-5 * time.Minute), End: minute},
		{TodoID: "t-next", MachineID: "m1", SessionID: "s-adj", Start: minute.Add(time.Minute), End: minute.Add(5 * time.Minute)},
	}
	records := []Record{
		{Source: "usage_session_shard", DedupKey: "unbound-wm", MachineID: "m1", SessionID: "s-main", Start: minute, WholeMinute: true, Tokens: Tokens{In: 10}},
		{Source: "transcript", DedupKey: "unbound-pt", MachineID: "m1", SessionID: "s-main", Start: minute, WholeMinute: false, Tokens: Tokens{In: 20}},
		{Source: "usage_session_shard", DedupKey: "partial-one", MachineID: "m1", SessionID: "s-partial", Start: minute, WholeMinute: true, Tokens: Tokens{In: 30}},
		{Source: "usage_session_shard", DedupKey: "partial-two", MachineID: "m1", SessionID: "s-multi", Start: minute, WholeMinute: true, Tokens: Tokens{In: 40}},
		{Source: "usage_session_shard", DedupKey: "adj-none", MachineID: "m1", SessionID: "s-adj", Start: minute, WholeMinute: true, Tokens: Tokens{In: 50}},
	}
	got := Attribute(records, bindings)
	byKey := map[string]Result{}
	for _, r := range got {
		byKey[r.Record.DedupKey] = r
	}
	if r := byKey["unbound-wm"]; r.Reason != ReasonNoBinding || len(r.Candidates) != 0 {
		t.Fatalf("unbound-wm = %+v, want no_binding with no candidates", r)
	}
	if r := byKey["unbound-pt"]; r.Reason != ReasonNoBinding || len(r.Candidates) != 0 {
		t.Fatalf("unbound-pt = %+v, want no_binding with no candidates", r)
	}
	if r := byKey["partial-one"]; r.Reason != ReasonMissingEvidence || len(r.Candidates) != 1 || r.Candidates[0] != "t-partial" {
		t.Fatalf("partial-one = %+v, want missing_evidence [t-partial]", r)
	}
	if r := byKey["partial-two"]; r.Reason != ReasonMultiBinding || len(r.Candidates) != 2 || r.Candidates[0] != "t-m1" || r.Candidates[1] != "t-m2" {
		t.Fatalf("partial-two = %+v, want multi_binding [t-m1 t-m2]", r)
	}
	if r := byKey["adj-none"]; r.Reason != ReasonNoBinding || len(r.Candidates) != 0 {
		t.Fatalf("adj-none = %+v, want no_binding", r)
	}
}

// TestAttributeSessionUniqueIsDeterministic pins the positive path: a record
// carrying machine+session identity inside exactly one binding is attributed
// even when other machines/tasks exist.
func TestAttributeSessionUniqueIsDeterministic(t *testing.T) {
	start := at(10)
	bindings := []Binding{
		{TodoID: "t1", MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
		{TodoID: "t2", MachineID: "m1", SessionID: "s2", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
	}
	r := Record{Source: "transcript", DedupKey: "q", Start: start, MachineID: "m1", SessionID: "s1", RequestID: "req1"}
	res := Attribute([]Record{r}, bindings)[0]
	if res.Reason != ReasonAttributed || res.TodoID != "t1" || res.MatchLevel != MatchRequest {
		t.Fatalf("res = %+v", res)
	}
}

func TestAttributeMultiBindingNeverSplit(t *testing.T) {
	start := at(10)
	bindings := []Binding{
		{TodoID: "t1", MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
		{TodoID: "t2", MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
	}
	r := rec("transcript", "x", start, Tokens{In: 100})
	res := Attribute([]Record{r}, bindings)[0]
	if res.Reason != ReasonMultiBinding || len(res.Candidates) != 2 {
		t.Fatalf("res = %+v", res)
	}
}

func TestBindingHalfOpenInterval(t *testing.T) {
	b := Binding{Start: at(10), End: at(11)}
	if !b.Contains(at(10)) {
		t.Fatal("start must be included")
	}
	if b.Contains(at(11)) {
		t.Fatal("end must be excluded")
	}
	if b.Contains(at(9)) {
		t.Fatal("before start excluded")
	}
}

func TestReconcileClosesExactly(t *testing.T) {
	start := at(10)
	bindings := []Binding{{TodoID: "t1", MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)}}
	records := []Record{
		rec("transcript", "a", start, Tokens{In: 100, CacheRead: 500, CacheWrite: 10, Out: 20, Requests: 1}),
		rec("transcript", "b", start.Add(2*time.Hour), Tokens{In: 50, CacheRead: 0, Out: 5, Requests: 1}),
		{Source: "manager", DedupKey: "c", Start: start, SummaryOnly: true, Tokens: Tokens{In: 25, Out: 5}},
	}
	results := Attribute(records, bindings)
	rec2 := Reconcile(results)
	if !rec2.Reconciled {
		t.Fatalf("reconciliation not closed: %+v", rec2.ByType)
	}
	var in TypePartition
	for _, p := range rec2.ByType {
		if p.TokenType == "in" {
			in = p
		}
		if p.Diff != 0 {
			t.Fatalf("type %s diff %d", p.TokenType, p.Diff)
		}
	}
	if in.SourceTotal != 175 || in.Attributed != 100 || in.Unattributed != 75 {
		t.Fatalf("in partition wrong: %+v", in)
	}
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestRatesZeroDenominatorAndLayers(t *testing.T) {
	tasks := []TaskFacts{
		{WindowDelivered: true, FirstAcceptanceExists: true, FirstPassed: boolPtr(true), QualityReworks: intPtr(0), AcceptanceCount: intPtr(1), Tokens: Tokens{In: 100, CacheWrite: 20, CacheRead: 880}},
		{WindowDelivered: true, FirstAcceptanceExists: true, FirstPassed: boolPtr(false), QualityReworks: intPtr(1), UpgradeHandoffs: 1, UpgradeConcluded: 1, UpgradeFirstPassed: 1},
		{WindowDelivered: true, FirstAcceptanceExists: true, FirstPassed: boolPtr(false), QualityReworks: intPtr(2)},
		// Window consumption without an in-window delivery stays out of the
		// outcome denominators but still carries cache consumption.
		{WindowDelivered: false, Tokens: Tokens{In: 50, CacheRead: 50}},
	}
	r := SummarizeRates(tasks)
	if r.FirstPassRate.Numerator != 1 || r.FirstPassRate.Denominator != 3 {
		t.Fatalf("first pass %+v", r.FirstPassRate)
	}
	if got := *r.FirstPassRate.Value; math.Abs(got-1.0/3.0) > 1e-9 {
		t.Fatalf("first pass value %v", got)
	}
	if r.ReworkRate.Numerator != 2 || r.ReworkRate.Denominator != 3 {
		t.Fatalf("rework %+v", r.ReworkRate)
	}
	if r.UpgradeResolutionRate.Numerator != 1 || r.UpgradeResolutionRate.Denominator != 1 {
		t.Fatalf("upgrade %+v", r.UpgradeResolutionRate)
	}
	if r.RouteFulfillmentRate.Value != nil {
		t.Fatal("zero targeted denominator must be null")
	}
	// Cache is a consumption measure over every window-attributed task,
	// including the not-yet-delivered fourth task: read 880+50, denominator
	// (100+20+880)+(50+0+50).
	if r.CacheHitRate.Numerator != 930 || r.CacheHitRate.Denominator != 1100 {
		t.Fatalf("cache hit nums %+v", r.CacheHitRate)
	}
	if got := *r.CacheHitRate.Value; math.Abs(got-930.0/1100.0) > 1e-9 {
		t.Fatalf("cache hit value %v", got)
	}
}

func TestRatesWindowDeliveryPartition(t *testing.T) {
	// Outcome denominators count only window-delivered tasks; consumption
	// still includes a task delivered outside the window but consumed inside.
	tasks := []TaskFacts{
		{WindowDelivered: true, FirstAcceptanceExists: true, FirstPassed: boolPtr(true), Tokens: Tokens{In: 10}},
		{WindowDelivered: false, FirstAcceptanceExists: true, FirstPassed: boolPtr(false), QualityReworks: intPtr(9), Tokens: Tokens{In: 90}},
	}
	r := SummarizeRates(tasks)
	if r.FirstPassRate.Denominator != 1 || r.ReworkRate.Denominator != 1 {
		t.Fatalf("outcome denominators must exclude non-window-delivered: %+v %+v", r.FirstPassRate, r.ReworkRate)
	}
	if r.CacheHitRate.Denominator != 100 {
		t.Fatalf("consumption denominator must include all tasks: %+v", r.CacheHitRate)
	}
}

func TestDurationPercentilesFromRealDurationsOnly(t *testing.T) {
	tasks := make([]TaskFacts, 0, 10)
	for i := 1; i <= 10; i++ {
		tasks = append(tasks, TaskFacts{WindowDelivered: true, DurationSeconds: int64(i * 10)})
	}
	// A missing-duration task (zero) must not enter the sample or read as 0;
	// a consumed-but-not-window-delivered task is excluded from duration too.
	tasks = append(tasks, TaskFacts{})
	tasks = append(tasks, TaskFacts{WindowDelivered: false, DurationSeconds: 9999})
	r := SummarizeRates(tasks)
	if r.DurationCount != 10 {
		t.Fatalf("duration count=%d want 10", r.DurationCount)
	}
	if r.DurationP50 == nil || *r.DurationP50 != 60 {
		t.Fatalf("p50=%v want 60", r.DurationP50)
	}
	if r.DurationP95 == nil || *r.DurationP95 != 100 {
		t.Fatalf("p95=%v want 100", r.DurationP95)
	}
	empty := SummarizeRates(nil)
	if empty.DurationP50 != nil || empty.DurationP95 != nil || empty.DurationCount != 0 {
		t.Fatalf("empty duration percentiles must be null/0: %+v", empty)
	}
}

func TestMissingRatesNullWhenExpectedZero(t *testing.T) {
	rates := MissingRates(map[string]int{"served_model": 0}, MissingFields{ServedModel: 0})
	for _, r := range rates {
		if r.Field == "served_model" && r.Rate != nil {
			t.Fatalf("expected null rate, got %v", *r.Rate)
		}
	}
}

func TestQuantileNearestRank(t *testing.T) {
	if got := Quantile([]int64{10, 20, 30, 40}, 0.5); got != 20 && got != 30 {
		t.Fatalf("p50 = %d", got)
	}
	if got := Quantile(nil, 0.95); got != 0 {
		t.Fatalf("empty quantile = %d", got)
	}
	if got := Quantile([]int64{10, 20, 30}, math.NaN()); got != 0 {
		t.Fatalf("NaN quantile = %d, want 0", got)
	}
	if got := Quantile([]int64{10, 20, 30}, math.Inf(-1)); got != 10 {
		t.Fatalf("-Inf quantile = %d, want 10", got)
	}
	if got := Quantile([]int64{10, 20, 30}, math.Inf(1)); got != 30 {
		t.Fatalf("+Inf quantile = %d, want 30", got)
	}
}

func TestDeduplicateOrphanMirrorNoCollapseOrPrefixCollision(t *testing.T) {
	base := at(10)
	// Two anonymous orphan mirrors (empty DedupKey and empty RequestID) from the
	// same source represent distinct observations and must not collapse onto
	// "mirror:<source>:".
	anon := []Record{
		{Source: "magpie_mirror", MirrorOf: "missing-1", Start: base, Tokens: Tokens{In: 10, Requests: 1}},
		{Source: "magpie_mirror", MirrorOf: "missing-2", Start: base, Tokens: Tokens{In: 20, Requests: 1}},
	}
	keptAnon, statsAnon := Deduplicate(anon)
	if len(keptAnon) != 2 || statsAnon.Removed != 0 {
		t.Fatalf("anonymous orphan mirrors collapsed: kept=%d stats=%+v", len(keptAnon), statsAnon)
	}

	// An orphan mirror with empty DedupKey and non-empty RequestID must not
	// collide with a non-mirror record whose DedupKey happens to be
	// "mirror:<source>:<req>", nor suffer ":" delimiter ambiguity in Source.
	mixed := []Record{
		{Source: "transcript", DedupKey: "mirror:magpie:req-1", Start: base, Tokens: Tokens{In: 100, Requests: 1}},
		{Source: "magpie", MirrorOf: "missing-a", RequestID: "req-1", Start: base, Tokens: Tokens{In: 50, Requests: 1}},
		{Source: "magpie:req", MirrorOf: "missing-b", RequestID: "1", Start: base, Tokens: Tokens{In: 60, Requests: 1}},
		{Source: "magpie", MirrorOf: "missing-c", RequestID: "req:1", Start: base, Tokens: Tokens{In: 70, Requests: 1}},
		// Exact duplicate orphan mirror with same (Source, RequestID) should still collapse.
		{Source: "magpie", MirrorOf: "missing-a", RequestID: "req-1", Start: base, Tokens: Tokens{In: 55, Requests: 1}},
	}
	keptMixed, statsMixed := Deduplicate(mixed)
	if len(keptMixed) != 4 || statsMixed.Removed != 1 || statsMixed.RemovedBySource["magpie"] != 1 {
		t.Fatalf("orphan mirror namespace collision: kept=%d (%+v) stats=%+v", len(keptMixed), keptMixed, statsMixed)
	}
}

func TestDeduplicateStrongerPrefersRichIdentityOrderIndependently(t *testing.T) {
	base := at(10)
	sparse := Record{
		Source:   "bucket",
		DedupKey: "k1",
		Start:    base,
		Tokens:   Tokens{In: 100, Requests: 1},
		Evidence: EvidenceUsageEvent,
	}
	rich := Record{
		Source:      "transcript",
		DedupKey:    "k1",
		Start:       base,
		MachineID:   "m1",
		SessionID:   "s1",
		RequestID:   "req-1",
		Association: AssocRequest,
		Tokens:      Tokens{In: 100, Requests: 1},
		Evidence:    EvidenceUsageEvent,
	}

	keptAB, statsAB := Deduplicate([]Record{sparse, rich})
	keptBA, statsBA := Deduplicate([]Record{rich, sparse})
	if len(keptAB) != 1 || keptAB[0].SessionID != "s1" || keptAB[0].RequestID != "req-1" {
		t.Fatalf("[sparse, rich] dropped identity: got=%+v", keptAB)
	}
	if len(keptBA) != 1 || keptBA[0] != keptAB[0] {
		t.Fatalf("order-dependent winner: AB=%+v BA=%+v", keptAB, keptBA)
	}
	if statsAB.RemovedBySource["bucket"] != 1 || statsBA.RemovedBySource["bucket"] != 1 {
		t.Fatalf("order-dependent RemovedBySource: AB=%+v BA=%+v", statsAB, statsBA)
	}
}

func TestAttributeEmptyTodoBindingDoesNotShadowRealTodo(t *testing.T) {
	start := at(10)
	bindings := []Binding{
		{TodoID: "", AttemptOrdinal: 0, MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
		{TodoID: "t1", AttemptOrdinal: 2, MachineID: "m1", SessionID: "s1", Start: start.Add(-time.Hour), End: start.Add(time.Hour)},
	}
	r := rec("transcript", "a", start, Tokens{In: 10})
	res := Attribute([]Record{r}, bindings)[0]
	if res.Reason != ReasonAttributed || res.TodoID != "t1" || res.Attempt != 2 {
		t.Fatalf("empty TodoID binding shadowed real match: %+v", res)
	}
}

func TestRapidDeduplicateOrderIndependenceAndInvariants(t *testing.T) {
	base := at(10)
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 14).Draw(t, "n")
		sources := []string{"transcript", "magpie", "magpie:sub", "bucket"}
		dedupKeys := []string{"", "k1", "k2", "mirror:magpie:r1", "mirror:magpie:"}
		mirrorRefs := []string{"", "k1", "k2", "missing"}
		evidences := []Evidence{EvidenceNone, EvidenceUsageEvent, EvidenceHeader, ""}
		machines := []wireids.MachineID{"", "m1", "m2"}
		sessions := []wireids.SessionID{"", "s1", "s2"}
		reqIDs := []RequestID{"", "r1", "r2", "sub:r1"}
		assocs := []Association{AssocNone, AssocMachineTime, AssocSession, AssocRequest}

		records := make([]Record, n)
		for i := range n {
			records[i] = Record{
				Source:          rapid.SampledFrom(sources).Draw(t, "src"),
				DedupKey:        rapid.SampledFrom(dedupKeys).Draw(t, "dk"),
				MirrorOf:        rapid.SampledFrom(mirrorRefs).Draw(t, "mo"),
				MachineID:       rapid.SampledFrom(machines).Draw(t, "m"),
				SessionID:       rapid.SampledFrom(sessions).Draw(t, "s"),
				RequestID:       rapid.SampledFrom(reqIDs).Draw(t, "req"),
				Start:           base.Add(time.Duration(rapid.IntRange(0, 3).Draw(t, "min")) * time.Minute),
				Tokens:          Tokens{In: int64(rapid.IntRange(0, 3).Draw(t, "in")), Out: int64(rapid.IntRange(0, 2).Draw(t, "out")), Requests: rapid.IntRange(0, 2).Draw(t, "reqs")},
				Evidence:        rapid.SampledFrom(evidences).Draw(t, "ev"),
				Association:     rapid.SampledFrom(assocs).Draw(t, "assoc"),
				ServedModel:     rapid.SampledFrom([]string{"", "m-a"}).Draw(t, "sm"),
				ServedEffort:    rapid.SampledFrom([]string{"", "high"}).Draw(t, "se"),
				SummaryOnly:     rapid.Bool().Draw(t, "sum"),
				MissingEvidence: rapid.Bool().Draw(t, "me"),
			}
		}

		kept1, stats1 := Deduplicate(records)
		if stats1.Input != len(records) || stats1.Removed != len(records)-len(kept1) {
			t.Fatalf("stats mismatch: input=%d kept=%d removed=%d", stats1.Input, len(kept1), stats1.Removed)
		}
		removedSum := 0
		for _, v := range stats1.RemovedBySource {
			removedSum += v
		}
		if removedSum != stats1.Removed {
			t.Fatalf("RemovedBySource sum=%d != Removed=%d", removedSum, stats1.Removed)
		}

		rev := slices.Clone(records)
		slices.Reverse(rev)
		kept2, stats2 := Deduplicate(rev)
		if len(kept1) != len(kept2) || stats1.Removed != stats2.Removed {
			t.Fatalf("reverse changed count: %+v vs %+v", stats1, stats2)
		}
		for src, cnt := range stats1.RemovedBySource {
			if stats2.RemovedBySource[src] != cnt {
				t.Fatalf("reverse changed RemovedBySource[%q]: %d vs %d", src, cnt, stats2.RemovedBySource[src])
			}
		}
		for src, cnt := range stats2.RemovedBySource {
			if stats1.RemovedBySource[src] != cnt {
				t.Fatalf("reverse changed RemovedBySource[%q]: %d vs %d", src, stats1.RemovedBySource[src], cnt)
			}
		}

		sortRecs := func(in []Record) []Record {
			cp := slices.Clone(in)
			slices.SortFunc(cp, func(a, b Record) int {
				if stronger(a, b) {
					return 1
				}
				if stronger(b, a) {
					return -1
				}
				if a.DedupKey < b.DedupKey {
					return -1
				}
				if a.DedupKey > b.DedupKey {
					return 1
				}
				return 0
			})
			return cp
		}
		s1, s2 := sortRecs(kept1), sortRecs(kept2)
		if !slices.Equal(s1, s2) {
			t.Fatalf("reverse changed winning records:\nforward=%+v\nreverse=%+v", s1, s2)
		}
	})
}

func TestRapidQuantileInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		vals := rapid.SliceOfN(rapid.Int64Range(-1000, 1000), 0, 20).Draw(t, "vals")
		if got := Quantile(vals, math.NaN()); got != 0 {
			t.Fatalf("NaN quantile = %d, want 0", got)
		}
		q1 := rapid.Float64Range(-2, 2).Draw(t, "q1")
		q2 := rapid.Float64Range(-2, 2).Draw(t, "q2")
		if q1 > q2 {
			q1, q2 = q2, q1
		}
		v1, v2 := Quantile(vals, q1), Quantile(vals, q2)
		if len(vals) == 0 {
			if v1 != 0 || v2 != 0 {
				t.Fatalf("empty vals returned %d, %d", v1, v2)
			}
			return
		}
		lo, hi := slices.Min(vals), slices.Max(vals)
		if v1 < lo || v1 > hi || v2 < lo || v2 > hi {
			t.Fatalf("quantile out of range [%d,%d]: v1=%d v2=%d", lo, hi, v1, v2)
		}
		if v1 > v2 {
			t.Fatalf("non-monotonic quantile: q1=%v->%d q2=%v->%d", q1, v1, q2, v2)
		}
	})
}
