package taskworkspace

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

// keyResultRequest builds a cycle save request with no numeric metrics, so the cycle is defined
// solely by key-result judgments.
func keyResultRequest(direction, tenure, cycleID string, revision uint64, results []okrwire.KeyResult) okrwire.CycleSaveRequest {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	req := okrwire.CycleSaveRequest{
		DirectionID:      okrwire.DirectionID(direction),
		TenureID:         okrwire.TenureID(tenure),
		ExpectedRevision: revision,
		Cycle: okrwire.Cycle{
			ID:          okrwire.CycleID(cycleID),
			Title:       "Key-result cycle",
			Objective:   "The objective is judged through key results rather than numbers.",
			Phase:       okrwire.CyclePhaseTracking,
			Status:      okrwire.CycleStatusActive,
			PeriodStart: start,
			PeriodEnd:   start.Add(7 * 24 * time.Hour),
		},
	}
	if results != nil {
		req.KeyResults = &results
	}
	return req
}

func sampleKeyResults() []okrwire.KeyResult {
	verifiedAt := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	return []okrwire.KeyResult{
		{
			ID:         "kr-1",
			Title:      "Core keeps only conversation, tasks, approval and history",
			Status:     okrwire.KeyResultPartial,
			Acceptance: "Turn off every optional feature on an isolated hub and complete a conversation, a task dispatch and an approval.",
			Reason:     "All five switches passed on the isolated hub; real-model and phone checks remain pending.",
			Gap:        "Real runtimes and phone cards were not exercised.",
			Next:       "Move the remaining hub rules out and re-verify after the stable release.",
			Evidence: []okrwire.KeyResultEvidenceLink{
				{Title: "Isolated run log", URL: "https://example.com/okr/core-only-run"},
				{Title: "Task page", URL: "/todos/todo_example"},
			},
			VerifiedCommit: "0123456789ab",
			VerifiedAt:     &verifiedAt,
		},
		{
			ID:         "kr-2",
			Title:      "Each capability has one implementation and upgrades switch automatically",
			Status:     okrwire.KeyResultNotMet,
			Acceptance: "Upgrade from the previous stable release without manual installs and check data and permissions.",
			Reason:     "Automatic switch only happened in test and development builds so far.",
			Gap:        "No stable user has switched yet and the old built-ins remain.",
			Next:       "Finish the recording package fix, then wait for the next stable release.",
		},
		{
			ID:         "kr-3",
			Title:      "A broken plugin rolls back within a minute",
			Status:     okrwire.KeyResultMet,
			Acceptance: "Install a deliberately broken version and confirm the previous version serves traffic.",
			Reason:     "Start-up and health-check failures roll back on the isolated hub.",
			Next:       "",
		},
		{
			ID:         "kr-4",
			Title:      "Core does not name a specific plugin",
			Status:     okrwire.KeyResultPartial,
			Acceptance: "Add a plugin without touching server/internal and remove one built-in plugin.",
			Reason:     "A new plugin loaded without core changes; dedicated code for recording remains in the host root.",
			Gap:        "Ten recording-only files remain in the host root.",
			Next:       "Extract the recording-specific files in the current batch.",
		},
		{
			ID:         "kr-5",
			Title:      "The plugin version is no worse than the built-in one",
			Status:     okrwire.KeyResultPaused,
			Acceptance: "Walk transcription, restart, speaker separation and minutes with a real meeting audio file.",
			Reason:     "The recording path passed on real audio; the Feishu path is paused pending connector handoff.",
			Gap:        "Minutes quality and real-device calls are unverified.",
			Next:       "Wait for the host wiring to land, then re-run the isolated exercise.",
		},
	}
}

// TestKeyResultsSaveReadUpdateAndMilestone is the PR-A acceptance path: a cycle with five key
// results and no numeric metrics saves, reads back, accepts a single judgment change, and records
// the old/new judgment and reason as an EvidenceMilestone in the same commit batch.
func TestKeyResultsSaveReadUpdateAndMilestone(t *testing.T) {
	ctx := t.Context()
	records := newMemoryRecords()
	store := newOKRStore(records)
	okrAuthorize(t, store, "dir", "tenure")

	results := sampleKeyResults()
	saved, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", 0, results))
	if err != nil {
		t.Fatalf("save cycle with key results and no metrics: %v", err)
	}
	if saved.Revision != 1 {
		t.Fatalf("revision = %d, want 1", saved.Revision)
	}
	if len(saved.CycleSnapshot.KeyResults) != 5 {
		t.Fatalf("saved key results = %d, want 5", len(saved.CycleSnapshot.KeyResults))
	}

	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir", TenureID: "tenure"})
	if err != nil {
		t.Fatalf("board read: %v", err)
	}
	if board.Cycle == nil {
		t.Fatal("board has no cycle")
	}
	got := board.Cycle.KeyResults
	if len(got) != 5 {
		t.Fatalf("read key results = %d, want 5", len(got))
	}
	for i, want := range results {
		if got[i].ID != want.ID || got[i].Title != want.Title || got[i].Status != want.Status ||
			got[i].Acceptance != want.Acceptance || got[i].Reason != want.Reason ||
			got[i].Gap != want.Gap || got[i].Next != want.Next {
			t.Fatalf("key result %d mismatch: %+v", i, got[i])
		}
		if len(got[i].Evidence) != len(want.Evidence) {
			t.Fatalf("evidence count for %s = %d, want %d", want.ID, len(got[i].Evidence), len(want.Evidence))
		}
		if want.VerifiedAt != nil {
			if got[i].VerifiedAt == nil || !got[i].VerifiedAt.Equal(*want.VerifiedAt) {
				t.Fatalf("verified_at for %s = %v, want %v", want.ID, got[i].VerifiedAt, want.VerifiedAt)
			}
			if got[i].VerifiedCommit != want.VerifiedCommit {
				t.Fatalf("verified_commit = %q, want %q", got[i].VerifiedCommit, want.VerifiedCommit)
			}
		}
	}

	// A stale expected revision is rejected before any write.
	stale := okrwire.KeyResultUpdateRequest{
		DirectionID:      "dir",
		TenureID:         "tenure",
		CycleID:          "cycle-1",
		KeyResultID:      "kr-2",
		ExpectedRevision: 99,
		Status:           keyResultStatusPtr(okrwire.KeyResultMet),
		Reason:           stringPtr("Stale revision must not write."),
	}
	if _, err := store.updateKeyResult(ctx, stale); !errors.Is(err, errOKRConflict) {
		t.Fatalf("stale update err = %v, want conflict", err)
	}

	updated, err := store.updateKeyResult(ctx, okrwire.KeyResultUpdateRequest{
		DirectionID:      "dir",
		TenureID:         "tenure",
		CycleID:          "cycle-1",
		KeyResultID:      "kr-2",
		ExpectedRevision: 1,
		Status:           keyResultStatusPtr(okrwire.KeyResultPartial),
		Reason:           stringPtr("Automatic switch happened in test and development builds."),
		Gap:              stringPtr("Stable users still have not switched."),
	})
	if err != nil {
		t.Fatalf("update kr-2: %v", err)
	}
	if updated.Revision != 2 {
		t.Fatalf("revision after update = %d, want 2", updated.Revision)
	}
	if updated.KeyResults[1].Status != okrwire.KeyResultPartial {
		t.Fatalf("kr-2 status = %q, want partial", updated.KeyResults[1].Status)
	}
	if updated.KeyResults[1].Gap != "Stable users still have not switched." {
		t.Fatalf("kr-2 gap = %q", updated.KeyResults[1].Gap)
	}
	// Omitted fields stay unchanged; sibling key results are untouched and order is preserved.
	if updated.KeyResults[1].Title != results[1].Title || updated.KeyResults[1].Acceptance != results[1].Acceptance ||
		updated.KeyResults[1].Next != results[1].Next || len(updated.KeyResults[1].Evidence) != len(results[1].Evidence) {
		t.Fatalf("omitted fields changed: %+v", updated.KeyResults[1])
	}
	if len(updated.KeyResults) != 5 || updated.KeyResults[0].ID != "kr-1" || updated.KeyResults[4].ID != "kr-5" {
		t.Fatalf("order/count changed after update: %+v", updated.KeyResults)
	}

	evidence, err := store.loadEvidence(ctx, "dir", "tenure", "cycle-1")
	if err != nil {
		t.Fatalf("load evidence: %v", err)
	}
	var milestones []okrwire.Evidence
	for _, item := range evidence {
		if item.Kind == okrwire.EvidenceMilestone {
			milestones = append(milestones, item)
		}
	}
	if len(milestones) != 1 {
		t.Fatalf("milestones = %d, want 1: %+v", len(milestones), evidence)
	}
	m := milestones[0]
	for _, want := range []string{"kr-2", string(okrwire.KeyResultNotMet), string(okrwire.KeyResultPartial),
		"Automatic switch happened in test and development builds."} {
		if !strings.Contains(m.Title+m.Detail, want) {
			t.Fatalf("milestone %+v does not contain %q", m, want)
		}
	}
	if m.OccurredAt.IsZero() {
		t.Fatal("milestone missing occurred_at")
	}
}

func stringPtr(v string) *string { return &v }

func keyResultStatusPtr(v okrwire.KeyResultStatus) *okrwire.KeyResultStatus { return &v }

// TestKeyResultsPresenceSemantics proves omitted key_results means "keep", while an explicit empty
// list means "clear"; old callers never delete key results.
func TestKeyResultsPresenceSemantics(t *testing.T) {
	ctx := t.Context()
	store := newOKRStore(newMemoryRecords())
	okrAuthorize(t, store, "dir", "tenure")
	results := sampleKeyResults()

	if _, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", 0, results)); err != nil {
		t.Fatal(err)
	}
	// Old caller: no key_results field at all.
	oldCaller := keyResultRequest("dir", "tenure", "cycle-1", 1, nil)
	oldCaller.KeyResults = nil
	if _, err := store.saveCycle(ctx, oldCaller); err != nil {
		t.Fatalf("old caller resave: %v", err)
	}
	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir", TenureID: "tenure"})
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Cycle.KeyResults) != 5 {
		t.Fatalf("omitted key_results wiped them: got %d", len(board.Cycle.KeyResults))
	}

	empty := []okrwire.KeyResult{}
	if _, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", 2, empty)); err != nil {
		t.Fatalf("explicit empty list: %v", err)
	}
	board, err = store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir", TenureID: "tenure"})
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Cycle.KeyResults) != 0 {
		t.Fatalf("explicit empty list did not clear: got %d", len(board.Cycle.KeyResults))
	}
}

// A save that keeps the stored results may not drop a metric one of them refers to.
func TestKeyResultsKeptBySaveStillMatchItsMetrics(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	okrAuthorize(t, store, "dir", "tenure")
	results := sampleKeyResults()
	results[0].MetricIDs = []okrwire.MetricID{"m1"}
	first := keyResultRequest("dir", "tenure", "cycle-1", 0, results)
	first.Metrics = []okrwire.MetricSpec{{ID: "m1", DirectionID: "dir", Title: "Latency", Unit: "ms", Direction: okrwire.LowerIsBetter, Baseline: okrFloat(100), Target: okrFloat(80), DefinitionVersion: "v1"}}
	if _, err := store.saveCycle(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	dropped := keyResultRequest("dir", "tenure", "cycle-1", 1, nil)
	dropped.KeyResults = nil
	if _, err := store.saveCycle(t.Context(), dropped); err == nil || !strings.Contains(err.Error(), "m1") {
		t.Fatalf("dropping a referenced metric: %v, want an error naming it", err)
	}
}

// TestKeyResultValidation covers field-level rejection naming the key result and field.
func TestKeyResultValidation(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	okrAuthorize(t, store, "dir", "tenure")
	base := sampleKeyResults()

	cases := []struct {
		name    string
		mutate  func([]okrwire.KeyResult) []okrwire.KeyResult
		wantSub string
	}{
		{"missing title", func(rs []okrwire.KeyResult) []okrwire.KeyResult { rs[0].Title = "  "; return rs }, "title"},
		{"missing acceptance", func(rs []okrwire.KeyResult) []okrwire.KeyResult { rs[0].Acceptance = ""; return rs }, "acceptance"},
		{"missing reason", func(rs []okrwire.KeyResult) []okrwire.KeyResult { rs[0].Reason = ""; return rs }, "reason"},
		{"bad status", func(rs []okrwire.KeyResult) []okrwire.KeyResult { rs[0].Status = "green"; return rs }, "status"},
		{"duplicate id", func(rs []okrwire.KeyResult) []okrwire.KeyResult { rs[1].ID = "kr-1"; return rs }, "kr-1"},
		{"too many", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			for i := 0; i < 9; i++ {
				rs = append(rs, okrwire.KeyResult{ID: okrwire.KeyResultID("extra-" + string(rune('a'+i))), Title: "t", Status: okrwire.KeyResultMet, Acceptance: "a", Reason: "r"})
			}
			return rs
		}, "at most 8"},
		{"bad url scheme", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			rs[0].Evidence = []okrwire.KeyResultEvidenceLink{{Title: "x", URL: "javascript:alert(1)"}}
			return rs
		}, "url"},
		{"protocol relative url", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			rs[0].Evidence = []okrwire.KeyResultEvidenceLink{{Title: "x", URL: "//evil.example.com/x"}}
			return rs
		}, "url"},
		{"unknown metric", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			rs[0].MetricIDs = []okrwire.MetricID{"missing-metric"}
			return rs
		}, "metric_ids"},
		{"long reason", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			rs[0].Reason = strings.Repeat("x", 2001)
			return rs
		}, "reason"},
		{"too much evidence", func(rs []okrwire.KeyResult) []okrwire.KeyResult {
			for i := 0; i < 11; i++ {
				rs[0].Evidence = append(rs[0].Evidence, okrwire.KeyResultEvidenceLink{Title: "e", URL: "https://example.com/"})
			}
			return rs
		}, "evidence"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			results := tc.mutate(append([]okrwire.KeyResult(nil), base...))
			_, err := store.saveCycle(t.Context(), keyResultRequest("dir", "tenure", "cycle-1", 0, results))
			if err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
			if !errors.Is(err, errOKRInvalid) {
				t.Fatalf("err = %v, want invalid class", err)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSub)
			}
		})
	}
}

// TestRapidKeyResultSaveUpdateInvariants interleaves full saves (including omitted and empty
// key_results) with single-key updates and asserts identity uniqueness, order preservation,
// omitted-field stability and strict optimistic revision rejection.
func TestRapidKeyResultSaveUpdateInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		records := newMemoryRecords()
		store := newOKRStore(records)
		okrAuthorize(t, store, "dir", "tenure")

		pool := []string{"kr-a", "kr-b", "kr-c", "kr-d", "kr-e", "kr-f", "kr-g", "kr-h"}
		statuses := []okrwire.KeyResultStatus{
			okrwire.KeyResultMet, okrwire.KeyResultPartial, okrwire.KeyResultNotMet, okrwire.KeyResultPaused,
		}

		var revision uint64
		var expected []okrwire.KeyResult

		// Initial create, sometimes with an empty explicit list.
		initial := drawKeyResults(rt, pool, statuses)
		if rapid.IntRange(0, 1).Draw(rt, "initial_empty") == 1 {
			initial = []okrwire.KeyResult{}
		}
		saved, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", 0, initial))
		if err != nil {
			rt.Fatalf("initial save: %v", err)
		}
		revision = saved.Revision
		expected = cloneKeyResults(initial)

		ops := rapid.IntRange(4, 16).Draw(rt, "ops")
		for op := 0; op < ops; op++ {
			choice := rapid.IntRange(0, 3).Draw(rt, "choice")
			stale := rapid.IntRange(0, 3).Draw(rt, "stale") == 0
			wantRev := revision
			if stale {
				wantRev = revision - 1
				if wantRev == 0 {
					wantRev = 0
				}
			}

			switch choice {
			case 0:
				// Full replacement with a random order.
				next := drawKeyResults(rt, pool, statuses)
				_, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", wantRev, next))
				if stale {
					requireConflict(rt, err, "stale full save")
					continue
				}
				if err != nil {
					rt.Fatalf("full save: %v", err)
				}
				revision++
				expected = cloneKeyResults(next)
			case 1:
				// Omitted key_results: preserved.
				req := keyResultRequest("dir", "tenure", "cycle-1", wantRev, nil)
				req.KeyResults = nil
				_, err := store.saveCycle(ctx, req)
				if stale {
					requireConflict(rt, err, "stale preserve save")
					continue
				}
				if err != nil {
					rt.Fatalf("preserve save: %v", err)
				}
				revision++
			case 2:
				// Explicit empty list clears.
				_, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", wantRev, []okrwire.KeyResult{}))
				if stale {
					requireConflict(rt, err, "stale clear save")
					continue
				}
				if err != nil {
					rt.Fatalf("clear save: %v", err)
				}
				revision++
				expected = []okrwire.KeyResult{}
			default:
				// Single-key patch of an existing id.
				if len(expected) == 0 {
					// Recreate a list so an update has a target.
					next := drawKeyResults(rt, pool, statuses)
					_, err := store.saveCycle(ctx, keyResultRequest("dir", "tenure", "cycle-1", revision, next))
					if err != nil {
						rt.Fatalf("seed before update: %v", err)
					}
					revision++
					expected = cloneKeyResults(next)
					continue
				}
				idx := rapid.IntRange(0, len(expected)-1).Draw(rt, "kr_index")
				patch, changed := drawKeyResultPatch(rt, expected[idx], statuses)
				patch.CycleID = "cycle-1"
				patch.DirectionID = "dir"
				patch.TenureID = "tenure"
				patch.ExpectedRevision = wantRev
				_, err := store.updateKeyResult(ctx, patch)
				if stale {
					requireConflict(rt, err, "stale update")
					continue
				}
				if err != nil {
					rt.Fatalf("update %s: %v", expected[idx].ID, err)
				}
				revision++
				if changed {
					applyPatch(&expected[idx], patch)
				}
			}

			assertStoredKeyResults(ctx, rt, store, expected, revision)
		}
	})
}

func requireConflict(rt *rapid.T, err error, what string) {
	rt.Helper()
	if err == nil || !errors.Is(err, errOKRConflict) {
		rt.Fatalf("%s: err = %v, want conflict and no state change", what, err)
	}
}

func drawKeyResults(rt *rapid.T, pool []string, statuses []okrwire.KeyResultStatus) []okrwire.KeyResult {
	n := rapid.IntRange(1, len(pool)).Draw(rt, "count")
	order := rapid.Permutation(pool).Draw(rt, "order")
	results := make([]okrwire.KeyResult, 0, n)
	for i := 0; i < n; i++ {
		id := order[i]
		status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
		results = append(results, okrwire.KeyResult{
			ID:         okrwire.KeyResultID(id),
			Title:      "Title for " + id,
			Status:     status,
			Acceptance: "Acceptance steps for " + id,
			Reason:     "Reason for " + id,
			Gap:        "Gap for " + id,
			Next:       "Next for " + id,
			Evidence:   nil,
			MetricIDs:  nil,
		})
	}
	return results
}

func drawKeyResultPatch(rt *rapid.T, current okrwire.KeyResult, statuses []okrwire.KeyResultStatus) (okrwire.KeyResultUpdateRequest, bool) {
	patch := okrwire.KeyResultUpdateRequest{KeyResultID: current.ID}
	changed := false
	if rapid.IntRange(0, 1).Draw(rt, "patch_title") == 1 {
		patch.Title = stringPtr("Updated title for " + string(current.ID))
		changed = true
	}
	if rapid.IntRange(0, 1).Draw(rt, "patch_status") == 1 {
		status := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "new_status")]
		if status != current.Status {
			patch.Status = &status
			changed = true
		}
	}
	if rapid.IntRange(0, 1).Draw(rt, "patch_gap") == 1 {
		patch.Gap = stringPtr("Updated gap for " + string(current.ID))
		changed = true
	}
	if rapid.IntRange(0, 1).Draw(rt, "patch_reason") == 1 {
		patch.Reason = stringPtr("Updated reason for " + string(current.ID))
		changed = true
	}
	if rapid.IntRange(0, 1).Draw(rt, "patch_next") == 1 {
		patch.Next = stringPtr("Updated next for " + string(current.ID))
		changed = true
	}
	return patch, changed
}

func applyPatch(current *okrwire.KeyResult, patch okrwire.KeyResultUpdateRequest) {
	if patch.Title != nil {
		current.Title = *patch.Title
	}
	if patch.Status != nil {
		current.Status = *patch.Status
	}
	if patch.Gap != nil {
		current.Gap = *patch.Gap
	}
	if patch.Reason != nil {
		current.Reason = *patch.Reason
	}
	if patch.Next != nil {
		current.Next = *patch.Next
	}
}

func cloneKeyResults(in []okrwire.KeyResult) []okrwire.KeyResult {
	if in == nil {
		return nil
	}
	out := make([]okrwire.KeyResult, len(in))
	for i := range in {
		out[i] = in[i]
		if in[i].Evidence != nil {
			out[i].Evidence = append([]okrwire.KeyResultEvidenceLink(nil), in[i].Evidence...)
		}
		if in[i].MetricIDs != nil {
			out[i].MetricIDs = append([]okrwire.MetricID(nil), in[i].MetricIDs...)
		}
		if in[i].VerifiedAt != nil {
			t := *in[i].VerifiedAt
			out[i].VerifiedAt = &t
		}
	}
	return out
}

func assertStoredKeyResults(ctx context.Context, rt *rapid.T, store *okrStore, expected []okrwire.KeyResult, revision uint64) {
	rt.Helper()
	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir", TenureID: "tenure"})
	if err != nil {
		rt.Fatalf("board: %v", err)
	}
	if board.Cycle == nil {
		rt.Fatal("cycle missing")
	}
	if board.Cycle.Revision != revision {
		rt.Fatalf("revision = %d, want %d", board.Cycle.Revision, revision)
	}
	got := board.Cycle.KeyResults
	if len(got) != len(expected) {
		rt.Fatalf("key result count = %d, want %d", len(got), len(expected))
	}
	seen := map[okrwire.KeyResultID]struct{}{}
	for i, want := range expected {
		gotKR := got[i]
		if gotKR.ID != want.ID {
			rt.Fatalf("order at %d: id = %q, want %q (full: %v)", i, gotKR.ID, want.ID, ids(got))
		}
		if _, dup := seen[gotKR.ID]; dup {
			rt.Fatalf("duplicate key result id %q", gotKR.ID)
		}
		seen[gotKR.ID] = struct{}{}
		if gotKR.Title != want.Title || gotKR.Status != want.Status || gotKR.Acceptance != want.Acceptance ||
			gotKR.Reason != want.Reason || gotKR.Gap != want.Gap || gotKR.Next != want.Next {
			rt.Fatalf("key result %q fields drifted:\n got=%+v\nwant=%+v", want.ID, gotKR, want)
		}
	}
}

func ids(rs []okrwire.KeyResult) []string {
	out := make([]string, len(rs))
	for i := range rs {
		out[i] = string(rs[i].ID)
	}
	return out
}

// The tool boundary must gate the new write with the same live-lead authority as cycle save.
func TestKeyResultUpdateToolRejectsNonLead(t *testing.T) {
	records := newMemoryRecords()
	h := newToolHostWithAuthority(t, records, nil, nil)
	args := okrwire.KeyResultUpdateRequest{
		DirectionID:      "dir-1",
		TenureID:         "tenure-1",
		CycleID:          "cycle-1",
		KeyResultID:      "kr-1",
		ExpectedRevision: 1,
		Status:           keyResultStatusPtr(okrwire.KeyResultMet),
	}
	for _, call := range []modapi.ToolCall{{}, {Session: "former-lead-session"}} {
		_, err := runOKRToolCall(t, h, "workspace_okr_key_result_update", call, args)
		if !errors.Is(err, modapi.ErrWorkspaceLeadUnauthorized) || !errors.Is(err, errOKRForbidden) {
			t.Fatalf("call %+v err = %v, want lead unauthorized + forbidden", call, err)
		}
	}
}
