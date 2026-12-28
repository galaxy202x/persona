package projection

import (
	"strings"
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The Core task summary carries the provenance and revision markers the legacy /todos row gave extensions, so a
// sync client can keep optimistic concurrency, direction and source checks on the new routes.
func TestSummaryCarriesReadFields(t *testing.T) {
	facts := todoview.Facts{
		ID:             "todo_readfields",
		Title:          "Read fields",
		UpdatedAt:      time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		DirectionID:    "dir-alpha",
		StateRevision:  7,
		OwnerRequested: true,
		Kind:           "concern",
		InboxItem:      "inbox_1",
		SplitFrom:      "todo_abcd1234ef56",
		MergedInto:     "todo_1234abcd5678",
	}
	summary := Summary(assistantwire.AssistantID, &facts, assistantwire.TodoSummary{}, nil, false)
	if summary.StateRevision != 7 || summary.DirectionID != "dir-alpha" || !summary.OwnerRequested ||
		summary.Kind != "concern" || summary.InboxItem != "inbox_1" ||
		string(summary.SplitFrom) != "todo_abcd1234ef56" || string(summary.MergedInto) != "todo_1234abcd5678" {
		t.Fatalf("summary dropped provenance fields: %+v", summary)
	}
}

// Extension readers keep the explicit direction and markers but not the resolved direction pair; the generic JSON
// rewriter removes links to tasks they are not shown (covered for split_from/merged_into below).
func TestExtensionSummaryKeepsExplicitDirectionAndDropsResolved(t *testing.T) {
	facts := todoview.Facts{ID: "todo_visible", Title: "Visible", UpdatedAt: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC),
		DirectionID: "dir-alpha", EffectiveDirectionID: "dir-effective", EffectiveDirectionName: "Effective"}
	type row struct{ ID string }
	shown := ShownTo[struct{ ID string }](true, []struct{ ID string }{{ID: "todo_visible"}},
		func(r struct{ ID string }) string { return r.ID })(Summary(assistantwire.AssistantID, &facts, assistantwire.TodoSummary{}, nil, false))
	if shown.DirectionID != "dir-alpha" {
		t.Fatalf("explicit direction withheld: %+v", shown)
	}
	if shown.EffectiveDirectionID != "" || shown.EffectiveDirectionName != "" {
		t.Fatalf("resolved direction leaked: %+v", shown)
	}
}

// A finished answer naming a hidden task through the new link fields loses those fields, exactly as it does for the
// older part_of/after fields; the field-name-agnostic rewriter covers fields added later.
func TestAnswerDropsHiddenTaskLinksInNewFields(t *testing.T) {
	const hiddenID = "todo_abcd1234ef56"
	n := NamesWithout(map[string]string{hiddenID: "Private"}, nil, nil, nil, "Related to-do")
	answer := `{"tasks":[{"id":"todo_visible","split_from":"` + hiddenID +
		`","merged_into":"` + hiddenID + `","owner_requested":true}]}`
	out, err := n.Answer([]byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), hiddenID) {
		t.Fatalf("hidden task id survived: %s", out)
	}
}
