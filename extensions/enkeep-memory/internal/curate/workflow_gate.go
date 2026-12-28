package curate

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

// normalizeWorkflowObservation trims and bounds the optional process structure.
// Invalid non-empty closed-set values are a schema failure. Fewer than two
// steps is treated as absent (an older or terse answer may carry one action),
// while surplus steps and anti-patterns are clipped to the published limits.
func normalizeWorkflowObservation(o *schema.Observation) bool {
	kind := strings.TrimSpace(o.WorkflowKind)
	if kind != "" {
		kind = entry.NormalizeWorkflowKind(kind)
		if kind == "" {
			return false
		}
	}
	o.WorkflowKind = kind

	taskType := strings.TrimSpace(o.TaskType)
	if taskType != "" {
		taskType = entry.NormalizeTaskType(taskType)
		if taskType == "" {
			return false
		}
	}
	o.TaskType = taskType
	o.TaskHint = strings.TrimSpace(o.TaskHint)
	o.ExitCriteria = strings.TrimSpace(o.ExitCriteria)

	steps := make([]string, 0, len(o.Steps))
	for _, step := range o.Steps {
		step = strings.TrimSpace(step)
		if step == "" {
			continue
		}
		if utf8.RuneCountInString(step) > maxObsField {
			return false
		}
		steps = append(steps, step)
	}
	if len(steps) < 2 {
		steps = nil
	} else if len(steps) > 5 {
		steps = steps[:5]
	}
	o.Steps = steps

	anti := make([]string, 0, len(o.AntiPatterns))
	for _, warning := range o.AntiPatterns {
		warning = strings.TrimSpace(warning)
		if warning == "" {
			continue
		}
		if utf8.RuneCountInString(warning) > maxObsField {
			return false
		}
		anti = append(anti, warning)
	}
	if len(anti) > 2 {
		anti = anti[:2]
	}
	o.AntiPatterns = anti
	return true
}

// applyWorkflowFallbacks fills fields the deterministic impact and choice
// checks require from the richer process structure.
func applyWorkflowFallbacks(o *schema.Observation) {
	if strings.TrimSpace(o.Choice) == "" && len(o.Steps) >= 2 {
		choice := strings.Join(o.Steps, " -> ")
		if utf8.RuneCountInString(choice) > maxObsField {
			runes := []rune(choice)
			choice = string(runes[:maxObsField])
		}
		o.Choice = choice
	}
	if strings.TrimSpace(o.Impact.Moment) == "task_start" && strings.TrimSpace(o.Impact.Object) == "" {
		if object := firstNonEmpty(o.TaskHint, o.TaskType); object != "" {
			o.Impact.Object = object
		}
	}
}

// directUserWorkflowLines returns the user's own non-agreement lines that were
// typed directly rather than relayed by an assistant, unverified channel turn,
// or dispatch template.
func directUserWorkflowLines(w *verify.Window, own []obsEvidence) []obsEvidence {
	return directUserWorkflowLinesForUnit(nil, w, own)
}

func directUserWorkflowLinesForUnit(u *Unit, w *verify.Window, own []obsEvidence) []obsEvidence {
	if u != nil && (isRecordingUnit(u) || entry.IsAssistantNote(unitOrigin(u.Ref)) || strings.TrimSpace(u.SelfOff) != "") {
		return nil
	}
	out := make([]obsEvidence, 0, len(own))
	for _, x := range own {
		if u != nil && len(u.WhoAuthority) > 0 {
			switch u.WhoAuthority[x.N] {
			case entry.AuthReportedByOther, entry.AuthAIInferred, entry.AuthAutomatedDispatch:
				continue
			}
		}
		if _, ok := isDirectSelfUserLine(w, x); !ok {
			continue
		}
		out = append(out, x)
	}
	return out
}

// workflowPrincipleCue is how a user states a reusable way of working in their
// own words ("always ...", "from now on ...", "before you merge ..."). It reads
// the user's quote only, never the model's own labels.
var workflowPrincipleCue = regexp.MustCompile(`(?i)\b(always|never|every time|each time|whenever|from now on|going forward|in future|in the future|next time|by default|as a rule|my (usual |standard )?(process|workflow|routine|procedure)|the (right |correct )?(way|order|process) (is|to)|make sure (to|you)|before you (start|begin|finish|switch|deploy|merge|commit|ship))\b|每次|总是|永远|务必|以后(都|要|先)|流程是|步骤是`)

// workflowSequenceCue are the words a user uses to lay out the order of a
// procedure they are demonstrating.
var workflowSequenceCue = regexp.MustCompile(`(?i)\b(first|firstly|second|third|then|next|after that|afterwards|finally|lastly|step \d+)\b|(?:^|\s)\d+[.)]\s|首先|先|然后|接着|之后|最后|第[一二三四五六七八九十]步`)

// codingWorkflowMinGrounded is how many character bigrams the observation's
// steps must share with the user's own lines in a coding-agent session. It is
// stricter than the general minimum: a template the assistant wrote must not
// pass on a few common words.
const codingWorkflowMinGrounded = 8

// userLaidOutSequence says whether the user's own wording orders at least two
// stages of a procedure.
func userLaidOutSequence(quote string) bool {
	seen := map[string]bool{}
	for _, m := range workflowSequenceCue.FindAllString(quote, -1) {
		seen[strings.ToLower(strings.TrimSpace(m))] = true
	}
	return len(seen) >= 2
}

// codingAgentWorkflowAllowed is the narrow coding-agent exception: the user
// directly demonstrated or corrected a reusable process, or stated an explicit
// workflow principle, in their own typed words, and the process in the
// observation stands on those words. The model's own labels (durable, reach,
// type, the number of steps) are never evidence for the exception; a one_off
// reach or a software specification can only veto it. The caller has already
// rejected is_software_spec and the dispatched/meta-dev/scheduled session
// classes. Assistant and relayed lines are neither anchor nor grounding.
func codingAgentWorkflowAllowed(w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	return codingAgentWorkflowAllowedForUnit(nil, nil, w, own, o)
}

func codingAgentWorkflowAllowedForUnit(st *store.State, u *Unit, w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	if o.IsSoftwareSpec || strings.EqualFold(strings.TrimSpace(o.Reach), "one_off") {
		return false
	}
	if unitHintAutomated(st, u) {
		return false
	}
	direct := directUserWorkflowLinesForUnit(u, w, own)
	anchored := false
	quotes := make([]string, 0, len(direct))
	for _, x := range direct {
		quotes = append(quotes, x.Quote)
		if fastCue.MatchString(x.Quote) || fastExpandedCue.MatchString(x.Quote) || fastDecisionCue.MatchString(x.Quote) ||
			workflowPrincipleCue.MatchString(x.Quote) || userLaidOutSequence(x.Quote) {
			anchored = true
		}
	}
	if !anchored {
		return false
	}
	process := strings.TrimSpace(o.Choice + " " + strings.Join(o.Steps, " "))
	userWords := strings.Join(quotes, " ")
	if grounded(process, userWords, codingWorkflowMinGrounded) != groundedYes {
		return false
	}
	// Character bigrams alone are a low bar in alphabetic scripts: the user's words must also share
	// content words with the steps, so an unrelated cue cannot carry an assistant-written template.
	return cjkShare(process) >= 0.5 || sharedContentWords(process, userWords) >= 2
}

// sharedContentWords counts the distinct content words (four or more letters,
// compared by their first five letters so "validate" meets "validation") that
// both texts use.
func sharedContentWords(a, b string) int {
	stems := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if r := []rune(w); len(r) >= 4 {
				out[string(r[:min(len(r), 5)])] = true
			}
		}
		return out
	}
	have := stems(b)
	n := 0
	for w := range stems(a) {
		if have[w] {
			n++
		}
	}
	return n
}

// withWorkflowStimulus keeps cited assistant and other-person lines as context
// alongside the user's own primary evidence. Deduplication is by line number
// and quote; the user's rows stay first.
func withWorkflowStimulus(own, all []obsEvidence) []obsEvidence {
	out := slices.Clone(own)
	seen := make(map[string]bool, len(all))
	key := func(x obsEvidence) string {
		return strconv.Itoa(x.N) + "\x00" + x.Quote
	}
	for _, x := range out {
		seen[key(x)] = true
	}
	for _, x := range all {
		k := key(x)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, x)
	}
	return out
}

// hasSubstantiveWorkflowRuling guards dual-track evidence: when other people's
// or the assistant's lines are cited as stimulus, at least one user line must be
// a real modification, decision or correction rather than a bare agreement.
func hasSubstantiveWorkflowRuling(w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	return hasSubstantiveWorkflowRulingForUnit(nil, nil, w, own, o)
}

func hasSubstantiveWorkflowRulingForUnit(st *store.State, u *Unit, w *verify.Window, own []obsEvidence, o schema.Observation) bool {
	if hasDirectUserCorrectionForUnit(st, u, w, own, o) {
		return true
	}
	for _, x := range directUserWorkflowLinesForUnit(u, w, own) {
		if !generic(x.Quote) {
			return true
		}
	}
	return false
}
