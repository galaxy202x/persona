package botcard

import (
	"encoding/json"
	"testing"
)

func TestSelectMultiDisablesRequired(t *testing.T) {
	opts := []Option{
		{Label: "Alpha", Value: "a"},
		{Label: "Beta", Value: "b"},
	}

	multi := Select("q0", "Pick some", opts, true)
	if multi["tag"] != "multi_select_static" {
		t.Fatalf("multi Select tag = %v, want multi_select_static", multi["tag"])
	}
	req, ok := multi["required"]
	if !ok {
		t.Fatalf("multi Select missing required field: %#v", multi)
	}
	if b, isBool := req.(bool); !isBool || b {
		t.Fatalf("multi Select required = %#v, want false", req)
	}

	single := Select("q1", "Pick one", opts, false)
	if single["tag"] != "select_static" {
		t.Fatalf("single Select tag = %v, want select_static", single["tag"])
	}
	if _, hasReq := single["required"]; hasReq {
		t.Fatalf("single Select should not set required field: %#v", single)
	}

	card := NewCard("Question", Orange, "Answer").Form(
		"answers",
		[]any{multi, single, Input("t0", "", "Or write your own", false)},
		Submit("Submit", Primary, "qs_submit", map[string]any{"form": "1"}),
	)
	var payload struct {
		Body struct {
			Elements []struct {
				Tag      string           `json:"tag"`
				Elements []map[string]any `json:"elements"`
			} `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal([]byte(card.JSON()), &payload); err != nil {
		t.Fatalf("unmarshal card JSON: %v", err)
	}
	if len(payload.Body.Elements) != 1 || payload.Body.Elements[0].Tag != "form" {
		t.Fatalf("unexpected form card JSON: %s", card.JSON())
	}
	els := payload.Body.Elements[0].Elements
	if len(els) < 2 {
		t.Fatalf("expected form select elements in %s", card.JSON())
	}
	if els[0]["tag"] != "multi_select_static" || els[0]["required"] != false {
		t.Fatalf("serialized multi_select_static = %#v, want tag=multi_select_static required=false", els[0])
	}
	if els[1]["tag"] != "select_static" {
		t.Fatalf("serialized select_static = %#v, want tag=select_static", els[1])
	}
	if _, hasReq := els[1]["required"]; hasReq {
		t.Fatalf("serialized select_static unexpectedly contains required: %#v", els[1])
	}
}
