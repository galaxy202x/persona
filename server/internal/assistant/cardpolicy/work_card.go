package cardpolicy

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// WorkCard constructs the question interaction for a work state waiting on the user.
func WorkCard(machine string, c proto.Session, w proto.WorkState, id, toolName, sessionTitle string, ttl time.Duration, now time.Time) proto.Interaction {
	ix := proto.Interaction{
		ID: id, MachineID: machine, SessionID: c.SessionID, SessionTitle: sessionTitle, Cwd: c.Cwd,
		Kind: proto.IxQuestion, ToolName: toolName, Summary: w.Line, Questions: w.Questions, CanCancel: true, NoHandBack: true,
		CreatedAt: now.UTC(), ExpiresAt: w.TurnAt.Add(ttl).UTC(),
	}
	if c.Agent != "" && c.Agent != "claude" {
		ix.Agent, ix.AgentLabel = c.Agent, c.AgentLabel
	}
	return ix
}

// MarkWorkCardDefers marks options that the manager settles locally without messaging the agent.
func MarkWorkCardDefers(ix proto.Interaction, isLocal func(proto.Question, string) bool) proto.Interaction {
	ix.Questions = append([]proto.Question(nil), ix.Questions...)
	for i, q := range ix.Questions {
		q.Options = append([]proto.QuestionOption(nil), q.Options...)
		for j, o := range q.Options {
			if o.Action != "" || q.MultiSelect {
				continue
			}
			if isLocal(q, o.Label) {
				q.Options[j].Action = proto.QuestionOptionDefer
			}
		}
		ix.Questions[i] = q
	}
	return ix
}

// WorkResolutionIsContinue reports whether r selects an offered retry/handled option rather than free-text input.
func WorkResolutionIsContinue(ix proto.Interaction, r proto.Resolution, continueOnly bool, canonical func(string) string) bool {
	if r.Cancel || r.Dismiss || !continueOnly {
		return false
	}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		offered := false
		for _, opt := range q.Options {
			if opt.Label == a || canonical(opt.Label) == canonical(a) {
				offered = true
				break
			}
		}
		if !offered {
			return false
		}
	}
	return true
}

// ParseWorkResolution collects non-empty answers paired with ix's questions and their canonical keys.
func ParseWorkResolution(ix proto.Interaction, r proto.Resolution, skipKey string, isDeferred func(proto.Question, string) bool, canonical func(string) string) ([][2]string, map[string]bool) {
	var items [][2]string
	only := map[string]bool{}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		items = append(items, [2]string{q.Question, a})
		if isDeferred(q, a) {
			only[skipKey] = true
		} else {
			only[canonical(a)] = true
		}
	}
	return items, only
}

// JoinWorkAnswerSummary joins non-empty trimmed answer strings with "; ".
func JoinWorkAnswerSummary(answers []string) string {
	parts := make([]string, 0, len(answers))
	for _, a := range answers {
		if a = strings.TrimSpace(a); a != "" {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, "; ")
}

// PrependLinkQuestion prepends an authorization link question and caps the card at 4 questions.
func PrependLinkQuestion(questions []proto.Question, q proto.Question) []proto.Question {
	out := append([]proto.Question{q}, questions...)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// WorkDefers reports whether canonicalized answers consist solely of a local defer choice.
func WorkDefers(only map[string]bool, skip, notNow, stop, hold string) bool {
	return len(only) == 1 && (only[skip] || only[notNow] || only[stop] || only[hold])
}

// IsWorkContinueOnly reports whether parsed answers select only a continue/retry/authed option.
func IsWorkContinueOnly(itemCount int, only map[string]bool, retry, handled, authed string) bool {
	return itemCount > 0 && len(only) == 1 && (only[retry] || only[handled] || only[authed])
}

// WorkResolutionSends reports whether resolving ix with r sends a message to the agent.
func WorkResolutionSends(ix proto.Interaction, r proto.Resolution, skip, notNow, stop, hold, wait string, isDeferred func(proto.Question, string) bool, canonical func(string) string) bool {
	if r.Cancel || r.Dismiss {
		return false
	}
	items, only := ParseWorkResolution(ix, r, skip, isDeferred, canonical)
	return len(items) > 0 && !WorkDefers(only, skip, notNow, stop, hold) && !(len(only) == 1 && only[wait])
}
