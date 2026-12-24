package prompts

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

const workflowObservationAnswer = `{
  "summary": [],
  "facts": [],
  "mentions": [],
  "assertions": [],
  "observations": [{
    "facet": "workflow",
    "domain": "work",
    "confidence": "high",
    "text": "Move the library catalog in ordered stages",
    "choice": "inventory records -> validate identifiers -> switch shelves",
    "workflow_kind": "action_flow",
    "task_type": "build_and_ship",
    "task_hint": "library catalog migration",
    "steps": ["inventory records", "validate identifiers", "switch shelves"],
    "anti_patterns": ["switch before identifier validation"],
    "exit_criteria": "every sampled record resolves",
    "impact": {"moment": "task_start", "action": "check each ordered stage before switching the catalog", "object": "library catalog migration"},
    "evidence": [{"n": 1, "quote": "inventory records, validate identifiers, then switch shelves"}]
  }]
}`

func TestDailySchemaAcceptsWorkflowStructure(t *testing.T) {
	if !schema.DailyAtLeast(schema.DailyPrompt, 24) {
		t.Fatalf("DailyPrompt = %q, want daily/24 or later", schema.DailyPrompt)
	}
	if errs := verify.Conforms(DailySchema, workflowObservationAnswer, 10); len(errs) > 0 {
		t.Fatalf("structured workflow answer does not conform: %v", errs)
	}

	// An omitted or empty optional array remains valid for older/smaller models.
	emptySteps := strings.Replace(workflowObservationAnswer,
		`"steps": ["inventory records", "validate identifiers", "switch shelves"],`, `"steps": [],`, 1)
	if errs := verify.Conforms(DailySchema, emptySteps, 10); len(errs) > 0 {
		t.Fatalf("empty optional steps array does not conform: %v", errs)
	}

	invalid := strings.Replace(workflowObservationAnswer, `"task_type": "build_and_ship"`, `"task_type": "invented_bucket"`, 1)
	if errs := verify.Conforms(DailySchema, invalid, 10); len(errs) == 0 {
		t.Fatal("invalid task_type unexpectedly conforms")
	}
}
