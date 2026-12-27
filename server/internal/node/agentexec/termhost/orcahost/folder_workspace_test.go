package orcahost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func folderRow() orcarttest.Params {
	row := orcarttest.Worktree("folder:notes", "/notes", "")
	row["workspaceKind"], row["hostId"] = "folder-workspace", "local"
	return row
}

func TestOrcaRenameStandaloneFolder(t *testing.T) {
	f := orcarttest.New(t)
	f.SetStatus(orcarttest.Params{"capabilities": []string{"folder-workspace.unique-id-mutation.v1"}})
	project := orcarttest.Worktree("folder::/work", "/work", "")
	project["workspaceKind"], project["hostId"] = "folder", "local"
	folder := folderRow()
	// Folder identity is checked by folderWorkspace.update. A Git instance is not required.
	folder["identity"] = orcarttest.Params{"key": "folder:notes", "executionHostId": "local"}
	f.SetWorktrees(folder, project)
	f.Handle("folderWorkspace.update", func(orcarttest.Params) any {
		return orcarttest.Params{"folderWorkspace": orcarttest.Params{"id": "notes", "name": "Research"}}
	})
	h := testHost(f)
	if err := h.RenameSpace(t.Context(), "folder:notes", "Research"); err != nil {
		t.Fatal(err)
	}
	if calls := f.Trace(); len(calls) != 1 ||
		calls[0] != `folderWorkspace.update {"folderWorkspaceId":"notes","requireUniqueId":true,"updates":{"name":"Research"}}` {
		t.Fatalf("folder mutation: %v", calls)
	}
	if err := h.RenameSpace(t.Context(), "folder::/work", "Plan"); err != nil {
		t.Fatal(err)
	}
	if calls := f.Trace("worktree.set"); len(calls) != 1 || calls[0] != `worktree.set {"displayName":"Plan","worktree":"id:folder::/work"}` {
		t.Fatalf("folder project worktree: %v", calls)
	}
}

func TestOrcaFolderProjectIsNotAStandaloneFolder(t *testing.T) {
	f := orcarttest.New(t)
	project := orcarttest.Worktree("folder::/work", "/work", "")
	project["workspaceKind"], project["hostId"] = "folder", "local"
	f.SetWorktrees(project, folderRow())
	f.Handle("projectGroup.list", func(orcarttest.Params) any {
		return orcarttest.Params{"groups": []orcarttest.Params{{"id": "a", "name": "Work"}, {"id": "b", "name": "Personal"}}}
	})
	f.Handle("repo.list", func(orcarttest.Params) any {
		return orcarttest.Params{"repos": []orcarttest.Params{{"id": "folder", "projectGroupId": "a"}}}
	})
	f.Handle("folderWorkspace.list", func(orcarttest.Params) any {
		return orcarttest.Params{"folderWorkspaces": []orcarttest.Params{{"id": "notes", "projectGroupId": "b"}}}
	})
	spaces, err := testHost(f).Spaces(t.Context())
	if err != nil || len(spaces) != 2 || spaces[0].ProjectGroupID != "a" || spaces[1].ProjectGroupID != "b" {
		t.Fatalf("project and folder placement: %+v %v", spaces, err)
	}
}

func TestOrcaRenameFolderRefusals(t *testing.T) {
	for _, scenario := range []string{"remote", "duplicate", "removing", "wrong kind", "old runtime", "no method", "wrong receipt", "lost receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := orcarttest.New(t)
			folder := folderRow()
			rows := []orcarttest.Params{folder}
			caps := []string{"folder-workspace.unique-id-mutation.v1"}
			var reply any
			switch scenario {
			case "remote":
				folder["hostId"] = "ssh"
			case "duplicate":
				rows = append(rows, folderRow())
			case "removing":
				folder["removing"] = true
			case "wrong kind":
				folder["workspaceKind"] = "git"
			case "old runtime":
				caps = nil
			case "no method":
				reply = orcarttest.Fail{Code: "method_not_found"}
			case "wrong receipt":
				reply = orcarttest.Params{"folderWorkspace": orcarttest.Params{"id": "other", "name": "Research"}}
			case "lost receipt":
				reply = orcarttest.Lose()
			}
			f.SetWorktrees(rows...)
			f.SetStatus(orcarttest.Params{"capabilities": caps})
			f.Handle("folderWorkspace.update", func(orcarttest.Params) any { return reply })
			ctx := i18n.With(t.Context(), i18n.En)
			err := testHost(f).RenameSpace(ctx, "folder:notes", "Research")
			if err == nil {
				t.Fatal("rename reported success")
			}
			if (scenario == "old runtime" || scenario == "no method") && err.Error() != i18n.T(i18n.En, "worktree-composer.update_folder_rename") {
				t.Errorf("update guidance: %v", err)
			}
			want := 0
			if reply != nil {
				want = 1
			}
			if f.Count("folderWorkspace.update") != want || f.Count("worktree.set") != 0 {
				t.Errorf("unexpected rename attempts: %v", f.Trace())
			}
		})
	}
}

func TestOrcaFolderParentLineage(t *testing.T) {
	f := orcarttest.New(t)
	linked := orcarttest.Worktree("app::/linked", "/linked", "review")
	linked["hostId"], linked["worktreeInstanceId"] = "local", "checkout"
	link := orcarttest.Params{"parentWorkspaceKey": "folder:notes", "parentInstanceId": "notes", "childInstanceId": "checkout"}
	linked["workspaceLineage"] = link
	f.SetWorktrees(linked, folderRow())
	h := testHost(f)
	catalog, err := h.Spaces(t.Context())
	if err != nil || len(catalog) != 2 || catalog[0].ParentID != "folder:notes" {
		t.Fatalf("catalog: %+v %v", catalog, err)
	}
	snapshot, err := h.Snapshot(t.Context())
	if err != nil || len(snapshot.Spaces) != 2 || snapshot.Spaces[0].ParentID != "folder:notes" {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	b := &Bridge{c: h.c}
	tree, err := b.chatWorktree(t.Context(), "/linked")
	if err != nil || tree == nil || bookEntry("chat", "claude", "", *tree, 0).Parent != "folder:notes" {
		t.Fatalf("chat: %+v %v", tree, err)
	}
	check := func(label, want string, folders ...orcarttest.Params) {
		t.Helper()
		f.SetWorktrees(append([]orcarttest.Params{linked}, folders...)...)
		got, _, _, err := displayWorktrees(t.Context(), h.c, "")
		if err != nil || len(got) == 0 || got[0].ParentWorktreeID != want {
			t.Fatalf("%s: %+v %v", label, got, err)
		}
	}
	check("absent", "")
	check("ambiguous", "", folderRow(), folderRow())
	remote := folderRow()
	remote["hostId"] = "ssh"
	check("remote", "", remote)
	linked["parentWorktreeId"] = "app::/main"
	check("explicit Git parent", "app::/main", folderRow())
	delete(linked, "parentWorktreeId")
	link["parentInstanceId"] = "previous"
	check("replaced folder", "", folderRow())
	link["parentInstanceId"], link["childInstanceId"] = "notes", "previous"
	check("replaced checkout", "", folderRow())
}
