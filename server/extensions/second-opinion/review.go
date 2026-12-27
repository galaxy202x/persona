package secondopinion

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxFindings     = 5
	maxJSONDepth    = 64
	minScanBudget   = 1 << 20
	scanBudgetScale = 32
)

type finding struct {
	Severity                string `json:"severity"`
	Title                   string `json:"title"`
	Detail                  string `json:"detail"`
	EvidenceRef             string `json:"evidence_ref"`
	WhatWouldChangeDecision string `json:"what_would_change_decision"`
}

type rawModelReview struct {
	Outcome        string    `json:"outcome"`
	Summary        string    `json:"summary"`
	Findings       []finding `json:"findings"`
	UncoveredScope []string  `json:"uncovered_scope"`
}

func buildSystemPrompt(kind, lang string) string {
	lang = language(lang)
	name := map[string]string{"en": "English", "zh-Hans": "Simplified Chinese", "ja": "Japanese"}[lang]
	return strings.NewReplacer("{{.Kind}}", kind, "{{.Language}}", name).Replace(string(resource("prompts/review.md")))
}

func parseModelReview(rawText string, lang string) (string, string, []finding, []string, error) {
	lang = language(lang)
	parsed, err := decodeModelReview(rawText)
	if err != nil {
		return "", "", nil, nil, err
	}

	// Filter non-empty findings first, stably prioritize blocking > concern > note,
	// cap to maxFindings, then derive hasBlocking solely from retained items.
	valid := make([]finding, 0, len(parsed.Findings))
	for _, f := range parsed.Findings {
		title := strings.TrimSpace(f.Title)
		detail := strings.TrimSpace(f.Detail)
		if title == "" && detail == "" {
			continue
		}
		valid = append(valid, finding{
			Severity:                normalizeSeverity(f.Severity),
			Title:                   title,
			Detail:                  detail,
			EvidenceRef:             strings.TrimSpace(f.EvidenceRef),
			WhatWouldChangeDecision: strings.TrimSpace(f.WhatWouldChangeDecision),
		})
	}
	slices.SortStableFunc(valid, func(a, b finding) int {
		return cmp.Compare(severityRank(a.Severity), severityRank(b.Severity))
	})
	if len(valid) > maxFindings {
		valid = valid[:maxFindings]
	}
	findings := valid
	hasBlocking := false
	for _, f := range findings {
		if f.Severity == FindingSeverityBlocking {
			hasBlocking = true
			break
		}
	}

	outcome := SecondOpinionNoBlockingFound
	if hasBlocking || (len(findings) > 0 && strings.EqualFold(strings.TrimSpace(parsed.Outcome), SecondOpinionBlockingFound)) {
		outcome = SecondOpinionBlockingFound
	}

	uncovered := make([]string, 0, len(parsed.UncoveredScope))
	for _, item := range parsed.UncoveredScope {
		if s := strings.TrimSpace(item); s != "" {
			uncovered = append(uncovered, s)
		}
	}
	if outcome == SecondOpinionNoBlockingFound && len(uncovered) == 0 {
		uncovered = []string{defaultUncoveredScope(lang)}
	}

	summary := strings.TrimSpace(parsed.Summary)
	if summary == "" {
		summary = defaultSummary(outcome, len(findings), lang)
	}
	return outcome, summary, findings, uncovered, nil
}

func decodeModelReview(raw string) (rawModelReview, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return rawModelReview{}, fmt.Errorf("reviewer returned empty response")
	}

	// Fast path: whole trimmed payload is a single valid review object.
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		if parsed, _, ok := parseReviewCandidate(s); ok {
			return parsed, nil
		}
	}

	lastClose := strings.LastIndexByte(s, '}')
	if lastClose < 0 {
		return rawModelReview{}, fmt.Errorf("reviewer returned invalid JSON: no review object found")
	}

	budget := max(len(s)*scanBudgetScale, minScanBudget)
	var best rawModelReview
	bestScore := 0
	found := false

	for i := 0; i < lastClose && budget > 0; i++ {
		if s[i] != '{' {
			continue
		}
		end, ok := scanJSONObject(s, i, lastClose+1, maxJSONDepth, &budget)
		if !ok {
			continue
		}
		candidate := s[i:end]
		if !mayContainReviewKey(candidate) {
			i = end - 1
			continue
		}
		if parsed, score, valid := parseReviewCandidate(candidate); valid {
			if !found || score >= bestScore {
				best = parsed
				bestScore = score
				found = true
			}
			i = end - 1
			continue
		}
		if json.Valid([]byte(candidate)) {
			i = end - 1
		}
	}
	if found {
		return best, nil
	}
	return rawModelReview{}, fmt.Errorf("reviewer returned invalid JSON: no usable review object found")
}

func parseReviewCandidate(candidate string) (rawModelReview, int, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(candidate), &fields); err != nil || len(fields) == 0 {
		return rawModelReview{}, 0, false
	}
	var parsed rawModelReview
	if err := json.Unmarshal([]byte(candidate), &parsed); err != nil {
		return rawModelReview{}, 0, false
	}
	var hasOutcomeKey, hasFindingsArray, hasSummaryKey, hasUncoveredArray bool
	for k, v := range fields {
		trimmed := bytes.TrimSpace(v)
		switch {
		case strings.EqualFold(k, "outcome"):
			hasOutcomeKey = hasOutcomeKey || (len(trimmed) > 0 && trimmed[0] == '"')
		case strings.EqualFold(k, "findings"):
			hasFindingsArray = hasFindingsArray || (len(trimmed) > 0 && trimmed[0] == '[')
		case strings.EqualFold(k, "summary"):
			hasSummaryKey = hasSummaryKey || (len(trimmed) > 0 && trimmed[0] == '"')
		case strings.EqualFold(k, "uncovered_scope"):
			hasUncoveredArray = hasUncoveredArray || (len(trimmed) > 0 && trimmed[0] == '[')
		}
	}
	trimmedOutcome := strings.TrimSpace(parsed.Outcome)
	hasNonEmptyOutcome := hasOutcomeKey && trimmedOutcome != ""
	hasCanonicalOutcome := hasOutcomeKey &&
		(strings.EqualFold(trimmedOutcome, SecondOpinionBlockingFound) ||
			strings.EqualFold(trimmedOutcome, SecondOpinionNoBlockingFound))
	hasSummary := hasSummaryKey && strings.TrimSpace(parsed.Summary) != ""
	if !hasFindingsArray && !(hasCanonicalOutcome && (hasSummary || hasUncoveredArray)) {
		return rawModelReview{}, 0, false
	}
	score := 0
	if hasCanonicalOutcome {
		score += 3
	} else if hasNonEmptyOutcome {
		score++
	}
	if hasFindingsArray {
		score += 2
	}
	if hasSummary {
		score++
	}
	if hasUncoveredArray {
		score++
	}
	return parsed, score, true
}

func mayContainReviewKey(s string) bool {
	if len(s) < len(`{"outcome":"a"}`) {
		return false
	}
	return containsASCIIFold(s, "outcome") || containsASCIIFold(s, "findings") || strings.Contains(s, `\u`)
}

func containsASCIIFold(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 || len(s) < n {
		return false
	}
	first := lowerNeedle[0]
	upperFirst := first - ('a' - 'A')
	for i := 0; i <= len(s)-n; i++ {
		c := s[i]
		if c != first && c != upperFirst {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func scanJSONObject(s string, start, limit, maxDepth int, budget *int) (int, bool) {
	if start >= limit || s[start] != '{' || *budget <= 0 {
		return 0, false
	}
	first := start + 1
	for first < limit && isJSONSpace(s[first]) {
		first++
		*budget--
		if *budget <= 0 {
			return 0, false
		}
	}
	if first >= limit || (s[first] != '"' && s[first] != '}') {
		*budget--
		return 0, false
	}
	var stack [maxJSONDepth]byte
	stack[0] = '{'
	depth := 1
	inString := false
	escaped := false
	for pos := first; pos < limit; pos++ {
		*budget--
		if *budget < 0 {
			return 0, false
		}
		c := s[pos]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
				continue
			}
			if c < 0x20 {
				return 0, false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			if depth >= maxDepth || depth >= len(stack) {
				return 0, false
			}
			stack[depth] = c
			depth++
		case '}':
			if depth == 0 || stack[depth-1] != '{' {
				return 0, false
			}
			depth--
			if depth == 0 {
				return pos + 1, true
			}
		case ']':
			if depth == 0 || stack[depth-1] != '[' {
				return 0, false
			}
			depth--
		}
	}
	return 0, false
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func normalizeSeverity(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "blocking", "blocker", "critical", "high":
		return FindingSeverityBlocking
	case "note", "info", "low":
		return FindingSeverityNote
	default:
		return FindingSeverityConcern
	}
}

func severityRank(sev string) int {
	switch sev {
	case FindingSeverityBlocking:
		return 0
	case FindingSeverityConcern:
		return 1
	default:
		return 2
	}
}

func defaultUncoveredScope(lang string) string {
	return messages[language(lang)]["default_uncovered"]
}

func defaultSummary(outcome string, findingCount int, lang string) string {
	labels := messages[language(lang)]
	if outcome == SecondOpinionBlockingFound {
		key := "default_summary_blocking_other"
		if findingCount == 1 {
			key = "default_summary_blocking_one"
		}
		return strings.ReplaceAll(labels[key], "{count}", strconv.Itoa(findingCount))
	}
	return labels["default_summary_clear"]
}

func renderReportMarkdown(
	outcome string,
	summary string,
	findings []finding,
	uncovered []string,
	receipts []wire.ReviewFileReceipt,
	provider, model string,
	lang string,
) string {
	labels := messages[language(lang)]
	var b strings.Builder
	outcomeLabel := labels["outcome_clear"]
	if outcome == SecondOpinionBlockingFound {
		outcomeLabel = labels["outcome_blocking"]
	}
	fmt.Fprintf(&b, "**%s** (%s / %s · %s)\n\n%s\n", outcomeLabel, provider, model, labels["advisory"], summary)
	if len(findings) > 0 {
		fmt.Fprintf(&b, "\n### %s\n", labels["findings"])
		for i, f := range findings {
			fmt.Fprintf(&b, "%d. **[%s] %s**\n   %s\n", i+1, f.Severity, f.Title, f.Detail)
			if f.EvidenceRef != "" {
				fmt.Fprintf(&b, "   - %s: `%s`\n", labels["evidence"], f.EvidenceRef)
			}
			if f.WhatWouldChangeDecision != "" {
				fmt.Fprintf(&b, "   - %s: %s\n", labels["reconsider"], f.WhatWouldChangeDecision)
			}
		}
	}
	if len(uncovered) > 0 {
		fmt.Fprintf(&b, "\n### %s\n", labels["scope"])
		for _, item := range uncovered {
			fmt.Fprintf(&b, "- %s\n", item)
		}
	}
	fmt.Fprintf(&b, "\n### %s\n", labels["files"])
	if len(receipts) == 0 {
		fmt.Fprintf(&b, "- %s\n", labels["none"])
	} else {
		for _, r := range receipts {
			trunc := ""
			if r.Truncated {
				trunc = ", " + labels["truncated"]
			}
			fmt.Fprintf(&b, "- `%s` (sha256:`%s`, %d %s%s)\n", r.Path, r.Sha256, r.BytesRead, labels["bytes"], trunc)
		}
	}
	return b.String()
}
