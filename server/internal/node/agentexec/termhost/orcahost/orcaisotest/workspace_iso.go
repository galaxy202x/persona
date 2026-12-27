//go:build orcaiso

package orcaisotest

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// CheckGroupedWorktree uses Orca's own group and a real Git checkout to exercise the same operations as
// the worktree picker, including the preview and the subsequent catalog refresh.
func (o *Runtime) CheckGroupedWorktree(t *testing.T, request WorkspaceRequest, read func() map[string]proto.Workspace) {
	t.Helper()
	ctx := Context(t)
	var created struct {
		Group struct {
			ID string `json:"id"`
		} `json:"group"`
	}
	if err := o.Client.Call(ctx, orcart.CallTimeout, "projectGroup.create", map[string]string{"name": "Design"}, &created); err != nil {
		var rpcErr *orcart.Error
		if errors.As(err, &rpcErr) && rpcErr.Code == "method_not_found" {
			t.Skip("Orca does not have project groups")
		}
		t.Fatal(err)
	}
	repo, _, ok := strings.Cut(o.Space, "::")
	if !ok || created.Group.ID == "" {
		t.Fatal("missing project or group")
	}
	move := struct {
		Repo  string `json:"repo"`
		Group string `json:"groupId"`
		Order int    `json:"order"`
	}{Repo: "id:" + repo, Group: created.Group.ID}
	if err := o.Client.Call(ctx, orcart.CallTimeout, "projectGroup.moveProject", move, nil); err != nil {
		t.Fatal(err)
	}
	result, err := request("worktree.create", orcarttest.Params{"kind": "orca", "workspace_id": o.Space,
		"composer": true, "name": "isolation", "branch_override": "isolation", "base_ref": "main"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	id, _ := result["workspace_id"].(string)
	if _, err := request("worktree.rename", orcarttest.Params{"kind": "orca", "workspace_id": id, "name": "Review"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	rows := read()
	child := rows[id]
	if child.ProjectGroupID != proto.ProjectGroupID(created.Group.ID) || child.ProjectGroupName != "Design" || child.ProjectOrder != 1 ||
		child.ParentSourceID != o.Space || child.Title != "Review" || rows[o.Space].ProjectGroupID != child.ProjectGroupID {
		t.Fatalf("grouped main and child: %+v", rows)
	}
	preview, err := request("worktree.delete", orcarttest.Params{"kind": "orca", "workspace_id": id, "preview": true})
	if instance, _ := preview["instance_id"].(string); err != nil || instance == "" {
		t.Fatalf("preview: %v %v", preview, err)
	}
	removed, err := request("worktree.delete", orcarttest.Params{"kind": "orca", "workspace_id": id, "preview_token": preview["preview_token"]})
	if err != nil || removed["removed"] != true {
		t.Fatalf("delete: %v %v", removed, err)
	}
	if after := read(); after[id].SourceID != "" || after[o.Space].ProjectGroupID != child.ProjectGroupID ||
		!strings.Contains(o.Git(t, o.Repo, "branch", "--list", "isolation"), "isolation") {
		t.Fatalf("wanted only the child checkout removed: %+v", after)
	}
	// Go through the node RPC, including its locale and action validation. A stale
	// confirmation must not dissolve the renamed group or change the main checkout.
	groups := func(op string, fields orcarttest.Params) (orcarttest.Params, error) {
		fields["kind"], fields["workspace_id"], fields["op"], fields["locale"] = "orca", o.Space, op, "en"
		return request("worktree.project_groups", fields)
	}
	list, err := groups("list", orcarttest.Params{})
	if err != nil || list["revision"] == nil {
		t.Fatalf("list groups: %v %v", list, err)
	}
	renamed, err := groups("rename", orcarttest.Params{"group_id": created.Group.ID, "name": "  Studio  ", "revision": list["revision"]})
	if err != nil || renamed["changed_group_id"] != created.Group.ID || read()[o.Space].ProjectGroupName != "Studio" {
		t.Fatalf("rename group: %v %v", renamed, err)
	}
	confirmation := orcarttest.Params{"group_id": created.Group.ID, "revision": list["revision"], "confirm": true}
	if _, err := groups("delete", confirmation); err == nil || read()[o.Space].ProjectGroupName != "Studio" {
		t.Fatal("stale confirmation changed group membership")
	}
	confirmation["revision"] = renamed["revision"]
	if _, err := groups("delete", confirmation); err != nil {
		t.Fatal(err)
	}
	if main := read()[o.Space]; main.ProjectID != repo || main.ProjectGroupID != "" || main.Cwd != o.Repo {
		t.Fatalf("expected the original ungrouped checkout: %+v", main)
	}
}
