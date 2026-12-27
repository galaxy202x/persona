package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const testToken = "graft_test_token_0123456789"

type fakeGraft struct {
	srv       *httptest.Server
	readOnly  bool
	comments  int
	lastAuth  string
	lastAgent string
}

func samplePR() pullRequest {
	return pullRequest{
		Number:       28348,
		CanonicalURL: "https://github.com/nwverse/persona/pull/28348",
		Title:        "fix(release): restore Hub changelog after GitHub upgrades",
		State:        "open",
		HeadSHA:      "da43225cda0f8d7493f8e25007be525dedc3438d",
		HeadRef:      "fix/hub-release-whats-new-commits",
		BaseRef:      "main",
		BaseSHA:      "10ea288e1f710f71a2443e6a73a206fffcacfceb",
		Mergeable:    "clean",
		CIState:      "unknown",
		PolicyHash:   "b756b9e2f764770a",
		DeliveryGate: &deliveryGate{Kind: "ready"},
		MergeProof: &mergeProof{
			BaseOID:      "10ea288e1f710f71a2443e6a73a206fffcacfceb",
			HeadOID:      "da43225cda0f8d7493f8e25007be525dedc3438d",
			MergeTreeOID: "ceaf469863ff10745979911844df22a426498e33",
			PolicyHash:   "b756b9e2f764770a",
		},
		Author:       "alice",
		BlastModules: []string{"server/internal/hub", "scripts/release"},
		HotspotHits:  []string{"scripts/ci/test_release_pr_workflow.py"},
	}
}

func newFakeGraft(t *testing.T) *fakeGraft {
	t.Helper()
	f := &fakeGraft{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lastAuth = r.Header.Get("Authorization")
		f.lastAgent = r.Header.Get("User-Agent")
		if f.lastAuth != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"authentication required"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":        "28348",
					"canonical_url": "https://github.com/nwverse/persona/pull/28348",
					"title":         "fix(release): restore Hub changelog after GitHub upgrades",
					"state":         "open",
					"head_ref":      "fix/hub-release",
					"base_ref":      "main",
					"mergeable":     "clean",
					"delivery_gate": map[string]any{"kind": "ready"},
					"merge_proof": map[string]any{
						"base_oid":       "10ea288e1f710f71a2443e6a73a206fffcacfceb",
						"head_oid":       "da43225cda0f8d7493f8e25007be525dedc3438d",
						"merge_tree_oid": "ceaf469863ff10745979911844df22a426498e33",
						"policy_hash":    "b756b9e2f764770a",
					},
					"author": "alice",
				},
				{
					"number":        "28349",
					"canonical_url": "https://github.com/nwverse/persona/pull/28349",
					"title":         "fix(sync): resolve overlapping lock order",
					"state":         "open",
					"head_ref":      "fix/sync-lock",
					"base_ref":      "main",
					"mergeable":     "conflict",
					"delivery_gate": map[string]any{"kind": "blocked", "reason": "merge conflict"},
					"merge_proof": map[string]any{
						"base_oid":    "10ea288e1f710f71a2443e6a73a206fffcacfceb",
						"head_oid":    "ab12cd34ef5678901234567890abcdef12345678",
						"policy_hash": "b756b9e2f764770a",
					},
					"author": "bob",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348":
			_ = json.NewEncoder(w).Encode(samplePR())
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments":
			_ = json.NewEncoder(w).Encode([]comment{
				{
					ID:           "cmt-9f3a1b2c4d5e6f70",
					ChangeNumber: 28348,
					Author:       commentAuthor{Kind: "human", Login: "bob"},
					Body:         "Looks clean.",
					CreatedAt:    "2026-12-26T12:00:00Z",
					UpdatedAt:    "2026-12-26T12:00:00Z",
				},
				{
					ID:           "cmt-0123456789abcdef",
					ChangeNumber: 28348,
					Author:       commentAuthor{Kind: "agent", Login: "", AgentID: "agent-ci-bot"},
					Body:         "Checks queued.",
					CreatedAt:    "2026-12-26T12:01:00Z",
					UpdatedAt:    "2026-12-26T12:01:00Z",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments":
			if f.readOnly {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"repository is in shadow_read_only mode; persona writes are forbidden"}`))
				return
			}
			f.comments++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(comment{
				ID:           fmt.Sprintf("cmt-post-%012d", f.comments),
				ChangeNumber: 28348,
				Author:       commentAuthor{Kind: "human", Login: "reviewer"},
				Body:         "posted",
				CreatedAt:    "2026-12-26T12:02:00Z",
				UpdatedAt:    "2026-12-26T12:02:00Z",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/app/radar":
			_ = json.NewEncoder(w).Encode(radarReport{
				Repo:          "acme/app",
				BaseBranch:    "main",
				BaseOID:       "10ea288e1f710f71a2443e6a73a206fffcacfceb",
				ActiveChanges: 2,
				PairOverlaps: []pairOverlap{{
					ChangeA:       28348,
					ChangeB:       39756,
					SharedPaths:   []string{"server/internal/hub/selfupdate.go"},
					MergeConflict: true,
				}},
				HotspotContention: []hotspotContention{{Hotspot: "server/internal/hub/selfupdate.go", Changes: []int64{28348, 39756}}},
				BudgetAlerts:      []budgetAlert{{Kind: "cumulative_touched_paths", Target: "repo", Current: 80, Threshold: 50, Summary: "active changes touch 80 paths"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/app/shadow/report":
			_ = json.NewEncoder(w).Encode(shadowReport{
				Repo:                            "acme/app",
				ObservationBasis:                observationBasis{Kind: "passive_shadow_correlation"},
				SamplesCount:                    500,
				AvgSyncDurationMS:               11200,
				TotalAlertedPRs:                 397,
				ConfirmedFollowups:              500,
				ClassifiedFollowupCount:         173,
				LegacyFollowupCount:             327,
				PredictedHits:                   173,
				FalsePositives:                  0,
				PredictionHitRate:               1.0,
				PredictionHitRateAllFollowups:   0.346,
				ObservedPreMergeResolutionCount: 173,
				ObservedPreMergeResolutionRate:  0.346,
				EarlyInterceptionCount:          0,
				EarlyInterceptionRate:           0.0,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGraft) app(t *testing.T) *app {
	t.Helper()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &app{client: newClient(f.srv.URL, testToken), receipts: store}
}

func TestReadToolsAndStatus(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)

	for _, tc := range []struct {
		name string
		args string
		want []string
	}{
		{"graft_prs", `{"owner":"acme","repo":"app"}`, []string{
			"PR #28348",
			"mergeable: clean",
			"gate: ready",
			"Merge proof: base=10ea288e1f71 head=da43225cda0f merge_tree=ceaf469863ff policy=b756b9e2f764770a",
			"PR #28349",
			"Merge proof: base=10ea288e1f71 head=ab12cd34ef56 policy=b756b9e2f764770a",
		}},
		{"graft_pr", `{"owner":"acme","repo":"app","number":28348}`, []string{"Merge proof: base=10ea288e1f71", "merge_tree=ceaf469863ff", "Blast modules:", "Looks clean.", "https://github.com/nwverse/persona/pull/28348"}},
		{"graft_radar", `{"owner":"acme","repo":"app"}`, []string{"Conflict radar for acme/app", "#28348 <-> #39756 [MERGE_CONFLICT]", "Hotspot contention (1)", "Budget alert"}},
		{"graft_shadow_report", `{"owner":"acme","repo":"app"}`, []string{"observation_basis: passive_shadow_correlation", "all_followups=34.6%", "causal_early_interception: 0.0% (0/500)"}},
	} {
		out, err := a.callTool(t.Context(), tc.name, json.RawMessage(tc.args))
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Fatalf("%s output missing %q:\n%s", tc.name, want, out)
			}
		}
		if tc.name == "graft_prs" && strings.Contains(out, "merge_tree= ") {
			t.Fatalf("graft_prs emitted empty merge_tree_oid:\n%s", out)
		}
	}
	if f.lastAgent != userAgent {
		t.Fatalf("User-Agent=%q, want %q", f.lastAgent, userAgent)
	}
	st := a.status()
	if st["state"] != "ok" {
		t.Fatalf("status=%v, want ok", st)
	}
}

func TestCommentActionReadOnlyAndReplay(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)

	desc, err := describeAction("graft_comment", json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"Please rebase onto main."}`))
	if err != nil {
		t.Fatalf("describeAction failed: %v", err)
	}
	if !strings.Contains(desc["summary"].(string), "PR #28348") {
		t.Fatalf("unexpected summary: %v", desc)
	}

	// Read-only repo returns explicit errReadOnly and does not wedge the receipt store.
	f.readOnly = true
	_, err = a.doAction(t.Context(), "req-ro", "graft_comment", json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"test"}`))
	if err == nil || !strings.Contains(err.Error(), "shadow_read_only") {
		t.Fatalf("expected shadow_read_only error, got %v", err)
	}

	// Switching to writable allows the comment and replays idempotently.
	f.readOnly = false
	res1, err := a.doAction(t.Context(), "req-1", "graft_comment", json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"LGTM after conflict check"}`))
	if err != nil {
		t.Fatalf("doAction failed: %v", err)
	}
	res2, err := a.doAction(t.Context(), "req-1", "graft_comment", json.RawMessage(`{ "body":"LGTM after conflict check", "number":28348, "repo":"app", "owner":"acme" }`))
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	if f.comments != 1 || res1["text"] != res2["text"] {
		t.Fatalf("expected 1 comment with identical replay, got comments=%d res1=%v res2=%v", f.comments, res1, res2)
	}
	if _, err := a.doAction(t.Context(), "req-1", "graft_comment", json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"different body"}`)); err == nil {
		t.Fatal("mismatched replay must be rejected")
	}
}

func TestPageViewsPassCheckViewAcrossLocales(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)

	for _, loc := range []string{"en", "ja", "zh-Hans"} {
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: loc, UIVersion: 6}}
		emptyScope, err := a.render(t.Context(), r)
		if err != nil || wire.CheckView(emptyScope) != nil {
			t.Fatalf("empty scope (%s) failed: %v / %v", loc, err, wire.CheckView(emptyScope))
		}
		scoped, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: loc, UIVersion: 6, Action: "scope", Values: map[string]string{"q": "acme/app"},
		}})
		if err != nil || scoped.View == nil || wire.CheckView(scoped.View) != nil {
			t.Fatalf("list view (%s) failed: %v / %v", loc, err, wire.CheckView(scoped.View))
		}
		detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: loc, UIVersion: 6, Action: "detail", State: scoped.View.State, Values: map[string]string{"id": "28348"},
		}})
		if err != nil || detail.View == nil || wire.CheckView(detail.View) != nil {
			t.Fatalf("detail view (%s) failed: %v / %v", loc, err, wire.CheckView(detail.View))
		}
	}
}

func TestRealPullCommentWireContract(t *testing.T) {
	f := newFakeGraft(t)
	a := f.app(t)

	// (a) GET decodes real string "cmt-..." IDs and human/agent Principal objects.
	out, err := a.callTool(t.Context(), "graft_pr", json.RawMessage(`{"owner":"acme","repo":"app","number":28348}`))
	if err != nil {
		t.Fatalf("graft_pr failed on real PullComment shape: %v", err)
	}
	for _, want := range []string{"Comment by bob:\nLooks clean.", "Comment by agent-ci-bot:\nChecks queued."} {
		if !strings.Contains(out, want) {
			t.Fatalf("graft_pr missing %q:\n%s", want, out)
		}
	}
	detail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "detail",
		State:  ext.EncodeState(pageState{Mode: "list", Owner: "acme", Repo: "app"}),
		Values: map[string]string{"id": "28348"},
	}})
	if err != nil || detail.View == nil || wire.CheckView(detail.View) != nil {
		t.Fatalf("detailView failed on real PullComment shape: %v / %v", err, wire.CheckView(detail.View))
	}
	var seenBob, seenAgent bool
	for _, sec := range detail.View.Sections {
		for _, item := range sec.Items {
			if item.Text == "bob" {
				seenBob = true
			}
			if item.Text == "agent-ci-bot" {
				seenAgent = true
			}
		}
	}
	if !seenBob || !seenAgent {
		t.Fatalf("detailView missing parsed Principal authors: seenBob=%v seenAgent=%v", seenBob, seenAgent)
	}

	// (b) POST 201 returning real PullComment JSON transitions receipt to "done" and replays idempotently.
	rawArgs := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"verified real wire"}`)
	res1, err := a.doAction(t.Context(), "real-wire-1", "graft_comment", rawArgs)
	if err != nil {
		t.Fatalf("doAction failed on real POST 201 PullComment: %v", err)
	}
	rawReceipts, err := os.ReadFile(a.receipts.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawReceipts), "verified real wire") {
		t.Fatal("write-receipts.json must not persist raw comment body")
	}
	var saved map[string]writeReceipt
	if err := json.Unmarshal(rawReceipts, &saved); err != nil {
		t.Fatal(err)
	}
	rec, ok := saved["real-wire-1"]
	if !ok || rec.Status != "done" || !strings.HasPrefix(rec.Key, "graft_comment:sha256:") {
		t.Fatalf("unexpected receipt state: %+v (ok=%v)", rec, ok)
	}
	res2, err := a.doAction(t.Context(), "real-wire-1", "graft_comment", rawArgs)
	if err != nil || f.comments != 1 || res1["text"] != res2["text"] {
		t.Fatalf("idempotent replay failed: err=%v comments=%d res1=%v res2=%v", err, f.comments, res1, res2)
	}
}
