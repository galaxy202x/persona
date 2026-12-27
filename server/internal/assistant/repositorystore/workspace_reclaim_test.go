package repositorystore

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestWorkspaceMergeProofRequiresCurrentDeliveryBinding(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_delivery"
	set, err := st.TodoRepositories(ctx, todo)
	requireWorkspaceOK(t, err)
	identity := set.Repositories[0].SourceSnapshot.Identity
	links := repositorywire.LinksInput{ExpectedRevision: &set.Revision}
	for number, role := range map[string]string{"1": "delivery", "2": "reference", "3": "delivery"} {
		links.Links = append(links.Links, repositorywire.LinkInput{URL: identity.CanonicalURL + "/pull/" + number, Role: role})
	}
	_, err = st.SetTodoRepositoryLinks(ctx, todo, "web", links)
	requireWorkspaceOK(t, err)
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	requireWorkspaceOK(t, err)
	// The delivery evidence survives even if preparation was interrupted.
	r.State = "failed"
	r, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r)
	requireWorkspaceOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	proof := taskworkspace.MergeProof{Repository: identity, PRURL: identity.CanonicalURL + "/pull/1",
		HeadOID: repositorywire.CommitOID(strings.Repeat("1", 40)), ResultOID: repositorywire.CommitOID(strings.Repeat("2", 40)), MergedAt: now.Add(-time.Minute)}
	assertDelivery := func(manager string, p taskworkspace.MergeProof, want bool) {
		t.Helper()
		got, err := st.ConfirmedWorkspaceDeliveryMerge(ctx, manager, todo, p)
		if err != nil || got != want {
			t.Fatalf("delivery confirmed=%t want=%t err=%v", got, want, err)
		}
	}
	assertDelivery("assistant", proof, false)
	reference, short, wrong := proof, proof, proof
	reference.PRURL = identity.CanonicalURL + "/pull/2"
	short.HeadOID = short.HeadOID[:7]
	wrong.Repository.Path = "example/other"
	for _, p := range []taskworkspace.MergeProof{reference, short, wrong} {
		if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, p); changed || err != nil {
			t.Fatalf("accepted inadequate proof %+v: %v %v", p, changed, err)
		}
	}
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, proof); !changed || err != nil {
		t.Fatalf("record delivery: %v %v", changed, err)
	}
	assertDelivery("assistant", proof, true)
	assertDelivery("other", proof, false)
	assertDelivery("assistant", reference, false)
	changedResult := proof
	changedResult.ResultOID = repositorywire.CommitOID(strings.Repeat("4", 40))
	assertDelivery("assistant", changedResult, false)
	setting := taskworkspace.RetentionSetting{Since: now.Add(-time.Hour), Override: "immediate"}
	requireWorkspaceOK(t, st.PutSetting(ctx, taskworkspace.RetentionSettingKey, setting))
	window := taskworkspace.ReclaimWindow{Setting: setting, Cutoff: now}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); len(rows) != 0 || err != nil {
		t.Fatalf("a delivery merge made an open task eligible: %+v %v", rows, err)
	}
	_, err = st.UpdateTodo(ctx, todo, nil, nil, new(true), now)
	requireWorkspaceOK(t, err)
	wantProbe := []string{identity.CanonicalURL + "/pull/3"}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, singleReclaimCandidate(t, st, window)); err != nil || !slices.Equal(urls, wantProbe) {
		t.Fatalf("targeted lookups: %v %v", urls, err)
	}
	if urls, err := st.TakeWorkspaceMergeProbes(ctx, singleReclaimCandidate(t, st, window)); err != nil || len(urls) != 0 {
		t.Fatalf("repeated targeted lookups: %v %v", urls, err)
	}
	claim := func(want ...taskworkspace.MergeProof) {
		t.Helper()
		claimed, got, err := st.ClaimWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), window)
		if err != nil || !slices.EqualFunc(want, got, func(a, b taskworkspace.MergeProof) bool {
			return a.HeadOID == b.HeadOID && a.ResultOID == b.ResultOID && a.Repository == b.Repository &&
				a.PRURL == b.PRURL && a.MergedAt.Equal(b.MergedAt)
		}) {
			t.Fatalf("claim evidence: %+v %v, want %+v", got, err, want)
		}
		reply := *claimed
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Error = taskworkspace.Failure("worktree_dirty", "reclaim", op, "web", "")
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), reply))
	}
	claim(proof)
	_, err = st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "reference")
	requireWorkspaceOK(t, err)
	claim()
	assertDelivery("assistant", proof, false)
	_, err = st.SetTodoRepositoryLinkRole(ctx, todo, proof.PRURL, "delivery")
	requireWorkspaceOK(t, err)
	conflict := proof
	conflict.HeadOID = repositorywire.CommitOID(strings.Repeat("3", 40))
	if changed, err := st.SaveWorkspaceDeliveryMerge(ctx, "assistant", todo, conflict); err != nil || !changed {
		t.Fatalf("record conflict: %v %v", changed, err)
	}
	claim()
	assertDelivery("assistant", proof, false)
	assertDelivery("assistant", conflict, false)
	if saved, _ := singleReclaimCandidate(t, st, window).Snapshot(); len(saved.DeliveryMerges) != 2 || saved.DeliveryMerges[0].HeadOID != proof.HeadOID || saved.ReclaimError == nil || saved.ReclaimError.Code != "worktree_dirty" {
		t.Fatalf("merge history or refusal lost: %+v", saved)
	}
}

func TestReclaimDeadLetterStopsAutomaticCandidates(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_blocked"
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	requireWorkspaceOK(t, err)
	r.State = "failed"
	_, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r)
	requireWorkspaceOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = st.UpdateTodo(ctx, todo, nil, nil, new(true), now)
	requireWorkspaceOK(t, err)
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: now.Add(-time.Hour)}, Cutoff: now}
	requireWorkspaceOK(t, st.PutSetting(ctx, taskworkspace.RetentionSettingKey, window.Setting))
	for range 10 {
		skip := taskworkspace.Record{Error: taskworkspace.Failure("node_unavailable", "inspect", op, "web", "checkout")}
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), skip))
	}
	if saved, _ := singleReclaimCandidate(t, st, window).Snapshot(); saved.ReclaimFailures != nil {
		t.Fatal("unclaimed offline skips consumed the retry budget")
	}
	for i := 0; i < 8; i++ {
		claimed, _, err := st.ClaimWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), window)
		requireWorkspaceOK(t, err)
		reply := *claimed
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Error = taskworkspace.Failure("inspection_failed", "reclaim", op, "web", "checkout")
		reply.Error.Reason = "output_limit"
		requireWorkspaceOK(t, st.SaveWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), reply))
	}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); err != nil || len(rows) != 0 {
		t.Fatalf("scheduled dead letter: %v %v", rows, err)
	}
	saved, err := st.TaskWorkspace(ctx, todo, op)
	if err != nil || saved == nil || !saved.ReclaimPaused(now) || saved.ReclaimError == nil || saved.ReclaimError.Reason != "output_limit" || saved.ReclaimError.Path != "checkout" {
		t.Fatalf("lost dead letter: %+v %v", saved, err)
	}
}

func TestReleaseClearsWorktreeInUseBackoff(t *testing.T) {
	st := backendDB(t)
	ctx := t.Context()
	const todo, op = "backend", "op_drift_busy"
	backendPlan(t, st, op, nil)
	r, err := st.BeginTaskWorkspace(ctx, todo, op, "assistant")
	requireWorkspaceOK(t, err)
	r.State = "ready"
	for i, p := range r.Plan.Repositories {
		r.Repositories = append(r.Repositories, taskworkspace.Instance{
			RepoID: p.RepoID, Input: r.Plan.Source.Repositories.Repositories[i],
			Path: p.AbsolutePath, RelativePath: p.RelativePath, TaskBranch: p.TaskBranch,
			CommonDir: "/home/example/storage.git", ResolvedCommit: strings.Repeat("a", 40), State: "ready",
		})
	}
	r, err = st.SaveTaskWorkspaceResult(ctx, todo, op, r.Revision, *r)
	requireWorkspaceOK(t, err)
	_, err = st.MutateTaskWorkspace(ctx, todo, op, r.Revision, "acquire", "launch_old")
	requireWorkspaceOK(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = st.UpdateTodo(ctx, todo, nil, nil, new(true), now)
	requireWorkspaceOK(t, err)
	window := taskworkspace.ReclaimWindow{Setting: taskworkspace.RetentionSetting{Since: now.Add(-time.Hour)}, Cutoff: now}
	requireWorkspaceOK(t, st.PutSetting(ctx, taskworkspace.RetentionSettingKey, window.Setting))

	at := now.Add(time.Minute)
	for i := 0; i < 9; i++ {
		claimed, _, err := st.ClaimWorkspaceReclaim(ctx, singleReclaimCandidate(t, st, window), window)
		requireWorkspaceOK(t, err)
		reply := *claimed
		reply.State = "ready"
		reply.NodeOperationID, reply.ReclaimAttempt = op, claimed.ReclaimClaim.Attempt
		reply.Uses = []string{"launch_old"}
		reply.Launch = &taskworkspace.Launch{UseID: "launch_old", SessionID: "sess_1"}
		reply.Error = taskworkspace.Failure("worktree_in_use", taskworkspace.ReclaimMethod, op, "", claimed.Plan.RootPath)
		requireWorkspaceOK(t, st.SaveWorkspaceReclaimAt(ctx, singleReclaimCandidate(t, st, window), reply, at, true, true))
		at = at.Add(24 * time.Hour)
	}
	// Drift-busy refusals stay eligible for slow capped probes rather than dead-lettering.
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); err != nil || len(rows) != 1 {
		t.Fatalf("expected capped drift-busy candidate to remain probeable, got %v %v", rows, err)
	}
	// Releasing an unrelated use must not clear the backoff.
	cur, err := st.TaskWorkspace(ctx, todo, op)
	requireWorkspaceOK(t, err)
	lastAt := at.Add(-24 * time.Hour)
	cur, err = st.MutateTaskWorkspace(ctx, todo, op, cur.Revision, "release", "launch_other")
	requireWorkspaceOK(t, err)
	if cur.ReclaimPaused(now) || !cur.ReclaimDeferred(now, lastAt.Add(23*time.Hour)) {
		t.Fatalf("no-op release cleared drift-busy backoff: %+v", cur)
	}
	// Releasing the blocking launch use clears the backoff immediately.
	cur, err = st.MutateTaskWorkspace(ctx, todo, op, cur.Revision, "release", "launch_old")
	requireWorkspaceOK(t, err)
	if cur.ReclaimDeferred(now, lastAt.Add(time.Minute)) || cur.ReclaimFailures != nil || len(cur.Uses) != 0 {
		t.Fatalf("release did not clear worktree_in_use backoff: %+v", cur)
	}
	if rows, err := st.ReclaimCandidates(ctx, "assistant", window); err != nil || len(rows) != 1 {
		t.Fatalf("expected released workspace back in candidates, got %v %v", rows, err)
	}
}

func singleReclaimCandidate(t *testing.T, st *Store, window taskworkspace.ReclaimWindow) taskworkspace.ReclaimCandidate {
	t.Helper()
	rows, err := st.ReclaimCandidates(t.Context(), "assistant", window)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one closed candidate: %v %v", rows, err)
	}
	return rows[0]
}
