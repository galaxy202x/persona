package decisionformat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A panel that does not fit loses whole sections from its end, so that CardKit's <text_tag>, links and bold markers never
// break under a tight byte budget.
func TestAppendBoundedCollapsibleDropsWholeSections(t *testing.T) {
	c := botcard.NewCard("Pending", botcard.Orange, "Pending")
	c.Markdown(strings.Repeat("x", botcard.MaxBytes-1300))
	kept := "**Task A**\n" + botcard.InlineTag("Irreversible", botcard.Red) + "\n[Take a look](https://example.com/a)"
	dropped := "**Task B**\n" + botcard.InlineTag("Visible to others", botcard.Red) + "\n" + strings.Repeat("details ", 160)
	AppendBoundedCollapsible(c, i18n.En, []string{kept, dropped})
	js := c.JSON()
	if len(js) > botcard.MaxBytes {
		t.Fatalf("card exceeds MaxBytes: %d > %d", len(js), botcard.MaxBytes)
	}
	if err := botcard.ValidateOverflowActions(js); err != nil {
		t.Fatal(err)
	}
	type element struct {
		Tag      string    `json:"tag"`
		Content  string    `json:"content"`
		Expanded bool      `json:"expanded"`
		Padding  string    `json:"padding"`
		Elements []element `json:"elements"`
	}
	var card struct {
		Body struct {
			Elements []element `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(js), &card); err != nil {
		t.Fatal(err)
	}
	var panels []element
	for _, e := range card.Body.Elements {
		if e.Tag == "collapsible_panel" {
			panels = append(panels, e)
		}
	}
	if len(panels) != 1 || panels[0].Expanded || panels[0].Padding == "" || len(panels[0].Elements) != 1 {
		t.Fatalf("panels = %+v, want one, collapsed, with one text", panels)
	}
	if got := panels[0].Elements[0].Content; got != kept {
		t.Fatalf("the panel says\n%s\nwant the first section whole and none of the second", got)
	}
}
