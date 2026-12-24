package entry

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestWorkflowStructureJSONBackwardCompatibleAndClone(t *testing.T) {
	legacy := []byte(`{"id":"w-old","facet":"workflow","text":"Inventory the library shelves","status":"candidate","origin":"behavior"}`)
	var old Entry
	if err := json.Unmarshal(legacy, &old); err != nil {
		t.Fatalf("decode legacy entry: %v", err)
	}
	if old.WorkflowKind != "" || old.TaskType != "" || old.TaskHint != "" ||
		len(old.Steps) != 0 || len(old.AntiPatterns) != 0 || old.ExitCriteria != "" {
		t.Fatalf("legacy entry acquired workflow structure: %+v", old.WorkflowPatch())
	}
	encodedOld, err := json.Marshal(&old)
	if err != nil {
		t.Fatalf("marshal legacy entry: %v", err)
	}
	for _, key := range []string{"workflow_kind", "task_type", "task_hint", "steps", "anti_patterns", "exit_criteria"} {
		if strings.Contains(string(encodedOld), `"`+key+`"`) {
			t.Fatalf("zero workflow field %q must stay omitted", key)
		}
	}

	full := &Entry{
		ID:           "w-new",
		Facet:        Workflow,
		WorkflowKind: WorkflowThinkingFlow,
		TaskType:     TaskIncidentDebug,
		TaskHint:     "fictional build failure triage",
		Steps:        []string{"reproduce with a minimal input", "inspect the earliest divergent stage"},
		AntiPatterns: []string{"change several variables at once"},
		ExitCriteria: "the failing stage and a preventing check are recorded",
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal structured workflow: %v", err)
	}
	var decoded Entry
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode structured workflow: %v", err)
	}
	if decoded.WorkflowKind != full.WorkflowKind || decoded.TaskType != full.TaskType ||
		decoded.TaskHint != full.TaskHint || decoded.ExitCriteria != full.ExitCriteria ||
		!slices.Equal(decoded.Steps, full.Steps) || !slices.Equal(decoded.AntiPatterns, full.AntiPatterns) {
		t.Fatalf("round-trip workflow structure mismatch: %+v", decoded.WorkflowPatch())
	}

	cp := full.Clone()
	cp.Steps[0] = "changed step"
	cp.AntiPatterns[0] = "changed warning"
	if full.Steps[0] == cp.Steps[0] || full.AntiPatterns[0] == cp.AntiPatterns[0] {
		t.Fatal("Clone shares workflow slice backing arrays with the source")
	}
}

func TestWorkflowClassificationPersistentVersusEnvironment(t *testing.T) {
	cases := []struct {
		name string
		e    *Entry
		want MemoryClass
	}{
		{
			name: "ordered checklist without concrete binding stays methodology",
			e:    &Entry{Facet: Workflow, Text: "step 1 inventory records, step 2 validate mappings, step 3 switch the catalog"},
			want: ClassWorkflowPolicy,
		},
		{
			name: "unscoped reusable process stays methodology",
			e:    &Entry{Facet: Workflow, Text: "Sort the recycling by material, rinse each container, then place it in the matching bin"},
			want: ClassWorkflowPolicy,
		},
		{
			name: "project-only scope does not force environment class",
			e:    &Entry{Facet: Workflow, Text: "Review a manuscript before typesetting", Scopes: []Scope{{Kind: ScopeProject, Name: "library-catalog"}}},
			want: ClassWorkflowPolicy,
		},
		{
			name: "command in a step keeps environment class",
			e:    &Entry{Facet: Workflow, Text: "Validate the catalog change", Steps: []string{"open a shell", "run /opt/catalog/check.sh --dry-run"}},
			want: ClassEnvProcedure,
		},
		{
			name: "runtime scope keeps environment class",
			e:    &Entry{Facet: Workflow, Text: "Restart the local service", Scopes: []Scope{{Kind: ScopeRuntime, Name: "catalog-runtime"}}},
			want: ClassEnvProcedure,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyMemoryClassV06(tc.e); got != tc.want {
				t.Fatalf("ClassifyMemoryClassV06 = %q, want %q", got, tc.want)
			}
		})
	}

	legacyEnv := &Entry{
		Facet: Workflow, MemoryClass: ClassOpsRunbook, MemoryClassV06: ClassEnvProcedure,
		Clock: ClockEphemeral, Text: "Restart the worker through /opt/catalog/run.sh",
	}
	if got := ClassifyMemoryClassV06(legacyEnv); got != ClassEnvProcedure {
		t.Fatalf("legacy environment class changed to %q", got)
	}
	if !IsOpsRunbookEntry(legacyEnv) || ClockOf(legacyEnv) != ClockEphemeral {
		t.Fatal("legacy env_procedure must retain ops-runbook gating and Clock C")
	}

	stalePolicy := &Entry{
		Facet: Workflow, MemoryClass: ClassOpsRunbook, MemoryClassV06: ClassWorkflowPolicy,
		Clock: ClockEphemeral, Text: "Align organizers before moving the community garden",
	}
	if IsOpsRunbookEntry(stalePolicy) {
		t.Fatal("workflow_policy with a legacy ops_runbook field must not be treated as environment procedure")
	}
	if got := ClockOf(stalePolicy); got != ClockDeclaration {
		t.Fatalf("ClockOf(stale workflow_policy) = %q, want %q", got, ClockDeclaration)
	}
	if got := DefaultClockKind("catalog_review", Workflow, ClassWorkflowPolicy); got != ClockDeclaration {
		t.Fatalf("DefaultClockKind(workflow_policy) = %q, want %q", got, ClockDeclaration)
	}
}

func TestMergeWorkflowStructureFillsWithoutOverwrite(t *testing.T) {
	dst := &Entry{
		Facet:        Workflow,
		WorkflowKind: WorkflowActionFlow,
		TaskHint:     "catalog review",
		Steps:        []string{"inventory the shelves"},
	}
	src := &Entry{
		Facet:        Workflow,
		WorkflowKind: WorkflowThinkingFlow,
		TaskType:     TaskReviewAndRetro,
		TaskHint:     "different hint",
		Steps:        []string{"validate the mappings", "sample the changed records"},
		AntiPatterns: []string{"switch without a dry run", "skip identifier checks", "third warning"},
		ExitCriteria: "all sampled records resolve",
	}
	if !dst.MergeWorkflowStructure(src) {
		t.Fatal("expected workflow structure merge to report a change")
	}
	if dst.WorkflowKind != WorkflowActionFlow || dst.TaskHint != "catalog review" {
		t.Fatalf("existing wording was overwritten: %+v", dst.WorkflowPatch())
	}
	if dst.TaskType != TaskReviewAndRetro || dst.ExitCriteria != src.ExitCriteria {
		t.Fatalf("missing scalar fields were not filled: %+v", dst.WorkflowPatch())
	}
	if !slices.Equal(dst.Steps, []string{"inventory the shelves"}) {
		t.Fatalf("existing steps were overwritten: %v", dst.Steps)
	}
	if len(dst.AntiPatterns) != 2 {
		t.Fatalf("anti-patterns = %v, want the two-item cap", dst.AntiPatterns)
	}
	if dst.MergeWorkflowStructure(src) {
		t.Fatal("a second merge must be idempotent")
	}
}

// A sensitive detail may sit in the process structure rather than in the
// summary: the sensitivity payload must read every structured text field.
func TestWorkflowPayloadTextsIncludeProcessStructure(t *testing.T) {
	const sensitive = "Doctor diagnosed a synthetic condition and adjusted medication dosage"
	base := func() *Entry {
		return &Entry{Facet: Workflow, Text: "Review a manuscript before typesetting"}
	}
	if got := PayloadCategories(Workflow, base().PayloadTexts()...); len(got) != 0 {
		t.Fatalf("clean workflow payload categories = %v, want none", got)
	}
	cases := map[string]func(e *Entry){
		"task_hint":     func(e *Entry) { e.TaskHint = sensitive },
		"steps":         func(e *Entry) { e.Steps = []string{"open the draft", sensitive} },
		"anti_patterns": func(e *Entry) { e.AntiPatterns = []string{sensitive} },
		"exit_criteria": func(e *Entry) { e.ExitCriteria = sensitive },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			e := base()
			set(e)
			if got := PayloadCategories(e.Facet, e.PayloadTexts()...); !slices.Contains(got, CatHealth) {
				t.Fatalf("PayloadCategories = %v, want %q", got, CatHealth)
			}
		})
	}
	// Facets other than workflow keep their payload unchanged.
	judgement := &Entry{Facet: Judgement, Text: "Review a manuscript before typesetting", Steps: []string{sensitive}}
	if got := PayloadCategories(judgement.Facet, judgement.PayloadTexts()...); len(got) != 0 {
		t.Fatalf("non-workflow payload picked up process structure: %v", got)
	}
}

// The legacy ops-runbook classifier reads the same texts as the v0.6 class.
func TestLegacyClassifyOpsRunbookReadsWorkflowStructure(t *testing.T) {
	for name, e := range map[string]*Entry{
		"step":          {Facet: Workflow, Text: "Validate the catalog change", Steps: []string{"open a shell", "run /opt/catalog/check.sh --dry-run"}},
		"task hint":     {Facet: Workflow, Text: "Validate the catalog change", TaskHint: "restart nginx on the catalog host"},
		"exit criteria": {Facet: Workflow, Text: "Validate the catalog change", ExitCriteria: "curl localhost:8080 answers"},
		"anti pattern":  {Facet: Workflow, Text: "Validate the catalog change", AntiPatterns: []string{"never run docker compose down on the shared host"}},
	} {
		t.Run(name, func(t *testing.T) {
			if !ClassifyOpsRunbook(e) {
				t.Fatal("legacy ClassifyOpsRunbook missed a concrete binding in the process structure")
			}
			if got := ClassifyMemoryClassV06(e); got != ClassEnvProcedure {
				t.Fatalf("ClassifyMemoryClassV06 = %q, want %q (the two classifiers must agree)", got, ClassEnvProcedure)
			}
		})
	}
	clean := &Entry{Facet: Workflow, Text: "Review a manuscript before typesetting", Steps: []string{"read the draft", "mark the changes"}}
	if ClassifyOpsRunbook(clean) || ClassifyMemoryClassV06(clean) != ClassWorkflowPolicy {
		t.Fatal("a process with no concrete binding must stay a methodology")
	}
}
