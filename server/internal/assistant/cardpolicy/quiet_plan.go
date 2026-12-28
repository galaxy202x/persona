package cardpolicy

import (
	"cmp"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrOnlyTheirAnswer refuses an answer that a conversation gives to a question or a plan of a shared Codex.
var ErrOnlyTheirAnswer = errors.New("only the user's own answer reaches this Codex, so its card stays: ask the user to answer it there")

// PlanRings reports whether the owner is pushed about ix although its task is quiet: a plan of a shared Codex, which no
// conversation can answer or hand on.
func PlanRings(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPlan && CodexObserverCard(ix) && !ix.Private && !identity.InSpace(ix.Cwd)
}

// QuietPlan is that push. The words name the task and nothing of what the plan says.
func QuietPlan(l i18n.Lang, ix proto.Interaction) (title, body string, ok bool) {
	if !PlanRings(ix) {
		return "", "", false
	}
	return i18n.T(l, "push.plan_title"), i18n.T(l, "assistant-tasks.codex_plan_waits", i18n.Args{"task": cmp.Or(ix.TaskTitle, ix.SessionTitle)}), true
}

// AlertedNote is what a conversation is told after such a plan, so that the owner does not hear of it twice; "" for any other card.
func AlertedNote(ix proto.Interaction) string {
	if !PlanRings(ix) {
		return ""
	}
	return "\n\n" + strings.TrimSpace(prompts.RenderPlanAlerted())
}
