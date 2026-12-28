package assistantrecovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// neutralFailure is a plain failure text that matches none of the retry / refusal / route / quota predicates, so the
// scheduler-defer decision is driven solely by the error-kind markers.
const neutralFailure = "the runner ended with an unclassified outcome"

// TestDeferSchedulerUsesModelServiceKind pins the third term of the scheduler-defer predicate to the structured
// model-service marker. The "record" marker is the Claude transcript's own classification and must not stand in for
// it: swapping the two made a record-only turn take the durable-scheduler early return instead of the bounded
// recovery chain (ma-review finding on PR #34554).
func TestDeferSchedulerUsesModelServiceKind(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	classify := func(kinds ...string) Verdict {
		// strict=false makes the outer gate true on !strict alone; every other input is neutral so the kind term
		// is the only thing that can open the defer branch.
		return ClassifyFailure(true, false, false, false, false, false, "claude",
			neutralFailure, "", time.Time{}, now, AnsweredRecently, kinds)
	}

	if !classify(ModelServiceFailure).DeferScheduler() {
		t.Fatal("kinds=[model-service] must defer ordinary service failures to the scheduler")
	}
	if !classify(proto.TurnErrorTransient).DeferScheduler() {
		t.Fatal("kinds[0]=TurnErrorTransient must still defer via the transient-kind term")
	}

	recordOnly := [][]string{
		{RecordKind},
		{"", RecordKind}, // the exact ma-review counterexample: a non-strict Claude turn
		{proto.TurnErrorUsageLimit, RecordKind},
	}
	for _, kinds := range recordOnly {
		if classify(kinds...).DeferScheduler() {
			t.Fatalf("kinds=%q must not defer on the record marker alone; only the model-service marker opens that term", kinds)
		}
	}
}

// TestKindMarkerValues guard the wire literals the node root and Codex notify code produce.
func TestKindMarkerValues(t *testing.T) {
	if RecordKind != "record" {
		t.Fatalf("RecordKind = %q, want \"record\"", RecordKind)
	}
	if ModelServiceFailure != "model-service" {
		t.Fatalf("ModelServiceFailure = %q, want \"model-service\"", ModelServiceFailure)
	}
}

func TestOrdinaryQuotaDefersWithoutLocalRetryOrCatalogSwitch(t *testing.T) {
	const gateway = "API Error: Request rejected (429) · upstream account quota usage limit has been reached; an account becomes available again at 13:00 UTC (in 60m)"
	for _, tc := range []struct {
		result, kind string
	}{
		{gateway, proto.TurnErrorTransient},
		{gateway, ""},
		{"API Error: 429 Too many requests", proto.TurnErrorTransient},
		{"Usage limit reached", proto.TurnErrorUsageLimit},
	} {
		v := ClassifyFailure(true, false, false, false, false, false, "claude", tc.result, "", time.Time{}, time.Now(), AnsweredRecently, []string{tc.kind, RecordKind})
		if !v.DeferScheduler() && !v.Stop() || v.Ordinary() {
			t.Errorf("unexpected automatic recovery for %q (%s): %+v", tc.result, tc.kind, v)
		}
	}
}

func TestClassifyFailureSafeguardsRefusalStopsImmediately(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	refusals := []string{
		"API Error: Opus 5.5's safeguards flagged this message",
		"API Error: 500 The model's safeguards flagged this request",
		"API Error: 429 safeguards flagged this message",
		"API Error: Opus 5.5 can't help with this. Start a new session to continue.",
		"API Error: safety classifier refused the request",
		"API Error: content_filter blocked output",
		"API Error: 400 Request blocked due to prohibited content guidelines. Please modify your input and retry.",
		"This request has been flagged for possible cybersecurity risk.",
		"This content was flagged for possible biological risk.",
		"Invalid prompt: we've limited access to this content for safety reasons.",
		"Sample Model can't respond to your last message with this content. Safeguards sometimes flag harmless images.",
	}
	for _, agent := range []string{"claude", "codex"} {
		for _, strict := range []bool{false, true} {
			for _, switched := range []bool{false, true} {
				for _, text := range refusals {
					v := ClassifyFailure(true, strict, false, switched, false, false, agent,
						text, "primary-model", now.Add(-time.Minute), now, AnsweredRecently,
						[]string{proto.TurnErrorTransient, ModelServiceFailure})
					if !v.Stop() || v.Ordinary() || v.DeferScheduler() || v.ToolSearch() || v.Unavailable() {
						t.Fatalf("agent=%s strict=%v switched=%v text=%q: got %+v, want stop-only", agent, strict, switched, text, v)
					}
				}
			}
		}
	}

	// Non-refusal recovery classes stay unchanged.
	if v := ClassifyFailure(true, false, false, false, false, false, "claude",
		"API Error: 503 Service Unavailable", "", time.Time{}, now, AnsweredRecently, nil); !v.DeferScheduler() {
		t.Fatalf("503 non-strict: got %+v, want DeferScheduler", v)
	}
	if v := ClassifyFailure(true, true, false, false, false, false, "claude",
		"API Error: 503 Service Unavailable", "", time.Time{}, now, AnsweredRecently, nil); !v.Ordinary() || v.DeferScheduler() {
		t.Fatalf("503 strict: got %+v, want Ordinary", v)
	}
	if v := ClassifyFailure(true, false, false, false, false, false, "claude",
		"API Error: 429 Too many requests", "", time.Time{}, now, AnsweredRecently, nil); !v.DeferScheduler() {
		t.Fatalf("429 non-strict: got %+v, want DeferScheduler", v)
	}
	if v := ClassifyFailure(true, true, false, false, false, false, "claude",
		"API Error: 429 Too many requests", "", time.Time{}, now, AnsweredRecently, nil); !v.Ordinary() || v.DeferScheduler() {
		t.Fatalf("429 strict: got %+v, want Ordinary", v)
	}
	if v := ClassifyFailure(true, false, false, true, false, false, "claude",
		"There's an issue with the selected model (x). It may not exist or you may not have access to it.",
		"", time.Time{}, now, AnsweredRecently, []string{proto.TurnErrorUser, RecordKind}); !v.Unavailable() || !v.Ordinary() {
		t.Fatalf("switched unavailable model: got %+v, want Unavailable+Ordinary", v)
	}
	if v := ClassifyFailure(true, false, false, false, false, false, "claude",
		"API Error: 400 ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference)",
		"", time.Time{}, now, AnsweredRecently, nil); !v.ToolSearch() || v.Ordinary() {
		t.Fatalf("tool search refused: got %+v, want ToolSearch", v)
	}
}

// Keep node SafeguardsRefusal aligned with the manager's shared sample fixture so node recovery never replays a refusal
// that the hub and web classify as a provider safety refusal.
func TestSafeguardsRefusalMatchesSharedSafetyRefusalSamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "assistant", "safetyrefusal", "testdata", "texts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var samples struct{ Refusals, Others []string }
	if err := json.Unmarshal(raw, &samples); err != nil || len(samples.Refusals) == 0 || len(samples.Others) == 0 {
		t.Fatalf("samples: %+v, %v", samples, err)
	}
	for _, s := range samples.Refusals {
		if !SafeguardsRefusal(s) {
			t.Errorf("SafeguardsRefusal(%q) = false, want true", s)
		}
	}
	for _, s := range samples.Others {
		if SafeguardsRefusal(s) {
			t.Errorf("SafeguardsRefusal(%q) = true, want false", s)
		}
	}
}
