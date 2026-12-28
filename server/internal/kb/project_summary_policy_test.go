package kb

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
)

func TestProjectSummaryPolicyRefresh(t *testing.T) {
	const id = "garden"
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"Original","one_line":"First line"}`}})
	e.Store.RecordSourceEvents = func() bool { return true }
	dirtyProject(t, e, id)
	if e.RefreshProjects(t.Context(), 1) != 1 {
		t.Fatal("legacy project did not refresh")
	}
	before := mustProject(t, e, id)
	body := e.Store.Summary(KindProject, id)
	if before.SummaryPolicy != "" || before.OneLine != "First line" || !strings.Contains(body, "Original") {
		t.Fatalf("unexpected legacy digest: %+v / %q", before, body)
	}

	projectSourceUpdateOK(t, e, id, UserUpdate{SummaryPolicy: new("off"), OpID: "disable"})
	if err := e.Store.PutProject(before); err != nil { // a background writer holding a stale copy
		t.Fatal(err)
	}
	store, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e.Store = store
	store.RecordSourceEvents = func() bool { return true }
	if err := store.PutSummary(KindProject, id, "background write"); err != nil {
		t.Fatal(err)
	}
	chat := &Chat{ID: "thread", Name: "Planning", People: []string{"member"}}
	if err := store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	if slug := e.evolveProject(before.Name, "short", nil, "", chat, true, "New evidence", projectEvidenceTime, projectEvidenceTime); slug != id {
		t.Fatalf("linked project = %q", slug)
	}
	projectSourceUpdateOK(t, e, id, UserUpdate{Update: Update{Dirs: []string{"work:/garden"}},
		Milestone: &MilestoneEdit{Title: new("Launch")}, Refresh: true})
	e.Model = knowledgeReplyModel{
		call: func(system, _ string) {
			if strings.Contains(system, "- summary") || strings.Contains(system, "- one_line") ||
				!strings.Contains(system, "Omit summary and one_line") || !strings.Contains(system, "- goal") {
				t.Fatalf("unexpected metadata prompt: %s", system)
			}
		},
		reply: `{"summary":"Discard","one_line":"Discard","goal":"Plant trees","my_role":"Designer","status":"paused","kind":"long","tags":["trees"],"keywords":["orchard"]}`,
	}
	if n := e.RefreshProjects(t.Context(), 1); n != 1 {
		t.Fatalf("metadata refresh = %d", n)
	}
	p := mustProject(t, e, id)
	if p.SummaryPolicy != "off" || store.Summary(KindProject, id) != body || p.OneLine != before.OneLine ||
		p.SummaryOrigin != before.SummaryOrigin || !reflect.DeepEqual(p.FieldCoverage, before.FieldCoverage) || p.OneLineNeedsReview {
		t.Fatalf("background write changed the summary or evidence: %+v", p)
	}
	if p.Dirty || p.RefreshAsked || p.Goal != "Plant trees" || p.MyRole != "Designer" || p.Status != "paused" ||
		p.Kind != "long" || !slices.Equal(p.Tags, []string{"trees"}) || !slices.Equal(p.Keywords, []string{"orchard"}) {
		t.Fatalf("metadata refresh lost fields: %+v", p)
	}
	if matches := e.ProjectsForDir("work", "/garden/src"); len(matches) != 1 || matches[0].Slug != id ||
		!slices.Contains(p.Chats, chat.ID) || !slices.Contains(p.People, "member") || len(p.Milestones) != 1 || p.Milestones[0].Title != "Launch" {
		t.Fatalf("routing or links changed: %+v", p)
	}
	if events, err := store.SourceEventReceipts(0, 8); err != nil || len(events) != 1 {
		t.Fatalf("unexpected summary receipts: %d, %v", len(events), err)
	}
	projectSourceUpdateOK(t, e, id, UserUpdate{SummaryPolicy: new("auto"), Refresh: true})
	e.Model = &scriptModel{replies: []string{`{"summary":"Restored","one_line":"Next line"}`}}
	if e.RefreshProjects(t.Context(), 1) != 1 || mustProject(t, e, id).OneLine != "Next line" || !strings.Contains(store.Summary(KindProject, id), "Restored") {
		t.Fatal("auto did not restore both writes")
	}
}

func TestProjectSummaryPolicyInFlightAndManualWrites(t *testing.T) {
	e := testEngine(t, nil)
	dirtyProject(t, e, "garden")
	p := mustProject(t, e, "garden")
	frozen := e.projectInput(p)
	projectSourceUpdateOK(t, e, p.Slug, UserUpdate{SummaryPolicy: new("off")})
	if err := e.commitProject(p, frozen, projectDigest{Summary: "Stale", OneLine: "Stale"}); err != nil {
		t.Fatal(err)
	}
	e.Model = &scriptModel{replies: []string{`{"summary":"Unexpected","one_line":"Unexpected","goal":"Grow"}`}}
	if e.RefreshProjects(t.Context(), 1) != 1 || fileExists(e.Store.path(KindProject, p.Slug, "summary.md")) || mustProject(t, e, p.Slug).OneLine != "" {
		t.Fatal("off created a summary or one_line")
	}
	projectSourceUpdateOK(t, e, p.Slug, UserUpdate{OpID: "edit", Update: Update{Summary: "Handwritten", Lock: new(false)}, Refresh: true})
	if e.RefreshProjects(t.Context(), 1) != 1 || e.Store.Summary(KindProject, p.Slug) != "Handwritten\n" || mustProject(t, e, p.Slug).SummaryOrigin != OriginHuman {
		t.Fatal("off failed to preserve the owner's unlocked summary")
	}
}

func TestProjectSummaryPolicyValidation(t *testing.T) {
	e := testEngine(t, nil)
	for _, u := range []UserUpdate{
		{SummaryPolicy: new("OFF")}, {SummaryPolicy: new("never")}, {SummaryPolicy: new("off"), NotOwner: true},
		{SummaryPolicy: new("off"), Unmerge: true}, {SummaryPolicy: new("off"), Update: Update{MergeInto: "other"}},
	} {
		if _, err := e.ApplyUser(KindProject, "garden", u); !errors.Is(err, ErrInvalidProjectSource) {
			t.Fatalf("invalid update accepted: %+v, %v", u, err)
		}
	}
	if err := e.Store.PutProject(&Project{Slug: "garden", SummaryPolicy: "bad"}); !errors.Is(err, ErrInvalidProjectSource) {
		t.Fatalf("invalid metadata: %v", err)
	}
	if _, ok := e.Store.Project("garden"); ok {
		t.Fatal("invalid update created a project")
	}
	projectSourceUpdateOK(t, e, "garden", UserUpdate{SummaryPolicy: new("off"), ProjectMode: new("reference-only")})
	projectSourceUpdateOK(t, e, "garden", UserUpdate{SummaryPolicy: new("")})
	if p := mustProject(t, e, "garden"); p.SummaryPolicy != "" || !p.referenceOnly() {
		t.Fatalf("clearing summary_policy changed mode: %+v", p)
	}
}

func TestProjectSummaryPolicyStrictOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Format struct {
				JSONSchema struct {
					Schema struct {
						Properties map[string]json.RawMessage `json:"properties"`
						Required   []string                   `json:"required"`
					} `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		schema := req.Format.JSONSchema.Schema
		want := []string{"goal", "my_role", "kind", "status", "importance", "relevance", "tags", "keywords"}
		if len(schema.Required) != len(want) || len(schema.Properties) != len(want) {
			t.Errorf("unexpected metadata schema: %+v", schema)
		}
		for _, key := range want {
			if schema.Properties[key] == nil || !slices.Contains(schema.Required, key) {
				t.Errorf("missing required property %s", key)
			}
		}
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"{\"goal\":\"Plant trees\"}"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()
	e := testEngine(t, ai.New(ai.Config{API: "chat", BaseURL: srv.URL, APIKey: "example-key", Model: "example"}))
	projectSourceUpdateOK(t, e, "garden", UserUpdate{SummaryPolicy: new("off"), Refresh: true})
	if err := e.refreshProject(t.Context(), mustProject(t, e, "garden")); err != nil {
		t.Fatal(err)
	}
	if got := mustProject(t, e, "garden").Goal; got != "Plant trees" {
		t.Fatalf("goal = %q", got)
	}
}

func TestProjectSummaryPolicyOffSuppressesFreshnessAndEvidence(t *testing.T) {
	ctx := t.Context()
	const id = "garden"
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"Original summary","one_line":"Original line"}`}})

	var chatIDs []string
	for i := range 10 {
		cid := fmt.Sprintf("lark-chat-%02d", i)
		chatIDs = append(chatIDs, cid)
		c := &Chat{
			ID:           cid,
			Source:       "lark",
			SourceID:     cid,
			Kind:         "group",
			Name:         fmt.Sprintf("Topic %02d", i),
			SourceURL:    fmt.Sprintf("https://github.com/sample/garden/pull/%d", i+1),
			State:        "open",
			StateAt:      projectEvidenceTime.Add(time.Duration(i) * time.Minute),
			CompressedAt: projectEvidenceTime.Add(time.Duration(i) * time.Minute),
			LastAt:       projectEvidenceTime.Add(time.Duration(i) * time.Minute),
			Pending:      3,
			Messages:     10,
			Projects:     []string{id},
		}
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutSummary(KindChat, cid, fmt.Sprintf("Chat summary %02d with project updates.", i)); err != nil {
			t.Fatal(err)
		}
	}

	projectUpdateOK(t, e, id, Update{
		Pinned: new("Canonical project brief"),
		Chats:  chatIDs,
		Log:    "Initial evidence",
	})
	for i := range 6 {
		if err := e.AppendProjectMemory(id, ProjectMemoryRecord{
			ID:         fmt.Sprintf("outcome-%02d", i),
			Type:       ProjectMemoryOutcome,
			Conclusion: fmt.Sprintf("Outcome %02d", i),
			RecordedAt: projectEvidenceTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.AppendProjectMemory(id, ProjectMemoryRecord{
			ID:         fmt.Sprintf("outcome-%02d/decision/1", i),
			Type:       ProjectMemoryDecision,
			Question:   "Direction?",
			Decision:   fmt.Sprintf("Decision %02d", i),
			Reason:     "Measured",
			RecordedAt: projectEvidenceTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 4 {
		if err := e.AppendProjectMemory(id, ProjectMemoryRecord{
			ID:         fmt.Sprintf("pitfall-%02d", i),
			Type:       ProjectMemoryPitfall,
			Conclusion: fmt.Sprintf("Pitfall %02d", i),
			RecordedAt: projectEvidenceTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	for i := 1; i <= 35; i++ {
		if err := e.Store.AppendLog(id, projectEvidenceTime.Add(time.Duration(i)*time.Minute), "chat", fmt.Sprintf("timeline-entry-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	projectUpdateOK(t, e, id, Update{Summary: "Owner-maintained summary", Log: "Latest owner log"})

	// Under default auto policy, freshness flags review and includes full evidence and cutoffs.
	_, autoBefore := projectViews(t, e, id)
	if autoBefore.Freshness == nil || !autoBefore.Freshness.NeedsReview || len(autoBefore.Freshness.Evidence) < 20 {
		t.Fatalf("expected auto freshness with large evidence list, got %+v", autoBefore.Freshness)
	}
	if autoBefore.Freshness.Fields["one_line"].Cutoff == nil || len(autoBefore.Freshness.Fields["one_line"].Cutoff.Sources) < 15 {
		t.Fatalf("expected populated auto one_line cutoff, got %+v", autoBefore.Freshness.Fields["one_line"])
	}
	savedCoverage := mustProject(t, e, id).FieldCoverage

	// Turning summary_policy off suppresses review alarms and drops evidence/cutoff payloads while keeping log lines.
	projectSourceUpdateOK(t, e, id, UserUpdate{SummaryPolicy: new("off")})
	_, offDetail := projectViews(t, e, id)
	if offDetail.Freshness == nil || offDetail.Freshness.NeedsReview {
		t.Fatalf("summary_policy=off still flagged needs_review: %+v", offDetail.Freshness)
	}
	if len(offDetail.Freshness.Evidence) != 0 {
		t.Fatalf("summary_policy=off still populated freshness.evidence (%d entries)", len(offDetail.Freshness.Evidence))
	}
	for _, field := range []string{"summary", "one_line"} {
		view, ok := offDetail.Freshness.Fields[field]
		if !ok || view.NeedsReview || view.ReviewReason != "summary_off" || view.UncoveredEvidenceCount != nil || view.Cutoff != nil {
			t.Fatalf("unexpected %s freshness under summary_policy=off: %+v", field, view)
		}
	}
	if len(offDetail.Log) != 30 || !strings.Contains(offDetail.Log[len(offDetail.Log)-1], "Latest owner log") {
		t.Fatalf("summary_policy=off broke timeline log tail: len=%d last=%q", len(offDetail.Log), offDetail.Log)
	}
	if !reflect.DeepEqual(mustProject(t, e, id).FieldCoverage, savedCoverage) {
		t.Fatal("summary_policy=off mutated stored field_coverage")
	}

	// Empty project with summary_policy=off and linked evidence omits freshness completely.
	projectSourceUpdateOK(t, e, "empty-off", UserUpdate{SummaryPolicy: new("off"), Update: Update{Chats: chatIDs[:2]}})
	_, emptyOff := projectViews(t, e, "empty-off")
	if emptyOff.Freshness != nil {
		t.Fatalf("empty summary_policy=off project exposed freshness: %+v", emptyOff.Freshness)
	}

	// reference-only continues to take precedence when combined with summary_policy=off.
	projectSourceUpdateOK(t, e, "ref-and-off", UserUpdate{SummaryPolicy: new("off"), ProjectMode: new("reference-only")})
	_, refOff := projectViews(t, e, "ref-and-off")
	if refOff.Freshness == nil || refOff.Freshness.NeedsReview || refOff.Freshness.Fields["summary"].ReviewReason != referenceOnly {
		t.Fatalf("reference-only precedence broken: %+v", refOff.Freshness)
	}

	// Switching back to auto restores needs_review, evidence and cutoffs from preserved field_coverage.
	projectSourceUpdateOK(t, e, id, UserUpdate{SummaryPolicy: new("auto")})
	_, autoAfter := projectViews(t, e, id)
	if autoAfter.Freshness == nil || !autoAfter.Freshness.NeedsReview || len(autoAfter.Freshness.Evidence) < 20 {
		t.Fatalf("switching back to auto did not restore freshness: %+v", autoAfter.Freshness)
	}
	if got := autoAfter.Freshness.Fields["one_line"]; !got.NeedsReview || got.ReviewReason != "summary_edited" || got.Cutoff == nil {
		t.Fatalf("switching back to auto did not restore one_line review: %+v", got)
	}
	if got := autoAfter.Freshness.Fields["summary"]; !got.NeedsReview || got.UncoveredEvidenceCount == nil || *got.UncoveredEvidenceCount == 0 {
		t.Fatalf("switching back to auto did not restore summary review: %+v", got)
	}
}
