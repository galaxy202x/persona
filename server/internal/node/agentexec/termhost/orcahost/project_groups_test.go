package orcahost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestOrcaProjectGroups(t *testing.T) {
	f := orcarttest.New(t)
	repo := orcarttest.Worktree("app::/app", "/app", "main")
	child := orcarttest.Worktree("linked", "/linked", "feature")
	child["repoId"], child["parentWorktreeId"], child["isPinned"] = "app", "app::/app", true
	folder := orcarttest.Worktree("folder:docs", "/docs", "")
	folder["workspaceKind"], folder["repoId"] = "folder-workspace", "shared"
	remote := orcarttest.Worktree("app::/remote", "/remote", "main")
	remote["hostId"] = "ssh"
	f.SetWorktrees(child, remote, repo, orcarttest.Worktree("lib::/lib", "/lib", "main"), folder,
		orcarttest.Worktree("cli::/cli", "/cli", "main"), orcarttest.Worktree("plain::/plain", "/plain", "main"))
	f.Handle("projectGroup.list", func(orcarttest.Params) any {
		return orcarttest.Params{"groups": []orcarttest.Params{
			{"id": "second", "name": "Tools", "tabOrder": 8},
			{"id": "nested", "name": "Tools", "tabOrder": 10, "parentGroupId": "first"},
			{"id": "first", "name": " Library ", "tabOrder": 2},
			{"id": "other", "name": "Other", "tabOrder": 1, "executionHostId": "ssh"},
		}}
	})
	f.Handle("repo.list", func(orcarttest.Params) any {
		return orcarttest.Params{"repos": []orcarttest.Params{
			{"id": "app", "projectGroupId": "nested", "projectGroupOrder": 9},
			{"id": "lib", "projectGroupId": "nested", "projectGroupOrder": 0},
			{"id": "cli", "projectGroupId": "second"},
			{"id": "shared", "projectGroupId": "second"},
			{"id": "app", "projectGroupId": "second", "connectionId": "ssh"},
			{"id": "plain"},
		}}
	})
	f.Handle("folderWorkspace.list", func(orcarttest.Params) any {
		return orcarttest.Params{"folderWorkspaces": []orcarttest.Params{{"id": "docs", "projectGroupId": "first"}}}
	})
	h := testHost(f)
	h.c.ReadOnly = true
	if _, err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := h.Spaces(t.Context())
	if err != nil || len(got) != 6 {
		t.Fatalf("catalog: %+v %v", got, err)
	}
	for i, want := range []struct {
		id, group, name string
		rank, project   int
	}{
		{"linked", "nested", "Library / Tools", 2, 2},
		{"app::/app", "nested", "Library / Tools", 2, 2},
		{"lib::/lib", "nested", "Library / Tools", 2, 1},
		{"folder:docs", "first", "Library", 1, 1},
		{"cli::/cli", "second", "Tools", 3, 1},
		{"plain::/plain", "", "", 0, 0},
	} {
		s := got[i]
		if s.ID != want.id || s.ProjectGroupID != want.group || s.ProjectGroupName != want.name ||
			s.ProjectGroupOrder != want.rank || s.ProjectOrder != want.project {
			t.Errorf("row %d: %+v, want %+v", i, s, want)
		}
	}
	if !got[0].Pinned || got[0].ParentID != "app::/app" || got[0].ProjectID != "app" || got[3].ProjectID != "shared" {
		t.Errorf("placement changed the target or its lineage: %+v", got)
	}
	for _, m := range []string{"projectGroup.list", "repo.list", "folderWorkspace.list"} {
		if f.Count(m) != 1 {
			t.Errorf("%s: got %d calls for one poll and one catalog", m, f.Count(m))
		}
	}
	if f.Count("repo.show") != 0 || f.Count("worktree.set") != 0 {
		t.Errorf("unexpected call: %v", f.Trace())
	}
	// Group changes must be visible even though no workspace changed.
	f.Handle("projectGroup.list", func(orcarttest.Params) any { return orcarttest.Fail{Code: "method_not_found"} })
	got, err = h.Spaces(t.Context())
	if err != nil || len(got) != 6 || got[0].ProjectGroupID != "" || f.Count("repo.list") != 1 {
		t.Fatalf("an older runtime should keep the flat catalog: %+v %v", got, err)
	}
}

func TestOrcaProjectGroupFallback(t *testing.T) {
	f := orcarttest.New(t)
	f.SetWorktrees(orcarttest.Worktree("app::/app", "/app", "main"))
	h := testHost(f)
	group := orcarttest.Params{"id": "g", "name": "Tools"}
	for _, tt := range []struct {
		name   string
		groups []orcarttest.Params
		repos  any
	}{
		{"unknown parent", []orcarttest.Params{{"id": "g", "name": "Tools", "parentGroupId": "missing"}}, nil},
		{"cycle", []orcarttest.Params{{"id": "g", "name": "Tools", "parentGroupId": "g"}}, nil},
		{"remote group", []orcarttest.Params{{"id": "g", "name": "Tools", "connectionId": "ssh"}}, nil},
		{"duplicate group", []orcarttest.Params{group, group}, nil},
		{"empty group name", []orcarttest.Params{{"id": "g", "name": " "}}, nil},
		{"busy", []orcarttest.Params{group}, orcarttest.Fail{Code: "runtime_busy"}},
		{"hidden", []orcarttest.Params{group}, orcarttest.Params{"repos": []orcarttest.Params{{"id": "app", "projectGroupId": "g", "hiddenAt": 1}}}},
		{"ambiguous", []orcarttest.Params{group}, orcarttest.Params{"repos": []orcarttest.Params{{"id": "app", "projectGroupId": "g"}, {"id": "app"}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.Handle("projectGroup.list", func(orcarttest.Params) any { return orcarttest.Params{"groups": tt.groups} })
			f.Handle("repo.list", func(orcarttest.Params) any {
				if tt.repos != nil {
					return tt.repos
				}
				return orcarttest.Params{"repos": []orcarttest.Params{{"id": "app", "projectGroupId": "g"}}}
			})
			got, err := h.Spaces(t.Context())
			if err != nil || len(got) != 1 || got[0].ProjectID != "app" || got[0].ProjectGroupID != "" ||
				got[0].ProjectGroupName != "" || got[0].ProjectGroupOrder != 0 || got[0].ProjectOrder != 0 {
				t.Fatalf("fallback: %+v %v", got, err)
			}
		})
	}
	if f.Count("folderWorkspace.list") != 0 {
		t.Fatal("queried folders for a catalog without any")
	}
}

func TestOrcaProjectGroupReadsNeverMutate(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true}
	for _, method := range []string{"projectGroup.moveProject", "projectGroup.update", "repo.setHidden", "folderWorkspace.delete"} {
		if err := c.Call(t.Context(), orcart.CallTimeout, method, nil, nil); err == nil || f.Count(method) != 0 {
			t.Errorf("%s allowed on a read-only client", method)
		}
	}
}
