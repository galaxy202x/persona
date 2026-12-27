package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInteractionRequiresReviewWire(t *testing.T) {
	reviewed := Interaction{ID: "ix_review", Kind: IxPermission, RequiresReview: true}
	raw, err := json.Marshal(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); !strings.Contains(got, `"requires_review":true`) {
		t.Fatalf("reviewed interaction JSON = %s", got)
	}
	if got := string(raw); !strings.Contains(got, `"card":{`) || !strings.Contains(got, `"requires_review":true`) {
		t.Fatalf("reviewed card JSON = %s", got)
	}
	if card := reviewed.card(); card == nil || !card.RequiresReview {
		t.Fatalf("pending card did not carry requires_review: %+v", card)
	}

	plain := Interaction{ID: "ix_plain", Kind: IxPermission}
	raw, err = json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); strings.Contains(got, `"requires_review"`) {
		t.Fatalf("default interaction JSON = %s, want the field omitted", got)
	}
	if card := plain.card(); card == nil || card.RequiresReview {
		t.Fatalf("default pending card carried requires_review: %+v", card)
	}

	var decoded Interaction
	if err := json.Unmarshal([]byte(`{"id":"ix_review","requires_review":true}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.RequiresReview {
		t.Fatal("requires_review did not decode as true")
	}
}
