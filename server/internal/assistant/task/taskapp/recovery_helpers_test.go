package taskapp

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// The rendered prompt (from the prompts template) and escalation text carry the stable marker and the sentinel name.
func TestSentinelRecoveryText(t *testing.T) {
	p := prompts.RenderSentinelRecovery(prompts.SentinelRecovery{
		Marker:  SentinelRecoveryMarker,
		Attempt: 1,
		Cap:     2,
	})
	if !strings.HasPrefix(p, SentinelRecoveryMarker) || !strings.Contains(p, "resume attempt 1 of 2") {
		t.Fatalf("resume prompt malformed: %q", p)
	}
	d := SentinelEscalationDetail(2)
	if !strings.Contains(d, "No response requested.") || !strings.Contains(d, "2") {
		t.Fatalf("escalation detail malformed: %q", d)
	}
	if id := SentinelRecoveryMsgID("todo1", "ep", 1); !strings.Contains(id, "sentinel-recovery:todo1:ep:1") {
		t.Fatalf("msg id malformed: %q", id)
	}
}
