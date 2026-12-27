package orcahost

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
)

// Only identity, placement and visibility are needed from Orca's sidebar lists.
// A desktop runtime may also know about repositories on a connected computer.
type sidebarRow struct {
	ID              string   `json:"id"`
	ExecutionHostID string   `json:"executionHostId"`
	ConnectionID    string   `json:"connectionId"`
	HiddenAt        *float64 `json:"hiddenAt"`
}

func (r sidebarRow) local() bool {
	return strings.TrimSpace(r.ID) != "" && r.HiddenAt == nil && r.ConnectionID == "" &&
		(r.ExecutionHostID == "" || r.ExecutionHostID == "local")
}

type projectGroup struct {
	sidebarRow
	Name       string    `json:"name"`
	Parent     string    `json:"parentGroupId"`
	Order      float64   `json:"tabOrder"`
	Created    int64     `json:"createdAt"`
	Origin     string    `json:"createdFrom"`
	ParentPath string    `json:"parentPath"`
	Hooks      *struct{} `json:"hookSettings"` // Presence matters for deletion. Never collect the scripts.
}

type projectMember struct {
	sidebarRow
	Group string   `json:"projectGroupId"`
	Order *float64 `json:"projectGroupOrder"`
	Name  string   `json:"displayName"`
	Path  string   `json:"path"`
	Kind  string   `json:"kind"`
	Added int64    `json:"addedAt"`
}

func sortProjectMembers(rows []projectMember) {
	// Orca falls back to the repository's position in the list in steps of 1000.
	for i := range rows {
		if rows[i].Order == nil {
			fallback := float64(i * 1000)
			rows[i].Order = &fallback
		}
	}
	slices.SortStableFunc(rows, func(a, b projectMember) int { return cmp.Compare(*a.Order, *b.Order) })
}

// placeProjects annotates the workspace catalog only. It leaves worktree.ps order (including pins),
// lineage and action targets intact. These optional reads share a short budget and never run on the
// per-second terminal or chat polls. An older or busy runtime still gets its usual flat catalog.
func (h *Host) placeProjects(ctx context.Context, spaces []host.Space) {
	projects, folders := map[string][]int{}, map[string][]int{}
	for i, s := range spaces {
		if standaloneFolder(s.ID) && folderKind(s.WorkspaceKind) {
			// Folder workspaces share a synthetic repoId. Their own ids are unambiguous.
			id := strings.TrimPrefix(s.ID, "folder:")
			folders[id] = append(folders[id], i)
		} else if s.ProjectID != "" {
			projects[s.ProjectID] = append(projects[s.ProjectID], i)
		}
	}
	if len(projects)+len(folders) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var reply struct {
		Groups []projectGroup `json:"groups"`
	}
	if err := h.c.Call(ctx, orcart.ListTimeout, "projectGroup.list", nil, &reply); err != nil || len(reply.Groups) == 0 {
		return
	}
	groups := rankedGroups(reply.Groups)
	next := map[string]int{}
	place := func(rows []projectMember, targets map[string][]int) {
		counts := map[string]int{}
		for _, row := range rows {
			if row.local() {
				counts[row.ID]++
			}
		}
		for _, row := range rows {
			group, ok := groups[row.Group]
			if !ok || !row.local() || counts[row.ID] != 1 || len(targets[row.ID]) == 0 {
				continue
			}
			next[row.Group]++
			for _, i := range targets[row.ID] {
				s := &spaces[i]
				s.ProjectGroupID, s.ProjectGroupName = row.Group, group.name
				s.ProjectGroupOrder, s.ProjectOrder = group.rank, next[row.Group]
			}
		}
	}
	if len(projects) > 0 {
		var repos struct {
			Repos []projectMember `json:"repos"`
		}
		params := struct {
			DeferInlineIcons bool `json:"deferInlineIcons"`
		}{true}
		if err := h.c.Call(ctx, orcart.ListTimeout, "repo.list", params, &repos); err == nil {
			sortProjectMembers(repos.Repos)
			place(repos.Repos, projects)
		}
	}
	if len(folders) > 0 {
		var list struct {
			Folders []projectMember `json:"folderWorkspaces"`
		}
		if err := h.c.Call(ctx, orcart.ListTimeout, "folderWorkspace.list", nil, &list); err == nil {
			// Orca already lists the group's standalone folders in their sidebar order.
			place(list.Folders, folders)
		}
	}
}

type groupLabel struct {
	name string
	rank int
}

// rankedGroups walks from the roots in tab order. Only unique local groups with a complete
// ancestry get a label. A missing parent or a cycle therefore cannot create a misleading path.
func rankedGroups(groups []projectGroup) map[string]groupLabel {
	slices.SortStableFunc(groups, func(a, b projectGroup) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.Name, b.Name))
	})
	children := map[string][]projectGroup{}
	counts := map[string]int{}
	for _, g := range groups {
		if g.local() {
			counts[g.ID]++
			children[g.Parent] = append(children[g.Parent], g)
		}
	}
	out := map[string]groupLabel{}
	var visit func(string, string)
	visit = func(parent, prefix string) {
		for _, g := range children[parent] {
			name := strings.TrimSpace(g.Name)
			if counts[g.ID] != 1 || name == "" {
				continue
			}
			out[g.ID] = groupLabel{name: prefix + name, rank: len(out) + 1}
			visit(g.ID, prefix+name+" / ")
		}
	}
	visit("", "")
	return out
}
