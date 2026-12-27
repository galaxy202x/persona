package tonecards_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func planConversation(t *testing.T, conversation assistantwire.ToneConversation) tonecards.Ask {
	t.Helper()
	c := tonecards.New(newHost(&memSets{}))
	ask, err := c.Plan(t.Context(), "example-style", assistantwire.ToneProposal{
		Base:         0,
		Conversation: conversation,
		Cards:        []assistantwire.ToneCardDraft{casualDraft()},
	})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	return ask
}

func TestToneProposalConversationShowsStoredTitle(t *testing.T) {
	ask := planConversation(t, "lark:oc_secret-reference").WithConversationTitle("Project review", true)
	summary := ask.Summary(i18n.En)
	if !strings.Contains(summary, "Only for this conversation: Project review") {
		t.Fatalf("summary did not use the stored title:\n%s", summary)
	}
	if strings.Contains(summary, "oc_secret-reference") {
		t.Fatalf("summary echoed the raw conversation reference:\n%s", summary)
	}
}

func TestToneProposalUnknownConversationShowsUnknownReference(t *testing.T) {
	ask := planConversation(t, "lark:oc_forged-reference").WithConversationTitle("", false)
	summary := ask.Summary(i18n.En)
	if !strings.Contains(summary, "Only for this conversation: unknown conversation reference") {
		t.Fatalf("summary did not mark the reference unknown:\n%s", summary)
	}
	if strings.Contains(summary, "oc_forged-reference") {
		t.Fatalf("summary echoed the raw unknown reference:\n%s", summary)
	}
}

func TestToneProposalConversationTitleSurvivesCardInput(t *testing.T) {
	ask := planConversation(t, "conv_known").WithConversationTitle("Project review", true)
	raw, err := json.Marshal(ask)
	if err != nil {
		t.Fatal(err)
	}
	var restored tonecards.Ask
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if got := restored.Summary(i18n.En); !strings.Contains(got, "Only for this conversation: Project review") {
		t.Fatalf("restored summary = %q", got)
	}
}
