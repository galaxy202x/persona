package orcahost

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// The source already has a free local branch. The fake runtime observes the two ways
// a folder project can be recognized, before worktree.create or from its reply.
type folderCheckoutLocal struct{ testLocal }

func (*folderCheckoutLocal) Git(context.Context, string, ...string) (string, error) {
	return "", nil
}

func (*folderCheckoutLocal) AddWorktree(context.Context, string, ...string) (string, error) {
	return "", nil
}

func TestFolderProjectAttachesToTheOriginalInstance(t *testing.T) {
	for _, kind := range []string{"folder", "git"} {
		t.Run(kind, func(t *testing.T) {
			f := orcarttest.New(t)
			h := New(&orcart.Client{MetaPath: f.MetaPath}, &folderCheckoutLocal{})
			src := orcarttest.Worktree("app::/app", "/app", "main")
			path := filepath.Join(t.TempDir(), "review")
			instance := func(id, path, key string) orcarttest.Params {
				w := orcarttest.Worktree(id+"::"+path, path, "review")
				w["worktreeInstanceId"], w["hostId"] = key, "local"
				w["identity"] = orcarttest.Params{"key": "wt2:local:" + key, "executionHostId": "local", "instanceId": key}
				return w
			}
			parent := instance("team", "/team", "original")
			f.SetWorktrees(src, parent)
			f.Handle("repo.show", func(orcarttest.Params) any {
				return orcarttest.Params{"repo": orcarttest.Params{"kind": kind, "path": "/app"}}
			})
			f.Handle("worktree.create", func(orcarttest.Params) any {
				return orcarttest.Params{"worktree": orcarttest.Params{"id": "app::/app::workspace:dir", "path": "/app"}}
			})
			f.Handle("repo.add", func(orcarttest.Params) any {
				f.SetWorktrees(src, instance("team", "/team", "replacement"), instance("new", path, "child"))
				return orcarttest.Params{"repo": orcarttest.Params{"path": path}}
			})
			f.Handle("worktree.set", func(orcarttest.Params) any { return orcarttest.Fail{Code: "worktree_not_found"} })
			got, err := h.CreateWorktreeUnder(t.Context(), "app::/app", "review", path, "team::/team")
			if err != nil || got.SpaceID != "new::"+path {
				t.Fatalf("the checkout should remain registered: %+v %v", got, err)
			}
			if calls := f.Params("worktree.set"); len(calls) != 1 || calls[0]["parentWorktree"] != "identity:wt2:local:original" || calls[0]["worktree"] != "identity:wt2:local:child" {
				t.Fatalf("expected one attachment to the selected instances: %v", calls)
			}
			if (f.Count("worktree.create") == 1) != (kind == "git") {
				t.Fatal("unexpected project detection path")
			}
		})
	}
}

func TestOrcaCreateRejectsAmbiguousParent(t *testing.T) {
	f := orcarttest.New(t)
	parent := orcarttest.Worktree("team::/team", "/team", "main")
	f.SetWorktrees(orcarttest.Worktree("app::/app", "/app", "main"), parent, parent)
	_, err := testHost(f).CreateWorktreeUnder(t.Context(), "app::/app", "feature", "/work", "team::/team")
	if err == nil || err.Error() != composerError(t.Context(), "workspace_ambiguous").Error() || f.Count("worktree.create") != 0 {
		t.Fatalf("ambiguous parent: %v", err)
	}
}

// Only Orca's own shape counts: "::workspace:" after the returned path but without a UUID after it is no
// directory-level workspace, and neither is a workspace marker after some other path.
func TestOrcaDirectoryWorkspaceIDShape(t *testing.T) {
	const id = "eec1dd91-0000-4000-8000-000000000001"
	for _, c := range []struct {
		id, path string
		want     bool
	}{
		{"repo1::/r/proj::workspace:" + id, "/r/proj", true},
		{"repo1::/r/a::workspace:b/proj", "/r/a::workspace:b/proj", false},
		{"repo1::/r/proj::workspace:not-a-uuid", "/r/proj", false},
		{"repo1::/r/other::workspace:" + id, "/r/proj", false},
		{"::/r/proj::workspace:" + id, "/r/proj", false},
	} {
		if got := orcaDirectoryWorkspace(&orcart.CreatedWorktree{ID: c.id, Path: c.path}, "/src"); got != c.want {
			t.Errorf("orcaDirectoryWorkspace(%q, %q) = %v, want %v", c.id, c.path, got, c.want)
		}
	}
}

// Git for Windows lists worktrees as C:/…; the checkout a branch is on is answered in the host's native form, the one
// the node's own paths have (#32967). Elsewhere that is the path as Git listed it.
func TestBranchCheckedOutAtAnswersNativePath(t *testing.T) {
	main := t.TempDir()
	at := filepath.Join(main, "retained")
	listing := "worktree " + filepath.ToSlash(main) + "\nHEAD 1111111\nbranch refs/heads/main\n\n" +
		"worktree " + filepath.ToSlash(at) + "\nHEAD 2222222\nbranch refs/heads/fix/reuse\n"
	git := func(context.Context, string, ...string) (string, error) { return listing, nil }
	for branch, want := range map[string]string{"fix/reuse": at, "main": main, "other": ""} {
		if got, err := managedworkspace.BranchCheckedOutAt(t.Context(), main, branch, git); err != nil || got != want {
			t.Errorf("managedworkspace.BranchCheckedOutAt(%q) = %q, %v; want %q", branch, got, err, want)
		}
	}
}
