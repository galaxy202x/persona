package tonecards_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestResolveConversationTitle(t *testing.T) {
	lookup := func(_ context.Context, _, target string) string {
		switch target {
		case "oc_named":
			return "Project review"
		case "oc_same":
			return "oc_same"
		default:
			return ""
		}
	}

	tests := []struct {
		name        string
		ref         assistantwire.ToneConversation
		storedTitle string
		hasSession  bool
		wantTitle   string
		wantKnown   bool
	}{
		{name: "empty", ref: "", wantKnown: false},
		{name: "stored", ref: "conv_known", storedTitle: "Project review", wantTitle: "Project review", wantKnown: true},
		{name: "empty stored title", ref: "conv_new", hasSession: true, wantTitle: "New chat", wantKnown: true},
		{name: "connector", ref: "lark:oc_named", wantTitle: "Project review", wantKnown: true},
		{name: "raw connector title", ref: "lark:oc_same", wantKnown: false},
		{name: "unknown connector", ref: "lark:oc_missing", wantKnown: false},
		{name: "malformed reference", ref: "missing-session", wantKnown: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			title, known := tonecards.ResolveConversationTitle(context.Background(), tc.ref, tc.storedTitle, tc.hasSession, lookup, "New chat")
			if known != tc.wantKnown || title != tc.wantTitle {
				t.Fatalf("ResolveConversationTitle() = %q, %v; want %q, %v", title, known, tc.wantTitle, tc.wantKnown)
			}
		})
	}
}
