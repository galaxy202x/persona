//go:build orcaiso

package orcahost

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/proto"
)

// Run only on the throwaway Orca profile. Verify native receipts, the ordinary
// workspace picker and the checkout after dissolving a group with one project.
func TestOrcaIsolatedProjectGroupLifecycle(t *testing.T) {
	o := orcaisotest.Start(t)
	h := New(o.Client, nil)
	ctx := orcaisotest.Context(t)
	var result proto.ProjectGroupsResult
	run := func(req proto.ProjectGroupsRequest) proto.ProjectGroupID {
		t.Helper()
		req.Kind, req.WorkspaceID, req.Revision = "orca", proto.ProjectGroupWorkspaceID(o.Space), result.Revision
		next, err := h.ProjectGroups(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", req.Op, err)
		}
		if next.Revision == "" || next.Revision == result.Revision || next.Groups == nil || next.Projects == nil {
			t.Fatalf("%s returned no fresh catalog: %+v", req.Op, next)
		}
		result = next
		return result.ChangedGroupID
	}
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationList})
	repo, _, _ := strings.Cut(o.Space, "::")
	project := proto.WorkspaceProjectID(repo)
	parent := run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationCreate, Name: "Design"})
	nested := run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationCreate, Name: "Pages", ParentID: parent})
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationRename, Name: "Library", GroupID: nested})
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationMove, ProjectID: project, GroupID: nested})
	if len(result.Groups) != 2 || result.Groups[0].CanDelete || !result.Groups[1].CanDelete ||
		result.Groups[1].ProjectCount != 1 || result.Groups[1].Path != "Design / Library" {
		t.Fatalf("group placement: %+v", result)
	}
	spaces, err := h.Spaces(ctx)
	if err != nil || len(spaces) != 1 || spaces[0].ProjectGroupID != string(nested) || spaces[0].ProjectGroupName != "Design / Library" {
		t.Fatalf("workspace catalog: %+v %v", spaces, err)
	}
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationDelete, GroupID: nested, Confirm: true})
	if len(result.Projects) != 1 || result.Projects[0].GroupID != "" || result.Projects[0].ID != project {
		t.Fatalf("expected the same ungrouped project: %+v", result)
	}
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationMove, ProjectID: project, GroupID: parent})
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationUngroup, ProjectID: project})
	run(proto.ProjectGroupsRequest{Op: proto.ProjectGroupOperationDelete, GroupID: parent, Confirm: true})
	if len(result.Groups) != 0 || !strings.Contains(o.Git(t, o.Repo, "branch", "--list", "main"), "main") {
		t.Fatalf("unrelated checkout changed or group remained: %+v", result)
	}
}
