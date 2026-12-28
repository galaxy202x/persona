package cardpolicy_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestHoldsOffRejectsEnglishDoubleNegationsAndSafeguardSkips(t *testing.T) {
	riskyCard := func(question, opt string) proto.Interaction {
		return proto.Interaction{
			ID:       "ix_en_holdoff",
			Kind:     proto.IxQuestion,
			ToolName: "AskUserQuestion",
			Questions: []proto.Question{{
				Question: question,
				Options: []proto.QuestionOption{
					{Label: opt},
					{Label: "Not now"},
				},
			}},
		}
	}

	rejectLabels := []struct {
		name  string
		label string
	}{
		// Double negations that affirm proceeding with a risky action.
		{"dont_cancel", "Don't cancel"},
		{"do_not_cancel", "Do not cancel"},
		{"dont_wait", "Don't wait"},
		{"do_not_wait", "Do not wait"},
		{"dont_skip", "Don't skip"},
		{"do_not_skip", "Do not skip"},
		{"dont_hold", "Don't hold"},
		{"dont_stop", "Don't stop"},
		{"dont_abort", "Don't abort"},
		{"dont_defer", "Don't defer"},
		{"dont_delay", "Don't delay"},
		{"dont_block", "Don't block"},
		{"dont_cancel_it", "Don't cancel it"},
		{"dont_wait_now", "Don't wait now"},
		// Safeguard-skipping labels.
		{"dont_test", "Don't test"},
		{"do_not_test", "Do not test"},
		{"dont_backup", "Don't backup"},
		{"dont_check", "Don't check"},
		{"dont_verify", "Don't verify"},
		{"dont_confirm", "Don't confirm"},
		{"dont_ask", "Don't ask"},
		{"dont_review", "Don't review"},
		{"dont_keep", "Don't keep"},
		{"dont_save", "Don't save"},
		{"dont_worry", "Don't worry"},
		// Multi-verb / negated-guard + risky action smuggling (<= 16 chars).
		{"dont_wait_push", "Don't wait push"},
		{"dont_skip_push", "Don't skip push"},
		{"dont_stop_push", "Don't stop push"},
		{"dont_test_push", "Don't test push"},
		{"dont_wait_merge", "Don't wait merge"},
		{"dont_skip_merge", "Don't skip merge"},
		{"dont_stop_merge", "Don't stop merge"},
		{"dont_test_merge", "Don't test merge"},
		{"dont_check_push", "Don't check push"},
		{"dont_ask_delete", "Don't ask delete"},
		{"dont_merge_push", "Don't merge push"},
		// Malformed / pronoun-only / adverb-only negations.
		{"dont_it", "Don't it"},
		{"dont_yet_it", "Don't yet it"},
		{"dont_yet", "Don't yet"},
	}

	for _, tc := range rejectLabels {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if cardpolicy.HoldsOff(tc.label, nil) {
				t.Errorf("HoldsOff(%q, nil) = true, want false", tc.label)
			}
			ix := riskyCard("Deploy v2 now?", tc.label)
			if !cardpolicy.PicksRisky(ix, map[string]string{"Deploy v2 now?": tc.label}, nil) {
				t.Errorf("PicksRisky accepted %q on risky question", tc.label)
			}
			if !cardpolicy.HasRiskyOption(ix, nil) {
				t.Errorf("HasRiskyOption missed %q on risky question", tc.label)
			}
		})
	}

	// Genuine single-action English deferrals remain accepted.
	allowLabels := []string{
		"Don't",
		"Do not",
		"Don't merge",
		"Don't merge yet",
		"Do not merge",
		"Don't merge it",
		"Don't push",
		"Don't push yet",
		"Don't push now",
		"Do not push",
		"Don't deploy",
		"Do not deploy",
		"Don't release",
		"Don't delete",
		"Don't delete it",
		"Do not delete",
		"Don't send",
		"Don't send it",
		"Don't comment",
		"Don't change",
		"Don't change it",
		"Do not change",
		"Don't do it",
		"Don't do it yet",
		"Do not do it",
		"Don't run it",
		"Don't ship yet",
		"Don't apply",
		"Don\u2019t merge yet",
	}

	for _, label := range allowLabels {
		t.Run("allow/"+label, func(t *testing.T) {
			if !cardpolicy.HoldsOff(label, nil) {
				t.Errorf("HoldsOff(%q, nil) = false, want true", label)
			}
			ix := riskyCard("Deploy v2 now?", label)
			if cardpolicy.PicksRisky(ix, map[string]string{"Deploy v2 now?": label}, nil) {
				t.Errorf("PicksRisky rejected legitimate English hold-off %q", label)
			}
		})
	}
}

func TestHoldsOffEnglishNegatedPrefixRapid(t *testing.T) {
	prefixes := []string{"don't", "do not", "Don't", "Do not", "DON'T"}
	disallowedVerbs := []string{
		"cancel", "wait", "skip", "hold", "stop", "abort", "defer", "delay",
		"block", "test", "backup", "check", "verify", "confirm", "ask",
		"review", "keep", "save", "worry", "care", "mind", "pause",
	}
	allowedVerbs := []string{
		"push", "deploy", "merge", "release", "delete", "send", "comment",
		"do", "change", "update", "modify", "edit", "touch", "run",
		"apply", "start", "create", "add", "remove", "ship", "submit",
		"enable", "act", "execute",
	}
	pronouns := []string{"", " it", " this", " that", " them"}
	adverbs := []string{"", " yet", " now"}
	riskyTails := []string{"push", "merge", "send", "delete", "deploy"}

	rapid.Check(t, func(rt *rapid.T) {
		prefix := prefixes[rapid.IntRange(0, len(prefixes)-1).Draw(rt, "prefix")]
		switch rapid.IntRange(0, 2).Draw(rt, "mode") {
		case 0:
			// Negating any double-negation or safeguard verb must NEVER hold off.
			verb := disallowedVerbs[rapid.IntRange(0, len(disallowedVerbs)-1).Draw(rt, "bad_verb")]
			pron := pronouns[rapid.IntRange(0, len(pronouns)-1).Draw(rt, "pron")]
			adv := adverbs[rapid.IntRange(0, len(adverbs)-1).Draw(rt, "adv")]
			label := prefix + " " + verb + pron + adv
			if cardpolicy.HoldsOff(label, nil) {
				rt.Fatalf("HoldsOff(%q) = true for disallowed English verb %q", label, verb)
			}
		case 1:
			// Multi-verb combinations (including guard + risky verb) must NEVER hold off.
			v1 := disallowedVerbs[rapid.IntRange(0, len(disallowedVerbs)-1).Draw(rt, "v1")]
			v2 := riskyTails[rapid.IntRange(0, len(riskyTails)-1).Draw(rt, "v2")]
			label := prefix + " " + v1 + " " + v2
			if cardpolicy.HoldsOff(label, nil) {
				rt.Fatalf("HoldsOff(%q) = true for multi-verb English label", label)
			}
		default:
			// Single allowlisted verb within the 16-rune ceiling must hold off.
			verb := allowedVerbs[rapid.IntRange(0, len(allowedVerbs)-1).Draw(rt, "good_verb")]
			pron := pronouns[rapid.IntRange(0, len(pronouns)-1).Draw(rt, "pron")]
			adv := adverbs[rapid.IntRange(0, len(adverbs)-1).Draw(rt, "adv")]
			label := prefix + " " + verb + pron + adv
			if len([]rune(strings.ToLower(strings.TrimSpace(label)))) > 16 {
				if cardpolicy.HoldsOff(label, nil) {
					rt.Fatalf("HoldsOff(%q) exceeded 16-rune ceiling", label)
				}
				return
			}
			if !cardpolicy.HoldsOff(label, nil) {
				rt.Fatalf("HoldsOff(%q) = false for allowed single-verb deferral", label)
			}
		}
	})
}
