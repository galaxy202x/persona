package memoryapp

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Ticket numbers are identifiers, not fuzzy terms. Compare complete digit runs
// so neither a truncated prefix nor a different last digit can match.
var recallNumber = lazyre.New(`[0-9]{5,}`)

func (e Entry) evidenceText() string {
	if e.record.Observation {
		return strings.TrimPrefix(e.record.Text, inferencePrefix(e.record.SourceRefs))
	}
	return e.record.Text
}

func inferencePrefix(refs []string) string {
	return "[Inference from " + strings.Join(refs, ", ") + "] "
}

// RankedRecall keeps semantic-only hits. Prefer direct evidence, then refine
// just the first two groups of three using distinct query terms. Preserve the
// provider order on ties and leave the long tail in semantic order.
func (m Merged) RankedRecall(query string) []Entry {
	return m.rankedRecall(query, FactCandidates)
}

// MainRecall looks beyond the automatic shortlist for corroborated direct
// evidence. The caller still checks live sources and gates the visible results.
func (m Merged) MainRecall(query string) []Entry {
	return m.rankedRecall(query, 64)
}

// Undated facts retain provider order against each other.
func compareFactScore(scores map[string]int, a, b Entry) int {
	if diff := scores[b.ID()] - scores[a.ID()]; diff != 0 {
		return diff
	}
	left, _ := time.Parse(time.RFC3339Nano, a.record.UpdatedAt)
	right, _ := time.Parse(time.RFC3339Nano, b.record.UpdatedAt)
	return right.Compare(left)
}

func (m Merged) rankedRecall(query string, window int) []Entry {
	ids := recallNumber.FindAllString(query, -1)
	var facts, observations []Entry
	for _, e := range m.entries {
		if len(ids) > 0 {
			found := recallNumber.FindAllString(e.evidenceText(), -1)
			if !slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(found, id) }) {
				continue
			}
		}
		if e.record.Observation {
			observations = append(observations, e)
		} else {
			facts = append(facts, e)
		}
	}
	terms := sceneTerms(query)
	lower := strings.ToLower(query)
	head := facts[:min(len(facts), window)]
	scores := make(map[string]int, len(head))
	for i, e := range head {
		// Standing instructions are not direct answers.
		if e.IsStanding() {
			continue
		}
		seen := map[string]bool{}
		scanTerms(e.evidenceText(), true, func(term string) bool {
			if _, ok := slices.BinarySearch(terms, term); ok && !seen[term] {
				seen[term] = true
				scores[e.ID()]++
			}
			return false
		})
		// A single incidental word cannot promote a distant result.
		if window > FactCandidates && e.matchesRecallSubject(lower) {
			scores[e.ID()] += relevantTerms
		} else if i >= FactCandidates && scores[e.ID()] < relevantTerms {
			delete(scores, e.ID())
		}
	}
	slices.SortStableFunc(head, func(a, b Entry) int { return compareFactScore(scores, a, b) })
	return append(facts, observations...)
}

// MainFactCandidates checks the visible shortlist only. Rank is relative, so
// a descriptive query needs at least one shared term or named subject. Keep
// semantic recall for terse topics and exact IDs already checked by RankedRecall.
func MainFactCandidates(query string, entries []Entry) []Entry {
	if len(entries) == 0 || recallNumber.MatchString(query) {
		return entries
	}
	terms := slices.DeleteFunc(sceneTerms(mainQuestions.Replace(query)), func(term string) bool { return memrecall.EntityStopwords[term] })
	if len(terms) < 2 {
		return entries
	}
	lower := strings.ToLower(query)
	match := func(term string) bool {
		_, ok := slices.BinarySearch(terms, term)
		return ok
	}
	return slices.DeleteFunc(entries, func(e Entry) bool {
		if scanTerms(e.evidenceText(), true, match) {
			return false
		}
		return !e.matchesRecallSubject(lower)
	})
}

func (e Entry) matchesRecallSubject(lower string) bool {
	// AutoFact admits only a single project for scoped records.
	if e.where != nil && len(e.where.Places) == 1 {
		if _, ok := memrecall.MatchEntityInQuery(lower, string(e.where.Places[0].ID)); ok {
			return true
		}
	}
	for _, subject := range e.subjects() {
		if _, ok := memrecall.MatchEntityInQuery(lower, subject); ok {
			return true
		}
	}
	return false
}

// Operational verbs and scope labels describe many unrelated assignments.
// i18n-ignore: query vocabulary, not UI copy.
var taskFiller = lazyre.New(`(?i)工作|项目|卡片|页面|评审|验收|核对|检查|共享|决定|其他|上次|任务|确认|发布|\b(?:cards?|pages?|review|verify|project|acceptance|release|task|check)\b`)

// ProjectWorkerCandidates filters only authorized entries. A project name
// identifies a partition, not the topic of every fact in that partition.
func ProjectWorkerCandidates(query string, entries []Entry) []Entry {
	topic := taskFiller.ReplaceAllString(query, " ")
	terms := slices.DeleteFunc(sceneTerms(topic), func(t string) bool { return memrecall.EntityStopwords[t] })
	if len(terms) == 0 {
		return entries
	}
	lower := strings.ToLower(topic)
	short := len(sceneTerms(query)) <= relevantTerms
	return slices.DeleteFunc(entries, func(e Entry) bool {
		if e.where == nil && short {
			return false
		}
		var scope []string
		if e.where != nil && len(e.where.Places) == 1 {
			slug := strings.ToLower(string(e.where.Places[0].ID))
			scope = append(strings.FieldsFunc(slug, func(r rune) bool { return r == '-' || r == '_' }), slug)
		}
		for _, subject := range e.subjects() {
			if slices.Contains(scope, strings.ToLower(subject)) {
				continue
			}
			if _, ok := memrecall.MatchEntityInQuery(lower, subject); ok {
				return false
			}
		}
		text := sceneFiller.Replace(e.evidenceText())
		if e.where != nil {
			return !scanTerms(text, true, func(term string) bool {
				_, ok := slices.BinarySearch(terms, term)
				return ok && !slices.Contains(scope, strings.ToLower(term))
			})
		}
		match := termMatch{terms: terms, scene: true}
		return !scanTerms(text, true, match.hit)
	})
}

// RankedWorkerFacts applies the recall window after authorization and relevance filtering.
func RankedWorkerFacts(query string, entries []Entry) []Entry {
	return (Merged{entries: entries}).rankedRecall(taskFiller.ReplaceAllString(query, " "), len(entries))
}

// HasFactAnchor checks for a non-filler term in an already corroborated turn.
func HasFactAnchor(query string) bool { return len(sceneTerms(query)) > 0 }

// HasFactSubject rules out filler and one incidental keyword.
func HasFactSubject(query string) bool { return len(sceneTerms(query)) >= relevantTerms }

// Strip interrogatives before bigram extraction so fragments spanning
// the question word and the object cannot count as independent evidence.
var mainQuestions = strings.NewReplacer("哪个", " ", "哪种", " ", "哪款", " ", "哪些", " ") // i18n-ignore: query vocabulary

// FuseMainFacts ranks direct, authorized evidence together. Require stronger
// overlap for local text than for a provider's semantic shortlist.
func FuseMainFacts(query string, local, semantic []Entry, binding ...string) []Entry {
	requested := evidenceFor(query)
	diagnosis := incidentQuestion.MatchString(query)
	answers := map[string]bool{}
	coverage := map[string]factCoverage{}
	subject := mainQuestions.Replace(foldDecisionList(query))
	terms := sceneTerms(subject)
	allTerms := splitTerms(subject, true)
	// Relative rank alone is insufficient even for terse queries. A short
	// topic can supply one term, while longer queries need corroboration.
	required := 1
	if len(terms) > 1 && len(allTerms) >= 3 {
		required = 2
	}
	lower := strings.ToLower(query)
	ids := recallNumber.FindAllString(query, -1)
	scores := map[string]int{}
	topics := map[string]string{}
	var out []Entry
	// Break ties in favor of evidence independently selected by semantic
	// recall. Stronger local constraints still win on score.
	for i, e := range slices.Concat(semantic, local) {
		isLocal := i >= len(semantic)
		text := e.evidenceText()
		facets := evidenceFor(text)
		if !requested.applicable(facets) {
			continue
		}
		overlap := requested.overlap(facets)
		rule := isLocal && e.SourceRef() == "owner:working-rules"
		decision := isLocal && strings.HasSuffix(e.SourceRef(), "/memory.jsonl")
		seen := map[string]bool{}
		matched := map[string]bool{}
		if decision {
			text = foldDecisionList(text)
		}
		scanTerms(text, true, func(t string) bool {
			if decision {
				if _, ok := slices.BinarySearch(allTerms, t); ok {
					matched[t] = true
				}
			}
			if _, ok := slices.BinarySearch(terms, t); ok && (!memrecall.EntityStopwords[t] || !isLocal && len(allTerms) == 1) {
				seen[t] = true
			}
			return false
		})
		if isLocal {
			if e.SourceRef() != "" {
				var matchedTerms []string
				for _, term := range terms {
					if seen[term] {
						matchedTerms = append(matchedTerms, term)
					}
				}
				topics[e.ID()] = e.SourceRef() + "\x00" + strings.Join(matchedTerms, " ")
			}
			// An accepted choice can name defaults and constraints that are
			// common filler in ordinary prose. Require a specific anchor as well.
			corroborated := decision && len(seen) > 0 && len(matched) >= max(4, (len(allTerms)+4)/5)
			supported := overlap.has(delivery|readReceipt) || overlap.has(deployment|runtimeState) ||
				overlap.has(theme|screenshot) || overlap.has(role|shared) || overlap.has(role|private) || overlap.has(unbound|role) || overlap.has(waiting|polling) || overlap.has(language|reporting)
			if rule && !requested.allowsRule(overlap) && !(draftTransition(query) && draftTransition(text)) {
				continue
			}
			if len(seen) < max(2, (len(terms)+4)/5) && !corroborated && !supported && !rule {
				continue
			}
			if len(ids) > 0 && !slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(recallNumber.FindAllString(text, -1), id) }) {
				continue
			}
		} else if len(ids) == 0 && len(seen) < required && !e.matchesRecallSubject(lower) {
			continue
		}
		score := len(seen)
		if decision {
			score = len(matched) + 3
		}
		if len(binding) == 1 && binding[0] != "" && (e.SourceRef() == "project:"+binding[0] || strings.HasPrefix(e.SourceRef(), "projects/"+binding[0]+"/") || e.where != nil && e.WorkerFact(binding[0])) {
			score += 5
		}
		// A named topic carries the same weight across both sources.
		for term := range seen {
			if len(term) >= 3 && term[0] >= 'a' && term[0] <= 'z' && strings.Contains(query, strings.ToUpper(term[:1])+term[1:]) {
				score += 3
				break
			}
		}
		// A complete visual comparison adds verification detail only after
		// the record qualifies on its own merits.
		if requested.has(verification) && facets.has(screenshot|pairedThemes) {
			overlap.mask |= screenshot | pairedThemes
		}
		score += 2 * overlap.count()
		if rule {
			score += 7
		}
		if requested.has(unbound) && facets.has(global|shared) {
			score += 6
		}
		if requested.has(role|private) && facets.has(role|shared|private) {
			score += 6
		}
		if overlap.has(unbound) || overlap.has(bound) {
			score += 5
		}
		// A verified operating rule or a recorded cause answers the request
		// more directly than a progress note repeating every query term.
		answers[e.ID()] = rule && overlap.has(browser|webPage) ||
			diagnosis && isLocal && strings.HasSuffix(e.SourceRef(), "/log.md") &&
				len(seen) >= 2 && incidentExplanation.MatchString(text)
		coverage[e.ID()] = factCoverage{terms: seen, facets: overlap}
		scores[e.ID()] = score
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b Entry) int {
		if a.Inferred() != b.Inferred() {
			if a.Inferred() {
				return 1
			}
			return -1
		}
		if answers[a.ID()] != answers[b.ID()] {
			if answers[a.ID()] {
				return -1
			}
			return 1
		}
		return compareFactScore(scores, a, b)
	})
	unique := map[string]bool{}
	covered := map[string]bool{}
	var primary, additional []Entry
	for _, e := range out {
		key := strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(e.evidenceText()), " ")), ".!?。！？") // i18n-ignore: sentence punctuation cutset, not copy
		// For narrative summaries, collapse repeated word sets under the same
		// scope. Keep the order of accepted decisions intact:
		// exchanging two arguments can reverse a constraint.
		if topic := topics[e.ID()]; topic != "" && strings.HasSuffix(e.SourceRef(), "/summary.md") {
			if repeated := summaryKey(key); repeated != "" {
				if unique[repeated] {
					continue
				}
				unique[repeated] = true
			}
		}
		if unique[key] {
			continue
		}
		unique[key] = true
		topic := topics[e.ID()]
		if topic != "" && covered[topic] {
			// Keep contradictory or additional evidence available after novel topics.
			additional = append(additional, e)
			continue
		}
		if topic != "" {
			covered[topic] = true
		}
		primary = append(primary, e)
	}
	preferCoverage(primary, coverage)
	ranked := append(primary, additional...)
	return ranked[:min(len(ranked), FactCandidates)]
}
