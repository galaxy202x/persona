package memoryapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSceneRequestStripsTurnProvenanceBeforeMemoryQuery(t *testing.T) {
	t.Run("leading context block", func(t *testing.T) {
		query := "<persona-context kind=\"context\">metadata</persona-context>\nwhat changed"
		got := NewScene("", "", nil, "").WithQuery(query).Request(false).Query
		if got != "what changed" {
			t.Fatalf("query = %q, want only the owner text", got)
		}
	})
	t.Run("supervision relay has no owner query", func(t *testing.T) {
		query := prompts.RelayMessageText("Review the pending task check", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-qa-1")
		got := NewScene("", "", nil, "").WithQuery(query).Request(false).Query
		if got != "" {
			t.Fatalf("query = %q, want no supervision text in memory search", got)
		}
	})
}
