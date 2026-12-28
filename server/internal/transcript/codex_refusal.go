package transcript

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// RefusedNotice stands in a Codex conversation where Persona said that a rule or a supervisor refused an action. To Codex that is
// a user message (`turn/steer`). Read as one, it would be the owner's words, the input of a turn or its end to whoever looks for
// those, so it is a notice from the parser on. The hub words it for each reader.
const RefusedNotice = "Persona 拦下了一个操作，没有执行" // i18n-ignore: the hub words it for each reader

// IsRefusedNotice says whether it stands for such a message.
func IsRefusedNotice(it proto.Item) bool {
	return it.Role == "system" && it.Kind == proto.KindNotice && it.Text == RefusedNotice
}

// saidByPersona is what it, a user message, says when that is Persona's word on a refused action.
func (it *codexItem) saidByPersona(opensTurn bool) (text string, ok bool) {
	var parts []string
	for _, c := range it.Content {
		if c.Type != "text" {
			return "", false // Persona sends no picture with it
		}
		parts = append(parts, c.Text)
	}
	text = strings.Join(parts, "\n")
	return text, prompts.SaidByPersona(text, it.ClientID, opensTurn)
}
