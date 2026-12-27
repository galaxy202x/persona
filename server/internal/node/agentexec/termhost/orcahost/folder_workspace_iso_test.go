//go:build orcaiso

package orcahost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
)

// A real folder workspace, a different Git project and a checkout created under the folder.
// All three live in the test runtime's throwaway profile.
func TestOrcaIsolatedFolderWorkspace(t *testing.T) {
	o := orcaisotest.Start(t)
	ctx := orcaisotest.Context(t)
	st, err := o.Client.Probe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Has("folder-workspace.unique-id-mutation.v1") || !st.Has("worktree.set.folder-parent.v1") {
		t.Skip("Orca does not support unique folder changes and folder parents")
	}
	var created struct {
		Group projectGroup `json:"group"`
	}
	if err := o.Client.Call(ctx, orcart.CallTimeout, "projectGroup.create", map[string]any{"name": "Design"}, &created); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(o.Root, "notes")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var folder struct {
		Workspace sidebarRow `json:"folderWorkspace"`
	}
	params := map[string]any{"projectGroupId": created.Group.ID, "name": "Notes", "folderPath": dir}
	if err := o.Client.Call(ctx, orcart.CallTimeout, "folderWorkspace.create", params, &folder); err != nil {
		t.Fatal(err)
	}
	h := New(o.Client, nil)
	parentID := "folder:" + folder.Workspace.ID
	if err := h.RenameSpace(ctx, parentID, "Research"); err != nil {
		t.Fatal(err)
	}
	repo, _, _ := strings.Cut(o.Space, "::")
	req := worktreeCreateParams{Repo: "id:" + repo, RepoHostID: "local", Name: "review", BaseBranch: "main",
		SetupDecision: "inherit", ParentWorktree: "id:" + parentID, MatchFolderWorkspaces: true}
	var result struct {
		Worktree orcart.CreatedWorktree `json:"worktree"`
	}
	if err := o.Client.Call(ctx, orcart.WorktreeTimeout, "worktree.create", req, &result); err != nil {
		t.Fatal(err)
	}
	rows, err := h.Spaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var renamed, nested bool
	for _, s := range rows {
		switch s.ID {
		case parentID:
			renamed = s.DisplayName == "Research" && s.Cwd == dir && s.ProjectGroupName == "Design"
		case result.Worktree.ID:
			nested = s.ParentID == parentID && s.ProjectID == repo
		}
	}
	if !renamed || !nested {
		t.Fatalf("expected a renamed folder with a linked checkout, got %+v", rows)
	}
}
