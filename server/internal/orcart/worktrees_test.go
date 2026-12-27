package orcart_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestWorktreesCompleteSnapshots(t *testing.T) {
	f := orcarttest.New(t)
	c := client(f, nil)
	f.Handle("worktree.ps", func(p orcarttest.Params) any {
		if p["limit"] == nil {
			return orcarttest.Params{"totalCount": 2, "truncated": true, "snapshotId": "clipped",
				"worktrees": []any{orcarttest.Worktree("first", "/first", "main")}}
		}
		return orcarttest.Params{"totalCount": 2, "snapshotId": "complete",
			"worktrees": []any{orcarttest.Worktree("first", "/first", "main"), orcarttest.Worktree("last", "/last", "main")}}
	})
	trees, id, same, err := c.Worktrees(t.Context(), "before")
	if err != nil || len(trees) != 2 || trees[1].WorktreeID != "last" || same || id != "complete" {
		t.Fatalf("full catalog: %v %q %v %v", trees, id, same, err)
	}
	if calls := f.Params("worktree.ps"); len(calls) != 2 || calls[0]["afterSnapshotId"] != "before" ||
		calls[1]["limit"] != float64(2) || calls[1]["afterSnapshotId"] != nil {
		t.Fatalf("expected one larger request for a fresh snapshot: %v", calls)
	}
}

func TestWorktreesRejectUnchangedAfterClippedSnapshot(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("worktree.ps", func(p orcarttest.Params) any {
		if p["limit"] == nil {
			return orcarttest.Params{"totalCount": 202, "truncated": true}
		}
		return orcarttest.Params{"unchanged": true, "snapshotId": "stale"}
	})
	if _, _, _, err := client(f, nil).Worktrees(t.Context(), "before"); !errors.Is(err, orcart.ErrPartial) {
		t.Fatalf("unchanged after incomplete inventory: %v", err)
	}
}

func TestWorktreesRejectIncompleteSnapshots(t *testing.T) {
	for _, tt := range []struct {
		name  string
		reply orcarttest.Params
		calls int
	}{
		{"still clipped", orcarttest.Params{"totalCount": 201, "truncated": true}, 2},
		{"missing rows", orcarttest.Params{"totalCount": 2, "worktrees": []any{orcarttest.Worktree("only", "/only", "main")}}, 2},
		{"too many", orcarttest.Params{"totalCount": 100001, "truncated": true}, 1},
		{"unknown total", orcarttest.Params{"truncated": true}, 1},
		{"no prior snapshot", orcarttest.Params{"unchanged": true}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := orcarttest.New(t)
			f.Handle("worktree.ps", func(orcarttest.Params) any { return tt.reply })
			trees, id, same, err := client(f, nil).Worktrees(t.Context(), "")
			if !errors.Is(err, orcart.ErrPartial) || trees != nil || id != "" || same || f.Count("worktree.ps") != tt.calls {
				t.Fatalf("partial result: %v %q %v %v, calls %v", trees, id, same, err, f.Trace("worktree.ps"))
			}
		})
	}
}
