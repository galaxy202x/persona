package secondopinion

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func TestParseModelReviewPrioritizesBlockingAndFiltersEmpty(t *testing.T) {
	t.Run("6th blocking finding is preserved over lower-severity items", func(t *testing.T) {
		payload := rawModelReview{
			Outcome: "no_blocking_found",
			Summary: "Review summary",
			Findings: []finding{
				{Severity: "note", Title: "Note 1", Detail: "d1"},
				{Severity: "concern", Title: "Concern 1", Detail: "d2"},
				{Severity: "note", Title: "Note 2", Detail: "d3"},
				{Severity: "concern", Title: "Concern 2", Detail: "d4"},
				{Severity: "note", Title: "Note 3", Detail: "d5"},
				{Severity: "blocking", Title: "Blocker 6", Detail: "Critical data loss"},
			},
			UncoveredScope: []string{"runtime"},
		}
		raw, _ := json.Marshal(payload)
		outcome, _, findings, _, err := parseModelReview(string(raw), "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound {
			t.Fatalf("outcome = %q, want blocking_found", outcome)
		}
		if len(findings) != 5 {
			t.Fatalf("len(findings) = %d, want 5", len(findings))
		}
		if findings[0].Severity != FindingSeverityBlocking || findings[0].Title != "Blocker 6" {
			t.Fatalf("findings[0] = %+v, want Blocker 6 first", findings[0])
		}
		// Stable ordering within same severity: Concern 1 before Concern 2, Note 1 before Note 2.
		if findings[1].Title != "Concern 1" || findings[2].Title != "Concern 2" || findings[3].Title != "Note 1" || findings[4].Title != "Note 2" {
			t.Fatalf("unexpected stable ordering: %+v", findings)
		}
	})

	t.Run("empty blocking item does not emit blocking_found with empty findings", func(t *testing.T) {
		raw := `{"outcome":"blocking_found","summary":"ok","findings":[{"severity":"blocking","title":"  ","detail":""}],"uncovered_scope":[]}`
		outcome, _, findings, uncovered, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if len(findings) != 0 {
			t.Fatalf("expected 0 findings, got %+v", findings)
		}
		if outcome != SecondOpinionNoBlockingFound {
			t.Fatalf("outcome = %q, want no_blocking_found", outcome)
		}
		if len(uncovered) == 0 {
			t.Fatal("expected non-empty uncovered_scope fallback when no_blocking_found")
		}
	})
}

func TestParseModelReviewExtractsJSONWithProseBracesAndInlineFences(t *testing.T) {
	t.Run("prose containing braces before and after JSON", func(t *testing.T) {
		raw := "Reviewed {config.go, main.go}:\n```json\n" +
			`{"outcome":"blocking_found","summary":"Guard missing","findings":[{"severity":"blocking","title":"Missing nil check","detail":"Check ctx before deref"}],"uncovered_scope":["runtime"]}` +
			"\n```\nNote: also verify {err} propagation."
		outcome, summary, findings, uncovered, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed on prose with braces: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Guard missing" || len(findings) != 1 || len(uncovered) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v uncovered=%v", outcome, summary, findings, uncovered)
		}
	})

	t.Run("unclosed outer fence with inline code fence inside finding detail", func(t *testing.T) {
		raw := "```json\n" +
			`{"outcome":"blocking_found","summary":"Nil deref","findings":[{"severity":"blocking","title":"Guard nil","detail":"Fix:\n` + "```go\\nif x == nil { return }\\n```" + `"}],"uncovered_scope":[]}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed on inline code fence inside JSON string: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Nil deref" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("incidental JSON object in preamble before review payload", func(t *testing.T) {
		raw := "With payload {\"id\": 42} the handler crashes.\n\n" +
			`{"outcome":"blocking_found","summary":"Crash on id=42","findings":[{"severity":"blocking","title":"Panic","detail":"Nil map write"}],"uncovered_scope":["load"]}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed with incidental JSON snippet in prose: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Crash on id=42" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("truncated invalid JSON still returns error", func(t *testing.T) {
		raw := "```json\n{\"outcome\":\"blocking_found\",\"summary\":\"cut off"
		if _, _, _, _, err := parseModelReview(raw, "en"); err == nil {
			t.Fatal("expected error for truncated JSON")
		}
	})
}

func TestParseModelReviewFailsClosedOnNonReviewPayloads(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty string", "   "},
		{"JSON null literal", "null"},
		{"padded JSON null", "  null\n"},
		{"empty JSON object", "{}"},
		{"unrelated error JSON", `{"error":"rate_limited","status":429}`},
		{"envelope wrapping review", `{"result":{"outcome":"blocking_found","summary":"x","findings":[]}}`},
		{"summary only without outcome or findings", `{"summary":"Service unavailable"}`},
		{"non-canonical outcome only", `{"outcome":"pending"}`},
		{"bare canonical outcome without summary or findings", `{"outcome":"no_blocking_found"}`},
		{"empty outcome and null findings", `{"outcome":"  ","findings":null}`},
		{"invalid findings type", `{"outcome":"blocking_found","summary":"bad","findings":"not-an-array"}`},
		{
			"incidental JSON followed by truncated blocking review",
			"With payload {\"id\": 42} the handler crashes.\n\n" +
				`{"outcome":"blocking_found","summary":"Nil map write","findings":[{"severity":"blocking","title":"Crash"`,
		},
		{
			"incidental summary JSON followed by truncated blocking review",
			"Config {\"summary\":\"draft\"} fails.\n\n" +
				`{"outcome":"blocking_found","summary":"cut off`,
		},
		{
			"incidental outcome snippet followed by truncated blocking review",
			"Before {\"outcome\":\"pending\"} and {\"outcome\":\"no_blocking_found\"}\n" +
				`{"outcome":"blocking_found","summary":"cut off`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, summary, findings, uncovered, err := parseModelReview(tc.raw, "en")
			if err == nil {
				t.Fatalf("expected fail-closed error for %q, got outcome=%q summary=%q findings=%+v uncovered=%v",
					tc.raw, outcome, summary, findings, uncovered)
			}
		})
	}
}

func TestParseModelReviewPrefersFullReviewOverPreambleAndPostscriptSnippets(t *testing.T) {
	t.Run("preamble summary snippet does not hijack blocking review", func(t *testing.T) {
		raw := "The payload {\"summary\":\"draft\"} lacks authentication.\n\n" +
			`{"outcome":"blocking_found","summary":"Missing auth check","findings":[{"severity":"blocking","title":"Auth bypass","detail":"Check bearer token"}],"uncovered_scope":["prod"]}`
		outcome, summary, findings, uncovered, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Missing auth check" || len(findings) != 1 || len(uncovered) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v uncovered=%v", outcome, summary, findings, uncovered)
		}
	})

	t.Run("preamble mistyped summary snippet does not block following review", func(t *testing.T) {
		raw := "With {\"summary\":123} validation breaks.\n\n" +
			`{"outcome":"blocking_found","summary":"Schema bug","findings":[{"severity":"blocking","title":"Bad type","detail":"summary must be string"}],"uncovered_scope":["tests"]}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Schema bug" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("full review beats partial review snippet in preamble or postscript", func(t *testing.T) {
		raw := "Before: {\"outcome\":\"no_blocking_found\",\"summary\":\"draft\"}\n" +
			`{"outcome":"blocking_found","summary":"Real blocker","findings":[{"severity":"blocking","title":"Race","detail":"Missing lock"}],"uncovered_scope":["load"]}` +
			"\nAfter: {\"outcome\":\"no_blocking_found\",\"summary\":\"note\"}"
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Real blocker" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("review object inside broken outer brace wrapper is still recovered", func(t *testing.T) {
		raw := `{"broken": unquoted, {"outcome":"blocking_found","summary":"Recovered","findings":[{"severity":"blocking","title":"Bug","detail":"Details"}],"uncovered_scope":["edge"]}}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Recovered" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})
}

func TestParseModelReviewBoundedOnMalformedPayloads(t *testing.T) {
	payloads := []struct {
		name string
		raw  string
	}{
		{"deep unclosed objects", strings.Repeat(`{"a":`, 12000)},
		{"deep unclosed objects with trailing brace", strings.Repeat(`{"a":`, 12000) + "}"},
		{"parity flipping gadget", `{"k":"{"` + strings.Repeat(`,":":",{`, 8000) + "}"},
		{"many tiny empty objects", strings.Repeat("{}", 100000)},
		{"many non-review objects", strings.Repeat(`{"a":1}`, 50000)},
	}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			_, _, _, _, err := parseModelReview(tc.raw, "en")
			elapsed := time.Since(start)
			if err == nil {
				t.Fatalf("expected error on malformed payload %s", tc.name)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("malformed payload %s took %v (expected bounded linear scan)", tc.name, elapsed)
			}
		})
	}
}

func TestLocaleNormalizationPreventsBlankPromptAndMarkdown(t *testing.T) {
	for _, rawLang := range []string{"", "*", "en-US", "en_GB", "zh_CN", "zh-TW", "ja-JP", "fr-FR"} {
		prompt := buildSystemPrompt("plan", rawLang)
		if strings.Contains(prompt, "Respond in  with") {
			t.Fatalf("lang %q produced blank language in prompt: %s", rawLang, prompt)
		}
		outcome, summary, findings, uncovered, err := parseModelReview(`{"outcome":"no_blocking_found","findings":[]}`, rawLang)
		if err != nil {
			t.Fatalf("lang %q: %v", rawLang, err)
		}
		if outcome != SecondOpinionNoBlockingFound || summary == "" || len(uncovered) != 1 || uncovered[0] == "" {
			t.Fatalf("lang %q produced empty defaults: outcome=%q summary=%q uncovered=%v", rawLang, outcome, summary, uncovered)
		}
		md := renderReportMarkdown(outcome, summary, findings, uncovered, nil, "prov", "mod", rawLang)
		if strings.Contains(md, "### \n") || strings.Contains(md, "** **") {
			t.Fatalf("lang %q produced blank markdown labels:\n%s", rawLang, md)
		}
	}
}

// Seeded bounded property test verifying fail-closed parsing, blocking-preservation, finding caps,
// stable severity ordering, and non-empty defaults across randomized model outputs.
func TestParseModelReviewSeededProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5ec0d001, 0x0b1a5e02))
	langs := []string{"", "*", "en", "en-US", "zh-Hans", "zh-CN", "ja", "ja-JP", "de-DE"}
	severities := []string{"blocking", "blocker", "critical", "high", "concern", "warning", "note", "info", "low", ""}
	preambles := []string{
		"",
		"Reviewed {config.go, main.go}:\n",
		"```json\n",
		"With {\"id\":42} and {\"summary\":\"draft\"} it fails:\n",
		"Before {\"outcome\":\"pending\"} and {\"summary\":123}\n",
	}
	postscripts := []string{
		"",
		"\n```",
		"\nNote: inspect {err} and {\"outcome\":\"ok\"}.",
	}

	var validCases, blockingCases, cappedCases, failClosedCases, clearFallbackCases int
	for step := range 400 {
		lang := langs[rng.IntN(len(langs))]
		if step%3 == 0 {
			// Invalid / non-review payloads must always fail closed.
			var raw string
			switch rng.IntN(5) {
			case 0:
				raw = "null"
			case 1:
				raw = "{}"
			case 2:
				raw = `{"error":"rate_limited","code":429}`
			case 3:
				raw = `{"summary":"partial snippet without outcome or findings"}`
			case 4:
				raw = preambles[rng.IntN(len(preambles))] + `{"outcome":"blocking_found","summary":"cut off`
			}
			if _, _, _, _, err := parseModelReview(raw, lang); err == nil {
				t.Fatalf("step %d: expected fail-closed error for %q", step, raw)
			}
			failClosedCases++
			continue
		}

		// Valid review payload with randomized findings, outcome, preamble, and postscript.
		n := rng.IntN(9)
		items := make([]finding, 0, n)
		nonEmptyCount := 0
		hasInputBlocking := false
		for i := range n {
			if rng.IntN(5) == 0 {
				items = append(items, finding{Severity: "blocking", Title: "   ", Detail: ""})
				continue
			}
			sev := severities[rng.IntN(len(severities))]
			norm := normalizeSeverity(sev)
			if norm == FindingSeverityBlocking {
				hasInputBlocking = true
			}
			nonEmptyCount++
			items = append(items, finding{
				Severity: sev,
				Title:    "Title " + string(rune('A'+i)),
				Detail:   "Detail with {braces} and ```code```",
			})
		}
		rawOutcome := "no_blocking_found"
		if rng.IntN(2) == 0 {
			rawOutcome = "blocking_found"
		} else if rng.IntN(4) == 0 {
			rawOutcome = "approve"
		}
		var uncoveredIn []string
		if rng.IntN(2) == 0 {
			uncoveredIn = []string{"  ", "runtime"}
		}
		summaryIn := ""
		if rng.IntN(2) == 0 {
			summaryIn = "Review summary"
		}
		payload := rawModelReview{
			Outcome:        rawOutcome,
			Summary:        summaryIn,
			Findings:       items,
			UncoveredScope: uncoveredIn,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		raw := preambles[rng.IntN(len(preambles))] + string(body) + postscripts[rng.IntN(len(postscripts))]
		outcome, summary, findings, uncovered, err := parseModelReview(raw, lang)
		if err != nil {
			t.Fatalf("step %d: parseModelReview failed on valid review: %v\nraw=%s", step, err, raw)
		}
		validCases++
		if len(findings) > maxFindings {
			t.Fatalf("step %d: len(findings)=%d exceeds %d", step, len(findings), maxFindings)
		}
		if nonEmptyCount > maxFindings {
			cappedCases++
			if len(findings) != maxFindings {
				t.Fatalf("step %d: len(findings)=%d, want %d", step, len(findings), maxFindings)
			}
		}
		for i := 1; i < len(findings); i++ {
			if severityRank(findings[i-1].Severity) > severityRank(findings[i].Severity) {
				t.Fatalf("step %d: findings out of severity order: %+v", step, findings)
			}
		}
		if hasInputBlocking && outcome != SecondOpinionBlockingFound {
			t.Fatalf("step %d: input had blocking finding but outcome=%q", step, outcome)
		}
		if outcome == SecondOpinionBlockingFound {
			blockingCases++
			if len(findings) == 0 {
				t.Fatalf("step %d: blocking_found emitted with empty findings", step)
			}
		}
		if outcome == SecondOpinionNoBlockingFound {
			if len(uncovered) == 0 || uncovered[0] == "" {
				t.Fatalf("step %d: no_blocking_found missing non-empty uncovered_scope: %v", step, uncovered)
			}
			if len(uncoveredIn) == 0 {
				clearFallbackCases++
			}
		}
		if strings.TrimSpace(summary) == "" {
			t.Fatalf("step %d: empty summary", step)
		}
	}

	// Anti-vacuity gates: verify every invariant branch was exercised.
	if validCases == 0 || blockingCases == 0 || cappedCases == 0 || failClosedCases == 0 || clearFallbackCases == 0 {
		t.Fatalf("vacuous property run: valid=%d blocking=%d capped=%d failClosed=%d clearFallback=%d",
			validCases, blockingCases, cappedCases, failClosedCases, clearFallbackCases)
	}
}
