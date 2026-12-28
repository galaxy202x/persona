package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestScopeSpaceGrantBoundaries(t *testing.T) {
	valid := []struct {
		grant, space, want string
	}{
		{"owner", "", "main"},
		{"owner", "main", "main"},
		{"worker", "", "main"},
		{"worker", "main", "main"},
		{"space:red", "", "red"},
		{"space:red", "red", "red"},
		{"space:" + strings.Repeat("a", 64), "", strings.Repeat("a", 64)},
		{"guest:red", "", "guest-red"},
		{"guest:red", "main", "guest-red"},
		{"guest:red", "guest-red", "guest-red"},
		{"guest:" + strings.Repeat("b", 58), "", "guest-" + strings.Repeat("b", 58)},
	}
	for _, tc := range valid {
		got, err := scopeSpace(tc.grant, tc.space)
		if err != nil || got != tc.want {
			t.Fatalf("scopeSpace(%q, %q) = %q, %v; want %q", tc.grant, tc.space, got, err, tc.want)
		}
	}
	denied := [][2]string{
		{"owner", "red"},
		{"worker", "red"},
		{"owner", "guest-red"},
		{"space:main", ""},
		{"space:guest-red", ""},
		{"space:red", "blue"},
		{"space:" + strings.Repeat("a", 65), ""},
		{"space:red:blue", ""},
		{"space:", ""},
		{"space:BAD", ""},
		{"guest:", ""},
		{"guest:red", "guest-blue"},
		{"guest:" + strings.Repeat("b", 59), ""},
		{"guest:bad space", ""},
		{"unknown", ""},
		{"", ""},
		{"owner:extra", ""},
		{"space:red\n", ""},
	}
	for _, pair := range denied {
		if got, err := scopeSpace(pair[0], pair[1]); err != errDenied || got != "" {
			t.Fatalf("scopeSpace(%q, %q) = %q, %v; want denied", pair[0], pair[1], got, err)
		}
	}
}

func TestAccessValidationBoundsAndPermits(t *testing.T) {
	validAccess := access{
		Scopes:     []scope{{Kind: "global", ID: "main"}, {Kind: "project", ID: "atlas"}},
		Visibility: []string{"shared", "private"},
	}
	if err := validAccess.validate(); err != nil {
		t.Fatal(err)
	}
	tooManyScopes := make([]scope, 33)
	for i := range tooManyScopes {
		tooManyScopes[i] = scope{Kind: "project", ID: "p"}
	}
	invalidAccesses := []access{
		{Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "global", ID: "main"}}},
		{Scopes: tooManyScopes, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "global", ID: "main"}}, Visibility: []string{"shared", "private", "shared", "private"}},
		{Scopes: []scope{{Kind: "space", ID: "red"}}, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "project", ID: "atlas\n"}}, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "project", ID: ""}}, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "project", ID: strings.Repeat("p", 129)}}, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "project", ID: " padded"}}, Visibility: []string{"shared"}},
		{Scopes: []scope{{Kind: "global", ID: "main"}}, Visibility: []string{"secret"}},
	}
	for i, a := range invalidAccesses {
		if err := a.validate(); err != errDenied {
			t.Fatalf("invalid access %d accepted: %+v", i, a)
		}
	}
	exact := access{
		Scopes:     []scope{{Kind: "global", ID: "main"}},
		Visibility: []string{"shared_with_workers"},
	}
	if !exact.permits(scope{"global", "main"}, "shared_with_workers") {
		t.Fatal("exact legacy grant rejected")
	}
	if exact.permits(scope{"global", "main"}, "shared") {
		t.Fatal("legacy-only grant widened to canonical visibility")
	}
	if exact.permits(scope{"project", "atlas"}, "shared_with_workers") {
		t.Fatal("missing scope accepted")
	}
	canonical := access{
		Scopes:     []scope{{Kind: "global", ID: "main"}},
		Visibility: []string{"shared", "private"},
	}
	for _, visibility := range []string{"shared", "shared_with_workers", "private", "assistant_only", "owner_only"} {
		if !canonical.permits(scope{"global", "main"}, visibility) {
			t.Fatalf("canonical grant rejected %q", visibility)
		}
	}
	topics := access{
		Scopes:     []scope{{Kind: "global", ID: "main"}},
		Visibility: []string{"shared"},
		allTopics:  true,
	}
	if !topics.permits(scope{"project", "atlas"}, "shared") || !topics.permits(scope{"direction", "atlas"}, "shared") {
		t.Fatal("allTopics must permit project and direction scopes")
	}
	for _, kind := range []string{"global", "task", "personal"} {
		if topics.permits(scope{kind, "other"}, "shared") {
			t.Fatalf("allTopics widened kind %q", kind)
		}
	}
	if (access{Scopes: []scope{{Kind: "global", ID: "main"}}, Visibility: []string{"shared"}}).permits(scope{"project", "atlas"}, "shared") {
		t.Fatal("disabled allTopics widened scope")
	}
}

func TestAccessAllowsDocumentMatrix(t *testing.T) {
	base := access{
		partition:  fixturePartition("default"),
		Scopes:     []scope{{Kind: "global", ID: "main"}, {Kind: "project", ID: "atlas"}},
		Visibility: []string{"shared_with_workers"},
	}
	doc := func(scope scope, visibility string, mutate func(*documentRecord)) documentRecord {
		d := documentRecord{Source: sourceRef{ID: "s", Revision: 1}, Scope: scope, Visibility: visibility}
		if mutate != nil {
			mutate(&d)
		}
		return d
	}
	if !base.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", nil)) {
		t.Fatal("authorized project document rejected")
	}
	if !base.allowsDocument(doc(scope{"global", "main"}, "shared_with_workers", nil)) {
		t.Fatal("authorized global document rejected")
	}
	if base.allowsDocument(doc(scope{"project", "beta"}, "shared_with_workers", nil)) {
		t.Fatal("ungranted project scope accepted")
	}
	if base.allowsDocument(doc(scope{"project", "atlas"}, "assistant_only", nil)) {
		t.Fatal("private visibility accepted by worker grant")
	}
	for _, mutate := range []func(*documentRecord){
		func(d *documentRecord) { d.Uncommitted = true },
		func(d *documentRecord) { d.Purged = true },
		func(d *documentRecord) { d.Superseded = true },
	} {
		if base.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", mutate)) {
			t.Fatal("uncommitted, purged or superseded document accepted")
		}
	}
	legacyTopic := doc(scope{"global", "main"}, "shared_with_workers", func(d *documentRecord) { d.Topic = "atlas" })
	if !base.allowsDocument(legacyTopic) {
		t.Fatal("legacy topic bound to granted project rejected")
	}
	separate := base
	separate.separate = true
	separate.projects = []string{"atlas"}
	if !separate.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", nil)) {
		t.Fatal("separate project read rejected matching record")
	}
	if separate.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", func(d *documentRecord) { d.Categories = []string{"health"} })) {
		t.Fatal("shared-only separate read accepted categorized record")
	}
	globalOnly := base
	globalOnly.globalOnly = true
	if globalOnly.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", nil)) {
		t.Fatal("global-only read accepted project record")
	}
	if !globalOnly.allowsDocument(doc(scope{"global", "main"}, "shared_with_workers", nil)) {
		t.Fatal("global-only read rejected global record")
	}
	topicBound := separate
	topicBound.topic = "atlas"
	if !topicBound.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", func(d *documentRecord) { d.Topic = "atlas" })) {
		t.Fatal("topic-bound read rejected same topic")
	}
	if topicBound.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", func(d *documentRecord) { d.Topic = "other" })) {
		t.Fatal("topic-bound read accepted other topic")
	}
	if topicBound.allowsDocument(doc(scope{"global", "main"}, "shared_with_workers", nil)) {
		t.Fatal("topic-bound separate read accepted topic-less record")
	}
	legacy := base
	legacy.topic = "atlas"
	if !legacy.allowsDocument(doc(scope{"project", "atlas"}, "shared_with_workers", func(d *documentRecord) { d.Topic = "atlas" })) {
		t.Fatal("legacy topic read rejected matching project")
	}
	wider := base
	wider.Scopes = append(slices.Clone(wider.Scopes), scope{Kind: "project", ID: "beta"})
	wider.topic = "atlas"
	if wider.allowsDocument(doc(scope{"project", "beta"}, "shared_with_workers", func(d *documentRecord) { d.Topic = "atlas" })) {
		t.Fatal("legacy topic overload matched a different project")
	}
	shareFallback := access{
		partition:  fixturePartition("default"),
		topic:      "atlas",
		Scopes:     []scope{{Kind: "global", ID: "main"}},
		Visibility: []string{"shared_with_workers"},
	}
	if !shareFallback.allowsDocument(doc(scope{"global", "main"}, "shared_with_workers", nil)) {
		t.Fatal("shared-only topic read dropped topic-less global share")
	}
	if !shareFallback.sharedOnly() || (access{Visibility: []string{"shared", "private"}}).sharedOnly() {
		t.Fatal("sharedOnly classification wrong")
	}
}

func TestDocumentCoordinateLegacySemantics(t *testing.T) {
	canonical := documentRecord{Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"global", "main"}, Visibility: "shared", Topic: "atlas"}
	if canonical.projectID() != "" || canonical.knowledgeTopic() != "atlas" {
		t.Fatalf("canonical record coordinates: project=%q topic=%q", canonical.projectID(), canonical.knowledgeTopic())
	}
	legacyTopic := documentRecord{Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"global", "main"}, Visibility: "shared_with_workers", Topic: "atlas"}
	if legacyTopic.projectID() != "atlas" || legacyTopic.knowledgeTopic() != "atlas" {
		t.Fatalf("legacy topic overload: project=%q topic=%q", legacyTopic.projectID(), legacyTopic.knowledgeTopic())
	}
	explicit := documentRecord{Project: "beta", Topic: "atlas", Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"global", "main"}, Visibility: "shared"}
	if explicit.projectID() != "beta" || explicit.knowledgeTopic() != "atlas" {
		t.Fatalf("explicit coordinates: project=%q topic=%q", explicit.projectID(), explicit.knowledgeTopic())
	}
	projectScope := documentRecord{Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers"}
	if projectScope.projectID() != "atlas" || projectScope.knowledgeTopic() != "atlas" {
		t.Fatalf("project scope coordinates: project=%q topic=%q", projectScope.projectID(), projectScope.knowledgeTopic())
	}
	directionScope := documentRecord{Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"direction", "atlas"}, Visibility: "shared_with_workers"}
	if directionScope.knowledgeTopic() != "atlas" {
		t.Fatalf("direction scope topic = %q", directionScope.knowledgeTopic())
	}
	for source, want := range map[string]string{
		"project:atlas":                "atlas",
		"topic:atlas":                  "atlas",
		"entity:projects:atlas":        "atlas",
		"entity:topics:atlas":          "atlas",
		"entity:project:atlas":         "atlas",
		"entity:topic:atlas":           "atlas",
		"kb-backfill:projects:atlas:1": "atlas",
		"kb-backfill:topics:atlas:1":   "atlas",
		"legacy-md:atlas":              "",
		"plain":                        "",
	} {
		d := documentRecord{Source: sourceRef{ID: source, Revision: 1}, Scope: scope{"global", "main"}, Visibility: "shared_with_workers"}
		if got := d.knowledgeTopic(); got != want {
			t.Fatalf("source %q knowledgeTopic = %q, want %q", source, got, want)
		}
	}
	for source, want := range map[string]string{
		"project:atlas":                "atlas",
		"entity:projects:atlas":        "atlas",
		"entity:project:atlas":         "atlas",
		"kb-backfill:projects:atlas:1": "atlas",
		"entity:topics:atlas":          "",
		"plain":                        "",
	} {
		if got := projectSource(sourceRef{ID: source, Revision: 1}); got != want {
			t.Fatalf("source %q projectSource = %q, want %q", source, got, want)
		}
	}
	for raw, want := range map[string]string{
		"legacy-md:note":               "external:note",
		"kb-backfill:topics:atlas:seg": "entity:topics:atlas",
		"kb-backfill:projects:atlas":   "entity:projects:atlas",
		"kb-backfill:broken":           "",
		"project:atlas":                "project:atlas",
		"":                             "",
	} {
		if got := portableSource(raw); got != want {
			t.Fatalf("portableSource(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRetainRPCDeniesMalformedAndCrossScopeWrites(t *testing.T) {
	f, e := newFake(t)
	rawRetain := func(mutate func(map[string]any)) json.RawMessage {
		t.Helper()
		p := rpcParams(fixtureGlobalRetain("scope-source", "scope text", "shared_with_workers"))
		if mutate != nil {
			mutate(p)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	deniedCases := []struct {
		name string
		raw  json.RawMessage
	}{
		{"malformed json", json.RawMessage(`{"operation_id":`)},
		{"space conflict", rawRetain(func(p map[string]any) { p["space"], p["space_id"] = "red", "blue" })},
		{"object scope bad space", rawRetain(func(p map[string]any) {
			p["space_id"] = "BAD SPACE"
			p["scope"] = map[string]string{"kind": "global", "id": "main"}
		})},
		{"string scope dataset mismatch", rawRetain(func(p map[string]any) {
			p["dataset_id"], p["scope"] = "other", "owner"
		})},
		{"worker private write", rawRetain(func(p map[string]any) {
			p["scope"], p["visibility"] = "worker", "assistant_only"
		})},
		{"owner foreign space", rawRetain(func(p map[string]any) {
			p["scope"], p["space_id"] = "owner", "red"
		})},
		{"source project conflict", rawRetain(func(p map[string]any) {
			p["source"].(map[string]any)["source_id"] = "project:atlas"
			p["project"] = "beta"
		})},
		{"source project invalid coordinate", rawRetain(func(p map[string]any) {
			p["source"].(map[string]any)["source_id"] = "project:" + strings.Repeat("p", 129)
		})},
		{"project scope mismatch", rawRetain(func(p map[string]any) {
			p["project"] = "beta"
			p["scope"] = map[string]string{"kind": "project", "id": "atlas"}
		})},
		{"source project scope mismatch", rawRetain(func(p map[string]any) {
			p["source"].(map[string]any)["source_id"] = "project:atlas"
			p["scope"] = map[string]string{"kind": "project", "id": "beta"}
		})},
	}
	for _, tc := range deniedCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.retainRPC(t.Context(), tc.raw); err == nil {
				t.Fatal("denied retain succeeded")
			} else {
				assertErrorCode(t, err, "forbidden")
			}
		})
	}
	if len(f.calls) != 0 {
		t.Fatalf("denied retains reached provider: %v", f.calls)
	}
	accepted := []struct {
		name   string
		mutate func(map[string]any)
		space  string
	}{
		{"worker shared", func(p map[string]any) {
			p["scope"], p["space"], p["space_id"], p["visibility"] = "worker", "", "main", "shared_with_workers"
		}, "main"},
		{"owner private", func(p map[string]any) {
			p["scope"], p["space"], p["space_id"], p["visibility"] = "owner", "", "main", "assistant_only"
		}, "main"},
		{"space grant", func(p map[string]any) {
			p["scope"], p["space"], p["space_id"], p["visibility"] = "space:red", "red", "", "shared_with_workers"
		}, "red"},
	}
	for i, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			p := rpcParams(fixtureGlobalRetain("scope-ok-"+tc.name, "scope text", "shared_with_workers"))
			p["operation_id"] = "scope-ok-" + string(rune('a'+i))
			tc.mutate(p)
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			result, err := e.retainRPC(t.Context(), raw)
			if err != nil {
				t.Fatal(err)
			}
			r, ok := result.(receipt)
			if !ok || r.Status != "complete" {
				t.Fatalf("accepted retain receipt: %#v", result)
			}
		})
	}
}

func TestPurgeCrossScopeAndRevisionIsolation(t *testing.T) {
	f, e := newFake(t)
	docA := fixtureRetain("default", "source-a", "atlas", "PURGE-A", 2)
	docB := fixtureRetain("default", "source-b", "beta", "PURGE-B", 1)
	docC := fixtureRetain("default", "source-c", "atlas", "PURGE-C", 1)
	receiptA := retainComplete(t, e, docA)
	retainComplete(t, e, docB)
	retainComplete(t, e, docC)

	wrongScope := purgeRequest{partition: docA.partition, PurgeID: "purge-wrong-scope", Source: docA.Source, Scope: scope{"project", "beta"}, Visibility: docA.Visibility}
	if _, err := e.purge(t.Context(), wrongScope); err != errConflict {
		t.Fatalf("wrong scope purge: %v", err)
	}
	wrongVisibility := wrongScope
	wrongVisibility.Scope, wrongVisibility.PurgeID, wrongVisibility.Visibility = docA.Scope, "purge-wrong-visibility", "assistant_only"
	if _, err := e.purge(t.Context(), wrongVisibility); err != errConflict {
		t.Fatalf("wrong visibility purge: %v", err)
	}
	stale := wrongScope
	stale.Scope, stale.Visibility, stale.PurgeID, stale.Source.Revision = docA.Scope, docA.Visibility, "purge-stale", 1
	if _, err := e.purge(t.Context(), stale); err != errConflict {
		t.Fatalf("stale revision purge: %v", err)
	}
	page, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "PURGE"))
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("failed purges removed records: %+v %v", page, err)
	}

	req := purgeRequest{partition: docA.partition, PurgeID: "purge-a", Source: docA.Source, Scope: docA.Scope, Visibility: docA.Visibility}
	result, err := e.purge(t.Context(), req)
	mustComplete(t, result, err)
	if result.DocumentID != receiptA.DocumentID || result.Revision != docA.Source.Revision {
		t.Fatalf("purge receipt: %+v", result)
	}
	page, err = e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "PURGE"))
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Text != "PURGE-C" {
		t.Fatalf("purge leaked or over-deleted: %+v %v", page, err)
	}
	betaPage, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"beta"}, "PURGE"))
	if err != nil || len(betaPage.Entries) != 1 || betaPage.Entries[0].Text != "PURGE-B" {
		t.Fatalf("cross-scope purge affected beta: %+v %v", betaPage, err)
	}
	b, err := e.bankFor(docA.partition)
	if err != nil {
		t.Fatal(err)
	}
	bank, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	tombstone := bank.Documents[receiptA.DocumentID]
	if !tombstone.Purged || tombstone.ContentHash != "" || tombstone.Digest != "" || tombstone.Source.Revision != docA.Source.Revision || tombstone.Scope != docA.Scope || tombstone.Visibility != docA.Visibility {
		t.Fatalf("tombstone retained payload or lost coordinates: %+v", tombstone)
	}

	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()
	replay := req
	replay.Source.Revision = 99
	replayed, err := e.purge(t.Context(), replay)
	mustComplete(t, replayed, err)
	f.mu.Lock()
	callsAfter := len(f.calls)
	f.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatal("purge replay reached the provider")
	}
	if replayed.DocumentID != result.DocumentID || replayed.Revision != result.Revision {
		t.Fatalf("purge replay changed receipt: %+v vs %+v", replayed, result)
	}

	otherBank := fixtureRetain("other", "source-a", "atlas", "PURGE-OTHER-BANK", 1)
	otherReceipt := retainComplete(t, e, otherBank)
	if otherReceipt.BankID == receiptA.BankID {
		t.Fatal("different datasets shared a bank")
	}
	otherRecall := recallFixture(t, e, fixtureAccess("other", "atlas"))
	if len(otherRecall.Candidates) != 1 || otherRecall.Candidates[0].Text != "PURGE-OTHER-BANK" {
		t.Fatalf("other dataset affected: %+v", otherRecall)
	}
}

func TestPurgeUnknownLineageAndAbsentBankFailClosed(t *testing.T) {
	_, e := newFake(t)
	unknown := purgeRequest{partition: fixturePartition("default"), PurgeID: "purge-unknown", Source: sourceRef{ID: "never-written", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers"}
	result, err := e.purge(t.Context(), unknown)
	if err != nil || result.Status != "pending" || !result.RebuildRequired || !slices.Contains(result.Pending, "unknown_source_lineage") {
		t.Fatalf("unknown lineage purge: %+v %v", result, err)
	}
	ub, err := e.bankFor(unknown.partition)
	if err != nil {
		t.Fatal(err)
	}
	state, err := ub.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if !state.Rebuild || state.Intent == nil || state.Intent.Kind != "purge" {
		t.Fatalf("unknown lineage did not fence bank: %+v", state)
	}
	recall, err := e.recall(t.Context(), recallRequest{access: fixtureAccess("default", "atlas"), Query: "gate", Limit: 10})
	if err != nil || recall.Degraded != "bank_pending" || len(recall.Candidates) != 0 {
		t.Fatalf("fenced recall: %+v %v", recall, err)
	}
	if _, err := e.answerEntries(t.Context(), entriesV2Params("", []string{"atlas"}, "gate")); err == nil {
		t.Fatal("fenced entries read succeeded")
	}

	for _, tc := range []struct {
		name     string
		create   bool
		creating bool
		want     string
	}{
		{name: "absent bank", create: false, want: "bank_absent"},
		{name: "present bank without ledger creation", create: true, creating: false, want: "unknown_source_lineage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f2, e2 := newFake(t)
			part := fixturePartition("crafted")
			bankID, err := e2.bankID(part)
			if err != nil {
				t.Fatal(err)
			}
			if tc.create {
				f2.mu.Lock()
				f2.banks[bankID] = &fakeBank{docs: map[string]providerDocument{}, units: map[string]providerMemory{}, models: map[string]providerModel{}, operations: map[string]string{}, histories: map[string]bool{}}
				f2.mu.Unlock()
			}
			src := sourceRef{ID: "crafted-source", Revision: 1}
			doc := documentRecord{Source: src, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers"}
			b, err := e2.bankFor(part)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
			b.state.Documents[src.documentID()] = doc
			b.state.Creating = tc.creating
			if err := b.save(); err != nil {
				b.release()
				t.Fatal(err)
			}
			b.release()
			req := purgeRequest{partition: part, PurgeID: "purge-crafted", Source: src, Scope: doc.Scope, Visibility: doc.Visibility}
			got, err := e2.purge(t.Context(), req)
			if tc.want == "bank_absent" {
				mustComplete(t, got, err)
				if !slices.Contains(got.Verified, "bank_absent") {
					t.Fatalf("absent bank verification: %+v", got)
				}
				pb, err := e2.bankFor(part)
				if err != nil {
					t.Fatal(err)
				}
				loaded, err := pb.loadState()
				if err != nil {
					t.Fatal(err)
				}
				if !loaded.Documents[src.documentID()].Purged {
					t.Fatal("absent bank purge left no tombstone")
				}
				return
			}
			if err != nil || got.Status != "pending" || !got.RebuildRequired || !slices.Contains(got.Pending, tc.want) {
				t.Fatalf("crafted bank purge: %+v %v", got, err)
			}
		})
	}

	invalidRequests := []purgeRequest{
		{partition: fixturePartition("default"), PurgeID: "x", Source: sourceRef{ID: "s", Revision: 0}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers"},
		{partition: fixturePartition("default"), PurgeID: "x", Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"space", "atlas"}, Visibility: "shared_with_workers"},
		{partition: fixturePartition("default"), PurgeID: "x", Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "secret"},
		{partition: fixturePartition("default"), PurgeID: "", Source: sourceRef{ID: "s", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers"},
	}
	for i, req := range invalidRequests {
		if _, err := e.purge(t.Context(), req); err == nil {
			t.Fatalf("invalid purge %d accepted", i)
		} else {
			assertErrorCode(t, err, "invalid")
		}
	}
}

func TestListAllPaginationGuards(t *testing.T) {
	cases := []struct {
		name     string
		pages    map[string]string
		want     int
		conflict bool
		failed   bool
	}{
		{
			name: "two pages",
			pages: map[string]string{
				"0": `{"items":[{"id":"a"},{"id":"b"}],"total":3,"offset":0}`,
				"2": `{"items":[{"id":"c"}],"total":3,"offset":2}`,
			},
			want: 3,
		},
		{name: "missing total", pages: map[string]string{"0": `{"items":[],"offset":0}`}, conflict: true},
		{name: "offset mismatch", pages: map[string]string{"0": `{"items":[],"total":0,"offset":1}`}, conflict: true},
		{name: "total above cap", pages: map[string]string{"0": `{"items":[],"total":100001,"offset":0}`}, conflict: true},
		{name: "page exceeds total", pages: map[string]string{"0": `{"items":[{"id":"a"},{"id":"b"}],"total":1,"offset":0}`}, conflict: true},
		{name: "empty page before total", pages: map[string]string{"0": `{"items":[],"total":2,"offset":0}`}, conflict: true},
		{name: "total drift", pages: map[string]string{
			"0": `{"items":[{"id":"a"}],"total":2,"offset":0}`,
			"1": `{"items":[{"id":"b"}],"total":3,"offset":1}`,
		}, conflict: true},
		{name: "provider failure", pages: map[string]string{"0": ``}, failed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.failed {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				body, ok := tc.pages[r.URL.Query().Get("offset")]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(body))
			}, 5)
			b := &bank{id: "b", path: "/v1/default/banks/b", client: client}
			items, err := listAll[providerMemory](t.Context(), b, "/memories/list", nil)
			if tc.failed {
				var failure *httpFailure
				if !errors.As(err, &failure) || failure.status != http.StatusBadGateway {
					t.Fatalf("provider failure = %v", err)
				}
				return
			}
			if tc.conflict {
				if err != errConflict || items != nil {
					t.Fatalf("pagination guard: items=%v err=%v", items, err)
				}
				return
			}
			if err != nil || len(items) != tc.want {
				t.Fatalf("items=%v err=%v, want %d", items, err, tc.want)
			}
		})
	}
}

func TestPlanPurgeLineageFailures(t *testing.T) {
	f, e := newFake(t)
	part := fixturePartition("default")
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	doc := documentRecord{Source: sourceRef{ID: "plan-source", Revision: 1}, Scope: scope{"project", "atlas"}, Visibility: "shared_with_workers", Operations: []string{"op-doc"}}
	docID := doc.Source.documentID()
	seed := func(units map[string]providerMemory, models map[string]providerModel, localModels map[string]modelRecord) *bank {
		t.Helper()
		f.mu.Lock()
		f.banks[bankID] = &fakeBank{docs: map[string]providerDocument{docID: {ID: docID, BankID: bankID}}, units: units, models: models, operations: map[string]string{}, histories: map[string]bool{}}
		f.mu.Unlock()
		return &bank{
			id: bankID, path: "/v1/default/banks/" + bankID, client: e.client,
			state: bankState{Documents: map[string]documentRecord{docID: doc}, Models: localModels, Receipts: map[string]savedReceipt{}},
		}
	}

	t.Run("invalid memory id", func(t *testing.T) {
		b := seed(map[string]providerMemory{
			"bad id": {ID: "bad id", Type: "world", DocumentID: docID, State: "valid", Tags: []string{managedTag}},
		}, map[string]providerModel{}, map[string]modelRecord{})
		if _, err := b.planPurge(t.Context(), doc); err != errConflict {
			t.Fatalf("invalid memory id: %v", err)
		}
	})
	t.Run("unknown observation parent", func(t *testing.T) {
		obs := providerMemory{ID: "obs-1", Type: "observation", DocumentID: docID, State: "valid", Tags: []string{managedTag}, SourceFacts: []string{"missing-fact"}}
		b := seed(map[string]providerMemory{"obs-1": obs}, map[string]providerModel{}, map[string]modelRecord{})
		if _, err := b.planPurge(t.Context(), doc); err != errConflict || !b.state.Rebuild {
			t.Fatalf("unknown parent: err=%v rebuild=%v", err, b.state.Rebuild)
		}
	})
	t.Run("changed model boundary", func(t *testing.T) {
		model := modelRecord{ID: "model-1", Scope: doc.Scope, Visibility: doc.Visibility}
		local := map[string]modelRecord{"model-1": model}
		b := seed(map[string]providerMemory{}, map[string]providerModel{
			"model-1": {ID: "model-1", BankID: bankID, Tags: []string{managedTag}},
		}, local)
		if _, err := b.planPurge(t.Context(), doc); err != errConflict || !b.state.Rebuild {
			t.Fatalf("changed model boundary: err=%v rebuild=%v", err, b.state.Rebuild)
		}
	})
	t.Run("selected models and operations", func(t *testing.T) {
		matching := modelRecord{ID: "model-match", Scope: doc.Scope, Visibility: doc.Visibility, Operations: []string{"op-model", "op-doc"}}
		otherScope := modelRecord{ID: "model-other-scope", Scope: scope{"project", "beta"}, Visibility: doc.Visibility, Operations: []string{"op-other"}}
		otherVisibility := modelRecord{ID: "model-other-vis", Scope: doc.Scope, Visibility: "assistant_only", Operations: []string{"op-other-vis"}}
		units := map[string]providerMemory{
			"fact-1": {ID: "fact-1", Type: "world", DocumentID: docID, Tags: doc.tags(), State: "valid"},
			"obs-1":  {ID: "obs-1", Type: "observation", DocumentID: docID, Tags: doc.tags(), SourceFacts: []string{"fact-1"}, State: "valid"},
		}
		models := map[string]providerModel{
			"model-match":       {ID: "model-match", BankID: bankID, Tags: matching.tags()},
			"model-other-scope": {ID: "model-other-scope", BankID: bankID, Tags: otherScope.tags()},
			"model-other-vis":   {ID: "model-other-vis", BankID: bankID, Tags: otherVisibility.tags()},
			"unmanaged":         {ID: "unmanaged", BankID: bankID},
		}
		b := seed(units, models, map[string]modelRecord{
			"model-match": matching, "model-other-scope": otherScope, "model-other-vis": otherVisibility,
		})
		plan, err := b.planPurge(t.Context(), doc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(plan.Models, []string{"model-match"}) {
			t.Fatalf("plan models = %v", plan.Models)
		}
		if !slices.Equal(plan.Operations, []string{"op-doc", "op-model"}) {
			t.Fatalf("plan operations = %v", plan.Operations)
		}
		if !slices.Equal(plan.Units, []string{"fact-1"}) || !slices.Equal(plan.Observations, []string{"obs-1"}) {
			t.Fatalf("plan lineage = units %v observations %v", plan.Units, plan.Observations)
		}
	})
}

func TestEraseOperationAbsenceChecks(t *testing.T) {
	var calls int
	present := false
	client := probeClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasSuffix(r.URL.Path, "/delete") {
			_, _ = w.Write([]byte(`{"success":true}`))
			return
		}
		if present {
			_, _ = w.Write([]byte(`{"operation_id":"op-1","status":"completed"}`))
			return
		}
		_, _ = w.Write([]byte(`{"operation_id":"op-1","status":"not_found"}`))
	}, 5)
	b := &bank{id: "b", path: "/v1/default/banks/b", client: client}
	if b.eraseOperation(t.Context(), "bad id") {
		t.Fatal("invalid operation id accepted")
	}
	if calls != 0 {
		t.Fatalf("invalid operation id reached provider: %d", calls)
	}
	if !b.eraseOperation(t.Context(), "op-1") {
		t.Fatal("erased operation not verified absent")
	}
	present = true
	if b.eraseOperation(t.Context(), "op-1") {
		t.Fatal("operation still present reported erased")
	}
}
