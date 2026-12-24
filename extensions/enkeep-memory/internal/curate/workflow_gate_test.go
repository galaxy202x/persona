package curate

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
)

func TestWorkflowChoiceAndImpactObjectFallbacks(t *testing.T) {
	o := schema.Observation{
		Facet:    string(entry.Workflow),
		Steps:    []string{"inventory the records", "validate the identifiers"},
		TaskHint: "library catalog move",
		Impact:   schema.ObsImpact{Moment: "task_start"},
	}
	if !normalizeWorkflowObservation(&o) {
		t.Fatal("normalize rejected a valid workflow observation")
	}
	applyWorkflowFallbacks(&o)
	if o.Choice != "inventory the records -> validate the identifiers" {
		t.Fatalf("Choice fallback = %q", o.Choice)
	}
	if o.Impact.Object != "library catalog move" {
		t.Fatalf("Impact.Object fallback = %q", o.Impact.Object)
	}

	o2 := schema.Observation{
		Steps:    []string{"reproduce the failure", "inspect the earliest divergent stage"},
		TaskType: entry.TaskIncidentDebug,
		Impact:   schema.ObsImpact{Moment: "task_start"},
	}
	applyWorkflowFallbacks(&o2)
	if o2.Impact.Object != entry.TaskIncidentDebug {
		t.Fatalf("Impact.Object fallback without hint = %q", o2.Impact.Object)
	}
}

func TestNormalizeWorkflowStructureLimits(t *testing.T) {
	badKind := schema.Observation{WorkflowKind: "invented_flow"}
	if normalizeWorkflowObservation(&badKind) {
		t.Fatal("invalid workflow_kind must fail normalization")
	}
	badType := schema.Observation{TaskType: "invented_task"}
	if normalizeWorkflowObservation(&badType) {
		t.Fatal("invalid task_type must fail normalization")
	}
	oneStep := schema.Observation{Steps: []string{"only one action"}}
	if !normalizeWorkflowObservation(&oneStep) || len(oneStep.Steps) != 0 {
		t.Fatalf("one step should be treated as absent, got %v", oneStep.Steps)
	}
	tooMany := schema.Observation{
		Steps:        []string{"a", "b", "c", "d", "e", "f"},
		AntiPatterns: []string{"x", "y", "z"},
	}
	if !normalizeWorkflowObservation(&tooMany) {
		t.Fatal("normalize rejected surplus items")
	}
	if len(tooMany.Steps) != 5 || len(tooMany.AntiPatterns) != 2 {
		t.Fatalf("limits not applied: steps=%d anti=%d", len(tooMany.Steps), len(tooMany.AntiPatterns))
	}
}

func workflowObservation() schema.Observation {
	return schema.Observation{
		Facet:        string(entry.Workflow),
		Type:         "catalog_move",
		Text:         "Move the library catalog by inventorying records, validating identifiers, then switching shelves",
		Situation:    "moving a library catalog",
		TaskType:     entry.TaskReviewAndRetro,
		TaskHint:     "library catalog move",
		Steps:        []string{"inventory the records", "validate the identifiers", "switch the shelves"},
		AntiPatterns: []string{"switch before validating identifiers"},
		ExitCriteria: "every sampled record resolves on the shelves",
		Domain:       entry.Work,
		Confidence:   "high",
		Reach:        "task_kind",
		Impact: schema.ObsImpact{
			Moment: "task_start",
			Action: "check each stage before switching the library catalog",
		},
	}
}

func workflowUnit(ref, kind, day string, lines []norm.Line, who map[int]string) *Unit {
	return &Unit{
		Ref: ref, Entity: srcs.KindAgents, Day: day,
		Meta:  kbsrc.Meta{Kind: kind, Name: "synthetic workflow session"},
		Lines: lines,
		Who:   who,
	}
}

func workflowWindow(u *Unit) *verify.Window {
	all := map[int]norm.Line{}
	shown := map[int]bool{}
	for _, line := range u.Lines {
		all[line.N] = line
		shown[line.N] = true
	}
	return &verify.Window{Chat: u.Ref, Day: u.Day, Kind: u.Meta.Kind, All: all, Shown: shown}
}

func codingSessionCurator(t *testing.T, class entry.SessionClass, ref string) *Curator {
	t.Helper()
	c, _ := newCurator(t, nil, "shadow")
	if c.St.S.SeenSessions == nil {
		c.St.S.SeenSessions = map[string]*store.SeenSession{}
	}
	id := strings.TrimPrefix(ref, srcs.KindAgents+"/")
	c.St.S.SeenSessions[id] = &store.SeenSession{SessionClass: class}
	return c
}

func TestCodingAgentWorkflowDirectDemoAndBlockedClasses(t *testing.T) {
	const day = "2026-12-20"
	userLine := norm.Line{N: 1, Speaker: norm.Me, Body: "For the library catalog move, first inventory the records, then validate the identifiers, and finally switch the shelves."}
	assistantLine := norm.Line{N: 2, Speaker: srcs.SpeakerPersona, Body: "The proposal is to inventory records, validate identifiers, and then switch shelves."}

	t.Run("direct user demonstration passes", func(t *testing.T) {
		ref := "agents/m1/ses-coding-demo"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"}}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != "" {
			t.Fatalf("direct coding-agent workflow rejected: %s", r.rej)
		}
		if !containsFlag(r.e.Flags, entry.FlagWorkflowDirectDemo) {
			t.Fatalf("accepted workflow lacks the direct-demo flag: %v", r.e.Flags)
		}
		if r.e.TaskHint != "library catalog move" || len(r.e.Steps) != 3 || r.e.ExitCriteria == "" {
			t.Fatalf("workflow structure was not mapped: %+v", r.e.WorkflowPatch())
		}
		if entry.IsUntrustedAgentOnly(r.e) {
			t.Fatal("direct-demo workflow must not be treated as agent-only")
		}
	})

	blocked := []struct {
		name  string
		class entry.SessionClass
	}{
		{"dispatched task stays blocked", entry.SessionDispatchedTask},
		{"meta development stays blocked", entry.SessionMetaDev},
		{"scheduled stays blocked", entry.SessionScheduled},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			ref := "agents/m1/ses-blocked-" + strings.ReplaceAll(tc.name, " ", "-")
			u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
			c := codingSessionCurator(t, tc.class, ref)
			o := workflowObservation()
			o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
			r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
			if r.rej == "" {
				t.Fatalf("%s accepted workflow", tc.class)
			}
		})
	}

	t.Run("software specification stays blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-spec"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.IsSoftwareSpec = true
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("software-spec workflow rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})

	t.Run("agent-authored steps stay blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-agent-only"
		u := workflowUnit(ref, "agent", day, []norm.Line{assistantLine}, nil)
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 2, Quote: "inventory records, validate identifiers, and then switch shelves"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej == "" {
			t.Fatal("agent-only workflow accepted")
		}
	})

	t.Run("one-off request stays blocked", func(t *testing.T) {
		ref := "agents/m1/ses-coding-oneoff"
		u := workflowUnit(ref, "agent", day, []norm.Line{userLine}, map[int]string{1: entry.WhoSelf})
		c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
		o := workflowObservation()
		o.Reach = "one_off"
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("one-off workflow rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})
}

func TestWorkflowDualTrackEvidenceRequiresUserRuling(t *testing.T) {
	const day = "2026-12-20"
	assistant := norm.Line{N: 1, Speaker: srcs.SpeakerPersona, Body: "Proposal: inventory records, validate identifiers, then switch the shelves."}
	ruling := norm.Line{N: 2, Speaker: norm.Me, Body: "Yes, but validate the identifiers before switching the shelves."}
	bareAgreement := norm.Line{N: 2, Speaker: norm.Me, Body: "ok"}

	t.Run("assistant proposal plus substantive user modification passes", func(t *testing.T) {
		ref := "chats/library-discussion"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant, ruling}, map[int]string{2: entry.WhoSelf})
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"},
			{N: 2, Quote: "validate the identifiers before switching the shelves"},
		}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != "" {
			t.Fatalf("dual-track workflow rejected: %s", r.rej)
		}
		if len(r.e.Evidence) != 2 {
			t.Fatalf("evidence rows = %d, want user ruling plus assistant context", len(r.e.Evidence))
		}
		if !containsEvidenceWho(r.e.Evidence, entry.WhoSelf) {
			t.Fatal("dual-track evidence lost the user's primary line")
		}
	})

	t.Run("bare agreement does not pass as a ruling", func(t *testing.T) {
		ref := "chats/library-agreement"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant, bareAgreement}, map[int]string{2: entry.WhoSelf})
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"},
			{N: 2, Quote: "ok"},
		}
		r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
		if r.rej != obsAgreementOnly {
			t.Fatalf("bare-agreement rejection = %q, want %q", r.rej, obsAgreementOnly)
		}
	})

	t.Run("assistant-only proposal is rejected", func(t *testing.T) {
		ref := "chats/library-assistant-only"
		u := workflowUnit(ref, "dm", day, []norm.Line{assistant}, nil)
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 1, Quote: "inventory records, validate identifiers, then switch the shelves"}}
		if r := c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o); r.rej == "" {
			t.Fatal("assistant-only workflow accepted")
		}
	})
}

func TestSettleWorkflowPolicyDoesNotSleepAfterQuietActiveDays(t *testing.T) {
	first := "2026-09-01"
	last := "2026-10-15"
	today := "2026-12-20"
	active := []string{}
	for d := last; d <= today; {
		active = append(active, d)
		date, err := time.Parse("2006-01-02", d)
		if err != nil {
			t.Fatalf("bad synthetic date %q: %v", d, err)
		}
		d = date.AddDate(0, 0, 1).Format("2006-01-02")
	}
	// Keep the state's active-day list sorted and inclusive of all earlier dates.
	active = append([]string{first, "2026-09-15", last}, active...)
	sort.Strings(active)
	s := &store.State{ActiveDays: active}

	stable := &entry.Entry{
		Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		MemoryClass: entry.ClassOpsRunbook, MemoryClassV06: entry.ClassWorkflowPolicy,
		Clock: entry.ClockEphemeral, First: first, Last: last, Count: 4,
	}
	tally := Tally{
		For:  []occurrence{{ref: "r1", day: "2026-12-18"}, {ref: "r1", day: "2026-12-19"}},
		Days: []string{"2026-12-18", "2026-12-19"},
	}
	d, _ := Settle(s, stable, tally, today)
	if d.Status != entry.Stable {
		t.Fatalf("persistent workflow status = %q (%s), want stable", d.Status, d.Why)
	}

	env := &entry.Entry{
		Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable,
		MemoryClass: entry.ClassOpsRunbook, MemoryClassV06: entry.ClassEnvProcedure,
		Clock: entry.ClockEphemeral, First: first, Last: last, Count: 4,
	}
	dEnv, _ := Settle(s, env, tally, today)
	if dEnv.Status != entry.Dormant || !strings.Contains(dEnv.Why, "60 days") {
		t.Fatalf("environment procedure decision = %q (%s), want 60-day dormancy", dEnv.Status, dEnv.Why)
	}
}

func containsFlag(flags []string, want string) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

func containsEvidenceWho(ev []entry.Evidence, who string) bool {
	for _, e := range ev {
		if e.Who == who {
			return true
		}
	}
	return false
}

// codingWorkflowCase runs one coding-agent session through checkObservation.
func codingWorkflowCase(t *testing.T, lines []norm.Line, who map[int]string, o schema.Observation) observation {
	t.Helper()
	ref := "agents/m1/ses-coding-" + strings.NewReplacer(" ", "-", "/", "-").Replace(t.Name())
	u := workflowUnit(ref, "agent", "2026-12-20", lines, who)
	c := codingSessionCurator(t, entry.SessionCodingAgent, ref)
	return c.checkObservation(workflowWindow(u), u, nil, triage.TierOwn, o)
}

func TestCodingAgentWorkflowRejectsAssistantTemplateMixedWithPlainRequest(t *testing.T) {
	template := norm.Line{N: 2, Speaker: srcs.SpeakerPersona, Body: "Standard template: first inventory the records, then validate the identifiers, and finally switch the shelves."}
	both := []schema.Evidence{
		{N: 1, Quote: "move the library catalog"},
		{N: 2, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"},
	}
	selfWho := map[int]string{1: entry.WhoSelf}

	t.Run("plain task request plus assistant multi-step template is rejected", func(t *testing.T) {
		request := norm.Line{N: 1, Speaker: norm.Me, Body: "Please move the library catalog to the new building today."}
		o := workflowObservation()
		o.Evidence = both
		r := codingWorkflowCase(t, []norm.Line{request, template}, selfWho, o)
		if r.rej != obsFacetNotAllowed {
			t.Fatalf("mixed conversation rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
		if r.e != nil && containsFlag(r.e.Flags, entry.FlagWorkflowDirectDemo) {
			t.Fatal("assistant template was given the direct-demo exemption")
		}
	})

	t.Run("model self-report alone never admits the workflow", func(t *testing.T) {
		request := norm.Line{N: 1, Speaker: norm.Me, Body: "Please move the library catalog to the new building today."}
		o := workflowObservation()
		o.Type, o.Durable, o.Reach = "correction", true, "every_turn"
		o.Evidence = both
		if r := codingWorkflowCase(t, []norm.Line{request, template}, selfWho, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("self-reported durable/reach/correction rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})

	t.Run("two steps alone do not admit the workflow", func(t *testing.T) {
		request := norm.Line{N: 1, Speaker: norm.Me, Body: "Please move the library catalog to the new building today."}
		o := workflowObservation()
		o.Steps = []string{"inventory the records", "validate the identifiers"}
		o.Evidence = []schema.Evidence{{N: 1, Quote: "move the library catalog"}}
		if r := codingWorkflowCase(t, []norm.Line{request}, selfWho, o); r.rej != obsFacetNotAllowed {
			t.Fatalf("steps-only rejection = %q, want %q", r.rej, obsFacetNotAllowed)
		}
	})

	t.Run("a user principle that the steps do not stand on is rejected", func(t *testing.T) {
		principle := norm.Line{N: 1, Speaker: norm.Me, Body: "Always keep the changelog tidy and short."}
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "Always keep the changelog tidy"},
			{N: 2, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"},
		}
		if r := codingWorkflowCase(t, []norm.Line{principle, template}, selfWho, o); r.rej == "" {
			t.Fatal("assistant template accepted on the strength of an unrelated user principle")
		}
	})

	t.Run("relayed dispatch text is not the user's own demonstration", func(t *testing.T) {
		relayed := norm.Line{N: 1, Speaker: norm.Me, Body: relay.RelayedMark + "first inventory the records, then validate the identifiers, and finally switch the shelves"}
		o := workflowObservation()
		o.Evidence = []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"}}
		if r := codingWorkflowCase(t, []norm.Line{relayed}, selfWho, o); r.rej == "" {
			t.Fatal("relayed text accepted as a direct demonstration")
		}
	})
}

func TestCodingAgentWorkflowStillAdmitsUserAnchoredProcess(t *testing.T) {
	template := norm.Line{N: 2, Speaker: srcs.SpeakerPersona, Body: "Proposal: inventory records, validate identifiers, then switch the shelves."}
	selfWho := map[int]string{1: entry.WhoSelf}
	cases := []struct {
		name  string
		line  string
		quote string
	}{
		{
			"user correction",
			"Stop doing that: validate the identifiers before you switch the shelves, I already told you.",
			"validate the identifiers before you switch the shelves",
		},
		{
			"explicit workflow principle",
			"From now on, always inventory the records, validate the identifiers, and only then switch the shelves.",
			"always inventory the records, validate the identifiers, and only then switch the shelves",
		},
		{
			"own step-by-step demonstration",
			"For the library catalog move, first inventory the records, then validate the identifiers, and finally switch the shelves.",
			"first inventory the records, then validate the identifiers, and finally switch the shelves",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := workflowObservation()
			o.Reach, o.Durable, o.Type = "", false, "catalog_move" // nothing the model self-reports
			o.Evidence = []schema.Evidence{{N: 1, Quote: tc.quote}}
			r := codingWorkflowCase(t, []norm.Line{{N: 1, Speaker: norm.Me, Body: tc.line}}, selfWho, o)
			if r.rej != "" {
				t.Fatalf("user-anchored workflow rejected: %s", r.rej)
			}
			if !containsFlag(r.e.Flags, entry.FlagWorkflowDirectDemo) || entry.IsUntrustedAgentOnly(r.e) {
				t.Fatalf("user-anchored workflow lost its direct-demo standing: %v", r.e.Flags)
			}
		})
	}

	t.Run("assistant proposal is attached only as stimulus after the user's own grounding", func(t *testing.T) {
		o := workflowObservation()
		o.Evidence = []schema.Evidence{
			{N: 1, Quote: "always inventory the records, validate the identifiers, and only then switch the shelves"},
			{N: 2, Quote: "inventory records, validate identifiers, then switch the shelves"},
		}
		line := norm.Line{N: 1, Speaker: norm.Me, Body: "From now on, always inventory the records, validate the identifiers, and only then switch the shelves."}
		r := codingWorkflowCase(t, []norm.Line{line, template}, selfWho, o)
		if r.rej != "" {
			t.Fatalf("user principle with assistant stimulus rejected: %s", r.rej)
		}
		if len(r.e.Evidence) != 2 || r.e.Evidence[0].Who != entry.WhoSelf {
			t.Fatalf("evidence = %+v, want the user's row first and the assistant row as stimulus", r.e.Evidence)
		}
	})
}

func TestWordingCheckCoversWorkflowStructure(t *testing.T) {
	owner := []string{"Marlowe"}
	clean := func() schema.Observation {
		o := workflowObservation()
		return o
	}
	if rej := wordingCheck(obsFields(ptr(clean())), "en", owner); rej != "" {
		t.Fatalf("clean workflow observation rejected by wordingCheck: %s", rej)
	}
	// One contamination of each kind, injected into one structured field at a time.
	dirt := []struct {
		name string
		text string
		want string
	}{
		{"foreign script", "inventory the records проверить", obsLanguage},
		{"first person", "I always check every record before moving it", obsSelfWord},
		{"owner role word", "ask the owner to approve the move", obsSelfWord},
		{"owner name", "wait until Marlowe approves the move", obsSelfWord},
	}
	fields := []struct {
		name string
		set  func(o *schema.Observation, s string)
	}{
		{"steps", func(o *schema.Observation, s string) { o.Steps[1] = s }},
		{"anti_patterns", func(o *schema.Observation, s string) { o.AntiPatterns[0] = s }},
		{"task_hint", func(o *schema.Observation, s string) { o.TaskHint = s }},
		{"exit_criteria", func(o *schema.Observation, s string) { o.ExitCriteria = s }},
		{"choice synthesized from steps", func(o *schema.Observation, s string) {
			o.Steps[1] = s
			o.Choice = ""
			applyWorkflowFallbacks(o)
			o.Steps = nil // only the synthesized choice carries the wording now
		}},
	}
	for _, f := range fields {
		for _, d := range dirt {
			t.Run(f.name+"/"+d.name, func(t *testing.T) {
				o := clean()
				f.set(&o, d.text)
				if got := wordingCheck(obsFields(&o), "en", owner); got != d.want {
					t.Fatalf("wordingCheck = %q, want %q", got, d.want)
				}
			})
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestFixWordingRewritesWorkflowStructureItems(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Lang = "en"
	o := workflowObservation()
	o.Steps[1] = "I validate the identifiers"
	o.AntiPatterns[0] = "wait for Marlowe before switching"
	out := &schema.DailyOutput{Observations: []schema.Observation{o}}
	var asked schema.RewriteInput
	fix := func(in schema.RewriteInput) (schema.RewriteOutput, bool) {
		asked = in
		return schema.RewriteOutput{Items: []schema.RewriteItem{{I: 0, Fields: map[string]string{
			"step_1": "validate the identifiers", "anti_pattern_0": "switch before validating",
		}}}}, true
	}
	run := &store.Run{ID: "wf-rewrite", Counts: map[string]int{}}
	done := c.fixWording(out, []string{"Marlowe"}, fix, run, nil)
	if !done["o0"] || len(asked.Items) != 1 {
		t.Fatalf("rewrite not requested for the structured wording: done=%v asked=%+v", done, asked)
	}
	if _, ok := asked.Items[0].Fields["step_1"]; !ok {
		t.Fatalf("rewrite request lacks the step: %v", asked.Items[0].Fields)
	}
	got := out.Observations[0]
	if got.Steps[1] != "validate the identifiers" || got.AntiPatterns[0] != "switch before validating" {
		t.Fatalf("rewritten structure not applied: steps=%v anti=%v", got.Steps, got.AntiPatterns)
	}
}

func TestIngestObservationsWordingChecksWorkflowStructure(t *testing.T) {
	const day = "2026-12-20"
	user := norm.Line{N: 1, Speaker: norm.Me, Body: "For every catalog move, first inventory the records, then validate the identifiers, and finally switch the shelves."}
	evidence := []schema.Evidence{{N: 1, Quote: "first inventory the records, then validate the identifiers, and finally switch the shelves"}}
	run := func(t *testing.T, mutate func(o *schema.Observation)) (*Curator, string) {
		t.Helper()
		ref := "chats/wf-wording-" + strings.NewReplacer(" ", "-", "/", "-").Replace(t.Name())
		u := workflowUnit(ref, "dm", day, []norm.Line{user}, map[int]string{1: entry.WhoSelf})
		u.Entity = "chats"
		c, _ := newCurator(t, nil, "shadow")
		c.Lang = "en"
		o := workflowObservation()
		o.Text = "Move a catalog by checking each stage before the next (" + strings.ToLower(t.Name()[strings.LastIndex(t.Name(), "/")+1:]) + ")"
		o.Evidence = evidence
		mutate(&o)
		r := &store.Run{ID: "wf-wording-run", Counts: map[string]int{}}
		done := &store.Done{Key: "wf-wording-" + t.Name(), Step: "daily", Prompt: schema.DailyPrompt, Day: day}
		c.ingestObservations(workflowWindow(u), u, goldenV2Known(), triage.TierOwn, []schema.Observation{o}, []string{"Marlowe"}, nil, done, r, nil)
		return c, o.Text
	}

	t.Run("clean control is kept", func(t *testing.T) {
		c, text := run(t, func(o *schema.Observation) {})
		if entryWith(c, text) == nil {
			t.Fatal("clean workflow observation was not kept")
		}
	})
	cases := []struct {
		name   string
		mutate func(o *schema.Observation)
	}{
		{"step names the owner", func(o *schema.Observation) { o.Steps[1] = "confirm with Marlowe before moving" }},
		{"step in first person", func(o *schema.Observation) { o.Steps[1] = "I validate the identifiers" }},
		{"step in a foreign script", func(o *schema.Observation) { o.Steps[1] = "validate проверить identifiers" }},
		{"steps only, choice synthesized from them", func(o *schema.Observation) {
			o.Choice = ""
			o.Steps[2] = "ask my team to switch the shelves"
		}},
		{"anti-pattern in first person", func(o *schema.Observation) { o.AntiPatterns[0] = "I never switch before validating" }},
		{"anti-pattern names the owner", func(o *schema.Observation) { o.AntiPatterns[0] = "skipping what Marlowe asked for" }},
		{"task hint names the owner", func(o *schema.Observation) { o.TaskHint = "Marlowe's catalog move" }},
		{"exit criteria in first person", func(o *schema.Observation) { o.ExitCriteria = "I can find every sampled record" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, text := run(t, tc.mutate)
			if entryWith(c, text) != nil {
				t.Fatal("observation with contaminated process wording was kept")
			}
		})
	}
}
