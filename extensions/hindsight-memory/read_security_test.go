package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type seedReadDoc struct {
	source     string
	text       string
	project    string
	visibility string
	categories []string
}

func seedReadDocs(t *testing.T, f *fakeHindsight, e *engine, docs []seedReadDoc) (string, []string, []string) {
	t.Helper()
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	state := bankState{Created: true, Generation: 1, Documents: map[string]documentRecord{}, Models: map[string]modelRecord{}, Receipts: map[string]savedReceipt{}}
	fbank := &fakeBank{docs: map[string]providerDocument{}, units: map[string]providerMemory{}, models: map[string]providerModel{}, operations: map[string]string{}, histories: map[string]bool{}}
	var docIDs, unitIDs []string
	for i, in := range docs {
		project := in.project
		if project == "" {
			project = "atlas"
		}
		visibility := in.visibility
		if visibility == "" {
			visibility = "shared_with_workers"
		}
		categories := in.categories
		if categories == nil {
			categories = []string{}
		}
		source := in.source
		if source == "" {
			source = fmt.Sprintf("seed-%02d", i)
		}
		src := sourceRef{ID: source, Revision: 1}
		doc := documentRecord{Source: src, Scope: scope{"project", project}, Visibility: visibility, Digest: digest(source), ContentHash: "hash", Categories: categories}
		docID := src.documentID()
		state.Documents[docID] = doc
		fbank.docs[docID] = providerDocument{ID: docID, BankID: bankID, OriginalText: in.text, ContentHash: doc.ContentHash, Tags: doc.tags(), Metadata: doc.metadata(), UnitCount: 1}
		unitID := fmt.Sprintf("fact-%02d", i)
		fbank.units[unitID] = providerMemory{ID: unitID, Text: in.text, Type: "world", DocumentID: docID, Tags: doc.tags(), Metadata: doc.metadata(), State: "valid"}
		docIDs = append(docIDs, docID)
		unitIDs = append(unitIDs, unitID)
	}
	b.state = state
	if err := b.save(); err != nil {
		b.release()
		t.Fatal(err)
	}
	b.release()
	f.mu.Lock()
	f.banks[bankID] = fbank
	f.recallOrder = slices.Clone(unitIDs)
	f.mu.Unlock()
	return bankID, docIDs, unitIDs
}

func loadStateFor(t *testing.T, e *engine, p partition) bankState {
	t.Helper()
	b, err := e.bankFor(p)
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func revisionFor(state bankState, m providerMemory, doc documentRecord) string {
	b := &bank{state: state}
	return b.memoryRevision(m, []sourceRef{doc.Source})
}

func TestEntriesAccessGrantMatrix(t *testing.T) {
	_, e := newFake(t)
	base := func() entriesEnvelope { return entriesV2Params("", nil, "query") }

	cases := []struct {
		name   string
		mutate func(*entriesEnvelope)
		check  func(*testing.T, access)
	}{
		{
			name:   "legacy main space",
			mutate: func(env *entriesEnvelope) { env.ContractVersion = 0 },
			check: func(t *testing.T, a access) {
				if a.SpaceID != "main" || !slices.Contains(a.Scopes, scope{"global", "main"}) || !slices.Equal(a.Visibility, []string{"shared"}) || a.separate || a.allTopics || a.globalOnly {
					t.Fatalf("legacy main access: %+v", a)
				}
			},
		},
		{
			name: "legacy non-main space has no scopes",
			mutate: func(env *entriesEnvelope) {
				env.ContractVersion = 0
				env.MemoryEntriesParams.Space = "red"
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "red" || len(a.Scopes) != 0 {
					t.Fatalf("legacy red access: %+v", a)
				}
			},
		},
		{
			name: "v2 worker scope",
			mutate: func(env *entriesEnvelope) {
				env.Scope = "worker"
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "main" || !a.allTopics || a.separate || !slices.Equal(a.Scopes, []scope{{"global", "main"}}) || !slices.Equal(a.Visibility, []string{"shared"}) {
					t.Fatalf("worker access: %+v", a)
				}
			},
		},
		{
			name: "v2 owner scope",
			mutate: func(env *entriesEnvelope) {
				env.Scope = "owner"
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "main" || !a.allTopics || !slices.Equal(a.Visibility, []string{"shared", "private"}) || !slices.Contains(a.Scopes, scope{"global", "main"}) {
					t.Fatalf("owner access: %+v", a)
				}
			},
		},
		{
			name: "v2 legacy assistant flag",
			mutate: func(env *entriesEnvelope) {
				env.IncludeAssistantOnly = true
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "main" || a.separate || a.allTopics || !slices.Equal(a.Visibility, []string{"shared", "assistant_only"}) {
					t.Fatalf("assistant flag access: %+v", a)
				}
				if a.permits(scope{"global", "main"}, "private") || !a.permits(scope{"global", "main"}, "shared") || !a.permits(scope{"global", "main"}, "assistant_only") {
					t.Fatalf("assistant flag visibility: %+v", a.Visibility)
				}
			},
		},
		{
			name: "assistant flag outside main space grants nothing",
			mutate: func(env *entriesEnvelope) {
				env.SpaceID = "red"
				env.IncludeAssistantOnly = true
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "red" || len(a.Scopes) != 0 || !slices.Equal(a.Visibility, []string{"shared"}) {
					t.Fatalf("red assistant access: %+v", a)
				}
			},
		},
		{
			name: "v2 shared visibility is global only",
			mutate: func(env *entriesEnvelope) {
				env.Visibility = "shared"
			},
			check: func(t *testing.T, a access) {
				if !a.separate || !a.globalOnly || a.allTopics || !slices.Contains(a.Scopes, scope{"global", "main"}) || a.permits(scope{"project", "atlas"}, "shared") {
					t.Fatalf("shared visibility access: %+v", a)
				}
			},
		},
		{
			name: "v2 shared visibility with projects",
			mutate: func(env *entriesEnvelope) {
				env.Visibility = "shared"
				env.MemoryEntriesParams.Projects = []string{"atlas"}
			},
			check: func(t *testing.T, a access) {
				if !a.separate || a.globalOnly || !slices.Contains(a.Scopes, scope{"project", "atlas"}) || !a.permits(scope{"project", "atlas"}, "shared") || a.permits(scope{"project", "beta"}, "shared") {
					t.Fatalf("shared projects access: %+v", a)
				}
			},
		},
		{
			name: "v2 private owner separate",
			mutate: func(env *entriesEnvelope) {
				env.Scope = "owner"
				env.Visibility = "private"
				env.MemoryEntriesParams.Projects = []string{"atlas"}
			},
			check: func(t *testing.T, a access) {
				if !a.separate || a.globalOnly || a.allTopics || !slices.Equal(a.Visibility, []string{"shared", "private"}) || !a.permits(scope{"project", "atlas"}, "private") {
					t.Fatalf("private owner access: %+v", a)
				}
			},
		},
		{
			name: "v2 guest space",
			mutate: func(env *entriesEnvelope) {
				env.Scope = "guest:red"
				env.SpaceID = "guest-red"
			},
			check: func(t *testing.T, a access) {
				if a.SpaceID != "guest-red" || !a.allTopics || !slices.Equal(a.Visibility, []string{"shared"}) {
					t.Fatalf("guest access: %+v", a)
				}
			},
		},
		{
			name: "v2 topic binds project and direction",
			mutate: func(env *entriesEnvelope) {
				env.Scope = "worker"
				env.Topic = "atlas"
			},
			check: func(t *testing.T, a access) {
				if a.allTopics || a.topic != "atlas" || !slices.Contains(a.Scopes, scope{"project", "atlas"}) || !slices.Contains(a.Scopes, scope{"direction", "atlas"}) {
					t.Fatalf("topic access: %+v", a)
				}
			},
		},
		{
			name: "v2 explicit project narrows",
			mutate: func(env *entriesEnvelope) {
				env.Project = "atlas"
				env.MemoryEntriesParams.Projects = []string{"atlas", "beta", "atlas"}
			},
			check: func(t *testing.T, a access) {
				if !a.separate || !slices.Equal(a.projects, []string{"atlas"}) || !slices.Contains(a.Scopes, scope{"project", "atlas"}) {
					t.Fatalf("explicit project access: %+v", a)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := base()
			tc.mutate(&env)
			a, err := e.entriesAccess(env)
			if err != nil {
				t.Fatal(err)
			}
			if a.partition.OwnerID != e.cfg.OwnerID || a.partition.DatasetID != e.cfg.DatasetID {
				t.Fatalf("partition not bound: %+v", a.partition)
			}
			tc.check(t, a)
		})
	}

	denied := []struct {
		name   string
		mutate func(*entriesEnvelope)
		code   string
	}{
		{"space conflict", func(env *entriesEnvelope) { env.MemoryEntriesParams.Space = "red"; env.SpaceID = "blue" }, "forbidden"},
		{"v1 scope grant", func(env *entriesEnvelope) { env.ContractVersion = 0; env.Scope = "worker" }, "forbidden"},
		{"v1 explicit project", func(env *entriesEnvelope) { env.ContractVersion = 0; env.Project = "atlas" }, "forbidden"},
		{"v1 visibility", func(env *entriesEnvelope) { env.ContractVersion = 0; env.Visibility = "shared" }, "forbidden"},
		{"invalid topic", func(env *entriesEnvelope) { env.Topic = "atlas\n" }, "forbidden"},
		{"invalid space", func(env *entriesEnvelope) { env.SpaceID = "BAD SPACE" }, "invalid"},
		{"invalid project", func(env *entriesEnvelope) { env.Project = " padded" }, "forbidden"},
		{"project not in list", func(env *entriesEnvelope) { env.Project = "atlas"; env.MemoryEntriesParams.Projects = []string{"beta"} }, "forbidden"},
		{"invalid projects", func(env *entriesEnvelope) { env.MemoryEntriesParams.Projects = []string{"atlas\n"} }, "invalid"},
		{"topic projects conflict", func(env *entriesEnvelope) {
			env.Scope = "worker"
			env.Topic = "atlas"
			env.MemoryEntriesParams.Projects = []string{"beta"}
		}, "forbidden"},
		{"worker private", func(env *entriesEnvelope) { env.Scope = "worker"; env.Visibility = "private" }, "forbidden"},
		{"guest private", func(env *entriesEnvelope) {
			env.Scope = "guest:red"
			env.SpaceID = "guest-red"
			env.Visibility = "private"
		}, "forbidden"},
		{"unknown visibility", func(env *entriesEnvelope) { env.Visibility = "secret" }, "forbidden"},
		{"foreign space grant", func(env *entriesEnvelope) { env.Scope = "space:red"; env.SpaceID = "blue" }, "forbidden"},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			env := base()
			tc.mutate(&env)
			if _, err := e.entriesAccess(env); err == nil {
				t.Fatal("invalid access accepted")
			} else {
				assertErrorCode(t, err, tc.code)
			}
		})
	}
}

func TestAnswerEntriesValidationAndEmptyAnswers(t *testing.T) {
	_, e := newFake(t)
	valid := func() entriesEnvelope { return entriesV2Params("", nil, "query") }

	if _, err := e.answerEntries(t.Context(), func() entriesEnvelope {
		env := valid()
		env.Contribution = "wrong"
		return env
	}()); err == nil {
		t.Fatal("wrong contribution accepted")
	}
	for _, limit := range []int{0, 501} {
		env := valid()
		env.Limit = limit
		if _, err := e.answerEntries(t.Context(), env); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
	if _, err := e.answerEntries(t.Context(), func() entriesEnvelope {
		env := valid()
		env.After = strings.Repeat("a", 513)
		return env
	}()); err == nil {
		t.Fatal("oversized cursor accepted")
	}
	disabled := *e
	disabled.cfg.Enabled = false
	if _, err := disabled.answerEntries(t.Context(), valid()); err == nil {
		t.Fatal("disabled engine answered")
	} else {
		assertErrorCode(t, err, "not_ready")
	}
	for _, version := range []int{1, 3} {
		env := valid()
		env.ContractVersion = version
		if _, err := e.answerEntries(t.Context(), env); err == nil {
			t.Fatal("unsupported contract version accepted")
		}
	}
	wrongDataset := valid()
	wrongDataset.DatasetID = "other"
	if _, err := e.answerEntries(t.Context(), wrongDataset); err != errDenied {
		t.Fatalf("dataset mismatch = %v", err)
	}
	for _, domain := range []string{"unknown", "work", "general"} {
		env := valid()
		env.Domain = domain
		page, err := e.answerEntries(t.Context(), env)
		if err != nil || len(page.Entries) != 0 {
			t.Fatalf("domain %q: %+v %v", domain, page, err)
		}
		if page.ContractVersion != 2 || page.DatasetID != "default" {
			t.Fatalf("empty answer ack: %+v", page)
		}
	}
	for _, layers := range [][]string{{"unknown"}, {"portrait"}, {"fact", "unknown"}} {
		env := valid()
		env.Layers = layers
		page, err := e.answerEntries(t.Context(), env)
		if err != nil || len(page.Entries) != 0 {
			t.Fatalf("layers %v: %+v %v", layers, page, err)
		}
	}
	emptyQuery := valid()
	emptyQuery.Query = "   "
	if page, err := e.answerEntries(t.Context(), emptyQuery); err != nil || len(page.Entries) != 0 {
		t.Fatalf("blank query: %+v %v", page, err)
	}
	legacyRed := entriesV2Params("red", nil, "query")
	legacyRed.ContractVersion = 0
	if page, err := e.answerEntries(t.Context(), legacyRed); err != nil || len(page.Entries) != 0 || page.ContractVersion != 0 {
		t.Fatalf("legacy red: %+v %v", page, err)
	}
}

func TestAnswerEntriesCursorPaginationAndCaps(t *testing.T) {
	f, e := newFake(t)
	seedReadDocs(t, f, e, []seedReadDoc{
		{source: "cursor-a", text: "CURSOR-A"},
		{source: "cursor-b", text: "CURSOR-B"},
		{source: "cursor-c", text: "CURSOR-C"},
	})
	var got []string
	after := ""
	for pageIndex := 0; pageIndex < 3; pageIndex++ {
		env := entriesV2Params("", []string{"atlas"}, "cursor")
		env.Limit = 1
		env.After = after
		page, err := e.answerEntries(t.Context(), env)
		if err != nil {
			t.Fatalf("page %d: %v", pageIndex, err)
		}
		if pageIndex < 2 {
			if len(page.Entries) != 1 || !page.HasMore || page.After == "" {
				t.Fatalf("page %d: %+v", pageIndex, page)
			}
			got = append(got, page.Entries[0].Text)
			after = page.After
			continue
		}
		if len(page.Entries) != 1 || page.HasMore || page.After != "" {
			t.Fatalf("final page: %+v", page)
		}
		got = append(got, page.Entries[0].Text)
	}
	if !slices.Equal(got, []string{"CURSOR-A", "CURSOR-B", "CURSOR-C"}) {
		t.Fatalf("cursor order = %v", got)
	}

	env := entriesV2Params("", []string{"atlas"}, "cursor")
	env.Limit = 1
	first, err := e.answerEntries(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	version, _, ok := strings.Cut(first.After, ":")
	if !ok || version == "" {
		t.Fatalf("cursor format: %q", first.After)
	}
	badCursors := []string{
		"",
		"malformed",
		"wrong:" + "1",
		version + ":0",
		version + ":-1",
		version + ":abc",
		version + ":3",
		version + ":99",
	}
	for _, cursor := range badCursors {
		if cursor == "" {
			continue
		}
		tampered := entriesV2Params("", []string{"atlas"}, "cursor")
		tampered.Limit = 1
		tampered.After = cursor
		if _, err := e.answerEntries(t.Context(), tampered); err == nil {
			t.Fatalf("cursor %q accepted", cursor)
		} else {
			assertErrorCode(t, err, "invalid")
		}
	}
	changed := entriesV2Params("", []string{"atlas"}, "different query")
	changed.Limit = 1
	changed.After = first.After
	if _, err := e.answerEntries(t.Context(), changed); err == nil {
		t.Fatal("cursor accepted across query change")
	}
	legacyAfter := entriesV2Params("", []string{"atlas"}, "cursor")
	legacyAfter.ContractVersion = 0
	legacyAfter.Limit = 1
	legacyAfter.After = first.After
	if _, err := e.answerEntries(t.Context(), legacyAfter); err == nil {
		t.Fatal("v2 cursor accepted in v1 envelope")
	}
}

func TestAnswerEntriesPageAndEntryBounds(t *testing.T) {
	f, e := newFake(t)
	docs := make([]seedReadDoc, 0, 46)
	for i := 0; i < 45; i++ {
		docs = append(docs, seedReadDoc{source: fmt.Sprintf("cap-%02d", i), text: fmt.Sprintf("CAP-ENTRY-%02d", i)})
	}
	docs = append(docs, seedReadDoc{source: "long-text", text: strings.Repeat("a", 4097)})
	docs = append(docs, seedReadDoc{source: "too-many-categories", text: "CATEGORY-OVERFLOW", categories: []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9"}})
	seedReadDocs(t, f, e, docs)

	env := entriesV2Params("", []string{"atlas"}, "CAP")
	env.Limit = 500
	page, err := e.answerEntries(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 40 || !page.HasMore || page.After == "" {
		t.Fatalf("page cap: len=%d hasMore=%v after=%q", len(page.Entries), page.HasMore, page.After)
	}
	for i, entry := range page.Entries {
		if entry.Text != fmt.Sprintf("CAP-ENTRY-%02d", i) || entry.Rank != 1000-i || entry.Layer != "fact" || entry.Domain != "work" || entry.Status != "active" {
			t.Fatalf("entry %d: %+v", i, entry)
		}
	}
	next := env
	next.After = page.After
	page2, err := e.answerEntries(t.Context(), next)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Entries) != 5 || page2.HasMore || page2.After != "" {
		t.Fatalf("second page: len=%d hasMore=%v after=%q", len(page2.Entries), page2.HasMore, page2.After)
	}
	if page2.Entries[0].Text != "CAP-ENTRY-40" || page2.Entries[0].Rank != 960 || page2.Entries[4].Text != "CAP-ENTRY-44" || page2.Entries[4].Rank != 956 {
		t.Fatalf("second page ranks: %+v", page2.Entries)
	}
	for _, entry := range append(page.Entries, page2.Entries...) {
		if entry.Text == "CATEGORY-OVERFLOW" || len(entry.Text) > 4096 {
			t.Fatalf("oversized entry leaked: %+v", entry)
		}
	}
}

func TestAnswerEntriesObservationVisibilityByContract(t *testing.T) {
	f, e := newFake(t)
	bankID, docIDs, unitIDs := seedReadDocs(t, f, e, []seedReadDoc{
		{source: "obs-a", text: "OBS-PARENT-A"},
		{source: "obs-b", text: "OBS-PARENT-B"},
	})
	state := loadStateFor(t, e, fixturePartition("default"))
	docA, docB := state.Documents[docIDs[0]], state.Documents[docIDs[1]]
	tags := slices.Clone(docA.tags())
	for _, tag := range docB.tags() {
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
	}
	f.mu.Lock()
	f.banks[bankID].units["obs-summary"] = providerMemory{
		ID: "obs-summary", Text: "OBS-SUMMARY", Type: "observation", State: "valid",
		Tags: tags, SourceFacts: []string{unitIDs[0], unitIDs[1]},
	}
	f.recallOrder = []string{"obs-summary"}
	f.mu.Unlock()

	v1 := entriesV2Params("", []string{"atlas"}, "OBS")
	v1.ContractVersion = 0
	page, err := e.answerEntries(t.Context(), v1)
	if err != nil || len(page.Entries) != 0 {
		t.Fatalf("v1 observation: %+v %v", page, err)
	}
	v2 := entriesV2Params("", []string{"atlas"}, "OBS")
	page, err = e.answerEntries(t.Context(), v2)
	if err != nil || len(page.Entries) != 1 {
		t.Fatalf("v2 observation: %+v %v", page, err)
	}
	entry := page.Entries[0]
	if !entry.Observation || entry.Text != "OBS-SUMMARY" || len(entry.SourceRefs) != 2 || entry.SourceRef != "obs-a" {
		t.Fatalf("v2 observation entry: %+v", entry)
	}
	if !slices.Equal(entry.SourceRefs, []string{"obs-a", "obs-b"}) {
		t.Fatalf("observation source refs: %v", entry.SourceRefs)
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Entries[0]["space"] != "main" || decoded.Entries[0]["project"] != "atlas" || decoded.Entries[0]["visibility"] != "shared" {
		t.Fatalf("v2 entry labels: %+v", decoded.Entries[0])
	}
}

func TestEntriesAnswerMarshalLabels(t *testing.T) {
	plain := entriesAnswer{MemoryEntriesResult: wire.MemoryEntriesResult{Entries: []wire.MemoryEntry{{ID: "hs-1", Text: "one"}}}}
	raw, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, present := decoded.Entries[0]["space"]; present {
		t.Fatalf("unlabeled answer leaked space: %+v", decoded.Entries[0])
	}
	labeled := entriesAnswer{
		labels:              []entryLabels{{Space: "red", Project: "atlas", Visibility: "shared"}},
		MemoryEntriesResult: wire.MemoryEntriesResult{Entries: []wire.MemoryEntry{{ID: "hs-2", Text: "two"}}},
	}
	raw, err = json.Marshal(labeled)
	if err != nil {
		t.Fatal(err)
	}
	decoded.Entries = nil
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Entries[0]["space"] != "red" || decoded.Entries[0]["project"] != "atlas" || decoded.Entries[0]["visibility"] != "shared" || decoded.Entries[0]["id"] != "hs-2" {
		t.Fatalf("labeled answer: %+v", decoded.Entries[0])
	}
}

func TestReadMemoryAndFactDocumentBoundaries(t *testing.T) {
	var requests int
	client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		id := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/b/memories/")
		switch id {
		case "good":
			_, _ = w.Write([]byte(`{"id":"good","text":"MEM","type":"world","state":"valid"}`))
		case "mismatch":
			_, _ = w.Write([]byte(`{"id":"other","text":"MEM"}`))
		default:
			http.NotFound(w, r)
		}
	}, 5)
	b := &bank{id: "b", path: "/v1/default/banks/b", client: client}
	if _, err := b.readMemory(t.Context(), "bad id"); err == nil {
		t.Fatal("invalid memory ID accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
	if requests != 0 {
		t.Fatal("invalid ID reached provider")
	}
	if m, err := b.readMemory(t.Context(), "good"); err != nil || m.Text != "MEM" {
		t.Fatalf("readMemory: %+v %v", m, err)
	}
	if _, err := b.readMemory(t.Context(), "mismatch"); err != errConflict {
		t.Fatalf("mismatched memory = %v", err)
	}
	if _, err := b.readMemory(t.Context(), "missing"); !missing(err) {
		t.Fatalf("missing memory = %v", err)
	}

	doc := documentRecord{Source: sourceRef{ID: "fd-source", Revision: 2}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers", Digest: "fp", Categories: []string{}}
	memory := providerMemory{ID: "m1", Text: "TEXT", Type: "world", DocumentID: doc.Source.documentID(), Tags: doc.tags(), Metadata: doc.metadata(), State: "valid"}
	state := bankState{Documents: map[string]documentRecord{doc.Source.documentID(): doc}, Models: map[string]modelRecord{}, Receipts: map[string]savedReceipt{}}
	b = &bank{id: "b", state: state}
	a := fixtureAccess("default", "atlas")
	if _, ok := b.factDocument(a, memory); !ok {
		t.Fatal("valid fact document rejected")
	}
	experience := memory
	experience.Type, experience.FactType = "", "experience"
	if d, ok := b.factDocument(a, experience); !ok || d.Source.ID != "fd-source" {
		t.Fatalf("experience fact document: %+v %v", d, ok)
	}
	worldWithFactType := memory
	worldWithFactType.Type = ""
	worldWithFactType.FactType = "world"
	if _, ok := b.factDocument(a, worldWithFactType); !ok {
		t.Fatal("fact_type world rejected")
	}
	rejections := []struct {
		name   string
		mutate func(*providerMemory)
	}{
		{"observation kind", func(m *providerMemory) { m.Type = "observation" }},
		{"invalidated state", func(m *providerMemory) { m.State = "invalidated" }},
		{"metadata mismatch", func(m *providerMemory) { m.Metadata = map[string]string{"persona_digest": "other"} }},
		{"missing tag", func(m *providerMemory) { m.Tags = m.Tags[:len(m.Tags)-1] }},
		{"unknown document", func(m *providerMemory) { m.DocumentID = "unknown" }},
	}
	for _, tc := range rejections {
		t.Run(tc.name, func(t *testing.T) {
			m := memory
			m.Metadata = map[string]string{"persona_source_revision": memory.Metadata["persona_source_revision"], "persona_digest": memory.Metadata["persona_digest"]}
			m.Tags = slices.Clone(memory.Tags)
			tc.mutate(&m)
			if _, ok := b.factDocument(a, m); ok {
				t.Fatal("rejected memory accepted")
			}
		})
	}
	emptyStateMemory := memory
	emptyStateMemory.State = ""
	if _, ok := b.factDocument(a, emptyStateMemory); !ok {
		t.Fatal("empty state memory rejected")
	}
	for _, mutate := range []func(*documentRecord){
		func(d *documentRecord) { d.Uncommitted = true },
		func(d *documentRecord) { d.Purged = true },
		func(d *documentRecord) { d.Superseded = true },
	} {
		modified := doc
		mutate(&modified)
		b.state.Documents[doc.Source.documentID()] = modified
		if _, ok := b.factDocument(a, memory); ok {
			t.Fatal("uncommitted, purged or superseded document authorized")
		}
	}
	b.state.Documents[doc.Source.documentID()] = doc
	if _, ok := b.factDocument(fixtureAccess("default", "beta"), memory); ok {
		t.Fatal("cross-project access authorized")
	}
}

func TestCandidateLineageAndObservationBoundaries(t *testing.T) {
	doc := func(source, topic, visibility string, categories []string) documentRecord {
		return documentRecord{Source: sourceRef{ID: source, Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: visibility, Topic: topic, Digest: digest(source), Categories: categories}
	}
	docA := doc("cand-a", "atlas", "shared_with_workers", []string{"work", "health"})
	docB := doc("cand-b", "atlas", "shared_with_workers", []string{"health", "life"})
	docC := doc("cand-c", "other", "shared_with_workers", nil)
	docPrivate := doc("cand-p", "atlas", "assistant_only", nil)
	state := bankState{Generation: 7, Documents: map[string]documentRecord{}, Models: map[string]modelRecord{}, Receipts: map[string]savedReceipt{}}
	for _, d := range []documentRecord{docA, docB, docC, docPrivate} {
		state.Documents[d.Source.documentID()] = d
	}
	b := &bank{state: state}
	a := fixtureAccess("default", "atlas")
	fact := func(id string, d documentRecord) providerMemory {
		return providerMemory{ID: id, Text: "TEXT-" + id, Type: "world", DocumentID: d.Source.documentID(), Tags: d.tags(), Metadata: d.metadata(), State: "valid"}
	}
	mA, mB := fact("m-a", docA), fact("m-b", docB)
	facts := map[string]providerMemory{"m-a": mA, "m-b": mB}

	if _, ok := b.candidate(a, providerMemory{ID: "bad id", Text: "x"}, facts); ok {
		t.Fatal("invalid ID accepted")
	}
	if _, ok := b.candidate(a, providerMemory{ID: "m", Text: "   "}, facts); ok {
		t.Fatal("blank text accepted")
	}
	invalidState := mA
	invalidState.State = "invalidated"
	if _, ok := b.candidate(a, invalidState, facts); ok {
		t.Fatal("invalidated memory accepted")
	}
	c, ok := b.candidate(a, mA, facts)
	if !ok || c.Kind != "fact" || c.Project != "atlas" || c.Topic != "atlas" || c.Scope != docA.Scope || c.Visibility != docA.Visibility || !slices.Equal(c.Sources, []sourceRef{docA.Source}) || !slices.Equal(c.Categories, docA.Categories) {
		t.Fatalf("fact candidate: %+v %v", c, ok)
	}
	if c.Revision != revisionFor(state, mA, docA) {
		t.Fatal("candidate revision mismatch")
	}
	state.Generation++
	b.state = state
	advanced, _ := b.candidate(a, mA, facts)
	if advanced.Revision == c.Revision {
		t.Fatal("revision ignored bank generation")
	}

	obs := providerMemory{ID: "obs", Text: "OBS", Type: "observation", State: "valid", SourceFacts: []string{"m-a", "m-b"}}
	obs.Tags = slices.Clone(mA.Tags)
	for _, tag := range mB.Tags {
		if !slices.Contains(obs.Tags, tag) {
			obs.Tags = append(obs.Tags, tag)
		}
	}
	obsCandidate, ok := b.candidate(a, obs, facts)
	if !ok || obsCandidate.Kind != "entity_state" || len(obsCandidate.Sources) != 2 || !slices.Equal(obsCandidate.Categories, []string{"work", "health", "life"}) || obsCandidate.Topic != "atlas" {
		t.Fatalf("observation candidate: %+v %v", obsCandidate, ok)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*providerMemory)
	}{
		{"no parents", func(m *providerMemory) { m.SourceFacts = nil; m.SourceUnits = nil }},
		{"unknown parent", func(m *providerMemory) { m.SourceFacts = []string{"m-a", "missing"} }},
		{"parent visibility leak", func(m *providerMemory) {
			m.SourceFacts = []string{"m-a", "m-p"}
			m.Tags = slices.Clone(docPrivate.tags())
			m.Tags = append(m.Tags, docA.tags()...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := obs
			m.SourceFacts = slices.Clone(obs.SourceFacts)
			m.SourceUnits = nil
			m.Tags = slices.Clone(obs.Tags)
			tc.mutate(&m)
			if _, ok := b.candidate(a, m, map[string]providerMemory{
				"m-a": mA, "m-b": mB, "m-c": fact("m-c", docC), "m-p": fact("m-p", docPrivate),
			}); ok {
				t.Fatal("invalid observation accepted")
			}
		})
	}
	mixed := providerMemory{ID: "obs-mixed", Text: "MIXED", Type: "observation", State: "valid", SourceFacts: []string{"m-a", "m-c"}}
	mixed.Tags = slices.Clone(docA.tags())
	mixed.Tags = append(mixed.Tags, docC.tags()...)
	// Mixed topics under the same access clear the topic rather than leak it.
	wide := a
	wide.topic = ""
	mixedState := state
	mixedState.Documents = map[string]documentRecord{}
	for _, d := range []documentRecord{docA, docC} {
		mixedState.Documents[d.Source.documentID()] = d
	}
	wideBank := &bank{state: mixedState}
	mixedTags := slices.Clone(docA.tags())
	for _, tag := range docC.tags() {
		if !slices.Contains(mixedTags, tag) {
			mixedTags = append(mixedTags, tag)
		}
	}
	mixed.Tags = mixedTags
	candidate, ok := wideBank.candidate(wide, mixed, map[string]providerMemory{"m-a": mA, "m-c": fact("m-c", docC)})
	if !ok || candidate.Topic != "" {
		t.Fatalf("mixed-topic observation: %+v %v", candidate, ok)
	}
}

func TestMutateEditInvalidateReplayAndScopeBoundaries(t *testing.T) {
	f, e := newFake(t)
	bankID, docIDs, unitIDs := seedReadDocs(t, f, e, []seedReadDoc{{source: "mutate-a", text: "MUTATE-ORIGINAL"}})
	part := fixturePartition("default")
	state := loadStateFor(t, e, part)
	doc := state.Documents[docIDs[0]]
	memory := func() providerMemory {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.banks[bankID].units[unitIDs[0]]
	}
	grant := fixtureAccess("default", "atlas")
	expected := revisionFor(state, memory(), doc)

	invalidRequests := []mutateRequest{
		{access: grant, OperationID: "bad", ID: "bad id", Expected: expected, Action: "edit", Text: "x"},
		{access: grant, OperationID: "bad", ID: unitIDs[0], Expected: "", Action: "edit", Text: "x"},
		{access: grant, OperationID: "bad\nid", ID: unitIDs[0], Expected: expected, Action: "edit", Text: "x"},
		{access: grant, OperationID: "bad", ID: unitIDs[0], Expected: expected, Action: "delete"},
		{access: grant, OperationID: "bad", ID: unitIDs[0], Expected: expected, Action: "edit", Text: "   "},
		{access: grant, OperationID: "bad", ID: unitIDs[0], Expected: expected, Action: "edit", Text: strings.Repeat("a", 4097)},
		{access: grant, OperationID: "bad", ID: unitIDs[0], Expected: expected, Action: "invalidate", Reason: strings.Repeat("r", 513)},
	}
	if _, err := e.mutate(t.Context(), mutateRequest{access: access{}, OperationID: "bad", ID: unitIDs[0], Expected: expected, Action: "edit", Text: "x"}); err != errDenied {
		t.Fatalf("invalid access mutate = %v", err)
	}
	for i, req := range invalidRequests {
		if _, err := e.mutate(t.Context(), req); err == nil {
			t.Fatalf("invalid mutate %d accepted", i)
		} else {
			assertErrorCode(t, err, "invalid")
		}
	}

	crossScope := mutateRequest{access: fixtureAccess("default", "beta"), OperationID: "cross", ID: unitIDs[0], Expected: expected, Action: "edit", Text: "CROSS"}
	if _, err := e.mutate(t.Context(), crossScope); err != errDenied {
		t.Fatalf("cross-scope mutate = %v", err)
	}
	if memory().Text != "MUTATE-ORIGINAL" {
		t.Fatal("cross-scope mutate modified provider")
	}
	stale := mutateRequest{access: grant, OperationID: "stale", ID: unitIDs[0], Expected: "wrong", Action: "edit", Text: "STALE"}
	if _, err := e.mutate(t.Context(), stale); err != errConflict {
		t.Fatalf("stale mutate = %v", err)
	}

	edit := mutateRequest{access: grant, OperationID: "mut-edit", ID: unitIDs[0], Expected: expected, Action: "edit", Text: "MUTATE-EDITED"}
	edited, err := e.mutate(t.Context(), edit)
	mustComplete(t, edited, err)
	if edited.DocumentID != docIDs[0] || edited.Revision != 1 || !slices.Contains(edited.Verified, "mutation_readback") {
		t.Fatalf("edit receipt: %+v", edited)
	}
	if memory().Text != "MUTATE-EDITED" {
		t.Fatalf("provider text after edit: %+v", memory())
	}
	f.mu.Lock()
	calls := len(f.calls)
	f.mu.Unlock()
	replayed, err := e.mutate(t.Context(), edit)
	if err != nil || replayed.DocumentID != edited.DocumentID || replayed.OperationID != edited.OperationID {
		t.Fatalf("edit replay: %+v %v", replayed, err)
	}
	f.mu.Lock()
	if len(f.calls) != calls {
		t.Fatal("mutate replay reached provider")
	}
	f.mu.Unlock()
	conflictReplay := edit
	conflictReplay.Text = "MUTATE-OTHER"
	if _, err := e.mutate(t.Context(), conflictReplay); err != errConflict {
		t.Fatalf("conflicting mutate replay = %v", err)
	}
	crossReplay := edit
	crossReplay.access = fixtureAccess("default", "beta")
	if _, err := e.mutate(t.Context(), crossReplay); err != errConflict {
		t.Fatalf("cross-scope mutate replay = %v", err)
	}

	state = loadStateFor(t, e, part)
	afterEdit := revisionFor(state, memory(), doc)
	editedEntries, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "MUTATE"))
	if err != nil || len(editedEntries.Entries) != 1 || editedEntries.Entries[0].Text != "MUTATE-EDITED" {
		t.Fatalf("entries after edit: %+v %v", editedEntries, err)
	}

	noop := mutateRequest{access: grant, OperationID: "mut-noop", ID: unitIDs[0], Expected: afterEdit, Action: "edit", Text: "MUTATE-EDITED"}
	noopReceipt, err := e.mutate(t.Context(), noop)
	mustComplete(t, noopReceipt, err)
	state = loadStateFor(t, e, part)
	afterNoop := revisionFor(state, memory(), doc)

	invalidate := mutateRequest{access: grant, OperationID: "mut-invalidate", ID: unitIDs[0], Expected: afterNoop, Action: "invalidate", Reason: "obsolete"}
	invalidated, err := e.mutate(t.Context(), invalidate)
	mustComplete(t, invalidated, err)
	if memory().State != "invalidated" {
		t.Fatalf("provider state after invalidate: %+v", memory())
	}
	entries, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "MUTATE"))
	if err != nil || len(entries.Entries) != 0 {
		t.Fatalf("invalidated entry still visible: %+v %v", entries, err)
	}
	editInvalidated := mutateRequest{access: grant, OperationID: "mut-after", ID: unitIDs[0], Expected: afterEdit, Action: "edit", Text: "REVIVE"}
	if _, err := e.mutate(t.Context(), editInvalidated); err != errConflict {
		t.Fatalf("edit after invalidate = %v", err)
	}
	reInvalidate := invalidate
	reInvalidate.OperationID = "mut-invalidate-2"
	if _, err := e.mutate(t.Context(), reInvalidate); err != errConflict {
		t.Fatalf("second invalidate = %v", err)
	}

	// Rebuild, missing bank creation and foreign intents fence mutations.
	rebuild := *e
	rebuildState := loadStateFor(t, &rebuild, part)
	rebuildState.Rebuild = true
	b, err := rebuild.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.state = rebuildState
	if err := b.save(); err != nil {
		b.release()
		t.Fatal(err)
	}
	b.release()
	rebuildMutate := mutateRequest{access: grant, OperationID: "mut-rebuild", ID: unitIDs[0], Expected: afterNoop, Action: "edit", Text: "REBUILD"}
	if _, err := rebuild.mutate(t.Context(), rebuildMutate); err != errBusy {
		t.Fatalf("rebuild mutate = %v", err)
	}
}

func TestInspectKindsScopesAndFailures(t *testing.T) {
	f, e := newFake(t)
	bankID, docIDs, unitIDs := seedReadDocs(t, f, e, []seedReadDoc{
		{source: "inspect-a", text: "INSPECT-FACT-A"},
		{source: "inspect-b", text: "INSPECT-FACT-B"},
	})
	part := fixturePartition("default")
	grant := fixtureAccess("default", "atlas")
	state := loadStateFor(t, e, part)

	if _, err := e.inspect(t.Context(), inspectRequest{access: access{}, Kind: "document", ID: docIDs[0]}); err == nil {
		t.Fatal("invalid access accepted")
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "document", ID: "bad id"}); err == nil {
		t.Fatal("invalid ID accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "unknown", ID: docIDs[0]}); err == nil {
		t.Fatal("unknown kind accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: fixtureAccess("default", "beta"), Kind: "document", ID: docIDs[0]}); err != errDenied {
		t.Fatalf("cross-scope document inspect = %v", err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "document", ID: "doc-missing"}); err != errDenied {
		t.Fatalf("unknown document inspect = %v", err)
	}
	docResult, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "document", ID: docIDs[0]})
	if err != nil || docResult.Document == nil || docResult.Document.ID != docIDs[0] || docResult.Source == nil || docResult.Source.ID != "inspect-a" || docResult.Revision != 1 || len(docResult.History) != 0 {
		t.Fatalf("document inspect: %+v %v", docResult, err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "memory", ID: unitIDs[0]}); err != nil {
		t.Fatal(err)
	}
	memoryResult, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "memory", ID: unitIDs[0]})
	if err != nil || memoryResult.Memory == nil || memoryResult.Memory.Text != "INSPECT-FACT-A" || memoryResult.Memory.Kind != "fact" {
		t.Fatalf("memory inspect: %+v %v", memoryResult, err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: fixtureAccess("default", "beta"), Kind: "memory", ID: unitIDs[0]}); err != errDenied {
		t.Fatalf("cross-scope memory inspect = %v", err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "memory", ID: "missing-memory"}); !missing(err) {
		t.Fatalf("missing memory inspect = %v", err)
	}
	f.mu.Lock()
	f.banks[bankID].units["obs-missing-parent"] = providerMemory{ID: "obs-missing-parent", Text: "OBS", Type: "observation", State: "valid", SourceFacts: []string{"missing-parent"}}
	f.mu.Unlock()
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "memory", ID: "obs-missing-parent"}); !missing(err) {
		t.Fatalf("observation missing parent inspect = %v", err)
	}

	// Uncommitted document conflicts; purged document is denied.
	b, err := e.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	updateState := func(fn func(*bankState)) {
		t.Helper()
		if err := b.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer b.release()
		fn(&b.state)
		if err := b.save(); err != nil {
			t.Fatal(err)
		}
	}
	updateState(func(s *bankState) {
		doc := s.Documents[docIDs[0]]
		doc.Uncommitted = true
		s.Documents[docIDs[0]] = doc
	})
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "document", ID: docIDs[0]}); err != errConflict {
		t.Fatalf("uncommitted document inspect = %v", err)
	}
	updateState(func(s *bankState) {
		doc := s.Documents[docIDs[0]]
		doc.Uncommitted = false
		doc.Purged = true
		s.Documents[docIDs[0]] = doc
	})
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "document", ID: docIDs[0]}); err != errDenied {
		t.Fatalf("purged document inspect = %v", err)
	}
	updateState(func(s *bankState) {
		doc := s.Documents[docIDs[0]]
		doc.Purged = false
		s.Documents[docIDs[0]] = doc
	})

	model := reflectRequest{partition: part, OperationID: "inspect-model-op", ModelID: "inspect-summary", Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers", Revision: 1, Name: "Summary", Query: "INSPECT"}
	modelReceipt, err := e.reflect(t.Context(), model)
	mustComplete(t, modelReceipt, err)
	modelInspect := inspectRequest{access: grant, Kind: "mental_model", ID: modelReceipt.ModelID, IncludeHistory: true}
	modelResult, err := e.inspect(t.Context(), modelInspect)
	if err != nil || modelResult.Model == nil || modelResult.Model.ID != modelReceipt.ModelID || modelResult.Revision != 1 || len(modelResult.History) == 0 {
		t.Fatalf("model inspect: %+v %v", modelResult, err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: fixtureAccess("default", "beta"), Kind: "mental_model", ID: modelReceipt.ModelID}); err != errDenied {
		t.Fatalf("cross-scope model inspect = %v", err)
	}
	if _, err := e.inspect(t.Context(), inspectRequest{access: grant, Kind: "mental_model", ID: "missing-model"}); err != errDenied {
		t.Fatalf("unknown model inspect = %v", err)
	}
	f.mu.Lock()
	f.banks[bankID].models[modelReceipt.ModelID] = func() providerModel {
		m := f.banks[bankID].models[modelReceipt.ModelID]
		m.Stale = true
		return m
	}()
	f.mu.Unlock()
	if _, err := e.inspect(t.Context(), modelInspect); err != errBusy {
		t.Fatalf("stale model inspect = %v", err)
	}
	f.mu.Lock()
	f.banks[bankID].models[modelReceipt.ModelID] = func() providerModel {
		m := f.banks[bankID].models[modelReceipt.ModelID]
		m.Stale = false
		m.Tags = nil
		return m
	}()
	f.mu.Unlock()
	if _, err := e.inspect(t.Context(), modelInspect); err != errConflict {
		t.Fatalf("model readback mismatch inspect = %v", err)
	}
	f.mu.Lock()
	f.banks[bankID].models[modelReceipt.ModelID] = func() providerModel {
		m := f.banks[bankID].models[modelReceipt.ModelID]
		local := state.Models[modelReceipt.ModelID]
		m.Tags = local.tags()
		return m
	}()
	f.mu.Unlock()
	updateState(func(s *bankState) {
		local := s.Models[modelReceipt.ModelID]
		local.Generation++
		s.Models[modelReceipt.ModelID] = local
	})
	if _, err := e.inspect(t.Context(), modelInspect); err != errBusy {
		t.Fatalf("model generation mismatch inspect = %v", err)
	}
	updateState(func(s *bankState) {
		local := s.Models[modelReceipt.ModelID]
		local.Generation--
		s.Models[modelReceipt.ModelID] = local
	})
	updateState(func(s *bankState) { s.Rebuild = true })
	if _, err := e.inspect(t.Context(), modelInspect); err != errBusy {
		t.Fatalf("rebuild inspect = %v", err)
	}
}

func TestRecallRPCEnvelopeAndLegacyGrantBoundaries(t *testing.T) {
	f, e := newFake(t)
	retainComplete(t, e, fixtureRetain("default", "rpc-a", "atlas", "RPC-PROJECT-ATLAS", 1))
	retainComplete(t, e, fixtureRetain("default", "rpc-b", "beta", "RPC-PROJECT-BETA", 1))
	retainComplete(t, e, fixtureGlobalRetain("rpc-g", "RPC-GLOBAL-SHARED", "shared_with_workers"))
	retainComplete(t, e, fixtureGlobalRetain("rpc-p", "RPC-GLOBAL-PRIVATE", "assistant_only"))

	if _, err := e.recallRPC(t.Context(), json.RawMessage(`{"owner_id":`)); err != nil && err != errDenied {
		t.Fatalf("malformed recall = %v", err)
	} else if err != errDenied {
		t.Fatal("malformed recall accepted")
	}
	if _, err := e.recallRPC(t.Context(), json.RawMessage(`{"owner_id":"other"}`)); err != errDenied {
		t.Fatalf("wrong owner recall = %v", err)
	}

	legacy := map[string]any{
		"owner_id": "test-owner", "space_id": "main", "dataset_id": "default", "visibility": []string{"shared_with_workers"},
		"scope": []map[string]string{{"kind": "project", "id": "atlas"}},
		"query": "RPC", "limit": 20,
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.recallRPC(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	recall, ok := result.(recallResult)
	if !ok || len(recall.Candidates) != 1 || recall.Candidates[0].Text != "RPC-PROJECT-ATLAS" || recall.Candidates[0].Visibility != "shared_with_workers" || recall.Candidates[0].Space != "" {
		t.Fatalf("legacy recall: %#v", result)
	}
	legacySpaceConflict := map[string]any{
		"owner_id": "test-owner", "dataset_id": "default", "visibility": []string{"shared_with_workers"}, "space": "red", "space_id": "main",
		"scope": []map[string]string{{"kind": "global", "id": "main"}}, "query": "RPC", "limit": 20,
	}
	raw, _ = json.Marshal(legacySpaceConflict)
	if _, err := e.recallRPC(t.Context(), raw); err != errDenied {
		t.Fatalf("legacy space conflict = %v", err)
	}
	legacyBadProject := map[string]any{
		"owner_id": "test-owner", "space_id": "main", "dataset_id": "default", "visibility": []string{"shared_with_workers"}, "project": " padded",
		"scope": []map[string]string{{"kind": "global", "id": "main"}}, "query": "RPC", "limit": 20,
	}
	raw, _ = json.Marshal(legacyBadProject)
	if _, err := e.recallRPC(t.Context(), raw); err != errDenied {
		t.Fatalf("legacy invalid project = %v", err)
	}
	legacyProject := map[string]any{
		"owner_id": "test-owner", "space_id": "main", "dataset_id": "default", "visibility": []string{"shared_with_workers"}, "project": "atlas",
		"scope": []map[string]string{{"kind": "project", "id": "atlas"}}, "query": "RPC", "limit": 20,
	}
	raw, _ = json.Marshal(legacyProject)
	result, err = e.recallRPC(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if recall := result.(recallResult); len(recall.Candidates) != 1 || recall.Candidates[0].Text != "RPC-PROJECT-ATLAS" {
		t.Fatalf("legacy project recall: %+v", recall)
	}

	newEnvelope := func(mutate func(map[string]any)) json.RawMessage {
		t.Helper()
		env := map[string]any{
			"owner_id": "test-owner", "contract_version": 2, "dataset_id": "default",
			"visibility": "shared_with_workers", "scope": "worker", "space_id": "main",
			"query": "RPC", "limit": 20, "max_tokens": 512,
		}
		if mutate != nil {
			mutate(env)
		}
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	result, err = e.recallRPC(t.Context(), newEnvelope(func(env map[string]any) { env["projects"] = []string{"atlas"} }))
	if err != nil {
		t.Fatal(err)
	}
	workerRecall := result.(recallResult)
	var texts []string
	for _, c := range workerRecall.Candidates {
		texts = append(texts, c.Text)
		if c.Visibility != "shared" || c.Space != "main" {
			t.Fatalf("worker candidate labels: %+v", c)
		}
	}
	slices.Sort(texts)
	if !slices.Equal(texts, []string{"RPC-GLOBAL-SHARED", "RPC-PROJECT-ATLAS"}) {
		t.Fatalf("worker recall texts = %v", texts)
	}
	result, err = e.recallRPC(t.Context(), newEnvelope(func(env map[string]any) { env["scope"], env["visibility"] = "owner", "private" }))
	if err != nil {
		t.Fatal(err)
	}
	ownerTexts := map[string]bool{}
	for _, c := range result.(recallResult).Candidates {
		ownerTexts[c.Text] = true
	}
	for _, want := range []string{"RPC-GLOBAL-SHARED", "RPC-GLOBAL-PRIVATE", "RPC-PROJECT-ATLAS", "RPC-PROJECT-BETA"} {
		if !ownerTexts[want] {
			t.Fatalf("owner recall missing %q: %+v", want, ownerTexts)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing dataset", func(env map[string]any) { delete(env, "dataset_id") }},
		{"wrong dataset", func(env map[string]any) { env["dataset_id"] = "other" }},
		{"missing visibility", func(env map[string]any) { delete(env, "visibility") }},
		{"invalid visibility", func(env map[string]any) { env["visibility"] = "secret" }},
		{"worker private", func(env map[string]any) { env["scope"], env["visibility"] = "worker", "private" }},
		{"negative tokens", func(env map[string]any) { env["max_tokens"] = -1 }},
		{"foreign space", func(env map[string]any) { env["scope"], env["space_id"] = "space:red", "blue" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.recallRPC(t.Context(), newEnvelope(tc.mutate)); err == nil {
				t.Fatal("invalid recall accepted")
			}
		})
	}
	f.mu.Lock()
	calls := len(f.calls)
	f.mu.Unlock()
	if calls == 0 {
		t.Fatal("no provider recall calls recorded")
	}
}
