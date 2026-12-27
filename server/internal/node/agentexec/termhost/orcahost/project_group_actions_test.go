package orcahost

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

func managementFixture(t *testing.T) (*orcarttest.Fake, *Host, proto.ProjectGroupsRequest) {
	t.Helper()
	f := orcarttest.New(t)
	w := orcarttest.Worktree("app::/app", "/app", "main")
	w["hostId"], w["worktreeInstanceId"] = "local", "first"
	f.SetWorktrees(w)
	f.Handle("projectGroup.list", func(orcarttest.Params) any {
		return orcarttest.Params{"groups": []orcarttest.Params{{"id": "g", "name": "Design", "createdFrom": "manual", "createdAt": 1}}}
	})
	f.Handle("repo.list", func(orcarttest.Params) any {
		return orcarttest.Params{"repos": []orcarttest.Params{{"id": "app", "kind": "git", "displayName": "App", "path": "/app"}}}
	})
	f.Handle("folderWorkspace.list", func(orcarttest.Params) any {
		return orcarttest.Params{"folderWorkspaces": []orcarttest.Params{}}
	})
	h := testHost(f)
	req := proto.ProjectGroupsRequest{Kind: "orca", WorkspaceID: "app::/app", Op: proto.ProjectGroupOperationList}
	out, err := h.ProjectGroups(t.Context(), req)
	if err != nil || len(out.Groups) != 1 || !out.Groups[0].CanDelete || len(out.Projects) != 1 || out.Revision == "" {
		t.Fatalf("initial group catalog: %+v %v", out, err)
	}
	req.Revision = out.Revision
	return f, h, req
}

func TestOrcaGroupDeleteSafety(t *testing.T) {
	for _, reason := range []string{"child", "archived folder", "hidden project", "remote project", "folder project", "hooks", "disabled hooks", "unknown origin", "linked directory", "ambiguous project"} {
		t.Run(reason, func(t *testing.T) {
			f, h, req := managementFixture(t)
			group := orcarttest.Params{"id": "g", "name": "Design", "createdFrom": "manual"}
			groups := []orcarttest.Params{group}
			project := orcarttest.Params{"id": "app", "kind": "git", "displayName": "App", "path": "/app", "projectGroupId": "g"}
			projects := []orcarttest.Params{project}
			switch reason {
			case "child":
				groups = append(groups, orcarttest.Params{"id": "sub", "name": "Screens", "parentGroupId": "g"})
			case "archived folder":
				f.Handle("folderWorkspace.list", func(orcarttest.Params) any {
					return orcarttest.Params{"folderWorkspaces": []orcarttest.Params{{"id": "f", "projectGroupId": "g", "isArchived": true}}}
				})
			case "hidden project":
				project["hiddenAt"] = 5
			case "remote project":
				project["executionHostId"] = "ssh"
			case "folder project":
				project["kind"] = "folder"
			case "hooks":
				group["hookSettings"] = orcarttest.Params{"mode": "override"}
			case "disabled hooks":
				group["hookSettings"] = orcarttest.Params{"mode": "auto"}
			case "unknown origin":
				group["createdFrom"] = "other"
			case "linked directory":
				group["parentPath"] = "/docs"
			case "ambiguous project":
				projects = append(projects, project)
			}
			f.Handle("projectGroup.list", func(orcarttest.Params) any { return orcarttest.Params{"groups": groups} })
			f.Handle("repo.list", func(orcarttest.Params) any { return orcarttest.Params{"repos": projects} })
			current, err := h.ProjectGroups(t.Context(), req)
			if err != nil || len(current.Groups) == 0 || current.Groups[0].CanDelete {
				t.Fatalf("expected protected group: %+v %v", current, err)
			}
			req.Revision, req.Op, req.GroupID, req.Confirm = current.Revision, proto.ProjectGroupOperationDelete, "g", true
			if _, err := h.ProjectGroups(t.Context(), req); err == nil || f.Count("projectGroup.delete") != 0 {
				t.Fatalf("delete not blocked: %v %v", err, f.Trace())
			}
		})
	}
}

func TestOrcaGroupRejectsUnverifiedChanges(t *testing.T) {
	for _, reason := range []string{"confirm", "unknown destination", "unknown source", "unknown parent", "stale group",
		"replaced checkout", "missing list", "partial list", "remote", "duplicate", "unsupported", "ambiguous group"} {
		t.Run(reason, func(t *testing.T) {
			f, h, req := managementFixture(t)
			req.Op, req.GroupID, req.Confirm = proto.ProjectGroupOperationDelete, "g", true
			switch reason {
			case "confirm":
				req.Confirm = false
			case "unknown destination", "unknown source":
				req.Op, req.ProjectID, req.Confirm = proto.ProjectGroupOperationMove, "app", false
				if reason == "unknown destination" {
					req.GroupID = "missing"
				} else {
					req.ProjectID = "missing"
				}
			case "unknown parent":
				req.Op, req.GroupID, req.Confirm, req.ParentID, req.Name = proto.ProjectGroupOperationCreate, "", false, "missing", "New"
			case "missing list":
				f.Handle("folderWorkspace.list", func(orcarttest.Params) any { return orcarttest.Params{} })
			case "partial list":
				f.Handle("repo.list", func(orcarttest.Params) any { return orcarttest.Params{"repos": []any{}, "truncated": true} })
			case "remote", "duplicate", "replaced checkout":
				w := orcarttest.Worktree("app::/app", "/app", "main")
				w["hostId"], w["worktreeInstanceId"] = "local", "replacement"
				if reason == "remote" {
					w["hostId"] = "ssh"
				}
				f.SetWorktrees(w)
				if reason == "duplicate" {
					f.SetWorktrees(w, w)
				}
			case "unsupported":
				f.Handle("projectGroup.list", func(orcarttest.Params) any { return orcarttest.Fail{Code: "method_not_found"} })
			case "stale group", "ambiguous group":
				f.Handle("projectGroup.list", func(orcarttest.Params) any {
					group := orcarttest.Params{"id": "g", "name": "Design", "createdFrom": "manual", "createdAt": 2}
					rows := []orcarttest.Params{group}
					if reason == "ambiguous group" {
						rows = append(rows, group)
					}
					return orcarttest.Params{"groups": rows}
				})
			}
			_, err := h.ProjectGroups(t.Context(), req)
			if err == nil || len(f.Trace("projectGroup.delete", "projectGroup.moveProject", "projectGroup.create")) != 0 {
				t.Fatalf("unverified change: %v %v", err, f.Trace())
			}
		})
	}
}

func TestOrcaGroupWriteNeedsReceiptAndFreshRead(t *testing.T) {
	for _, reason := range []string{"lost", "wrong id", "stale catalog", "read failed", "unauthorized"} {
		t.Run(reason, func(t *testing.T) {
			f, h, req := managementFixture(t)
			req.Op, req.GroupID, req.Name = proto.ProjectGroupOperationRename, "g", "Updated"
			f.Handle("projectGroup.update", func(orcarttest.Params) any {
				id := "g"
				switch reason {
				case "lost":
					return orcarttest.Lose()
				case "unauthorized":
					return orcarttest.Fail{Code: "unauthorized"}
				case "wrong id":
					id = "other"
				case "read failed":
					f.Handle("repo.list", func(orcarttest.Params) any { return orcarttest.Fail{Code: "runtime_busy"} })
				}
				return orcarttest.Params{"group": orcarttest.Params{"id": id, "name": "Updated"}}
			})
			if _, err := h.ProjectGroups(t.Context(), req); err == nil || err.Error() != composerError(t.Context(), "group_unconfirmed").Error() ||
				f.Count("projectGroup.update") != 1 {
				t.Fatalf("uncertain rename: %v %v", err, f.Trace())
			}
		})
	}
}

func TestOrcaGroupSerializesEdits(t *testing.T) {
	f, h, req := managementFixture(t)
	req.Op, req.GroupID, req.Name = proto.ProjectGroupOperationRename, "g", "Updated"
	// New activity alone does not invalidate the group catalog.
	f.Handle("projectGroup.list", func(orcarttest.Params) any {
		return orcarttest.Params{"groups": []orcarttest.Params{{"id": "g", "name": "Design", "createdFrom": "manual", "createdAt": 1, "updatedAt": 2, "isCollapsed": true}}}
	})
	f.Handle("projectGroup.update", func(orcarttest.Params) any {
		updated := orcarttest.Params{"id": "g", "name": "Updated", "createdFrom": "manual", "createdAt": 1}
		f.Handle("projectGroup.list", func(orcarttest.Params) any {
			return orcarttest.Params{"groups": []orcarttest.Params{updated}}
		})
		return orcarttest.Params{"group": updated}
	})
	var wg sync.WaitGroup
	var errs [2]error
	for i := range errs {
		wg.Go(func() { _, errs[i] = h.ProjectGroups(t.Context(), req) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || f.Count("projectGroup.update") != 1 {
		t.Fatalf("expected one edit and one stale refusal: %v %v", errs, f.Trace())
	}
}

func TestOrcaGroupStandaloneFolderAnchor(t *testing.T) {
	f, h, req := managementFixture(t)
	w := folderRow()
	w["identity"] = orcarttest.Params{"key": "folder:notes", "executionHostId": "local"}
	f.SetWorktrees(w)
	req.WorkspaceID, req.Revision = "folder:notes", ""
	for _, tt := range []struct {
		name          string
		rows          []orcarttest.Params
		ok, canDelete bool
	}{
		{"nil list", nil, false, false},
		{"missing folder", []orcarttest.Params{}, false, false},
		{"different path", []orcarttest.Params{{"id": "notes", "folderPath": "/other"}}, false, false},
		{"duplicate", []orcarttest.Params{{"id": "notes", "folderPath": "/notes"}, {"id": "notes", "folderPath": "/notes"}}, false, false},
		{"reused ID", []orcarttest.Params{{"id": "notes", "folderPath": "/notes"}, {"id": "notes", "folderPath": "/other"}}, false, false},
		{"unknown membership", []orcarttest.Params{{"id": "notes", "folderPath": "/notes"}}, true, false},
		{"explicitly ungrouped", []orcarttest.Params{{"id": "notes", "folderPath": "/notes", "projectGroupId": ""}}, true, true},
		{"member", []orcarttest.Params{{"id": "notes", "folderPath": "/notes", "projectGroupId": "g"}}, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.Handle("folderWorkspace.list", func(orcarttest.Params) any {
				return orcarttest.Params{"folderWorkspaces": tt.rows}
			})
			got, err := h.ProjectGroups(t.Context(), req)
			if (err == nil) != tt.ok || tt.ok && (len(got.Groups) != 1 || got.Groups[0].CanDelete != tt.canDelete) {
				t.Fatalf("folder catalog %+v %v", got, err)
			}
		})
	}
}

func TestOrcaGroupCanceledWriter(t *testing.T) {
	f, h, req := managementFixture(t)
	h.groupWrites <- struct{}{}
	defer func() { <-h.groupWrites }()
	if _, err := h.ProjectGroups(t.Context(), req); err != nil {
		t.Fatalf("a writer should not block a read: %v", err)
	}
	req.Op, req.GroupID, req.Confirm = proto.ProjectGroupOperationDelete, "g", true
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.ProjectGroups(ctx, req); !errors.Is(err, context.Canceled) || f.Count("projectGroup.delete") != 0 {
		t.Fatalf("waiting writer: %v %v", err, f.Trace())
	}
}
