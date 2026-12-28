package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Whose a line in a Codex conversation is: the id that Codex kept with it says so. A line without one is Persona's only when it is,
// whole, what a version before the id wrote, and stands within a turn.
func TestSaidByPersona(t *testing.T) {
	said := RenderRefusedByPersona("This Agent may only read.")
	if !strings.Contains(said, "This Agent may only read.") || !strings.Contains(said, "not the user") {
		t.Fatalf("the model is not told who refused, and why: %s", said)
	}
	rule := func(l i18n.Lang) string {
		return RenderRefused(i18n.T(l, "node-dispatch-readonly.deny_protected_path", i18n.Args{"subject": "~/.ssh/config"}))
	}
	boundary := RenderRefused("Blocked by task boundary_constraints (write_denied): writes are off.")
	for name, tc := range map[string]struct {
		text, id string
		opens    bool
		want     bool
	}{
		"Persona's id":                                 {text: said, id: RefusalID + "turn-1:item-1", want: true},
		"Persona's id, whatever it says":               {text: "Something newer.", id: RefusalID + "turn-1:item-1", want: true},
		"the same words from an app or a terminal":     {text: said, id: "53d34da8-39c5-4e8b-8c31-4b7a3929ebcd"},
		"the owner's own refusal in a rule's words":    {text: rule(i18n.En), id: "owner-refusal:turn-1:item-1"},
		"no id, today's words":                         {text: said},
		"before the id, a rule, English":               {text: rule(i18n.En), want: true},
		"before the id, a rule, Chinese":               {text: rule(i18n.ZhHans), want: true},
		"before the id, a rule, Japanese":              {text: rule(i18n.Ja), want: true},
		"before the id, a boundary of the task":        {text: boundary, want: true},
		"before the id, a rule that opens a turn":      {text: rule(i18n.En), opens: true},
		"before the id, the owner's words":             {text: RenderRefused("Use the other folder.")},
		"before the id, a rule's words in a message":   {text: "What is this? " + rule(i18n.En)},
		"before the id, a rule's words and a question": {text: rule(i18n.En) + "\nWhat does this mean?"},
		"before the id, a boundary and a question":     {text: boundary + "\nWhat does this mean?"},
		"a rule's words without the head":              {text: strings.TrimPrefix(rule(i18n.En), refusedHead)},
	} {
		if got := SaidByPersona(tc.text, tc.id, tc.opens); got != tc.want {
			t.Errorf("%s: %v, want %v: %s", name, got, tc.want, tc.text)
		}
	}
	if ParseInjected(said) != nil {
		t.Error("the words alone are taken for Persona's")
	}
}
