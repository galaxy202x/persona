package prompts

import (
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// RefusalID starts the client id that assistant/refused_by_persona goes to Codex with. Codex keeps the id of a message in its
// record, and gives one to each message typed in its own terminal. So the id says whose a line is; its words can be anybody's.
const RefusalID = "persona-refused:"

// OwnerRefusalID starts the client id that the owner's words on a refusal go to Codex with (assistant/refused): theirs, and no answer
// to anything Codex asked.
const OwnerRefusalID = "owner-refusal:"

// refusedHead starts assistant/refused, which older versions used for a rule's words too.
const refusedHead = "（没有执行）" // i18n-ignore: in the conversations of older versions

// ruleWords are the sentences with which a read-only session refuses, and boundaryRe what a task's boundary says (taskboundary).
var (
	ruleWords  = i18n.NewCatalogMatcher(func(key string) bool { return strings.HasPrefix(key, "node-dispatch-readonly.deny_") })
	boundaryRe = lazyre.New(`^Blocked by task boundary_constraints \([a-z_]+\): [^\n]+$`)
)

// RenderRefusedByPersona is what a Codex turn is told when the user did not refuse, but a rule of the session or a supervisor
// (assistant/refused_by_persona).
func RenderRefusedByPersona(reason string) string {
	return render("assistant/refused_by_persona", reason)
}

// SaidByPersona says whether a user message in a Codex conversation is Persona's word on a refused action. clientID is the id that
// Codex kept with it. Versions before the id sent a rule's words as the owner's: a message without one is Persona's only when it is
// nothing but such a sentence, and does not open its turn.
func SaidByPersona(text, clientID string, opensTurn bool) bool {
	if clientID != "" || opensTurn {
		return strings.HasPrefix(clientID, RefusalID)
	}
	reason, old := strings.CutPrefix(strings.TrimSpace(text), refusedHead)
	return old && (boundaryRe.MatchString(reason) || ruleWords.Key(reason) != "")
}
