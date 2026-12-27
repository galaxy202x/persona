package orcahost

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// A separate management read includes empty groups, hidden project memberships and
// archived folders. None of those can be inferred from a list of active worktrees.
type groupInventory struct {
	Groups  []projectGroup  `json:"groups"`
	Repos   []projectMember `json:"repos"`
	Folders []groupFolder   `json:"folderWorkspaces"`
}

type groupFolder struct {
	sidebarRow
	Group   *string `json:"projectGroupId"`
	Path    string  `json:"folderPath"`
	Created int64   `json:"createdAt"`
}

type groupCatalog struct {
	proto.ProjectGroupsResult
	runtime string
}

func (h *Host) readGroupCatalog(ctx context.Context, id proto.ProjectGroupWorkspaceID) (groupCatalog, error) {
	trees, err := composerCatalog(ctx, h)
	if err != nil {
		return groupCatalog{}, RuntimeError(err)
	}
	w, err := uniqueLocalWorkspace(ctx, trees, string(id))
	if err != nil {
		return groupCatalog{}, err
	}
	if w.HostID != "local" || w.Removing {
		return groupCatalog{}, composerError(ctx, "identity_unavailable")
	}
	if standaloneFolder(w.WorktreeID) {
		// Standalone folders have no Git instance selector. The folder inventory
		// below must still confirm a unique, local ID and the same path.
		if localFolderID(w) == "" {
			return groupCatalog{}, composerError(ctx, "identity_unavailable")
		}
	} else if w.InstanceID == "" {
		return groupCatalog{}, composerError(ctx, "identity_unavailable")
	} else if _, err := mutationSelector(ctx, w); err != nil {
		return groupCatalog{}, err
	}
	runtimeID := h.c.RuntimeID()
	var inventory groupInventory
	for _, method := range []string{"projectGroup.list", "repo.list", "folderWorkspace.list"} {
		var params struct {
			DeferIcons bool `json:"deferInlineIcons,omitempty"`
		}
		params.DeferIcons = method == "repo.list"
		var reply struct {
			groupInventory
			Truncated bool `json:"truncated"`
			Unchanged bool `json:"unchanged"`
			Total     *int `json:"totalCount"`
		}
		if err := h.c.Call(ctx, orcart.ListTimeout, method, params, &reply); err != nil {
			if orcaNoMethod(err) {
				return groupCatalog{}, composerError(ctx, "group_unsupported")
			}
			return groupCatalog{}, RuntimeError(err)
		}
		if runtimeID == "" || runtimeID != h.c.RuntimeID() {
			return groupCatalog{}, composerError(ctx, "group_changed")
		}
		var n int
		switch method {
		case "projectGroup.list":
			inventory.Groups, n = reply.Groups, len(reply.Groups)
		case "repo.list":
			inventory.Repos, n = reply.Repos, len(reply.Repos)
		case "folderWorkspace.list":
			inventory.Folders, n = reply.Folders, len(reply.Folders)
		}
		if reply.Truncated || reply.Unchanged || reply.Total != nil && *reply.Total != n {
			return groupCatalog{}, composerError(ctx, "catalog_incomplete")
		}
	}
	if inventory.Groups == nil || inventory.Repos == nil || inventory.Folders == nil {
		return groupCatalog{}, composerError(ctx, "catalog_incomplete")
	}
	return inventory.catalog(ctx, w, runtimeID)
}

// On deletion Orca recursively removes child groups and standalone folders. Only
// manual groups with ordinary visible Git projects may be dissolved from Persona.
// Group hooks and group-linked directories also belong to Orca and must be preserved.
func (inv groupInventory) catalog(ctx context.Context, w Worktree, runtimeID string) (groupCatalog, error) {
	blocked := map[string]bool{}
	groupCount := map[string]int{}
	for _, g := range inv.Groups {
		groupCount[g.ID]++
		blocked[g.Parent] = true
	}
	folder := localFolderID(w)
	folderMatches := 0
	foldersKnown := true
	for _, f := range inv.Folders {
		if f.Group == nil {
			// A missing membership is not proof that the folder is ungrouped.
			foldersKnown = false
		} else {
			blocked[*f.Group] = true
		}
		if folder != "" && f.ID == folder {
			if !f.local() || f.Path != w.Path {
				return groupCatalog{}, composerError(ctx, "identity_unavailable")
			}
			folderMatches++
		}
	}
	if folder != "" && folderMatches != 1 {
		return groupCatalog{}, composerError(ctx, "identity_unavailable")
	}
	var local []projectGroup
	for _, g := range inv.Groups {
		if groupCount[g.ID] == 1 && g.local() && g.Origin != "thread-home" {
			local = append(local, g)
		}
	}
	labels := rankedGroups(local)
	counts := map[string]int{}
	for _, p := range inv.Repos {
		counts[p.ID]++
	}
	out := groupCatalog{runtime: runtimeID}
	out.Groups = make([]proto.WorkspaceProjectGroup, len(labels))
	out.Projects = []proto.WorkspaceProjectEntry{}
	sortProjectMembers(inv.Repos)
	members := map[string]int{}
	for _, p := range inv.Repos {
		visible := p.local() && counts[p.ID] == 1 && strings.TrimSpace(p.Name) != "" && p.Path != ""
		if !visible || p.Kind != "git" {
			blocked[p.Group] = true
		}
		if !visible || p.Group != "" && labels[p.Group].rank == 0 {
			continue
		}
		members[p.Group]++
		out.Projects = append(out.Projects, proto.WorkspaceProjectEntry{ID: proto.WorkspaceProjectID(p.ID),
			Name: p.Name, Path: p.Path, GroupID: proto.ProjectGroupID(p.Group)})
	}
	for _, g := range local {
		label, ok := labels[g.ID]
		if !ok { // An ambiguous or cyclic path is not a mutation target.
			continue
		}
		out.Groups[label.rank-1] = proto.WorkspaceProjectGroup{ID: proto.ProjectGroupID(g.ID),
			Name: strings.TrimSpace(g.Name), Path: label.name, ParentID: proto.ProjectGroupID(g.Parent),
			ProjectCount: members[g.ID], CanDelete: foldersKnown && !blocked[g.ID] && g.Hooks == nil && g.ParentPath == "" && g.Origin == "manual"}
	}
	slices.SortStableFunc(out.Projects, func(a, b proto.WorkspaceProjectEntry) int {
		return cmp.Compare(labels[string(a.GroupID)].rank, labels[string(b.GroupID)].rank)
	})

	// Bind writes to the selected workspace instance and this runtime. The only
	// folder fields in the digest are identity and membership, never activity.
	slices.SortFunc(inv.Folders, func(a, b groupFolder) int { return cmp.Compare(a.ID, b.ID) })
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	if err := enc.Encode([]string{runtimeID, w.WorktreeID, w.InstanceID, w.Path, w.RepoID}); err != nil {
		return groupCatalog{}, err
	}
	if err := enc.Encode(inv); err != nil {
		return groupCatalog{}, err
	}
	out.Revision = hex.EncodeToString(hash.Sum(nil))
	return out, nil
}

func (c groupCatalog) group(id proto.ProjectGroupID) (proto.WorkspaceProjectGroup, bool) {
	for _, g := range c.Groups {
		if g.ID == id {
			return g, true
		}
	}
	return proto.WorkspaceProjectGroup{}, false
}

func (c groupCatalog) project(id proto.WorkspaceProjectID) (proto.WorkspaceProjectEntry, bool) {
	for _, p := range c.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return proto.WorkspaceProjectEntry{}, false
}
