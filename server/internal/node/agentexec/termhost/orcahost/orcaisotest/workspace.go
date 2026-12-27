package orcaisotest

import (
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkspaceRequest invokes a node operation on the disposable checkout.
type WorkspaceRequest func(method string, params orcarttest.Params) (orcarttest.Params, error)

// CheckProjectGroups verifies the wire catalog with identically named projects and cross-project parents.
func CheckProjectGroups(t *testing.T, o *orcarttest.Fake, read func() map[string]proto.Workspace) {
	t.Helper()
	main := orcarttest.Worktree("editor::/code/app", "/code/app", "main")
	main["repo"], main["repoId"], main["isMainWorktree"] = "App", "editor", true
	child := orcarttest.Worktree("editor::/linked", "/linked", "feature")
	child["repo"], child["isPinned"], child["parentWorktreeId"] = "App", true, "viewer::/src/app"
	other := orcarttest.Worktree("viewer::/src/app", "/src/app", "main")
	other["repo"], other["repoId"], other["isMainWorktree"] = "App", "viewer", true
	o.SetWorktrees(child, other, main)
	o.Handle("projectGroup.list", func(orcarttest.Params) any {
		return orcarttest.Params{"groups": []orcarttest.Params{
			{"id": "a", "name": "Tools", "tabOrder": 10},
			{"id": "b", "name": "Tools", "tabOrder": 1},
		}}
	})
	o.Handle("repo.list", func(orcarttest.Params) any {
		return orcarttest.Params{"repos": []orcarttest.Params{
			{"id": "viewer", "projectGroupId": "b"},
			{"id": "editor", "projectGroupId": "a"},
		}}
	})
	rows := read()
	if len(rows) != 3 || rows["viewer::/src/app"].ProjectGroupID != "b" || rows["viewer::/src/app"].ProjectGroupOrder != 1 {
		t.Fatalf("groups with identical names: %+v", rows)
	}
	for _, id := range []string{"editor::/code/app", "editor::/linked"} {
		w := rows[id]
		if w.ProjectGroupID != "a" || w.ProjectGroupName != "Tools" || w.ProjectGroupOrder != 2 || w.ProjectOrder != 1 ||
			w.ProjectPath != "/code/app" || w.ProjectID != "editor" {
			t.Fatalf("project placement lost on the wire: %+v", w)
		}
	}
	if w := rows["editor::/linked"]; w.PinOrder != 1 || w.ParentSourceID != "viewer::/src/app" {
		t.Fatalf("group replaced a pin or parent: %+v", w)
	}
}

// CheckWorkspaceTargets verifies that a rejected instance selector never falls back to a path.
func CheckWorkspaceTargets(t *testing.T, o *orcarttest.Fake, main, child orcarttest.Params, request WorkspaceRequest) {
	t.Helper()
	id, source := child["worktreeId"], main["worktreeId"]
	const key = "wt2:local:child-instance"
	child["identity"] = orcarttest.Params{"executionHostId": "local", "instanceId": "child-instance", "key": key}
	o.SetWorktrees(main, child)
	// Orca refuses because the checkout vanished between lookup and dispatch. No retry against the path.
	for _, method := range []string{"worktree.set", "worktree.rm", "worktree.create"} {
		o.Handle(method, func(orcarttest.Params) any { return orcarttest.Fail{Code: "worktree_not_found"} })
	}
	rename := func() error {
		_, err := request("worktree.rename", orcarttest.Params{"kind": "orca", "workspace_id": id, "name": "App"})
		return err
	}
	if err := rename(); err == nil {
		t.Fatal("refused rename succeeded")
	}
	if _, err := request("worktree.create", orcarttest.Params{"kind": "orca", "workspace_id": source,
		"parent_workspace_id": id, "name": "new", "composer": true}); err == nil {
		t.Fatal("created under a missing parent")
	}
	preview, err := request("worktree.delete", orcarttest.Params{"kind": "orca", "workspace_id": id, "preview": true})
	if err != nil || preview["instance_id"] != "child-instance" || preview["host_id"] != "local" || preview["workspace_id"] != id {
		t.Fatalf("preview: %v %v", preview, err)
	}
	if _, err := request("worktree.delete", orcarttest.Params{"kind": "orca", "workspace_id": id, "preview_token": preview["preview_token"]}); err == nil {
		t.Fatal("refused removal succeeded")
	}
	for method, field := range map[string]string{"worktree.set": "worktree", "worktree.rm": "worktree", "worktree.create": "parentWorktree"} {
		if calls := o.Params(method); len(calls) != 1 || calls[0][field] != "identity:"+key {
			t.Errorf("%s did not target exactly one instance: %v", method, calls)
		}
	}
	child["identity"] = orcarttest.Params{"executionHostId": "ssh:remote", "instanceId": "child-instance", "key": key}
	o.SetWorktrees(main, child)
	if err := rename(); err == nil || o.Count("worktree.set") != 1 {
		t.Fatal("ambiguous local identity reached the runtime")
	}
	o.SetWorktrees(main, child, child)
	if err := rename(); err == nil || o.Count("worktree.set") != 1 {
		t.Fatal("repeated id reached the runtime")
	}
}
