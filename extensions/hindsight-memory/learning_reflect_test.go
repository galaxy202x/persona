package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func learningTransport(t *testing.T, e *engine, handle func(*http.Request) (*http.Response, bool, error)) *engine {
	t.Helper()
	base := e.client.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	copied := *e
	copied.client = newClient(t.Context(), copied.cfg, e.client.key, &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if resp, handled, err := handle(req); handled {
			return resp, err
		}
		return base.RoundTrip(req)
	})})
	return &copied
}

func reflectFixture(project string) reflectRequest {
	return reflectRequest{
		partition:   fixturePartition("default"),
		OperationID: "reflect-op",
		ModelID:     "summary-model",
		Scope:       scope{"project", project},
		Visibility:  "shared_with_workers",
		Revision:    1,
		Expected:    0,
		Name:        "Summary",
		Query:       "STATE",
	}
}

func TestRetainRequestValidationMatrix(t *testing.T) {
	valid := fixtureRetain("default", "validate-source", "atlas", "VALID-CONTENT", 1)
	valid.Timestamp = "unset"
	valid.Context = strings.Repeat("c", 4096)
	if err := valid.validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	valid.Timestamp = "2026-01-02T03:04:05.123456789Z"
	if err := valid.validate(); err != nil {
		t.Fatalf("valid timestamp rejected: %v", err)
	}
	valid.Content = strings.Repeat("x", 1<<20)
	if err := valid.validate(); err != nil {
		t.Fatalf("max content rejected: %v", err)
	}

	invalid := []struct {
		name   string
		mutate func(*retainRequest)
	}{
		{"padded project", func(p *retainRequest) { p.Project = " atlas" }},
		{"control topic", func(p *retainRequest) { p.Topic = "atlas\n" }},
		{"empty source", func(p *retainRequest) { p.Source.ID = "" }},
		{"zero revision", func(p *retainRequest) { p.Source.Revision = 0 }},
		{"padded segment", func(p *retainRequest) { p.Source.Segment = " seg" }},
		{"bad scope kind", func(p *retainRequest) { p.Scope.Kind = "team" }},
		{"bad scope id", func(p *retainRequest) { p.Scope.ID = "atlas\x01" }},
		{"bad visibility", func(p *retainRequest) { p.Visibility = "secret" }},
		{"too many categories", func(p *retainRequest) {
			p.Categories = []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9"}
		}},
		{"uppercase category", func(p *retainRequest) { p.Categories = []string{"Work"} }},
		{"digit category", func(p *retainRequest) { p.Categories = []string{"1work"} }},
		{"dash category", func(p *retainRequest) { p.Categories = []string{"with-dash"} }},
		{"empty category", func(p *retainRequest) { p.Categories = []string{""} }},
		{"long category", func(p *retainRequest) { p.Categories = []string{"a" + strings.Repeat("b", 32)} }},
		{"blank content", func(p *retainRequest) { p.Content = "   " }},
		{"oversized content", func(p *retainRequest) { p.Content = strings.Repeat("x", (1<<20)+1) }},
		{"oversized context", func(p *retainRequest) { p.Context = strings.Repeat("c", 4097) }},
		{"bad timestamp", func(p *retainRequest) { p.Timestamp = "yesterday" }},
		{"invalid date timestamp", func(p *retainRequest) { p.Timestamp = "2026-13-40T03:04:05Z" }},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			p := fixtureRetain("default", "validate-source", "atlas", "VALID-CONTENT", 1)
			tc.mutate(&p)
			if err := p.validate(); err == nil {
				t.Fatal("invalid retain request accepted")
			} else {
				assertErrorCode(t, err, "invalid")
			}
		})
	}
	nilCategories := fixtureRetain("default", "validate-source", "atlas", "VALID-CONTENT", 1)
	nilCategories.Categories = nil
	if err := nilCategories.validate(); err != errDenied {
		t.Fatalf("nil categories = %v", err)
	}
	_, e := newFake(t)
	if _, err := e.retain(t.Context(), nilCategories); err != errDenied {
		t.Fatalf("retain nil categories = %v", err)
	}
	badOperation := fixtureRetain("default", "validate-source", "atlas", "VALID-CONTENT", 1)
	badOperation.OperationID = "bad\noperation"
	if _, err := e.retain(t.Context(), badOperation); err == nil {
		t.Fatal("invalid operation ID accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
}

func TestDocumentRelinkAndEquivalentRevisionRules(t *testing.T) {
	global := scope{"global", "main"}
	atlas := scope{"project", "atlas"}
	beta := scope{"project", "beta"}

	remember := documentRecord{Source: sourceRef{ID: "remember-1", Revision: 1}, Scope: global, Visibility: "private", ContentHash: "hash"}
	relinked := remember
	relinked.Source.Revision = 2
	relinked.Project = "atlas"
	if !remember.canRelink(relinked) {
		t.Fatal("private remember relink across projects rejected")
	}
	if remember.canRelink(func() documentRecord {
		next := relinked
		next.Scope = atlas
		return next
	}()) {
		t.Fatal("remember relink with project scope accepted")
	}
	if remember.canRelink(func() documentRecord {
		next := relinked
		next.Visibility = "assistant_only"
		return next
	}()) {
		t.Fatal("remember relink with changed visibility accepted")
	}
	if remember.canRelink(func() documentRecord {
		next := relinked
		next.Source.Revision = 1
		return next
	}()) {
		t.Fatal("remember relink without revision bump accepted")
	}
	if remember.canRelink(remember) {
		t.Fatal("same-project relink accepted")
	}

	shared := documentRecord{Source: sourceRef{ID: "shared:abc", Revision: 1}, Scope: global, Visibility: "shared", ContentHash: "hash"}
	sharedNext := shared
	sharedNext.Source.Revision = 2
	sharedNext.Project = "atlas"
	sharedNext.Scope = atlas
	if !shared.canRelink(sharedNext) {
		t.Fatal("shared relink to project scope rejected")
	}
	if shared.canRelink(func() documentRecord {
		next := sharedNext
		next.Scope = global
		return next
	}()) {
		t.Fatal("shared relink with mismatched project scope accepted")
	}
	if shared.canRelink(func() documentRecord {
		next := sharedNext
		next.ContentHash = "changed"
		return next
	}()) {
		t.Fatal("shared relink with changed content accepted")
	}
	if shared.canRelink(func() documentRecord {
		next := sharedNext
		next.Visibility = "shared_with_workers"
		return next
	}()) {
		t.Fatal("shared relink with non-canonical visibility accepted")
	}
	if shared.canRelink(func() documentRecord {
		next := sharedNext
		next.Source.ID = "remember-1"
		return next
	}()) {
		t.Fatal("shared relink with non-shared source accepted")
	}
	projectShared := documentRecord{Source: sourceRef{ID: "shared:xyz", Revision: 1}, Scope: atlas, Visibility: "shared", ContentHash: "hash"}
	projectNext := projectShared
	projectNext.Source.Revision = 2
	projectNext.Scope = beta
	if !projectShared.canRelink(projectNext) {
		t.Fatal("shared relink between project scopes rejected")
	}
	badProject := projectShared
	badProject.Project = "atlas"
	badProject.Scope = global
	if badProject.canRelink(projectNext) {
		t.Fatal("relink from inconsistent source scope accepted")
	}
	badTarget := projectNext
	badTarget.Project = "beta"
	badTarget.Scope = global
	if projectShared.canRelink(badTarget) {
		t.Fatal("relink to inconsistent target scope accepted")
	}

	base := documentRecord{
		Source: sourceRef{ID: "eq-source", Revision: 2}, Scope: atlas, Project: "atlas", Topic: "atlas",
		Visibility: "shared_with_workers", ContentHash: "hash", Categories: []string{"work", "health"},
	}
	same := base
	same.Visibility = "shared"
	if !base.equivalentRevision(same) {
		t.Fatal("canonical visibility equivalent revision rejected")
	}
	privateBase := base
	privateBase.Visibility = "assistant_only"
	privateSame := privateBase
	privateSame.Visibility = "private"
	if !privateBase.equivalentRevision(privateSame) {
		t.Fatal("canonical private visibility equivalent revision rejected")
	}
	ownerSame := privateBase
	ownerSame.Visibility = "owner_only"
	if !privateBase.equivalentRevision(ownerSame) {
		t.Fatal("owner_only equivalent private revision rejected")
	}
	mutations := []struct {
		name   string
		mutate func(*documentRecord)
	}{
		{"source revision", func(d *documentRecord) { d.Source.Revision = 3 }},
		{"source segment", func(d *documentRecord) { d.Source.Segment = "seg" }},
		{"content hash", func(d *documentRecord) { d.ContentHash = "other" }},
		{"scope", func(d *documentRecord) { d.Scope = beta }},
		{"project", func(d *documentRecord) { d.Project = "beta" }},
		{"topic", func(d *documentRecord) { d.Topic = "beta" }},
		{"categories order", func(d *documentRecord) { d.Categories = []string{"health", "work"} }},
		{"visibility", func(d *documentRecord) { d.Visibility = "private" }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			next := base
			next.Categories = slices.Clone(base.Categories)
			tc.mutate(&next)
			if base.equivalentRevision(next) {
				t.Fatal("changed revision considered equivalent")
			}
		})
	}
	uncommittedBase := base
	uncommittedBase.Uncommitted = true
	if uncommittedBase.equivalentRevision(base) {
		t.Fatal("uncommitted existing record considered equivalent")
	}
	nilCategories := base
	nilCategories.Categories = nil
	emptyCategories := base
	emptyCategories.Categories = []string{}
	if !nilCategories.equivalentRevision(emptyCategories) {
		t.Fatal("nil and empty categories should compare equal")
	}
}

func TestAppendOperationsDedupAndChildFiltering(t *testing.T) {
	previous := []string{"op-a", "op-b"}
	op := providerOperation{ID: "op-b"}
	op.Child = append(op.Child, struct {
		ID string `json:"operation_id"`
	}{ID: "op-c"}, struct {
		ID string `json:"operation_id"`
	}{ID: "bad child"}, struct {
		ID string `json:"operation_id"`
	}{ID: "op-a"})
	got := appendOperations(previous, op)
	want := []string{"op-a", "op-b", "op-c", "op-a"}
	if !slices.Equal(got, want) {
		t.Fatalf("appendOperations = %v, want %v", got, want)
	}
	if !slices.Equal(previous, []string{"op-a", "op-b"}) {
		t.Fatalf("appendOperations mutated input: %v", previous)
	}
	freshOp := providerOperation{ID: "op-new"}
	freshOp.Child = append(freshOp.Child, struct {
		ID string `json:"operation_id"`
	}{ID: "child-1"}, struct {
		ID string `json:"operation_id"`
	}{ID: ""})
	fresh := appendOperations(nil, freshOp)
	if !slices.Equal(fresh, []string{"op-new", "child-1"}) {
		t.Fatalf("appendOperations nil previous = %v", fresh)
	}
}

func TestReadModelAndEnsureCreatedBoundaries(t *testing.T) {
	scopeAtlas := scope{"project", "atlas"}
	expectedTags := []string{managedTag, scopeAtlas.tag(), visibilityTag("shared")}
	client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1/default/banks/b/mental-models/")
		model := providerModel{ID: id, BankID: "b", Name: "N", Query: "Q", Tags: slices.Clone(expectedTags), Refreshed: "now"}
		switch id {
		case "good":
		case "wrong-id":
			model.ID = "other"
		case "wrong-bank":
			model.BankID = "other"
		case "missing-tag":
			model.Tags = model.Tags[:2]
		case "not-refreshed":
			model.Refreshed = ""
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(model)
	}, 5)
	b := &bank{id: "b", path: "/v1/default/banks/b", client: client}
	record := modelRecord{ID: "good", Scope: scopeAtlas, Visibility: "shared"}
	if model, err := b.readModel(t.Context(), record); err != nil || model.Name != "N" {
		t.Fatalf("readModel good: %+v %v", model, err)
	}
	for _, id := range []string{"wrong-id", "wrong-bank", "missing-tag", "not-refreshed"} {
		candidate := record
		candidate.ID = id
		if _, err := b.readModel(t.Context(), candidate); err != errConflict {
			t.Fatalf("readModel %s = %v", id, err)
		}
	}
	missingRecord := record
	missingRecord.ID = "missing"
	if _, err := b.readModel(t.Context(), missingRecord); !missing(err) {
		t.Fatalf("readModel missing = %v", err)
	}

	f, e := newFake(t)
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	retainComplete(t, e, fixtureRetain("default", "create-a", "atlas", "CREATE-A", 1))
	state := loadStateFor(t, e, part)
	if !state.Created || state.Creating || state.Intent != nil {
		t.Fatalf("created ledger state: %+v", state)
	}
	f.mu.Lock()
	_, bankExists := f.banks[bankID]
	f.mu.Unlock()
	if !bankExists {
		t.Fatal("fake bank was not created")
	}
	putPath := "PUT /v1/default/banks/" + bankID
	if count := slices.IndexFunc(f.calls, func(call string) bool { return call == putPath }); count < 0 {
		t.Fatal("bank creation PUT not recorded")
	}
	f.mu.Lock()
	putCount := 0
	for _, call := range f.calls {
		if call == putPath {
			putCount++
		}
	}
	f.mu.Unlock()
	retainComplete(t, e, fixtureRetain("default", "create-b", "atlas", "CREATE-B", 1))
	f.mu.Lock()
	putCountAfter := 0
	for _, call := range f.calls {
		if call == putPath {
			putCountAfter++
		}
	}
	f.mu.Unlock()
	if putCount != 1 || putCountAfter != 1 {
		t.Fatalf("bank creation PUT count = %d then %d", putCount, putCountAfter)
	}

	// A provider bank with no local ledger fails closed into rebuild.
	orphanF, orphanE := newFake(t)
	orphanPart := fixturePartition("default")
	orphanID, err := orphanE.bankID(orphanPart)
	if err != nil {
		t.Fatal(err)
	}
	orphanF.mu.Lock()
	orphanF.banks[orphanID] = &fakeBank{docs: map[string]providerDocument{}, units: map[string]providerMemory{}, models: map[string]providerModel{}, operations: map[string]string{}, histories: map[string]bool{}}
	orphanF.mu.Unlock()
	orphanReq := fixtureRetain("default", "orphan-source", "atlas", "ORPHAN", 1)
	pending, err := orphanE.retain(t.Context(), orphanReq)
	if err != nil || pending.Status != "pending" || !pending.RebuildRequired || !slices.Equal(pending.Pending, []string{"bank_create"}) {
		t.Fatalf("orphan retain: %+v %v", pending, err)
	}
	orphanState := loadStateFor(t, orphanE, orphanPart)
	if !orphanState.Rebuild || orphanState.Created || orphanState.Intent == nil {
		t.Fatalf("orphan ledger state: %+v", orphanState)
	}
	orphanF.mu.Lock()
	for _, call := range orphanF.calls {
		if strings.HasPrefix(call, "POST ") && strings.Contains(call, "/memories") {
			t.Fatalf("orphan bank reached memory POST: %v", orphanF.calls)
		}
	}
	orphanF.mu.Unlock()

	for _, tc := range []struct {
		name    string
		handler func(*http.Request) (*http.Response, bool, error)
	}{
		{
			name: "wrong bank id",
			handler: func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/banks/"+bankID) {
					return jsonHTTPResponse(req, http.StatusOK, []byte(`{"bank_id":"other"}`)), true, nil
				}
				return nil, false, nil
			},
		},
		{
			name: "provider failure",
			handler: func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/banks/"+bankID) {
					return jsonHTTPResponse(req, http.StatusInternalServerError, []byte(`{}`)), true, nil
				}
				return nil, false, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failF, failE := newFake(t)
			failID, err := failE.bankID(fixturePartition("default"))
			if err != nil {
				t.Fatal(err)
			}
			wrapped := learningTransport(t, failE, func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/banks/"+failID) {
					return tc.handler(req)
				}
				return nil, false, nil
			})
			req := fixtureRetain("default", "create-fail", "atlas", "FAIL", 1)
			r, err := wrapped.retain(t.Context(), req)
			if err != nil || r.Status != "pending" || r.RebuildRequired || !slices.Equal(r.Pending, []string{"bank_create"}) {
				t.Fatalf("failed create retain: %+v %v", r, err)
			}
			state := loadStateFor(t, wrapped, fixturePartition("default"))
			if state.Created || !state.Creating || state.Rebuild || state.Intent == nil {
				t.Fatalf("failed create ledger state: %+v", state)
			}
			failF.mu.Lock()
			for _, call := range failF.calls {
				if strings.HasPrefix(call, "POST ") && strings.Contains(call, "/memories") {
					t.Fatalf("failed create reached memory POST: %v", failF.calls)
				}
			}
			failF.mu.Unlock()
		})
	}
}

func TestReflectValidationAndSourceRequirements(t *testing.T) {
	_, e := newFake(t)
	base := reflectFixture("atlas")
	invalid := []struct {
		name   string
		mutate func(*reflectRequest)
	}{
		{"invalid model id", func(p *reflectRequest) { p.ModelID = "bad\nid" }},
		{"empty model id", func(p *reflectRequest) { p.ModelID = "" }},
		{"invalid scope", func(p *reflectRequest) { p.Scope = scope{"team", "atlas"} }},
		{"invalid scope id", func(p *reflectRequest) { p.Scope.ID = "atlas\x01" }},
		{"invalid visibility", func(p *reflectRequest) { p.Visibility = "secret" }},
		{"zero revision", func(p *reflectRequest) { p.Revision = 0 }},
		{"revision not above expected", func(p *reflectRequest) { p.Revision = 1; p.Expected = 1 }},
		{"blank query", func(p *reflectRequest) { p.Query = "   " }},
		{"long query", func(p *reflectRequest) { p.Query = strings.Repeat("q", 4097) }},
		{"blank name", func(p *reflectRequest) { p.Name = "  " }},
		{"long name", func(p *reflectRequest) { p.Name = strings.Repeat("n", 257) }},
		{"invalid operation", func(p *reflectRequest) { p.OperationID = "bad\nop" }},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mutate(&p)
			if _, err := e.reflect(t.Context(), p); err == nil {
				t.Fatal("invalid reflect accepted")
			} else {
				assertErrorCode(t, err, "invalid")
			}
		})
	}
	wrongOwner := base
	wrongOwner.partition.OwnerID = "other-owner"
	if _, err := e.reflect(t.Context(), wrongOwner); err != errDenied {
		t.Fatalf("wrong owner reflect = %v", err)
	}
	if _, err := e.reflect(t.Context(), base); err != errDenied {
		t.Fatalf("reflect without source = %v", err)
	}
	if state := loadStateFor(t, e, fixturePartition("default")); state.Intent != nil || len(state.Models) != 0 {
		t.Fatalf("denied reflect mutated ledger: %+v", state)
	}

	// An async submission is not a committed source until its poll completes.
	async := fixtureRetain("default", "uncommitted-source", "atlas", "UNCOMMITTED", 1)
	async.OperationID, async.Async = "async-reflect-source", true
	submitted, err := e.retain(t.Context(), async)
	if err != nil || submitted.Status != "submitted" {
		t.Fatalf("async source submit: %+v %v", submitted, err)
	}
	if _, err := e.reflect(t.Context(), base); err != errDenied {
		t.Fatalf("uncommitted source reflect = %v", err)
	}
	completed, err := e.retain(t.Context(), async)
	mustComplete(t, completed, err)
	reflected, err := e.reflect(t.Context(), base)
	mustComplete(t, reflected, err)

	_, other := newFake(t)
	retainComplete(t, other, fixtureRetain("default", "reflect-source", "atlas", "REFLECT-FACT", 1))
	wrongVisibility := base
	wrongVisibility.Visibility = "shared"
	if _, err := other.reflect(t.Context(), wrongVisibility); err != errDenied {
		t.Fatalf("reflect with mismatched visibility source = %v", err)
	}
	wrongScope := base
	wrongScope.Scope = scope{"project", "beta"}
	if _, err := other.reflect(t.Context(), wrongScope); err != errDenied {
		t.Fatalf("reflect with mismatched scope source = %v", err)
	}
}

func TestReflectLifecycleReplayAndConflicts(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	retainComplete(t, e, fixtureRetain("default", "reflect-source", "atlas", "REFLECT-FACT", 1))
	base := reflectFixture("atlas")
	base.OperationID = "reflect-create"
	first, err := e.reflect(t.Context(), base)
	mustComplete(t, first, err)
	wantID := "model-" + digest(base.ModelID)
	if first.ModelID != wantID || first.Revision != 1 || first.ProviderOperation == "" || !slices.Contains(first.Verified, "operation_completed") || !slices.Contains(first.Verified, "model_readback") {
		t.Fatalf("first reflect receipt: %+v", first)
	}
	state := loadStateFor(t, e, part)
	model, ok := state.Models[wantID]
	if !ok || model.Scope != base.Scope || model.Visibility != base.Visibility || model.Revision != 1 || model.Digest != digest([]string{base.Name, base.Query}) || model.Generation != state.Generation || !slices.Contains(model.Operations, first.ProviderOperation) {
		t.Fatalf("ledger model: %+v", model)
	}
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	provider, ok := f.banks[bankID].models[wantID]
	f.mu.Unlock()
	if !ok || provider.Name != base.Name || provider.Query != base.Query || !hasTags(provider.Tags, model.tags()) || provider.Refreshed == "" {
		t.Fatalf("provider model: %+v", provider)
	}

	before := smCalls(f)
	replayed, err := e.reflect(t.Context(), base)
	mustComplete(t, replayed, err)
	if replayed.ModelID != first.ModelID || replayed.Revision != first.Revision || replayed.ProviderOperation != first.ProviderOperation {
		t.Fatalf("reflect replay: %+v vs %+v", replayed, first)
	}
	if smCalls(f) != before {
		t.Fatal("reflect replay reached the provider")
	}
	duplicateKey := base
	duplicateKey.OperationID = "reflect-duplicate"
	if _, err := e.reflect(t.Context(), duplicateKey); err != errConflict {
		t.Fatalf("duplicate reflect key = %v", err)
	}

	refresh := base
	refresh.OperationID = "reflect-refresh"
	refresh.Revision, refresh.Expected = 2, 1
	second, err := e.reflect(t.Context(), refresh)
	mustComplete(t, second, err)
	if second.ModelID != wantID || second.Revision != 2 || second.ProviderOperation == first.ProviderOperation || !slices.Contains(second.Verified, "model_readback") {
		t.Fatalf("refresh receipt: %+v", second)
	}
	state = loadStateFor(t, e, part)
	model = state.Models[wantID]
	if model.Revision != 2 || !slices.Contains(model.Operations, first.ProviderOperation) || !slices.Contains(model.Operations, second.ProviderOperation) {
		t.Fatalf("refresh ledger model: %+v", model)
	}

	conflicts := []struct {
		name   string
		mutate func(*reflectRequest)
	}{
		{"stale expected", func(p *reflectRequest) { p.OperationID = "reflect-stale"; p.Revision, p.Expected = 2, 0 }},
		{"name change", func(p *reflectRequest) {
			p.OperationID = "reflect-name"
			p.Revision, p.Expected = 3, 2
			p.Name = "Other"
		}},
		{"query change", func(p *reflectRequest) {
			p.OperationID = "reflect-query"
			p.Revision, p.Expected = 3, 2
			p.Query = "OTHER"
		}},
		{"scope change", func(p *reflectRequest) {
			p.OperationID = "reflect-scope"
			p.Revision, p.Expected = 3, 2
			p.Scope = scope{"project", "beta"}
		}},
		{"visibility change", func(p *reflectRequest) {
			p.OperationID = "reflect-vis"
			p.Revision, p.Expected = 3, 2
			p.Visibility = "shared"
		}},
	}
	for _, tc := range conflicts {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mutate(&p)
			if _, err := e.reflect(t.Context(), p); err != errConflict {
				t.Fatalf("reflect conflict = %v", err)
			}
		})
	}

	refresh3 := base
	refresh3.OperationID = "reflect-refresh-3"
	refresh3.Revision, refresh3.Expected = 3, 2
	third, err := e.reflect(t.Context(), refresh3)
	mustComplete(t, third, err)
	if third.Revision != 3 {
		t.Fatalf("third refresh receipt: %+v", third)
	}
	state = loadStateFor(t, e, part)
	model = state.Models[wantID]
	if model.Revision != 3 || !slices.Contains(model.Operations, first.ProviderOperation) || !slices.Contains(model.Operations, second.ProviderOperation) || !slices.Contains(model.Operations, third.ProviderOperation) {
		t.Fatalf("third refresh ledger model: %+v", model)
	}
	inspected, err := e.inspect(t.Context(), inspectRequest{access: fixtureAccess("default", "atlas"), Kind: "mental_model", ID: wantID, IncludeHistory: true})
	if err != nil || inspected.Model == nil || inspected.Revision != 3 || len(inspected.History) == 0 {
		t.Fatalf("reflect model inspect: %+v %v", inspected, err)
	}
}

func TestReflectDrainFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"provider failure", http.StatusInternalServerError, `{}`},
		{"negative total", http.StatusOK, `{"total":-1}`},
		{"null total", http.StatusOK, `{"total":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := newFake(t)
			retainComplete(t, e, fixtureRetain("default", "drain-source", "atlas", "DRAIN-FACT", 1))
			wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/operations") {
					return jsonHTTPResponse(req, tc.status, []byte(tc.body)), true, nil
				}
				return nil, false, nil
			})
			req := reflectFixture("atlas")
			req.OperationID = "reflect-drain"
			r, err := wrapped.reflect(t.Context(), req)
			if err != nil || r.Status != "pending" || r.RebuildRequired || !slices.Equal(r.Pending, []string{"drain_operations"}) || r.ModelID != "model-"+digest(req.ModelID) || r.Revision != 1 {
				t.Fatalf("drain pending receipt: %+v %v", r, err)
			}
			state := loadStateFor(t, wrapped, fixturePartition("default"))
			if len(state.Models) != 0 || state.Intent == nil || state.Intent.Kind != "reflect" || state.Intent.Submitting || state.Intent.ProviderID != "" {
				t.Fatalf("drain ledger state: %+v", state)
			}
			f.mu.Lock()
			for _, call := range f.calls {
				if strings.HasPrefix(call, "POST ") && strings.HasSuffix(call, "/mental-models") {
					t.Fatalf("drain failure submitted model: %v", f.calls)
				}
			}
			f.mu.Unlock()
		})
	}
}

func TestReflectUnconfirmedSubmissionFencesBank(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http failure", http.StatusInternalServerError, `{}`},
		{"invalid operation id", http.StatusOK, `{"operation_id":"bad id"}`},
		{"empty operation id", http.StatusOK, `{"operation_id":""}`},
		{"missing operation id", http.StatusOK, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := newFake(t)
			retainComplete(t, e, fixtureRetain("default", "model-source", "atlas", "MODEL-FACT", 1))
			wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/mental-models") {
					return jsonHTTPResponse(req, tc.status, []byte(tc.body)), true, nil
				}
				return nil, false, nil
			})
			req := reflectFixture("atlas")
			req.OperationID = "reflect-unconfirmed"
			r, err := wrapped.reflect(t.Context(), req)
			if err != nil || r.Status != "pending" || !r.RebuildRequired || !slices.Equal(r.Pending, []string{"unconfirmed_model_submission"}) || r.ModelID != "model-"+digest(req.ModelID) || r.Revision != 1 {
				t.Fatalf("unconfirmed receipt: %+v %v", r, err)
			}
			state := loadStateFor(t, wrapped, fixturePartition("default"))
			if !state.Rebuild || len(state.Models) != 0 || state.Intent == nil || state.Intent.Kind != "reflect" || !state.Intent.Submitting || state.Intent.ProviderID != "" {
				t.Fatalf("unconfirmed ledger state: %+v", state)
			}
			before := smCalls(f)
			second, err := wrapped.reflect(t.Context(), req)
			if err != nil || second.Status != "pending" || !second.RebuildRequired || !slices.Equal(second.Pending, []string{"bank_rebuild"}) {
				t.Fatalf("post-rebuild reflect: %+v %v", second, err)
			}
			if smCalls(f) != before {
				t.Fatal("rebuild fence reached provider")
			}
			f.mu.Lock()
			for _, call := range f.calls {
				if strings.HasPrefix(call, "POST ") && strings.HasSuffix(call, "/mental-models") {
					t.Fatalf("unconfirmed submission reached provider: %v", f.calls)
				}
			}
			f.mu.Unlock()
		})
	}

	t.Run("resumed intent without provider id", func(t *testing.T) {
		f, e := newFake(t)
		part := fixturePartition("default")
		retainComplete(t, e, fixtureRetain("default", "model-source", "atlas", "MODEL-FACT", 1))
		wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
			if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/mental-models") {
				return jsonHTTPResponse(req, http.StatusInternalServerError, []byte(`{}`)), true, nil
			}
			return nil, false, nil
		})
		req := reflectFixture("atlas")
		req.OperationID = "reflect-resume"
		if _, err := wrapped.reflect(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		b, err := e.bankFor(part)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.state.Rebuild = false
		if err := b.save(); err != nil {
			b.release()
			t.Fatal(err)
		}
		b.release()
		before := smCalls(f)
		resumed, err := e.reflect(t.Context(), req)
		if err != nil || resumed.Status != "pending" || !resumed.RebuildRequired || !slices.Equal(resumed.Pending, []string{"unconfirmed_model_submission"}) {
			t.Fatalf("resumed reflect: %+v %v", resumed, err)
		}
		if smCalls(f) != before {
			t.Fatal("resumed intent without provider ID reached provider")
		}
		if state := loadStateFor(t, e, part); !state.Rebuild || len(state.Models) != 0 {
			t.Fatalf("resumed ledger state: %+v", state)
		}
	})
}

func TestReflectOperationAndReadbackFailures(t *testing.T) {
	t.Run("operation failed", func(t *testing.T) {
		_, e := newFake(t)
		retainComplete(t, e, fixtureRetain("default", "model-source", "atlas", "MODEL-FACT", 1))
		wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
			if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/operations/") {
				id := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
				body := []byte(`{"operation_id":"` + id + `","status":"failed"}`)
				return jsonHTTPResponse(req, http.StatusOK, body), true, nil
			}
			return nil, false, nil
		})
		req := reflectFixture("atlas")
		req.OperationID = "reflect-op-failed"
		r, err := wrapped.reflect(t.Context(), req)
		if err != nil || r.Status != "pending" || r.RebuildRequired || !slices.Equal(r.Pending, []string{"model_operation"}) || r.ModelID != "model-"+digest(req.ModelID) || r.ProviderOperation == "" {
			t.Fatalf("operation failed receipt: %+v %v", r, err)
		}
		state := loadStateFor(t, wrapped, fixturePartition("default"))
		if len(state.Models) != 0 || state.Intent == nil || state.Intent.ProviderID != r.ProviderOperation || state.Rebuild {
			t.Fatalf("operation failed ledger state: %+v", state)
		}
	})

	t.Run("readback mismatch", func(t *testing.T) {
		f, e := newFake(t)
		part := fixturePartition("default")
		retainComplete(t, e, fixtureRetain("default", "model-source", "atlas", "MODEL-FACT", 1))
		req := reflectFixture("atlas")
		req.OperationID = "reflect-readback"
		wantID := "model-" + digest(req.ModelID)
		gate := newRequestGate(t)
		gated := gatedEngine(t, e, func(r *http.Request) bool {
			return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/mental-models/"+wantID)
		}, gate, true)
		type outcome struct {
			receipt receipt
			err     error
		}
		results := make(chan outcome, 1)
		go func() {
			r, err := gated.reflect(t.Context(), req)
			results <- outcome{r, err}
		}()
		select {
		case <-gate.entered:
		case res := <-results:
			t.Fatalf("reflect finished before readback gate: %+v %v", res.receipt, res.err)
		}
		bankID, err := e.bankID(part)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		model := f.banks[bankID].models[wantID]
		model.Query = "tampered"
		f.banks[bankID].models[wantID] = model
		f.mu.Unlock()
		gate.open()
		res := <-results
		if res.err != nil || res.receipt.Status != "pending" || res.receipt.RebuildRequired || !slices.Equal(res.receipt.Pending, []string{"model_readback"}) || res.receipt.ModelID != wantID || res.receipt.Revision != 1 {
			t.Fatalf("readback mismatch receipt: %+v %v", res.receipt, res.err)
		}
		state := loadStateFor(t, gated, part)
		if len(state.Models) != 0 || state.Intent == nil || state.Intent.Kind != "reflect" {
			t.Fatalf("readback mismatch ledger state: %+v", state)
		}
	})
}

func TestRetainOperationConflictAndRevisionBoundaries(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	first := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-1", 1)
	first.OperationID = "retain-a-op1"
	retainComplete(t, e, first)

	before := smCalls(f)
	duplicate := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-1", 1)
	duplicate.OperationID = "retain-a-duplicate"
	dupReceipt, err := e.retain(t.Context(), duplicate)
	mustComplete(t, dupReceipt, err)
	if !slices.Equal(dupReceipt.Verified, []string{"revision_already_applied"}) || dupReceipt.DocumentID != first.Source.documentID() || dupReceipt.Revision != 1 {
		t.Fatalf("duplicate revision receipt: %+v", dupReceipt)
	}
	if smCalls(f) != before {
		t.Fatal("duplicate revision reached the provider")
	}
	state := loadStateFor(t, e, part)
	if _, ok := state.Receipts[duplicate.OperationID]; !ok {
		t.Fatalf("duplicate receipt not persisted: %+v", state.Receipts)
	}

	second := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-2", 2)
	second.OperationID = "retain-a-op2"
	retainComplete(t, e, second)

	conflicts := []struct {
		name string
		req  retainRequest
	}{
		{"older revision", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-OLD", 1)
			p.OperationID = "retain-a-old"
			return p
		}()},
		{"same revision changed content", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-CHANGED", 2)
			p.OperationID = "retain-a-changed"
			return p
		}()},
		{"same revision canonical visibility", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-2", 2)
			p.Visibility = "shared"
			p.OperationID = "retain-a-shared"
			return p
		}()},
		{"same revision categories", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-2", 2)
			p.Categories = []string{"work"}
			p.OperationID = "retain-a-categories"
			return p
		}()},
		{"moved project", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "beta", "RETAIN-A-3", 3)
			p.Scope = scope{"project", "beta"}
			p.OperationID = "retain-a-moved"
			return p
		}()},
		{"moved scope", func() retainRequest {
			p := fixtureRetain("default", "retain-a", "atlas", "RETAIN-A-3", 3)
			p.Scope = scope{"global", "main"}
			p.OperationID = "retain-a-global"
			return p
		}()},
	}
	for _, tc := range conflicts {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.retain(t.Context(), tc.req); err != errConflict {
				t.Fatalf("retain conflict = %v", err)
			}
		})
	}

	purgeSource := fixtureRetain("default", "retain-purge", "atlas", "PURGE-ME", 1)
	purgeSource.OperationID = "retain-purge-op"
	retainComplete(t, e, purgeSource)
	purged, err := e.purge(t.Context(), purgeRequest{partition: part, PurgeID: "purge-retain", Source: purgeSource.Source, Scope: purgeSource.Scope, Visibility: purgeSource.Visibility})
	mustComplete(t, purged, err)
	afterPurge := fixtureRetain("default", "retain-purge", "atlas", "PURGE-ME-AGAIN", 2)
	afterPurge.OperationID = "retain-purge-op-2"
	if _, err := e.retain(t.Context(), afterPurge); err != errConflict {
		t.Fatalf("retain after purge = %v", err)
	}

	async := fixtureRetain("default", "retain-async", "atlas", "ASYNC-ONE", 1)
	async.OperationID, async.Async = "retain-async-op", true
	if submitted, err := e.retain(t.Context(), async); err != nil || submitted.Status != "submitted" {
		t.Fatalf("async retain submit: %+v %v", submitted, err)
	}
	overlap := fixtureRetain("default", "retain-async", "atlas", "ASYNC-TWO", 2)
	overlap.OperationID = "retain-async-overlap"
	if _, err := e.retain(t.Context(), overlap); err != errBusy {
		t.Fatalf("overlapping async retain = %v", err)
	}
	polled, err := e.retain(t.Context(), async)
	mustComplete(t, polled, err)
	if polled.Revision != 1 || !slices.Contains(polled.Verified, "document_readback") {
		t.Fatalf("async poll receipt: %+v", polled)
	}
}

func TestRetainEnsureCreatedProviderErrorsKeepPending(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"provider failure", http.StatusInternalServerError, `{}`},
		{"wrong bank id", http.StatusOK, `{"bank_id":"other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := newFake(t)
			part := fixturePartition("default")
			bankID, err := e.bankID(part)
			if err != nil {
				t.Fatal(err)
			}
			wrapped := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
				if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/banks/"+bankID) {
					return jsonHTTPResponse(req, tc.status, []byte(tc.body)), true, nil
				}
				return nil, false, nil
			})
			req := fixtureRetain("default", "ensure-fail", "atlas", "ENSURE", 1)
			r, err := wrapped.retain(t.Context(), req)
			if err != nil || r.Status != "pending" || !slices.Equal(r.Pending, []string{"bank_create"}) || r.RebuildRequired {
				t.Fatalf("ensure failure receipt: %+v %v", r, err)
			}
			state := loadStateFor(t, wrapped, part)
			if state.Created || !state.Creating || state.Intent == nil || state.Rebuild {
				t.Fatalf("ensure failure state: %+v", state)
			}
			f.mu.Lock()
			for _, call := range f.calls {
				if strings.HasPrefix(call, "POST ") && strings.Contains(call, "/memories") {
					t.Fatalf("failed ensure created memories: %v", f.calls)
				}
			}
			f.mu.Unlock()
			// Retrying the same operation after the transient failure resumes the intent.
			wrapped2 := learningTransport(t, e, func(req *http.Request) (*http.Response, bool, error) {
				return nil, false, nil
			})
			r2, err := wrapped2.retain(t.Context(), req)
			mustComplete(t, r2, err)
			state = loadStateFor(t, wrapped2, part)
			if !state.Created || state.Creating || state.Intent != nil {
				t.Fatalf("recovered ensure state: %+v", state)
			}
		})
	}
}

func TestEnsureCreatedRejectsOrphanBank(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.banks[bankID] = &fakeBank{docs: map[string]providerDocument{}, units: map[string]providerMemory{}, models: map[string]providerModel{}, operations: map[string]string{}, histories: map[string]bool{}}
	f.mu.Unlock()
	req := fixtureRetain("default", "orphan-check", "atlas", "ORPHAN", 1)
	r, err := e.retain(t.Context(), req)
	if err != nil || r.Status != "pending" || !r.RebuildRequired || !slices.Equal(r.Pending, []string{"bank_create"}) {
		t.Fatalf("orphan retain: %+v %v", r, err)
	}
	if state := loadStateFor(t, e, part); !state.Rebuild || state.Created {
		t.Fatalf("orphan state: %+v", state)
	}
	if !errors.Is(context.Canceled, context.Canceled) {
		t.Fatal("unreachable")
	}
}
